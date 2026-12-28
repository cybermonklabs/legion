//go:build darwin && (amd64 || arm64)

package main

import (
	"fmt"
	"os/signal"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

type darwinSigaction struct {
	handler uintptr
	tramp   uintptr
	mask    uint32
	flags   int32
}

type darwinOldSigaction struct {
	handler uintptr
	mask    uint32
	flags   int32
}

func promptSignalIgnored(sig syscall.Signal) (bool, error) {
	var old darwinOldSigaction
	if _, _, errno := unix.Syscall(unix.SYS_SIGACTION, uintptr(sig), 0, uintptr(unsafe.Pointer(&old))); errno != 0 {
		return false, fmt.Errorf("read the handler of %s: %w", sig, errno)
	}
	return old.handler == 1, nil
}

func setDefaultAction(sig syscall.Signal) error {
	var dfl darwinSigaction
	if _, _, errno := unix.Syscall(unix.SYS_SIGACTION, uintptr(sig), uintptr(unsafe.Pointer(&dfl)), 0); errno != 0 {
		return fmt.Errorf("set SIG_DFL for %s: %w", sig, errno)
	}
	return nil
}

func stopBy(sig syscall.Signal) error {
	if err := setDefaultAction(sig); err != nil {
		return err
	}
	stopErr := unix.Kill(unix.Getpid(), sig)
	signal.Ignore(sig)
	if stopErr != nil {
		return fmt.Errorf("stop by %s: %w", sig, stopErr)
	}
	return nil
}

func sendToSelf(sig syscall.Signal) (pending bool) {
	_ = unix.Kill(unix.Getpid(), sig)
	return true
}

func quitWithoutCore() error {
	return setDefaultAction(syscall.SIGQUIT)
}
