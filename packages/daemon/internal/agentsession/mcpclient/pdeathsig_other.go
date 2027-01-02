//go:build !linux

package mcpclient

import "syscall"

// killWithParent does nothing where the kernel has no parent-death signal.
func killWithParent(*syscall.SysProcAttr) {}
