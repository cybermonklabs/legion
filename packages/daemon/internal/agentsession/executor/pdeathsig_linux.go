package executor

import "syscall"

// killedWithParent is the process attributes of a child the kernel kills when the executor dies.
func killedWithParent() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
}
