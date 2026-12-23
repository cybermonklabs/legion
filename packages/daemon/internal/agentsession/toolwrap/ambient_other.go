//go:build !linux

package toolwrap

import (
	"errors"
	"os"
	"os/exec"
)

// startDroppingAmbient starts cmd. Ambient capabilities exist on Linux only, so there are none to
// drop here.
func startDroppingAmbient(cmd *exec.Cmd) error {
	return cmd.Start()
}

// The record-reading executor only runs on Linux.
func waitToolLeader(_ int) error { return errors.ErrUnsupported }

func enterToolDirectory(dir string) error { return os.Chdir(dir) }

func adoptToolChildren() error { return nil }
func waitToolGroup(_ int) error { return nil }
