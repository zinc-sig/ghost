package helpers

import (
	"context"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// memProvider keeps what is uploaded in memory.
type memProvider struct {
	objects map[string]string
	err     error
}

func (p *memProvider) Upload(_ context.Context, r io.Reader, remotePath string) error {
	if p.err != nil {
		return p.err
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	if p.objects == nil {
		p.objects = map[string]string{}
	}
	p.objects[remotePath] = string(data)
	return nil
}

func (p *memProvider) Configure(map[string]any) error { return nil }
func (p *memProvider) Name() string                   { return "mem" }

// writeTree writes files, keyed by their path below root.
func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestHandleUploads_Folder checks the remote path of each file of a folder
// for every way to name the folder.
func TestHandleUploads_Folder(t *testing.T) {
	tests := []struct {
		name string
		spec string
		want map[string]string
	}{
		{"with a remote path", "out/:results/", map[string]string{"results/a.txt": "a", "results/plots/deep/b.txt": "b", "results/.hidden": "h"}},
		{"without slashes", "out:results", map[string]string{"results/a.txt": "a", "results/plots/deep/b.txt": "b", "results/.hidden": "h"}},
		{"without a remote path", "out", map[string]string{"out/a.txt": "a", "out/plots/deep/b.txt": "b", "out/.hidden": "h"}},
		{"a folder inside", "out/plots:p", map[string]string{"p/deep/b.txt": "b"}},
		{"the working directory", ".:all", map[string]string{"all/out/a.txt": "a", "all/out/plots/deep/b.txt": "b", "all/out/.hidden": "h", "all/one.txt": "1"}},
		{"a single file", "one.txt:x/one.txt", map[string]string{"x/one.txt": "1"}},
		{"an empty folder", "empty:e", map[string]string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)
			writeTree(t, dir, map[string]string{"out/a.txt": "a", "out/plots/deep/b.txt": "b", "out/.hidden": "h", "one.txt": "1"})
			if err := os.Mkdir("empty", 0o755); err != nil {
				t.Fatal(err)
			}
			files, err := ParseUploadFiles([]string{tt.spec})
			if err != nil {
				t.Fatal(err)
			}
			if err := ValidateUploadFiles(files); err != nil {
				t.Fatal(err)
			}
			p := &memProvider{}
			if err := HandleUploads(p, nil, files, false, false); err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(p.objects, tt.want) {
				t.Errorf("uploaded %v, want %v", p.objects, tt.want)
			}
		})
	}
}

// TestHandleUploads_FolderFollowsNoLink checks that nothing a command left
// in a folder makes ghost upload a file from outside it.
func TestHandleUploads_FolderFollowsNoLink(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"secret/key": "secret", "out/a.txt": "a"})
	out := filepath.Join(dir, "out")
	for link, target := range map[string]string{"file": "../secret/key", "folder": "../secret", "gone": "nowhere"} {
		if err := os.Symlink(target, filepath.Join(out, link)); err != nil {
			t.Fatal(err)
		}
	}
	if err := unix.Mkfifo(filepath.Join(out, "fifo"), 0o644); err != nil {
		t.Fatal(err)
	}

	p := &memProvider{}
	if err := HandleUploads(p, nil, map[string]string{out: "r"}, false, false); err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"r/a.txt": "a"}; !maps.Equal(p.objects, want) {
		t.Errorf("uploaded %v, want %v", p.objects, want)
	}

	link := filepath.Join(dir, "link")
	if err := os.Symlink("secret", link); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{link, link + "/"} {
		p := &memProvider{}
		err := HandleUploads(p, nil, map[string]string{name: "r"}, false, false)
		if err == nil || !strings.Contains(err.Error(), "symbolic link") {
			t.Errorf("upload of the link %s = %v, want a symbolic link error", name, err)
		}
		if len(p.objects) != 0 {
			t.Errorf("upload of the link %s stored %v", name, p.objects)
		}
	}
}

// TestHandleUploads_FolderFailures checks that an incomplete folder upload
// is an error.
func TestHandleUploads_FolderFailures(t *testing.T) {
	t.Run("a file that cannot be read", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root reads every file")
		}
		dir := t.TempDir()
		writeTree(t, dir, map[string]string{"closed": "x"})
		if err := os.Chmod(filepath.Join(dir, "closed"), 0); err != nil {
			t.Fatal(err)
		}
		if err := HandleUploads(&memProvider{}, nil, map[string]string{dir: "r"}, false, false); err == nil {
			t.Error("the upload succeeded without the file")
		}
	})
	t.Run("a failed upload", func(t *testing.T) {
		dir := t.TempDir()
		writeTree(t, dir, map[string]string{"a": "x"})
		broken := errors.New("storage is down")
		if err := HandleUploads(&memProvider{err: broken}, nil, map[string]string{dir: "r"}, false, false); !errors.Is(err, broken) {
			t.Errorf("err = %v, want %v", err, broken)
		}
	})
	t.Run("a dry run uploads nothing", func(t *testing.T) {
		dir := t.TempDir()
		writeTree(t, dir, map[string]string{"a": "x"})
		p := &memProvider{}
		if err := HandleUploads(p, nil, map[string]string{dir: "r"}, false, true); err != nil || len(p.objects) != 0 {
			t.Errorf("dry run: err %v, uploaded %v", err, p.objects)
		}
	})
}
