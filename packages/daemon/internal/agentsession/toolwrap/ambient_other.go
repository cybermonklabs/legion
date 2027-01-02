//go:build !linux

package toolwrap

import (
	"errors"
	"os"
	"os/exec"
	"time"
)

func startDroppingAmbient(cmd *exec.Cmd) error {
	return cmd.Start()
}

// StartWithoutAmbient starts the command; Linux ambient capabilities do not exist here.
func StartWithoutAmbient(cmd *exec.Cmd) error {
	return cmd.Start()
}

// The record-reading executor only runs on Linux.
func waitToolLeader(_ int) error { return errors.ErrUnsupported }

func enterToolDirectory(dir string) error { return os.Chdir(dir) }

func startInToolDirectory(_ string, _ func(string) (*exec.Cmd, error)) (*exec.Cmd, bool, error) {
	return nil, false, nil
}

func adoptToolChildren() error                         { return nil }
func finishToolGroup(_ *Record, _ time.Duration) error { return nil }
func StopExitedGroup(_ *Record, _ time.Duration) error { return errors.ErrUnsupported }
func groupMembers(_, _ int) ([]ProcessRef, error)      { return nil, errors.ErrUnsupported }
