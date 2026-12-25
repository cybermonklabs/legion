//go:build linux && (amd64 || arm64)

package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

const (
	ioctlGetTermios      = unix.TCGETS
	ioctlSetTermios      = unix.TCSETS
	ioctlSetTermiosFlush = unix.TCSETSF
)

var discardInput = func(fd int) error {
	return unix.IoctlSetInt(fd, unix.TCFLSH, unix.TCIFLUSH)
}

func processGroupOrphaned() (bool, error) {
	self, err := readProcStat(unix.Getpid())
	if err != nil {
		return false, err
	}
	for member := self; ; {
		parent, err := readProcStat(member.ppid)
		if err != nil || parent.pgrp != self.pgrp {
			if err == nil && parent.session == self.session {
				return false, nil
			}
			break
		}
		member = parent
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid == self.pid {
			continue
		}
		member, err := readProcStat(pid)
		if err != nil || member.pgrp != self.pgrp || member.state == 'Z' {
			continue
		}
		if parent, err := readProcStat(member.ppid); err == nil && parent.pgrp != self.pgrp && parent.session == self.session {
			return false, nil
		}
	}
	return true, nil
}

const pfExiting = 0x4

func sessionLeaderGone() (bool, error) {
	sid, err := unix.Getsid(0)
	if err != nil {
		return false, err
	}
	if sid == 0 || sid == unix.Getpid() {
		return false, nil
	}
	leader, err := readProcStat(sid)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ESRCH) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return leader.state == 'Z' || leader.state == 'X' || leader.flags&pfExiting != 0, nil
}

type procStat struct {
	pid, ppid, pgrp, session int
	state                    byte
	flags                    uint64
}

func readProcStat(pid int) (procStat, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return procStat{}, err
	}
	end := bytes.LastIndexByte(data, ')')
	if end < 0 || end+2 > len(data) {
		return procStat{}, fmt.Errorf("read /proc/%d/stat: no command name", pid)
	}
	fields := bytes.Fields(data[end+2:])
	if len(fields) < 7 || len(fields[0]) != 1 {
		return procStat{}, fmt.Errorf("read /proc/%d/stat: %q", pid, data)
	}
	s := procStat{pid: pid, state: fields[0][0]}
	for i, field := range []*int{&s.ppid, &s.pgrp, &s.session} {
		if *field, err = strconv.Atoi(string(fields[i+1])); err != nil {
			return procStat{}, fmt.Errorf("read /proc/%d/stat: %w", pid, err)
		}
	}
	if s.flags, err = strconv.ParseUint(string(fields[6]), 10, 64); err != nil {
		return procStat{}, fmt.Errorf("read /proc/%d/stat: %w", pid, err)
	}
	return s, nil
}
