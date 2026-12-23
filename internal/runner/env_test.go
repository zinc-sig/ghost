package runner

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// TestMergeEnv asserts that an entry in extra replaces every inherited
// variable of the same name and that names are matched whole. A duplicate left
// in place would win under syscall.Exec, where the C library reads the first
// entry, so the override would not take effect.
func TestMergeEnv(t *testing.T) {
	tests := []struct {
		name  string
		base  []string
		extra []string
		want  []string
	}{
		{
			name: "no extra returns base",
			base: []string{"A=1", "B=2"},
			want: []string{"A=1", "B=2"},
		},
		{
			name:  "replaces an inherited name",
			base:  []string{"LC_ALL=C.UTF-8", "PATH=/bin"},
			extra: []string{"LC_ALL=C"},
			want:  []string{"PATH=/bin", "LC_ALL=C"},
		},
		{
			name:  "removes every inherited copy of the name",
			base:  []string{"LC_ALL=a", "X=1", "LC_ALL=b"},
			extra: []string{"LC_ALL=C"},
			want:  []string{"X=1", "LC_ALL=C"},
		},
		{
			name:  "appends a name the base lacks",
			base:  []string{"PATH=/bin"},
			extra: []string{"LC_ALL=C"},
			want:  []string{"PATH=/bin", "LC_ALL=C"},
		},
		{
			name:  "matches whole names only",
			base:  []string{"LC_ALLX=1", "LC_AL=2"},
			extra: []string{"LC_ALL=C"},
			want:  []string{"LC_ALLX=1", "LC_AL=2", "LC_ALL=C"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := mergeEnv(tt.base, tt.extra)
			if !slices.Equal(got, tt.want) {
				t.Errorf("mergeEnv() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestExecuteAppliesEnv asserts that the child sees the value from Config.Env
// in place of the value ghost inherited. A child that saw the inherited value
// would run diff under the caller's locale.
func TestExecuteAppliesEnv(t *testing.T) {
	t.Setenv("LC_ALL", "C.UTF-8")
	tmpDir := t.TempDir()
	config := &Config{
		Command:    "sh",
		Args:       []string{"-c", `printf '%s' "$LC_ALL"`},
		Env:        []string{"LC_ALL=C"},
		InputFile:  "/dev/null",
		OutputFile: filepath.Join(tmpDir, "output.txt"),
		StderrFile: filepath.Join(tmpDir, "stderr.txt"),
	}

	if _, err := Execute(config); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	got, err := os.ReadFile(config.OutputFile)
	if err != nil {
		t.Fatalf("read output: %v", err)
	}
	if string(got) != "C" {
		t.Errorf("child LC_ALL = %q, want %q", got, "C")
	}
}
