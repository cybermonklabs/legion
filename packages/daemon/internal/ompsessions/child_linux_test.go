package ompsessions

import (
	"os/exec"
	"runtime"
	"syscall"
)

// startChild starts cmd, a server of the test's own (startOwned), with stop, its own shutdown, as
// its parent-death signal: where the test binary ends without running the cleanup that stops it,
// killed or ended by go test's alarm (-timeout), the kernel sends the server stop, so it does not
// run on with nothing left to stop it. The kernel sends it when the thread that started the server
// ends, not the process (go.dev/issue/27505), and the Go runtime ends a thread only when the
// goroutine locked to it returns still locked. So Start runs on a thread this goroutine holds,
// which it lets go of once Start returns rather than holding it to the goroutine's return, which
// would end the thread and the server with it: let go, the thread goes back to the runtime, which
// keeps it until the process ends.
func startChild(cmd *exec.Cmd, stop syscall.Signal) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: stop}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	return cmd.Start()
}
