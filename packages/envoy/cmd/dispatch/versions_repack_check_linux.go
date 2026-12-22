package main

import (
	"os/exec"
	"runtime"
	"syscall"
)

// repackSocketPathMax is the longest unix socket path Linux holds: sun_path's 108 bytes less the
// terminating zero (docs/testing/unix-sockets-in-go-tests.md).
const repackSocketPathMax = 107

// startRepackServer starts the repack check's own postgres with SIGINT, its fast shutdown, as its
// parent-death signal, so a run that is killed leaves no server running. The kernel sends it when
// the thread that started postgres ends, not the process (go.dev/issue/27505), and the Go runtime
// ends a thread only when a goroutine locked to it returns still locked: Start runs on a thread
// this goroutine holds, which it lets go of once Start returns, back to the runtime, which keeps
// it until the process ends.
func startRepackServer(server *exec.Cmd) error {
	server.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGINT}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	return server.Start()
}
