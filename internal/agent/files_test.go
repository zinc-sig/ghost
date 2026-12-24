package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"golang.org/x/sys/unix"

	"github.com/zinc-sig/ghost/internal/agent/contract"
)

// digest returns the lower-case hex SHA-256 of s.
func digest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// writeWorkspaceFile writes content to rel under root, creating parents.
func writeWorkspaceFile(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// collectInput collects paths with the bounds of a prompt stage's copy.
func collectInput(paths ...string) contract.CollectFilesInput {
	return contract.CollectFilesInput{
		ProtocolVersion: contract.ProtocolVersionFiles,
		Bucket:          "runs",
		KeyPrefix:       "55/files/review",
		Paths:           paths,
		MaxFiles:        contract.FilesMaxCount,
		MaxTotalBytes:   contract.FilesMaxBytes,
		MaxFileBytes:    256 << 10,
	}
}

func collectRun(t *testing.T, env *testsuite.TestActivityEnvironment, in contract.CollectFilesInput) (contract.CollectFilesResult, error) {
	t.Helper()
	val, err := env.ExecuteActivity(contract.CollectFilesActivity, in)
	if err != nil {
		return contract.CollectFilesResult{}, err
	}
	var res contract.CollectFilesResult
	if err := val.Get(&res); err != nil {
		t.Fatalf("failed to decode result: %v", err)
	}
	return res, nil
}

func placeRun(t *testing.T, env *testsuite.TestActivityEnvironment, in contract.PlaceFilesInput) (contract.PlaceFilesResult, error) {
	t.Helper()
	val, err := env.ExecuteActivity(contract.PlaceFilesActivity, in)
	if err != nil {
		return contract.PlaceFilesResult{}, err
	}
	var res contract.PlaceFilesResult
	if err := val.Get(&res); err != nil {
		t.Fatalf("failed to decode result: %v", err)
	}
	return res, nil
}

// wantFilesInvalid asserts that err is the non-retryable files error.
func wantFilesInvalid(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected the files error, got nil")
	}
	var appErr *temporal.ApplicationError
	if !errors.As(err, &appErr) {
		t.Fatalf("expected *temporal.ApplicationError, got %T: %v", err, err)
	}
	if appErr.Type() != contract.FilesInvalidErrorType {
		t.Errorf("error type = %q, want %q (%v)", appErr.Type(), contract.FilesInvalidErrorType, err)
	}
	if !appErr.NonRetryable() {
		t.Error("the files error must be non-retryable")
	}
}

// wantRetryable asserts that err is an activity error core may retry.
func wantRetryable(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error, got nil")
	}
	var appErr *temporal.ApplicationError
	if errors.As(err, &appErr) && appErr.NonRetryable() {
		t.Errorf("error is non-retryable (%q): %v", appErr.Type(), err)
	}
}

// manifestPaths returns the paths a collect listed, in order.
func manifestPaths(res contract.CollectFilesResult) []string {
	paths := make([]string, 0, len(res.Files))
	for _, f := range res.Files {
		paths = append(paths, f.Path)
	}
	return paths
}

// snapshot records every entry under root without following a symbolic
// link: a file's content, a link's target, and the type of anything else.
func snapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			target, _ := os.Readlink(p)
			out[rel] = "link:" + target
		case d.Type().IsRegular():
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			out[rel] = "file:" + string(data)
		default:
			out[rel] = d.Type().String()
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestCollectFiles_Manifest asserts the manifest of a plain workspace: every
// regular file in byte-wise path order with its size and digest, each
// content uploaded once to the key its digest names, and an empty file
// listed and uploaded like any other.
func TestCollectFiles_Manifest(t *testing.T) {
	cfg := newTestConfig(t)
	store := newFakeStore()
	env := newActivityEnv(t, cfg, store)
	files := map[string]string{
		"main.py":           "print(1)\n",
		"src/app/util.py":   "def f(): pass\n",
		"src/app.py":        "import util\n",
		"empty.txt":         "",
		"copies/one.txt":    "same\n",
		"copies/two.txt":    "same\n",
		"out/test.txt":      "3 passed\n",
		"a.b/c":             "dot dir\n",
		"name with spaces":  "spaces\n",
		"作業.py":             "unicode\n",
		".hidden/config.rc": "hidden\n",
	}
	for rel, content := range files {
		writeWorkspaceFile(t, cfg.Workdir, rel, content)
	}

	res, err := collectRun(t, env, collectInput())
	if err != nil {
		t.Fatalf("CollectFiles failed: %v", err)
	}
	if res.Truncated {
		t.Error("Truncated = true, want false")
	}
	want := []string{".hidden/config.rc", "a.b/c", "copies/one.txt", "copies/two.txt", "empty.txt", "main.py",
		"name with spaces", "out/test.txt", "src/app.py", "src/app/util.py", "作業.py"}
	if got := manifestPaths(res); !reflect.DeepEqual(got, want) {
		t.Fatalf("paths = %q, want %q", got, want)
	}
	for _, f := range res.Files {
		content := files[f.Path]
		if f.Size != int64(len(content)) || f.SHA256 != digest(content) {
			t.Errorf("%s: size %d digest %s, want %d %s", f.Path, f.Size, f.SHA256, len(content), digest(content))
		}
		if !f.Uploaded || f.Key != contract.FileKey("55/files/review", digest(content)) {
			t.Errorf("%s: uploaded %v key %q, want the key of its digest", f.Path, f.Uploaded, f.Key)
		}
		if got, ok := store.upload("runs", f.Key); !ok || string(got) != content {
			t.Errorf("%s: stored %q (%v), want %q", f.Path, got, ok, content)
		}
	}
	if len(store.uploads) != len(files)-1 {
		t.Errorf("%d uploads, want %d: equal contents share one object", len(store.uploads), len(files)-1)
	}
}

// TestCollectFiles_LeavesOutWhatIsNotARegularFile asserts that symbolic
// links, FIFOs, sockets, unreadable entries, and names FilePathValid refuses
// are left out without marking the result truncated, and that nothing a
// link points at outside the workspace is read or uploaded. A FIFO must not
// block the walk.
func TestCollectFiles_LeavesOutWhatIsNotARegularFile(t *testing.T) {
	cfg := newTestConfig(t)
	store := newFakeStore()
	env := newActivityEnv(t, cfg, store)
	outside := t.TempDir()
	writeWorkspaceFile(t, outside, "secret.txt", "teacher secret\n")
	writeWorkspaceFile(t, cfg.Workdir, "main.py", "print(1)\n")
	ws := cfg.Workdir
	for name, target := range map[string]string{
		"link-out.txt": filepath.Join(outside, "secret.txt"),
		"link-in.txt":  "main.py",
		"dir-out":      outside,
		"dangling":     "missing",
	} {
		if err := os.Symlink(target, filepath.Join(ws, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := unix.Mkfifo(filepath.Join(ws, "pipe"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mknod(filepath.Join(ws, "sock"), unix.S_IFSOCK|0o644, 0); err != nil {
		t.Logf("no socket entry: %v", err)
	}
	for _, name := range []string{"ctl\x01name", "back\\slash", "bad\xffutf8", "new\nline"} {
		writeWorkspaceFile(t, ws, name, "refused name\n")
	}
	writeWorkspaceFile(t, ws, "bad\x02dir/inside.txt", "under a refused name\n")
	if os.Geteuid() != 0 {
		writeWorkspaceFile(t, ws, "locked.txt", "unreadable\n")
		writeWorkspaceFile(t, ws, "lockdir/inside.txt", "unreachable\n")
		if err := os.Chmod(filepath.Join(ws, "locked.txt"), 0); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(ws, "lockdir"), 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(filepath.Join(ws, "lockdir"), 0o755) })
	}

	type outcome struct {
		val converter.EncodedValue
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		val, err := env.ExecuteActivity(contract.CollectFilesActivity, collectInput())
		done <- outcome{val, err}
	}()
	var out outcome
	select {
	case out = <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("CollectFiles blocked")
	}
	if out.err != nil {
		t.Fatalf("CollectFiles failed: %v", out.err)
	}
	var res contract.CollectFilesResult
	if err := out.val.Get(&res); err != nil {
		t.Fatalf("failed to decode result: %v", err)
	}
	if got := manifestPaths(res); !reflect.DeepEqual(got, []string{"main.py"}) {
		t.Errorf("paths = %q, want only main.py", got)
	}
	if res.Truncated {
		t.Error("Truncated = true, want false: a left-out entry is not truncation")
	}
	for key, data := range store.uploads {
		if strings.Contains(string(data), "secret") {
			t.Errorf("uploaded %s holds content from outside the workspace", key)
		}
	}
}

// TestCollectFiles_FileBound asserts that a file over MaxFileBytes is
// listed with the digest of its whole content, its size counted, and no
// upload, while a file within the bound is uploaded.
func TestCollectFiles_FileBound(t *testing.T) {
	cfg := newTestConfig(t)
	store := newFakeStore()
	env := newActivityEnv(t, cfg, store)
	big := strings.Repeat("x", 300)
	writeWorkspaceFile(t, cfg.Workdir, "big.bin", big)
	writeWorkspaceFile(t, cfg.Workdir, "small.txt", "small\n")
	in := collectInput()
	in.MaxFileBytes = 100

	res, err := collectRun(t, env, in)
	if err != nil {
		t.Fatalf("CollectFiles failed: %v", err)
	}
	want := []contract.CollectedFile{
		{Path: "big.bin", Size: 300, SHA256: digest(big)},
		{Path: "small.txt", Size: 6, SHA256: digest("small\n"), Uploaded: true, Key: contract.FileKey(in.KeyPrefix, digest("small\n"))},
	}
	if !reflect.DeepEqual(res.Files, want) || res.Truncated {
		t.Errorf("result = %+v, want %+v untruncated", res, want)
	}
	if _, ok := store.upload("runs", contract.FileKey(in.KeyPrefix, digest(big))); ok {
		t.Error("a file over the file bound was uploaded")
	}
}

// TestCollectFiles_Bounds asserts each bound that decides what fits: a file
// that would pass it is left out, the result is truncated, and the walk goes
// on, so a later file that fits is still listed.
func TestCollectFiles_Bounds(t *testing.T) {
	t.Run("total bytes", func(t *testing.T) {
		cfg := newTestConfig(t)
		env := newActivityEnv(t, cfg, newFakeStore())
		writeWorkspaceFile(t, cfg.Workdir, "a.txt", strings.Repeat("a", 60))
		writeWorkspaceFile(t, cfg.Workdir, "b.txt", strings.Repeat("b", 60))
		writeWorkspaceFile(t, cfg.Workdir, "c.txt", strings.Repeat("c", 30))
		in := collectInput()
		in.MaxTotalBytes = 100
		in.MaxFileBytes = 100
		res, err := collectRun(t, env, in)
		if err != nil {
			t.Fatalf("CollectFiles failed: %v", err)
		}
		if got := manifestPaths(res); !reflect.DeepEqual(got, []string{"a.txt", "c.txt"}) || !res.Truncated {
			t.Errorf("paths = %q truncated %v, want [a.txt c.txt] truncated", got, res.Truncated)
		}
	})
	t.Run("files", func(t *testing.T) {
		cfg := newTestConfig(t)
		env := newActivityEnv(t, cfg, newFakeStore())
		for _, name := range []string{"a", "b", "c"} {
			writeWorkspaceFile(t, cfg.Workdir, name, name)
		}
		in := collectInput()
		in.MaxFiles = 2
		res, err := collectRun(t, env, in)
		if err != nil {
			t.Fatalf("CollectFiles failed: %v", err)
		}
		if got := manifestPaths(res); !reflect.DeepEqual(got, []string{"a", "b"}) || !res.Truncated {
			t.Errorf("paths = %q truncated %v, want [a b] truncated", got, res.Truncated)
		}
	})
	t.Run("path bytes", func(t *testing.T) {
		cfg := newTestConfig(t)
		env := newActivityEnv(t, cfg, newFakeStore())
		for i := range 600 {
			writeWorkspaceFile(t, cfg.Workdir, fmt.Sprintf("%04d%s", i, strings.Repeat("n", 246)), "")
		}
		res, err := collectRun(t, env, collectInput())
		if err != nil {
			t.Fatalf("CollectFiles failed: %v", err)
		}
		if want := contract.FilesMaxPathBytes / 250; len(res.Files) != want || !res.Truncated {
			t.Errorf("listed %d files truncated %v, want %d truncated", len(res.Files), res.Truncated, want)
		}
	})
	t.Run("directory entries", func(t *testing.T) {
		cfg := newTestConfig(t)
		env := newActivityEnv(t, cfg, newFakeStore())
		for _, name := range []string{"a", "b", "c", "d/e"} {
			writeWorkspaceFile(t, cfg.Workdir, name, name)
		}
		defer func(n int) { collectMaxEntries = n }(collectMaxEntries)
		collectMaxEntries = 3
		res, err := collectRun(t, env, collectInput())
		if err != nil {
			t.Fatalf("CollectFiles failed: %v", err)
		}
		if len(res.Files) > 3 || !res.Truncated {
			t.Errorf("listed %q truncated %v, want at most three files, truncated", manifestPaths(res), res.Truncated)
		}
	})
}

// TestCollectFiles_SparseFileIsNotRead asserts that a file whose size is
// over the total bound is left out from its size alone, so a sparse file of
// any size costs no read.
func TestCollectFiles_SparseFileIsNotRead(t *testing.T) {
	cfg := newTestConfig(t)
	env := newActivityEnv(t, cfg, newFakeStore())
	f, err := os.Create(filepath.Join(cfg.Workdir, "sparse.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(64 << 30); err != nil {
		_ = f.Close()
		t.Skipf("no sparse file on this filesystem: %v", err)
	}
	_ = f.Close()
	writeWorkspaceFile(t, cfg.Workdir, "z.txt", "after\n")

	start := time.Now()
	res, err := collectRun(t, env, collectInput())
	if err != nil {
		t.Fatalf("CollectFiles failed: %v", err)
	}
	if got := manifestPaths(res); !reflect.DeepEqual(got, []string{"z.txt"}) || !res.Truncated {
		t.Errorf("paths = %q truncated %v, want [z.txt] truncated", got, res.Truncated)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("CollectFiles took %v, so it read the sparse file", d)
	}
}

// TestCollectFiles_NamedPaths asserts that only the named files and
// directories are collected, that a path inside another named path is
// listed once, and that a missing path or a symbolic link adds nothing, even
// a link on the way to a named path.
func TestCollectFiles_NamedPaths(t *testing.T) {
	cfg := newTestConfig(t)
	env := newActivityEnv(t, cfg, newFakeStore())
	outside := t.TempDir()
	writeWorkspaceFile(t, outside, "secret.txt", "secret\n")
	for _, rel := range []string{"src/a.py", "src/app/b.py", "notes.txt", "tests/test_a.py"} {
		writeWorkspaceFile(t, cfg.Workdir, rel, rel)
	}
	if err := os.Symlink(outside, filepath.Join(cfg.Workdir, "linkdir")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("notes.txt", filepath.Join(cfg.Workdir, "notes-link")); err != nil {
		t.Fatal(err)
	}

	res, err := collectRun(t, env, collectInput("src/app", "src", "notes.txt", "missing", "linkdir", "linkdir/secret.txt", "notes-link", "src"))
	if err != nil {
		t.Fatalf("CollectFiles failed: %v", err)
	}
	if got, want := manifestPaths(res), []string{"notes.txt", "src/a.py", "src/app/b.py"}; !reflect.DeepEqual(got, want) || res.Truncated {
		t.Errorf("paths = %q truncated %v, want %q", got, res.Truncated, want)
	}

	res, err = collectRun(t, env, collectInput("tests", "."))
	if err != nil {
		t.Fatalf("CollectFiles failed: %v", err)
	}
	if len(res.Files) != 4 {
		t.Errorf("paths = %q, want the whole workspace for \".\"", manifestPaths(res))
	}
}

// TestCollectFiles_NamedPathsTheAgentCannotReach asserts that a named path
// the agent cannot reach is left out without failing the collect or marking
// it truncated, as the whole-workspace walk leaves it out: a file in a
// directory the agent can list and not search, an unreadable file, and a
// directory the agent cannot open.
func TestCollectFiles_NamedPathsTheAgentCannotReach(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reaches every path whatever the mode")
	}
	cfg := newTestConfig(t)
	env := newActivityEnv(t, cfg, newFakeStore())
	ws := cfg.Workdir
	writeWorkspaceFile(t, ws, "ok.txt", "reachable\n")
	writeWorkspaceFile(t, ws, "unsearchable/inside.txt", "listed, not reached\n")
	writeWorkspaceFile(t, ws, "locked.txt", "unreadable\n")
	writeWorkspaceFile(t, ws, "lockdir/inside.txt", "unreachable\n")
	for rel, mode := range map[string]os.FileMode{"unsearchable": 0o600, "locked.txt": 0, "lockdir": 0} {
		if err := os.Chmod(filepath.Join(ws, rel), mode); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_ = os.Chmod(filepath.Join(ws, "unsearchable"), 0o755)
		_ = os.Chmod(filepath.Join(ws, "lockdir"), 0o755)
	})

	for name, paths := range map[string][]string{
		"named":           {"ok.txt", "unsearchable/inside.txt", "locked.txt", "lockdir"},
		"whole workspace": nil,
	} {
		t.Run(name, func(t *testing.T) {
			res, err := collectRun(t, env, collectInput(paths...))
			if err != nil {
				t.Fatalf("CollectFiles failed: %v", err)
			}
			if got, want := manifestPaths(res), []string{"ok.txt"}; !reflect.DeepEqual(got, want) || res.Truncated {
				t.Errorf("paths = %q truncated %v, want %q untruncated", got, res.Truncated, want)
			}
		})
	}
}

// TestCollectFiles_RefusesInvalidInput asserts that a named path outside
// the workspace and a bound out of range fail with the non-retryable files
// error before anything is read.
func TestCollectFiles_RefusesInvalidInput(t *testing.T) {
	cfg := newTestConfig(t)
	store := newFakeStore()
	env := newActivityEnv(t, cfg, store)
	writeWorkspaceFile(t, cfg.Workdir, "main.py", "print(1)\n")
	cases := map[string]func(in *contract.CollectFilesInput){
		"absolute path":          func(in *contract.CollectFilesInput) { in.Paths = []string{"/etc"} },
		"parent path":            func(in *contract.CollectFilesInput) { in.Paths = []string{".."} },
		"escaping path":          func(in *contract.CollectFilesInput) { in.Paths = []string{"src/../../etc"} },
		"unclean path":           func(in *contract.CollectFilesInput) { in.Paths = []string{"./src"} },
		"empty path":             func(in *contract.CollectFilesInput) { in.Paths = []string{""} },
		"no bucket":              func(in *contract.CollectFilesInput) { in.Bucket = "" },
		"no key prefix":          func(in *contract.CollectFilesInput) { in.KeyPrefix = "" },
		"no file count":          func(in *contract.CollectFilesInput) { in.MaxFiles = 0 },
		"file count over":        func(in *contract.CollectFilesInput) { in.MaxFiles = contract.FilesMaxCount + 1 },
		"no total":               func(in *contract.CollectFilesInput) { in.MaxTotalBytes = 0 },
		"total over":             func(in *contract.CollectFilesInput) { in.MaxTotalBytes = contract.FilesMaxBytes + 1 },
		"no file bound":          func(in *contract.CollectFilesInput) { in.MaxFileBytes = 0 },
		"file bound over total":  func(in *contract.CollectFilesInput) { in.MaxFileBytes = in.MaxTotalBytes + 1 },
		"negative total":         func(in *contract.CollectFilesInput) { in.MaxTotalBytes = -1 },
		"negative file bound":    func(in *contract.CollectFilesInput) { in.MaxFileBytes = -1 },
		"control character path": func(in *contract.CollectFilesInput) { in.Paths = []string{"a\x00b"} },
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			in := collectInput()
			edit(&in)
			_, err := collectRun(t, env, in)
			wantFilesInvalid(t, err)
		})
	}
	if len(store.uploads) != 0 {
		t.Errorf("%d uploads after refused inputs, want none", len(store.uploads))
	}
}

// TestCollectFiles_Retry asserts that collecting the same workspace again
// returns the same manifest and writes the same objects.
func TestCollectFiles_Retry(t *testing.T) {
	cfg := newTestConfig(t)
	store := newFakeStore()
	env := newActivityEnv(t, cfg, store)
	writeWorkspaceFile(t, cfg.Workdir, "main.py", "print(1)\n")
	writeWorkspaceFile(t, cfg.Workdir, "out/big.txt", strings.Repeat("y", 500))
	in := collectInput()
	in.MaxFileBytes = 100

	first, err := collectRun(t, env, in)
	if err != nil {
		t.Fatalf("first CollectFiles failed: %v", err)
	}
	uploads := len(store.uploads)
	second, err := collectRun(t, env, in)
	if err != nil {
		t.Fatalf("second CollectFiles failed: %v", err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Errorf("retry returned %+v, want %+v", second, first)
	}
	if len(store.uploads) != uploads {
		t.Errorf("retry wrote %d objects, want the same %d", len(store.uploads), uploads)
	}
}

// TestCollectFiles_UploadFailureIsRetryable asserts that a storage failure
// is a plain error core may retry, not the files error.
func TestCollectFiles_UploadFailureIsRetryable(t *testing.T) {
	cfg := newTestConfig(t)
	store := newFakeStore()
	store.uploadErr = errors.New("connection reset by peer")
	env := newActivityEnv(t, cfg, store)
	writeWorkspaceFile(t, cfg.Workdir, "main.py", "print(1)\n")
	_, err := collectRun(t, env, collectInput())
	wantRetryable(t, err)
}

// placeStore holds the objects of the place tests, keyed by their digest.
func placeStore(contents ...string) *fakeStore {
	store := newFakeStore()
	store.objects["runs"] = map[string][]byte{}
	for _, c := range contents {
		store.objects["runs"]["55/written/"+digest(c)] = []byte(c)
	}
	return store
}

// placeSpec places content, stored under its digest, at target.
func placeSpec(target, content string) contract.PlaceFileSpec {
	return contract.PlaceFileSpec{Bucket: "runs", Key: "55/written/" + digest(content), TargetPath: target, Size: int64(len(content)), SHA256: digest(content)}
}

func placeInput(files ...contract.PlaceFileSpec) contract.PlaceFilesInput {
	return contract.PlaceFilesInput{ProtocolVersion: contract.ProtocolVersionFiles, Files: files}
}

// TestPlaceFiles_WritesVerifiedFiles asserts that each object lands at its
// target with mode 0644, with missing parents created, and that the result
// counts files and bytes.
func TestPlaceFiles_WritesVerifiedFiles(t *testing.T) {
	cfg := newTestConfig(t)
	env := newActivityEnv(t, cfg, placeStore("print(2)\n", "notes\n"))
	writeWorkspaceFile(t, cfg.Workdir, "main.py", "print(1)\n")

	res, err := placeRun(t, env, placeInput(placeSpec("main.py", "print(2)\n"), placeSpec("review/deep/notes.txt", "notes\n")))
	if err != nil {
		t.Fatalf("PlaceFiles failed: %v", err)
	}
	if want := (contract.PlaceFilesResult{Files: 2, Bytes: 15}); res != want {
		t.Errorf("result = %+v, want %+v", res, want)
	}
	wantFiles(t, cfg.Workdir, map[string]string{"main.py": "print(2)\n", "review/deep/notes.txt": "notes\n"})
	st, err := os.Stat(filepath.Join(cfg.Workdir, "review/deep/notes.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm()&^0o644 != 0 {
		t.Errorf("mode = %v, want at most 0644", st.Mode().Perm())
	}
}

// TestPlaceFiles_ReplacesWhatIsInTheWay asserts that a placement never
// writes through what a command left in the workspace: a symbolic link at
// the target or on the way is replaced, a hard link at the target is
// replaced so the other name keeps its content, and a file, a FIFO, or an
// unprotected directory in the way is removed. Nothing outside the
// workspace changes.
func TestPlaceFiles_ReplacesWhatIsInTheWay(t *testing.T) {
	cfg := newTestConfig(t)
	ws := cfg.Workdir
	env := newActivityEnv(t, cfg, placeStore("placed\n"))
	outside := t.TempDir()
	writeWorkspaceFile(t, outside, "secret.txt", "teacher secret\n")
	before := snapshot(t, outside)

	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(ws, "link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(ws, "linkdir")); err != nil {
		t.Fatal(err)
	}
	writeWorkspaceFile(t, ws, "file", "a file where a directory belongs\n")
	writeWorkspaceFile(t, ws, "other.txt", "keep me\n")
	if err := os.Link(filepath.Join(ws, "other.txt"), filepath.Join(ws, "hard.txt")); err != nil {
		t.Fatal(err)
	}
	writeWorkspaceFile(t, ws, "dir/inner/x.txt", "old tree\n")
	if err := unix.Mkfifo(filepath.Join(ws, "pipe"), 0o644); err != nil {
		t.Fatal(err)
	}

	in := placeInput(
		placeSpec("link.txt", "placed\n"),
		placeSpec("linkdir/secret.txt", "placed\n"),
		placeSpec("file/x.txt", "placed\n"),
		placeSpec("hard.txt", "placed\n"),
		placeSpec("dir", "placed\n"),
		placeSpec("pipe", "placed\n"),
	)
	if _, err := placeRun(t, env, in); err != nil {
		t.Fatalf("PlaceFiles failed: %v", err)
	}
	wantFiles(t, ws, map[string]string{
		"link.txt":           "placed\n",
		"linkdir/secret.txt": "placed\n",
		"file/x.txt":         "placed\n",
		"hard.txt":           "placed\n",
		"dir":                "placed\n",
		"pipe":               "placed\n",
		"other.txt":          "keep me\n",
	})
	for _, rel := range []string{"link.txt", "linkdir", "hard.txt", "dir", "pipe"} {
		st, err := os.Lstat(filepath.Join(ws, rel))
		if err != nil {
			t.Fatal(err)
		}
		if rel == "linkdir" {
			if !st.IsDir() {
				t.Errorf("%s is %v, want a directory", rel, st.Mode())
			}
			continue
		}
		if !st.Mode().IsRegular() {
			t.Errorf("%s is %v, want a regular file", rel, st.Mode())
		}
	}
	if after := snapshot(t, outside); !reflect.DeepEqual(after, before) {
		t.Errorf("outside the workspace changed: %v, want %v", after, before)
	}
}

// TestPlaceFiles_RefusesProtectedPaths asserts that a target equal to a
// protected path, inside one, or holding one is refused with the files
// error and changes nothing, including the placements listed before it.
func TestPlaceFiles_RefusesProtectedPaths(t *testing.T) {
	for name, target := range map[string]string{
		"equal":   "tests/expected.txt",
		"inside":  "skeleton/main.py",
		"holding": "tests",
		"deep":    "skeleton/a/b.py",
	} {
		t.Run(name, func(t *testing.T) {
			cfg := newTestConfig(t)
			env := newActivityEnv(t, cfg, placeStore("ok\n", "bad\n"))
			writeWorkspaceFile(t, cfg.Workdir, "tests/expected.txt", "expected\n")
			writeWorkspaceFile(t, cfg.Workdir, "skeleton", "a teacher file\n")
			before := snapshot(t, cfg.Workdir)
			in := placeInput(placeSpec("first.txt", "ok\n"), placeSpec(target, "bad\n"))
			in.Protected = []string{"tests/expected.txt", "skeleton"}
			_, err := placeRun(t, env, in)
			wantFilesInvalid(t, err)
			if after := snapshot(t, cfg.Workdir); !reflect.DeepEqual(after, before) {
				t.Errorf("workspace changed: %v, want %v", after, before)
			}
		})
	}
}

// TestPlaceFiles_RefusesInvalidInput asserts that a target outside the
// workspace and every other malformed spec fail with the files error
// before anything is downloaded or written.
func TestPlaceFiles_RefusesInvalidInput(t *testing.T) {
	good := placeSpec("ok.txt", "ok\n")
	with := func(edit func(s *contract.PlaceFileSpec)) contract.PlaceFileSpec {
		s := good
		edit(&s)
		return s
	}
	many := make([]contract.PlaceFileSpec, contract.FilesMaxCount+1)
	for i := range many {
		many[i] = placeSpec(fmt.Sprintf("f%d", i), "ok\n")
	}
	cases := map[string]contract.PlaceFilesInput{
		"absolute target":     placeInput(with(func(s *contract.PlaceFileSpec) { s.TargetPath = "/etc/passwd" })),
		"parent target":       placeInput(with(func(s *contract.PlaceFileSpec) { s.TargetPath = ".." })),
		"escaping target":     placeInput(with(func(s *contract.PlaceFileSpec) { s.TargetPath = "a/../../x" })),
		"root target":         placeInput(with(func(s *contract.PlaceFileSpec) { s.TargetPath = "." })),
		"empty target":        placeInput(with(func(s *contract.PlaceFileSpec) { s.TargetPath = "" })),
		"trailing slash":      placeInput(with(func(s *contract.PlaceFileSpec) { s.TargetPath = "dir/" })),
		"backslash target":    placeInput(with(func(s *contract.PlaceFileSpec) { s.TargetPath = "..\\x" })),
		"control target":      placeInput(with(func(s *contract.PlaceFileSpec) { s.TargetPath = "a\nb" })),
		"no bucket":           placeInput(with(func(s *contract.PlaceFileSpec) { s.Bucket = "" })),
		"no key":              placeInput(with(func(s *contract.PlaceFileSpec) { s.Key = "" })),
		"negative size":       placeInput(with(func(s *contract.PlaceFileSpec) { s.Size = -1 })),
		"size over":           placeInput(with(func(s *contract.PlaceFileSpec) { s.Size = contract.FilesMaxBytes + 1 })),
		"upper-case digest":   placeInput(with(func(s *contract.PlaceFileSpec) { s.SHA256 = strings.ToUpper(s.SHA256) })),
		"short digest":        placeInput(with(func(s *contract.PlaceFileSpec) { s.SHA256 = s.SHA256[:10] })),
		"duplicate target":    placeInput(good, good),
		"nested targets":      placeInput(placeSpec("a", "ok\n"), placeSpec("a/b", "ok\n")),
		"nested targets deep": placeInput(placeSpec("a/b/c", "ok\n"), placeSpec("a", "ok\n")),
		"too many files":      placeInput(many...),
		"too many bytes": placeInput(
			with(func(s *contract.PlaceFileSpec) { s.TargetPath = "a"; s.Size = contract.FilesMaxBytes }),
			with(func(s *contract.PlaceFileSpec) { s.TargetPath = "b"; s.Size = 1 }),
		),
		"invalid protected path": func() contract.PlaceFilesInput {
			in := placeInput(good)
			in.Protected = []string{"../outside"}
			return in
		}(),
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := newTestConfig(t)
			env := newActivityEnv(t, cfg, placeStore("ok\n"))
			_, err := placeRun(t, env, in)
			wantFilesInvalid(t, err)
			if got := snapshot(t, cfg.Workdir); len(got) != 1 {
				t.Errorf("workspace holds %v, want it empty", got)
			}
		})
	}
}

// TestPlaceFiles_VerifiesContent asserts that an object whose bytes do not
// match the declared size or SHA-256 fails with the files error and that no
// placement is written, not even one listed before it.
func TestPlaceFiles_VerifiesContent(t *testing.T) {
	cases := map[string]func(s *contract.PlaceFileSpec){
		"digest":         func(s *contract.PlaceFileSpec) { s.SHA256 = digest("other") },
		"object longer":  func(s *contract.PlaceFileSpec) { s.Size--; s.SHA256 = digest("placed\n"[:6]) },
		"object shorter": func(s *contract.PlaceFileSpec) { s.Size++ },
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := newTestConfig(t)
			env := newActivityEnv(t, cfg, placeStore("first\n", "placed\n"))
			bad := placeSpec("second.txt", "placed\n")
			edit(&bad)
			_, err := placeRun(t, env, placeInput(placeSpec("first.txt", "first\n"), bad))
			wantFilesInvalid(t, err)
			wantMissing(t, cfg.Workdir, "first.txt", "second.txt")
		})
	}
}

// TestPlaceFiles_MissingKeyIsRetryable asserts that a missing object is a
// plain error core may retry and that it changes nothing.
func TestPlaceFiles_MissingKeyIsRetryable(t *testing.T) {
	cfg := newTestConfig(t)
	env := newActivityEnv(t, cfg, placeStore("first\n"))
	_, err := placeRun(t, env, placeInput(placeSpec("first.txt", "first\n"), placeSpec("gone.txt", "never stored\n")))
	wantRetryable(t, err)
	wantMissing(t, cfg.Workdir, "first.txt", "gone.txt")
}

// TestPlaceFiles_Retry asserts that a place after a transient storage
// failure, and a place run twice, leave the same files.
func TestPlaceFiles_Retry(t *testing.T) {
	cfg := newTestConfig(t)
	store := placeStore("one\n", "two\n")
	store.objectErrOnce = map[string]error{"runs/55/written/" + digest("two\n"): errors.New("connection reset by peer")}
	env := newActivityEnv(t, cfg, store)
	in := placeInput(placeSpec("a/one.txt", "one\n"), placeSpec("a/two.txt", "two\n"))

	_, err := placeRun(t, env, in)
	wantRetryable(t, err)
	wantMissing(t, cfg.Workdir, "a")
	for range 2 {
		if _, err := placeRun(t, env, in); err != nil {
			t.Fatalf("PlaceFiles failed: %v", err)
		}
		wantFiles(t, cfg.Workdir, map[string]string{"a/one.txt": "one\n", "a/two.txt": "two\n"})
	}
}

// TestPlaceFiles_UnremovableEntryIsInvalid asserts that an entry in a
// target's way that the agent may not remove fails with the files error,
// because a rerun meets the same entry.
func TestPlaceFiles_UnremovableEntryIsInvalid(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes entries whatever the mode")
	}
	cfg := newTestConfig(t)
	env := newActivityEnv(t, cfg, placeStore("placed\n"))
	writeWorkspaceFile(t, cfg.Workdir, "ro/main.py", "print(1)\n")
	if err := os.Chmod(filepath.Join(cfg.Workdir, "ro"), 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(cfg.Workdir, "ro"), 0o755) })
	_, err := placeRun(t, env, placeInput(placeSpec("ro/main.py", "placed\n")))
	wantFilesInvalid(t, err)
	wantFiles(t, cfg.Workdir, map[string]string{"ro/main.py": "print(1)\n"})
}

// TestCollectRoots asserts that named paths are walked in byte-wise order,
// once each, with every path inside another named path dropped, so no file
// is listed twice and the walk order does not depend on the input order.
func TestCollectRoots(t *testing.T) {
	cases := []struct {
		in   []string
		want []string
	}{
		{nil, []string{""}},
		{[]string{"src", "."}, []string{""}},
		{[]string{"b/c", "a", "b", "a/x", "b/c/d", "c", "a"}, []string{"a", "b", "c"}},
		{[]string{"z/y/x", "z/y", "a.b", "a/b", "a"}, []string{"a", "a.b", "z/y"}},
		{[]string{"src/app", "srcfoo", "src"}, []string{"src", "srcfoo"}},
	}
	for _, tc := range cases {
		got, err := collectRoots(tc.in)
		if err != nil {
			t.Fatalf("collectRoots(%q): %v", tc.in, err)
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("collectRoots(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
