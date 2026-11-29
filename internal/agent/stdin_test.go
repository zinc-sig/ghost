package agent

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zinc-sig/ghost/internal/agent/contract"
	"github.com/zinc-sig/ghost/internal/sandbox"
)

// stdinBytes returns n bytes of lines of 63 letters and a newline.
func stdinBytes(n int) []byte {
	var b bytes.Buffer
	for i := 0; b.Len() < n; i++ {
		b.WriteString(strings.Repeat(string(rune('a'+i%26)), 63))
		b.WriteByte('\n')
	}
	return b.Bytes()[:n]
}

// writeFile writes data to path with mode 0644.
func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// outsideDir returns an agentOnlyDir with its symbolic links resolved, so a
// path in it is an absolute path outside the workspace that passes through
// no link.
func outsideDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(agentOnlyDir(t))
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// shExec returns an exec of script under /bin/sh with args as its
// positional parameters, uploading its stdio under prefix.
func shExec(prefix, script string, args ...string) contract.RunExecInput {
	return contract.RunExecInput{
		ProtocolVersion: contract.ProtocolVersion,
		Spec: contract.ExecSpec{
			Command: "/bin/sh",
			Args:    append([]string{"-c", script, "sh"}, args...),
			Workdir: ".",
		},
		StdioUpload: contract.StdioUploadSpec{Bucket: "runs", KeyPrefix: prefix},
	}
}

// TestRunExec_StdinReopenUnderLandlock asserts that a Landlocked command
// can reopen its standard input as /dev/stdin for every kind of provided
// stdin, and still cannot read another staged file or list the staging
// directory. Exit 3 means the reopen was denied. Exit 4 or 5 means another
// staged file or a listing was reachable.
func TestRunExec_StdinReopenUnderLandlock(t *testing.T) {
	if !sandbox.LandlockAvailable() {
		t.Skip("Landlock is not available on this kernel")
	}
	const data = "reopened under landlock\n"
	outside := filepath.Join(outsideDir(t), "q.in")
	writeFile(t, outside, []byte(data))

	const script = `[ -f /dev/stdin ] || exit 6
cat /dev/stdin || exit 3
d=$(dirname "$(readlink /proc/self/fd/0)")
cat "$d/stdout" >/dev/null 2>&1 && exit 4
cat "$1/decoy" >/dev/null 2>&1 && exit 4
ls "$d" >/dev/null 2>&1 && exit 5
ls "$1" >/dev/null 2>&1 && exit 5
exit 0`

	tests := []struct {
		name    string
		content *string
		path    func(cfg *Config) string
	}{
		{name: "stdin content", content: strPtr(data)},
		{name: "workspace relative path", path: func(*Config) string { return "q.in" }},
		{name: "workspace absolute path", path: func(cfg *Config) string { return filepath.Join(cfg.Workdir, "q.in") }},
		{name: "absolute path outside the workspace", path: func(*Config) string { return outside }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := newTestConfig(t)
			cfg.Sandbox = true
			cfg.StagingDir = agentOnlyDir(t)
			writeFile(t, filepath.Join(cfg.StagingDir, "decoy"), []byte("decoy\n"))
			writeFile(t, filepath.Join(cfg.Workdir, "q.in"), []byte(data))
			store := newFakeStore()
			env := newActivityEnv(t, cfg, store)

			input := shExec("55/test/reopen", script, cfg.StagingDir)
			input.Spec.StdinContent = tt.content
			if tt.path != nil {
				input.Spec.StdinPath = strPtr(tt.path(cfg))
			}
			res := execRun(t, env, input)

			stderr, _ := store.upload("runs", "55/test/reopen/stderr")
			if res.ExitCode == nil || *res.ExitCode != 0 {
				t.Fatalf("ExitCode = %s, want 0 (error %q, stderr %q)", fmtExitCode(res.ExitCode), res.Error, stderr)
			}
			if got, _ := store.upload("runs", "55/test/reopen/stdout"); string(got) != data {
				t.Errorf("stdout = %q, want %q (stderr %q)", got, data, stderr)
			}
		})
	}
}

// TestRunExec_StdinStaysRegularFile asserts that every kind of provided
// stdin reaches the command as a regular file: one read returns all of it,
// and head leaves the rest of the input for the next command. A pipe fails
// both checks, because a read returns at most what the pipe holds and head
// cannot seek back over what it read ahead.
func TestRunExec_StdinStaysRegularFile(t *testing.T) {
	data := stdinBytes(256 << 10)
	checks := []struct {
		name   string
		script string
		want   string
	}{
		{name: "one read returns all of it", script: `[ -f /dev/stdin ] || exit 6; dd bs=1048576 count=1 status=none | wc -c`, want: "262144"},
		{name: "head leaves the rest", script: `[ -f /dev/stdin ] || exit 6; head -n1 >/dev/null; wc -c`, want: "262080"},
	}
	kinds := []struct {
		name  string
		setup func(t *testing.T, cfg *Config, in *contract.RunExecInput)
	}{
		{name: "stdin content", setup: func(_ *testing.T, _ *Config, in *contract.RunExecInput) {
			in.Spec.StdinContent = strPtr(string(data))
		}},
		{name: "workspace stdin path", setup: func(t *testing.T, cfg *Config, in *contract.RunExecInput) {
			writeFile(t, filepath.Join(cfg.Workdir, "q.in"), data)
			in.Spec.StdinPath = strPtr("q.in")
		}},
		{name: "absolute stdin path outside the workspace", setup: func(t *testing.T, _ *Config, in *contract.RunExecInput) {
			p := filepath.Join(outsideDir(t), "q.in")
			writeFile(t, p, data)
			in.Spec.StdinPath = strPtr(p)
		}},
	}
	for _, kind := range kinds {
		for _, check := range checks {
			t.Run(kind.name+"/"+check.name, func(t *testing.T) {
				cfg := newTestConfig(t)
				store := newFakeStore()
				env := newActivityEnv(t, cfg, store)
				input := shExec("55/test/regular", check.script)
				kind.setup(t, cfg, &input)
				res := execRun(t, env, input)

				stdout, _ := store.upload("runs", "55/test/regular/stdout")
				stderr, _ := store.upload("runs", "55/test/regular/stderr")
				if res.ExitCode == nil || *res.ExitCode != 0 {
					t.Fatalf("ExitCode = %s, want 0 (error %q, stderr %q)", fmtExitCode(res.ExitCode), res.Error, stderr)
				}
				if got := strings.TrimSpace(string(stdout)); got != check.want {
					t.Errorf("stdout = %q, want %q (stderr %q)", got, check.want, stderr)
				}
			})
		}
	}
}
