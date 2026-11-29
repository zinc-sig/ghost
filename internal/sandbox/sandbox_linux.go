//go:build linux

package sandbox

import (
	"fmt"
	"os"

	"github.com/landlock-lsm/go-landlock/landlock"
	llsyscall "github.com/landlock-lsm/go-landlock/landlock/syscall"
	"golang.org/x/sys/unix"
)

// landlockABI returns the Landlock ABI version the kernel enforces for this
// process. It is a variable so tests can stand in for a kernel without
// Landlock.
var landlockABI = llsyscall.LandlockGetABIVersion

// ApplySandbox applies the Landlock filesystem restrictions shared by exec,
// supervise, and run. Read-only: /usr, /bin, /lib, /lib64, /etc, /opt, /proc,
// and /sys/fs/cgroup, each ignored if missing. Read-write: /output, /tmp, and
// /dev, each ignored if missing, and the given work directory (see
// WritableDirs). When input, the file the command receives as its standard
// input, is a regular file, the command may also read that one file, so it
// can reopen its standard input by path, for example as /dev/stdin. A nil
// input, or one of another kind, adds no rule. It returns the RequireLandlock
// error when the kernel does not enforce Landlock.
func ApplySandbox(workDir string, input *os.File) error {
	if workDir == "" {
		return fmt.Errorf("sandbox: workDir must not be empty")
	}
	if err := RequireLandlock(); err != nil {
		return err
	}

	rules := []landlock.Rule{
		// /opt is included because add-on toolchains install there under the
		// FHS: the eclipse-temurin JDK images put javac and java at
		// /opt/java/openjdk, so without it a Java compile or run is denied
		// execute access.
		landlock.RODirs("/usr", "/bin", "/lib", "/lib64", "/etc", "/opt").IgnoreIfMissing(),
		// /proc and /sys/fs/cgroup are readable so a container-aware runtime
		// such as the JVM finds its cgroup (through /proc/self/cgroup and
		// /proc/self/mountinfo) and sizes its heap and threads to the
		// container rather than the host. The grant covers all of /proc
		// because /proc/self is a different path in every process of the
		// command tree. Writes into /proc stay refused, so the oom_score_adj
		// set by exec holds, and the agent runs non-dumpable so its own
		// /proc entry stays unreadable. supervise's sampler reads the cgroup
		// files after this is applied.
		landlock.RODirs("/proc", "/sys/fs/cgroup").IgnoreIfMissing(),
		// A shared directory that does not exist grants nothing, so it is
		// skipped; the work directory is required.
		landlock.RWDirs(sharedWritableDirs...).IgnoreIfMissing(),
		landlock.RWDirs(workDir),
	}
	if input != nil {
		st, err := input.Stat()
		if err != nil {
			return fmt.Errorf("sandbox: stat input file: %w", err)
		}
		// A rule on a directory would cover every file below it, so only a
		// regular file gets one, and only the read right. The rule names the
		// open descriptor through /proc/self/fd, so it applies to the file the
		// command holds even if its path now names another file. Without /proc
		// there is no /dev/stdin to reopen, so the rule is skipped.
		if st.Mode().IsRegular() {
			rules = append(rules, landlock.PathAccess(llsyscall.AccessFSReadFile,
				fmt.Sprintf("/proc/self/fd/%d", input.Fd())).IgnoreIfMissing())
		}
	}

	if err := landlock.V5.BestEffort().RestrictPaths(rules...); err != nil {
		return fmt.Errorf("sandbox: landlock restrict paths: %w", err)
	}
	return nil
}

// EnforceMaxPids sets RLIMIT_NPROC for the current UID. The kernel counts
// every task of the UID against it, threads included, so ghost's own runtime
// threads take slots alongside the command's processes and threads. Core
// sizes the value with a base allowance that absorbs ghost's share.
func EnforceMaxPids(maxPids uint64) error {
	return unix.Setrlimit(unix.RLIMIT_NPROC, &unix.Rlimit{Cur: maxPids, Max: maxPids})
}

// EnforceMaxFileBytes sets RLIMIT_FSIZE so no single file written by the
// current process (or any descendant, since rlimits are inherited across fork
// and execve) can grow beyond maxBytes. A write that would extend a file past the
// limit delivers SIGXFSZ (default action: terminate); a process that ignores
// the signal gets EFBIG write errors instead, so the size bound holds either
// way. The limit applies per FILE, not to the process's total output.
//
// RLIMIT_CORE is zeroed first: SIGXFSZ's default action is terminate WITH a
// core dump, and the core file itself must not land in the workdir (it could
// be gigabytes, and later pipeline stages must never see it).
func EnforceMaxFileBytes(maxBytes uint64) error {
	if err := unix.Setrlimit(unix.RLIMIT_CORE, &unix.Rlimit{Cur: 0, Max: 0}); err != nil {
		return fmt.Errorf("sandbox: setrlimit RLIMIT_CORE: %w", err)
	}
	if err := unix.Setrlimit(unix.RLIMIT_FSIZE, &unix.Rlimit{Cur: maxBytes, Max: maxBytes}); err != nil {
		return fmt.Errorf("sandbox: setrlimit RLIMIT_FSIZE: %w", err)
	}
	return nil
}
