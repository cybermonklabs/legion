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
	self, err := readStat("self")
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
	self, err := readStat("self")
	if err != nil {
		return false, err
	}
	if self.session == 0 || self.session == self.pid {
		return false, nil
	}
	leader, err := readProcStat(self.session)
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

func readProcStat(pid int) (procStat, error) { return readStat(strconv.Itoa(pid)) }

func readStat(name string) (procStat, error) {
	path := "/proc/" + name + "/stat"
	data, err := os.ReadFile(path)
	if err != nil {
		return procStat{}, err
	}
	start, end := bytes.IndexByte(data, ' '), bytes.LastIndexByte(data, ')')
	if start < 0 || end < start || end+2 > len(data) {
		return procStat{}, fmt.Errorf("read %s: no command name", path)
	}
	fields := bytes.Fields(data[end+2:])
	if len(fields) < 7 || len(fields[0]) != 1 {
		return procStat{}, fmt.Errorf("read %s: %q", path, data)
	}
	s := procStat{state: fields[0][0]}
	if s.pid, err = strconv.Atoi(string(data[:start])); err != nil {
		return procStat{}, fmt.Errorf("read %s: %w", path, err)
	}
	for i, field := range []*int{&s.ppid, &s.pgrp, &s.session} {
		if *field, err = strconv.Atoi(string(fields[i+1])); err != nil {
			return procStat{}, fmt.Errorf("read %s: %w", path, err)
		}
	}
	if s.flags, err = strconv.ParseUint(string(fields[6]), 10, 64); err != nil {
		return procStat{}, fmt.Errorf("read %s: %w", path, err)
	}
	return s, nil
}
