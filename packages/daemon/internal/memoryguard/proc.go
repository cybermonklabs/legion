package memoryguard

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fault"
	"golang.org/x/sys/unix"
)

// classifierArgsBytes is the most bytes of a process's `cmdline` the scan reads (readProcess): a
// classifier reads a process's first arguments, and the fork discount compares a process's with
// its parent's (Guard.sameProgram), which reads both cmdline files whole only where both heads are
// equal and one of them was cut here; no line and no report prints an argument (processName). It is
// a bound, so the scan of a process with a linker's mebibyte of arguments, which the guard's loop
// runs before its next reading after a kill, costs no more than the scan of any other.
const classifierArgsBytes = 4096

// Process is one process as the guard's scan read it: its parent, start time, resident pages and
// CPU time from `/proc/<pid>/stat`, its executable from the `exe` link, its arguments from
// `cmdline` and its PID namespace from the `ns/pid` link. A classifier knows a process by these
// alone: its place in the tree first, then its executable and its arguments, so a program that
// copies a name is not taken for the process it copies.
type Process struct {
	PID  int
	PPID int
	// StartTime is the process's start in clock ticks since boot, the field the kill reads again
	// to know the pid still names this process and not one that took the pid after it.
	StartTime uint64
	// Resident is the process's resident pages, stat's rss (field 24), the kernel's own count of
	// them; 0 where the stat holds no rss that parses. The guest watch sizes a process by it, and
	// the guard by its smaps instead.
	Resident uint64
	// cpuTicks is the process's CPU time over all its threads, user and system, its stat's utime
	// plus stime (fields 14 and 15), in clock ticks (clockTick). cpuRead is whether both parsed, so
	// a CPU time the stat does not give is unknown and never 0.
	cpuTicks uint64
	cpuRead  bool
	// Name is the command name between the parentheses of stat, which can hold spaces and `)`: the
	// name a line gives a process whose `exe` link the scan could not read (processName).
	Name string
	// Exe is the target of the `exe` link, empty when the scan could not read it. Its base name is
	// the name every line and report gives the process (processName).
	Exe string
	// Args are the NUL-separated arguments of `cmdline`, nil for a process that shows none: of its
	// first classifierArgsBytes bytes alone, the last of them perhaps part of an argument, since a
	// classifier reads a process's first arguments, and the fork discount reads more only where
	// these are equal to its parent's and cut (Guard.sameProgram).
	Args []string
	// argsWhole is whether Args are the whole of `cmdline`, which the scan read in fewer than
	// classifierArgsBytes bytes; where they are not, the fork discount reads cmdline whole.
	argsWhole bool
	// PIDNamespace is the target of the `ns/pid` link (`pid:[4026531836]`), empty when the scan
	// could not read it.
	PIDNamespace string
	// state is stat's state field, the first after the command name: `Z` for a zombie and `X`
	// for a dead process, both of which the scan leaves out unless other threads of the process
	// still run (readProcess).
	state byte
}

// Table is every process one scan read, keyed by pid. A process whose stat the scan read is in it
// even when its `exe` or `ns/pid` could not be read, so the tree a classifier walks has no holes;
// such a process is never ended (Guard's unread), whatever the classifier says of it. A zombie or
// a dead process with no thread left is not in it at all (readProcess): it has exited, and its
// children have passed to a reaper.
type Table struct {
	proc     string
	byPID    map[int]*Process
	children map[int][]*Process
	// unread is each pid whose stat, exe or ns/pid the scan could not read, with why. A pid
	// whose stat could not be read is here and not in byPID.
	unread map[int]error
}

// Get is the process the scan read under pid.
func (t *Table) Get(pid int) (*Process, bool) {
	p, ok := t.byPID[pid]
	return p, ok
}

// Children are the processes whose parent is pid, oldest first by start time, so "the oldest
// child that is a shim" is the first that matches.
func (t *Table) Children(pid int) []*Process { return t.children[pid] }

// VisitHarnessProcesses visits the known harness runtime, not startup work
// it happens to have launched. Unknown tool servers are not exempted.
func (t *Table) VisitHarnessProcesses(harness *Process, visit func(*Process)) {
	const (
		claudeBridge = "claude-bridge"
		claudeMCP    = "/claude-envoy/dist/envoy-channel.js"
		ompHelper    = "__omp_worker_"
		ompEval      = "__omp_worker_js_eval_process"
	)
	firstArg := func(p *Process) string {
		if len(p.Args) > 1 {
			return p.Args[1]
		}
		return ""
	}
	visit(harness)
	if firstArg(harness) == claudeBridge {
		for _, claude := range t.Children(harness.PID) {
			visit(claude)
			for _, server := range t.Children(claude.PID) {
				if strings.HasSuffix(firstArg(server), claudeMCP) {
					visit(server)
				}
			}
		}
		return
	}
	// A reuse of a PID between proc reads can make the parent links a loop.
	seen := map[int]bool{harness.PID: true}
	parents := []int{harness.PID}
	for len(parents) > 0 {
		parent := parents[0]
		parents = parents[1:]
		for _, p := range t.Children(parent) {
			arg := firstArg(p)
			if !seen[p.PID] && p.Exe != "" && p.Exe == harness.Exe && strings.HasPrefix(arg, ompHelper) && arg != ompEval {
				seen[p.PID] = true
				visit(p)
				parents = append(parents, p.PID)
			}
		}
	}
}

// Processes are every process of the table, by pid.
func (t *Table) Processes() []*Process {
	out := make([]*Process, 0, len(t.byPID))
	for _, p := range t.byPID {
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b *Process) int { return a.PID - b.PID })
	return out
}

// unlistedUnread is how many pids of t.unread are not in t.byPID: the pids whose stat the scan
// could not read, which no smaps or status read of t's listed processes reaches (Guard.sizeEvery,
// Guest.sizeAll).
func (t *Table) unlistedUnread() int {
	n := 0
	for pid := range t.unread {
		if _, listed := t.byPID[pid]; !listed {
			n++
		}
	}
	return n
}

// Cwd is the working directory of pid, read when asked rather than by the scan: one rule of one
// classifier needs it (the test database's), and the scan reads every process of the pod.
func (t *Table) Cwd(pid int) (string, error) {
	return os.Readlink(filepath.Join(t.proc, strconv.Itoa(pid), "cwd"))
}

// Scan reads every process under proc. A process that ends while the scan reads it is left out:
// it holds nothing any longer, and a missing stat is how the kernel says so. A zombie and a dead
// process are left out the same way (errExited), and so is a process that a read after its stat's
// finds ended (endedSince). Any other failure to read its stat, exe or ns/pid counts it in unread,
// a missing exe or ns/pid of a process that has not ended among them: readProcess answers no
// process for one to leave out, and the process with the error for one that counts unread.
// The guard, the guest watch and the launcher's session peer check all read their table through
// it, so each knows a process by the same reads.
func Scan(proc string) (*Table, error) {
	entries, err := os.ReadDir(proc)
	if err != nil {
		return nil, err
	}
	t := &Table{proc: proc, byPID: map[int]*Process{}, children: map[int][]*Process{}, unread: map[int]error{}}
	cmdline := make([]byte, classifierArgsBytes)
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 {
			continue
		}
		p, err := readProcess(proc, pid, cmdline)
		if err != nil {
			if p == nil && (fault.ProcScanClass(err) == fault.Gone || errors.Is(err, errExited)) {
				continue
			}
			t.unread[pid] = err
		}
		if p != nil {
			t.byPID[pid] = p
		}
	}
	t.linkChildren()
	return t, nil
}

// linkChildren indexes each process of t under its parent, oldest first by start time.
func (t *Table) linkChildren() {
	for _, p := range t.byPID {
		t.children[p.PPID] = append(t.children[p.PPID], p)
	}
	for _, kids := range t.children {
		slices.SortFunc(kids, func(a, b *Process) int {
			return cmp.Or(cmp.Compare(a.StartTime, b.StartTime), cmp.Compare(a.PID, b.PID))
		})
	}
}

// errExited is a process whose stat reads it exited (exited), at the scan's first read of it or
// at a read after one of its other files failed (endedSince): it holds no memory.
var errExited = errors.New("the process has exited")

// readProcess reads one process's stat, exe, ns/pid and cmdline, the last into the start of buf
// and no further. It returns errExited without reading further when stat shows the process
// has exited. If a later exe or ns/pid read fails, unreadOrEnded checks whether the process
// exited in the meantime. A caller omits a PID when no process and a Gone error or errExited
// come back, and counts every other error as unread. The arguments are best read:
// a process that shows none is still a process.
func readProcess(proc string, pid int, buf []byte) (*Process, error) {
	dir := filepath.Join(proc, strconv.Itoa(pid))
	stat, err := os.ReadFile(filepath.Join(dir, "stat"))
	if err != nil {
		return nil, fmt.Errorf("read the stat: %w", err)
	}
	p, err := parseStat(stat)
	if err != nil {
		return nil, err
	}
	if exited(dir, p.state) {
		return nil, errExited
	}
	p.PID = pid
	if cmdline, err := readHead(filepath.Join(dir, "cmdline"), buf); err == nil {
		p.Args = splitCmdline(cmdline)
		p.argsWhole = len(cmdline) < len(buf)
	}
	exe, err := os.Readlink(filepath.Join(dir, "exe"))
	if err != nil {
		return unreadOrEnded(dir, p, "exe", err)
	}
	p.Exe = exe
	ns, err := os.Readlink(filepath.Join(dir, "ns", "pid"))
	if err != nil {
		return unreadOrEnded(dir, p, "ns/pid", err)
	}
	p.PIDNamespace = ns
	return p, nil
}

// unreadOrEnded checks whether p has ended since its stat was read. If so, it keeps the
// original error when ProcScan classifies it as Gone, or returns errExited otherwise.
// If the process has not ended, it keeps p in the tree and counts the failed read as unread.
// The guard never ends a process it counts unread, and its stopped line names it.
func unreadOrEnded(dir string, p *Process, what string, err error) (*Process, error) {
	if endedSince(dir, p.StartTime) {
		if fault.ProcScanClass(err) == fault.Gone {
			return nil, err
		}
		return nil, errExited
	}
	return p, fmt.Errorf("read the %s: %w", what, err)
}

// endedSince is whether the process at dir, whose stat read the start time start, has ended
// since: its stat is gone, reads another start time (a process that took its pid), or reads it
// exited (exited), state Z or X with no thread left. An unreadable stat that ProcScan does
// not classify as Gone, or a stat that does not parse, is not evidence of exit.
func endedSince(dir string, start uint64) bool {
	stat, err := os.ReadFile(filepath.Join(dir, "stat"))
	if err != nil {
		return fault.ProcScanClass(err) == fault.Gone
	}
	p, err := parseStat(stat)
	if err != nil {
		return false
	}
	return p.StartTime != start || exited(dir, p.state)
}

// exited is whether the process at dir, whose stat reads state, has exited: state `Z` (a zombie,
// which its parent has not reaped yet) or `X` (dead), with no thread left (threadsLeft).
func exited(dir string, state byte) bool {
	return (state == 'Z' || state == 'X') && !threadsLeft(dir)
}

// threadsLeft is whether the process at dir runs more than one thread, by the `Threads:` line of
// its status. Its stat's state is its main thread's: a process whose main thread alone has exited
// (pthread_exit) reads `Z` while its other threads run on and hold all of its memory, so a `Z`
// with threads left is a live process and the scan reads it as one. A status that cannot be read,
// or has no `Threads:` line, is taken for a zombie's, which holds no memory. meminfoBytes reads
// the line as it reads a meminfo line, and a number with no unit as the number.
func threadsLeft(dir string) bool {
	status, err := os.ReadFile(filepath.Join(dir, "status"))
	if err != nil {
		return false
	}
	threads, ok := meminfoBytes(status, "Threads")
	return ok && threads > 1
}

// statStartField is the index of starttime (stat's field 22) among the fields after the command
// name's closing parenthesis, which begin at field 3 (state), statResidentField the index of
// rss (field 24), the resident pages, and statUserField and statSystemField those of utime and
// stime (fields 14 and 15), the CPU time in user and in kernel mode.
const (
	statUserField     = 14 - 3
	statSystemField   = 15 - 3
	statStartField    = 22 - 3
	statResidentField = 24 - 3
)

// clockTick is the unit of stat's CPU times: USER_HZ, which sysconf(_SC_CLK_TCK) answers, a
// hundredth of a second on Linux and under gVisor alike. The kernel fixes it for user space
// whatever its own HZ, and neither Go's standard library nor golang.org/x/sys reads it.
const clockTick = 10 * time.Millisecond

// parseStat reads a `/proc/<pid>/stat` line: the command name between the first `(` and the last
// `)`, and the state, the parent, the CPU time, the start time and the resident pages among the
// fields after that last `)`, the resident pages 0 where the stat holds none that parses and the
// CPU time unread where either of its fields does not parse. The name is the one field a process
// chooses, and it can hold spaces and parentheses of its own (`(omp daemon brok)`), so nothing
// after the first `(` is split until the last `)`.
func parseStat(stat []byte) (*Process, error) {
	open, end := bytes.IndexByte(stat, '('), bytes.LastIndexByte(stat, ')')
	if open < 0 || end < open {
		return nil, fmt.Errorf("a stat with no command name: %.80q", stat)
	}
	fields := strings.Fields(string(stat[end+1:]))
	if len(fields) <= statStartField {
		return nil, fmt.Errorf("a stat of %d fields after its command name: %.80q", len(fields), stat)
	}
	ppid, err := strconv.Atoi(fields[1])
	if err != nil {
		return nil, fmt.Errorf("a stat whose parent is %q", fields[1])
	}
	start, err := strconv.ParseUint(fields[statStartField], 10, 64)
	if err != nil {
		return nil, fmt.Errorf("a stat whose start time is %q", fields[statStartField])
	}
	p := &Process{PPID: ppid, StartTime: start, Name: string(stat[open+1 : end]), state: fields[0][0]}
	if len(fields) > statResidentField {
		if resident, err := strconv.ParseUint(fields[statResidentField], 10, 64); err == nil {
			p.Resident = resident
		}
	}
	utime, userErr := strconv.ParseUint(fields[statUserField], 10, 64)
	stime, systemErr := strconv.ParseUint(fields[statSystemField], 10, 64)
	if userErr == nil && systemErr == nil {
		p.cpuTicks, p.cpuRead = utime+stime, true
	}
	return p, nil
}

// ReadStartTime is pid's start time as its stat under proc reads now. A caller that read a
// process before compares it with the start time it read then: a different one is a process that
// took the pid after the first one ended.
func ReadStartTime(proc string, pid int) (uint64, error) {
	stat, err := os.ReadFile(filepath.Join(proc, strconv.Itoa(pid), "stat"))
	if err != nil {
		return 0, err
	}
	p, err := parseStat(stat)
	if err != nil {
		return 0, err
	}
	return p.StartTime, nil
}

// splitCmdline is cmdline's NUL-separated arguments, the last one's terminator dropped.
func splitCmdline(cmdline []byte) []string {
	cmdline = bytes.TrimSuffix(cmdline, []byte{0})
	if len(cmdline) == 0 {
		return nil
	}
	return strings.Split(string(cmdline), "\x00")
}

// memfdPrefix is how procfs names a memfd, in a smaps mapping line and in the link of a
// descriptor that holds one: `/memfd:<name> (deleted)`, on Linux and under gVisor alike, where a
// pod measured on 2026-11-14 read that link for a memfd its descriptor held and that path in the
// smaps line of one it mapped.
const memfdPrefix = "/memfd:"

// memfdID is a memfd by its device and inode, the numbers by which a smaps mapping line and the
// stat of a descriptor's link name the same file. The same pod read a memfd's device as 5 through
// its descriptor's stat, and a mapped memfd's as `00:05` (major and minor, in hex) in its smaps
// line, each with the memfd's own inode.
type memfdID struct{ dev, ino uint64 }

// smapsSize is the part of a process's size its smaps shows: the sum of its `Anonymous:` lines,
// plus the `Rss:` of each of its shared mappings of memory-backed files. A shared anonymous map
// (`/dev/zero (deleted)`) and a memfd (`/memfd:`) were measured under gVisor to raise the pod's
// AnonPages while their pages read 0 `Anonymous`, and a POSIX shared memory object (`/dev/shm/`,
// tmpfs) and a System V segment (`/SYSV`) are memory of the same kind, so without them a grower
// that uses one would be invisible. A mapping of a file on disk adds nothing: its pages are the
// file's, which AnonPages does not count, and a mapped database is the case the guard must not
// end. A private mapping adds nothing beyond its `Anonymous` either, since the pages it wrote are
// counted there. The rest of a process's size is each memfd it holds open by a descriptor and has
// not mapped (heldMemfdBytes).
//
// Each memfd the process maps shared is added to mapped, when mapped is not nil: its pages count
// in this size through the mapping's `Rss`, so no descriptor counts it again. A memfd mapped
// private is not added, since its `Rss` counts in no size.
func smapsSize(data []byte, mapped map[memfdID]bool) uint64 {
	var size uint64
	counted := false
	for len(data) > 0 {
		var line []byte
		line, data, _ = bytes.Cut(data, []byte{'\n'})
		key, rest, _ := bytes.Cut(line, []byte{' '})
		if len(key) == 0 {
			continue
		}
		if key[len(key)-1] != ':' {
			var memfd memfdID
			var isMemfd bool
			counted, memfd, isMemfd = parseMapping(line)
			if isMemfd && mapped != nil {
				mapped[memfd] = true
			}
			continue
		}
		switch string(key) {
		case "Anonymous:":
			if n, ok := parseKB(rest); ok {
				size += n
			}
		case "Rss:":
			if counted {
				if n, ok := parseKB(rest); ok {
					size += n
				}
			}
		}
	}
	return size
}

// parseMapping reads a smaps mapping line (`start-end perms offset dev inode path`): whether it
// is a shared mapping of a memory-backed file, whose resident pages count in a process's size,
// and, where that file is a memfd, the memfd by the device and inode the line carries.
func parseMapping(line []byte) (counted bool, memfd memfdID, isMemfd bool) {
	var fields [5][]byte
	rest := line
	for i := range fields {
		rest = bytes.TrimLeft(rest, " ")
		fields[i], rest, _ = bytes.Cut(rest, []byte{' '})
	}
	if perms := fields[1]; len(perms) < 4 || perms[3] != 's' {
		return false, memfdID{}, false
	}
	path := string(bytes.TrimSpace(rest))
	if !strings.HasPrefix(path, memfdPrefix) {
		return path == "/dev/zero (deleted)" || strings.HasPrefix(path, "/dev/shm/") || strings.HasPrefix(path, "/SYSV"),
			memfdID{}, false
	}
	memfd, isMemfd = parseMemfdID(fields[3], fields[4])
	return true, memfd, isMemfd
}

// parseMemfdID reads a mapping line's device, `major:minor` in hex, and its inode, in decimal, as
// the device number and inode a stat gives.
func parseMemfdID(dev, inode []byte) (memfdID, bool) {
	majorText, minorText, found := bytes.Cut(dev, []byte{':'})
	major, majorErr := strconv.ParseUint(string(majorText), 16, 32)
	minor, minorErr := strconv.ParseUint(string(minorText), 16, 32)
	ino, inodeErr := strconv.ParseUint(string(inode), 10, 64)
	if !found || majorErr != nil || minorErr != nil || inodeErr != nil {
		return memfdID{}, false
	}
	return memfdID{dev: unix.Mkdev(uint32(major), uint32(minor)), ino: ino}, true
}

// heldMemfdBytes is what the memfds the process at dir holds open by a descriptor add to its
// size: for each such memfd that counted does not hold, which it then adds to counted, the size
// stat finds through the descriptor or shmem, the pod's Shmem reading in bytes, whichever is less.
// So a memfd that a process of the same pass maps (smapsSize), that a process before this one
// holds, or that two descriptors of this one hold, counts once. A descriptor holds a memfd where
// its link starts with link (memfdPrefix on a real /proc). Ending the process frees only the
// memfd's resident pages, which no line of its smaps shows, and Shmem bounds them, since it counts
// the pages of every memfd. Under gVisor neither the file's size nor its block count shows those
// pages: a memfd made large with ftruncate and never written has its whole size and no pages.
// An fd directory or a link that cannot be read adds nothing and is no error: a process opens and
// closes descriptors as it runs, and one may be gone under the read.
func heldMemfdBytes(dir, link string, counted map[memfdID]bool, shmem uint64) uint64 {
	fds := filepath.Join(dir, "fd")
	f, err := os.Open(fds)
	if err != nil {
		return 0
	}
	names, _ := f.Readdirnames(-1)
	_ = f.Close()
	var size uint64
	for _, name := range names {
		path := filepath.Join(fds, name)
		if target, err := os.Readlink(path); err != nil || !strings.HasPrefix(target, link) {
			continue
		}
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			continue
		}
		memfd := memfdID{dev: uint64(st.Dev), ino: uint64(st.Ino)}
		if counted[memfd] {
			continue
		}
		counted[memfd] = true
		size += min(uint64(info.Size()), shmem)
	}
	return size
}

// meminfoBytes is the value of key's line in a /proc/meminfo, in bytes, read in place.
func meminfoBytes(data []byte, key string) (uint64, bool) {
	value, ok := keyValue(data, key)
	if !ok {
		return 0, false
	}
	return parseKB(value)
}

// keyValue is what follows the colon of key's `Key:` line in data, a file of such lines as a
// /proc/meminfo or a /proc/<pid>/status is, read in place; false where no line has key.
func keyValue(data []byte, key string) ([]byte, bool) {
	for len(data) > 0 {
		var line []byte
		line, data, _ = bytes.Cut(data, []byte{'\n'})
		if len(line) > len(key) && line[len(key)] == ':' && string(line[:len(key)]) == key {
			return line[len(key)+1:], true
		}
	}
	return nil, false
}

// parseKB reads `  123 kB` as bytes, and a number with no unit as bytes already.
func parseKB(field []byte) (uint64, bool) {
	field = bytes.TrimLeft(field, " \t")
	n, rest, ok := parseUint(field)
	if !ok {
		return 0, false
	}
	switch unit := bytes.TrimSpace(rest); {
	case len(unit) == 0:
		return n, true
	case string(unit) == "kB":
		if n > maxCount/1024 {
			return 0, false
		}
		return n * 1024, true
	}
	return 0, false
}

// parseCount reads a file that holds one number, such as memory.limit_in_bytes.
func parseCount(data []byte) (uint64, bool) {
	n, rest, ok := parseUint(bytes.TrimSpace(data))
	return n, ok && len(rest) == 0
}

// maxCount is the largest value parseUint reads.
const maxCount = math.MaxUint64

// parseUint reads the decimal digits at the start of b, and what follows them.
func parseUint(b []byte) (n uint64, rest []byte, ok bool) {
	i := 0
	for ; i < len(b) && b[i] >= '0' && b[i] <= '9'; i++ {
		digit := uint64(b[i] - '0')
		if n > (maxCount-digit)/10 {
			return 0, nil, false
		}
		n = n*10 + digit
	}
	return n, b[i:], i > 0
}

// heldFile is a file the guard reads at every interval: held open and read from its start into a
// buffer it keeps, so a read allocates nothing once the buffer has grown to the file's size. A
// read from offset 0 makes procfs and cgroupfs generate the file again, on Linux and under gVisor
// alike.
type heldFile struct {
	path string
	file *os.File
	buf  []byte
}

// maxHeldFile bounds what a heldFile grows its buffer to: the files it holds are a few kilobytes.
const maxHeldFile = 1 << 20

// read is the file's whole content, valid until the next read. A failed read closes the file, so
// the next one opens it again.
func (h *heldFile) read() ([]byte, error) {
	if h.file == nil {
		f, err := os.Open(h.path)
		if err != nil {
			return nil, err
		}
		h.file = f
		if h.buf == nil {
			h.buf = make([]byte, 4096)
		}
	}
	for {
		n, err := h.file.ReadAt(h.buf, 0)
		if err != nil && err != io.EOF {
			h.close()
			return nil, err
		}
		if n < len(h.buf) {
			return h.buf[:n], nil
		}
		if len(h.buf) >= maxHeldFile {
			h.close()
			return nil, fmt.Errorf("%s is larger than %d bytes", h.path, maxHeldFile)
		}
		h.buf = make([]byte, 2*len(h.buf))
	}
}

func (h *heldFile) close() {
	if h.file != nil {
		_ = h.file.Close()
		h.file = nil
	}
}

// readAll is the whole file at path, read into buf's storage, grown as it needs.
func readAll(path string, buf []byte) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return buf[:0], err
	}
	defer f.Close()
	buf = buf[:0]
	for {
		if len(buf) == cap(buf) {
			buf = append(buf, 0)[:len(buf)]
		}
		n, err := f.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		if err == io.EOF {
			return buf, nil
		}
		if err != nil {
			return buf, err
		}
	}
}

// readHead is the start of the file at path, read into buf and no further: the whole file when it
// is shorter than buf, and buf full when it is not.
func readHead(path string, buf []byte) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	n, err := io.ReadFull(f, buf)
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		err = nil
	}
	return buf[:n], err
}
