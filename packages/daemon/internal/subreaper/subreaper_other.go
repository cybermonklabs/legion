//go:build !linux

package subreaper

import (
	"context"
	"errors"
	"runtime"
)

func (g *Guard) EndScope(context.Context) error {
	return errors.New("proving a child process scope ended needs a Linux subreaper")
}

func (g *Guard) Serve(func(format string, args ...any)) (func(), error) {
	return nil, errors.New("reaping orphans needs Linux's PR_SET_CHILD_SUBREAPER, and this is " + runtime.GOOS)
}

func (g *Guard) KillChildren(context.Context) error {
	return errors.New("stopping the worker's child processes needs Linux")
}
