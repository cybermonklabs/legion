//go:build e2e

package daemon

import (
	"net"
	"os/exec"
	"syscall"
)

func init() {
	setWorkflowProductionParentDeathSignal = func(command *exec.Cmd) {
		command.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
	}
	workflowProductionPeerPID = func(conn net.Conn) int {
		socket, ok := conn.(*net.UnixConn)
		if !ok {
			return 0
		}
		raw, err := socket.SyscallConn()
		if err != nil {
			return 0
		}
		pid := 0
		if err := raw.Control(func(fd uintptr) {
			identity, err := syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
			if err == nil {
				pid = int(identity.Pid)
			}
		}); err != nil {
			return 0
		}
		return pid
	}
}
