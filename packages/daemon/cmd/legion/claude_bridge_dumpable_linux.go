//go:build linux

package main

import (
	"fmt"

	"golang.org/x/sys/unix"
)

var dumpableAfterClearing = func() (int, error) {
	if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
		return -1, fmt.Errorf("prctl(PR_SET_DUMPABLE, 0): %w", err)
	}
	dumpable, err := unix.PrctlRetInt(unix.PR_GET_DUMPABLE, 0, 0, 0, 0)
	if err != nil {
		return -1, fmt.Errorf("prctl(PR_GET_DUMPABLE): %w", err)
	}
	return dumpable, nil
}
