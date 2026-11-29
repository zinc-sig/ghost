//go:build linux

package cmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/zinc-sig/ghost/internal/sandbox"
)

// stdinLandlockScript checks, in order, that the command's standard input is
// a regular file, that reopening /dev/stdin reads it, and that the sibling
// file $2, the input's directory, and a write to the input $1 stay denied.
// It prints one marker and exits 0, so every mode is judged by its output.
const stdinLandlockScript = `[ -f /dev/stdin ] || { echo not-a-file; exit 0; }
cat /dev/stdin || { echo reopen-denied; exit 0; }
cat "$2" >/dev/null 2>&1 && { echo sibling-readable; exit 0; }
ls "$(dirname "$1")" >/dev/null 2>&1 && { echo dir-listable; exit 0; }
( echo x >> "$1" ) 2>/dev/null && { echo input-writable; exit 0; }
echo ok`

// TestLandlockInputReopen asserts that exec, supervise, and legacy run with
// Landlock let a command reopen its standard input by path when the input
// is a regular file outside every Landlock rule, as a database client that
// reads /dev/stdin does. The output reads reopen-denied when the input file
// gets no rule, and sibling-readable, dir-listable, or input-writable when
// the rule reaches past that one file for reading.
func TestLandlockInputReopen(t *testing.T) {
	if !sandbox.LandlockAvailable() {
		t.Skip("Landlock is not available on this kernel")
	}
	bin := buildGhostBin(t)

	// The package directory is outside every Landlock rule, unlike /tmp.
	dir, err := os.MkdirTemp(".", ".stdin-landlock-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	root, err := filepath.Abs(dir)
	if err != nil {
		t.Fatal(err)
	}
	if root, err = filepath.EvalSymlinks(root); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(root, "sub")
	run := filepath.Join(root, ".zinc", "run")
	for _, d := range []string{work, run} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	input := filepath.Join(run, "x.stdin")
	sibling := filepath.Join(run, "y.stdout")
	if err := os.WriteFile(input, []byte("reopened\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sibling, []byte("other\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		args func(out, errf, res string) []string
	}{
		{name: "exec", args: func(out, errf, _ string) []string {
			return []string{"exec", "--landlock", "--workdir", work, "-i", input, "-o", out, "-e", errf}
		}},
		{name: "supervise", args: func(out, errf, res string) []string {
			return []string{"supervise", "--landlock", "--workdir", work, "-i", input, "-o", out, "-e", errf,
				"--result-file=" + res}
		}},
		{name: "run", args: func(out, errf, _ string) []string {
			return []string{"run", "--sandbox", "--sandbox-workdir", work, "-i", input, "-o", out, "-e", errf}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmp := t.TempDir()
			out := filepath.Join(tmp, "stdout")
			errf := filepath.Join(tmp, "stderr")
			args := append(tt.args(out, errf, filepath.Join(tmp, ".result")),
				"--", "sh", "-c", stdinLandlockScript, "sh", input, sibling)
			ghostOut, runErr := exec.Command(bin, args...).CombinedOutput()

			got, err := os.ReadFile(out)
			if err != nil {
				t.Fatalf("read output: %v (ghost: %v)\n%s", err, runErr, ghostOut)
			}
			if string(got) != "reopened\nok\n" {
				errOut, _ := os.ReadFile(errf)
				t.Errorf("output = %q, want %q (ghost: %v, stderr %q)\n%s", got, "reopened\nok\n", runErr, errOut, ghostOut)
			}
		})
	}
}
