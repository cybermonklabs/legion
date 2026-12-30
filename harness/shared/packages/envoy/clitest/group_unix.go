//go:build unix

package clitest

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
)

const groupPoll = 10 * time.Millisecond

func inOwnGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); !errors.Is(err, syscall.ESRCH) {
			return err
		}
		return os.ErrProcessDone
	}
}

func waitGroup(ctx context.Context, cmd *exec.Cmd) bool {
	group := -cmd.Process.Pid
	tick := time.NewTicker(groupPoll)
	defer tick.Stop()
	for {
		if err := syscall.Kill(group, 0); errors.Is(err, syscall.ESRCH) {
			return true
		}
		select {
		case <-ctx.Done():
			_ = syscall.Kill(group, syscall.SIGKILL)
			return false
		case <-tick.C:
		}
	}
}
