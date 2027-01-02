//go:build !linux

package clitest

import (
	"errors"
	"os/exec"
)

func isolate(_ *exec.Cmd, noRoute bool) error {
	if noRoute {
		return errors.New("a network namespace with no route needs Linux")
	}
	return nil
}
