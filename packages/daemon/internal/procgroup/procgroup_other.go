//go:build !linux

package procgroup

import "syscall"

func leaderExited(int) bool { return false }

func onlyGroupRefuses(*syscall.SysProcAttr) bool { return false }
