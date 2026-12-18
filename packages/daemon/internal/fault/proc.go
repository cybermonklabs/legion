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

// ProcBoundary identifies the kernel's process reads, probes, waits and signals.
const ProcBoundary Boundary = "proc"

const (
	// ProcRead is the volume guard's rule for refused reads of a process.
	ProcRead Op = "proc_read"
	// ProcScan covers the memory guard's scan reads.
	ProcScan Op = "proc_scan"
	// ProcAlive covers /proc liveness reads, Wait4 and namespace reads.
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
// while its other threads still hold memory. Treating that ENOENT as death
// would drop a live process without logging it.
// A process can also exit between reads, and gVisor can answer EACCES for a
// zombie's exe. The scan checks the stat for exit or PID reuse before it
// counts a failed link read, or a smaps failure other than ENOENT, as unread.
func ProcScanClass(err error) Class {
	if r := matchRule(ProcScan, procRows[:], procInput{err: err}); r != nil {
		return r.class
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
	switch op {
	case ProcAlive:
		return classifyProc(op, procLiveness, err)
	case ProcSignal:
		return classifyProc(op, procPidfd, err)
	default:
		return Unknown(ProcBoundary, op, err)
	}
}

// ProcUnsupported is the policy code for a kernel without pidfd support.
const ProcUnsupported = "unsupported"

// ProcWaitError sorts Wait4 for the launcher, subreaper and repository cache.
// ECHILD means absent from this caller's children, not absent from /proc.
// ESRCH says the process is gone. EINTR leaves this pass to use Wait4's pid
// result and keep going, just as on success; every other error ends the pass.
func ProcWaitError(err error) *Error {
	return classifyProc(ProcAlive, procWait, err)
}

// ProcEntries is entries, os.ReadDir's listing of a /proc root, with each name once. gVisor's
// /proc names a pid more than once where one listing takes several getdents64 calls and the pids
// have gaps, and it leaves none out (google/gvisor#15504): a gVisor pod of 407 processes gave
// os.ReadDir 1,396 names. os.ReadDir sorts its listing, so each repeat sits beside the name it
// repeats. A reader that walks a whole listing takes it through this or ProcNames, so it counts,
// signals, waits on and reads each process once.
func ProcEntries(entries []os.DirEntry) []os.DirEntry {
	return slices.CompactFunc(entries, func(a, b os.DirEntry) bool { return a.Name() == b.Name() })
}

// ProcNames is names, os.File.Readdirnames' listing of a /proc root in the directory's own order,
// sorted and with each name once (ProcEntries).
func ProcNames(names []string) []string {
	slices.Sort(names)
	return slices.Compact(names)
}

// ProcDescendantWaitError sorts a wait on one of role-init's listed children.
// ECHILD means there is no child to reap. An interrupted wait is not a reap
// failure: the caller can retry it on a later pass. ESRCH is still an error.
func ProcDescendantWaitError(err error) *Error {
	return classifyProc(ProcAlive, procDescendantWait, err)
}

// ProcNamespaceParentError lets a walk stop when the parent is outside the
// caller's user namespace. The kernel answers EPERM at that boundary.
func ProcNamespaceParentError(err error) *Error {
	return classifyProc(ProcAlive, procNamespaceParent, err)
}

// ProcNamespaceLinkError distinguishes a gone process from a namespace the
// caller may not open. The namespace sweep skips both.
func ProcNamespaceLinkError(err error) *Error {
	return classifyProc(ProcAlive, procNamespaceLink, err)
}

// ProcKillError sorts a raw kill, including a signal-zero group probe. Only
// ESRCH proves the group is gone; every other error leaves that unproved.
// An exec.Cmd.Cancel maps Gone to os.ErrProcessDone so a command that finished
// before Cancel ran keeps its own exit rather than a cancellation failure.
func ProcKillError(err error) *Error {
	return classifyProc(ProcSignal, procKill, err)
}

// ProcHandleSignalError also treats a reaped os.Process handle as gone. The
// handle reaches nothing then, while its numeric pid could reach another role.
func ProcHandleSignalError(err error) *Error {
	return classifyProc(ProcSignal, procHandle, err)
}

func classifyProc(op Op, call procCall, err error) *Error {
	if err == nil {
		return nil
	}
	return classifyRules(ProcBoundary, op, err, procRows[:], procInput{err: err, call: call})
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
	return classifyProc(ProcSignal, procBroadcast, err)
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
// releases its memory, before it releases its files.
// For errors other than ENOENT and ESRCH, check stat under dir: a one-thread
// zombie or dead task holds no files, but an exiting task can still hold them.
// A missing stat file in a directory that still exists is not proof of death.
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
		// A one-thread zombie or dead task holds no files. An exiting task
		// or a zombie leader with live siblings can still hold files.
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
		// An interrupted wait has not reaped the process; the caller can try again.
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
		// A kernel without pidfd support stops the memory guard, even if the
		// same error also matches ESRCH.
		{
			input: "missing pidfd support", class: Permanent, code: ProcUnsupported,
			matches: func(in procInput) bool { return in.call == procPidfd && errors.Is(in.err, errors.ErrUnsupported) },
		},
		{
			input: "process handle done", class: Gone, code: "process_done",
			matches: func(in procInput) bool { return in.call == procHandle && errors.Is(in.err, os.ErrProcessDone) },
		},
		{input: "ESRCH", class: Gone, matches: procErrorIs(syscall.ESRCH)},
		// Like kill(-1), a broadcast can pass over a process it may not
		// signal. An individual signal still reports the permission failure.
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
