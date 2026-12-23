//go:build linux

package runner

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"

	"github.com/zinc-sig/ghost/internal/sandbox"
)

// ExecuteExec replaces the current process with the target command using syscall.Exec.
// It redirects stdin/stdout/stderr via dup3, optionally applies sandbox restrictions,
// and then calls execve. This function does not return on success.
func ExecuteExec(config *Config) error {
	// Mark the process tree as the preferred out-of-memory victim before
	// anything else: before the stdio redirection, so a failure is reported
	// on the agent's stderr rather than inside the student's capture, and
	// before Landlock, because Landlock refuses writes into /proc and that
	// refusal is what keeps the student command from lowering the value. A
	// failure degrades the agent's protection to resident size ordering; it
	// is not a fault of the command, so execution continues.
	if config.OOMVictim {
		if err := sandbox.MarkOOMVictim(); err != nil {
			fmt.Fprintf(os.Stderr, "exec: %v (continuing; the agent is protected by size ordering only)\n", err)
		}
	}

	// Refuse before the stdio redirection, so the reason reaches the
	// caller's stderr rather than the command's capture, and no capture is
	// left behind for a command that never ran.
	if config.Landlock {
		if err := sandbox.RequireLandlock(); err != nil {
			return fmt.Errorf("exec: %w", err)
		}
	}

	// Open input file and dup3 to stdin
	inputFile, err := os.Open(config.InputFile)
	if err != nil {
		return fmt.Errorf("exec: failed to open input file %s: %w", config.InputFile, err)
	}
	if err := dup3(int(inputFile.Fd()), int(os.Stdin.Fd()), 0); err != nil {
		return fmt.Errorf("exec: dup3 stdin: %w", err)
	}

	// Open/create output file and dup3 to stdout
	outputFile, err := os.Create(config.OutputFile)
	if err != nil {
		return fmt.Errorf("exec: failed to create output file %s: %w", config.OutputFile, err)
	}
	if err := dup3(int(outputFile.Fd()), int(os.Stdout.Fd()), 0); err != nil {
		return fmt.Errorf("exec: dup3 stdout: %w", err)
	}

	// Open/create stderr file and dup3 to stderr
	stderrFile, err := os.Create(config.StderrFile)
	if err != nil {
		return fmt.Errorf("exec: failed to create stderr file %s: %w", config.StderrFile, err)
	}
	if err := dup3(int(stderrFile.Fd()), int(os.Stderr.Fd()), 0); err != nil {
		return fmt.Errorf("exec: dup3 stderr: %w", err)
	}

	// Apply Landlock filesystem restrictions if requested. Network isolation
	// is the container/cluster's responsibility (egress NetworkPolicy), not
	// ghost's. The input file opened above is the command's fd 0, and
	// ApplySandbox lets the command read it again by path.
	if config.Landlock {
		if err := sandbox.ApplySandbox(config.SandboxWorkDir, inputFile); err != nil {
			return fmt.Errorf("exec: %w", err)
		}
	}

	// Enforce process limit (independent of sandbox; works with --exec alone)
	if config.MaxPids > 0 {
		if err := sandbox.EnforceMaxPids(config.MaxPids); err != nil {
			return fmt.Errorf("exec: failed to enforce max pids: %w", err)
		}
	}

	// Enforce the per-file write cap (independent of sandbox, like MaxPids).
	// Applied pre-execve, and rlimits survive execve and are inherited by
	// descendants, so the whole process tree is bound, including writes to
	// the capture files already dup3'd above (RLIMIT_FSIZE is checked at
	// write time, not open time).
	if config.MaxFileBytes > 0 {
		if err := sandbox.EnforceMaxFileBytes(uint64(config.MaxFileBytes)); err != nil {
			return fmt.Errorf("exec: failed to enforce max file bytes: %w", err)
		}
	}

	if config.SeccompProfileJSON != "" {
		if err := sandbox.ApplySeccompFromJSON([]byte(config.SeccompProfileJSON)); err != nil {
			return fmt.Errorf("exec: %w", err)
		}
	}

	// Resolve the command path
	cmdPath, err := exec.LookPath(config.Command)
	if err != nil {
		return fmt.Errorf("exec: command not found: %s: %w", config.Command, err)
	}

	// Build argv (argv[0] is the command name)
	argv := append([]string{config.Command}, config.Args...)

	// Replace the current process
	return syscall.Exec(cmdPath, argv, mergeEnv(os.Environ(), config.Env))
}

// dup3 wraps the dup3 syscall. With flags=0 it behaves like dup2.
// dup3 is used instead of dup2 because dup2 is not available on arm64 in Go.
func dup3(oldfd, newfd, flags int) error {
	_, _, errno := syscall.Syscall(syscall.SYS_DUP3, uintptr(oldfd), uintptr(newfd), uintptr(flags))
	if errno != 0 {
		return errno
	}
	return nil
}
