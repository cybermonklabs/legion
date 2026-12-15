//go:build !linux

package ghroutetest

import "syscall"

func killRecordedHelper(pidFile, seconds string) {
	if pid, running := RecordedHelper(pidFile, seconds); running {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}
