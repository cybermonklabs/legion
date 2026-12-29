package gcptest

import (
	"os/exec"
	"runtime"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/procgroup"
)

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
