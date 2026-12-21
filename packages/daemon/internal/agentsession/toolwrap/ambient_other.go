//go:build !linux

package toolwrap

import "os/exec"

// startDroppingAmbient starts cmd. Ambient capabilities exist on Linux only, so there are none to
// drop here.
func startDroppingAmbient(cmd *exec.Cmd) error {
	return cmd.Start()
}
