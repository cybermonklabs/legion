package main

import (
	"bytes"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fault"
)

const (
	placeRoleInit = "role-init"
	placeNested   = "nested"
)

type nsID struct{ dev, ino uint64 }

func nsOfPath(path string) (nsID, error) {
	var stat unix.Stat_t
	if err := unix.Stat(path, &stat); err != nil {
		return nsID{}, err
	}
	return nsID{dev: uint64(stat.Dev), ino: stat.Ino}, nil
}

func nsOfFile(file *os.File) (nsID, error) {
	var stat unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &stat); err != nil {
		return nsID{}, err
	}
	return nsID{dev: uint64(stat.Dev), ino: stat.Ino}, nil
}

func procStat(path string) (state byte, parent int, ok bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, 0, false
	}
	end := bytes.LastIndexByte(raw, ')')
	if end < 0 {
		return 0, 0, false
	}
	fields := strings.Fields(string(raw[end+1:]))
	if len(fields) < 2 || fields[0] == "" {
		return 0, 0, false
	}
	parent, err = strconv.Atoi(fields[1])
	return fields[0][0], parent, err == nil
}

func liveState(state byte) bool { return state != 'Z' && state != 'X' }

func userNamespaceLink(pid int) (string, bool) {
	dir := "/proc/" + strconv.Itoa(pid)
	state, _, ok := procStat(dir + "/stat")
	if !ok {
		return "", false
	}
	if liveState(state) {
		return dir + "/ns/user", true
	}
	tasks, err := os.ReadDir(dir + "/task")
	if err != nil {
		return "", false
	}
	for _, task := range tasks {
		if state, _, ok := procStat(dir + "/task/" + task.Name() + "/stat"); ok && liveState(state) {
			return dir + "/task/" + task.Name() + "/ns/user", true
		}
	}
	return "", false
}

func ownPIDs() map[int]bool {
	known := map[int]bool{}
	for pid := os.Getpid(); pid > 0 && !known[pid]; {
		known[pid] = true
		_, parent, ok := procStat("/proc/" + strconv.Itoa(pid) + "/stat")
		if !ok {
			break
		}
		pid = parent
	}
	return known
}

func procPIDs() ([]int, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var pids []int
	for _, entry := range fault.ProcEntries(entries) {
		if pid, err := strconv.Atoi(entry.Name()); err == nil {
			pids = append(pids, pid)
		}
	}
	return pids, nil
}

func countContainer(known map[int]bool) int {
	pids, err := procPIDs()
	if err != nil {
		return -1
	}
	count := 0
	for _, pid := range pids {
		if _, live := userNamespaceLink(pid); live && !known[pid] {
			count++
		}
	}
	return count
}

func peakContainer(known map[int]bool, stop <-chan struct{}) int {
	ticks := time.NewTicker(sampleEvery)
	defer ticks.Stop()
	peak := 0
	for {
		peak = max(peak, countContainer(known))
		select {
		case <-stop:
			return peak
		case <-ticks.C:
		}
	}
}

type process struct {
	PID     int    `json:"pid"`
	Comm    string `json:"comm"`
	Cmdline string `json:"cmdline"`
	Place   string `json:"place,omitempty"`
	Error   string `json:"error,omitempty"`
}

func describe(pid int) process {
	p := process{PID: pid}
	dir := "/proc/" + strconv.Itoa(pid)
	if comm, err := os.ReadFile(dir + "/comm"); err == nil {
		p.Comm = strings.TrimSpace(string(comm))
	}
	if cmdline, err := os.ReadFile(dir + "/cmdline"); err == nil {
		p.Cmdline = strings.TrimSpace(strings.ReplaceAll(string(cmdline), "\x00", " "))
	}
	return p
}

type namespaces struct{ own, role nsID }

type censusRecord struct {
	Role      int       `json:"role"`
	Container int       `json:"container"`
	Processes []process `json:"processes,omitempty"`
	Others    []process `json:"others,omitempty"`
	Unread    []process `json:"unread,omitempty"`
	Error     string    `json:"error,omitempty"`
}

func takeCensus(known map[int]bool, ns namespaces, detailed bool) censusRecord {
	var census censusRecord
	pids, err := procPIDs()
	if err != nil {
		census.Error = fmt.Sprintf("list /proc: %v", err)
		census.Role, census.Container = -1, -1
		return census
	}
	for _, pid := range pids {
		if known[pid] {
			continue
		}
		link, live := userNamespaceLink(pid)
		if !live {
			continue
		}
		id, err := nsOfPath(link)
		switch {
		case err != nil && fault.ProcError(fault.ProcAlive, err).Class == fault.Gone:
			continue
		case err != nil:
			census.Container++
			if detailed {
				p := describe(pid)
				p.Error = err.Error()
				census.Unread = append(census.Unread, p)
			}
			continue
		}
		census.Container++
		place := placeNested
		switch {
		case id == ns.own:
			if detailed {
				census.Others = append(census.Others, describe(pid))
			}
			continue
		case ns.role != (nsID{}) && id == ns.role:
			place = placeRoleInit
		}
		census.Role++
		if detailed {
			p := describe(pid)
			p.Place = place
			census.Processes = append(census.Processes, p)
		}
	}
	return census
}

type peakRecord struct {
	Role      int `json:"role"`
	Container int `json:"container"`
}

func samplePeak(known map[int]bool, ns namespaces, stop <-chan struct{}) peakRecord {
	ticks := time.NewTicker(sampleEvery)
	defer ticks.Stop()
	var peak peakRecord
	for {
		census := takeCensus(known, ns, false)
		peak = peakRecord{Role: max(peak.Role, census.Role), Container: max(peak.Container, census.Container)}
		select {
		case <-stop:
			return peak
		case <-ticks.C:
		}
	}
}
