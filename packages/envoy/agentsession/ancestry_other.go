//go:build !linux && !darwin

package agentsession

import (
	"errors"
	"runtime"
)

// ProcessAncestry cannot read a process's ancestry on this system.
func ProcessAncestry() ([]Process, error) {
	return nil, errors.New("this program reads no process ancestry on " + runtime.GOOS)
}
