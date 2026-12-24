package toolwrap

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/fault"
)

// State is where a call's record stands. The executor writes a starting record before the fenced
// tool_started; toolwrap fills it, makes it running just before it releases the tool, and exited
// once the tool's leader ended.
type State string

const (
	StateStarting State = "starting"
	StateRunning  State = "running"
	StateExited   State = "exited"
)

// Ending is why an exited call ended, beside its exit status: a Kill, its deadline, the loss of
// its supervisor before it recorded the exit status, or an end before the tool was released, when
// toolwrap's standard input ended without the go line and the tool never ran.
type Ending string

const (
	EndedCancelled  Ending = "cancelled"
	EndedTimeout    Ending = "timeout"
	EndedLost       Ending = "lost"
	EndedNotStarted Ending = "not_started"
)

// ProcessRef identifies a process left in the tool's group after a failed stop.
type ProcessRef struct {
	PID   int    `json:"pid"`
	Start uint64 `json:"start"`
}

// Record is `<executor dir>/<session>/<call>.json`, the executor's account of one call, which
// outlives every process that wrote it. Supervisor is toolwrap's pid and PID the tool's, which is
// also its process group; each start is the process's start time in clock ticks since boot
// (/proc/<pid>/stat field 22), so a pid the kernel gave to another process is never taken for
// the call's. The executor deletes a record once the log holds its call's result.
type Record struct {
	State            State               `json:"state"`
	Session          uuid.UUID           `json:"session"`
	Call             string              `json:"call"`
	File             bool                `json:"file,omitempty"`
	Epoch            int64               `json:"epoch"`
	Supervisor       int                 `json:"supervisor_pid,omitempty"`
	SupervisorStart  uint64              `json:"supervisor_start,omitempty"`
	PID              int                 `json:"pid,omitempty"`
	PGID             int                 `json:"pgid,omitempty"`
	Start            uint64              `json:"start,omitempty"`
	Output           string              `json:"output_path"`
	DeadlineAt       time.Time           `json:"deadline_at,omitzero"`
	ExitCode         *int                `json:"exit_code,omitempty"`
	Signal           string              `json:"signal,omitempty"`
	Ended            Ending              `json:"ended,omitempty"`
	RunNS            int64               `json:"run_ns,omitempty"`
	GroupStopped     bool                `json:"group_stopped,omitempty"`
	GroupRemaining   []ProcessRef        `json:"group_remaining,omitempty"`
	OutputIncomplete bool                `json:"output_incomplete,omitempty"`
	Namespace        bool                `json:"namespace,omitempty"`
	Background       []BackgroundProcess `json:"background,omitempty"`
	Published        bool                `json:"published,omitempty"`
}

// ErrMalformedRecord means the record exists but cannot name a process or result reliably.
var ErrMalformedRecord = errors.New("toolwrap: malformed record")

// ReadRecord reads the record at path; a missing record is (nil, nil).
func ReadRecord(path string) (*Record, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("toolwrap: read record: %w", err)
	}
	var rec Record
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, fmt.Errorf("%w %s: %w", ErrMalformedRecord, path, err)
	}
	return &rec, nil
}

// WriteRecord replaces the record at path whole, through a rename, so a reader in another process
// sees the old record or the new one and never a part of either. It does not sync: records may
// live on tmpfs, and a host that loses power can leave a record old, missing or unreadable, which
// recovery settles as a call that may have run or whose exit status is unknown.
func WriteRecord(path string, rec *Record) error {
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("toolwrap: write record: %w", err)
	}
	_, err = tmp.Write(data)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("toolwrap: write record: %w", err)
	}
	return nil
}

// RemoveFile removes path; a path already gone is no error.
func RemoveFile(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// StartTime is pid's start time in clock ticks since boot, and whether pid names a live process:
// false for no process and for a zombie, whose exit only awaits its parent's wait.
func StartTime(pid int) (uint64, bool) {
	fields := liveProcessFields(pid)
	if fields == nil {
		return 0, false
	}
	start, err := strconv.ParseUint(string(fields[19]), 10, 64)
	return start, err == nil
}

func liveProcessFields(pid int) [][]byte {
	if pid <= 0 {
		return nil
	}
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return nil
	}
	// The command name, field 2, is in parentheses and may hold spaces and parentheses itself, so
	// the fields after it are counted from the last closing parenthesis.
	end := bytes.LastIndexByte(data, ')')
	if end < 0 {
		return nil
	}
	fields := bytes.Fields(data[end+1:])
	// fields[0] is field 3, the state; field 22, the start time, is fields[19].
	if len(fields) < 20 || fields[0][0] == 'Z' || fields[0][0] == 'X' {
		return nil
	}
	return fields
}

// Alive reports whether pid is the live process that started at start.
func Alive(pid int, start uint64) bool {
	now, ok := StartTime(pid)
	return ok && start != 0 && now == start
}

// GroupGone reports whether no process of the group pgid is left, a zombie included.
func GroupGone(pgid int) bool {
	if pgid <= 1 {
		return true
	}
	f := fault.ProcKillError(syscall.Kill(-pgid, 0))
	return f != nil && f.Class == fault.Gone
}

// StopGroup signals the process group pgid with SIGTERM, then SIGKILL if it has not gone
// by grace. It reports signaling failures. A group may still hold exited, unreaped children
// after bound; their presence is not a signaling failure.
func StopGroup(pgid int, grace, bound time.Duration) error {
	if pgid <= 1 {
		return fmt.Errorf("toolwrap: invalid process group %d", pgid)
	}
	if err := syscall.Kill(-pgid, syscall.SIGTERM); errors.Is(err, syscall.ESRCH) {
		return nil
	} else if err != nil {
		return fmt.Errorf("signal tool group %d with SIGTERM: %w", pgid, err)
	}
	if WaitFor(grace, func() bool { return GroupGone(pgid) }) {
		return nil
	}
	if err := syscall.Kill(-pgid, syscall.SIGKILL); errors.Is(err, syscall.ESRCH) {
		return nil
	} else if err != nil {
		return fmt.Errorf("signal tool group %d with SIGKILL: %w", pgid, err)
	}
	if !WaitFor(bound, func() bool { return GroupGone(pgid) }) {
		members, err := groupMembers(pgid, 0)
		if err != nil {
			return err
		}
		if len(members) != 0 {
			return fmt.Errorf("process group %d did not stop after SIGKILL", pgid)
		}
	}
	return nil
}

// pollEvery is how often a wait on another process's state asks again. Records and /proc offer
// no notification across a restart of this process, so these waits poll.
const pollEvery = 20 * time.Millisecond

// WaitFor asks done every pollEvery until it holds or d has passed, and reports whether it held.
func WaitFor(d time.Duration, done func() bool) bool {
	for deadline := time.Now().Add(d); ; time.Sleep(pollEvery) {
		if done() {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
	}
}
