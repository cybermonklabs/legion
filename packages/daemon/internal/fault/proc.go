package fault

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const ProcBoundary Boundary = "proc"

const (
	ProcRead   Op = "proc_read"
	ProcScan   Op = "proc_scan"
	ProcAlive  Op = "proc_alive"
	ProcSignal Op = "proc_signal"
)

func ProcScanClass(err error) Class {
	if r := matchRule(ProcScan, procRows[:], procInput{err: err}); r != nil {
		return r.class
	}
	return Transient
}

func ProcError(op Op, err error) *Error {
	if err == nil {
		return nil
	}
	switch op {
	case ProcAlive:
		return classifyProc(op, procLiveness, err)
	case ProcSignal:
		return classifyProc(op, procPidfd, err)
	default:
		return Unknown(ProcBoundary, op, err)
	}
}

const ProcUnsupported = "unsupported"

func ProcWaitError(err error) *Error {
	return classifyProc(ProcAlive, procWait, err)
}

func ProcEntries(entries []os.DirEntry) []os.DirEntry {
	return slices.CompactFunc(entries, func(a, b os.DirEntry) bool { return a.Name() == b.Name() })
}

func ProcNames(names []string) []string {
	slices.Sort(names)
	return slices.Compact(names)
}

func ProcDescendantWaitError(err error) *Error {
	return classifyProc(ProcAlive, procDescendantWait, err)
}

func ProcNamespaceParentError(err error) *Error {
	return classifyProc(ProcAlive, procNamespaceParent, err)
}

func ProcNamespaceLinkError(err error) *Error {
	return classifyProc(ProcAlive, procNamespaceLink, err)
}

func ProcKillError(err error) *Error {
	return classifyProc(ProcSignal, procKill, err)
}

func ProcHandleSignalError(err error) *Error {
	return classifyProc(ProcSignal, procHandle, err)
}

func classifyProc(op Op, call procCall, err error) *Error {
	if err == nil {
		return nil
	}
	return classifyRules(ProcBoundary, op, err, procRows[:], procInput{err: err, call: call})
}

func ProcProbeExists(err error) bool {
	return err == nil || errors.Is(err, syscall.EPERM)
}

func ProcSignalEachError(err error) *Error {
	return classifyProc(ProcSignal, procBroadcast, err)
}

type ProcStat struct {
	Name    string
	State   byte
	Flags   uint64
	Threads int
}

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

type ProcReadClock struct {
	Now   func() time.Time
	Sleep func(time.Duration)
}

const (
	pfExiting    = 0x4
	procExitWait = 100 * time.Millisecond
	procExitPoll = 5 * time.Millisecond
)

func ProcReadError(dir string, err error, clock ProcReadClock) *Error {
	if err == nil {
		return nil
	}
	evidence, stat, statErr := observeProcRead(dir, err, clock)
	f := classifyRules(ProcBoundary, ProcRead, err, procRows[:], procInput{err: err, read: evidence})
	if f.Class == Permanent {
		f.Err = procReadRefusal(dir, stat, statErr, err)
	}
	return f
}

func observeProcRead(dir string, err error, clock ProcReadClock) (procReadEvidence, ProcStat, error) {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return procEntryMissing, ProcStat{}, nil
	case errors.Is(err, syscall.ESRCH):
		return procEntryESRCH, ProcStat{}, nil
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
				return procEntryMissing, ProcStat{}, nil
			}
			statErr = readErr
		} else {
			stat, statErr = ParseProcStat(raw)
		}
		if statErr == nil && (stat.State == 'Z' || stat.State == 'X') && stat.Threads == 1 {
			return procSingleDeadThread, stat, nil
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
	return procReadUnproven, stat, statErr
}

func procReadRefusal(dir string, stat ProcStat, statErr, err error) error {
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
	return fmt.Errorf("process %s %q (state=%s, threads=%s): %w", filepath.Base(dir), name, state, threads, err)
}

type procCall uint8

const (
	procLiveness procCall = iota
	procWait
	procPidfd
	procKill
	procBroadcast
	procHandle
	procDescendantWait
	procNamespaceParent
	procNamespaceLink
)

type procReadEvidence uint8

const (
	procReadUnproven procReadEvidence = iota
	procEntryMissing
	procEntryESRCH
	procSingleDeadThread
)

type procInput struct {
	err  error
	call procCall
	read procReadEvidence
}

func procErrorIs(want error) func(procInput) bool {
	return func(in procInput) bool { return errors.Is(in.err, want) }
}

var procRows = [...]ruleRow[procInput]{
	{ProcRead, Log, []rule[procInput]{
		{
			input: "ENOENT on the read or missing process directory", class: Gone, code: "ENOENT",
			matches: func(in procInput) bool { return in.read == procEntryMissing },
		},
		{
			input: "ESRCH on the read", class: Gone, code: "ESRCH",
			matches: func(in procInput) bool { return in.read == procEntryESRCH },
		},
		{
			input: "Z or X with one thread", class: Gone, code: "exited",
			matches: func(in procInput) bool { return in.read == procSingleDeadThread },
		},
		{input: "EACCES", class: Permanent, matches: procErrorIs(syscall.EACCES)},
		{input: "EPERM", class: Permanent, matches: procErrorIs(syscall.EPERM)},
		{
			input: "other refused read without proof of exit", class: Permanent, code: "read_refused",
		},
	}},
	{ProcScan, Log, []rule[procInput]{
		{input: "read error matching fs.ErrNotExist", class: Gone, matches: procErrorIs(fs.ErrNotExist), code: "ENOENT"},
	}},
	{ProcAlive, Log, []rule[procInput]{
		{
			input: "ENOENT on a /proc liveness read or namespace link open", class: Gone, code: "ENOENT",
			matches: func(in procInput) bool {
				return (in.call == procLiveness || in.call == procNamespaceLink) && errors.Is(in.err, fs.ErrNotExist)
			},
		},
		{
			input: "ECHILD on a wait", class: Gone, code: "ECHILD",
			matches: func(in procInput) bool {
				return (in.call == procWait || in.call == procDescendantWait) && errors.Is(in.err, syscall.ECHILD)
			},
		},
		{
			input: "ESRCH except on a descendant wait", class: Gone, code: "ESRCH",
			matches: func(in procInput) bool { return in.call != procDescendantWait && errors.Is(in.err, syscall.ESRCH) },
		},
		{
			input: "EINTR on a wait",
			matches: func(in procInput) bool {
				return (in.call == procWait || in.call == procDescendantWait) && errors.Is(in.err, syscall.EINTR)
			},
		},
		{
			input: "ESRCH on a descendant wait", class: Transient, code: "ESRCH",
			matches: func(in procInput) bool { return in.call == procDescendantWait && errors.Is(in.err, syscall.ESRCH) },
		},
		{
			input:   "EPERM on a namespace parent read",
			matches: func(in procInput) bool { return in.call == procNamespaceParent && errors.Is(in.err, syscall.EPERM) },
		},
		{
			input:   "namespace link open matching fs.ErrPermission",
			matches: func(in procInput) bool { return in.call == procNamespaceLink && errors.Is(in.err, fs.ErrPermission) },
		},
		{input: "EPERM", class: Permanent, matches: procErrorIs(syscall.EPERM)},
		{input: "EACCES", class: Permanent, matches: procErrorIs(syscall.EACCES)},
	}},
	{ProcSignal, Log, []rule[procInput]{
		{
			input: "missing pidfd support", class: Permanent, code: ProcUnsupported,
			matches: func(in procInput) bool { return in.call == procPidfd && errors.Is(in.err, errors.ErrUnsupported) },
		},
		{
			input: "process handle done", class: Gone, code: "process_done",
			matches: func(in procInput) bool { return in.call == procHandle && errors.Is(in.err, os.ErrProcessDone) },
		},
		{input: "ESRCH", class: Gone, matches: procErrorIs(syscall.ESRCH)},
		{
			input:   "EPERM on a broadcast",
			matches: func(in procInput) bool { return in.call == procBroadcast && errors.Is(in.err, syscall.EPERM) },
		},
		{
			input: "EPERM", class: Permanent,
			matches: func(in procInput) bool { return in.call != procBroadcast && errors.Is(in.err, syscall.EPERM) },
		},
		{input: "EACCES", class: Permanent, matches: procErrorIs(syscall.EACCES)},
	}},
}

func procOperations() []Operation {
	return ruleOperations(ProcBoundary, procRows[:])
}
