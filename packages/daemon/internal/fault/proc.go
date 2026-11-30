package fault

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ProcBoundary identifies the kernel's process reads, probes, waits and signals.
const ProcBoundary Boundary = "proc"

const (
	// ProcRead is the volume guard's rule for refused reads of a process.
	ProcRead Op = "proc_read"
	// ProcScan covers the memory guard's scan reads.
	ProcScan Op = "proc_scan"
	// ProcAlive covers /proc liveness reads and Wait4.
	ProcAlive Op = "proc_alive"
	// ProcSignal covers raw kills (including signal-zero probes), process-handle
	// signals and pidfd operations.
	ProcSignal Op = "proc_signal"
)

// ProcScanClass classifies a failed memory-guard scan read.
//
// For a scan read, only an error matching fs.ErrNotExist is Gone. A missing
// stat or smaps can be skipped, but a failed exe or ns/pid read needs a stat
// reread even on ENOENT. On Linux a leader can exit and lose its exe link
// while its other threads still hold memory; treating that ENOENT as death
// dropped a live process without logging it (INFRA-3531 plan version 31).
// A process can also exit between reads, and gVisor can answer EACCES for a
// zombie's exe. The scan checks the stat for exit or PID reuse before it
// counts a failed link read, or a smaps failure other than ENOENT, as unread.
func ProcScanClass(err error) Class {
	if errors.Is(err, fs.ErrNotExist) {
		return Gone
	}
	return Transient
}

// ProcError sorts a failed /proc liveness read (ProcAlive) or pidfd operation
// (ProcSignal). The kernel call matters: a wait can say ECHILD, and a process
// handle can say os.ErrProcessDone, but neither is evidence from a /proc read.
//
// For a liveness read, ENOENT means the process's directory has been reaped
// and ESRCH can arrive while the entry lingers. Anything else is a host
// failure, not evidence about the process. A readable zombie can still have
// its original start time until reaped; the guest memory watch checks that
// time separately.
//
// For a pidfd operation, lack of pidfd support stops the memory guard, even
// when the error also matches ESRCH. ESRCH alone lets it decide again; any
// other failure is noted against this process.
func ProcError(op Op, err error) *Error {
	if err == nil {
		return nil
	}
	class, code := Transient, UnknownCode
	switch op {
	case ProcAlive, ProcSignal:
		switch {
		case op == ProcSignal && errors.Is(err, errors.ErrUnsupported):
			class, code = Permanent, ProcUnsupported
		case op == ProcAlive && errors.Is(err, fs.ErrNotExist):
			class, code = Gone, "ENOENT"
		case errors.Is(err, syscall.ESRCH):
			class, code = Gone, "ESRCH"
		default:
			return procPermissionError(op, err)
		}
	}
	return &Error{Boundary: ProcBoundary, Op: op, Class: class, Code: code, Err: err}
}

// ProcUnsupported is the policy code for a kernel without pidfd support.
const ProcUnsupported = "unsupported"

// ProcWaitError sorts Wait4 for the launcher, subreaper and repository cache.
// ECHILD means absent from this caller's children, not absent from /proc.
// ESRCH says the process is gone. EINTR leaves this pass to use Wait4's pid
// result and keep going, just as on success; every other error ends the pass.
func ProcWaitError(err error) *Error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, syscall.ECHILD):
		return &Error{ProcBoundary, ProcAlive, Gone, "ECHILD", err}
	case errors.Is(err, syscall.ESRCH):
		return &Error{ProcBoundary, ProcAlive, Gone, "ESRCH", err}
	case errors.Is(err, syscall.EINTR):
		return nil
	default:
		return procPermissionError(ProcAlive, err)
	}
}

// ProcKillError sorts a raw kill, including a signal-zero group probe. Only
// ESRCH proves the group is gone; every other error leaves that unproved.
// An exec.Cmd.Cancel maps Gone to os.ErrProcessDone so a command that finished
// before Cancel ran keeps its own exit rather than a cancellation failure.
func ProcKillError(err error) *Error {
	if err == nil {
		return nil
	}
	if errors.Is(err, syscall.ESRCH) {
		return &Error{ProcBoundary, ProcSignal, Gone, "ESRCH", err}
	}
	return procPermissionError(ProcSignal, err)
}

// ProcHandleSignalError also treats a reaped os.Process handle as gone. The
// handle reaches nothing then, while its numeric pid could reach another role.
func ProcHandleSignalError(err error) *Error {
	if errors.Is(err, os.ErrProcessDone) {
		return &Error{ProcBoundary, ProcSignal, Gone, "process_done", err}
	}
	return ProcKillError(err)
}

func procPermissionError(op Op, err error) *Error {
	switch {
	case errors.Is(err, syscall.EPERM):
		return &Error{ProcBoundary, op, Permanent, "EPERM", err}
	case errors.Is(err, syscall.EACCES):
		return &Error{ProcBoundary, op, Permanent, "EACCES", err}
	default:
		return Unknown(ProcBoundary, op, err)
	}
}

// ProcProbeExists reports whether a signal-zero probe proves a process exists.
// EPERM proves existence but is not permission to signal it.
func ProcProbeExists(err error) bool {
	return err == nil || errors.Is(err, syscall.EPERM)
}

// ProcSignalEachError sorts a broadcast's individual calls to kill. Like
// kill(-1), the broadcast passes over processes that are gone or that it may
// not signal, and ends on any other error.
func ProcSignalEachError(err error) *Error {
	classified := ProcKillError(err)
	if classified != nil && classified.Code == "EPERM" {
		return nil
	}
	return classified
}

// ProcStat is the part of /proc/<pid>/stat that the volume guard reads.
type ProcStat struct {
	Name    string
	State   byte
	Flags   uint64
	Threads int
}

// ParseProcStat reads fields 3, 9 and 20 after the last ')'. A process name can
// contain parentheses, whitespace and lines that look like /proc/status fields.
func ParseProcStat(raw []byte) (ProcStat, error) {
	line := string(raw)
	open, close := strings.IndexByte(line, '('), strings.LastIndexByte(line, ')')
	if open < 0 || close <= open || close+1 >= len(line) || line[close+1] != ' ' {
		return ProcStat{}, errors.New("proc stat: missing process name or field separator")
	}
	if pid, err := strconv.Atoi(strings.TrimSpace(line[:open])); err != nil || pid <= 0 {
		return ProcStat{}, errors.New("proc stat: invalid pid")
	}
	stat := ProcStat{Name: line[open+1 : close]}
	fields := strings.Fields(line[close+1:])
	if len(fields) < 18 || len(fields[0]) != 1 {
		return stat, errors.New("proc stat: missing or invalid state, flags or thread count")
	}
	stat.State = fields[0][0]
	flags, flagErr := strconv.ParseUint(fields[6], 10, 64)
	threads, threadErr := strconv.Atoi(fields[17])
	if flagErr != nil || threadErr != nil || threads < 1 {
		return stat, errors.New("proc stat: invalid flags or thread count")
	}
	stat.Flags, stat.Threads = flags, threads
	return stat, nil
}

// ProcReadClock supplies a clock for the bounded wait. Nil fields use the real clock.
type ProcReadClock struct {
	Now   func() time.Time
	Sleep func(time.Duration)
}

const (
	pfExiting    = 0x4
	procExitWait = 100 * time.Millisecond
	procExitPoll = 5 * time.Millisecond
)

// ProcReadError sorts a refused volume-guard read of a process in dir.
// A process that exited under the pass is no refusal: its paths went with it.
// Linux can answer ENOENT for the whole directory and ESRCH for a file in it.
// A descriptor closed between listing and readlink can also answer ENOENT;
// the other reads can still find paths.
// The guard records at most the first refusal of each process.
//
// gVisor answers EACCES from cwd on a zombie and from exe once a dying process
// releases its memory, before it releases its files (dispatch://INFRA-5686/spec#b-r1).
// For errors other than ENOENT and ESRCH, check stat under dir: a one-thread
// zombie or dead task holds no files, but an exiting task can still hold them.
// A missing stat file in a directory that still exists is not proof of death.
func ProcReadError(dir string, err error, clock ProcReadClock) *Error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return &Error{ProcBoundary, ProcRead, Gone, "ENOENT", err}
	case errors.Is(err, syscall.ESRCH):
		return &Error{ProcBoundary, ProcRead, Gone, "ESRCH", err}
	}
	if clock.Now == nil {
		clock.Now = time.Now
	}
	if clock.Sleep == nil {
		clock.Sleep = time.Sleep
	}
	deadline := clock.Now().Add(procExitWait)
	statPath := filepath.Join(dir, "stat")
	var stat ProcStat
	var statErr error
	for {
		raw, readErr := os.ReadFile(statPath)
		if readErr != nil {
			if _, dirErr := os.Stat(dir); errors.Is(dirErr, fs.ErrNotExist) {
				return &Error{ProcBoundary, ProcRead, Gone, "ENOENT", err}
			}
			statErr = readErr
		} else {
			stat, statErr = ParseProcStat(raw)
		}
		if statErr == nil && (stat.State == 'Z' || stat.State == 'X') && stat.Threads == 1 {
			return &Error{ProcBoundary, ProcRead, Gone, "exited", err}
		}
		if statErr != nil || stat.Flags&pfExiting == 0 || stat.State == 'Z' {
			break
		}
		left := deadline.Sub(clock.Now())
		if left <= 0 {
			break
		}
		clock.Sleep(min(procExitPoll, left))
	}
	code := "read_refused"
	switch {
	case errors.Is(err, syscall.EACCES):
		code = "EACCES"
	case errors.Is(err, syscall.EPERM):
		code = "EPERM"
	}
	name, state, threads := stat.Name, string(stat.State), strconv.Itoa(stat.Threads)
	if statErr != nil {
		if name == "" {
			name = "unknown"
		}
		if stat.State == 0 {
			state = "unknown"
		}
		if stat.Threads == 0 {
			threads = "unknown"
		}
	}
	refusal := fmt.Errorf("process %s %q (state=%s, threads=%s): %w", filepath.Base(dir), name, state, threads, err)
	return &Error{ProcBoundary, ProcRead, Permanent, code, refusal}
}

// procOperations lists the process rules and the recipient of their permanent failures.
func procOperations() []Operation {
	return []Operation{
		{ProcBoundary, ProcRead, Log, []KnownError{
			{"ENOENT or ESRCH on the read, Z or X with one thread, or missing process directory", Gone},
			{"alive, still exiting after the wait, multiple threads or unreadable stat after a refused read", Permanent},
		}},
		{ProcBoundary, ProcScan, Log, []KnownError{
			{"read error matching fs.ErrNotExist", Gone},
		}},
		{ProcBoundary, ProcAlive, Log, []KnownError{
			{"ENOENT or ESRCH on a read; ECHILD or ESRCH on a wait", Gone},
			{"permission prevents a read (EPERM or EACCES)", Permanent},
		}},
		{ProcBoundary, ProcSignal, Log, []KnownError{
			{"ESRCH or process handle done", Gone}, {"EPERM, EACCES or missing pidfd support", Permanent},
		}},
	}
}
