//go:build !linux

package toolwrap

import (
	"errors"
	"os/exec"
	"time"
)

func startDroppingAmbient(cmd *exec.Cmd) error {
	return cmd.Start()
}

func startDroppingInheritable(cmd *exec.Cmd) error {
	return cmd.Start()
}

func waitToolLeader(_ int) error { return errors.ErrUnsupported }

func startInToolDirectory(_ string, _ func(string) (*exec.Cmd, error)) (*exec.Cmd, bool, error) {
	return nil, false, nil
}

func adoptToolChildren() error                         { return nil }
func finishToolGroup(_ *Record, _ time.Duration) error { return nil }
func StopExitedGroup(_ *Record, _ time.Duration) error { return errors.ErrUnsupported }
func groupMembers(_, _ int) ([]ProcessRef, error)      { return nil, errors.ErrUnsupported }
