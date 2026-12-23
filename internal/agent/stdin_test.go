package agent

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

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

// TestRunExec_StdinPathRefused asserts that the agent refuses, before it
// spawns the command, every stdin path that leaves the workspace through a
// symbolic link, names a file on procfs, names a file that is not regular,
// or names a missing file. Each refusal is a command error and uploads
// nothing. Opening such a path by name would hand the command, and upload as
// the stdin artifact, the agent's environment, which holds the run
// credentials, or a file only the agent can read. A FIFO would stall the
// exec.
func TestRunExec_StdinPathRefused(t *testing.T) {
	agentEnviron, err := os.ReadFile("/proc/self/environ")
	if err != nil {
		t.Fatal(err)
	}
	outside := outsideDir(t)
	secret := filepath.Join(outside, "secret")
	writeFile(t, secret, []byte("agent-only-secret\n"))
	held, err := os.Open(secret)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close() })
	links, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	link := func(name, target string) string {
		p := filepath.Join(links, name)
		mustSymlink(t, target, p)
		return p
	}
	fifo := filepath.Join(outside, "fifo")
	if err := unix.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		path func(cfg *Config) string
	}{
		{name: "the agent's environ by pid", path: func(*Config) string { return fmt.Sprintf("/proc/%d/environ", os.Getpid()) }},
		{name: "proc self environ", path: func(*Config) string { return "/proc/self/environ" }},
		{name: "a link to proc self environ", path: func(*Config) string { return link("environ", "/proc/self/environ") }},
		{name: "a link to an agent-only file", path: func(*Config) string { return link("secret", secret) }},
		{name: "a link to a held descriptor", path: func(*Config) string {
			return link("fd", fmt.Sprintf("/proc/self/fd/%d", held.Fd()))
		}},
		{name: "dev stdin", path: func(*Config) string { return "/dev/stdin" }},
		{name: "a FIFO", path: func(*Config) string { return fifo }},
		{name: "a directory", path: func(*Config) string { return outside }},
		{name: "a missing file", path: func(*Config) string { return filepath.Join(outside, "missing") }},
		{name: "a relative path leaving the workspace", path: func(cfg *Config) string {
			rel, err := filepath.Rel(cfg.Workdir, secret)
			if err != nil {
				t.Fatal(err)
			}
			return rel
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := newTestConfig(t)
			store := newFakeStore()
			env := newActivityEnv(t, cfg, store)
			p := tt.path(cfg)
			input := contract.RunExecInput{
				ProtocolVersion: contract.ProtocolVersion,
				Spec:            contract.ExecSpec{Command: "/bin/cat", Workdir: ".", StdinPath: &p, TimeoutMs: 2000},
				StdioUpload:     contract.StdioUploadSpec{Bucket: "runs", KeyPrefix: "55/test/refused"},
			}
			start := time.Now()
			res := execRun(t, env, input)
			if d := time.Since(start); d > 5*time.Second {
				t.Errorf("the exec took %v, want a refusal within 5s", d)
			}

			if res.ExitCode != nil {
				t.Errorf("ExitCode = %s, want nil: the command must not run on a refused stdin", fmtExitCode(res.ExitCode))
			}
			if res.ErrorKind != contract.ErrorKindCommand {
				t.Errorf("ErrorKind = %q, want %q (Error = %q)", res.ErrorKind, contract.ErrorKindCommand, res.Error)
			}
			if !strings.Contains(res.Error, "stdin path") {
				t.Errorf("Error = %q, want the refused stdin path reported", res.Error)
			}
			if res.StdinURI != "" {
				t.Errorf("StdinURI = %q, want none", res.StdinURI)
			}
			for _, key := range []string{"stdin", "stdout", "stderr"} {
				if _, ok := store.upload("runs", "55/test/refused/"+key); ok {
					t.Errorf("the agent uploaded %s for a refused stdin", key)
				}
			}
			store.mu.Lock()
			defer store.mu.Unlock()
			for key, data := range store.uploads {
				if bytes.Contains(data, []byte("agent-only-secret")) || bytes.Contains(data, agentEnviron) {
					t.Errorf("upload %s carries the agent-only file or the agent's environment", key)
				}
			}
		})
	}
}

// TestRunExec_StdinPathOutsideWorkspace asserts how the agent stages an
// absolute stdin path outside the workspace. The path /dev/null gives the
// command an empty regular file and uploads an empty stdin artifact. The
// stdin artifact is the copy the command read, so a command that rewrites
// the source file does not change it.
func TestRunExec_StdinPathOutsideWorkspace(t *testing.T) {
	t.Run("dev null", func(t *testing.T) {
		cfg := newTestConfig(t)
		store := newFakeStore()
		env := newActivityEnv(t, cfg, store)
		input := shExec("55/test/null", `[ -f /dev/stdin ] || exit 6; [ -s /dev/stdin ] && exit 7; cat`)
		input.Spec.StdinPath = strPtr(os.DevNull)
		res := execRun(t, env, input)

		if res.ExitCode == nil || *res.ExitCode != 0 {
			t.Fatalf("ExitCode = %s, want 0 (error %q)", fmtExitCode(res.ExitCode), res.Error)
		}
		if got, _ := store.upload("runs", "55/test/null/stdout"); len(got) != 0 {
			t.Errorf("stdout = %q, want empty", got)
		}
		if want := contract.URIFor("runs", "55/test/null/stdin"); res.StdinURI != want {
			t.Errorf("StdinURI = %q, want %q", res.StdinURI, want)
		}
		if got, ok := store.upload("runs", "55/test/null/stdin"); !ok || len(got) != 0 {
			t.Errorf("stdin artifact = %q (present=%v), want an empty object", got, ok)
		}
	})

	t.Run("the upload carries what the command read", func(t *testing.T) {
		cfg := newTestConfig(t)
		store := newFakeStore()
		env := newActivityEnv(t, cfg, store)
		src := filepath.Join(outsideDir(t), "q.in")
		writeFile(t, src, []byte("original\n"))
		input := shExec("55/test/rewrite", `cat; echo rewritten > "$1"`, src)
		input.Spec.StdinPath = strPtr(src)
		res := execRun(t, env, input)

		if res.ExitCode == nil || *res.ExitCode != 0 {
			t.Fatalf("ExitCode = %s, want 0 (error %q)", fmtExitCode(res.ExitCode), res.Error)
		}
		for _, key := range []string{"stdout", "stdin"} {
			if got, _ := store.upload("runs", "55/test/rewrite/"+key); string(got) != "original\n" {
				t.Errorf("%s artifact = %q, want %q", key, got, "original\n")
			}
		}
	})
}

// TestOpenRegularStdin asserts that openRegularStdin opens a regular file
// and refuses, without blocking, every path that passes through a symbolic
// link, is on procfs, or is not a regular file, while a missing file is an
// error that is not a refusal. The link to a regular file catches an open
// that refuses magic links only. The environ of the test process by its pid
// passes through no link, so only the procfs check refuses it.
func TestOpenRegularStdin(t *testing.T) {
	dir := outsideDir(t)
	regular := filepath.Join(dir, "regular")
	writeFile(t, regular, []byte("regular\n"))
	link := filepath.Join(dir, "link")
	mustSymlink(t, regular, link)
	fifo := filepath.Join(dir, "fifo")
	if err := unix.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	held, err := os.Open(regular)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close() })

	tests := []struct {
		name    string
		path    string
		want    string
		refused bool
	}{
		{name: "a regular file", path: regular, want: "regular\n"},
		{name: "a link to a regular file", path: link, refused: true},
		{name: "dev stdin", path: "/dev/stdin", refused: true},
		{name: "proc self environ", path: "/proc/self/environ", refused: true},
		{name: "the environ of the test process by pid", path: fmt.Sprintf("/proc/%d/environ", os.Getpid()), refused: true},
		{name: "proc self fd of a held regular file", path: fmt.Sprintf("/proc/self/fd/%d", held.Fd()), refused: true},
		{name: "a FIFO", path: fifo, refused: true},
		{name: "a directory", path: sub, refused: true},
		{name: "dev null", path: os.DevNull, refused: true},
		{name: "a missing file", path: filepath.Join(dir, "missing")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			type result struct {
				f   *os.File
				err error
			}
			done := make(chan result, 1)
			go func() {
				f, err := openRegularStdin(tt.path)
				done <- result{f, err}
			}()
			var r result
			select {
			case r = <-done:
			case <-time.After(time.Second):
				t.Fatalf("openRegularStdin(%q) blocked", tt.path)
			}
			if r.f != nil {
				defer func() { _ = r.f.Close() }()
			}
			switch {
			case tt.want != "":
				if r.err != nil {
					t.Fatalf("openRegularStdin(%q) = %v, want the file opened", tt.path, r.err)
				}
				got, err := io.ReadAll(r.f)
				if err != nil || string(got) != tt.want {
					t.Errorf("read %q, %v; want %q", got, err, tt.want)
				}
			case tt.refused:
				if !errors.Is(r.err, errStdinRefused) {
					t.Errorf("openRegularStdin(%q) = %v, want errStdinRefused", tt.path, r.err)
				}
			default:
				if r.err == nil || errors.Is(r.err, errStdinRefused) {
					t.Errorf("openRegularStdin(%q) = %v, want an error that is not errStdinRefused", tt.path, r.err)
				}
			}
		})
	}
}
