//go:build !linux

package paneuser

import (
	"context"
	"errors"
	"os/exec"
)

func watchExit(cmd *exec.Cmd) (exited <-chan struct{}, reap func() error) {
	done := make(chan struct{})
	var err error
	go func() {
		err = cmd.Wait()
		close(done)
	}()
	return done, func() error {
		<-done
		return err
	}
}

// EndSession ends nothing where there is no /proc to read a session from: every platform but
// Linux, where no pane user runs (watchExit).
func EndSession(context.Context, int) error {
	return errors.New("the end of a helper's session reads /proc, which only Linux has")
}
