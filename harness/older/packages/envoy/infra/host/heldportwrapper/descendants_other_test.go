//go:build !linux

package main

import (
	"fmt"
	"runtime"
	"testing"
)

func becomeSubreaper() {}

func reapOrphans(*testing.T) {}

func descendantsOf(int) ([]int, error) {
	return nil, fmt.Errorf("the held-port wrapper's tests read Linux's /proc, and this is %s", runtime.GOOS)
}
