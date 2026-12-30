package main

import (
	"os/exec"
	"runtime"
	"syscall"
)

const repackSocketPathMax = 107

func startRepackServer(server *exec.Cmd) error {
	server.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGINT}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	return server.Start()
}
