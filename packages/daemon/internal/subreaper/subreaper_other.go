//go:build !linux

package subreaper

import (
	"errors"
	"runtime"
)

func (g *Guard) Serve(func(format string, args ...any)) (func(), error) {
	return nil, errors.New("reaping orphans needs Linux's PR_SET_CHILD_SUBREAPER, and this is " + runtime.GOOS)
}
