//go:build !unix

package envoysettings

import (
	"os/exec"
	"syscall"
)

func inGroup(*exec.Cmd) {}

func signalName(signal syscall.Signal) string { return signal.String() }
