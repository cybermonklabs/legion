//go:build !linux

package main

import "errors"

var dumpableAfterClearing = func() (int, error) {
	return -1, errors.New("only Linux can make a process not dumpable (prctl)")
}
