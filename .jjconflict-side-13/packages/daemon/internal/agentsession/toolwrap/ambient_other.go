//go:build !linux

package toolwrap

import "os/exec"

func startDroppingAmbient(cmd *exec.Cmd) error {
	return cmd.Start()
}
