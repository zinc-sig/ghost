package sandbox

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

func TestApplySandboxEmptyWorkDir(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("sandbox is a no-op on non-Linux")
	}

	err := ApplySandbox("", nil)
	if err == nil {
		t.Fatal("expected error for empty workDir, got nil")
	}
}

const (
	applySandboxChildEnv = "GHOST_APPLY_SANDBOX_TEST_CHILD"
	applySandboxDirEnv   = "GHOST_APPLY_SANDBOX_TEST_DIR"
)

// TestApplySandboxValidWorkDir applies the sandbox in a forked child. Landlock
// cannot be lifted once applied, so applying it in the test process would
// confine every later test in this package to the temp dir.
func TestApplySandboxValidWorkDir(t *testing.T) {
	if os.Getenv(applySandboxChildEnv) == "1" {
		// CHILD: on Linux without Landlock support (or in unprivileged
		// environments), BestEffort degrades gracefully. We accept nil
		// (Landlock applied or best-effort no-op) or an error (kernel too
		// old, etc.). The test verifies no panic, which exits non-zero.
		_ = ApplySandbox(os.Getenv(applySandboxDirEnv), nil)
		os.Exit(0)
	}

	// PARENT: fork the child with a temp work dir.
	cmd := exec.Command(os.Args[0], "-test.run=^TestApplySandboxValidWorkDir$")
	cmd.Env = append(os.Environ(), applySandboxChildEnv+"=1", applySandboxDirEnv+"="+t.TempDir())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ApplySandbox child did not exit 0: %v\nchild output:\n%s", err, out)
	}
}

const (
	inputRuleModeEnv  = "GHOST_INPUT_RULE_TEST_MODE"
	inputRuleDirEnv   = "GHOST_INPUT_RULE_TEST_DIR"
	inputRuleWorkEnv  = "GHOST_INPUT_RULE_TEST_WORK"
	inputRuleContents = "reopened\n"
)

// TestApplySandboxInputRule asserts that a regular input file stays
// readable through its open descriptor while its directory and the other
// file in it stay denied, and that a directory as input adds no rule. A
// rule on a directory would expose every file below it. The sandbox is
// applied in a forked child, which cannot lift it afterwards.
func TestApplySandboxInputRule(t *testing.T) {
	if mode := os.Getenv(inputRuleModeEnv); mode != "" {
		inputRuleChild(mode, os.Getenv(inputRuleDirEnv), os.Getenv(inputRuleWorkEnv))
	}
	if !LandlockAvailable() {
		t.Skip("Landlock is not available on this kernel")
	}

	// The package directory is outside every Landlock rule, unlike /tmp.
	rel, err := os.MkdirTemp(".", ".input-rule-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(rel) })
	dir, err := filepath.Abs(rel)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stdin"), []byte(inputRuleContents), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "other"), []byte("other\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()

	for _, mode := range []string{"file", "dir"} {
		t.Run(mode, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestApplySandboxInputRule$")
			cmd.Env = append(os.Environ(),
				inputRuleModeEnv+"="+mode, inputRuleDirEnv+"="+dir, inputRuleWorkEnv+"="+work)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("child in %s mode did not exit 0: %v\nchild output:\n%s", mode, err, out)
			}
		})
	}
}

// inputRuleChild applies the sandbox with the input that mode names and
// exits 0 when every check holds, or prints the failing check and exits 1.
func inputRuleChild(mode, dir, work string) {
	fail := func(format string, args ...any) {
		fmt.Printf(format+"\n", args...)
		os.Exit(1)
	}
	input := dir
	if mode == "file" {
		input = filepath.Join(dir, "stdin")
	}
	f, err := os.Open(input)
	if err != nil {
		fail("open input: %v", err)
	}
	if err := ApplySandbox(work, f); err != nil {
		fail("ApplySandbox: %v", err)
	}
	other := filepath.Join(dir, "other")
	if mode == "file" {
		got, err := os.ReadFile(fmt.Sprintf("/proc/self/fd/%d", f.Fd()))
		if err != nil || string(got) != inputRuleContents {
			fail("reopen the input = %q, %v; want %q", got, err, inputRuleContents)
		}
		if _, err := os.ReadDir(dir); err == nil {
			fail("the input's directory is listable")
		}
	}
	if _, err := os.ReadFile(other); err == nil {
		fail("the other file next to the input is readable")
	}
	os.Exit(0)
}
