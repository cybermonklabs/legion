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

const classifierArgsBytes = 4096

// Process is one process as the guard's scan read it: its parent, start time, resident pages and
// CPU time from `/proc/<pid>/stat`, its executable from the `exe` link, its arguments from
// `cmdline` and its PID namespace from the `ns/pid` link. A classifier knows a process by these
// alone: its place in the tree first, then its executable and its arguments, so a program that
// copies a name is not taken for the process it copies.
type Process struct {
	PID          int
	PPID         int
	StartTime    uint64
	Resident     uint64
	cpuTicks     uint64
	cpuRead      bool
	Name         string
	Exe          string
	Args         []string
	argsWhole    bool
	PIDNamespace string
	state        byte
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
	unread   map[int]error
}

// Get is the process the scan read under pid.
func (t *Table) Get(pid int) (*Process, bool) {
	p, ok := t.byPID[pid]
	return p, ok
}

// Children are the processes whose parent is pid, oldest first by start time, so "the oldest
// child that is a shim" is the first that matches.
func (t *Table) Children(pid int) []*Process { return t.children[pid] }

// Processes are every process of the table, by pid.
func (t *Table) Processes() []*Process {
	out := make([]*Process, 0, len(t.byPID))
	for _, p := range t.byPID {
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b *Process) int { return a.PID - b.PID })
	return out
}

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

var errExited = errors.New("the process has exited")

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

func unreadOrEnded(dir string, p *Process, what string, err error) (*Process, error) {
	if endedSince(dir, p.StartTime) {
		if fault.ProcScanClass(err) == fault.Gone {
			return nil, err
		}
		return nil, errExited
	}
	return p, fmt.Errorf("read the %s: %w", what, err)
}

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

func exited(dir string, state byte) bool {
	return (state == 'Z' || state == 'X') && !threadsLeft(dir)
}

func threadsLeft(dir string) bool {
	status, err := os.ReadFile(filepath.Join(dir, "status"))
	if err != nil {
		return false
	}
	threads, ok := meminfoBytes(status, "Threads")
	return ok && threads > 1
}

const (
	statUserField     = 14 - 3
	statSystemField   = 15 - 3
	statStartField    = 22 - 3
	statResidentField = 24 - 3
)

const clockTick = 10 * time.Millisecond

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

func splitCmdline(cmdline []byte) []string {
	cmdline = bytes.TrimSuffix(cmdline, []byte{0})
	if len(cmdline) == 0 {
		return nil
	}
	return strings.Split(string(cmdline), "\x00")
}

const memfdPrefix = "/memfd:"

type memfdID struct{ dev, ino uint64 }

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

func meminfoBytes(data []byte, key string) (uint64, bool) {
	value, ok := keyValue(data, key)
	if !ok {
		return 0, false
	}
	return parseKB(value)
}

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

func parseCount(data []byte) (uint64, bool) {
	n, rest, ok := parseUint(bytes.TrimSpace(data))
	return n, ok && len(rest) == 0
}

const maxCount = math.MaxUint64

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

type heldFile struct {
	path string
	file *os.File
	buf  []byte
}

const maxHeldFile = 1 << 20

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
