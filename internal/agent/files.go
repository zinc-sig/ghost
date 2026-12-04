package agent

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"
	"golang.org/x/sys/unix"

	"github.com/zinc-sig/ghost/internal/agent/contract"
)

// collectMaxEntries bounds the directory entries one collect reads, so a
// directory a command filled with entries cannot exhaust the agent's memory.
// A walk that reaches it stops and marks the result truncated.
var collectMaxEntries = 1 << 16

// readDirBatch is the number of entries a walk reads from a directory at a
// time.
const readDirBatch = 1024

// filesInvalid is the non-retryable failure of a files activity: an input
// the agent cannot carry out and a rerun cannot fix.
func filesInvalid(format string, args ...any) error {
	return temporal.NewNonRetryableApplicationError(fmt.Sprintf(format, args...), contract.FilesInvalidErrorType, nil)
}

// checkFilesProtocol rejects a version outside the served range, and a
// version below the one that introduced the files activities, as a
// protocol mismatch.
func checkFilesProtocol(version int, what string) error {
	if err := checkProtocol(version); err != nil {
		return err
	}
	if version < contract.ProtocolVersionFiles {
		return temporal.NewNonRetryableApplicationError(
			fmt.Sprintf("%s requires protocol v%d, core sent v%d", what, contract.ProtocolVersionFiles, version),
			contract.ProtocolMismatchErrorType,
			nil,
		)
	}
	return nil
}

// CollectFiles uploads regular files of the workspace and returns their
// manifest (contract: ghost-collect-files). The walk opens every path
// beneath the workspace root without following a symbolic link, so nothing
// a command left in the workspace can make the agent read or upload a file
// outside it. The package README states the walk order and the bounds.
func (a *Activities) CollectFiles(ctx context.Context, in contract.CollectFilesInput) (contract.CollectFilesResult, error) {
	if err := checkFilesProtocol(in.ProtocolVersion, "collecting files"); err != nil {
		return contract.CollectFilesResult{}, err
	}
	if err := checkCollectInput(in); err != nil {
		return contract.CollectFilesResult{}, err
	}
	roots, err := collectRoots(in.Paths)
	if err != nil {
		return contract.CollectFilesResult{}, err
	}
	absRoot, err := filepath.Abs(a.cfg.Workdir)
	if err != nil {
		return contract.CollectFilesResult{}, fmt.Errorf("failed to resolve workspace root %s: %w", a.cfg.Workdir, err)
	}
	session, err := os.MkdirTemp(a.cfg.StagingDir, "collect-")
	if err != nil {
		return contract.CollectFilesResult{}, fmt.Errorf("failed to create staging session dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(session) }()

	c := &collector{
		ctx:      ctx,
		store:    a.store,
		in:       in,
		root:     absRoot,
		session:  session,
		uploaded: map[string]bool{},
		res:      contract.CollectFilesResult{Files: []contract.CollectedFile{}},
	}
	for _, rel := range roots {
		if err := c.collect(rel); err != nil {
			return contract.CollectFilesResult{}, err
		}
	}
	slices.SortFunc(c.res.Files, func(x, y contract.CollectedFile) int { return cmp.Compare(x.Path, y.Path) })
	return c.res, nil
}

// checkCollectInput rejects bounds outside the contract's ranges and an
// empty upload destination.
func checkCollectInput(in contract.CollectFilesInput) error {
	switch {
	case in.Bucket == "" || in.KeyPrefix == "":
		return filesInvalid("collect needs a bucket and a key prefix")
	case in.MaxFiles < 1 || in.MaxFiles > contract.FilesMaxCount:
		return filesInvalid("max_files %d is outside 1 to %d", in.MaxFiles, contract.FilesMaxCount)
	case in.MaxTotalBytes < 1 || in.MaxTotalBytes > contract.FilesMaxBytes:
		return filesInvalid("max_total_bytes %d is outside 1 to %d", in.MaxTotalBytes, contract.FilesMaxBytes)
	case in.MaxFileBytes < 1 || in.MaxFileBytes > in.MaxTotalBytes:
		return filesInvalid("max_file_bytes %d is outside 1 to max_total_bytes %d", in.MaxFileBytes, in.MaxTotalBytes)
	}
	return nil
}

// collectRoots returns the workspace-relative paths a collect walks, in
// byte-wise order, with the empty string for the whole workspace. A path
// inside another one is dropped, because the walk of the outer path reaches
// it. A path FilePathValid refuses fails the activity.
func collectRoots(paths []string) ([]string, error) {
	if len(paths) == 0 {
		return []string{""}, nil
	}
	var roots []string
	for _, p := range paths {
		if p == "." {
			return []string{""}, nil
		}
		if !contract.FilePathValid(p) {
			return nil, filesInvalid("collect path %q is not a workspace path", p)
		}
		roots = append(roots, p)
	}
	named := make(map[string]bool, len(roots))
	for _, p := range roots {
		named[p] = true
	}
	slices.Sort(roots)
	roots = slices.Compact(roots)
	return slices.DeleteFunc(roots, func(p string) bool {
		for dir := path.Dir(p); dir != "."; dir = path.Dir(dir) {
			if named[dir] {
				return true
			}
		}
		return false
	}), nil
}

// collector is the state of one collect walk.
type collector struct {
	ctx     context.Context
	store   ObjectStore
	in      contract.CollectFilesInput
	root    string
	session string
	// uploaded holds the keys this collect stored, so equal contents are
	// uploaded once.
	uploaded map[string]bool
	// entries counts the directory entries read, against collectMaxEntries.
	entries int
	// stopped is set when the walk reached collectMaxEntries.
	stopped   bool
	total     int64
	pathBytes int
	res       contract.CollectFilesResult
}

// collect walks one workspace-relative path: the whole workspace for the
// empty string, otherwise a directory or a regular file. A path that does
// not exist, that the agent cannot reach, or that is a symbolic link or any
// other type, adds nothing.
func (c *collector) collect(rel string) error {
	if rel == "" {
		return c.walkDir("")
	}
	mode, err := lstatBeneath(c.root, rel)
	if err != nil {
		if skippable(err) {
			return nil
		}
		return fmt.Errorf("failed to inspect %s: %w", rel, err)
	}
	switch mode {
	case unix.S_IFDIR:
		return c.walkDir(rel)
	case unix.S_IFREG:
		return c.file(rel)
	}
	return nil
}

// walkDir lists the directory rel, then visits its entries in byte-wise
// name order: a directory is walked and a regular file collected, and every
// other entry, or one whose path FilePathValid refuses, is left out. The
// directory is closed before its entries are visited, so the walk holds one
// descriptor at a time.
func (c *collector) walkDir(rel string) error {
	if c.stopped {
		return nil
	}
	entries, err := c.readDir(rel)
	if err != nil {
		if skippable(err) {
			return nil
		}
		return err
	}
	slices.SortFunc(entries, func(x, y fs.DirEntry) int { return cmp.Compare(x.Name(), y.Name()) })
	for _, e := range entries {
		if err := c.ctx.Err(); err != nil {
			return err
		}
		child := e.Name()
		if rel != "" {
			child = rel + "/" + child
		}
		// A refused directory path holds only refused paths: every rule
		// FilePathValid applies to a path also holds for its prefix.
		if !contract.FilePathValid(child) {
			continue
		}
		switch {
		case e.Type().IsDir():
			err = c.walkDir(child)
		case e.Type().IsRegular():
			err = c.file(child)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// readDir reads the entries of the directory rel, opened beneath the root
// without following a symbolic link, until collectMaxEntries entries were
// read in this collect. An entry left once the limit is reached stops the
// walk and marks the result truncated.
func (c *collector) readDir(rel string) ([]fs.DirEntry, error) {
	var parts []string
	if rel != "" {
		parts = strings.Split(rel, "/")
	}
	dirfd, err := walkBeneath(c.root, parts, false, 0, errWorkspacePathRefused)
	if err != nil {
		return nil, err
	}
	dir := os.NewFile(uintptr(dirfd), filepath.Join(c.root, rel))
	defer func() { _ = dir.Close() }()
	var entries []fs.DirEntry
	for {
		n := collectMaxEntries - c.entries
		if n <= 0 {
			if more, _ := dir.ReadDir(1); len(more) > 0 {
				c.res.Truncated = true
				c.stopped = true
			}
			return entries, nil
		}
		batch, err := dir.ReadDir(min(n, readDirBatch))
		c.entries += len(batch)
		entries = append(entries, batch...)
		if errors.Is(err, io.EOF) {
			return entries, nil
		}
		if err != nil {
			return nil, fmt.Errorf("failed to read directory %s: %w", rel, err)
		}
	}
}

// file collects the regular file rel. It decides from the size the open
// file reports whether the file fits the bounds, reads at most that size
// plus one byte, and fails with a plain error when the file holds a
// different number of bytes, so the manifest never describes part of a file.
// A file within MaxFileBytes is copied into the staging session while it is
// hashed, and the copy is uploaded, so the stored bytes are the bytes the
// digest names.
func (c *collector) file(rel string) (err error) {
	f, err := openBeneath(c.root, rel)
	if err != nil {
		if skippable(err) {
			return nil
		}
		return fmt.Errorf("failed to open %s: %w", rel, err)
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return fmt.Errorf("failed to stat %s: %w", rel, err)
	}
	size := st.Size()
	if len(c.res.Files) >= c.in.MaxFiles || size > c.in.MaxTotalBytes-c.total ||
		c.pathBytes+len(rel) > contract.FilesMaxPathBytes {
		c.res.Truncated = true
		return nil
	}

	upload := size <= c.in.MaxFileBytes
	h := sha256.New()
	var w io.Writer = h
	var staged *os.File
	if upload {
		staged, err = os.CreateTemp(c.session, "file-")
		if err != nil {
			return fmt.Errorf("failed to stage %s: %w", rel, err)
		}
		defer func() { _ = os.Remove(staged.Name()) }()
		w = io.MultiWriter(h, staged)
	}
	n, err := io.Copy(w, io.LimitReader(f, size+1))
	if staged != nil {
		if cerr := staged.Close(); err == nil {
			err = cerr
		}
	}
	if err != nil {
		return fmt.Errorf("failed to read %s: %w", rel, err)
	}
	if n != size {
		return fmt.Errorf("file %s changed while it was collected: it held %d bytes when opened and %d when read", rel, size, n)
	}

	entry := contract.CollectedFile{Path: rel, Size: size, SHA256: hex.EncodeToString(h.Sum(nil))}
	if upload {
		key := contract.FileKey(c.in.KeyPrefix, entry.SHA256)
		if !c.uploaded[key] {
			if err := c.store.UploadFile(c.ctx, c.in.Bucket, key, staged.Name()); err != nil {
				return fmt.Errorf("failed to upload %s: %w", rel, err)
			}
			c.uploaded[key] = true
		}
		entry.Uploaded = true
		entry.Key = key
	}
	c.res.Files = append(c.res.Files, entry)
	c.total += size
	c.pathBytes += len(rel)
	activity.RecordHeartbeat(c.ctx)
	return nil
}

// skippable reports whether a failure to open a workspace path means the
// path is left out of a collect: it does not exist, or what is there is not
// what the walk opens (a symbolic link, a file where a directory belongs, a
// FIFO, or a mode the agent cannot read through).
func skippable(err error) bool {
	return errors.Is(err, errWorkspacePathRefused) || errors.Is(err, fs.ErrNotExist)
}

// lstatBeneath returns the file type of rel, a path FilePathValid accepts,
// without following a symbolic link in any component. A refusal wraps
// errWorkspacePathRefused, so a path the agent cannot reach, such as one in
// a directory it may list and not search, is left out like the walk leaves
// it out.
func lstatBeneath(root, rel string) (uint32, error) {
	parts := strings.Split(rel, "/")
	dirfd, err := walkBeneath(root, parts[:len(parts)-1], false, 0, errWorkspacePathRefused)
	if err != nil {
		return 0, err
	}
	defer func() { _ = unix.Close(dirfd) }()
	var st unix.Stat_t
	if err := unix.Fstatat(dirfd, parts[len(parts)-1], &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return 0, pathError(errWorkspacePathRefused, rel, "the path", err)
	}
	return uint32(st.Mode) & unix.S_IFMT, nil
}

// PlaceFiles writes stored objects to workspace paths (contract:
// ghost-place-files). It checks every target, then downloads and verifies
// every object, and writes only when all of them pass, so a failure leaves
// the workspace as it was. Each target is written as a new file beneath the
// root without following a symbolic link. The package README states the
// rules.
func (a *Activities) PlaceFiles(ctx context.Context, in contract.PlaceFilesInput) (contract.PlaceFilesResult, error) {
	if err := checkFilesProtocol(in.ProtocolVersion, "placing files"); err != nil {
		return contract.PlaceFilesResult{}, err
	}
	if err := checkPlaceInput(in); err != nil {
		return contract.PlaceFilesResult{}, err
	}
	absRoot, err := filepath.Abs(a.cfg.Workdir)
	if err != nil {
		return contract.PlaceFilesResult{}, fmt.Errorf("failed to resolve workspace root %s: %w", a.cfg.Workdir, err)
	}
	session, err := os.MkdirTemp(a.cfg.StagingDir, "place-")
	if err != nil {
		return contract.PlaceFilesResult{}, fmt.Errorf("failed to create staging session dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(session) }()

	staged := make([]string, len(in.Files))
	for i, f := range in.Files {
		staged[i] = filepath.Join(session, fmt.Sprintf("file-%d", i))
		if err := a.downloadVerified(ctx, f, staged[i]); err != nil {
			return contract.PlaceFilesResult{}, err
		}
		activity.RecordHeartbeat(ctx)
	}

	var res contract.PlaceFilesResult
	for i, f := range in.Files {
		if err := ctx.Err(); err != nil {
			return contract.PlaceFilesResult{}, err
		}
		if err := placeBeneath(absRoot, f.TargetPath, staged[i]); err != nil {
			if errors.Is(err, unix.EACCES) || errors.Is(err, unix.EPERM) {
				return contract.PlaceFilesResult{}, filesInvalid("cannot place %s: %v", f.TargetPath, err)
			}
			return contract.PlaceFilesResult{}, fmt.Errorf("failed to place %s: %w", f.TargetPath, err)
		}
		res.Files++
		res.Bytes += f.Size
		activity.RecordHeartbeat(ctx)
	}
	return res, nil
}

// checkPlaceInput applies every rule of a place input that needs no
// download: the bounds, each spec's fields, targets that are equal or nest,
// and targets that would replace a protected path. The protected check
// compares paths and reads nothing, so a retry gets the same answer.
func checkPlaceInput(in contract.PlaceFilesInput) error {
	if len(in.Files) > contract.FilesMaxCount {
		return filesInvalid("%d placements, more than the %d allowed", len(in.Files), contract.FilesMaxCount)
	}
	protected := make(map[string]bool, len(in.Protected))
	holdsProtected := map[string]bool{}
	for _, p := range in.Protected {
		if !contract.FilePathValid(p) {
			return filesInvalid("protected path %q is not a workspace path", p)
		}
		protected[p] = true
		for dir := path.Dir(p); dir != "."; dir = path.Dir(dir) {
			holdsProtected[dir] = true
		}
	}
	var total int64
	var pathBytes int
	targets := make(map[string]bool, len(in.Files))
	for _, f := range in.Files {
		switch {
		case !contract.FilePathValid(f.TargetPath):
			return filesInvalid("placement target %q is not a workspace path", f.TargetPath)
		case f.Bucket == "" || f.Key == "":
			return filesInvalid("placement %s names no bucket or no key", f.TargetPath)
		case f.Size < 0 || f.Size > contract.FilesMaxBytes:
			return filesInvalid("placement %s has a size of %d, outside 0 to %d", f.TargetPath, f.Size, contract.FilesMaxBytes)
		case !contract.SHA256Valid(f.SHA256):
			return filesInvalid("placement %s has an invalid SHA-256", f.TargetPath)
		case targets[f.TargetPath]:
			return filesInvalid("placement target %s is named twice", f.TargetPath)
		case protected[f.TargetPath]:
			return filesInvalid("placement target %s is protected", f.TargetPath)
		case holdsProtected[f.TargetPath]:
			return filesInvalid("placement target %s holds a protected path", f.TargetPath)
		}
		for dir := path.Dir(f.TargetPath); dir != "."; dir = path.Dir(dir) {
			if protected[dir] {
				return filesInvalid("placement target %s is inside the protected path %s", f.TargetPath, dir)
			}
		}
		targets[f.TargetPath] = true
		total += f.Size
		pathBytes += len(f.TargetPath)
	}
	if total > contract.FilesMaxBytes {
		return filesInvalid("placements hold %d bytes, more than the %d allowed", total, contract.FilesMaxBytes)
	}
	if pathBytes > contract.FilesMaxPathBytes {
		return filesInvalid("placement targets hold %d bytes, more than the %d allowed", pathBytes, contract.FilesMaxPathBytes)
	}
	for t := range targets {
		for dir := path.Dir(t); dir != "."; dir = path.Dir(dir) {
			if targets[dir] {
				return filesInvalid("placement target %s is inside placement target %s", t, dir)
			}
		}
	}
	return nil
}

// downloadVerified downloads the object of f to dest, reading at most its
// declared size plus one byte, and checks the size and the SHA-256. A
// mismatch fails with the non-retryable files error, because the stored
// object is what a rerun would read again; a missing key or a storage
// failure is a plain error.
func (a *Activities) downloadVerified(ctx context.Context, f contract.PlaceFileSpec, dest string) error {
	r, err := a.store.OpenObject(ctx, f.Bucket, f.Key)
	if err != nil {
		return fmt.Errorf("placement %s: %w", f.TargetPath, err)
	}
	defer func() { _ = r.Close() }()
	out, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("failed to stage placement %s: %w", f.TargetPath, err)
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, h), io.LimitReader(r, f.Size+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("failed to download %s/%s for %s: %w", f.Bucket, f.Key, f.TargetPath, err)
	}
	if n != f.Size {
		return filesInvalid("object %s/%s for %s does not hold the %d bytes declared", f.Bucket, f.Key, f.TargetPath, f.Size)
	}
	if hex.EncodeToString(h.Sum(nil)) != f.SHA256 {
		return filesInvalid("object %s/%s for %s does not match its SHA-256", f.Bucket, f.Key, f.TargetPath)
	}
	return nil
}

// placeBeneath writes the content of src to rel, a path FilePathValid
// accepts, below the directory root. Every directory on the way is opened
// without following a symbolic link; a file, a link, or any other
// non-directory where a directory must be is removed and a directory with
// mode 0755 made in its place. Whatever is at rel is removed, a directory
// with its contents, and rel is created as a new file with mode 0644, so a
// symbolic link or a hard link there is replaced and never written through.
func placeBeneath(root, rel, src string) error {
	parts := strings.Split(rel, "/")
	dirfd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("failed to open workspace root %s: %w", root, err)
	}
	for i, name := range parts[:len(parts)-1] {
		next, err := openDirAt(dirfd, name)
		if errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP) {
			err = unix.Unlinkat(dirfd, name, 0)
			if err == nil {
				err = unix.ENOENT
			}
		}
		if errors.Is(err, unix.ENOENT) {
			if err = unix.Mkdirat(dirfd, name, 0o755); err == nil || errors.Is(err, unix.EEXIST) {
				next, err = openDirAt(dirfd, name)
			}
		}
		_ = unix.Close(dirfd)
		if err != nil {
			return fmt.Errorf("directory %s: %w", strings.Join(parts[:i+1], "/"), err)
		}
		dirfd = next
	}
	defer func() { _ = unix.Close(dirfd) }()

	name := parts[len(parts)-1]
	if err := removeAt(dirfd, name); err != nil {
		return fmt.Errorf("failed to clear %s: %w", rel, err)
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	fd, err := unix.Openat(dirfd, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o644)
	if err != nil {
		return fmt.Errorf("failed to create %s: %w", rel, err)
	}
	out := os.NewFile(uintptr(fd), filepath.Join(root, rel))
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("failed to write %s: %w", rel, err)
	}
	return nil
}

// openDirAt opens the directory name in dirfd without following a symbolic
// link.
func openDirAt(dirfd int, name string) (int, error) {
	return unix.Openat(dirfd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
}

// removeAt removes name from dirfd without following a symbolic link: a
// directory with everything below it, anything else as one entry. A name
// that does not exist is not an error.
func removeAt(dirfd int, name string) error {
	var st unix.Stat_t
	if err := unix.Fstatat(dirfd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil
		}
		return err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return unix.Unlinkat(dirfd, name, 0)
	}
	fd, err := openDirAt(dirfd, name)
	if err != nil {
		return err
	}
	dir := os.NewFile(uintptr(fd), name)
	names, err := dir.Readdirnames(-1)
	if err != nil {
		_ = dir.Close()
		return err
	}
	for _, child := range names {
		if err := removeAt(int(dir.Fd()), child); err != nil {
			_ = dir.Close()
			return err
		}
	}
	if err := dir.Close(); err != nil {
		return err
	}
	return unix.Unlinkat(dirfd, name, unix.AT_REMOVEDIR)
}
