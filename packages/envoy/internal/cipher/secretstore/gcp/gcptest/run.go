package gcptest

import (
	"os/exec"
	"runtime"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/procgroup"
)

// Run runs cmd as the agent-secrets CLI's tracker of the children its forms start runs it
// (secretstore.RunChild), for a test of the GCP writer with no CLI around it: in a process group
// of its own, which the end of cmd's context kills whole (procgroup.Prepare), with its wait for
// output bounded once the process has exited (cmd.WaitDelay: the caller's, else a second), and with
// what is left of the group killed once cmd has been waited for (procgroup.KillLeft). It keeps one
// OS thread from Start until cmd has been waited for, as the CLI's does, since a parent-death
// signal follows that thread. It watches no signal: the CLI's own tests cover that.
func Run(cmd *exec.Cmd) error {
	procgroup.Prepare(cmd)
	if cmd.WaitDelay == 0 {
		cmd.WaitDelay = time.Second
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := cmd.Start(); err != nil {
		return err
	}
	pid := cmd.Process.Pid
	err := cmd.Wait()
	procgroup.KillLeft(pid)
	return err
}
