//go:build !linux

package toolwrap

import (
	"errors"
	"os"
	"os/exec"
	"time"
)

// startDroppingAmbient starts cmd. Ambient capabilities exist on Linux only, so there are none to
// drop here.
func startDroppingAmbient(cmd *exec.Cmd) error {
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
