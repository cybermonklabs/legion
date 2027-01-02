package procreap

import (
	"cmp"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fault/faultcore"
	"golang.org/x/sys/unix"
)

type Descendant struct {
	PID, Parent, Depth int
	Live               bool
}

func stat(root string, pid int) (string, int, bool) {
	data, err := os.ReadFile(root + "/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "", 0, false
	}
	end := strings.LastIndexByte(string(data), ')')
	if end < 0 {
		return "", 0, false
	}
	fields := strings.Fields(string(data[end+1:]))
	if len(fields) < 3 {
		return "", 0, false
	}
	parent, err := strconv.Atoi(fields[1])
	_, groupErr := strconv.Atoi(fields[2])
	return fields[0], parent, err == nil && groupErr == nil
}

func live(root string, pid int, state string) bool {
	if state != "Z" && state != "X" {
		return true
	}
	root += "/" + strconv.Itoa(pid) + "/task"
	tasks, err := os.ReadDir(root)
	if err != nil {
		return false
	}
	for _, task := range tasks {
		tid, err := strconv.Atoi(task.Name())
		if err != nil || tid == pid {
			continue
		}
		state, _, ok := stat(root, tid)
		if ok && state != "Z" && state != "X" {
			return true
		}
	}
	return false
}

// StartTime is pid's start time in clock ticks since boot, and whether pid names a live process:
// false for no process and for one whose every thread has exited. A process and a later one the
// kernel gave the same pid differ by this value.
func StartTime(pid int) (uint64, bool) {
	if pid <= 0 {
		return 0, false
	}
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, false
	}
	end := strings.LastIndexByte(string(data), ')')
	if end < 0 {
		return 0, false
	}
	fields := strings.Fields(string(data[end+1:]))
	if len(fields) < 20 || !live("/proc", pid, fields[0]) {
		return 0, false
	}
	start, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return 0, false
	}
	return start, true
}

// Alive reports whether pid is the live process that started at start.
func Alive(pid int, start uint64) bool {
	now, ok := StartTime(pid)
	return ok && start != 0 && now == start
}

func Descendants(self int) ([]Descendant, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, fmt.Errorf("list the role's processes: %w", err)
	}
	read := make(map[int]Descendant, len(entries))
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		state, parent, ok := stat("/proc", pid)
		if ok {
			read[pid] = Descendant{PID: pid, Parent: parent, Live: live("/proc", pid, state)}
		}
	}
	return descendantsIn(read, self), nil
}

func descendantsIn(read map[int]Descendant, self int) []Descendant {
	var found []Descendant
	for _, process := range read {
		at, depth := process.Parent, 1
		for ; at > 1 && at != self && depth <= len(read); depth++ {
			at = read[at].Parent
		}
		if at == self && process.PID != self {
			process.Depth = depth
			found = append(found, process)
		}
	}
	slices.SortFunc(found, func(a, b Descendant) int {
		return cmp.Or(cmp.Compare(a.Depth, b.Depth), cmp.Compare(a.PID, b.PID))
	})
	return found
}

func SignalDescendant(self, pid, steps int, sig syscall.Signal) error {
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		if f := faultcore.ProcError(faultcore.ProcSignal, err); f != nil && f.Class != faultcore.Gone {
			return fmt.Errorf("open role process %d: %w", pid, f.Err)
		}
		return nil
	}
	defer unix.Close(fd)
	if !descends("/proc", pid, self, steps) {
		return nil
	}
	if f := faultcore.ProcError(faultcore.ProcSignal, unix.PidfdSendSignal(fd, sig, nil, 0)); f != nil && f.Class != faultcore.Gone {
		return fmt.Errorf("signal role process %d: %w", pid, f.Err)
	}
	return nil
}

func descends(root string, pid, ancestor, steps int) bool {
	for at := pid; steps > 0; steps-- {
		_, parent, ok := stat(root, at)
		switch {
		case !ok:
			return false
		case parent == ancestor:
			return true
		case parent <= 1:
			return false
		}
		at = parent
	}
	return false
}

func SignalDescendants(self int, sig syscall.Signal) error {
	listed, err := Descendants(self)
	if err != nil {
		return err
	}
	var first error
	for _, process := range listed {
		if process.Live {
			if err := SignalDescendant(self, process.PID, len(listed)+1, sig); err != nil && first == nil {
				first = err
			}
		}
	}
	return first
}

func ReapDescendants(self int) (bool, error) {
	listed, err := Descendants(self)
	if err != nil {
		return false, err
	}
	remaining := false
	for _, process := range listed {
		if process.Parent == self && !process.Live {
			_, err := syscall.Wait4(process.PID, nil, syscall.WNOHANG, nil)
			if f := faultcore.ProcDescendantWaitError(err); f != nil && f.Class != faultcore.Gone {
				return false, fmt.Errorf("reap role process %d: %w", process.PID, f.Err)
			}
		}
		remaining = remaining || process.Live
	}
	return remaining, nil
}

func KillDescendants(self int, log func(string, ...any)) {
	for {
		listed, err := Descendants(self)
		if err != nil {
			log("role-init: %v", err)
			return
		}
		if len(listed) == 0 {
			return
		}
		for _, process := range listed {
			if process.Live {
				if err := SignalDescendant(self, process.PID, len(listed)+1, syscall.SIGKILL); err != nil {
					log("role-init: %v", err)
					return
				}
			}
		}
		if _, err := ReapDescendants(self); err != nil {
			log("role-init: %v", err)
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}
