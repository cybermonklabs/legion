//go:build !linux

package procgroup

import "os/exec"

func EndWithParent(*exec.Cmd) {}

func HoldExit(int) bool { return false }
