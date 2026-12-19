//go:build !linux

package main

import "errors"

// dumpableAfterClearing refuses: only Linux has prctl, and only a Linux pod's shim names the
// bridge's parent (becomeNotDumpable).
var dumpableAfterClearing = func() (int, error) {
	return -1, errors.New("only Linux can make a process not dumpable (prctl)")
}
