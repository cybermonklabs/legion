package executor

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"syscall"
	"time"

	"github.com/google/uuid"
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

// Record is `<executor dir>/<session>/<call>.json`, the executor's account of one call, which
// outlives every process that wrote it. Supervisor is toolwrap's pid and PID the tool's, which is
// also its process group; each start is the process's start time in clock ticks since boot
// (/proc/<pid>/stat field 22), so a pid the kernel gave to another process is never taken for
// the call's. Reported is set once the call's result is in the log.
type Record struct {
	State           State     `json:"state"`
	Session         uuid.UUID `json:"session"`
	Call            string    `json:"call"`
	Epoch           int64     `json:"epoch"`
	Supervisor      int       `json:"supervisor_pid,omitempty"`
	SupervisorStart uint64    `json:"supervisor_start,omitempty"`
	PID             int       `json:"pid,omitempty"`
	PGID            int       `json:"pgid,omitempty"`
	Start           uint64    `json:"start,omitempty"`
	Output          string    `json:"output_path"`
	DeadlineAt      time.Time `json:"deadline_at,omitzero"`
	ExitCode        *int      `json:"exit_code,omitempty"`
	Signal          string    `json:"signal,omitempty"`
	Ended           Ending    `json:"ended,omitempty"`
	Reported        bool      `json:"reported,omitempty"`
}

// callID is the form of a call id the executor names files after. Providers' call ids
// (call_…, toolu_…) fit it; one that does not is refused, since it would name a path outside
// the session's directory or another call's file.
var callID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

func validCall(call string) error {
	if !callID.MatchString(call) {
		return fmt.Errorf("executor: call id %q is not 1 to 128 of A-Z, a-z, 0-9, _ and -", call)
	}
	return nil
}

func sessionDir(dir string, session uuid.UUID) string {
	return filepath.Join(dir, session.String())
}

func recordPath(dir string, session uuid.UUID, call string) string {
	return filepath.Join(sessionDir(dir, session), call+".json")
}

func outputPath(dir string, session uuid.UUID, call string) string {
	return filepath.Join(sessionDir(dir, session), call+".out")
}

func stdinPath(dir string, session uuid.UUID, call string) string {
	return filepath.Join(sessionDir(dir, session), call+".in")
}

func logPath(dir string, session uuid.UUID, call string) string {
	return filepath.Join(sessionDir(dir, session), call+".log")
}

// readRecord reads the record at path; a missing record is (nil, nil).
func readRecord(path string) (*Record, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("executor: read record: %w", err)
	}
	var rec Record
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, fmt.Errorf("executor: record %s: %w", path, err)
	}
	return &rec, nil
}

// writeRecord replaces the record at path whole, through a rename, so a reader in another process
// sees the old record or the new one and never a part of either.
func writeRecord(path string, rec *Record) error {
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("executor: write record: %w", err)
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
		return fmt.Errorf("executor: write record: %w", err)
	}
	return nil
}

func removeFile(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// startTime is pid's start time in clock ticks since boot, and whether pid names a live process:
// false for no process and for a zombie, whose exit only awaits its parent's wait.
func startTime(pid int) (uint64, bool) {
	if pid <= 0 {
		return 0, false
	}
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, false
	}
	// The command name, field 2, is in parentheses and may hold spaces and parentheses itself, so
	// the fields after it are counted from the last closing parenthesis.
	end := bytes.LastIndexByte(data, ')')
	if end < 0 {
		return 0, false
	}
	fields := bytes.Fields(data[end+1:])
	// fields[0] is field 3, the state; field 22, the start time, is fields[19].
	if len(fields) < 20 || fields[0][0] == 'Z' || fields[0][0] == 'X' {
		return 0, false
	}
	start, err := strconv.ParseUint(string(fields[19]), 10, 64)
	if err != nil {
		return 0, false
	}
	return start, true
}

// alive reports whether pid is the live process that started at start.
func alive(pid int, start uint64) bool {
	now, ok := startTime(pid)
	return ok && start != 0 && now == start
}

// groupGone reports whether no process of the group pgid is left, a zombie included.
func groupGone(pgid int) bool {
	return errors.Is(syscall.Kill(-pgid, 0), syscall.ESRCH)
}

// stopGroup ends the process group pgid: SIGTERM, then grace for it to leave, then SIGKILL to
// whatever is left. It returns once the group is gone or bound has passed since the SIGKILL.
func stopGroup(pgid int, grace, bound time.Duration) {
	if pgid <= 0 {
		return
	}
	if errors.Is(syscall.Kill(-pgid, syscall.SIGTERM), syscall.ESRCH) {
		return
	}
	if waitFor(grace, func() bool { return groupGone(pgid) }) {
		return
	}
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
	waitFor(bound, func() bool { return groupGone(pgid) })
}

// pollEvery is how often a wait on another process's state asks again. Records and /proc offer
// no notification across a restart of this process, so these waits poll.
const pollEvery = 20 * time.Millisecond

// waitFor asks done every pollEvery until it holds or d has passed, and reports whether it held.
func waitFor(d time.Duration, done func() bool) bool {
	for deadline := time.Now().Add(d); ; time.Sleep(pollEvery) {
		if done() {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
	}
}
