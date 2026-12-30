//go:build !linux

package claudebridge

import "os/exec"

func setParentDeathSignal(*exec.Cmd) {}
