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
	// ProcRead carries launcher.procProcess.refuse, with the stat check of the volume guard rule.
	ProcRead Op = "proc_read"
	// ProcAlive carries registry.Alive, tmux.processGone, procgroup.groupOutlivedGrace,
	// the launcher, subreaper and repocache Wait4 rules, and memoryguard.Guest.gone.
	ProcAlive Op = "proc_alive"
	// ProcSignal carries the launcher and procgroup signal rules and memoryguard.Guard.killFailed.
	ProcSignal Op = "proc_signal"
)

// ProcError sorts errors from a process probe, wait or signal. For a volume
// guard read, use ProcReadError: an errno alone cannot prove the process is gone.
// Gone for ECHILD means absent from the caller's children, not absent from /proc.
func ProcError(op Op, err error) *Error {
	if err == nil {
		return nil
	}
	class, code := Transient, UnknownCode
	switch op {
	case ProcAlive, ProcSignal:
		switch {
		case op == ProcSignal && errors.Is(err, errors.ErrUnsupported):
			class, code = Permanent, "unsupported"
		case errors.Is(err, syscall.ESRCH):
			class, code = Gone, "ESRCH"
		case op == ProcAlive && errors.Is(err, fs.ErrNotExist):
			class, code = Gone, "ENOENT"
		case op == ProcAlive && errors.Is(err, syscall.ECHILD):
			class, code = Gone, "ECHILD"
		case op == ProcAlive && errors.Is(err, syscall.EINTR):
			code = "EINTR"
		case op == ProcSignal && errors.Is(err, os.ErrProcessDone):
			class, code = Gone, "process_done"
		case errors.Is(err, syscall.EPERM):
			class, code = Permanent, "EPERM"
		case errors.Is(err, syscall.EACCES):
			class, code = Permanent, "EACCES"
		}
	}
	return &Error{Boundary: ProcBoundary, Op: op, Class: class, Code: code, Err: err}
}

// ProcProbeExists carries registry.Alive and workspace.codegraph's signal-zero
// rules. EPERM proves a process exists but is not permission to signal it.
func ProcProbeExists(err error) bool {
	return err == nil || errors.Is(err, syscall.EPERM)
}

// ProcSignalEachError carries launcher.signalEach's broadcast semantics: skip
// processes the caller may not signal, just as kill(-1) does.
func ProcSignalEachError(err error) *Error {
	if errors.Is(err, syscall.EPERM) {
		return nil
	}
	return ProcError(ProcSignal, err)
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

// ProcReadError sorts a refused volume-guard read of a process in dir. The
// caller passes the first error of any of the guard's six reads. Only stat, or
// the disappearance of dir itself, can prove that no process holds files.
// A missing stat file in a directory that still exists is not proof of death.
func ProcReadError(dir string, err error, clock ProcReadClock) *Error {
	if err == nil {
		return nil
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
		var raw []byte
		raw, statErr = os.ReadFile(statPath)
		if statErr == nil {
			stat, statErr = ParseProcStat(raw)
		}
		if statErr == nil && (stat.State == 'Z' || stat.State == 'X') && stat.Threads == 1 {
			return &Error{ProcBoundary, ProcRead, Gone, "exited", err}
		}
		if _, dirErr := os.Stat(dir); errors.Is(dirErr, fs.ErrNotExist) {
			return &Error{ProcBoundary, ProcRead, Gone, "ENOENT", err}
		}
		if statErr != nil || stat.Flags&pfExiting == 0 || stat.State == 'Z' {
			break
		}
		left := deadline.Sub(clock.Now())
		if left <= 0 {
			break
		}
		clock.Sleep(min(procExitPoll, left))
		if clock.Now().After(deadline) {
			break
		}
	}
	code := "read_refused"
	switch {
	case errors.Is(err, syscall.EACCES):
		code = "EACCES"
	case errors.Is(err, syscall.EPERM):
		code = "EPERM"
	case errors.Is(err, syscall.ESRCH):
		code = "ESRCH"
	case errors.Is(err, fs.ErrNotExist):
		code = "ENOENT"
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
			{"Z or X with one thread, or missing process directory", Gone},
			{"alive, still exiting after the wait, multiple threads or unreadable stat after a refused read", Permanent},
		}},
		{ProcBoundary, ProcAlive, Log, []KnownError{
			{"ESRCH, missing proc entry, or ECHILD from wait", Gone},
			{"permission prevents a read (EPERM or EACCES)", Permanent}, {"wait interrupted (EINTR)", Transient},
		}},
		{ProcBoundary, ProcSignal, Log, []KnownError{
			{"ESRCH or process handle done", Gone}, {"EPERM, EACCES or missing pidfd support", Permanent},
		}},
	}
}
