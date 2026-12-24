package filetree

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// newTree makes a tree with files in nested directories, a link to a file, a
// link to a directory outside the tree, and returns its root.
func newTree(t *testing.T) string {
	t.Helper()
	base := t.TempDir()
	root := filepath.Join(base, "root")
	for _, p := range []string{"root/b/c", "outside"} {
		if err := os.MkdirAll(filepath.Join(base, p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for p, content := range map[string]string{"root/a": "1", "root/b/c/d": "22", "root/b.txt": "333", "outside/secret": "s"} {
		if err := os.WriteFile(filepath.Join(base, p), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{"root/dir": "../outside", "root/file": "../outside/secret"} {
		if err := os.Symlink(target, filepath.Join(base, link)); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// TestWalker_Walk checks which files a walk visits and which paths it
// leaves out, and that a walk never reaches a file through a link.
func TestWalker_Walk(t *testing.T) {
	tests := []struct {
		name    string
		start   string
		accept  func(string) bool
		visited []string
		leftOut []string
	}{
		{"the whole tree", "", nil, []string{"a", "b/c/d", "b.txt"}, []string{"dir", "file"}},
		{"a directory", "b", nil, []string{"b/c/d"}, nil},
		{"a file", "b/c/d", nil, []string{"b/c/d"}, nil},
		{"a link", "file", nil, nil, []string{"file"}},
		{"a file through a link", "dir/secret", nil, nil, []string{"dir/secret (error)"}},
		{"a missing path", "none", nil, nil, []string{"none (error)"}},
		{"a refused directory", "", func(p string) bool { return p != "b" }, []string{"a", "b.txt"}, []string{"dir", "file"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var visited, leftOut []string
			w := &Walker{
				Root:   newTree(t),
				Accept: tt.accept,
				Visit: func(rel string, f *os.File, size int64) error {
					data, err := io.ReadAll(f)
					if err != nil || int64(len(data)) != size {
						t.Errorf("%s: read %d bytes, %v; size is %d", rel, len(data), err, size)
					}
					visited = append(visited, rel)
					return nil
				},
				LeftOut: func(rel string, err error) error {
					if err != nil {
						rel += " (error)"
					}
					leftOut = append(leftOut, rel)
					return nil
				},
			}
			if err := w.Walk(context.Background(), tt.start); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(visited, tt.visited) || !slices.Equal(leftOut, tt.leftOut) {
				t.Errorf("visited %v and left out %v, want %v and %v", visited, leftOut, tt.visited, tt.leftOut)
			}
		})
	}
}

// TestWalker_Ends checks that an error of a callback and a cancelled context
// end the walk.
func TestWalker_Ends(t *testing.T) {
	broken := errors.New("broken")
	visit := func(string, *os.File, int64) error { return nil }
	root := newTree(t)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	tests := []struct {
		name string
		ctx  context.Context
		w    *Walker
		want error
	}{
		{"a Visit error", context.Background(), &Walker{Root: root, Visit: func(string, *os.File, int64) error { return broken }}, broken},
		{"a LeftOut error", context.Background(), &Walker{Root: root, Visit: visit, LeftOut: func(string, error) error { return broken }}, broken},
		{"a cancelled context", cancelled, &Walker{Root: root, Visit: visit}, context.Canceled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.w.Walk(tt.ctx, ""); !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
		})
	}
}
