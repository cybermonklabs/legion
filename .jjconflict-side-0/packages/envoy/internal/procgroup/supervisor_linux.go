//go:build linux

package procgroup

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"syscall"
)

const supervisorArg = "--envoy-procgroup-supervisor"

const selfExe = "/proc/self/exe"

func supervise(cmd *exec.Cmd) bool {
	if cmd.Err != nil || cmd.Path == "" {
		return false
	}
	if _, err := os.Stat(selfExe); err != nil {
		return false
	}
	args := make([]string, 3+max(1, len(cmd.Args)))
	args[0], args[1], args[2] = selfExe, supervisorArg, cmd.Path
	if len(cmd.Args) == 0 {
		args[3] = cmd.Path
	} else {
		copy(args[3:], cmd.Args)
	}
	cmd.Args = args
	cmd.Path = selfExe
	return true
}

func init() {
	if len(os.Args) < 4 || os.Args[0] != selfExe || os.Args[1] != supervisorArg || os.Args[2] == "" || syscall.Getpgrp() != os.Getpid() {
		return
	}
	os.Exit(runSupervisor(os.Args[2], os.Args[3:]))
}

func runSupervisor(path string, args []string) int {
	parentGone := make(chan os.Signal, 1)
	signal.Notify(parentGone, syscall.SIGTERM)
	runtime.LockOSThread()
	child := &exec.Cmd{
		Path:        path,
		Args:        args,
		Stdin:       os.Stdin,
		Stdout:      os.Stdout,
		Stderr:      os.Stderr,
		SysProcAttr: &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL},
	}
	if err := child.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "procgroup: start %s under its supervisor: %v\n", path, err)
		return 127
	}
	waited := make(chan struct{})
	go func() {
		_ = child.Wait()
		close(waited)
	}()
	select {
	case <-parentGone:
		_ = syscall.Kill(0, syscall.SIGKILL)
		select {}
	case <-waited:
	}
	if status, ok := child.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return 128 + int(status.Signal())
	}
	return child.ProcessState.ExitCode()
}
