package mcpclient

import "syscall"

// killWithParent has the kernel kill a started server when the process that started it dies.
func killWithParent(attr *syscall.SysProcAttr) {
	attr.Pdeathsig = syscall.SIGKILL
}
