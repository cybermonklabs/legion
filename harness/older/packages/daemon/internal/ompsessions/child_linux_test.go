package ompsessions

import (
	"os/exec"
	"runtime"
	"syscall"
)

func startChild(cmd *exec.Cmd, stop syscall.Signal) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: stop}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	return cmd.Start()
}
