// Package filetree reads a directory that untrusted code may have written.
// It opens every path below the directory's root one component at a time and
// follows no symbolic link, so nothing left in the tree leads a reader to a
// file outside it.
package filetree

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

// ErrRefused marks a path refused because of what is in the tree: a symbolic
// link, a FIFO, or a file where a directory belongs. The failure is caused
// by whoever wrote the tree, not by the reader.
var ErrRefused = errors.New("workspace path refused")

// Split splits rel, a clean relative path, into its components.
func Split(rel string) ([]string, error) {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			return nil, fmt.Errorf("path %q is not a clean relative path", rel)
		}
	}
	return parts, nil
}

// OpenDir opens the directory reached from root through dirs, one
// component at a time with O_NOFOLLOW, and returns its descriptor. With
// create set, a missing component is created with dirMode. A failure the
// tree's contents cause wraps refused.
func OpenDir(root string, dirs []string, create bool, dirMode os.FileMode, refused error) (int, error) {
	dirfd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, fmt.Errorf("failed to open workspace root %s: %w", root, err)
	}
	for i, name := range dirs {
		dir := strings.Join(dirs[:i+1], "/")
		if create {
			if err := unix.Mkdirat(dirfd, name, uint32(dirMode.Perm())); err != nil && !errors.Is(err, unix.EEXIST) {
				_ = unix.Close(dirfd)
				return -1, PathError(refused, dir, "a parent directory", err)
			}
		}
		next, err := unix.Openat(dirfd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		_ = unix.Close(dirfd)
		if err != nil {
			return -1, PathError(refused, dir, "a parent directory", err)
		}
		dirfd = next
	}
	return dirfd, nil
}

// OpenFile opens rel, a clean relative path, for reading below the
// directory root without following a symbolic link in any component, and
// requires a regular file. A refusal wraps ErrRefused.
func OpenFile(root, rel string) (*os.File, error) {
	parts, err := Split(rel)
	if err != nil {
		return nil, err
	}
	dirfd, err := OpenDir(root, parts[:len(parts)-1], false, 0, ErrRefused)
	if err != nil {
		return nil, err
	}
	defer func() { _ = unix.Close(dirfd) }()
	fd, err := unix.Openat(dirfd, parts[len(parts)-1], unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, PathError(ErrRefused, rel, "the file", err)
	}
	return RegularFile(fd, filepath.Join(root, rel), rel, "the file", ErrRefused)
}

// RegularFile wraps fd as a blocking *os.File when it refers to a regular
// file, and closes it otherwise; the refusal wraps refused.
func RegularFile(fd int, path, shown, what string, refused error) (*os.File, error) {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("failed to stat %s: %w", shown, err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("%w: %s (%s) is not a regular file", refused, shown, what)
	}
	if err := unix.SetNonblock(fd, false); err != nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("failed to set %s blocking: %w", shown, err)
	}
	return os.NewFile(uintptr(fd), path), nil
}

// PathError reports a failed open or mkdir on a path a command can shape.
// The errors the command can cause that way are wrapped in refused; any
// other error, such as a full disk, is returned as it is.
func PathError(refused error, shown, what string, err error) error {
	var reason string
	switch {
	case errors.Is(err, unix.ELOOP):
		reason = "is a symbolic link"
	case errors.Is(err, unix.ENOTDIR):
		reason = "is not a directory"
	case errors.Is(err, unix.EISDIR):
		reason = "is a directory"
	case errors.Is(err, unix.ENXIO):
		reason = "is not a regular file"
	case errors.Is(err, unix.EACCES), errors.Is(err, unix.EPERM), errors.Is(err, unix.ETXTBSY):
		reason = "cannot be accessed"
	default:
		return fmt.Errorf("failed to open %s %s: %w", what, shown, err)
	}
	return fmt.Errorf("%w: %s (%s) %s", refused, shown, what, reason)
}

// readDirBatch is the number of entries a walk reads from a directory at a
// time.
const readDirBatch = 1024

// Walker visits the regular files of a tree. The zero value of an optional
// field turns it off. A Walker counts the entries it reads over all its
// walks and is not safe for concurrent use.
type Walker struct {
	// Root is the directory every path is relative to. It is opened as
	// named, so a symbolic link in Root itself is followed.
	Root string
	// MaxEntries bounds the directory entries read, so a directory filled
	// with entries cannot exhaust memory. A walk that reaches it stops.
	MaxEntries int
	// Accept, when set, reports whether a path is walked. A directory it
	// refuses is not entered.
	Accept func(rel string) bool
	// Visit is called with each regular file, open for reading, and the size
	// it had when it was opened. The walk closes the file. An error ends the
	// walk.
	Visit func(rel string, f *os.File, size int64) error
	// LeftOut, when set, is called with each path the walk leaves out for
	// what it is or because it cannot be opened, and err says which: nil for
	// a symbolic link and any other type that is neither a directory nor a
	// regular file. An error it returns ends the walk.
	LeftOut func(rel string, err error) error

	entries int
	stopped bool
}

// Stopped reports whether a walk reached MaxEntries with entries left.
func (w *Walker) Stopped() bool { return w.stopped }

// Walk visits rel, a slash-separated path below the root: the whole tree for
// the empty string, otherwise a directory with everything below it, or one
// regular file. The entries of a directory are visited in byte-wise name
// order. A path that does not exist, that cannot be opened, or that is of
// another type is left out.
func (w *Walker) Walk(ctx context.Context, rel string) error {
	if rel == "" {
		return w.dir(ctx, "")
	}
	mode, err := lstat(w.Root, rel)
	if err != nil {
		return w.failed(rel, "inspect", err)
	}
	switch mode {
	case unix.S_IFDIR:
		return w.dir(ctx, rel)
	case unix.S_IFREG:
		return w.file(rel)
	}
	return w.leftOut(rel, nil)
}

// dir lists the directory rel, then visits its entries. The directory is
// closed before its entries are visited, so a walk holds one descriptor at a
// time beside the file it visits.
func (w *Walker) dir(ctx context.Context, rel string) error {
	if w.stopped {
		return nil
	}
	entries, err := w.readDir(rel)
	if err != nil {
		return w.failed(rel, "read directory", err)
	}
	slices.SortFunc(entries, func(x, y fs.DirEntry) int { return cmp.Compare(x.Name(), y.Name()) })
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		child := e.Name()
		if rel != "" {
			child = rel + "/" + child
		}
		if w.Accept != nil && !w.Accept(child) {
			continue
		}
		switch {
		case e.Type().IsDir():
			err = w.dir(ctx, child)
		case e.Type().IsRegular():
			err = w.file(child)
		default:
			err = w.leftOut(child, nil)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// readDir reads the entries of the directory rel until MaxEntries entries
// were read by this walker. An entry left once the limit is reached stops
// the walk.
func (w *Walker) readDir(rel string) ([]fs.DirEntry, error) {
	var parts []string
	if rel != "" {
		parts = strings.Split(rel, "/")
	}
	dirfd, err := OpenDir(w.Root, parts, false, 0, ErrRefused)
	if err != nil {
		return nil, err
	}
	dir := os.NewFile(uintptr(dirfd), filepath.Join(w.Root, rel))
	defer func() { _ = dir.Close() }()
	var entries []fs.DirEntry
	for {
		n := readDirBatch
		if w.MaxEntries > 0 {
			n = min(n, w.MaxEntries-w.entries)
		}
		if n <= 0 {
			if more, _ := dir.ReadDir(1); len(more) > 0 {
				w.stopped = true
			}
			return entries, nil
		}
		batch, err := dir.ReadDir(n)
		w.entries += len(batch)
		entries = append(entries, batch...)
		if errors.Is(err, io.EOF) {
			return entries, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

// file opens the regular file rel and visits it.
func (w *Walker) file(rel string) error {
	f, err := OpenFile(w.Root, rel)
	if err != nil {
		return w.failed(rel, "open", err)
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return fmt.Errorf("failed to stat %s: %w", rel, err)
	}
	return w.Visit(rel, f, st.Size())
}

// failed leaves rel out when err comes from what is in the tree, a path that
// does not exist included, and otherwise ends the walk with err.
func (w *Walker) failed(rel, doing string, err error) error {
	if errors.Is(err, ErrRefused) || errors.Is(err, fs.ErrNotExist) {
		return w.leftOut(rel, err)
	}
	return fmt.Errorf("failed to %s %s: %w", doing, rel, err)
}

func (w *Walker) leftOut(rel string, err error) error {
	if w.LeftOut == nil {
		return nil
	}
	return w.LeftOut(rel, err)
}

// lstat returns the file type of rel, a clean relative path, without
// following a symbolic link in any component. A refusal wraps ErrRefused.
func lstat(root, rel string) (uint32, error) {
	parts, err := Split(rel)
	if err != nil {
		return 0, err
	}
	dirfd, err := OpenDir(root, parts[:len(parts)-1], false, 0, ErrRefused)
	if err != nil {
		return 0, err
	}
	defer func() { _ = unix.Close(dirfd) }()
	var st unix.Stat_t
	if err := unix.Fstatat(dirfd, parts[len(parts)-1], &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return 0, PathError(ErrRefused, rel, "the path", err)
	}
	return uint32(st.Mode) & unix.S_IFMT, nil
}
