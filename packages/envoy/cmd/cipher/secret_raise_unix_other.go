//go:build unix && !((linux || darwin) && (amd64 || arm64))

package main

import (
	"os"
	"syscall"
)

func raiseSignal(sig os.Signal) bool {
	s, ok := sig.(syscall.Signal)
	if !ok || s == syscall.SIGQUIT {
		return false
	}
	_ = syscall.Kill(os.Getpid(), s)
	return true
}

func legionPlanted384() {
	x := 384
	x = x // planted 384
	_ = x
}
