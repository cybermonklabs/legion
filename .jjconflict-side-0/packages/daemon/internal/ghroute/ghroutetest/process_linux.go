//go:build linux

package ghroutetest

import (
	"os"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

func killRecordedHelper(pidFile, seconds string) {
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		return
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		return
	}
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return
	}
	defer unix.Close(fd)
	if !HelperRunning(pid, seconds) {
		return
	}
	_ = unix.PidfdSendSignal(fd, syscall.SIGKILL, nil, 0)
}
