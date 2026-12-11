//go:build linux

package runner

import (
	"os"
	"os/exec"

	"github.com/zinc-sig/ghost/internal/sandbox"
)

// applySandboxToCmd applies Landlock filesystem restrictions to this
// process before cmd starts, so the child inherits them, with read access to
// the child's standard input file when cmd.Stdin is one. Network isolation
// is the container/cluster's responsibility (egress NetworkPolicy), not
// ghost's.
func applySandboxToCmd(cmd *exec.Cmd, workDir string) error {
	input, _ := cmd.Stdin.(*os.File)
	return sandbox.ApplySandbox(workDir, input)
}
