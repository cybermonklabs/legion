//go:build linux && (amd64 || arm64)

package main

import (
	"fmt"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

type linuxSigaction struct {
	handler  uintptr
	flags    uint64
	restorer uintptr
	mask     uint64
}

func sigaction(sig syscall.Signal, act, old *linuxSigaction) error {
	_, _, errno := unix.RawSyscall6(
		unix.SYS_RT_SIGACTION,
		uintptr(sig),
		uintptr(unsafe.Pointer(act)),
		uintptr(unsafe.Pointer(old)),
		unsafe.Sizeof(act.mask),
		0,
		0,
	)
	if errno != 0 {
		return errno
	}
	return nil
}

func promptSignalIgnored(sig syscall.Signal) (bool, error) {
	var old linuxSigaction
	if err := sigaction(sig, nil, &old); err != nil {
		return false, fmt.Errorf("read the handler of %s: %w", sig, err)
	}
	return old.handler == 1, nil
}

func stopBy(sig syscall.Signal) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var dfl, old linuxSigaction
	if err := sigaction(sig, &dfl, &old); err != nil {
		return fmt.Errorf("set SIG_DFL for %s: %w", sig, err)
	}
	stopErr := unix.Tgkill(unix.Getpid(), unix.Gettid(), sig)
	if err := sigaction(sig, &old, nil); err != nil {
		return fmt.Errorf("put back the handler of %s: %w", sig, err)
	}
	if stopErr != nil {
		return fmt.Errorf("stop by %s: %w", sig, stopErr)
	}
	return nil
}

func sendToSelf(sig syscall.Signal) (pending bool) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	_ = unix.Tgkill(unix.Getpid(), unix.Gettid(), sig)
	return false
}

func quitWithoutCore() error {
	var dfl linuxSigaction
	if err := sigaction(syscall.SIGQUIT, &dfl, nil); err != nil {
		return fmt.Errorf("set SIG_DFL for %s: %w", syscall.SIGQUIT, err)
	}
	return nil
}
