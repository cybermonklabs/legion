//go:build !linux

package executor

import "syscall"

// killedWithParent is empty attributes where the kernel has no parent-death signal.
func killedWithParent() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{}
}
