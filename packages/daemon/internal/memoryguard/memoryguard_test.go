package memoryguard

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"golang.org/x/sys/unix"
)

const (
	kib = uint64(1) << 10
	mib = uint64(1) << 20
	gib = uint64(1) << 30
	// podLimit is the fake container's limit. At newHarness's act share of 85% (harnessStart) its
	// mark is 3481.6 MiB, and at its floor of 10% the floor is 409.6 MiB.
	podLimit = 4 * gib
)

// fakePod is a /proc and a memory cgroup directory under t.TempDir(), written the way the kernel
// writes them: meminfo, the limit and the counter in place, since the guard holds them open and
// reads them from their start, and each process's files whole. Its files directory holds the files
// its processes' descriptors lead to, a memfd among them named the way procfs names one, with the
// directory standing for the root.
type fakePod struct {
	t                   *testing.T
	proc, cgroup, files string
	anon, shmem         uint64
}

func newFakePod(t *testing.T) *fakePod {
	t.Helper()
	root := t.TempDir()
	p := &fakePod{t: t, proc: filepath.Join(root, "proc"), cgroup: filepath.Join(root, "cgroup"), files: filepath.Join(root, "files")}
	for _, dir := range []string{p.proc, p.cgroup, p.files} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	p.setLimit(strconv.FormatUint(podLimit, 10))
	p.setCounter(gib)
	p.setAnon(gib)
	return p
}

const meminfoFormat = "MemTotal:       20971520 kB\nMemFree:        10485760 kB\nMemAvailable:   12582912 kB\n" +
	"Buffers:               0 kB\nCached:          2097152 kB\nActive:          4194304 kB\nInactive:        1048576 kB\n" +
	"AnonPages:      %d kB\nMapped:          520372 kB\nShmem:          %d kB\nAnonHugePages:         0 kB\n"

func (p *fakePod) setAnon(anon uint64) {
	p.anon = anon
	p.writeInPlace(filepath.Join(p.proc, "meminfo"), fmt.Sprintf(meminfoFormat, p.anon/kib, p.shmem/kib))
}

func (p *fakePod) setShmem(shmem uint64) {
	p.shmem = shmem
	p.setAnon(p.anon)
}

func (p *fakePod) setLimit(text string) {
	p.writeInPlace(filepath.Join(p.cgroup, "memory.limit_in_bytes"), text+"\n")
}

func (p *fakePod) setCounter(n uint64) {
	p.writeInPlace(filepath.Join(p.cgroup, "memory.usage_in_bytes"), strconv.FormatUint(n, 10)+"\n")
}

func (p *fakePod) writeInPlace(path, content string) {
	p.t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		p.t.Fatal(err)
	}
}

// fakeProcess is one process of a fakePod. Its smaps holds its program's text, which adds
// nothing to its size, a heap of anon, a shared mapping of a file on disk of file (an LMDB map),
// a shared anonymous map of shared, a memfd of memfd, a shared mapping of the pod's memfd mapped
// with mappedRss of it resident, and a private mapping of a file under /dev/shm whose pages read
// no Anonymous, which adds nothing either.
type fakeProcess struct {
	pid, ppid int
	start     uint64
	name, exe string
	args      []string
	ns        string
	anon      uint64
	file      uint64
	shared    uint64
	memfd     uint64
	// resident is its resident size, which its stat's rss field holds in pages: the size the guest
	// watch reads of it, where the guard reads its smaps.
	resident uint64
	// unreadableExe makes exe a plain file, whose readlink fails as an unreadable link does.
	unreadableExe bool
	// noExe leaves exe out, whose readlink fails with ENOENT, as the exited leader of a process
	// whose other threads run answers on Linux, its memory map cleared.
	noExe bool
	// unreadableSmaps makes smaps a directory, whose read fails as a smaps the guard may not
	// read does.
	unreadableSmaps bool
	// zombie writes the process's stat in state Z: it has exited and its parent has not reaped it.
	zombie bool
	// fds are the files the process holds open by a descriptor, each a path under the pod's files
	// (fakePod.memfd, fakePod.plainFile), written as fd/<n> links from descriptor 3 on.
	fds []string
	// unreadableFDs makes fd a plain file, whose listing fails as an fd directory's the guard
	// may not read does.
	unreadableFDs bool
	mapped        *fakeMemfd
	mappedRss     uint64
	// threads, when above 0, writes a status whose Threads: line counts them, with the state its
	// stat has; a process left at 0 writes no status.
	threads int
}

func (p *fakePod) add(fps ...fakeProcess) {
	p.t.Helper()
	for _, fp := range fps {
		if fp.pid == os.Getpid() {
			p.t.Skipf("the test process's own pid %d is one this test fakes", fp.pid)
		}
		p.write(fp)
	}
}

// addSelf adds fp under the test process's own pid, the one the guard never ends.
func (p *fakePod) addSelf(fp fakeProcess) {
	fp.pid = os.Getpid()
	p.write(fp)
}

func (p *fakePod) write(fp fakeProcess) {
	p.t.Helper()
	if fp.start == 0 {
		fp.start = uint64(fp.pid) * 10
	}
	if fp.name == "" && len(fp.args) > 0 {
		fp.name = filepath.Base(fp.args[0])
	}
	if fp.exe == "" {
		fp.exe = "/usr/bin/" + fp.name
	}
	if fp.ns == "" {
		fp.ns = "pid:[4026531836]"
	}
	dir := filepath.Join(p.proc, strconv.Itoa(fp.pid))
	if err := os.MkdirAll(filepath.Join(dir, "ns"), 0o755); err != nil {
		p.t.Fatal(err)
	}
	stat := statLine(fp.pid, fp.name, fp.ppid, fp.start, fp.resident/uint64(os.Getpagesize()))
	if fp.zombie {
		stat = strings.Replace(stat, ") S ", ") Z ", 1)
	}
	p.writeWhole(filepath.Join(dir, "stat"), stat)
	cmdline := ""
	for _, arg := range fp.args {
		cmdline += arg + "\x00"
	}
	p.writeWhole(filepath.Join(dir, "cmdline"), cmdline)
	if smaps := filepath.Join(dir, "smaps"); fp.unreadableSmaps {
		_ = os.RemoveAll(smaps)
		if err := os.MkdirAll(smaps, 0o755); err != nil {
			p.t.Fatal(err)
		}
	} else {
		// A smaps an earlier write made unreadable is a directory, which no file replaces.
		if info, err := os.Lstat(smaps); err == nil && info.IsDir() {
			_ = os.RemoveAll(smaps)
		}
		p.writeWhole(smaps, smapsOf(fp))
	}
	if fp.threads > 0 {
		state := "S (sleeping)"
		if fp.zombie {
			state = "Z (zombie)"
		}
		p.writeWhole(filepath.Join(dir, "status"), fmt.Sprintf("Name:\t%s\nState:\t%s\nTgid:\t%d\nPid:\t%d\nPPid:\t%d\nThreads:\t%d\n",
			fp.name, state, fp.pid, fp.pid, fp.ppid, fp.threads))
	}
	for _, link := range []struct{ name, target string }{{"exe", fp.exe}, {filepath.Join("ns", "pid"), fp.ns}} {
		path := filepath.Join(dir, link.name)
		_ = os.Remove(path)
		switch {
		case link.name == "exe" && fp.noExe:
			continue
		case link.name == "exe" && fp.unreadableExe:
			p.writeWhole(path, "")
			continue
		}
		if err := os.Symlink(link.target, path); err != nil {
			p.t.Fatal(err)
		}
	}
	fds := filepath.Join(dir, "fd")
	switch {
	case fp.unreadableFDs:
		_ = os.RemoveAll(fds)
		p.writeWhole(fds, "no directory of open files\n")
	case len(fp.fds) > 0:
		_ = os.RemoveAll(fds)
		if err := os.MkdirAll(fds, 0o755); err != nil {
			p.t.Fatal(err)
		}
		for i, target := range fp.fds {
			if err := os.Symlink(target, filepath.Join(fds, strconv.Itoa(3+i))); err != nil {
				p.t.Fatal(err)
			}
		}
	}
}

// fakeMemfd is a memfd of a fakePod: a file under the pod's files named the way procfs names a
// memfd, so that the link of a descriptor that holds it reads as a memfd's (fakePod.memfdLink),
// with the device and inode by which a smaps line of its mapping names it.
type fakeMemfd struct {
	name, path string
	dev, ino   uint64
}

// memfd makes a memfd of size bytes named name, a sparse file so that a large one takes no room.
func (p *fakePod) memfd(name string, size uint64) *fakeMemfd {
	p.t.Helper()
	path := p.memfdPath(name)
	p.sparseFile(path, size)
	info, err := os.Stat(path)
	if err != nil {
		p.t.Fatal(err)
	}
	st := info.Sys().(*syscall.Stat_t)
	return &fakeMemfd{name: name, path: path, dev: uint64(st.Dev), ino: uint64(st.Ino)}
}

// memfdPath is the path of the pod's memfd named name, whether or not it exists: procfs's
// `/memfd:<name> (deleted)` under the pod's files.
func (p *fakePod) memfdPath(name string) string { return p.memfdLink() + name + " (deleted)" }

// memfdLink is how the link of a descriptor that holds one of the pod's memfds starts: the
// guard's memfdPrefix under the pod's files, which stand for the root.
func (p *fakePod) memfdLink() string { return p.files + memfdPrefix }

// plainFile makes an ordinary file of size bytes named name under the pod's files, a sparse one,
// and answers its path.
func (p *fakePod) plainFile(name string, size uint64) string {
	p.t.Helper()
	path := filepath.Join(p.files, name)
	p.sparseFile(path, size)
	return path
}

func (p *fakePod) sparseFile(path string, size uint64) {
	p.t.Helper()
	f, err := os.Create(path)
	if err != nil {
		p.t.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(int64(size)); err != nil {
		p.t.Fatal(err)
	}
}

// restart rewrites pid's stat with another start time, as a process that took the pid would
// read.
func (p *fakePod) restart(pid int, start uint64) {
	p.writeWhole(filepath.Join(p.proc, strconv.Itoa(pid), "stat"), statLine(pid, "reused", 1, start, 0))
}

func (p *fakePod) remove(pid int) {
	p.t.Helper()
	if err := os.RemoveAll(filepath.Join(p.proc, strconv.Itoa(pid))); err != nil {
		p.t.Fatal(err)
	}
}

// exitAsItsCmdlineIsRead has pid exit while a scan reads it, after the scan's read of its stat and
// before its read of its exe: pid's cmdline, which the scan reads between the two, becomes a named
// pipe, and once a reader has opened the pipe, pid's stat is replaced by a zombie's before the
// arguments are written and the pipe closed. The scan so reads a running process's stat first and
// a zombie's at any later read.
func (p *fakePod) exitAsItsCmdlineIsRead(pid int) {
	p.t.Helper()
	dir := filepath.Join(p.proc, strconv.Itoa(pid))
	stat, cmdline := filepath.Join(dir, "stat"), filepath.Join(dir, "cmdline")
	running, err := os.ReadFile(stat)
	if err != nil {
		p.t.Fatal(err)
	}
	zombie := stat + ".zombie"
	if err := os.WriteFile(zombie, []byte(strings.Replace(string(running), ") S ", ") Z ", 1)), 0o644); err != nil {
		p.t.Fatal(err)
	}
	args, err := os.ReadFile(cmdline)
	if err != nil {
		p.t.Fatal(err)
	}
	done := make(chan error, 1)
	opened := p.namedPipe(cmdline, func() {
		if err := <-done; err != nil {
			p.t.Errorf("the exit of pid %d as its cmdline was read: %v", pid, err)
		}
	})
	go func() {
		o := <-opened
		if o.err != nil {
			done <- o.err
			return
		}
		renamed := os.Rename(zombie, stat)
		_, written := o.writer.Write(args)
		done <- errors.Join(renamed, written, o.writer.Close())
	}()
}

// openedPipe is the writer of a named pipe (namedPipe), opened once a reader has opened the pipe,
// or the error of its open.
type openedPipe struct {
	writer *os.File
	err    error
}

// namedPipe replaces the file at path with a named pipe and answers the channel that takes its
// writer, opened on a goroutine of its own once a reader has opened the pipe; the caller writes and
// closes it. The writer waits in its open until a reader opens the pipe, so the test's cleanup lets
// go one that no reader met, with a reader that does not wait, which it holds open while await,
// where not nil, waits for what the caller does with the writer: what the caller writes then still
// has a reader.
func (p *fakePod) namedPipe(path string, await func()) <-chan openedPipe {
	p.t.Helper()
	if err := os.Remove(path); err != nil {
		p.t.Fatal(err)
	}
	if err := unix.Mkfifo(path, 0o644); err != nil {
		p.t.Fatal(err)
	}
	opened := make(chan openedPipe, 1)
	go func() {
		writer, err := os.OpenFile(path, os.O_WRONLY, 0)
		opened <- openedPipe{writer, err}
	}()
	p.t.Cleanup(func() {
		r, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err == nil {
			defer r.Close()
		}
		if await != nil {
			await()
		}
	})
	return opened
}

// writeWhole writes a process's file through a rename, so the guard's hourly scan, which reads
// on a goroutine of its own, never reads half of one.
func (p *fakePod) writeWhole(path, content string) {
	p.t.Helper()
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		p.t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		p.t.Fatal(err)
	}
}

// statLine is a stat line of the kernel's shape: the start time is field 22, and the resident
// pages, rss, field 24.
func statLine(pid int, name string, ppid int, start, rss uint64) string {
	return fmt.Sprintf("%d (%s) S %d %d %d 0 -1 4194304 100 0 0 0 5 3 0 0 20 0 1 0 %d 123456789 %d "+
		"18446744073709551615 1 1 0 0 0 0 0 0 0 0 0 0 17 0 0 0 0 0 0\n", pid, name, ppid, pid, pid, start, rss)
}

func smapsOf(fp fakeProcess) string {
	var b strings.Builder
	mapping := func(header string, rss, anon uint64) {
		fmt.Fprintf(&b, "%s\nSize:           %8d kB\nKernelPageSize:        4 kB\nMMUPageSize:           4 kB\n"+
			"Rss:            %8d kB\nPss:            %8d kB\nShared_Clean:          0 kB\nShared_Dirty:          0 kB\n"+
			"Private_Clean:         0 kB\nPrivate_Dirty:  %8d kB\nReferenced:     %8d kB\nAnonymous:      %8d kB\n"+
			"AnonHugePages:         0 kB\nSwap:                  0 kB\nLocked:                0 kB\nVmFlags: rd wr mr mw me ac\n",
			header, rss/kib, rss/kib, rss/kib, anon/kib, rss/kib, anon/kib)
	}
	mapping("00400000-00452000 r-xp 00000000 08:02 173521                             /usr/bin/"+fp.name, 300*kib, 0)
	if fp.anon > 0 {
		mapping("01a5c000-41a5c000 rw-p 00000000 00:00 0                                  [heap]", fp.anon, fp.anon)
	}
	if fp.file > 0 {
		mapping("7f0000000000-7f0100000000 rw-s 00000000 08:02 4242                       /legion/scratch/state.lmdb/data.mdb", fp.file, 0)
	}
	if fp.shared > 0 {
		mapping("7f2000000000-7f2100000000 rw-s 00000000 00:01 1025                       /dev/zero (deleted)", fp.shared, 0)
	}
	if fp.memfd > 0 {
		mapping("7f3000000000-7f3100000000 rw-s 00000000 00:01 2048                       /memfd:pool (deleted)", fp.memfd, 0)
	}
	if fp.mapped != nil {
		mapping(fmt.Sprintf("7f5000000000-7f5040000000 rw-s 00000000 %02x:%02x %-26d /memfd:%s (deleted)",
			unix.Major(fp.mapped.dev), unix.Minor(fp.mapped.dev), fp.mapped.ino, fp.mapped.name), fp.mappedRss, 0)
	}
	mapping("7f4000000000-7f4000400000 rw-p 00000000 00:16 77                         /dev/shm/private", 4*mib, 0)
	return b.String()
}

// fakeClock hands each wait the guard asks for to the test, which fires it: a reading is then a
// step of the test, and an hour passes in one.
type fakeClock struct {
	mu    sync.Mutex
	now   time.Time
	waits chan fakeWait
}

type fakeWait struct {
	d    time.Duration
	fire chan time.Time
}

var testStart = time.Date(2026, 11, 14, 3, 0, 0, 0, time.UTC)

func newFakeClock() *fakeClock {
	return &fakeClock{now: testStart, waits: make(chan fakeWait, 16)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	w := fakeWait{d: d, fire: make(chan time.Time, 1)}
	c.waits <- w
	return w.fire
}

func (c *fakeClock) advance(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	return c.now
}

// fakeSignal is a kill that ends nothing: it records each process the guard opened, tried to kill
// and killed, and onOpen and onKill change the pod as a reused pid or a kill would, and killErr
// refuses a kill as the kernel would.
type fakeSignal struct {
	mu      sync.Mutex
	openErr error
	onOpen  func(pid int)
	// onKill changes the pod after pid's kill and answers whether pid has exited.
	onKill func(pid int) bool
	// killErr answers the error pid's kill fails with, nil for a kill that succeeds.
	killErr func(pid int) error
	tried   []int
	killed  []int
	open    int
	handles []*fakeHandle
	// exited holds each pid exit has marked: each handle of it reads exited, those Open builds
	// later as well.
	exited map[int]bool
	// sent counts the kills sent, read without mu: a hook that onOpen waits on can read it while
	// Open holds mu (recordReads).
	sent atomic.Int32
}

type fakeHandle struct {
	s      *fakeSignal
	pid    int
	exited bool
	closed bool
	// closes counts the guard's closes of the handle: a pidfd closed twice can close a descriptor
	// opened since under the same number.
	closes int
}

func (s *fakeSignal) Open(pid int) (Handle, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.openErr != nil {
		return nil, s.openErr
	}
	s.open++
	if s.onOpen != nil && pid != os.Getpid() {
		s.onOpen(pid)
	}
	h := &fakeHandle{s: s, pid: pid, exited: s.exited[pid]}
	s.handles = append(s.handles, h)
	return h, nil
}

func (s *fakeSignal) kills() []int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.killed)
}

func (s *fakeSignal) attempts() []int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.tried)
}

func (s *fakeSignal) held() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.open
}

// notClosedOnce are the pids of the handles Open built that the guard has not closed exactly once,
// in the order Open built them.
func (s *fakeSignal) notClosedOnce() []int {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []int
	for _, h := range s.handles {
		if h.closes != 1 {
			out = append(out, h.pid)
		}
	}
	return out
}

// exit marks pid as a process that has exited, as its pidfd would read: each handle that holds it,
// and each that Open builds for it from then on.
func (s *fakeSignal) exit(pid int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.exited == nil {
		s.exited = map[int]bool{}
	}
	s.exited[pid] = true
	for _, h := range s.handles {
		if h.pid == pid {
			h.exited = true
		}
	}
}

func (h *fakeHandle) Kill() error {
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	h.s.tried = append(h.s.tried, h.pid)
	if h.s.killErr != nil {
		if err := h.s.killErr(h.pid); err != nil {
			return err
		}
	}
	h.s.killed = append(h.s.killed, h.pid)
	h.s.sent.Add(1)
	if h.s.onKill != nil {
		h.exited = h.s.onKill(h.pid)
	}
	return nil
}

func (h *fakeHandle) Exited() bool {
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	return h.exited
}

func (h *fakeHandle) Close() error {
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	h.closes++
	if !h.closed {
		h.closed = true
		h.s.open--
	}
	return nil
}

// lineLog keeps every line the guard logs.
type lineLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *lineLog) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *lineLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.lines)
}

// with is each line of the guard's that starts with what, after the prefix every line carries.
func (l *lineLog) with(what string) []string {
	var out []string
	for _, line := range l.all() {
		if strings.HasPrefix(line, linePrefix+what) {
			out = append(out, line)
		}
	}
	return out
}

// harness runs one guard over a fakePod with a fake clock and a fake kill, one reading at a time.
type harness struct {
	t       *testing.T
	pod     *fakePod
	clock   *fakeClock
	signal  *fakeSignal
	log     *lineLog
	g       *Guard
	mu      sync.Mutex
	kills   []Kill
	pending fakeWait
	cancel  context.CancelFunc
	done    chan struct{}
	stopped sync.Once
	// scansHeld has nextWait not wait for the guard's scans after each reading: a test that holds a
	// scan (scanHold) sets it while the scan is held, as the guard's loop never waits for one.
	scansHeld bool
}

// harnessStart is what newHarness's guard starts at: an act share of 85, a floor of 10, a wait of
// 5 s and an interval of 100 ms, the settings the tests that call it were written for, where an
// issue pod's default act share is 75 (Defaults). Their readings sit around 85% of podLimit, so
// each keeps testing at these settings what it tested; the tests of the defaults themselves start
// a guard at the zero Start (newHarnessWith).
var harnessStart = Settings{ActPercent: 85, FloorPercent: 10, Wait: 5 * time.Second, Interval: 100 * time.Millisecond}

// newHarness is newHarnessWith at harnessStart, its guard no issue pod's.
func newHarness(t *testing.T, pod *fakePod, classify Classifier) *harness {
	t.Helper()
	return newHarnessWith(t, pod, classify, Config{Start: harnessStart, IssuePod: false})
}

// newHarnessWith is a harness whose guard runs over pod with classify, by cfg's Start and IssuePod;
// the harness sets every other field of cfg.
func newHarnessWith(t *testing.T, pod *fakePod, classify Classifier, cfg Config) *harness {
	t.Helper()
	h := &harness{t: t, pod: pod, clock: newFakeClock(), signal: &fakeSignal{}, log: &lineLog{}}
	cfg.Proc, cfg.Cgroup, cfg.Classify, cfg.Logf = pod.proc, pod.cgroup, classify, h.log.logf
	cfg.Clock, cfg.Signal = h.clock, h.signal
	cfg.Sink = func(k Kill) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.kills = append(h.kills, k)
	}
	h.g = New(cfg)
	// The pod's descriptors lead to files under its files directory, which stands for the root.
	h.g.memfdLink = pod.memfdLink()
	return h
}

// run starts the guard and returns once its first reading, and all it led to, is done.
func (h *harness) run() *harness {
	h.start()
	h.pending = h.nextWait()
	return h
}

func (h *harness) start() {
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel, h.done = cancel, make(chan struct{})
	go func() {
		defer close(h.done)
		h.g.Run(ctx)
	}()
	h.t.Cleanup(h.stop)
}

// nextWait is the guard's next wait: the reading before it, and any scan that reading started,
// are done.
func (h *harness) nextWait() fakeWait {
	h.t.Helper()
	select {
	case w := <-h.clock.waits:
		if !h.scansHeld {
			h.g.scans.Wait()
		}
		return w
	case <-h.done:
		h.t.Fatalf("Run returned before ctx ended; the log:\n%s", strings.Join(h.log.all(), "\n"))
	case <-time.After(testwait.Remaining(h.t)):
		h.t.Fatalf("the guard never waited for its next reading; the log:\n%s", strings.Join(h.log.all(), "\n"))
	}
	return fakeWait{}
}

// tick lets the guard take its next reading, after the interval it waits for.
func (h *harness) tick() { h.tickAfter(0) }

// tickAfter lets the guard take its next reading extra after the interval it waits for, and
// returns once that reading and all it led to are done.
func (h *harness) tickAfter(extra time.Duration) {
	h.t.Helper()
	w := h.pending
	w.fire <- h.clock.advance(w.d + extra)
	h.pending = h.nextWait()
}

// stop ends Run and waits for it.
func (h *harness) stop() {
	h.stopped.Do(func() {
		if h.cancel == nil {
			return
		}
		h.cancel()
		select {
		case <-h.done:
		case <-time.After(10 * time.Second):
			h.t.Errorf("Run did not return after ctx ended")
		}
	})
}

func (h *harness) killed() []Kill {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.kills)
}

// requireKilled fails unless the guard has killed exactly pids, in order, and reported each.
func (h *harness) requireKilled(pids ...int) {
	h.t.Helper()
	got := h.signal.kills()
	if !slices.Equal(got, pids) {
		h.t.Fatalf("the guard killed %v, want %v; the log:\n%s", got, pids, strings.Join(h.log.all(), "\n"))
	}
	reported := h.killed()
	if len(reported) != len(pids) {
		h.t.Fatalf("the guard reported %d kills, want %d", len(reported), len(pids))
	}
	for i, k := range reported {
		if k.PID != pids[i] || k.Sequence != uint64(i+1) || k.Guard != h.g.ID() {
			h.t.Fatalf("report %d is %+v, want pid %d, sequence %d, guard %s", i, k, pids[i], i+1, h.g.ID())
		}
	}
}

// protect is a classifier that protects the given pids, of role, and gives every other process
// role too.
func protect(role string, pids ...int) Classifier {
	return func(t *Table) map[int]Class {
		out := map[int]Class{}
		for _, p := range t.Processes() {
			out[p.PID] = Class{Role: role, Protected: slices.Contains(pids, p.PID)}
		}
		return out
	}
}

// exitFreeing is an onKill that frees freed of the reading and ends the process.
func exitFreeing(pod *fakePod, freed uint64) func(int) bool {
	return func(pid int) bool {
		pod.setAnon(pod.anon - freed)
		pod.remove(pid)
		return true
	}
}

// agent is a protected process that holds most of a pod's memory, as an agent does.
func agent(anon uint64) fakeProcess {
	return fakeProcess{pid: 100, ppid: 1, name: "omp", args: []string{"omp", "--mode", "rpc"}, anon: anon}
}

// resize writes fp again with anon of anonymous memory, as a process that grew reads.
func (p *fakePod) resize(fp *fakeProcess, anon uint64) {
	p.t.Helper()
	fp.anon = anon
	p.add(*fp)
}

// padSmaps writes pid's smaps again with private mappings of a library after its own, which add
// nothing to its size, until it holds size bytes or more: a process with many mappings.
func (p *fakePod) padSmaps(pid, size int) {
	p.t.Helper()
	path := filepath.Join(p.proc, strconv.Itoa(pid), "smaps")
	data, err := os.ReadFile(path)
	if err != nil {
		p.t.Fatal(err)
	}
	var b strings.Builder
	b.Write(data)
	for at := 0x7f6000000000; b.Len() < size; at += 0x1000 {
		fmt.Fprintf(&b, "%x-%x r--p 00000000 08:02 4243                       /usr/lib/libpad.so\nRss:                   4 kB\n", at, at+0x1000)
	}
	p.writeWhole(path, b.String())
}

// countReads has h's guard count the smaps it reads of each process (size), and answers how many
// it has read of a pid so far. It is set before the guard runs.
func countReads(h *harness) func(pid int) int {
	var mu sync.Mutex
	reads := map[int]int{}
	h.g.smapsRead = func(pid int) {
		mu.Lock()
		defer mu.Unlock()
		reads[pid]++
	}
	return func(pid int) int {
		mu.Lock()
		defer mu.Unlock()
		return reads[pid]
	}
}

// smapsReadAt is one smaps the guard read: its pid, how many kills the fake signal had sent when
// the guard read it, and whether the scan for the largest process read it (scanLargest) rather
// than the guard's loop (size).
type smapsReadAt struct {
	pid, killsBefore int
	scan             bool
}

// recordReads has h's guard record each smaps it reads, its loop's and its scans' for the largest
// process, in order, with the kills sent before it, and answers the records so far. It is set
// before the guard runs.
func recordReads(h *harness) func() []smapsReadAt {
	var mu sync.Mutex
	var reads []smapsReadAt
	record := func(scan bool) func(pid int) {
		return func(pid int) {
			killed := int(h.signal.sent.Load())
			mu.Lock()
			defer mu.Unlock()
			reads = append(reads, smapsReadAt{pid: pid, killsBefore: killed, scan: scan})
		}
	}
	h.g.smapsRead, h.g.scanSmapsRead = record(false), record(true)
	return func() []smapsReadAt {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(reads)
	}
}

func TestMemoryGuardActsOnAnonPagesNotOnACounterAMappedFileRaises(t *testing.T) {
	pod := newFakePod(t)
	pod.add(agent(gib), fakeProcess{pid: 200, ppid: 100, args: []string{"python3", "load.py"}, anon: 600 * mib, file: 2560 * mib})
	// A mapped database has the counter past the mark while AnonPages is far below it.
	pod.setAnon(1700 * mib)
	pod.setCounter(3900 * mib)
	h := newHarness(t, pod, protect("tester", 100)).run()
	h.tick()
	h.tick()
	h.requireKilled()

	pod.add(fakeProcess{pid: 200, ppid: 100, args: []string{"python3", "load.py"}, anon: 2500 * mib, file: 2560 * mib})
	pod.setAnon(3600 * mib)
	h.tick()
	h.requireKilled(200)
}

func TestMemoryGuardBelowTheMarkEndsNothing(t *testing.T) {
	pod := newFakePod(t)
	pod.add(fakeProcess{pid: 200, ppid: 1, args: []string{"python3", "grow.py"}, anon: 3000 * mib})
	pod.setAnon(3481 * mib)
	h := newHarness(t, pod, nil).run()
	for range 5 {
		h.tick()
	}
	h.requireKilled()
	if lines := h.log.with("stopped"); len(lines) != 0 {
		t.Fatalf("below the mark the guard gave up a rise: %q", lines)
	}

	pod.setAnon(3482 * mib)
	h.tick()
	h.requireKilled(200)
	if lines := h.log.with("ended pid=200 role=none "); len(lines) != 1 {
		t.Fatalf("the kill of a process no classifier names is %q, want one line naming role none", h.log.with("ended"))
	}
}

func TestMemoryGuardRanksBySizeNotByRss(t *testing.T) {
	pod := newFakePod(t)
	pod.add(
		agent(gib),
		// The larger Rss, by a mapped file, and the smaller size.
		fakeProcess{pid: 300, ppid: 100, args: []string{"pivot", "track"}, anon: 600 * mib, file: 2 * gib},
		fakeProcess{pid: 301, ppid: 100, args: []string{"python3", "grow.py"}, anon: 900 * mib},
	)
	pod.setAnon(3600 * mib)
	h := newHarness(t, pod, protect("tester", 100)).run()
	h.requireKilled(301)
	if k := h.killed()[0]; k.SizeBytes != 900*mib {
		t.Fatalf("the killed process's size is %d, want %d (its Anonymous alone)", k.SizeBytes, 900*mib)
	}
}

func TestMemoryGuardSeesASharedAnonymousMapAndAMemfdAtTheirSize(t *testing.T) {
	pod := newFakePod(t)
	pod.add(
		agent(1536*mib),
		fakeProcess{pid: 400, ppid: 100, args: []string{"python3", "shared.py"}, shared: gib},
		fakeProcess{pid: 401, ppid: 100, args: []string{"python3", "memfd.py"}, memfd: 800 * mib},
		fakeProcess{pid: 402, ppid: 100, args: []string{"python3", "heap.py"}, anon: 300 * mib},
	)
	pod.setAnon(3600 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, gib)
	h.run()
	h.requireKilled(400)

	// The kill took the reading below the mark, so the next rise is acted on afresh.
	h.tick()
	h.signal.onKill = exitFreeing(pod, 800*mib)
	pod.setAnon(3600 * mib)
	h.tick()
	h.requireKilled(400, 401)
	kills := h.killed()
	if kills[0].SizeBytes != gib || kills[1].SizeBytes != 800*mib {
		t.Fatalf("the sizes are %d and %d, want the shared map's %d and the memfd's %d",
			kills[0].SizeBytes, kills[1].SizeBytes, gib, 800*mib)
	}
}

// A process that writes a memfd it never maps holds that memfd's pages by its descriptor alone:
// its smaps shows none of them, and its end frees them all. The guard counts the memfd at its
// size in that process's size, so it ends that process before one with more Anonymous memory, and
// its kill line, its report and the hourly line all give that size. The kill's scan takes the slot
// at the reading at the mark, the hour's high, whose band and hour starts find it busy; the band's
// scan starts at the reading after it, and the hour's, at the hour's high still, at the one after
// that, while the killed process has not exited.
func TestMemoryGuardEndsTheHolderOfAnUnmappedMemfdAtItsSize(t *testing.T) {
	pod := newFakePod(t)
	pool := pod.memfd("pool", gib)
	pod.add(
		agent(gib),
		fakeProcess{pid: 1100, ppid: 100, args: []string{"python3", "memfd.py"}, anon: 20 * mib, fds: []string{pool.path}},
		fakeProcess{pid: 1101, ppid: 100, args: []string{"python3", "grow.py"}, anon: 600 * mib},
	)
	// The memfd's written pages raise Shmem by its size.
	pod.setShmem(gib)
	pod.setAnon(3700 * mib)
	h := newHarness(t, pod, protect("tester", 100)).run()
	h.requireKilled(1100)
	size := gib + 20*mib
	if k := h.killed()[0]; k.SizeBytes != size {
		t.Fatalf("the killed process's size is %d, want %d (its Anonymous and the memfd it holds)", k.SizeBytes, size)
	}
	if got := h.log.with(fmt.Sprintf("ended pid=1100 role=tester size=%d ", size)); len(got) != 1 {
		t.Fatalf("the kill lines are %q, want one with size=%d", h.log.with("ended"), size)
	}

	for range 3 {
		h.tick()
	}
	pod.setAnon(2000 * mib)
	h.tickAfter(time.Hour)
	largest := fmt.Sprintf(" largest_pid=1100 largest_role=tester largest_size=%d ", size)
	if hours := h.log.with("hour"); len(hours) != 1 || !strings.Contains(hours[0], largest) {
		t.Fatalf("the hourly lines are %q, want one naming%s", hours, largest)
	}
}

// A memfd made large with ftruncate and never written has its size and no pages, so ending the
// process that holds it frees nothing. In a gVisor pod on 2026-11-14, the head's launcher, run as
// the container's first process, ended first a process that held a 16 GiB memfd made that way
// (`ended pid=5584 ... size=17185095680`, twice the pod's 8 GiB limit), then ended nothing more,
// and the kernel stopped the sandbox while a process beside it grew by about 1 GiB a second;
// without the holder, the guard ended that grower and the pod lived. Under gVisor a descriptor's
// stat gives no resident size (st_blocks reads the file's size) and lseek SEEK_DATA answers
// EINVAL, while the sandbox's Shmem reading counts the pages every memfd holds. So a memfd a
// descriptor holds counts at most that reading (W1 version 8): the grower, whose anonymous memory
// is larger than Shmem, is ended first, and the holder counts its Anonymous and the Shmem reading
// at most.
func TestMemoryGuardDoesNotPickTheHolderOfAnUnwrittenMemfdBeforeALargerProcess(t *testing.T) {
	pod := newFakePod(t)
	hole := pod.memfd("hole", 16*gib)
	pod.add(
		agent(3*gib),
		fakeProcess{pid: 1150, ppid: 100, args: []string{"python3", "sparse.py"}, anon: 20 * mib, fds: []string{hole.path}},
		fakeProcess{pid: 1151, ppid: 100, args: []string{"python3", "grow.py"}, anon: 600 * mib},
	)
	pod.setShmem(32 * mib)
	pod.setAnon(4050 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	// 550 MiB freed, and 3500 MiB is still above the mark: the guard decides again on what is
	// left, the holder alone, which holds less than the floor.
	h.signal.onKill = exitFreeing(pod, 550*mib)
	h.run()
	h.requireKilled(1151)
	h.tick()
	h.requireKilled(1151)
	endable := fmt.Sprintf(" endable=%d ", 20*mib+32*mib)
	if stopped := h.log.with("stopped"); len(stopped) != 1 || !strings.Contains(stopped[0], endable) {
		t.Fatalf("the stopped lines are %q, want one with%s (the holder's Anonymous and the Shmem reading at most); the log:\n%s",
			stopped, endable, strings.Join(h.log.all(), "\n"))
	}
}

// The hourly line's scan for the largest process, on a goroutine of its own, counts a memfd a
// descriptor holds at most at the Shmem of the reading that started it, as an assessment does: a
// process that holds an unwritten memfd larger than the pod's limit is named at its Anonymous and
// that reading, and not at the memfd's size.
func TestMemoryGuardHourlyLineCountsAnUnwrittenMemfdAtMostAtShmem(t *testing.T) {
	pod := newFakePod(t)
	hole := pod.memfd("hole", 16*gib)
	pod.add(
		agent(gib),
		fakeProcess{pid: 1160, ppid: 100, args: []string{"python3", "sparse.py"}, anon: 1500 * mib, fds: []string{hole.path}},
	)
	pod.setShmem(32 * mib)
	pod.setAnon(2000 * mib)
	h := newHarness(t, pod, protect("tester", 100)).run()
	h.tickAfter(time.Hour)
	largest := fmt.Sprintf(" largest_pid=1160 largest_role=tester largest_size=%d ", 1500*mib+32*mib)
	if hours := h.log.with("hour"); len(hours) != 1 || !strings.Contains(hours[0], largest) {
		t.Fatalf("the hourly lines are %q, want one naming%s (its Anonymous and the Shmem reading at most)", hours, largest)
	}
}

// A memfd that a process maps counts through that mapping's Rss alone, whichever process holds it
// by a descriptor: a process that maps the memfd it holds counts it once, and a process that holds
// by a descriptor alone a memfd another process maps counts nothing for it, so neither is ranked
// above its due and the processes the guard may end sum to each memfd once.
func TestMemoryGuardCountsAMappedMemfdThroughItsMappingAlone(t *testing.T) {
	pod := newFakePod(t)
	own := pod.memfd("own", gib)
	theirs := pod.memfd("theirs", gib)
	pod.add(
		agent(2*gib),
		// Its Anonymous and its own memfd once, through its mapping: 1074 MiB.
		fakeProcess{pid: 1200, ppid: 100, args: []string{"python3", "shm.py"}, anon: 50 * mib, fds: []string{own.path}, mapped: own, mappedRss: gib},
		// Its Anonymous alone, 100 MiB: 1203 maps the memfd it holds.
		fakeProcess{pid: 1202, ppid: 100, args: []string{"python3", "reader.py"}, anon: 100 * mib, fds: []string{theirs.path}},
		// Its Anonymous and what of the memfd it maps is resident: 522 MiB.
		fakeProcess{pid: 1203, ppid: 100, args: []string{"python3", "writer.py"}, anon: 10 * mib, mapped: theirs, mappedRss: 512 * mib},
	)
	pod.setAnon(3800 * mib)
	h := newHarness(t, pod, protect("tester", 100)).run()
	h.requireKilled(1200)
	if k := h.killed()[0]; k.SizeBytes != gib+50*mib {
		t.Fatalf("the killed process's size is %d, want %d (its Anonymous and its memfd once)", k.SizeBytes, gib+50*mib)
	}
	// The kill lowers nothing, and the stop's line sums the sizes of the processes it may end.
	h.tickAfter(5 * time.Second)
	endable := gib + 50*mib + 100*mib + 522*mib
	want := fmt.Sprintf("launcher: memory guard: stopped for this rise reason=not fallen reading=%d endable=%d protected=%d unread=0 unheld=%d limit=%d left_out=0 unread_processes=none",
		3800*mib, endable, 2*gib, 3800*mib-endable-2*gib, podLimit)
	if got := h.log.with("stopped"); !slices.Equal(got, []string{want}) {
		t.Fatalf("the stopped lines are %q, want %q", got, want)
	}
}

// A memfd that two processes hold by a descriptor, and that none maps, counts once, in the size of
// the larger of the two by their sizes without it, however many of its descriptors hold it: the
// larger is ended first, at its size with the memfd, and the processes the guard may end sum to
// the memfd once.
func TestMemoryGuardCountsAMemfdTwoProcessesHoldOnceForTheLarger(t *testing.T) {
	pod := newFakePod(t)
	shared := pod.memfd("shared", gib)
	pod.add(
		agent(gib),
		fakeProcess{pid: 1300, ppid: 100, args: []string{"python3", "parent.py"}, anon: 300 * mib, fds: []string{shared.path, shared.path}},
		fakeProcess{pid: 1301, ppid: 1300, args: []string{"python3", "child.py"}, anon: 200 * mib, fds: []string{shared.path}},
		fakeProcess{pid: 1302, ppid: 100, args: []string{"python3", "grow.py"}, anon: 1100 * mib},
	)
	// The memfd's written pages raise Shmem by its size.
	pod.setShmem(gib)
	pod.setAnon(3700 * mib)
	h := newHarness(t, pod, protect("tester", 100)).run()
	h.requireKilled(1300)
	if k := h.killed()[0]; k.SizeBytes != gib+300*mib {
		t.Fatalf("the killed process's size is %d, want %d (its Anonymous and the memfd once)", k.SizeBytes, gib+300*mib)
	}
	h.tickAfter(5 * time.Second)
	endable := gib + 300*mib + 200*mib + 1100*mib
	want := fmt.Sprintf("launcher: memory guard: stopped for this rise reason=not fallen reading=%d endable=%d protected=%d unread=0 unheld=%d limit=%d left_out=0 unread_processes=none",
		3700*mib, endable, gib, 3700*mib-endable-gib, podLimit)
	if got := h.log.with("stopped"); !slices.Equal(got, []string{want}) {
		t.Fatalf("the stopped lines are %q, want %q", got, want)
	}
}

// A descriptor adds to a process's size only when it holds a memfd: one that holds an ordinary
// file adds nothing however large the file is, and a descriptor closed under the read (a memfd
// link that stat finds nothing at) or an fd directory the guard cannot list adds nothing either,
// and leaves its process read, ranked by its smaps, and not unread.
func TestMemoryGuardCountsNothingForAnOrdinaryFileOrADescriptorItCannotRead(t *testing.T) {
	pod := newFakePod(t)
	data := pod.plainFile("data.mdb", 2*gib)
	pod.add(
		agent(gib),
		fakeProcess{pid: 1400, ppid: 100, args: []string{"python3", "load.py"}, anon: 100 * mib, fds: []string{data, pod.memfdPath("closed")}},
		fakeProcess{pid: 1401, ppid: 100, args: []string{"python3", "grow.py"}, anon: 600 * mib},
		fakeProcess{pid: 1402, ppid: 100, args: []string{"python3", "hidden.py"}, anon: 300 * mib, unreadableFDs: true},
	)
	pod.setAnon(3700 * mib)
	h := newHarness(t, pod, protect("tester", 100)).run()
	h.requireKilled(1401)
	if k := h.killed()[0]; k.SizeBytes != 600*mib {
		t.Fatalf("the killed process's size is %d, want %d (its Anonymous alone)", k.SizeBytes, 600*mib)
	}
	h.tickAfter(5 * time.Second)
	if unread := h.log.with("unread"); len(unread) != 0 {
		t.Fatalf("the unread lines are %q, want none", unread)
	}
	endable := 100*mib + 600*mib + 300*mib
	want := fmt.Sprintf("launcher: memory guard: stopped for this rise reason=not fallen reading=%d endable=%d protected=%d unread=0 unheld=%d limit=%d left_out=0 unread_processes=none",
		3700*mib, endable, gib, 3700*mib-endable-gib, podLimit)
	if got := h.log.with("stopped"); !slices.Equal(got, []string{want}) {
		t.Fatalf("the stopped lines are %q, want %q", got, want)
	}
}

func TestMemoryGuardEndsNothingWhenWhatItMayEndIsUnderTheFloor(t *testing.T) {
	pod := newFakePod(t)
	pod.add(agent(3 * gib))
	for i := range 10 {
		pod.add(fakeProcess{pid: 500 + i, ppid: 100, args: []string{"sleep", "600"}, anon: 40 * mib})
	}
	pod.setAnon(3500 * mib)
	h := newHarness(t, pod, protect("tester", 100)).run()
	h.tick()
	h.tick()
	h.requireKilled()
	want := fmt.Sprintf("launcher: memory guard: stopped for this rise reason=nothing to end reading=%d endable=%d protected=%d unread=0 unheld=%d limit=%d left_out=0 unread_processes=none",
		3500*mib, 400*mib, 3*gib, 28*mib, podLimit)
	if got := h.log.with("stopped"); !slices.Equal(got, []string{want}) {
		t.Fatalf("the stopped lines are %q, want one: %q", got, want)
	}
}

func TestMemoryGuardEndsTheNextLargestWhenAKillFallsAndTheReadingStaysAtTheMark(t *testing.T) {
	pod := newFakePod(t)
	pod.add(
		agent(3*gib),
		fakeProcess{pid: 600, ppid: 100, args: []string{"go", "test", "./..."}, anon: 600 * mib},
		fakeProcess{pid: 601, ppid: 100, args: []string{"python3", "grow.py"}, anon: 450 * mib},
	)
	pod.setAnon(4050 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	// 550 MiB freed, and 3500 MiB is still above the mark.
	h.signal.onKill = exitFreeing(pod, 550*mib)
	h.run()
	h.requireKilled(600)
	h.tick()
	h.requireKilled(600, 601)
}

// A killed process whose memory has partly gone but which has not exited yet is waited on: the
// rest of its memory can take the reading below the mark, and a second kill then would end a
// process for nothing. Once it has exited, the guard ends the next largest.
func TestMemoryGuardWaitsForAKilledProcessToExitBeforeItEndsAnother(t *testing.T) {
	pod := newFakePod(t)
	pod.add(
		agent(3*gib),
		fakeProcess{pid: 610, ppid: 100, args: []string{"go", "test", "./..."}, anon: 600 * mib},
		fakeProcess{pid: 611, ppid: 100, args: []string{"python3", "grow.py"}, anon: 450 * mib},
	)
	pod.setAnon(4050 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = func(int) bool {
		pod.setAnon(pod.anon - 550*mib)
		return false
	}
	h.run()
	h.requireKilled(610)
	h.tick()
	h.tick()
	h.requireKilled(610)
	h.signal.exit(610)
	pod.remove(610)
	h.tick()
	h.requireKilled(610, 611)
}

// A pool of forked workers shares its parent's pages, so each worker's smaps reads the whole
// 262 MiB while its kill frees only the 4 MiB it wrote itself. Each worker runs its parent's
// program, so while the guard reads the parent each ranks by what it holds over the parent's size,
// nothing (INFRA-3531 R1 of spec version 33), and the parent, the largest, ends first. That small
// fall is a fall: with the reading still at the mark, the guard ends the next, the newest worker,
// which no read parent discounts any longer, one at a time, until the reading is below the mark.
func TestMemoryGuardEndsAPoolsParentAndThenTheNextForkedWorkerWhenAKillFreesLittle(t *testing.T) {
	pod := newFakePod(t)
	pod.add(
		agent(3214*mib),
		fakeProcess{pid: 700, ppid: 100, start: 5000, args: []string{"make", "-j4"}, anon: 262 * mib},
		fakeProcess{pid: 701, ppid: 700, start: 5100, args: []string{"make", "-j4"}, anon: 262 * mib},
		fakeProcess{pid: 702, ppid: 700, start: 5200, args: []string{"make", "-j4"}, anon: 262 * mib},
		fakeProcess{pid: 703, ppid: 700, start: 5300, args: []string{"make", "-j4"}, anon: 262 * mib},
	)
	// The agent, the pool's 262 MiB once, and the 4 MiB each process wrote: 3488 MiB, above the
	// mark of 3481.6 MiB.
	pod.setAnon(3488 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 4*mib)
	h.run()
	h.requireKilled(700)
	requireChosenBy(h, 700, "new", "reading")
	// 3484 MiB: 4 MiB fallen and still at the mark, so the next: of the workers' equal sizes, the
	// newest.
	h.tick()
	h.requireKilled(700, 703)
	// 3480 MiB is below the mark: the rise is over.
	for range 3 {
		h.tick()
	}
	h.requireKilled(700, 703)
	if lines := h.log.with("stopped"); len(lines) != 0 {
		t.Fatalf("the guard gave up on a rise its kills lowered: %q", lines)
	}
}

// A kill that lowers the reading by nothing within the wait freed nothing: the killed parent held
// only pages its forked child keeps. Its child runs its program, so while the guard reads the
// parent the child ranks by what it holds over the parent's size, nothing, and the parent ends
// first (INFRA-3531 R1 of spec version 33). The guard logs the stopped line once the wait passes
// and ends nothing more until the reading has gone below the mark.
func TestMemoryGuardStopsForARiseAKillDoesNotLower(t *testing.T) {
	pod := newFakePod(t)
	pod.add(
		agent(3230*mib),
		fakeProcess{pid: 700, ppid: 100, start: 5000, args: []string{"python3", "pool.py"}, anon: 262 * mib},
		fakeProcess{pid: 701, ppid: 700, start: 5100, args: []string{"python3", "pool.py"}, anon: 262 * mib},
		fakeProcess{pid: 702, ppid: 100, start: 5200, args: []string{"python3", "work.py"}, anon: 200 * mib},
	)
	pod.setAnon(3692 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	h.run()
	h.requireKilled(700)
	for range 3 {
		h.tick()
	}
	h.requireKilled(700)
	if lines := h.log.with("stopped"); len(lines) != 0 {
		t.Fatalf("the guard gave up before its wait passed: %q", lines)
	}
	h.tickAfter(5 * time.Second)
	h.requireKilled(700)
	want := fmt.Sprintf("launcher: memory guard: stopped for this rise reason=not fallen reading=%d endable=%d protected=%d unread=0 unheld=%d limit=%d left_out=0 unread_processes=none",
		3692*mib, 462*mib, 3230*mib, 0, podLimit)
	if got := h.log.with("stopped"); !slices.Equal(got, []string{want}) {
		t.Fatalf("the stopped lines are %q, want one: %q", got, want)
	}
	for range 3 {
		h.tick()
	}
	h.requireKilled(700)
}

func TestMemoryGuardActsOnANewRiseOnlyAfterTheReadingFellBelowTheMark(t *testing.T) {
	pod := newFakePod(t)
	pod.add(agent(3 * gib))
	for i := range 10 {
		pod.add(fakeProcess{pid: 500 + i, ppid: 100, args: []string{"sleep", "600"}, anon: 40 * mib})
	}
	pod.setAnon(3500 * mib)
	h := newHarness(t, pod, protect("tester", 100)).run()
	if len(h.log.with("stopped")) != 1 {
		t.Fatalf("the guard did not give the rise up: %q", h.log.all())
	}
	// Something it may end grows while the reading stays above the mark: still this rise.
	pod.add(fakeProcess{pid: 520, ppid: 100, args: []string{"python3", "grow.py"}, anon: 500 * mib})
	pod.setAnon(4000 * mib)
	h.tick()
	h.tick()
	h.requireKilled()

	pod.setAnon(3400 * mib)
	h.tick()
	h.requireKilled()
	pod.setAnon(4000 * mib)
	h.tick()
	h.requireKilled(520)
	if got := len(h.log.with("stopped")); got != 1 {
		t.Fatalf("%d stopped lines, want the first rise's alone", got)
	}
}

// Below the band, the 10% of the limit below the mark (3072 to 3481.6 MiB in the fake pod), the
// guard reads no size. At each reading in the band it reads the size of each process it may end
// once, and of no protected one, and keeps those reads by process for the window, at most one more
// than the readings the window holds; a reading below the band drops them. After a kill it reads
// the sizes at each reading of the wait.
func TestMemoryGuardReadsTheSizesAtEachReadingInTheBandAndAfterAKillAndNoneBelowTheBand(t *testing.T) {
	pod := newFakePod(t)
	pod.add(
		agent(2*gib),
		fakeProcess{pid: 300, ppid: 100, args: []string{"python3", "grow.py"}, anon: 500 * mib},
		fakeProcess{pid: 301, ppid: 100, args: []string{"python3", "idle.py"}, anon: 600 * mib},
	)
	pod.setAnon(3000 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	readsOf := countReads(h)
	h.run()
	for range 3 {
		h.tick()
	}
	if got := readsOf(100) + readsOf(300) + readsOf(301); got != 0 {
		t.Fatalf("below the band the guard read %d sizes, want none", got)
	}

	pod.setAnon(3100 * mib)
	for i := range 5 {
		h.tick()
		if grower, idle, agent := readsOf(300), readsOf(301), readsOf(100); grower != i+1 || idle != i+1 || agent != 0 {
			t.Fatalf("after %d readings in the band the guard read pid 300 %d times, pid 301 %d and the agent %d; want %d, %d and none",
				i+1, grower, idle, agent, i+1, i+1)
		}
	}
	if len(h.g.sizes) != 2 {
		t.Fatalf("the guard keeps the reads of %d processes, want the 2 it may end", len(h.g.sizes))
	}
	for key, r := range h.g.sizes {
		if most := int(growthWindow/Defaults().Interval) + 1; len(r.window) > most || r.readings != 5 {
			t.Fatalf("the guard keeps %d reads of pid %d over %d readings, want at most %d, the window's, over the band's 5",
				len(r.window), key.pid, r.readings, most)
		}
	}

	pod.setAnon(3000 * mib)
	h.tick()
	if got := readsOf(300); got != 5 {
		t.Fatalf("below the band the guard read pid 300 again (%d reads), want the band's 5", got)
	}
	if len(h.g.sizes) != 0 {
		t.Fatalf("below the band the guard keeps the reads of %d processes, want none", len(h.g.sizes))
	}

	// pid 301, the largest, is killed and has not exited: the wait goes on.
	pod.setAnon(3600 * mib)
	h.tick()
	h.requireKilled(301)
	for i := range 3 {
		h.tick()
		if grower, killed := readsOf(300), readsOf(301); grower != 6+i+1 || killed != 6+i+1 {
			t.Fatalf("at reading %d of the wait after the kill the guard has read pid 300 %d times and pid 301 %d, want %d each",
				i+1, grower, killed, 6+i+1)
		}
	}
	h.requireKilled(301)
}

// Once the guard has given a rise up it reads no size, however long the reading stays at or above
// the mark, and keeps none. The reading that ends the stopped phase, below the mark and in the
// band, is an armed guard's, and reads them again.
func TestMemoryGuardReadsNoSizeWhileARiseIsGivenUp(t *testing.T) {
	h := newHarness(t, underTheFloor(t), protect("tester", 100))
	readsOf := countReads(h)
	h.run()
	if got := h.log.with("stopped"); len(got) != 1 {
		t.Fatalf("the stopped lines are %q, want the rise given up with nothing to end", got)
	}
	endable, agent := readsOf(500), readsOf(100)
	for _, reading := range []uint64{3500, 3700, 3900, 3482} {
		h.pod.setAnon(reading * mib)
		h.tick()
	}
	if got, protected := readsOf(500), readsOf(100); got != endable || protected != agent {
		t.Fatalf("while the rise was given up the guard read pid 500 %d times and the agent %d, want %d and %d, the stop's alone",
			got, protected, endable, agent)
	}
	if len(h.g.sizes) != 0 {
		t.Fatalf("while the rise was given up the guard keeps the reads of %d processes, want none", len(h.g.sizes))
	}
	h.pod.setAnon(3400 * mib)
	h.tick()
	if got := readsOf(500); got != endable+1 {
		t.Fatalf("the reading of 3400 MiB that ended the stopped phase read pid 500 %d times in all, want %d", got, endable+1)
	}
}

// The first kill of a rise comes at its first reading at or above the mark, on the reads the band
// holds (INFRA-3531 T16): where one of the held processes grew by them, the guard sends it before
// it reads any smaps at that reading, its own or the hour's scan for the largest process's, and
// only then assesses the reading, whose sizes are the window's newest reads; each process's size
// as of the kill is the one the decision read, the band's (INFRA-3531 R1: its size at the reading
// the kill was sent at). Pid 301 grows 20 MiB between the two readings in the band and pid 300
// none, so by the band's reads pid 301 is the one that grew; pid 300 then grows 60 MiB as the
// reading reaches the mark, which a read there would rank first. The guard ends pid 301, at the
// size the band read, and reads pid 300's growth only after the kill, where it counts as growth
// since the kill. The reading at the mark is a new high of the hour 200 MiB above the high the last
// hour scan started at, more than 1% of the limit, and the rise's first kill: a scan starts at that
// reading, the kill's, which goes before the hour's, and it reads every process's smaps, the
// agent's among them, only after the kill. Where a scan runs as the guard opens its
// target, the rig lets it finish first, as a pod whose CPU the host throttles may, so a scan started
// before the kill shows all its reads before it.
func TestMemoryGuardEndsAtTheFirstReadingAtTheMarkOnTheBandsReadsBeforeItReadsAnySmaps(t *testing.T) {
	pod := newFakePod(t)
	grower := fakeProcess{pid: 300, ppid: 100, args: []string{"python3", "grow.py"}, anon: 400 * mib}
	idle := fakeProcess{pid: 301, ppid: 100, args: []string{"python3", "idle.py"}, anon: 580 * mib}
	pod.add(agent(2*gib), grower, idle)
	pod.setAnon(3100 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	reads := recordReads(h)
	h.signal.onOpen = func(int) { h.g.scans.Wait() }
	h.run()
	pod.resize(&idle, 600*mib)
	pod.setAnon(3300 * mib)
	h.tick()
	h.requireKilled()

	inTheBand := len(reads())
	pod.resize(&grower, 460*mib)
	pod.setAnon(3500 * mib)
	h.tick()
	h.requireKilled(301)
	ended := fmt.Sprintf("ended pid=301 role=tester size=%d reading=%d ", 600*mib, 3500*mib)
	if got := h.log.with(ended); len(got) != 1 {
		t.Fatalf("the ended lines are %q, want one starting %q", h.log.with("ended"), linePrefix+ended)
	}
	h.g.scanMu.Lock()
	atMark := h.g.scanDone
	h.g.scanMu.Unlock()
	if atMark == nil || atMark.trigger != triggerKill || atMark.reading != 3500*mib {
		t.Fatalf("the scan that started at the reading at the mark is %+v, want the kill's, of the reading %d", atMark, 3500*mib)
	}
	atTheMark := reads()[inTheBand:]
	var loop []smapsReadAt
	scanned := map[int]bool{}
	for _, r := range atTheMark {
		if r.killsBefore != 1 {
			t.Fatalf("at the reading at the mark the guard read the smaps %+v (each with the kills sent before it, and whether the scan read it), want none before the kill",
				atTheMark)
		}
		if r.scan {
			scanned[r.pid] = true
		} else {
			loop = append(loop, r)
		}
	}
	if want := []smapsReadAt{{pid: 300, killsBefore: 1}, {pid: 301, killsBefore: 1}}; !slices.Equal(loop, want) {
		t.Fatalf("at the reading at the mark the guard's loop read the smaps %+v, want %+v: each it may end once, after the kill", loop, want)
	}
	if !scanned[100] || !scanned[300] || !scanned[301] {
		t.Fatalf("at the reading at the mark the scan for the largest process read the smaps of %v, want the agent's and both others'", scanned)
	}
	now := h.clock.Now()
	for _, want := range []struct {
		key          procKey
		atKill, read uint64
	}{{procKey{pid: 300, start: 3000}, 400 * mib, 460 * mib}, {procKey{pid: 301, start: 3010}, 600 * mib, 600 * mib}} {
		if got, ok := h.g.atKill[want.key]; !ok || got.size != want.atKill {
			t.Fatalf("the size as of the kill of pid %d is %d (kept %t), want %d, the band's read the decision ended on", want.key.pid, got.size, ok, want.atKill)
		}
		if reads := h.g.sizes[want.key].window; len(reads) == 0 || reads[len(reads)-1] != (sizeRead{at: now, size: want.read}) {
			t.Fatalf("the reads of pid %d are %+v, want the newest %d at the reading at the mark", want.key.pid, reads, want.read)
		}
	}
	if len(h.g.atKill) != 2 {
		t.Fatalf("the guard keeps the sizes as of the kill of %d processes, want the 2 it may end", len(h.g.atKill))
	}
}

// A read older than the window, 300 ms, counts for nothing where neither the window at the mark nor
// the band's own last window holds it. Pid 300 grows 100 MiB between the band's two readings. Read
// 300 ms before the reading at the mark, its first read is in the window at the mark, and pid 300
// ends first. Read 350 ms before it but 100 ms before the band's last reading, the window at the
// mark holds one read of each process while the band's own last window holds two, which then orders
// the held processes (orderHeld, INFRA-3531 T17), and pid 300 still ends first. Read 350 ms before
// the band's last reading, no window holds two reads and the first read counts for nothing: pid 300
// is read again at the mark, since it grew in the band, shows no growth over the window there, and
// the guard ends the larger pid 301.
func TestMemoryGuardCountsNothingForAReadOlderThanTheWindow(t *testing.T) {
	for _, tc := range []struct {
		name string
		// band is the time between the band's two readings, and mark the time from the second to
		// the reading at the mark.
		band, mark time.Duration
		want       int
	}{
		{"the first read 300 ms before the mark", 100 * time.Millisecond, 200 * time.Millisecond, 300},
		{"the first read 350 ms before the mark and in the band's last window", 100 * time.Millisecond, 250 * time.Millisecond, 300},
		{"the band's reads 350 ms apart", growthWindow + 50*time.Millisecond, 100 * time.Millisecond, 301},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			grower := fakeProcess{pid: 300, ppid: 100, args: []string{"python3", "grow.py"}, anon: 400 * mib}
			pod.add(agent(2*gib), grower, fakeProcess{pid: 301, ppid: 100, args: []string{"python3", "idle.py"}, anon: 600 * mib})
			pod.setAnon(3100 * mib)
			h := newHarness(t, pod, protect("tester", 100)).run()
			pod.resize(&grower, 500*mib)
			pod.setAnon(3300 * mib)
			h.tickAfter(tc.band - Defaults().Interval)
			pod.setAnon(3500 * mib)
			h.tickAfter(tc.mark - Defaults().Interval)
			h.requireKilled(tc.want)
		})
	}
}

// A step older than the window at the reading at the mark is no growth, though the band's last
// reading counted it: the guard reckons the order at the mark at that reading's own time, from each
// process's held reads (endHeld), and does not take it from the band. Pid 300 steps from 400 to 500
// MiB between the band's first two readings and holds there at the third, whose window still holds
// the first read, 200 ms back, and ranks pid 300 first. With the reading at the mark 300 ms after
// the first read, that read is in the window, pid 300 has grown by the held reads, and it ends
// first, at the 500 MiB the band read, with no smaps read before the kill. 350 ms after it, pid
// 300's oldest read in the window is its second, the window holds two reads of it, and by the held
// reads nothing grew, so the guard reads again at the mark the smaps of pid 300 alone, which grew
// between its band reads (rereadHeld): it has not grown there either. Pid 301, flat through its
// three band reads, is not read again, and the guard ends it, the larger, at the 600 MiB the band
// read, though it reads 596 MiB at the mark.
func TestMemoryGuardCountsAStepOlderThanTheWindowAtTheReadingAtTheMarkAsNoGrowth(t *testing.T) {
	for _, tc := range []struct {
		name string
		gap  time.Duration
		want int
		size uint64
		// reread are the pids whose smaps the guard reads before the kill.
		reread []int
	}{
		{"300 ms", growthWindow, 300, 500 * mib, nil},
		{"350 ms", growthWindow + 50*time.Millisecond, 301, 600 * mib, []int{300}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			grower := fakeProcess{pid: 300, ppid: 100, args: []string{"python3", "grow.py"}, anon: 400 * mib}
			idle := fakeProcess{pid: 301, ppid: 100, args: []string{"python3", "idle.py"}, anon: 600 * mib}
			pod.add(agent(2*gib), grower, idle)
			pod.setAnon(3100 * mib)
			h := newHarness(t, pod, protect("tester", 100))
			reads := recordReads(h)
			h.run()
			pod.resize(&grower, 500*mib)
			pod.setAnon(3200 * mib)
			h.tick()
			pod.setAnon(3300 * mib)
			h.tick()
			if held := h.g.held; len(held) != 2 || held[0].PID != 300 || held[0].growth != 100*mib {
				t.Fatalf("the band's last reading holds %+v, want pid 300 first, grown 100 MiB over its window", held)
			}
			inTheBand := len(reads())
			pod.resize(&idle, 596*mib)
			pod.setAnon(3500 * mib)
			// The first read, at the guard's start, is gap before the reading at the mark.
			h.tickAfter(tc.gap - 3*Defaults().Interval)
			h.requireKilled(tc.want)
			ended := fmt.Sprintf("ended pid=%d role=tester size=%d reading=%d ", tc.want, tc.size, 3500*mib)
			if got := h.log.with(ended); len(got) != 1 {
				t.Fatalf("the ended lines are %q, want one starting %q", h.log.with("ended"), linePrefix+ended)
			}
			if got := readBeforeTheKill(reads()[inTheBand:]); !slices.Equal(got, tc.reread) {
				t.Fatalf("before the kill the guard read the smaps of %v, want %v", got, tc.reread)
			}
		})
	}
}

// readBeforeTheKill is the pids of reads, a guard's smaps reads at one reading (recordReads), that
// came before its first kill, sorted, the hour's scan's among them.
func readBeforeTheKill(reads []smapsReadAt) []int {
	var pids []int
	for _, r := range reads {
		if r.killsBefore == 0 {
			pids = append(pids, r.pid)
		}
	}
	slices.Sort(pids)
	return pids
}

// The shared-page probe where the grower's step that takes the reading to the mark falls between
// the band's last reading and the reading at the mark, as the `shared` probe's did under gVisor at
// 4 GiB (INFRA-3531 T17): a parent holds a block of 1.5 GiB and three children it forked sleep,
// each reporting the block as its own, beside a grower that steps 64 MiB at a time. Its step before
// the crossing one comes 400 ms before the reading at the mark, older than the window, so by the
// held reads nothing grew and the largest would end first: the parent, the forks running its
// program ranking by what they hold over its size (INFRA-3531 R1 of spec version 33), and its end
// freeing nothing the forks keep. The guard reads again the smaps of the grower alone, which grew
// between its band reads, and not those of the pool, flat through the band's five readings, nor
// the agent's; it sees the grower's crossing step and ends it, at the size it reads there, before
// it scans the process table or starts the hour's scan; it keeps one read of it at that reading.
func TestMemoryGuardEndsAGrowerWhoseStepToTheMarkComesAfterTheBandsLastReading(t *testing.T) {
	const block = 1536 * mib
	pod := newFakePod(t)
	pod.add(
		agent(1100*mib),
		fakeProcess{pid: 700, ppid: 100, start: 5000, args: []string{"python3", "pool.py"}, anon: block},
		fakeProcess{pid: 701, ppid: 700, start: 5100, args: []string{"python3", "pool.py"}, anon: block},
		fakeProcess{pid: 702, ppid: 700, start: 5200, args: []string{"python3", "pool.py"}, anon: block},
		fakeProcess{pid: 703, ppid: 700, start: 5300, args: []string{"python3", "pool.py"}, anon: block},
	)
	grower := fakeProcess{pid: 710, ppid: 100, start: 5400, args: []string{"python3", "grow.py"}, anon: 736 * mib}
	pod.add(grower)
	// The agent, the block once and the grower: 3372 MiB in the band, 3436 MiB after its step at
	// the first reading, and 3500 MiB at the mark after the crossing one.
	reading := func() uint64 { return 1100*mib + block + grower.anon }
	pod.setAnon(reading())
	h := newHarness(t, pod, protect("tester", 100))
	reads := recordReads(h)
	h.signal.onOpen = func(int) { h.g.scans.Wait() }
	h.run()
	for i := range 4 {
		if i == 0 {
			pod.resize(&grower, grower.anon+64*mib)
			pod.setAnon(reading())
		}
		h.tick()
	}
	h.requireKilled()
	held := h.g.held
	if len(held) != 5 || held[0].PID != 700 || held[0].growth != 0 || held[1].PID != 710 {
		t.Fatalf("the band's last reading holds %+v, want the five pool and grower processes, the parent first, then the grower, and none grown", held)
	}
	for _, c := range held[2:] {
		if c.PPID != 700 || c.lessParent != block {
			t.Fatalf("the band's last reading holds %+v, want each fork less its parent's %d bytes", held, block)
		}
	}

	inTheBand := len(reads())
	pod.resize(&grower, grower.anon+64*mib)
	pod.setAnon(reading())
	h.tick()
	h.requireKilled(710)
	ended := fmt.Sprintf("ended pid=710 role=tester size=%d reading=%d ", 864*mib, 3500*mib)
	if got := h.log.with(ended); len(got) != 1 {
		t.Fatalf("the ended lines are %q, want one starting %q", h.log.with("ended"), linePrefix+ended)
	}
	for _, r := range reads()[inTheBand:] {
		if r.killsBefore == 0 && r.scan {
			t.Fatalf("the hour's scan read the smaps of pid %d before the kill", r.pid)
		}
	}
	if got, want := readBeforeTheKill(reads()[inTheBand:]), []int{710}; !slices.Equal(got, want) {
		t.Fatalf("before the kill the guard read the smaps of %v, want the grower's alone: %v", got, want)
	}
	now := h.clock.Now()
	if got := h.g.sizes[procKey{pid: 710, start: 5400}].window; len(got) == 0 || got[len(got)-1] != (sizeRead{at: now, size: 864 * mib}) ||
		len(got) > 1 && got[len(got)-2].at.Equal(now) {
		t.Fatalf("the grower's reads are %+v, want one read of 864 MiB at the reading at the mark, the newest", got)
	}
}

// A held process the guard cannot read again at the mark is left out of the decision on the reads
// again (rereadHeld), which is among the held processes alone. Pids 301 and 302 start at the band's
// last reading, one band read each, so the guard reads both again; pid 303 sleeps through both band
// readings at 450 MiB and is not read again. Pid 302, the largest the band held, has gone by the
// reading at the mark, and pid 303's smaps reads 1200 MiB there, which an assessment of the reading
// would count as grown. No process has started since the band's last reading. The guard ends pid
// 301, the largest held process left, before it scans the process table: had it kept pid 302 at its
// held size, its kill would have failed and the assessment of the reading would have ended pid 303.
func TestMemoryGuardLeavesAHeldProcessGoneAtTheMarkOutOfTheDecisionOnTheReadsAgain(t *testing.T) {
	pod := newFakePod(t)
	flat := fakeProcess{pid: 303, ppid: 100, args: []string{"python3", "idle.py"}, anon: 450 * mib}
	pod.add(agent(2*gib), flat)
	pod.setAnon(3200 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	reads := recordReads(h)
	h.run()
	pod.add(
		fakeProcess{pid: 301, ppid: 100, args: []string{"python3", "idle.py"}, anon: 500 * mib},
		fakeProcess{pid: 302, ppid: 100, args: []string{"python3", "pool.py"}, anon: 900 * mib},
	)
	pod.setAnon(3300 * mib)
	h.tick()
	if got := len(h.g.held); got != 3 {
		t.Fatalf("the band holds %d processes, want 3", got)
	}
	inTheBand := len(reads())
	pod.remove(302)
	pod.resize(&flat, 1200*mib)
	pod.setAnon(3500 * mib)
	h.tick()
	requireMarkKill(h, 301, 500*mib)
	if got, want := readBeforeTheKill(reads()[inTheBand:]), []int{301, 302}; !slices.Equal(got, want) {
		t.Fatalf("before the kill the guard read the smaps of %v, want those of the held processes it reads again alone: %v", got, want)
	}
}

// Where the window at the reading at the mark holds two held reads of no held process, while the
// band's own last window holds two of one, the guard orders the held processes over that last
// window (orderHeld, INFRA-3531 T17): throttled band readings about 200 ms apart leave one held read
// in the window at the mark, which would show no growth however much the band saw. Pid 710 grows 40
// MiB between the band's two readings, 200 ms apart, beside pid 700, a larger sleeper, and the
// reading at the mark comes 200 ms after the second. As it does, the rig rewrites both smaps so
// that a read there would name the sleeper: pid 710 back at 320 MiB and pid 700 at 1200 MiB. The
// guard ends pid 710 on its held reads, at the 340 MiB the band read, with no smaps read before the
// kill. With the band's readings 350 ms apart, no window holds two reads: the guard reads pid 710
// again, which grew in the band, finds it no larger, and ends the larger sleeper, which it does not
// read again, at the size the band read.
func TestMemoryGuardOrdersTheHeldReadsOverTheBandsLastWindowWhereTheWindowAtTheMarkHoldsOneReadOfEach(t *testing.T) {
	for _, tc := range []struct {
		name   string
		band   time.Duration
		want   int
		size   uint64
		reread []int
	}{
		{"band readings 200 ms apart", 200 * time.Millisecond, 710, 340 * mib, nil},
		{"band readings 350 ms apart", growthWindow + 50*time.Millisecond, 700, 900 * mib, []int{710}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			sleeper := fakeProcess{pid: 700, ppid: 100, args: []string{"python3", "pool.py"}, anon: 900 * mib}
			grower := fakeProcess{pid: 710, ppid: 100, args: []string{"python3", "grow.py"}, anon: 300 * mib}
			pod.add(agent(2*gib), sleeper, grower)
			pod.setAnon(3200 * mib)
			h := newHarness(t, pod, protect("tester", 100))
			reads := recordReads(h)
			h.run()
			pod.resize(&grower, 340*mib)
			pod.setAnon(3300 * mib)
			h.tickAfter(tc.band - Defaults().Interval)
			inTheBand := len(reads())
			pod.resize(&grower, 320*mib)
			pod.resize(&sleeper, 1200*mib)
			pod.setAnon(3500 * mib)
			h.tickAfter(200*time.Millisecond - Defaults().Interval)
			requireMarkKill(h, tc.want, tc.size)
			if got := readBeforeTheKill(reads()[inTheBand:]); !slices.Equal(got, tc.reread) {
				t.Fatalf("before the kill the guard read the smaps of %v, want %v", got, tc.reread)
			}
		})
	}
}

// Where no held process grew by the held reads, the guard reads again at the mark the smaps of the
// held processes that grew between two of their band reads of this stay in the band, or that have a
// single one, and keeps every other at its held size (rereadHeld). Pid 700 sleeps through the
// band's four readings; pid 710 grows 40 MiB between the first two and then holds; pid 720 starts
// at the band's last reading. As the reading reaches the mark pid 710 grows 50 MiB, pid 720 100
// MiB, and the rig rewrites pid 700's smaps 300 MiB larger, which a read there would rank first.
// The guard reads pids 710 and 720 again, not pid 700, and ends pid 720, the most grown of them.
// Where the reading has gone below the band between the band's readings, the stay starts again at
// the next reading in the band, where each of them has a single read: the guard reads all three
// again, and ends pid 700, which grew the most.
func TestMemoryGuardReadsAgainAtTheMarkOnlyTheHeldProcessesThatGrewInTheBandOrHaveOneBandRead(t *testing.T) {
	for _, tc := range []struct {
		name string
		// readings are the band's readings before the mark, in MiB, 100 ms apart.
		readings []uint64
		want     int
		size     uint64
		reread   []int
	}{
		{"one stay in the band", []uint64{3100, 3200, 3300, 3400}, 720, 300 * mib, []int{710, 720}},
		{"a stay that starts again below the band", []uint64{3100, 3200, 3000, 3400}, 700, 1200 * mib, []int{700, 710, 720}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			sleeper := fakeProcess{pid: 700, ppid: 100, args: []string{"python3", "pool.py"}, anon: 900 * mib}
			grown := fakeProcess{pid: 710, ppid: 100, args: []string{"python3", "grow.py"}, anon: 300 * mib}
			late := fakeProcess{pid: 720, ppid: 100, args: []string{"python3", "late.py"}, anon: 200 * mib}
			pod.add(agent(2*gib), sleeper, grown)
			pod.setAnon(tc.readings[0] * mib)
			h := newHarness(t, pod, protect("tester", 100))
			reads := recordReads(h)
			h.run()
			for i, reading := range tc.readings[1:] {
				switch i {
				case 0:
					pod.resize(&grown, 340*mib)
				case len(tc.readings) - 2:
					pod.add(late)
				}
				pod.setAnon(reading * mib)
				h.tick()
			}
			h.requireKilled()
			inTheBand := len(reads())
			pod.resize(&grown, 390*mib)
			pod.resize(&late, 300*mib)
			pod.resize(&sleeper, 1200*mib)
			pod.setAnon(3500 * mib)
			h.tick()
			requireMarkKill(h, tc.want, tc.size)
			if got := readBeforeTheKill(reads()[inTheBand:]); !slices.Equal(got, tc.reread) {
				t.Fatalf("before the kill the guard read the smaps of %v, want %v", got, tc.reread)
			}
		})
	}
}

// The guard's reads again at the mark (rereadHeld) take at most half the interval, 50 ms at the
// defaults, from the reading at the mark by its clock, which the rig moves on by some time at each
// smaps read there, as a pod whose CPU the host throttles does (INFRA-3531 T17, `4g-latepool-lmnt5`).
// Six growers each have one band read, so each is new to the stay and the guard would read all six
// again: it reads them the newest first, and once the budget has passed it stops after the read in
// hand and decides on what it read, the rest at their held sizes and no growth. Pids 805 to 800,
// the newest first, are held at 100 up to 150 MiB, and as the reading reaches the mark they grow
// 10, 20, 30, 40, 50 and 200 MiB, the most grown read last. At 20 ms a read, it reads pids 805, 804
// and 803 and ends pid 803, the most grown of those; at 60 ms a read, it reads pid 805 alone and
// ends it; where the reading at the mark itself took 80 ms, more than the budget, it still reads
// pid 805, the first, and ends it; where the reads take no time, the budget is never reached, it
// reads all six, and ends pid 800, the most grown, as with no budget. Each line says the process
// grew, by sizes read again.
func TestMemoryGuardReadsAgainAtTheMarkForHalfTheIntervalAndDecidesOnWhatItRead(t *testing.T) {
	growth := map[int]uint64{805: 10 * mib, 804: 20 * mib, 803: 30 * mib, 802: 40 * mib, 801: 50 * mib, 800: 200 * mib}
	for _, tc := range []struct {
		name string
		// mark is how long the reading at the mark takes before the reads again, and perRead how
		// long each smaps read at it takes, by the guard's clock.
		mark, perRead time.Duration
		reread        []int
		want          int
	}{
		{"20 ms a read", 0, 20 * time.Millisecond, []int{803, 804, 805}, 803},
		{"60 ms a read", 0, 60 * time.Millisecond, []int{805}, 805},
		{"the reading at the mark past the budget", 80 * time.Millisecond, 0, []int{805}, 805},
		{"no time a read", 0, 0, []int{800, 801, 802, 803, 804, 805}, 800},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			pod.add(agent(2 * gib))
			held := map[int]uint64{}
			growers := map[int]*fakeProcess{}
			for i := range 6 {
				pid := 800 + i
				held[pid] = (150 - 10*uint64(i)) * mib
				growers[pid] = &fakeProcess{pid: pid, ppid: 100, start: uint64(6000 + i), args: []string{"python3", "-c", "grow"}, anon: held[pid]}
				pod.add(*growers[pid])
			}
			pod.setAnon(3300 * mib)
			h := newHarness(t, pod, protect("tester", 100))
			reads := recordReads(h)
			atMark, perRead := slowMark(h)
			h.run()
			inTheBand := len(reads())
			for pid, g := range growers {
				pod.resize(g, g.anon+growth[pid])
			}
			pod.setAnon(3500 * mib)
			atMark.Store(int64(tc.mark))
			perRead.Store(int64(tc.perRead))
			h.tick()
			requireMarkKill(h, tc.want, held[tc.want]+growth[tc.want])
			requireChosenBy(h, tc.want, "grew", "reread")
			if got := readBeforeTheKill(reads()[inTheBand:]); !slices.Equal(got, tc.reread) {
				t.Fatalf("before the kill the guard read the smaps of %v, want %v", got, tc.reread)
			}
		})
	}
}

// slowMark has h's guard's clock move on, at each reading, by the first answer's duration, before
// the guard decides on it (its observe), and at each smaps it reads, by the second's (its
// smapsRead, after any set before it): a reading and reads that take that long, as on a pod whose
// CPU the host throttles. Both start at none. It is set before the guard runs.
func slowMark(h *harness) (atMark, perRead *atomic.Int64) {
	atMark, perRead = &atomic.Int64{}, &atomic.Int64{}
	record := h.g.smapsRead
	h.g.smapsRead = func(pid int) {
		if record != nil {
			record(pid)
		}
		h.clock.advance(time.Duration(perRead.Load()))
	}
	h.g.observe = func(time.Time, uint64, uint64) { h.clock.advance(time.Duration(atMark.Load())) }
	return atMark, perRead
}

// requireChosenBy fails unless the guard's one ended line for pid says rule put it first, names
// sizes as where the sizes it was chosen by came from and takes no parent's size off, just before
// the executable (INFRA-3531 R3 of spec version 31, R1 of spec version 33).
func requireChosenBy(h *harness, pid int, rule, sizes string) {
	h.t.Helper()
	requireRankedBy(h, pid, rule, sizes, 0)
}

// requireRankedBy is requireChosenBy with lessParent the bytes the line says the process's rank
// did not count.
func requireRankedBy(h *harness, pid int, rule, sizes string, lessParent uint64) {
	h.t.Helper()
	requireEndedWith(h, pid, fmt.Sprintf(" rule=%s sizes=%s less_parent=%d new_read=", rule, sizes, lessParent))
}

// requireNewRead fails unless the guard's one ended line for pid says newRead of what the reads at
// the mark read of the processes new to the stay (lines.go).
func requireNewRead(h *harness, pid int, newRead string) {
	h.t.Helper()
	requireEndedWith(h, pid, " new_read="+newRead+" ")
}

// requireEndedWith fails unless the guard has one ended line for pid, and its fields before the
// executable, whose name may hold any text, hold fields, a space after the last of them.
func requireEndedWith(h *harness, pid int, fields string) {
	h.t.Helper()
	lines := h.log.with(fmt.Sprintf("ended pid=%d ", pid))
	if len(lines) == 1 {
		if before, _, _ := strings.Cut(lines[0], ` executable="`); strings.Contains(before+" ", fields) {
			return
		}
	}
	h.t.Fatalf("the ended lines of pid %d are %q, want one with %q; the log:\n%s", pid, lines, fields, strings.Join(h.log.all(), "\n"))
}

// requireSizeAsOfKill fails t, and lets it go on, unless kept, the sizes as of a kill (atKill or
// atFirstKill), holds want for the process key names: its size with its fork flag. why starts
// with the kill the size is as of, and says why want is that size.
func requireSizeAsOfKill(t *testing.T, kept map[procKey]forkRead, key procKey, want forkRead, why string) {
	t.Helper()
	if got, ok := kept[key]; !ok || got != want {
		t.Errorf("pid %d's kept size is %d MiB from a read with fork=%t (kept %t), want %d MiB with fork=%t %s",
			key.pid, got.size/mib, got.fork, ok, want.size/mib, want.fork, why)
	}
}

// Of the held processes new to the stay, the reads again at the mark (rereadHeld) take the newest
// by start time first (INFRA-3531 R1 of spec version 31): a runaway that began just before the
// band's last reading is among the newest. A parent holds a block of 1.5 GiB through the band's
// two readings; at the second, it has forked pid 701, which reports the block as its own, and pid
// 710, newer, has started at 50 MiB. Each has that one band read. As the reading reaches the mark
// pid 710 grows 64 MiB, and the reads take 60 ms each, so the budget allows one: the guard reads
// pid 710 alone and ends it, the one that grew.
func TestMemoryGuardReadsAgainAtTheMarkTheNewestProcessNewToTheStayFirst(t *testing.T) {
	const block = 1536 * mib
	pod := newFakePod(t)
	pod.add(agent(gib), fakeProcess{pid: 700, ppid: 100, start: 5000, args: []string{"python3", "pool.py"}, anon: block})
	pod.setAnon(3200 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	reads := recordReads(h)
	_, perRead := slowMark(h)
	h.run()
	grower := fakeProcess{pid: 710, ppid: 100, start: 5100, args: []string{"python3", "grow.py"}, anon: 50 * mib}
	pod.add(fakeProcess{pid: 701, ppid: 700, start: 5050, args: []string{"python3", "pool.py"}, anon: block}, grower)
	pod.setAnon(3300 * mib)
	h.tick()
	inTheBand := len(reads())
	pod.resize(&grower, grower.anon+64*mib)
	pod.setAnon(3500 * mib)
	perRead.Store(int64(60 * time.Millisecond))
	h.tick()
	requireMarkKill(h, 710, 114*mib)
	requireChosenBy(h, 710, "grew", "reread")
	if got, want := readBeforeTheKill(reads()[inTheBand:]), []int{710}; !slices.Equal(got, want) {
		t.Fatalf("before the kill the guard read the smaps of %v, want the newest's alone: %v", got, want)
	}
}

// The reads again at the mark (rereadHeld) take the held processes in a fixed order: first those
// that grew in the band, the most grown across the stay first, then those new to the stay, the
// newest by start time first; one flat through two band reads or more is not read. Pid 710 grows
// 50 MiB and pid 711 20 MiB between the band's first two readings, and pid 700 sleeps through all
// four; pid 722, of 200 MiB, and pids 720 and 721, both of 300 MiB, pid 721 the newest and pid 722
// the oldest, start at the band's last reading. Nothing grows at the mark, and the guard reads pids
// 710, 711, 721, 720 and 722 in that order. No process has started since, and it ends pid 721, the
// newer of the two largest that are new to the stay, before pid 700, older and three times as large
// (INFRA-3531 R1 of spec version 31).
func TestMemoryGuardReadsAgainAtTheMarkTheBandsGrowersFirstThenTheProcessesNewToTheStayNewestFirst(t *testing.T) {
	pod := newFakePod(t)
	most := fakeProcess{pid: 710, ppid: 100, args: []string{"python3", "grow.py"}, anon: 300 * mib}
	less := fakeProcess{pid: 711, ppid: 100, args: []string{"python3", "grow.py"}, anon: 300 * mib}
	pod.add(agent(2*gib), most, less, fakeProcess{pid: 700, ppid: 100, args: []string{"python3", "pool.py"}, anon: 900 * mib})
	pod.setAnon(3100 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	reads := recordReads(h)
	h.run()
	pod.resize(&most, 350*mib)
	pod.resize(&less, 320*mib)
	pod.setAnon(3200 * mib)
	h.tick()
	pod.setAnon(3300 * mib)
	h.tick()
	pod.add(
		fakeProcess{pid: 720, ppid: 100, start: 7000, args: []string{"python3", "late.py"}, anon: 300 * mib},
		fakeProcess{pid: 721, ppid: 100, start: 7100, args: []string{"python3", "late.py"}, anon: 300 * mib},
		fakeProcess{pid: 722, ppid: 100, start: 6900, args: []string{"python3", "late.py"}, anon: 200 * mib},
	)
	pod.setAnon(3400 * mib)
	h.tick()
	inTheBand := len(reads())
	pod.setAnon(3500 * mib)
	h.tick()
	requireMarkKill(h, 721, 300*mib)
	requireChosenBy(h, 721, "new", "reread")
	if got, want := readOrderBeforeTheKill(reads()[inTheBand:]), []int{710, 711, 721, 720, 722}; !slices.Equal(got, want) {
		t.Fatalf("before the kill the guard read the smaps of %v in that order, want %v", got, want)
	}
}

// At the reading at the mark, a held process new to the stay that the reads again reach, one the
// band read at its last reading alone, ends before an older, larger held process where nothing
// grew over the window, though no process has started since the band's last reading (INFRA-3531
// R1 of spec version 31); one the band read at its last two readings is not new, and the largest
// ends. Pid 700 sleeps at 900 MiB through every band reading. Pid 710, of 200 MiB, starts before
// the band's last reading, or before its last two, and has not grown at the mark: read once, it is
// read again there and ended; read twice, it is not read again, and pid 700 ends on the band's
// reads alone.
func TestMemoryGuardEndsAHeldProcessNewToTheStayBeforeAnOlderLargerOneWhereNoneStartedSince(t *testing.T) {
	for _, tc := range []struct {
		name        string
		bandReads   int
		want        int
		size        uint64
		rule, sizes string
		reread      []int
	}{
		{"read at the band's last reading alone", 1, 710, 200 * mib, "new", "reread", []int{710}},
		{"read at the band's last two readings", 2, 700, 900 * mib, "largest", "band", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var identities func() []int
			var reads func() []smapsReadAt
			pod, h := heldSleeper(t, protect("tester", 100), func(h *harness) {
				reads = recordReads(h)
				identities = slowIdentities(h, 0)
			})
			pod.add(fakeProcess{pid: 710, ppid: 100, args: []string{"python3", "late.py"}, anon: 200 * mib})
			for range tc.bandReads {
				pod.setAnon(3400 * mib)
				h.tick()
			}
			inTheBand := len(reads())
			pod.setAnon(3500 * mib)
			h.tick()
			requireMarkKill(h, tc.want, tc.size)
			requireChosenBy(h, tc.want, tc.rule, tc.sizes)
			if got := readBeforeTheKill(reads()[inTheBand:]); !slices.Equal(got, tc.reread) {
				t.Fatalf("before the kill the guard read the smaps of %v, want %v", got, tc.reread)
			}
			if got := identities(); len(got) != 0 {
				t.Fatalf("at the mark the guard read the identities of %v, want none: no process started since", got)
			}
		})
	}
}

// readOrderBeforeTheKill is the pids of reads whose smaps the guard's loop read before its first
// kill, in the order it read them.
func readOrderBeforeTheKill(reads []smapsReadAt) []int {
	var order []int
	for _, r := range reads {
		if r.killsBefore == 0 && !r.scan {
			order = append(order, r.pid)
		}
	}
	return order
}

// Whatever the budget, the guard reads at least one process new to the stay at the mark where one
// exists (INFRA-3531 R1 of spec version 31: "and at least one of them"): where the reads again of
// the band's growers spent the half interval and the listing finds no process started since the
// band's last reading, it reads the newest held process new to the stay before it decides, and
// only it. Pids 710 and 711 grow between the band's first two readings and sleep from then on;
// pid 720, of 300 MiB, and pid 721, newer, of 100 MiB, start at the band's last reading. Nothing
// grows at the mark, and each smaps read takes 60 ms, more than the budget: the guard reads pid
// 710, the band's most grown, passes over pid 711, lists the processes, and then reads pid 721.
// Pid 721 is the one process new to the stay that it read, and it ends, before pid 720, which no
// read reached, and before the larger pids 710 and 711.
func TestMemoryGuardReadsTheNewestHeldProcessNewToTheStayWhereTheBandsGrowersSpentTheBudget(t *testing.T) {
	pod := newFakePod(t)
	most := fakeProcess{pid: 710, ppid: 100, args: []string{"python3", "grow.py"}, anon: 300 * mib}
	less := fakeProcess{pid: 711, ppid: 100, args: []string{"python3", "grow.py"}, anon: 300 * mib}
	pod.add(agent(2*gib), most, less)
	pod.setAnon(3100 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	reads := recordReads(h)
	identities := slowIdentities(h, 0)
	_, perRead := slowMark(h)
	h.run()
	pod.resize(&most, 350*mib)
	pod.resize(&less, 320*mib)
	pod.setAnon(3200 * mib)
	h.tick()
	pod.setAnon(3300 * mib)
	h.tick()
	pod.add(
		fakeProcess{pid: 720, ppid: 100, start: 7000, args: []string{"python3", "late.py"}, anon: 300 * mib},
		fakeProcess{pid: 721, ppid: 100, start: 7100, args: []string{"python3", "late.py"}, anon: 100 * mib},
	)
	pod.setAnon(3400 * mib)
	h.tick()
	inTheBand := len(reads())
	pod.setAnon(3500 * mib)
	perRead.Store(int64(60 * time.Millisecond))
	h.tick()
	requireMarkKill(h, 721, 100*mib)
	requireChosenBy(h, 721, "new", "reread")
	if got, want := readOrderBeforeTheKill(reads()[inTheBand:]), []int{710, 721}; !slices.Equal(got, want) {
		t.Fatalf("before the kill the guard read the smaps of %v in that order, want %v", got, want)
	}
	if got := identities(); len(got) != 0 {
		t.Fatalf("at the mark the guard read the identities of %v, want none: no process started since", got)
	}
}

// A held process new to the stay that no read at the mark reached is not among the new ones the
// order takes there (INFRA-3531 R1 of spec version 31): the largest of the ones the guard read
// ends. Pid 700 sleeps at 900 MiB through every band reading; pid 720, of 300 MiB, and pid 721,
// newer, of 100 MiB, start at the band's last reading. Each smaps read at the mark takes 60 ms,
// more than the budget: the guard reads pid 721 alone. It has read a process new to the stay that
// it may end, so it reads no other, and pid 721 ends, though pid 720 is larger.
func TestMemoryGuardLeavesAHeldProcessNewToTheStayThatNoReadReachedOutOfTheNewOnes(t *testing.T) {
	var reads func() []smapsReadAt
	var perRead *atomic.Int64
	pod, h := heldSleeper(t, protect("tester", 100), func(h *harness) {
		reads = recordReads(h)
		_, perRead = slowMark(h)
	})
	pod.add(
		fakeProcess{pid: 720, ppid: 100, start: 7000, args: []string{"python3", "late.py"}, anon: 300 * mib},
		fakeProcess{pid: 721, ppid: 100, start: 7100, args: []string{"python3", "late.py"}, anon: 100 * mib},
	)
	pod.setAnon(3400 * mib)
	h.tick()
	inTheBand := len(reads())
	pod.setAnon(3500 * mib)
	perRead.Store(int64(60 * time.Millisecond))
	h.tick()
	requireMarkKill(h, 721, 100*mib)
	requireChosenBy(h, 721, "new", "reread")
	if got, want := readOrderBeforeTheKill(reads()[inTheBand:]), []int{721}; !slices.Equal(got, want) {
		t.Fatalf("before the kill the guard read the smaps of %v, want %v", got, want)
	}
}

// spentBudget is a pod at the band's third reading whose one band grower spends, at the mark, the
// budget of the reads there: the agent holds 2 GiB, pid 700 sleeps at 900 MiB, and pid 705 grows
// 50 MiB between the band's first two readings and sleeps from then on, so the reads again at the
// mark take it first.
type spentBudget struct {
	pod        *fakePod
	h          *harness
	reads      func() []smapsReadAt
	identities func() []int
	perRead    *atomic.Int64
}

func newSpentBudget(t *testing.T, classify Classifier) *spentBudget {
	t.Helper()
	pod := newFakePod(t)
	grower := fakeProcess{pid: 705, ppid: 100, args: []string{"python3", "grow.py"}, anon: 300 * mib}
	pod.add(agent(2*gib), grower, fakeProcess{pid: 700, ppid: 100, args: []string{"python3", "pool.py"}, anon: 900 * mib})
	pod.setAnon(3100 * mib)
	r := &spentBudget{pod: pod, h: newHarness(t, pod, classify)}
	r.reads = recordReads(r.h)
	r.identities = slowIdentities(r.h, 0)
	_, r.perRead = slowMark(r.h)
	r.h.run()
	pod.resize(&grower, 350*mib)
	pod.setAnon(3200 * mib)
	r.h.tick()
	pod.setAnon(3300 * mib)
	r.h.tick()
	return r
}

// atTheMark takes the band's last reading, and then the reading at the mark once started, the
// processes that start between the two, are there, each smaps read at the mark taking 60 ms, more
// than the budget. It answers the pids whose smaps the guard read at the mark before its kill, in
// order.
func (r *spentBudget) atTheMark(started ...fakeProcess) []int {
	r.h.t.Helper()
	r.pod.setAnon(3400 * mib)
	r.h.tick()
	inTheBand := len(r.reads())
	r.pod.add(started...)
	r.pod.setAnon(3500 * mib)
	r.perRead.Store(int64(60 * time.Millisecond))
	r.h.tick()
	return readOrderBeforeTheKill(r.reads()[inTheBand:])
}

// The reads of the processes new to the stay go first to those with one band read, and then to
// those with no earlier read, the ones started since the band's last reading (INFRA-3531 R1 of
// spec version 32). The read of pid 705, the band's grower, spends the budget, which leaves the one
// read the guard makes whatever the budget: it goes to pid 720, of 100 MiB, which the band read
// once, before pid 830, newer and larger, which started since. The guard has then read a process
// new to the stay that it may end, and reads nothing more: it lists no process, and pid 720 ends.
func TestMemoryGuardReadsPastTheBudgetAProcessWithOneBandReadBeforeANewerOneStartedSince(t *testing.T) {
	r := newSpentBudget(t, protect("tester", 100))
	r.pod.add(fakeProcess{pid: 720, ppid: 100, start: 7000, args: []string{"python3", "late.py"}, anon: 100 * mib})
	order := r.atTheMark(fakeProcess{pid: 830, ppid: 100, start: 8000, args: []string{"python3", "new.py"}, anon: 300 * mib})
	requireMarkKill(r.h, 720, 100*mib)
	requireChosenBy(r.h, 720, "new", "reread")
	if want := []int{705, 720}; !slices.Equal(order, want) {
		t.Fatalf("before the kill the guard read the smaps of %v in that order, want %v", order, want)
	}
	if got := r.identities(); len(got) != 0 {
		t.Fatalf("at the mark the guard read the identities of %v, want none", got)
	}
}

// The read the guard makes past the budget goes to the newest process with one band read that it
// may end (INFRA-3531 R1 of spec version 32). Pid 730, an Oh My Pi helper of 1200 MiB that the
// classifier protects, and pid 720, older, of 100 MiB, start at the band's last reading. The read
// of pid 705 spends the budget, and the guard then reads pid 720, and at no reading pid 730, and
// ends pid 720.
func TestMemoryGuardReadsPastTheBudgetTheNewestProcessWithOneBandReadThatItMayEnd(t *testing.T) {
	r := newSpentBudget(t, protectHelpers)
	r.pod.add(
		fakeProcess{pid: 720, ppid: 100, start: 7000, args: []string{"python3", "late.py"}, anon: 100 * mib},
		fakeProcess{pid: 730, ppid: 100, start: 7100, name: "omp", exe: "/opt/omp/bin/omp", args: []string{"omp", "__omp_worker_daemon_broker"}, anon: 1200 * mib},
	)
	order := r.atTheMark()
	requireMarkKill(r.h, 720, 100*mib)
	requireChosenBy(r.h, 720, "new", "reread")
	if want := []int{705, 720}; !slices.Equal(order, want) {
		t.Fatalf("before the kill the guard read the smaps of %v in that order, want %v", order, want)
	}
	for _, read := range r.reads() {
		if read.pid == 730 && !read.scan {
			t.Fatalf("the guard read the smaps of the protected pid 730")
		}
	}
}

// Where no held process is new to the stay and the budget is spent, the search reads the processes
// started since the band's last reading past the budget, the newest first, until it has read one
// the guard may end, and then stops (INFRA-3531 R1 of spec version 32). The read of pid 705 spends
// the budget. Pid 820, of 300 MiB, pid 821, of 100 MiB, and pid 830, the newest, an Oh My Pi
// helper that the classifier protects, start as the reading reaches the mark. The guard reads the
// identity of pid 830, which it may not end, then that of pid 821 and its smaps, and stops: pid
// 821 ends, and pid 820, larger, is not read.
func TestMemoryGuardSearchReadsPastTheBudgetUntilOneProcessItMayEnd(t *testing.T) {
	r := newSpentBudget(t, protectHelpers)
	order := r.atTheMark(
		fakeProcess{pid: 820, ppid: 100, start: 8000, args: []string{"python3", "new.py"}, anon: 300 * mib},
		fakeProcess{pid: 821, ppid: 100, start: 8100, args: []string{"python3", "new.py"}, anon: 100 * mib},
		fakeProcess{pid: 830, ppid: 100, start: 8200, name: "omp", exe: "/opt/omp/bin/omp", args: []string{"omp", "__omp_worker_daemon_broker"}, anon: 1200 * mib},
	)
	requireMarkKill(r.h, 821, 100*mib)
	requireChosenBy(r.h, 821, "new", "search")
	if want := []int{705, 821}; !slices.Equal(order, want) {
		t.Fatalf("before the kill the guard read the smaps of %v in that order, want %v", order, want)
	}
	if got, want := r.identities(), []int{830, 821}; !slices.Equal(got, want) {
		t.Fatalf("at the mark the guard read the identities of %v, want %v", got, want)
	}
}

// A process's reads of its stay in the band keep their storage from one reading to the next:
// keeping the band stays of processes read before allocates nothing, and keeps one stay for each.
func TestMemoryGuardKeepsBandStaysAllocatingNothingForAProcessReadBefore(t *testing.T) {
	h := newHarness(t, newFakePod(t), nil)
	cs := make([]candidate, 50)
	table := &Table{byPID: make(map[int]*Process, len(cs))}
	for i := range cs {
		cs[i] = candidate{Process: &Process{PID: 1000 + i, StartTime: uint64(i)}, size: uint64(i) * mib}
		table.byPID[cs[i].PID] = cs[i].Process
	}
	h.g.keepStays(cs, table)
	allocs := testing.AllocsPerRun(100, func() {
		h.g.keepStays(cs, table)
	})
	if allocs != 0 {
		t.Fatalf("a reading's band stays allocate %v times, want none", allocs)
	}
	if len(h.g.stays) != len(cs) {
		t.Fatalf("the guard keeps the stays of %d processes, want %d", len(h.g.stays), len(cs))
	}
	for key, stay := range h.g.stays {
		if stay.least != uint64(key.start)*mib || stay.grew {
			t.Fatalf("the stay of pid %d is %+v, want its one size and no growth", key.pid, stay)
		}
	}
}

// A process's reads keep their storage from one reading to the next: keeping the reads of
// processes read before, with their count of the stay's readings, allocates nothing, and keeps one
// count for each, of every reading in a row.
func TestMemoryGuardCountsTheReadingsOfAStayAllocatingNothingForAProcessReadBefore(t *testing.T) {
	h := newHarness(t, newFakePod(t), nil)
	cs := make([]candidate, 50)
	table := &Table{byPID: make(map[int]*Process, len(cs))}
	for i := range cs {
		cs[i] = candidate{Process: &Process{PID: 1000 + i, StartTime: uint64(i)}, size: uint64(i) * mib}
		table.byPID[cs[i].PID] = cs[i].Process
	}
	now := testStart
	for range int(growthWindow/Defaults().Interval) + 1 {
		now = now.Add(Defaults().Interval)
		h.g.keepSizes(now, cs, table)
	}
	const runs = 100
	allocs := testing.AllocsPerRun(runs, func() {
		now = now.Add(Defaults().Interval)
		h.g.keepSizes(now, cs, table)
	})
	if allocs != 0 {
		t.Fatalf("a reading's reads and counts allocate %v times, want none", allocs)
	}
	if len(h.g.sizes) != len(cs) {
		t.Fatalf("the guard keeps the reads of %d processes, want %d", len(h.g.sizes), len(cs))
	}
	// AllocsPerRun runs the function once more before it counts.
	want := int(growthWindow/Defaults().Interval) + 1 + runs + 1
	for key, r := range h.g.sizes {
		if r.readings != want || cs[key.start].newToStay {
			t.Fatalf("pid %d has %d readings of the stay and is new %t, want %d and not new", key.pid, r.readings, cs[key.start].newToStay, want)
		}
	}
}

// requireMarkKill fails unless the guard's one kill, at the reading at the mark of 3500 MiB, ended
// pid at size, and it went on with the rise: it wrote no stopped line and holds the killed process
// alone.
func requireMarkKill(h *harness, pid int, size uint64) {
	h.t.Helper()
	h.requireKilled(pid)
	ended := fmt.Sprintf("ended pid=%d role=tester size=%d reading=%d ", pid, size, 3500*mib)
	if got := h.log.with(ended); len(got) != 1 {
		h.t.Fatalf("the ended lines are %q, want one starting %q; the log:\n%s", h.log.with("ended"), linePrefix+ended, strings.Join(h.log.all(), "\n"))
	}
	if stopped := h.log.with("stopped"); len(stopped) != 0 {
		h.t.Fatalf("the guard gave the rise up at the reading at the mark: %q", stopped)
	}
	if held := h.signal.held(); held != 1 {
		h.t.Fatalf("the guard holds %d processes, want the one it killed alone", held)
	}
}

// Where it cannot end the first of what the band holds, the guard assesses the reading at the mark
// and acts on it, as at any reading of a rise, and goes on with the rise (INFRA-3531 T16). The band
// holds pid 301 first, which grew 20 MiB over its two readings, with pid 300 behind it, which did
// not; as the reading reaches the mark pid 300 grows 300 MiB, so that reading's own order has pid
// 300 first. Where pid 301 runs, the guard ends it on the band's reads, at the size the band read.
// Where it has exited (a zombie its parent has not reaped, whose handle reads exited), where its
// pid names a process started since (its start time changed), or where its kill is refused, the
// guard ends pid 300 at the size the reading at the mark read, and sends no kill to a process that
// exited or took the pid.
func TestMemoryGuardAssessesTheReadingAtTheMarkWhereItCannotEndTheHeldFirst(t *testing.T) {
	idle := fakeProcess{pid: 301, ppid: 100, args: []string{"python3", "idle.py"}, anon: 600 * mib}
	refused := func(pid int) error {
		if pid == 301 {
			return os.NewSyscallError("pidfd_send_signal", syscall.EPERM)
		}
		return nil
	}
	for _, tc := range []struct {
		name string
		// atTheMark changes pid 301 as the reading reaches the mark.
		atTheMark func(h *harness)
		want      int
		size      uint64
		tried     []int
	}{
		{"the held first runs", func(*harness) {}, 301, 600 * mib, []int{301}},
		{"the held first has exited", func(h *harness) {
			zombie := idle
			zombie.zombie = true
			h.pod.add(zombie)
			h.signal.exit(301)
		}, 300, 700 * mib, []int{300}},
		{"its pid names a process started since", func(h *harness) {
			h.pod.add(fakeProcess{pid: 301, ppid: 1, start: 9999, args: []string{"sleep", "60"}, anon: 10 * mib})
		}, 300, 700 * mib, []int{300}},
		{"its kill is refused", func(h *harness) {
			h.signal.mu.Lock()
			defer h.signal.mu.Unlock()
			h.signal.killErr = refused
		}, 300, 700 * mib, []int{301, 300}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			grower := fakeProcess{pid: 300, ppid: 100, args: []string{"python3", "grow.py"}, anon: 400 * mib}
			smaller := idle
			smaller.anon = 580 * mib
			pod.add(agent(2*gib), grower, smaller)
			pod.setAnon(3200 * mib)
			h := newHarness(t, pod, protect("tester", 100)).run()
			pod.add(idle)
			pod.setAnon(3300 * mib)
			h.tick()
			pod.resize(&grower, 700*mib)
			tc.atTheMark(h)
			pod.setAnon(3500 * mib)
			h.tick()
			requireMarkKill(h, tc.want, tc.size)
			if tried := h.signal.attempts(); !slices.Equal(tried, tc.tried) {
				t.Fatalf("the guard tried to kill %v, want %v", tried, tc.tried)
			}
		})
	}
}

// Where nothing is held at the reading at the mark, the guard assesses that reading and acts on it,
// as at any reading of a rise (INFRA-3531 T16): where the reading crossed the whole band within one
// interval, from below the band to the mark, and where the guard was off at the reading before, in
// the band, and so read and held nothing. Where the reading before was an armed guard's in the
// band, it ends the first of what that reading held, pid 301, which grew 20 MiB over the band's
// reads, though pid 300 grew 300 MiB as the reading reached the mark. Elsewhere it ends pid 300,
// the larger at the reading at the mark, at the size that reading read.
func TestMemoryGuardAssessesTheReadingAtTheMarkWhereNothingIsHeld(t *testing.T) {
	for _, tc := range []struct {
		name string
		// before is the reading before the one at the mark, and off whether the guard was off at
		// it; held is how many processes it holds after it.
		before uint64
		off    bool
		held   int
		want   int
		size   uint64
	}{
		{"an armed guard's reading in the band before", 3300 * mib, false, 2, 301, 600 * mib},
		{"a reading below the band before", 3000 * mib, false, 0, 300, 700 * mib},
		{"the guard off at the reading in the band before", 3300 * mib, true, 0, 300, 700 * mib},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			grower := fakeProcess{pid: 300, ppid: 100, args: []string{"python3", "grow.py"}, anon: 400 * mib}
			idle := fakeProcess{pid: 301, ppid: 100, args: []string{"python3", "idle.py"}, anon: 580 * mib}
			pod.add(agent(2*gib), grower, idle)
			pod.setAnon(3200 * mib)
			h := newHarness(t, pod, protect("tester", 100)).run()
			if tc.off {
				h.g.Apply("tester", nil, false)
			}
			pod.resize(&idle, 600*mib)
			pod.setAnon(tc.before)
			h.tick()
			if got := len(h.g.held); got != tc.held {
				t.Fatalf("after the reading before the mark the guard holds %d processes, want %d", got, tc.held)
			}
			if tc.off {
				h.g.Apply("tester", &shimwire.LauncherMemoryGuard{ActPercent: 85, FloorPercent: 10, WaitSeconds: 5, IntervalMilliseconds: 100}, false)
			}
			pod.resize(&grower, 700*mib)
			pod.setAnon(3500 * mib)
			h.tick()
			requireMarkKill(h, tc.want, tc.size)
		})
	}
}

// Where the held sizes are under the floor, or name no process, the guard assesses the reading at
// the mark and acts on it, and never gives the rise up on the held sizes alone (INFRA-3531 T16).
// Pid 300 grows to 700 MiB as the reading reaches the mark, so that reading's own sizes hold the
// floor of 409.6 MiB. Where the band held pid 300 at 300 MiB and pid 301 at 600 MiB, which hold the
// floor, and pid 301 grew over the band's reads, the guard ends the held first, pid 301. Where it
// held them at 100 and 200 MiB, under the floor, though pid 301 grew, and where it held no process,
// neither yet started, the guard ends pid 300 at the size the reading at the mark read, and writes
// no stopped line.
func TestMemoryGuardAssessesTheReadingAtTheMarkWhereTheHeldSizesAreUnderTheFloorOrNameNoProcess(t *testing.T) {
	for _, tc := range []struct {
		name string
		// first are the processes at the band's first reading, by pid, at their sizes there, and
		// next is pid 301's size at its second, which it keeps at the mark.
		first map[int]uint64
		next  uint64
		want  int
		size  uint64
	}{
		{"the held sizes hold the floor", map[int]uint64{300: 300 * mib, 301: 580 * mib}, 600 * mib, 301, 600 * mib},
		{"the held sizes are under the floor", map[int]uint64{300: 100 * mib, 301: 180 * mib}, 200 * mib, 300, 700 * mib},
		{"the band held no process", nil, 0, 300, 700 * mib},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			pod.add(agent(2 * gib))
			grower := fakeProcess{pid: 300, ppid: 100, args: []string{"python3", "grow.py"}}
			if size, ok := tc.first[300]; ok {
				pod.resize(&grower, size)
			}
			idle := fakeProcess{pid: 301, ppid: 100, args: []string{"python3", "idle.py"}}
			if size, ok := tc.first[301]; ok {
				pod.resize(&idle, size)
			}
			pod.setAnon(3200 * mib)
			h := newHarness(t, pod, protect("tester", 100)).run()
			if tc.next != 0 {
				pod.resize(&idle, tc.next)
			}
			pod.setAnon(3300 * mib)
			h.tick()
			if got := len(h.g.held); got != len(tc.first) {
				t.Fatalf("the band holds %d processes, want %d", got, len(tc.first))
			}
			pod.resize(&grower, 700*mib)
			pod.setAnon(3500 * mib)
			h.tick()
			requireMarkKill(h, tc.want, tc.size)
		})
	}
}

// Of the processes it may end, the guard ends first the one that grew the most over the window,
// whatever their sizes: pid 301, which grew 80 MiB at each reading, before pid 300, which grew 20
// MiB, and before pid 302, the largest, which did not grow. At the next rise nothing grows, and
// it ends the largest, pid 302.
func TestMemoryGuardEndsTheMostGrownFirstAndTheLargestWhereNoneGrew(t *testing.T) {
	pod := newFakePod(t)
	slow := fakeProcess{pid: 300, ppid: 100, args: []string{"python3", "slow.py"}, anon: 200 * mib}
	fast := fakeProcess{pid: 301, ppid: 100, args: []string{"python3", "fast.py"}, anon: 300 * mib}
	pod.add(agent(2*gib), slow, fast, fakeProcess{pid: 302, ppid: 100, args: []string{"python3", "idle.py"}, anon: 900 * mib})
	pod.setAnon(3100 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	// Each kill takes the reading below the band, which ends the rise.
	h.signal.onKill = exitFreeing(pod, 700*mib)
	h.run()
	for i, reading := range []uint64{3300, 3500} {
		pod.resize(&slow, slow.anon+20*mib)
		pod.resize(&fast, fast.anon+80*mib)
		pod.setAnon(reading * mib)
		h.tick()
		if i == 0 {
			h.requireKilled()
		}
	}
	h.requireKilled(301)
	h.tick()

	for _, reading := range []uint64{3100, 3300, 3500} {
		pod.setAnon(reading * mib)
		h.tick()
	}
	h.requireKilled(301, 302)
}

// A process with no earlier read in the window has not grown, however large its one read: a fresh
// fork under gVisor reads its parent's shared pages as its own. Pid 310, forked at the band's last
// reading before the mark and read there at 900 MiB, is held with that one read, and at the reading
// at the mark it is not ended before pid 300, which grew 50 MiB over the band's reads, as it would
// be if a missing read counted as a size of 0.
func TestMemoryGuardCountsAProcessWithNoEarlierReadAsNotGrown(t *testing.T) {
	pod := newFakePod(t)
	grower := fakeProcess{pid: 300, ppid: 100, args: []string{"python3", "grow.py"}, anon: 300 * mib}
	pod.add(agent(2*gib), grower)
	pod.setAnon(3100 * mib)
	h := newHarness(t, pod, protect("tester", 100)).run()
	pod.resize(&grower, 350*mib)
	pod.add(fakeProcess{pid: 310, ppid: 100, args: []string{"python3", "worker.py"}, anon: 900 * mib})
	pod.setAnon(3300 * mib)
	h.tick()
	pod.resize(&grower, 400*mib)
	pod.setAnon(3500 * mib)
	h.tick()
	h.requireKilled(300)
}

// Growth under growthNoise, 1 MiB, over the window is none: pid 300, 1020 KiB larger at the band's
// second reading than at its first, ranks by its size behind the larger pid 301 at the reading at
// the mark, and 1 MiB larger it ends first.
func TestMemoryGuardCountsGrowthUnderOneMebibyteAsNone(t *testing.T) {
	for _, tc := range []struct {
		name   string
		growth uint64
		want   int
	}{
		{"1020 KiB", 1020 * kib, 301},
		{"1 MiB", mib, 300},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			grower := fakeProcess{pid: 300, ppid: 100, args: []string{"python3", "grow.py"}, anon: 400 * mib}
			pod.add(agent(2*gib), grower, fakeProcess{pid: 301, ppid: 100, args: []string{"python3", "idle.py"}, anon: 600 * mib})
			pod.setAnon(3100 * mib)
			h := newHarness(t, pod, protect("tester", 100)).run()
			pod.resize(&grower, grower.anon+tc.growth)
			pod.setAnon(3300 * mib)
			h.tick()
			pod.setAnon(3500 * mib)
			h.tick()
			h.requireKilled(tc.want)
		})
	}
}

// urgentBand is a pod whose agent holds 2 GiB beside pids 300, 301 and 302, which grow 20, 40 and
// 60 MiB at each reading (grow), and pid 303, the largest, which sleeps at 700 MiB; the guard has
// read the band's three readings, 3200 to 3400 MiB, and ended nothing. The fake pod's urgent share
// is 3788.8 MiB, 92.5% of its 4 GiB. grow leaves out each process the guard has killed: a killed
// process grows no more, whether or not it has exited.
func urgentBand(t *testing.T, onKill func(pod *fakePod) func(int) bool) (*fakePod, *harness, func(), *fakeProcess) {
	t.Helper()
	pod := newFakePod(t)
	growers := []*fakeProcess{
		{pid: 300, ppid: 100, args: []string{"python3", "grow.py"}, anon: 200 * mib},
		{pid: 301, ppid: 100, args: []string{"python3", "grow.py"}, anon: 300 * mib},
		{pid: 302, ppid: 100, args: []string{"python3", "grow.py"}, anon: 400 * mib},
	}
	idle := &fakeProcess{pid: 303, ppid: 100, args: []string{"python3", "idle.py"}, anon: 700 * mib}
	pod.add(agent(2*gib), *growers[0], *growers[1], *growers[2], *idle)
	pod.setAnon(3100 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	if onKill != nil {
		h.signal.onKill = onKill(pod)
	}
	h.run()
	grow := func() {
		t.Helper()
		killed := h.signal.kills()
		for i, g := range growers {
			if !slices.Contains(killed, g.pid) {
				pod.resize(g, g.anon+uint64(i+1)*20*mib)
			}
		}
	}
	for _, reading := range []uint64{3200, 3300, 3400} {
		grow()
		pod.setAnon(reading * mib)
		h.tick()
	}
	h.requireKilled()
	return pod, h, grow, idle
}

// At a reading at or above the urgent share, the mark plus half the distance from the mark to the
// limit, the guard ends every process it may end that grew over the window, each with an ended line
// of its own, and not only the first in its order: near the limit one kill a reading cannot absorb
// a burst of several growers (INFRA-3531 R1 of spec version 39). At the first reading at the mark,
// 3800 MiB, it ends pid 302, the most grown, by its tier, and then pids 301 and 300, the most grown
// first, by the urgent rule, and not pid 303, the largest, which did not grow. It reads the band's
// growers again there (rereadHeld) and each line carries the sizes and the new_read of that one
// decision. At 3780 MiB, below the urgent share, it ends pid 302 alone, on the band's held reads.
func TestMemoryGuardEndsEveryProcessThatGrewOverTheWindowAtAReadingAtOrAboveTheUrgentShare(t *testing.T) {
	for _, tc := range []struct {
		name    string
		reading uint64
		want    []endedChoice
		newRead string
	}{
		{"at 3800 MiB, at or above the urgent share", 3800,
			[]endedChoice{{302, "grew", "reread", 0}, {301, "urgent", "reread", 0}, {300, "urgent", "reread", 0}}, "0:0"},
		{"at 3780 MiB, below the urgent share", 3780, []endedChoice{{302, "grew", "band", 0}}, "-"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod, h, grow, _ := urgentBand(t, nil)
			grow()
			pod.setAnon(tc.reading * mib)
			h.tick()
			if got := endedChoices(h); !slices.Equal(got, tc.want) {
				t.Fatalf("at the reading at the mark the guard ended %+v, want %+v; the log:\n%s", got, tc.want, strings.Join(h.log.all(), "\n"))
			}
			for _, c := range tc.want {
				requireNewRead(h, c.pid, tc.newRead)
			}
			for _, k := range h.killed() {
				if k.ReadingBytes != tc.reading*mib {
					t.Fatalf("the kill of pid %d reports the reading %d, want %d", k.PID, k.ReadingBytes, tc.reading*mib)
				}
			}
		})
	}
}

// At a reading at or above the urgent share at the mark, a held process that grew over the window
// and that the reads again did not reach within half an interval is ended at that reading too: it
// keeps its growth by the held reads (INFRA-3531 R1 of spec version 39, "every process it may end
// that grew over the window"). Here each smaps read at the mark takes 60 ms, as under a pod's CPU
// throttle, so the reads again read pid 302, the most grown, alone, and pids 301 and 300 keep the
// growth the band read. A guard that took from them the growth of a read it did not make ended pid
// 302 alone at 3800 MiB and left the two others to the readings after it.
func TestMemoryGuardEndsAtAnUrgentReadingTheGrowersItDidNotReadAgainWithinHalfAnInterval(t *testing.T) {
	pod := newFakePod(t)
	growers := []*fakeProcess{
		{pid: 300, ppid: 100, args: []string{"python3", "grow.py"}, anon: 200 * mib},
		{pid: 301, ppid: 100, args: []string{"python3", "grow.py"}, anon: 300 * mib},
		{pid: 302, ppid: 100, args: []string{"python3", "grow.py"}, anon: 400 * mib},
	}
	idle := fakeProcess{pid: 303, ppid: 100, args: []string{"python3", "idle.py"}, anon: 700 * mib}
	pod.add(agent(2*gib), *growers[0], *growers[1], *growers[2], idle)
	pod.setAnon(3100 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	_, perRead := slowMark(h)
	h.run()
	grow := func() {
		for i, g := range growers {
			pod.resize(g, g.anon+uint64(i+1)*20*mib)
		}
	}
	for _, reading := range []uint64{3200, 3300, 3400} {
		grow()
		pod.setAnon(reading * mib)
		h.tick()
	}
	h.requireKilled()
	grow()
	perRead.Store(int64(60 * time.Millisecond))
	pod.setAnon(3800 * mib)
	h.tick()
	got := endedChoices(h)
	var ended []int
	for _, c := range got {
		ended = append(ended, c.pid)
	}
	if len(got) == 0 || got[0].pid != 302 || got[0].rule != "grew" || got[0].sizes != "reread" {
		t.Fatalf("at the urgent reading at the mark the guard ended %+v first, want pid 302 by rule=grew sizes=reread; the log:\n%s", got, strings.Join(h.log.all(), "\n"))
	}
	slices.Sort(ended)
	if want := []int{300, 301, 302}; !slices.Equal(ended, want) {
		t.Fatalf("at the urgent reading at the mark the guard ended %v, want %v, the two growers it did not read again among them; the log:\n%s", ended, want, strings.Join(h.log.all(), "\n"))
	}
	for _, c := range got[1:] {
		if c.rule != "urgent" {
			t.Fatalf("the guard ended pid %d by rule=%s at the urgent reading, want rule=urgent; the log:\n%s", c.pid, c.rule, strings.Join(h.log.all(), "\n"))
		}
	}
}

// After the kills of a reading at or above the urgent share the guard waits until every process it
// killed there has exited, and no longer than the wait setting; a fall and growth since the kill
// are measured from that one reading (INFRA-3531 R1 of spec version 39). At 3800 MiB it ends pids
// 302, 301 and 300. Where pid 300 lingers and pid 303 grows 100 MiB at each reading after, the
// reading not falling, the guard ends nothing while pid 300 has not exited; once it has, the next
// reading ends pid 303, and where it never does, the reading at which the wait has passed ends pid
// 303, pid 300 left out. Where all three exit and the next reading falls below 3800 MiB but stays
// at the mark, the guard ends pid 303 though nothing grew.
func TestMemoryGuardWaitsAfterTheKillsOfAnUrgentReadingUntilEveryKilledProcessHasExited(t *testing.T) {
	lingers := func(pod *fakePod) func(int) bool {
		exit := exitFreeing(pod, 0)
		return func(pid int) bool { return pid != 300 && exit(pid) }
	}
	for _, tc := range []struct {
		name   string
		onKill func(*fakePod) func(int) bool
		// then runs the readings after the mark's, given its idle pid 303 to grow.
		then func(t *testing.T, pod *fakePod, h *harness, idle *fakeProcess)
	}{
		{"pid 300 exits after two readings", lingers, func(t *testing.T, pod *fakePod, h *harness, idle *fakeProcess) {
			for _, reading := range []uint64{3850, 3900} {
				pod.resize(idle, idle.anon+100*mib)
				pod.setAnon(reading * mib)
				h.tick()
				h.requireKilled(302, 301, 300)
			}
			h.signal.exit(300)
			pod.remove(300)
			pod.resize(idle, idle.anon+100*mib)
			pod.setAnon(3950 * mib)
			h.tick()
			h.requireKilled(302, 301, 300, 303)
		}},
		{"pid 300 never exits", lingers, func(t *testing.T, pod *fakePod, h *harness, idle *fakeProcess) {
			pod.resize(idle, idle.anon+100*mib)
			pod.setAnon(3850 * mib)
			h.tick()
			h.requireKilled(302, 301, 300)
			pod.resize(idle, idle.anon+100*mib)
			pod.setAnon(3900 * mib)
			h.tickAfter(Defaults().Wait)
			h.requireKilled(302, 301, 300, 303)
		}},
		{"all exit and the reading falls", func(pod *fakePod) func(int) bool { return exitFreeing(pod, 0) },
			func(t *testing.T, pod *fakePod, h *harness, _ *fakeProcess) {
				pod.setAnon(3790 * mib)
				h.tick()
				h.requireKilled(302, 301, 300, 303)
				requireChosenBy(h, 303, "largest", "reading")
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod, h, grow, idle := urgentBand(t, tc.onKill)
			grow()
			pod.setAnon(3800 * mib)
			h.tick()
			h.requireKilled(302, 301, 300)
			tc.then(t, pod, h, idle)
			if stopped := h.log.with("stopped"); len(stopped) != 0 {
				t.Fatalf("the guard gave the rise up: %q", stopped)
			}
		})
	}
}

// The urgent share holds at every reading the guard ends something at, the go-on after a kill
// included (INFRA-3531 R1 of spec version 39). At the first reading at the mark, 3600 MiB, below
// the urgent share, the guard ends pid 302 alone, which exits. The next reading, 3850 MiB, has not
// fallen and pids 301 and 300 have grown since the kill: the guard ends pid 301 by its tier and pid
// 300 by the urgent rule, each on that reading's own sizes, and not pid 303, which did not grow.
func TestMemoryGuardEndsEveryProcessThatGrewAtAnUrgentReadingAfterAKill(t *testing.T) {
	pod, h, grow, _ := urgentBand(t, func(pod *fakePod) func(int) bool { return exitFreeing(pod, 0) })
	grow()
	pod.setAnon(3600 * mib)
	h.tick()
	h.requireKilled(302)
	grow()
	pod.setAnon(3850 * mib)
	h.tick()
	want := []endedChoice{{302, "grew", "band", 0}, {301, "grew", "reading", 0}, {300, "urgent", "reading", 0}}
	if got := endedChoices(h); !slices.Equal(got, want) {
		t.Fatalf("the guard ended %+v, want %+v; the log:\n%s", got, want, strings.Join(h.log.all(), "\n"))
	}
	requireNewRead(h, 301, "-")
	requireNewRead(h, 300, "-")
}

// Each kill of an urgent reading is a kill of its own: its own pidfd and its own start-time check
// (signalKill), and one that fails is noted against its process (noteKillFailure) and leaves the
// others to go on (INFRA-3531 R1 of spec version 39). Where pid 301's kill fails, pids 302 and 300
// still end at 3800 MiB. Where pid 302's, the first, fails, the guard sends none on the band's held
// reads, assesses that reading and acts on it, with pid 302 counted unread: it ends pid 301 and
// pid 300 at that same reading.
func TestMemoryGuardGoesOnWithTheOtherKillsOfAnUrgentReadingWhereOneFails(t *testing.T) {
	for _, tc := range []struct {
		name   string
		failed int
		want   []endedChoice
	}{
		{"an urgent kill fails", 301, []endedChoice{{302, "grew", "reread", 0}, {300, "urgent", "reread", 0}}},
		{"the first kill fails", 302, []endedChoice{{301, "grew", "reading", 0}, {300, "urgent", "reading", 0}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod, h, grow, _ := urgentBand(t, func(pod *fakePod) func(int) bool { return exitFreeing(pod, 0) })
			h.signal.mu.Lock()
			h.signal.killErr = func(pid int) error {
				if pid == tc.failed {
					return os.NewSyscallError("pidfd_send_signal", syscall.EPERM)
				}
				return nil
			}
			h.signal.mu.Unlock()
			grow()
			pod.setAnon(3800 * mib)
			h.tick()
			if got := endedChoices(h); !slices.Equal(got, tc.want) {
				t.Fatalf("the guard ended %+v, want %+v; the log:\n%s", got, tc.want, strings.Join(h.log.all(), "\n"))
			}
			if got := h.signal.attempts(); !slices.Contains(got, tc.failed) {
				t.Fatalf("the guard tried the kills of %v, want pid %d's among them", got, tc.failed)
			}
			want := fmt.Sprintf("launcher: memory guard: kill failed pid=%d ", tc.failed)
			if failed := h.log.with("kill failed"); len(failed) != 1 || !strings.HasPrefix(failed[0], want) {
				t.Fatalf("the kill-failed lines are %q, want one starting %q", failed, want)
			}
		})
	}
}

// Every kill of an urgent reading is sent before the guard reads the counter, which costs about
// 18 ms under gVisor, and before any of their ended lines and reports, so a grower's kill waits
// behind nothing it needs. The counter here moves by 1 MiB at each kill, and the reports, which
// carry the counter read once for the kills of a reading, carry its value after the last of the
// three; the lines and reports come in the order of the kills, with their sequences.
func TestMemoryGuardSendsEveryKillOfAnUrgentReadingBeforeItReadsTheCounter(t *testing.T) {
	const counter = 3 * gib
	sent := 0
	pod, h, grow, _ := urgentBand(t, func(pod *fakePod) func(int) bool {
		exit := exitFreeing(pod, 0)
		return func(pid int) bool {
			sent++
			pod.setCounter(counter + uint64(sent)*mib)
			return exit(pid)
		}
	})
	grow()
	pod.setAnon(3800 * mib)
	h.tick()
	h.requireKilled(302, 301, 300)
	kills := h.killed()
	for i, k := range kills {
		if k.CounterBytes != counter+3*mib {
			t.Fatalf("the report of pid %d carries the counter %d, want %d, read once every kill of the reading was sent", k.PID, k.CounterBytes, counter+3*mib)
		}
		if k.Sequence != uint64(i+1) {
			t.Fatalf("the report of pid %d has the sequence %d, want %d, in the order of the kills", k.PID, k.Sequence, i+1)
		}
	}
	want := []endedChoice{{302, "grew", "reread", 0}, {301, "urgent", "reread", 0}, {300, "urgent", "reread", 0}}
	if got := endedChoices(h); !slices.Equal(got, want) {
		t.Fatalf("the guard's ended lines are %+v, want %+v in the order of the kills", got, want)
	}
}

// newTierAtTheMark runs to the reading at the mark, of reading MiB, a pod whose agent holds 2 GiB
// beside pid 700, python3 pool.py of 1 GiB, and pid 303, python3 idle.py of 300 MiB, each read at
// the band's three readings, 3200 to 3400 MiB, so neither is new to the stay; and, where grower is
// set, pid 300, python3 grow.py, which grows 40 MiB at each reading. After the band's last reading
// three processes start: pid 701, a fork of pid 700 that runs its program and reports its 1 GiB as
// its own, so it ranks at nothing; pid 710, python3 worker.py of 300 MiB; and pid 711, the newest,
// of 200 MiB. Each smaps read at the mark takes perRead by the guard's clock. It answers the time of
// the reading at the mark by the guard's clock too.
func newTierAtTheMark(t *testing.T, grower bool, perRead time.Duration, reading uint64) (*harness, time.Time) {
	t.Helper()
	pod := newFakePod(t)
	parent := fakeProcess{pid: 700, ppid: 100, start: 5000, exe: "/usr/bin/python3.13", args: []string{"python3", "pool.py"}, anon: gib}
	pod.add(agent(2*gib), parent, fakeProcess{pid: 303, ppid: 100, start: 5100, args: []string{"python3", "idle.py"}, anon: 300 * mib})
	g := fakeProcess{pid: 300, ppid: 100, start: 5200, args: []string{"python3", "grow.py"}, anon: 200 * mib}
	if grower {
		pod.add(g)
	}
	pod.setAnon(3100 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	_, read := slowMark(h)
	h.run()
	grow := func() {
		if grower {
			pod.resize(&g, g.anon+40*mib)
		}
	}
	for _, r := range []uint64{3200, 3300, 3400} {
		grow()
		pod.setAnon(r * mib)
		h.tick()
	}
	h.requireKilled()
	pod.add(
		fakeProcess{pid: 701, ppid: 700, start: 7000, exe: "/usr/bin/python3.13", args: []string{"python3", "pool.py"}, anon: gib},
		fakeProcess{pid: 710, ppid: 100, start: 7100, args: []string{"python3", "worker.py"}, anon: 300 * mib},
		fakeProcess{pid: 711, ppid: 100, start: 7200, args: []string{"python3", "worker.py"}, anon: 200 * mib},
	)
	grow()
	pod.setAnon(reading * mib)
	read.Store(int64(perRead))
	markAt := h.clock.Now().Add(h.pending.d)
	h.tick()
	read.Store(0)
	return h, markAt
}

// At a reading at or above the urgent share, where the decision holds a process that is not new to
// the stay, the guard ends every process new to it that holds memory of its own, beside the first,
// and not a fork whose parent's size covers its own, which ranks at nothing (INFRA-3531 R1 of spec
// versions 41 and 42). At the reading at the mark, 3800 MiB, the search finds pids 701, 710 and
// 711 started since the band's last reading: it ends pid 710, the largest of the new tier, by that
// tier, and pid 711 by the urgent rule, each line with the decision's new_read, and not pid 701,
// nor pid 700 or pid 303, which are not new.
func TestMemoryGuardEndsAtAnUrgentReadingEveryNewProcessWithMemoryOfItsOwnAndNotAForkThatRanksAtNothing(t *testing.T) {
	h, _ := newTierAtTheMark(t, false, 0, 3800)
	want := []endedChoice{{710, "new", "search", 0}, {711, "urgent", "search", 0}}
	if got := endedChoices(h); !slices.Equal(got, want) {
		t.Fatalf("at the urgent reading at the mark the guard ended %+v, want %+v; the log:\n%s", got, want, strings.Join(h.log.all(), "\n"))
	}
	for _, c := range want {
		requireNewRead(h, c.pid, "3:2")
	}
}

// Below the urgent share a process new to the stay is ended only by the order of ends, one process
// a reading (INFRA-3531 R1 of spec version 41): at the reading at the mark, 3700 MiB, of the pod
// newTierAtTheMark builds with no grower, the guard ends pid 710, the largest of the new tier,
// alone, and not pid 711, new with memory of its own too.
func TestMemoryGuardEndsOneProcessNewToTheStayBelowTheUrgentShare(t *testing.T) {
	h, _ := newTierAtTheMark(t, false, 0, 3700)
	want := []endedChoice{{710, "new", "search", 0}}
	if got := endedChoices(h); !slices.Equal(got, want) {
		t.Fatalf("below the urgent share the guard ended %+v, want %+v; the log:\n%s", got, want, strings.Join(h.log.all(), "\n"))
	}
}

// At an urgent reading at the mark the guard searches for the processes started since the band's
// last reading though a held process grew, since, pids 700 and 303 not new to the stay, it ends
// every one new to it with memory of its own there (INFRA-3531 R1 of spec versions 41 and 42),
// and the window's growers come first: it ends pid 300, grown in the band and since, by its tier,
// and pids 710 and 711, found by the search, by the urgent rule. It sends pid 300's kill before
// the search, since a process the search finds has no growth over the window and cannot go before
// it: the first kill waits for no search it does not need (INFRA-3531 R1 of spec version 43). The
// search has no budget of its own: where each smaps read at the mark takes 60 ms, the read again
// of pid 300 spends the half interval, and pid 300's kill goes 60 ms after the reading at the
// mark, one read; the search, having read no process new to the stay with memory of its own,
// reads on, the newest first, and stops after the read in hand, pid 711's: pid 710, unread at this
// reading, is not ended at it. At 15b73ba6, which searched before that kill, pid 300's kill went
// 120 ms after the reading at the mark.
func TestMemoryGuardSearchesAtAnUrgentReadingAtTheMarkThoughAHeldProcessGrew(t *testing.T) {
	for _, tc := range []struct {
		name    string
		perRead time.Duration
		want    []endedChoice
		newRead string
		// firstKill is the time from the reading at the mark to the first kill.
		firstKill time.Duration
	}{
		{"reads that take no time", 0, []endedChoice{{300, "grew", "search", 0}, {710, "urgent", "search", 0}, {711, "urgent", "search", 0}}, "3:2", 0},
		{"each smaps read at the mark taking 60 ms", 60 * time.Millisecond, []endedChoice{{300, "grew", "search", 0}, {711, "urgent", "search", 0}}, "1:1", 60 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, markAt := newTierAtTheMark(t, true, tc.perRead, 3800)
			if got := endedChoices(h); !slices.Equal(got, tc.want) {
				t.Fatalf("at the urgent reading at the mark the guard ended %+v, want %+v; the log:\n%s", got, tc.want, strings.Join(h.log.all(), "\n"))
			}
			for _, c := range tc.want {
				requireNewRead(h, c.pid, tc.newRead)
			}
			if got := h.killed()[0].At.Sub(markAt); got != tc.firstKill {
				t.Fatalf("pid 300's kill went %s after the reading at the mark, want %s, before the search", got, tc.firstKill)
			}
		})
	}
}

// The early kill of an urgent reading at the mark keeps the floor: where the processes the guard
// may end hold less than the floor share between them once the reads again have dropped one gone
// at the mark, it ends nothing, though a held process grew (INFRA-3531 R1 of spec version 43,
// "where the processes it may end hold at least the floor share of the limit between them"). The
// agent holds 3 GiB beside pids 300 and 301, which grow 20 MiB at each of the band's three
// readings, to 260 and 310 MiB, 570 MiB between them, above the floor of 409.6 MiB. Pid 301 exits
// before the reading at the mark, 3800 MiB, at or above the urgent share, and pid 300 grows 20 MiB
// more: the reads again leave pid 300 alone, at 280 MiB, under the floor, so the guard gives the
// rise up with nothing to end. A guard that sent the early kill on the band's floor ended pid 300.
func TestMemoryGuardSendsNoEarlyKillWhereTheReadsAgainLeaveLessThanTheFloor(t *testing.T) {
	pod := newFakePod(t)
	a := fakeProcess{pid: 300, ppid: 100, start: 3000, args: []string{"python3", "a.py"}, anon: 200 * mib}
	b := fakeProcess{pid: 301, ppid: 100, start: 3010, args: []string{"python3", "b.py"}, anon: 250 * mib}
	pod.add(agent(3*gib), a, b)
	pod.setAnon(3100 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	h.run()
	for _, reading := range []uint64{3200, 3300, 3400} {
		pod.resize(&a, a.anon+20*mib)
		pod.resize(&b, b.anon+20*mib)
		pod.setAnon(reading * mib)
		h.tick()
	}
	h.requireKilled()
	pod.remove(b.pid)
	pod.resize(&a, a.anon+20*mib)
	pod.setAnon(3800 * mib)
	h.tick()
	h.requireKilled()
	if got := h.log.with("stopped for this rise reason=nothing to end"); len(got) != 1 {
		t.Fatalf("at the urgent reading at the mark the stopped lines are %q, want the rise given up with nothing to end; the log:\n%s", got, strings.Join(h.log.all(), "\n"))
	}
}

// A fork the search finds started since the band's last reading, running the program of a parent
// the search found too, ranks by its size less its parent's read by that search, since the guard
// has read that parent in this stay (INFRA-3531 R1 of spec version 43): a fork whose parent's size
// covers its own ranks at nothing and is not ended for urgency. The band reads pid 700, python3
// pool.py of 1 GiB, and pid 303, idle, at its three readings, so neither is new to the stay. After
// the band's last reading three processes start: pid 720, python3 job.py of 400 MiB; pid 721, its
// fork, which runs its program and reports its 400 MiB as its own; and pid 730, python3 worker.py
// of 200 MiB. The search reads them the newest first, the fork before its parent. At the reading at
// the mark, 3800 MiB, at or above the urgent share, nothing has grown: the guard ends pid 720 by the
// new tier and pid 730 by the urgent rule, and not pid 721 (new_read=3:2). At 15b73ba6 the fork
// ranked by its whole size, and the guard ended it first and pids 720 and 730 beside it.
func TestMemoryGuardRanksAForkTheSearchFoundBesideItsFoundParentAtNothingAndDoesNotEndItForUrgency(t *testing.T) {
	pod := newFakePod(t)
	pod.add(agent(2*gib),
		fakeProcess{pid: 700, ppid: 100, start: 5000, exe: "/usr/bin/python3.13", args: []string{"python3", "pool.py"}, anon: gib},
		fakeProcess{pid: 303, ppid: 100, start: 5100, args: []string{"python3", "idle.py"}, anon: 300 * mib})
	pod.setAnon(3100 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	h.run()
	for _, r := range []uint64{3200, 3300, 3400} {
		pod.setAnon(r * mib)
		h.tick()
	}
	h.requireKilled()
	job := []string{"python3", "job.py"}
	pod.add(
		fakeProcess{pid: 720, ppid: 100, start: 7000, exe: "/usr/bin/python3.13", args: job, anon: 400 * mib},
		fakeProcess{pid: 721, ppid: 720, start: 7100, exe: "/usr/bin/python3.13", args: job, anon: 400 * mib},
		fakeProcess{pid: 730, ppid: 100, start: 7200, args: []string{"python3", "worker.py"}, anon: 200 * mib},
	)
	pod.setAnon(3800 * mib)
	h.tick()
	want := []endedChoice{{720, "new", "search", 0}, {730, "urgent", "search", 0}}
	if got := endedChoices(h); !slices.Equal(got, want) {
		t.Fatalf("at the urgent reading at the mark the guard ended %+v, want %+v; the log:\n%s", got, want, strings.Join(h.log.all(), "\n"))
	}
	for _, c := range want {
		requireNewRead(h, c.pid, "3:2")
	}
}

// Where every process the guard may end is new to the stay, being new tells no burst from the
// rest of the pod, and an urgent reading adds the window's growers alone (INFRA-3531 R1 of spec
// version 42). The band holds one reading, 3400 MiB, after one below it, so each process has one
// read; at the reading at the mark, 3800 MiB, the reads again show pid 300 grown 60 MiB and pid
// 301 40 MiB, and pid 303, of 700 MiB, flat. The guard ends pid 300 by its tier and pid 301 by
// the urgent rule, and not pid 303, new to the stay with memory of its own as they are.
func TestMemoryGuardEndsAtAnUrgentReadingWhereEveryProcessIsNewTheFirstAndTheWindowsGrowersAlone(t *testing.T) {
	pod := newFakePod(t)
	g300 := fakeProcess{pid: 300, ppid: 100, start: 3000, args: []string{"python3", "grow.py"}, anon: 200 * mib}
	g301 := fakeProcess{pid: 301, ppid: 100, start: 3010, args: []string{"python3", "grow.py"}, anon: 300 * mib}
	pod.add(agent(2*gib), g300, g301, fakeProcess{pid: 303, ppid: 100, start: 3030, args: []string{"python3", "idle.py"}, anon: 700 * mib})
	pod.setAnon(3000 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	h.run()
	pod.setAnon(3400 * mib)
	h.tick()
	h.requireKilled()
	pod.resize(&g300, g300.anon+60*mib)
	pod.resize(&g301, g301.anon+40*mib)
	pod.setAnon(3800 * mib)
	h.tick()
	want := []endedChoice{{300, "grew", "reread", 0}, {301, "urgent", "reread", 0}}
	if got := endedChoices(h); !slices.Equal(got, want) {
		t.Fatalf("at the urgent reading at the mark the guard ended %+v, want %+v; the log:\n%s", got, want, strings.Join(h.log.all(), "\n"))
	}
}

// Where every process the guard may end is new to the stay, an urgent reading at the mark adds
// the window's growers alone beside its first kill, also where the reads at the mark reach only
// some of them in their half interval (INFRA-3531 R1 of spec version 42). The band holds one
// reading, 3400 MiB, after one below it, so pids 300 to 303, flat at 300 to 330 MiB, each have
// one read and are new to the stay. At the reading at the mark, 3800 MiB, each smaps read takes
// 30 ms, so the reads at the mark reach two of them before the half interval passes. The two they
// did not reach rank by their held sizes as not new for the order (settleNew), and they are no
// history of the stay: the guard ends one process at that reading, and none for urgency. A guard
// that read whether the stay has history after those reads ended pid 303 and, by the urgent rule,
// pid 302 too.
func TestMemoryGuardEndsOneProcessAtAnUrgentReadingWhereEveryProcessIsNewThoughTheReadsAtTheMarkReachOnlySome(t *testing.T) {
	pod := newFakePod(t)
	pod.add(agent(2*gib),
		fakeProcess{pid: 300, ppid: 100, start: 3000, args: []string{"python3", "a.py"}, anon: 300 * mib},
		fakeProcess{pid: 301, ppid: 100, start: 3010, args: []string{"python3", "b.py"}, anon: 310 * mib},
		fakeProcess{pid: 302, ppid: 100, start: 3020, args: []string{"python3", "c.py"}, anon: 320 * mib},
		fakeProcess{pid: 303, ppid: 100, start: 3030, args: []string{"python3", "d.py"}, anon: 330 * mib})
	pod.setAnon(3000 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	_, perRead := slowMark(h)
	h.run()
	pod.setAnon(3400 * mib)
	h.tick()
	h.requireKilled()
	perRead.Store(int64(30 * time.Millisecond))
	pod.setAnon(3800 * mib)
	h.tick()
	if got := endedChoices(h); len(got) != 1 {
		t.Fatalf("at the urgent reading at the mark where every process is new the guard ended %+v, want one process; the log:\n%s", got, strings.Join(h.log.all(), "\n"))
	}
}

// Whether an urgent reading also ends every process new to the stay with memory of its own is
// taken on the processes the decision holds, once the reads at the mark have left out those they
// could not read (INFRA-3531 R1 of spec version 43: "where the decision also holds a process it may
// end that is not new to the stay"). The band holds two readings, 3200 and 3400 MiB: pid 300 is read
// at both and grows 20 MiB between them, and pids 310 and 311 start between them, so each has one
// read and is new to the stay. Pid 300 is gone by the reading at the mark, 3800 MiB, at or above
// the urgent share, and the reads at the mark leave it out: the decision holds no process that is
// not new, and the guard ends pid 310, the larger, alone. At 15b73ba6, which took this on the
// band's held processes, pid 300 among them, the guard ended pid 311 too, by the urgent rule.
func TestMemoryGuardEndsOneProcessAtAnUrgentReadingWhereTheOneProcessNotNewIsGoneAtTheMark(t *testing.T) {
	pod := newFakePod(t)
	grower := fakeProcess{pid: 300, ppid: 100, start: 3000, args: []string{"python3", "grow.py"}, anon: 300 * mib}
	pod.add(agent(2*gib), grower)
	pod.setAnon(3000 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	h.run()
	pod.setAnon(3200 * mib)
	h.tick()
	pod.resize(&grower, grower.anon+20*mib)
	pod.add(
		fakeProcess{pid: 310, ppid: 100, start: 3100, args: []string{"python3", "a.py"}, anon: 300 * mib},
		fakeProcess{pid: 311, ppid: 100, start: 3110, args: []string{"python3", "b.py"}, anon: 250 * mib},
	)
	pod.setAnon(3400 * mib)
	h.tick()
	h.requireKilled()
	pod.remove(grower.pid)
	pod.setAnon(3800 * mib)
	h.tick()
	want := []endedChoice{{310, "new", "reread", 0}}
	if got := endedChoices(h); !slices.Equal(got, want) {
		t.Fatalf("at the urgent reading at the mark the guard ended %+v, want %+v; the log:\n%s", got, want, strings.Join(h.log.all(), "\n"))
	}
}

// The shared-page probe: a parent holds a block of 800 MiB, and three children it forked only
// sleep, each reporting the block as its own, as a forked process does under gVisor, beside a
// separate grower smaller than the block. By size alone the newest child would end first, and its
// end would free nothing; the guard ends the grower first, the one process that grew, at the first
// reading at the mark and at the 500 MiB the band's last reading read of it (endHeld).
func TestMemoryGuardEndsAGrowerBeforeForksThatReportTheirParentsSharedBlock(t *testing.T) {
	const block = 800 * mib
	pod := newFakePod(t)
	pod.add(
		agent(2*gib),
		fakeProcess{pid: 700, ppid: 100, start: 5000, args: []string{"python3", "pool.py"}, anon: block},
		fakeProcess{pid: 701, ppid: 700, start: 5100, args: []string{"python3", "pool.py"}, anon: block},
		fakeProcess{pid: 702, ppid: 700, start: 5200, args: []string{"python3", "pool.py"}, anon: block},
		fakeProcess{pid: 703, ppid: 700, start: 5300, args: []string{"python3", "pool.py"}, anon: block},
	)
	grower := fakeProcess{pid: 710, ppid: 100, start: 5400, args: []string{"python3", "grow.py"}, anon: 300 * mib}
	pod.add(grower)
	// The agent, the block once and the grower.
	reading := func() uint64 { return 2*gib + block + grower.anon }
	pod.setAnon(reading())
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 640*mib)
	h.run()
	for _, size := range []uint64{400 * mib, 500 * mib, 640 * mib} {
		pod.resize(&grower, size)
		pod.setAnon(reading())
		h.tick()
	}
	h.requireKilled(710)
	if got := h.log.with(fmt.Sprintf("ended pid=710 role=tester size=%d reading=%d ", 500*mib, reading())); len(got) != 1 {
		t.Fatalf("the ended lines are %q, want the grower's at 500 MiB, its size at the band's last reading, and the reading at the mark", h.log.with("ended"))
	}
	h.tick()
	h.requireKilled(710)
}

// After a fall that stays at the mark the guard ends the next in the same order, by the sizes of
// that reading: pid 301, which still grows, before pid 302, the largest, which does not.
func TestMemoryGuardEndsTheNextInTheOrderAfterAFall(t *testing.T) {
	pod := newFakePod(t)
	first := fakeProcess{pid: 300, ppid: 100, args: []string{"python3", "fast.py"}, anon: 300 * mib}
	next := fakeProcess{pid: 301, ppid: 100, args: []string{"python3", "slow.py"}, anon: 200 * mib}
	pod.add(agent(2*gib), first, next, fakeProcess{pid: 302, ppid: 100, args: []string{"python3", "idle.py"}, anon: 700 * mib})
	pod.setAnon(3100 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	// 10 MiB freed: 3490 MiB has fallen and is still at the mark.
	h.signal.onKill = exitFreeing(pod, 10*mib)
	h.run()
	for _, reading := range []uint64{3300, 3500} {
		pod.resize(&first, first.anon+100*mib)
		pod.resize(&next, next.anon+30*mib)
		pod.setAnon(reading * mib)
		h.tick()
	}
	h.requireKilled(300)
	pod.resize(&next, next.anon+30*mib)
	h.tick()
	h.requireKilled(300, 301)
}

// When the wait after a kill passes and the reading has not fallen, the guard ends the next in
// the order only while a process it may end has grown since the kill and those processes hold the
// floor between them; otherwise it gives the rise up with reason not fallen, either way. The first
// kill, at the first reading, is of the largest, pid 302, a fork whose end frees nothing.
func TestMemoryGuardAfterAWaitWithNoFallEndsTheNextOnlyWhileOneGrowsAndTheFloorHolds(t *testing.T) {
	for _, tc := range []struct {
		name string
		// grows is whether pid 301 grows over the readings before the wait passes, and idle
		// whether pid 303 is there, which with pid 301 holds the floor.
		grows, idle bool
		want        []int
		endable     uint64
	}{
		{"one grows and the floor holds", true, true, []int{302, 301}, 0},
		{"none grows", false, true, []int{302}, 300*mib + 200*mib},
		{"one grows under the floor", true, false, []int{302}, 320 * mib},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			grower := fakeProcess{pid: 301, ppid: 100, args: []string{"python3", "grow.py"}, anon: 300 * mib}
			pod.add(agent(2*gib), grower, fakeProcess{pid: 302, ppid: 100, args: []string{"python3", "pool.py"}, anon: 900 * mib})
			if tc.idle {
				pod.add(fakeProcess{pid: 303, ppid: 100, args: []string{"python3", "idle.py"}, anon: 200 * mib})
			}
			pod.setAnon(3600 * mib)
			h := newHarness(t, pod, protect("tester", 100))
			h.signal.onKill = exitFreeing(pod, 0)
			h.run()
			h.requireKilled(302)
			// The reading 100 ms before the wait passes, and the one at which it has passed.
			h.tickAfter(Defaults().Wait - 2*Defaults().Interval)
			if tc.grows {
				pod.resize(&grower, grower.anon+20*mib)
			}
			h.tick()
			h.requireKilled(tc.want...)
			stopped := h.log.with("stopped")
			if len(tc.want) == 2 {
				if len(stopped) != 0 {
					t.Fatalf("the guard gave the rise up while pid 301 grew: %q", stopped)
				}
				return
			}
			want := fmt.Sprintf("launcher: memory guard: stopped for this rise reason=not fallen reading=%d endable=%d ", 3600*mib, tc.endable)
			if len(stopped) != 1 || !strings.HasPrefix(stopped[0], want) {
				t.Fatalf("the stopped lines are %q, want one starting %q", stopped, want)
			}
		})
	}
}

// A rise that is a protected process's own, Oh My Pi's, beside two idle kernels that hold more
// than the floor, each on its own too, costs one kernel: at the mark nothing the guard may end has
// grown, so it ends the larger kernel. That kill lowers nothing the agent's growth does not make
// up, and when the wait passes with no fall and nothing it may end grown since the kill, the guard
// gives the rise up with reason not fallen and never ends the other kernel, however far the agent
// grows.
func TestMemoryGuardEndsOneKernelForARiseThatIsAProtectedProcesssOwn(t *testing.T) {
	pod := newFakePod(t)
	omp := agent(2000 * mib)
	pod.add(
		omp,
		fakeProcess{pid: 200, ppid: 100, args: []string{"python3", "-m", "kernel"}, anon: 600 * mib},
		fakeProcess{pid: 201, ppid: 100, args: []string{"bun", "eval.js"}, anon: 500 * mib},
	)
	pod.setAnon(3100 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	h.run()
	grow := func(reading uint64) {
		t.Helper()
		pod.resize(&omp, omp.anon+100*mib)
		pod.setAnon(reading * mib)
	}
	for _, reading := range []uint64{3200, 3300, 3400, 3500} {
		grow(reading)
		h.tick()
	}
	h.requireKilled(200)
	grow(3600)
	h.tickAfter(Defaults().Wait - 2*Defaults().Interval)
	grow(3700)
	h.tick()
	for _, reading := range []uint64{3800, 3900, 4000} {
		grow(reading)
		h.tick()
	}
	h.requireKilled(200)
	want := fmt.Sprintf("launcher: memory guard: stopped for this rise reason=not fallen reading=%d endable=%d ", 3700*mib, 500*mib)
	if stopped := h.log.with("stopped"); len(stopped) != 1 || !strings.HasPrefix(stopped[0], want) {
		t.Fatalf("the stopped lines are %q, want one starting %q", stopped, want)
	}
}

// protpoolReading is one reading of the tester's protpool probe at 4 GiB, in hundredths of a
// percent of the limit, and how long after the reading before it the guard took it.
type protpoolReading struct {
	hundredths uint64
	after      time.Duration
}

// The tester's protpool probe of 2026-11-17 under gVisor at 4 GiB, replayed with its recorded
// readings (dispatch://INFRA-3531/artifact/tester-evidence-a97e6a44-2026-11-17-tar-gz, logs3,
// infra-3531-t-adv-4g-protpool-sxs4j): the agent, protected as Oh My Pi is, holds 60% of the limit,
// and six growers rise about 1.5 GiB a second together. The first kill, at the first reading at
// the mark, 85.54%, freed less than the rise of the next interval, so the readings went on rising,
// 86.19%, 86.55%, 89.68% and 92.87%, and the host ended the pod at about 97% while the guard still
// waited. Here each killed grower exits at its kill and the readings are the recorded ones. Once
// a killed process has exited and the reading has not fallen below the reading at the kill, the
// guard ends the next in the order at the next reading, while a process it may end has grown since
// that kill and those processes hold the floor (INFRA-3531 R1, spec version 25): a grower at each
// of the four readings after the first kill, and at the last, 92.87%, at or above the urgent share,
// the other grower left too, since it grew over the window (spec version 39), and no stopped line.
// While the killed grower has not exited, the guard waits for it, up to its wait, and ends nothing
// more.
func TestMemoryGuardEndsAGrowerAtEachReadingAfterAnExitWhileTheReadingStillRises(t *testing.T) {
	const agentBytes = podLimit / 100 * 60
	first := protpoolReading{7535, 0}
	toTheMark := []protpoolReading{{7935, 203 * time.Millisecond}, {8193, 117 * time.Millisecond},
		{8194, 105 * time.Millisecond}, {8554, 104 * time.Millisecond}}
	afterTheKill := []protpoolReading{{8619, 298 * time.Millisecond}, {8655, 105 * time.Millisecond},
		{8968, 105 * time.Millisecond}, {9287, 105 * time.Millisecond}}
	for _, tc := range []struct {
		name   string
		exits  bool
		killed int
	}{
		{"each killed grower exits", true, 1 + len(afterTheKill) + 1},
		{"the killed grower has not exited", false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			pod.add(agent(agentBytes))
			growers := map[int]*fakeProcess{}
			for i := range 6 {
				pid := 800 + i
				growers[pid] = &fakeProcess{pid: pid, ppid: 100, start: uint64(6000 + i), args: []string{"python3", "-c", "grow"}}
			}
			// The pod at a reading: the agent, and the growers left sharing the rest, each one MiB apart.
			at := func(r protpoolReading) {
				t.Helper()
				reading := podLimit / 10000 * r.hundredths
				share := (reading - agentBytes) / uint64(len(growers))
				for pid, g := range growers {
					pod.resize(g, share+uint64(pid-800)*mib)
				}
				pod.setAnon(reading)
			}
			at(first)
			h := newHarness(t, pod, protect("tester", 100))
			h.signal.onKill = func(pid int) bool {
				if !tc.exits {
					return false
				}
				delete(growers, pid)
				pod.remove(pid)
				return true
			}
			h.run()
			for _, r := range toTheMark {
				at(r)
				h.tickAfter(r.after - Defaults().Interval)
			}
			if kills := h.signal.kills(); len(kills) != 1 {
				t.Fatalf("at the first reading at the mark the guard killed %v, want one grower; the log:\n%s", kills, strings.Join(h.log.all(), "\n"))
			}
			for _, r := range afterTheKill {
				at(r)
				h.tickAfter(r.after - Defaults().Interval)
			}
			kills := h.signal.kills()
			if len(kills) != tc.killed {
				t.Fatalf("over the four readings after the first kill the guard killed %v, want %d kills in all; the log:\n%s",
					kills, tc.killed, strings.Join(h.log.all(), "\n"))
			}
			seen := map[int]bool{}
			for _, pid := range kills {
				if pid < 800 || pid > 805 || seen[pid] {
					t.Fatalf("the guard killed %v, want each a different grower", kills)
				}
				seen[pid] = true
			}
			if stopped := h.log.with("stopped"); len(stopped) != 0 {
				t.Fatalf("the guard gave the rise up while growers grew: %q", stopped)
			}
		})
	}
}

// A grower whose steps are wider than the ordering window still counts as grown since the
// previous kill (INFRA-3531 R1, spec version 25). At the reading at the mark, which the agent's
// own growth reaches, pid 301's last step of 64 MiB is 300 ms old, so over the window nothing grew
// and the guard ends the largest, pid 302, a fork whose end frees nothing. It exits. At the next
// reading pid 301 steps again and the reading has not fallen, and the guard ends it; it never
// gives the rise up while pid 301 runs, though by the time the wait has passed that step too is
// older than the window.
func TestMemoryGuardCountsAGrowerWhoseStepsAreWiderThanTheWindowAsGrownSinceTheKill(t *testing.T) {
	pod := newFakePod(t)
	omp := agent(2 * gib)
	grower := fakeProcess{pid: 301, ppid: 100, args: []string{"python3", "grow.py"}, anon: 300 * mib}
	pod.add(omp, grower, fakeProcess{pid: 302, ppid: 100, args: []string{"python3", "pool.py"}, anon: 900 * mib})
	reading := func() uint64 { return omp.anon + 900*mib + grower.anon }
	pod.setAnon(reading())
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = func(pid int) bool {
		pod.remove(pid)
		return true
	}
	h.run()
	// Readings 1 to 8: pid 301 steps at readings 1 and 5; at reading 8 the agent takes the pod
	// past the mark, 300 ms after pid 301's last step.
	for i := 1; i <= 8; i++ {
		if i == 1 || i == 5 {
			pod.resize(&grower, grower.anon+64*mib)
		}
		if i == 8 {
			pod.resize(&omp, omp.anon+200*mib)
		}
		pod.setAnon(reading())
		h.tick()
	}
	h.requireKilled(302)
	// Pid 302's end frees nothing: the reading stays where pid 301's next step leaves it.
	pod.resize(&grower, grower.anon+64*mib)
	pod.setAnon(reading())
	h.tick()
	if stopped := h.log.with("stopped"); len(stopped) != 0 {
		t.Fatalf("the guard gave the rise up while pid 301 ran: %q", stopped)
	}
	// The reading at which the wait has passed, pid 301's step now older than the window.
	h.tickAfter(Defaults().Wait)
	h.requireKilled(302, 301)
}

// LINUX-3929's issue pod on 2026-12-19 from 11:24:50Z to 11:25:12Z, replayed from the guard's
// lines (dispatch://INFRA-9312; the case is its comment
// dispatch://INFRA-9312/comment/610a8661-3c8f-41a7-ae62-840d4ce88909): a gVisor pod of 16 GiB at
// the issue pod's defaults, its mark at 75% of the limit and its urgent share at 87.5%. The two
// role agents, protected, hold 4.0 and 1.1 GiB; the implementer's python3.14, pid 58895, grows; and
// the implementer starts a small new command, 1.1 to 35 MB, between each two of the guard's
// readings: git 6 times, legion 7, python3.14 4, lean 3, and dash, bash, gnucp and git-remote-http
// once each. The guard ended 24 of those commands by rule=new while its reading rose from
// 13,001,326,592 to 14,989,762,560 bytes, below the urgent share, and the grower, at 10,651,459,584
// bytes, only at its 25th decision, by rule=grew-since-kill, 1.6 s before the kernel ended the
// container: by INFRA-3531 R1 every process new to the stay with memory of its own ranked before
// every process that grew since the stay's first kill, whatever their sizes.
//
// The replay takes one reading at each of the guard's decisions, about 0.9 s apart as its ended
// lines are, so no reading's 300 ms window holds an earlier read of any process: the grower steps
// 84,427 KiB between each two readings and never ranks by growth over the window, as at the pod,
// where its line names grew-since-kill. The band's readings hold it flat, so the first kill is the
// one at the mark, of the command the search finds started since the band's last reading, as the
// pod's first ended line reads (`sizes=search new_read=1:1`). The readings rise as the pod's did,
// and the 25th, which at the pod was above the urgent share, stays below it, so that each decision
// ends one process. Ranked with the processes new to the stay by memory added during the stay (the
// decision of 2026-12-19 11:39Z on dispatch://INFRA-9312), the grower, which has added one step
// since the first kill, more than any of the commands holds, ends at the second decision, by
// rule=grew-since-kill.
func TestMemoryGuardEndsAGrowerAtTheSecondKillWhileARoleStartsSmallNewCommands(t *testing.T) {
	const (
		limit            = 16 * gib
		implementerAgent = 100
		architectAgent   = 200
		grower           = 58895
		// The guard's readings at its first and its 24th kill, by its ended lines.
		firstReading = 13001326592
		lastReading  = 14989762560
		// The grower's size at its end, by its ended line, and its step between two readings.
		growerEnd  = 10651459584
		growerStep = 84427 * kib
	)
	// The commands, in the order the implementer starts them, and their sizes in KiB.
	commands := []struct {
		name string
		kib  uint64
	}{
		{"legion", 34180}, {"git", 8496}, {"lean", 22784}, {"legion", 31744}, {"python3.14", 13312},
		{"git", 4784}, {"bash", 1088}, {"legion", 30208}, {"lean", 18432}, {"git", 6144},
		{"python3.14", 12800}, {"legion", 33792}, {"dash", 1100}, {"git", 5120}, {"gnucp", 2048},
		{"legion", 29696}, {"lean", 20480}, {"python3.14", 14336}, {"git-remote-http", 9216},
		{"legion", 32768}, {"git", 7168}, {"python3.14", 13824}, {"legion", 31232}, {"git", 4096},
	}
	pod := newFakePod(t)
	pod.setLimit(strconv.FormatUint(limit, 10))
	python := fakeProcess{pid: grower, ppid: implementerAgent, args: []string{"python3.14", "-m", "work"},
		anon: growerEnd - uint64(len(commands))*growerStep}
	pod.add(agent(4*gib), fakeProcess{pid: architectAgent, ppid: 1, name: "omp", args: []string{"omp", "--mode", "rpc"}, anon: 1126 * mib}, python)
	mark := share(limit, Defaults().ActPercent)
	urgent := urgentShare(limit, Defaults().ActPercent)
	pod.setAnon(mark - 600*mib)
	h := newHarnessWith(t, pod, protect("implementer", implementerAgent, architectAgent), Config{Start: Defaults(), IssuePod: true})
	h.signal.onKill = exitFreeing(pod, 0)
	h.run()
	for _, below := range []uint64{400, 200} {
		pod.setAnon(mark - below*mib)
		h.tick()
	}
	if kills := h.signal.kills(); len(kills) != 0 {
		t.Fatalf("in the band the guard killed %v, want nothing; the log:\n%s", kills, strings.Join(h.log.all(), "\n"))
	}
	names := map[int]string{grower: "python3.14"}
	for i := 0; i <= len(commands) && !slices.Contains(h.signal.kills(), grower); i++ {
		if i < len(commands) {
			pid := 59001 + i
			names[pid] = commands[i].name
			pod.add(fakeProcess{pid: pid, ppid: implementerAgent, args: []string{commands[i].name}, anon: commands[i].kib * kib})
		}
		if i == 0 {
			pod.setAnon(firstReading)
			h.tick()
			continue
		}
		pod.resize(&python, python.anon+growerStep)
		if i < len(commands) {
			pod.setAnon(firstReading + uint64(i)*(lastReading-firstReading)/uint64(len(commands)-1))
		} else {
			pod.setAnon(lastReading + (urgent-lastReading)/2)
		}
		h.tickAfter(900*time.Millisecond - Defaults().Interval)
	}
	// The first kill, at the mark, is the command the search finds; the second is the grower, by its
	// growth since that kill, and by no other rule.
	want := []endedChoice{{59001, ruleNew, sizesSearch, 0}, {grower, ruleGrewSinceKill, sizesReading, 0}}
	ended := endedChoices(h)
	if len(ended) >= 2 && slices.Equal(ended[:2], want) {
		return
	}
	at := "at no decision"
	if i := slices.IndexFunc(ended, func(c endedChoice) bool { return c.pid == grower }); i >= 0 {
		at = fmt.Sprintf("at decision %d", i+1)
	}
	decisions := make([]string, len(ended))
	for i, c := range ended {
		decisions[i] = fmt.Sprintf("%d. pid %d (%s) by rule=%s sizes=%s", i+1, c.pid, names[c.pid], c.rule, c.sizes)
	}
	t.Fatalf("the guard ended the grower, pid %d (python3.14), %s; want its first two decisions to end pid 59001 (legion) by rule=new sizes=search and then the grower by rule=grew-since-kill sizes=reading; its decisions ended:\n%s\nthe log:\n%s",
		grower, at, strings.Join(decisions, "\n"), strings.Join(h.log.all(), "\n"))
}

// The tester's latepool probe of 2026-11-17 under gVisor at 4 GiB, replayed with its recorded
// readings (dispatch://INFRA-3531/artifact/tester-evidence-e3a1923c-2026-11-17-tar-gz, logs4,
// infra-3531-t-adv-4g-latepool-gk8ht): a parent and three children it forked share a block of 56%
// of the limit, each reporting the block as its own, beside the agent's quarter, and hold the pod
// in the band below the mark, at 84.17%. Six growers then start, and the next reading, the first at
// the mark, is 88.37%. None of them has an earlier read, and over the window nothing grew. At
// e3a1923c98d7 the guard ended a sleeping fork there, whose end freed nothing, and its next readings
// rose to 96.82%, 2.4 MiB below the pod's measured kill point. Where nothing grew over the window,
// the largest of the processes new to this stay in the band comes first, here the ones the reading
// at the mark finds started since the band's last reading (INFRA-3531 R1 of spec version 32): the
// guard ends a grower at the first reading at the mark.
func TestMemoryGuardEndsAFreshGrowerAtTheMarkBeforeASleepingForkOfASharedBlock(t *testing.T) {
	block := podLimit / 100 * 56
	pod := newFakePod(t)
	pod.add(
		agent(podLimit/4),
		fakeProcess{pid: 700, ppid: 100, start: 5000, args: []string{"python3", "latepool.py"}, anon: block},
		fakeProcess{pid: 701, ppid: 700, start: 5100, args: []string{"python3", "latepool.py"}, anon: block},
		fakeProcess{pid: 702, ppid: 700, start: 5200, args: []string{"python3", "latepool.py"}, anon: block},
		fakeProcess{pid: 703, ppid: 700, start: 5300, args: []string{"python3", "latepool.py"}, anon: block},
	)
	at := func(hundredths uint64) { pod.setAnon(podLimit / 10000 * hundredths) }
	at(7676)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	h.run()
	for _, hundredths := range []uint64{8013, 8375, 8375, 8375, 8417, 8417, 8417, 8417, 8417} {
		at(hundredths)
		h.tick()
	}
	if kills := h.signal.kills(); len(kills) != 0 {
		t.Fatalf("in the band the guard killed %v, want nothing; the log:\n%s", kills, strings.Join(h.log.all(), "\n"))
	}
	// Six growers start, each a python3 child of the parent holding its first allocation, and the
	// reading is at the mark: 172 MiB of rise among them.
	for i, size := range []uint64{20, 24, 28, 30, 34, 36} {
		pod.add(fakeProcess{pid: 800 + i, ppid: 700, start: uint64(6000 + i), args: []string{"python3", "-c", "grow"}, anon: size * mib})
	}
	at(8837)
	h.tick()
	kills := h.signal.kills()
	if len(kills) != 1 || kills[0] < 800 || kills[0] > 805 {
		t.Fatalf("at the first reading at the mark the guard killed %v, want one of the fresh growers 800 to 805 and no fork of the block; the log:\n%s",
			kills, strings.Join(h.log.all(), "\n"))
	}
}

// The tester's latepool run zrr4d of 2026-11-17 under gVisor at 4 GiB, at 778c42de, replayed with
// the readings its trace recorded and their times (infra-3531-live-4g-latepool-zrr4d.log, among
// the tester's logs of that head): the agent holds a quarter of the limit; the probe's parent
// fills its block to 83.75% over the band's first five readings, about 100 ms apart, and forks
// three sleepers, each reporting the block as its own, and the reading stays there through +1021
// ms. Six growers then start, 5 ms before the band's last reading, at +1173 ms and 84.91%, which
// reads each of them once, at a few MiB, and the next reading, at +1300 ms, is the first at the
// mark, 87.60%, where no read of a grower shows its first step yet. The sizes are modelled from
// the readings as in the protpool replay: the parent holds what the agent does not, and the
// growers share the rise over the flat run, each one MiB apart. At 778c42de the guard ended a
// sleeping fork there, pid 6756 of 2.4 GB: a process the reading before had read was not new,
// nothing had grown, and the largest came first. A process read at most once since the band's
// second-to-last reading is new to the stay (INFRA-3531 R1 of spec version 31): the guard reads
// the growers again, the newest first, and ends one, its line naming the new tier. Where each
// read at the mark takes 60 ms, as under the pod's CPU throttle, the read of the parent, which
// grew in the band, spends the budget, and the guard still reads the newest grower and ends it.
func TestMemoryGuardEndsAGrowerReadOnceAtTheBandsLastReadingBeforeASleepingForkOfASharedBlock(t *testing.T) {
	const agentBytes = podLimit / 4
	// A reading, and a size, in whole kB, as meminfo and smaps write them.
	kb := func(bytes uint64) uint64 { return bytes >> 10 << 10 }
	at := func(hundredths uint64) uint64 { return kb(podLimit / 10000 * hundredths) }
	// The band's readings after the first, at 76.64%, up to the flat run's last, in hundredths of a
	// percent of the limit, each with how long after the reading before it the guard took it.
	band := []struct {
		hundredths uint64
		after      time.Duration
	}{
		{7844, 103 * time.Millisecond}, {8018, 102 * time.Millisecond}, {8235, 102 * time.Millisecond},
		{8375, 104 * time.Millisecond}, {8375, 102 * time.Millisecond}, {8375, 101 * time.Millisecond},
		{8375, 102 * time.Millisecond}, {8375, 101 * time.Millisecond}, {8375, 102 * time.Millisecond},
		{8375, 102 * time.Millisecond},
	}
	for _, tc := range []struct {
		name    string
		perRead time.Duration
		reread  []int
	}{
		{"the reads at the mark take no time", 0, []int{700, 805, 804, 803, 802, 801, 800}},
		{"each read at the mark takes 60 ms", 60 * time.Millisecond, []int{700, 805}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			parent := fakeProcess{pid: 700, ppid: 100, start: 5000, args: []string{"python3", "latepool.py"}, anon: at(7664) - agentBytes}
			pod.add(agent(agentBytes), parent)
			pod.setAnon(at(7664))
			h := newHarness(t, pod, protect("tester", 100))
			h.signal.onKill = exitFreeing(pod, 0)
			reads := recordReads(h)
			_, perRead := slowMark(h)
			h.run()
			forked := false
			for _, r := range band {
				if !forked {
					pod.resize(&parent, at(r.hundredths)-agentBytes)
				}
				if !forked && r.hundredths == 8375 {
					forked = true
					for i := range 3 {
						pod.add(fakeProcess{pid: 701 + i, ppid: 700, start: uint64(5100 + 100*i), args: []string{"python3", "latepool.py"}, anon: parent.anon})
					}
				}
				pod.setAnon(at(r.hundredths))
				h.tickAfter(r.after - Defaults().Interval)
			}
			// Six growers start, each a python3 child of the parent, and the band's last reading
			// reads each once.
			share := kb((at(8491) - at(8375)) / 6)
			for i := range 6 {
				pod.add(fakeProcess{pid: 800 + i, ppid: 700, start: uint64(6000 + i), args: []string{"python3", "-c", "grow"}, anon: share + uint64(i)*mib})
			}
			pod.setAnon(at(8491))
			h.tickAfter(152*time.Millisecond - Defaults().Interval)
			if kills := h.signal.kills(); len(kills) != 0 {
				t.Fatalf("in the band the guard killed %v, want nothing; the log:\n%s", kills, strings.Join(h.log.all(), "\n"))
			}
			inTheBand := len(reads())

			pod.setAnon(at(8760))
			perRead.Store(int64(tc.perRead))
			h.tickAfter(127*time.Millisecond - Defaults().Interval)
			h.requireKilled(805)
			requireChosenBy(h, 805, "new", "reread")
			ended := fmt.Sprintf("ended pid=805 role=tester size=%d reading=%d ", share+5*mib, at(8760))
			if got := h.log.with(ended); len(got) != 1 {
				t.Fatalf("the ended lines are %q, want one starting %q", h.log.with("ended"), linePrefix+ended)
			}
			if got := readOrderBeforeTheKill(reads()[inTheBand:]); !slices.Equal(got, tc.reread) {
				t.Fatalf("before the kill the guard read the smaps of %v in that order, want %v", got, tc.reread)
			}
		})
	}
}

// replayReading is one reading of a recorded run, in hundredths of a percent of the limit, and how
// long after the reading before it the guard took it, by the run's own trace.
type replayReading struct {
	hundredths uint64
	after      time.Duration
}

// The probe's command lines in the tester's latepool runs: the parent's, which its forks keep, and
// each grower's, which runs a program of its own under the same executable.
var (
	latepoolArgs = []string{"/usr/bin/python3", "-c", "import os, signal, subprocess, sys, time; latepool", "pids", "held", "go", "2405181686", "0", "0", "0"}
	growArgs     = []string{"/usr/bin/python3", "-c", "import time; b=[]; [(b.append(bytearray(64<<20)), time.sleep(0.25)) for _ in iter(int, 1)]"}
)

// endedChoice is one of the guard's ended lines: the process it ended, the rule that put it first,
// where the sizes it was chosen by came from, and how much of its size its rank did not count.
type endedChoice struct {
	pid         int
	rule, sizes string
	lessParent  uint64
}

// endedChoices are the guard's ended lines in h's log, read as endedChoices, in order, from the
// fields before the executable, whose name may hold any text.
func endedChoices(h *harness) []endedChoice {
	h.t.Helper()
	var out []endedChoice
	for _, line := range h.log.with("ended ") {
		var c endedChoice
		before, _, _ := strings.Cut(strings.TrimPrefix(line, linePrefix+"ended "), ` executable="`)
		for _, field := range strings.Fields(before) {
			key, value, _ := strings.Cut(field, "=")
			switch key {
			case "pid":
				c.pid, _ = strconv.Atoi(value)
			case "rule":
				c.rule = value
			case "sizes":
				c.sizes = value
			case "less_parent":
				c.lessParent, _ = strconv.ParseUint(value, 10, 64)
			}
		}
		out = append(out, c)
	}
	return out
}

// The tester's latepool runs under gVisor at 4 GiB, replayed with the readings their traces
// recorded and their times: `4g-latepool-6gd5t` and `4g-latepool-v5s8l` at 23fdd92f,
// `4g-latepool-54nzl`, `4g-latepool-kxv5k` and `4g-latepool-zxhnw` at d22d8da3, and
// `4g-latepool-djcvt` and `4g-latepool-rjm8m` at 18c3c5bb, all of 2026-11-18
// (infra-3531-live-4g-latepool-<run>.log, among the tester's logs of those heads). The agent holds
// a quarter of the limit; the probe's parent, a python3 command, fills a block of 2.4 GB over the
// band's first readings and holds it, read at each. It then forks three sleepers, each running its
// executable with its arguments and reporting its block as its own: after the band's last reading
// in 6gd5t, so the reading at the mark finds them started since; between the band's last two
// readings in v5s8l, 54nzl and zxhnw, so the band reads each once; and before them in kxv5k, so
// the band reads each twice. Six growers then start after the band's last reading, each a python3
// child of the parent that runs a program of its own, and the reading at the mark finds them
// started since. At 23fdd92f the new tier ended a sleeping fork first in both runs, at its full 2.4
// GB, and after the kills of two growers, at a reading that fell but stayed above the mark with no
// grower's step inside the window, the largest, the second fork (6gd5t at +1621 ms, v5s8l at +2372
// ms). At d22d8da3, where each fork reported its parent's whole size and so ranked at nothing, the
// reads at the mark of 54nzl and zxhnw had reached one fork when the half interval had passed, and
// that fork ended first, 58.9 and 84.8 ms after the reading at the mark; and after a fall, with
// growers that step every 250 ms in step, so that no read 100 ms after a kill shows a step, kxv5k
// and zxhnw ended the parent and then a sleeping fork while the growers lived. In djcvt and rjm8m
// the growers start just before the band's last reading, which reads each between its fork and its
// exec (Python's subprocess.Popen), with its parent's executable and arguments: in djcvt at a few
// MiB, in rjm8m at its parent's 2.4 GB, as a fork reports its parent's pages under gVisor. At
// 18c3c5bb the fork discount took them for forks: djcvt's first kill, a grower that grew, had its
// whole size taken off (`less_parent=31051776`), and rjm8m's reading at the mark, stalled 115.1 ms,
// read one grower, ranked it at nothing, and ended the parent.
//
// A fork that runs its parent's program, its parent read in this stay, ranks by its size less its
// parent's (INFRA-3531 R1 of spec version 33): at 1 MiB in the runs of 23fdd92f, and at nothing in
// those of d22d8da3, where it is not in the tier of the processes new to the stay (spec version
// 34). In 54nzl and zxhnw the time from the reading at the mark to the kill at d22d8da3 passes at
// that reading, before the guard reads anything, as a stall of the pod's CPU throttle: the reads
// again take the parent, the first of them always, and, having read no process new to the stay
// with memory of its own, the guard reads on past the half interval, the forks and then the
// processes started since, up to one interval from the reading at the mark (spec version 34). At
// the mark it ends the largest grower, found by the search, new to the stay, its line taking no
// parent's size off. The growers are modelled on the grow program and the traces' ended sizes,
// each 1 MiB apart. The guard then ends a grower at each reading: where one grew over the window,
// as new to the stay, or, at a reading with no grower's step inside the window, by its growth since
// the stay's first kill, which the parent and its forks show none of (spec version 34); and at a
// reading at or above the urgent share, 92.5% of the limit, every grower that grew over the window
// and, since the parent and its forks are not new to the stay, every grower new to it, the first by
// its tier and each other by the urgent rule (spec versions 39, 41 and 42). With the six growers
// ended, at the readings left, which fall, it ends the largest: the parent, whose own program is
// not its parent's, the agent's, at its whole 2.4 GB, and then, no read parent discounting the
// forks any longer, the forks, the newest first, each at its whole size. No fork, and not the
// parent, ends while a grower lives. The reading at the mark reads again the executable and
// arguments of a held process whose smaps it reads where the band read it running its parent's
// program (reidentify), so in djcvt and rjm8m the grower it reads ranks by its whole size and ends
// first; a grower the band read before its exec and the mark did not read again has its first read
// after the kill as its size as of the kill (keepKillSizes), so in rjm8m the guard goes on after
// the first kill while the growers grow, and after a fall ends one by its growth since that kill.
// In `4g-t4latepool-r2`, at 8023d298 on a 1.5-CPU pod, the band's last reading read the six growers
// at about 1.5 MiB each, modelled as djcvt's read before their exec, and a reading 148 ms late let
// each one's first 64 MiB step land before the first reading at the mark, 93.88%, at or above the
// urgent share: one kill a reading left the pod 2.8 MiB from the kill point, and the guard now ends
// all six at that reading. In `4g-latepool-4tpqx`, at a82a9f2c, six growers started between the
// band's last reading and the mark, so the search found each with one read and no growth over the
// window at the first reading at the mark, 93.95%, and one kill there left the pod 26.5 MiB from
// the kill point: each is new to the stay with memory of its own, beside a parent and forks that
// are not, and the guard ends all six at that reading (INFRA-3531 R1 of spec versions 41 and 42).
// In `4g-t4latepool-r3`, at 4d6665d5, the same burst met a slow reading at the mark: half an
// interval passed before the search, each smaps read took 22 ms, and the search stopped after the
// one grower it read, so the guard ended that one alone at the mark and the host ended the pod two
// readings later; once the first kill is sent, the guard reads on through the processes new to the
// stay up to one interval from the reading at the mark and ends each with memory of its own
// (INFRA-3531 R1 of spec version 43, verification version 35).
// Each run's first kill says what the reads at the mark read of the processes new to the stay
// (new_read).
func TestMemoryGuardEndsAGrowerBeforeTheSleepingForksOfAParentThatRunItsProgram(t *testing.T) {
	for _, run := range []latepoolRun{
		{
			name: "6gd5t, the forks started after the band's last reading",
			band: []replayReading{{7661, 0}, {7891, 103 * time.Millisecond}, {8108, 103 * time.Millisecond},
				{8329, 102 * time.Millisecond}, {8385, 102 * time.Millisecond}, {8385, 101 * time.Millisecond},
				{8385, 101 * time.Millisecond}, {8385, 101 * time.Millisecond}, {8385, 101 * time.Millisecond},
				{8385, 101 * time.Millisecond}},
			forksAt: 10,
			mark:    replayReading{8533, 156 * time.Millisecond},
			after: []replayReading{{9024, 242 * time.Millisecond}, {9232, 202 * time.Millisecond}, {9073, 106 * time.Millisecond},
				{9370, 105 * time.Millisecond}, {9365, 105 * time.Millisecond}, {9201, 104 * time.Millisecond},
				{8882, 105 * time.Millisecond}},
			own:     mib,
			grown:   []uint64{4, 50, 72, 72, 136, 136, 200, 200},
			newRead: "9:9",
			want: []endedChoice{
				{805, "new", "search", 0}, {804, "grew", "reading", 0}, {803, "grew", "reading", 0},
				{802, "grew-since-kill", "reading", 0}, {801, "grew", "reading", 0}, {800, "urgent", "reading", 0},
				{700, "largest", "reading", 0}, {703, "largest", "reading", 0}, {702, "largest", "reading", 0},
			},
		},
		{
			// v5s8l's next reading comes 315 ms after the mark, so its window holds no read
			// before: the growers, read once, are new; and the one after 317 ms later, by when the
			// growers have two reads and their window none, goes by growth since the rise's first
			// kill.
			name: "v5s8l, the forks started between the band's last two readings",
			band: []replayReading{{7601, 0}, {7727, 105 * time.Millisecond}, {7855, 105 * time.Millisecond},
				{7979, 104 * time.Millisecond}, {8114, 103 * time.Millisecond}, {8260, 104 * time.Millisecond},
				{8381, 113 * time.Millisecond}, {8381, 103 * time.Millisecond}, {8381, 102 * time.Millisecond},
				{8381, 102 * time.Millisecond}, {8381, 106 * time.Millisecond}, {8381, 103 * time.Millisecond},
				{8381, 103 * time.Millisecond}, {8381, 103 * time.Millisecond}, {8424, 151 * time.Millisecond}},
			forksAt: 14,
			mark:    replayReading{8520, 123 * time.Millisecond},
			after: []replayReading{{9024, 315 * time.Millisecond}, {9227, 317 * time.Millisecond}, {9063, 110 * time.Millisecond},
				{9476, 107 * time.Millisecond}, {9360, 117 * time.Millisecond}, {9197, 108 * time.Millisecond},
				{8765, 110 * time.Millisecond}},
			own:     mib,
			grown:   []uint64{4, 50, 72, 72, 136, 136, 200, 200},
			newRead: "9:9",
			want: []endedChoice{
				{805, "new", "search", 0}, {804, "new", "reading", 0}, {803, "grew-since-kill", "reading", 0},
				{802, "grew-since-kill", "reading", 0}, {801, "grew", "reading", 0}, {800, "urgent", "reading", 0},
				{700, "largest", "reading", 0}, {703, "largest", "reading", 0}, {702, "largest", "reading", 0},
			},
		},
		{
			// 54nzl's reading rose 94 MiB from +2174 to +2280 ms, so the growers are partway
			// through their second step at +2174 ms and finish it by +2280 ms. Its forks ranked at
			// nothing at their band read, so the search reads a grower before them, and the mark
			// reads no fork (INFRA-3531 R1 of spec version 38): new_read=1:1.
			name: "54nzl, the forks ranking at nothing and the reading at the mark stalled 58.9 ms",
			band: []replayReading{{7590, 0}, {7751, 103 * time.Millisecond}, {7929, 104 * time.Millisecond},
				{8100, 106 * time.Millisecond}, {8260, 104 * time.Millisecond}, {8366, 104 * time.Millisecond},
				{8366, 111 * time.Millisecond}, {8366, 103 * time.Millisecond}, {8366, 102 * time.Millisecond},
				{8366, 101 * time.Millisecond}, {8366, 101 * time.Millisecond}, {8366, 102 * time.Millisecond},
				{8366, 102 * time.Millisecond}, {8366, 101 * time.Millisecond}, {8407, 154 * time.Millisecond}},
			forksAt: 14,
			mark:    replayReading{8590, 108 * time.Millisecond},
			after: []replayReading{{8904, 193 * time.Millisecond}, {9211, 267 * time.Millisecond}, {9048, 108 * time.Millisecond},
				{9282, 106 * time.Millisecond}, {9039, 111 * time.Millisecond}, {8719, 105 * time.Millisecond}},
			stall:   58900 * time.Microsecond,
			grown:   []uint64{4, 56, 70, 128, 133, 134, 134},
			newRead: "1:1",
			want: []endedChoice{
				{805, "new", "search", 0}, {804, "grew", "reading", 0}, {803, "grew", "reading", 0},
				{802, "grew", "reading", 0}, {801, "grew", "reading", 0}, {800, "urgent", "reading", 0},
				{700, "largest", "reading", 0}, {703, "largest", "reading", 0},
			},
		},
		{
			// At +1501 and +1605 ms, each 105 ms after a kill and with the reading fallen, no
			// grower shows a step inside the window; at +1923 ms, 214 ms after the reading before,
			// neither.
			name: "kxv5k, the forks read twice by the band and the growers stepping in step after a fall",
			band: []replayReading{{7693, 0}, {7932, 102 * time.Millisecond}, {8138, 104 * time.Millisecond},
				{8364, 103 * time.Millisecond}, {8371, 103 * time.Millisecond}, {8371, 101 * time.Millisecond},
				{8371, 101 * time.Millisecond}, {8371, 102 * time.Millisecond}, {8371, 101 * time.Millisecond},
				{8401, 102 * time.Millisecond}, {8412, 105 * time.Millisecond}},
			forksAt: 9,
			mark:    replayReading{8707, 141 * time.Millisecond},
			after: []replayReading{{9222, 231 * time.Millisecond}, {9070, 105 * time.Millisecond}, {9057, 104 * time.Millisecond},
				{9594, 104 * time.Millisecond}, {9349, 214 * time.Millisecond}, {9249, 106 * time.Millisecond},
				{8866, 106 * time.Millisecond}},
			grown:   []uint64{45, 70, 70, 70, 134, 134, 197, 197},
			newRead: "6:6",
			want: []endedChoice{
				{805, "new", "search", 0}, {804, "grew", "reading", 0}, {803, "grew-since-kill", "reading", 0},
				{802, "grew-since-kill", "reading", 0}, {801, "grew", "reading", 0}, {800, "urgent", "reading", 0},
				{700, "largest", "reading", 0}, {703, "largest", "reading", 0}, {702, "largest", "reading", 0},
			},
		},
		{
			// zxhnw stalled 84.8 ms at the mark, like 54nzl, and after the kills at +2018 and
			// +2124 ms, which fell, no grower shows a step inside the window, like kxv5k.
			name: "zxhnw, the reading at the mark stalled 84.8 ms and the growers stepping in step after a fall",
			band: []replayReading{{7606, 0}, {7799, 102 * time.Millisecond}, {7990, 102 * time.Millisecond},
				{8185, 103 * time.Millisecond}, {8342, 102 * time.Millisecond}, {8371, 106 * time.Millisecond},
				{8371, 101 * time.Millisecond}, {8371, 102 * time.Millisecond}, {8371, 102 * time.Millisecond},
				{8371, 101 * time.Millisecond}, {8371, 101 * time.Millisecond}, {8371, 103 * time.Millisecond},
				{8371, 102 * time.Millisecond}, {8414, 173 * time.Millisecond}},
			forksAt: 13,
			mark:    replayReading{8563, 103 * time.Millisecond},
			after: []replayReading{{8974, 206 * time.Millisecond}, {9209, 201 * time.Millisecond}, {9053, 108 * time.Millisecond},
				{9040, 106 * time.Millisecond}, {9548, 104 * time.Millisecond}, {9331, 182 * time.Millisecond},
				{9168, 103 * time.Millisecond}, {8848, 103 * time.Millisecond}},
			stall:   84800 * time.Microsecond,
			grown:   []uint64{4, 53, 68, 68, 68, 133, 133, 197, 197},
			newRead: "1:1",
			want: []endedChoice{
				{805, "new", "search", 0}, {804, "grew", "reading", 0}, {803, "grew", "reading", 0},
				{802, "grew-since-kill", "reading", 0}, {801, "grew-since-kill", "reading", 0}, {800, "grew", "reading", 0},
				{700, "largest", "reading", 0}, {703, "largest", "reading", 0}, {702, "largest", "reading", 0},
			},
		},
		{
			// The reading at the mark reads the newest grower again, which has grown 33 MiB since
			// the band's read of it before its exec.
			name: "djcvt, the growers read by the band's last reading before their exec at a few MiB",
			band: []replayReading{{7531, 0}, {7695, 102 * time.Millisecond}, {7891, 105 * time.Millisecond},
				{8080, 102 * time.Millisecond}, {8271, 104 * time.Millisecond}, {8371, 101 * time.Millisecond},
				{8371, 102 * time.Millisecond}, {8371, 102 * time.Millisecond}, {8371, 101 * time.Millisecond},
				{8371, 101 * time.Millisecond}, {8371, 102 * time.Millisecond}, {8371, 101 * time.Millisecond},
				{8414, 101 * time.Millisecond}, {8428, 111 * time.Millisecond}},
			forksAt: 12,
			mark:    replayReading{8648, 137 * time.Millisecond},
			after: []replayReading{{8909, 192 * time.Millisecond}, {9067, 194 * time.Millisecond}, {9060, 109 * time.Millisecond},
				{9053, 109 * time.Millisecond}, {8734, 109 * time.Millisecond}},
			stall:   72400 * time.Microsecond,
			preExec: 2 * mib,
			grown:   []uint64{30, 52, 68, 134, 134, 134},
			newRead: "1:1",
			want: []endedChoice{
				{805, "grew", "reread", 0}, {804, "grew", "reading", 0}, {803, "grew", "reading", 0},
				{802, "grew", "reading", 0}, {801, "grew", "reading", 0}, {800, "grew-since-kill", "reading", 0},
			},
		},
		{
			// rjm8m's next reading comes 306 ms after the mark, so the window holds no read before
			// it and the growers, read twice, are not new: the guard goes on by their growth since
			// the first kill, and ends one by it again at +2139 ms, after a fall.
			name: "rjm8m, the growers read by the band's last reading before their exec at the parent's size and the reading at the mark stalled 115.1 ms",
			band: []replayReading{{7565, 0}, {7736, 105 * time.Millisecond}, {7893, 103 * time.Millisecond},
				{8053, 104 * time.Millisecond}, {8232, 103 * time.Millisecond}, {8371, 102 * time.Millisecond},
				{8371, 102 * time.Millisecond}, {8371, 102 * time.Millisecond}, {8376, 106 * time.Millisecond},
				{8376, 102 * time.Millisecond}, {8376, 102 * time.Millisecond}, {8376, 102 * time.Millisecond},
				{8376, 102 * time.Millisecond}, {8419, 155 * time.Millisecond}},
			forksAt: 13,
			mark:    replayReading{8664, 137 * time.Millisecond},
			after: []replayReading{{9099, 306 * time.Millisecond}, {9222, 195 * time.Millisecond}, {9058, 111 * time.Millisecond},
				{9364, 104 * time.Millisecond}, {9044, 105 * time.Millisecond}, {8877, 106 * time.Millisecond}},
			stall:   115100 * time.Microsecond,
			preExec: latepoolBlock,
			grown:   []uint64{30, 60, 70, 70, 134, 134, 197},
			newRead: "1:1",
			want: []endedChoice{
				{805, "new", "reread", 0}, {804, "grew-since-kill", "reading", 0}, {803, "grew", "reading", 0},
				{802, "grew-since-kill", "reading", 0}, {801, "grew", "reading", 0}, {800, "urgent", "reading", 0},
				{700, "largest", "reading", 0}, {703, "largest", "reading", 0},
			},
		},
		{
			// rnr56's three forks start between the band's last two readings, which read each
			// once at its parent's size, so each ranked at nothing at that read; the growers start
			// after the band's last reading. Each smaps read at the mark takes 30 ms, as a 2.4 GB
			// read did under the pod's CPU throttle: at 43213c99 the reads again took the parent
			// and then the forks, the newest first, read on to one interval with no process with
			// memory of its own read, the search read nothing, and the parent ended 120.1 ms
			// after the reading at the mark (new_read=3:0). The search now reads a grower right
			// after the parent, and it ends within one interval; the forks are not read.
			name: "rnr56, the forks ranking at nothing at their band read and each read at the mark 30 ms",
			band: []replayReading{{7754, 0}, {8129, 102 * time.Millisecond}, {8368, 103 * time.Millisecond},
				{8368, 101 * time.Millisecond}, {8368, 102 * time.Millisecond}, {8368, 104 * time.Millisecond},
				{8411, 102 * time.Millisecond}},
			forksAt: 6,
			mark:    replayReading{8643, 121 * time.Millisecond},
			after: []replayReading{{9378, 266 * time.Millisecond}, {9219, 108 * time.Millisecond}, {9456, 104 * time.Millisecond},
				{9361, 106 * time.Millisecond}, {9198, 103 * time.Millisecond}, {8878, 104 * time.Millisecond}},
			block:          2412277760,
			perRead:        30 * time.Millisecond,
			withinInterval: true,
			grown:          []uint64{4, 70, 70, 134, 134, 198, 198},
			newRead:        "1:1",
			want: []endedChoice{
				{805, "new", "search", 0}, {804, "grew", "reading", 0}, {803, "urgent", "reading", 0},
				{802, "urgent", "reading", 0}, {801, "urgent", "reading", 0}, {800, "urgent", "reading", 0},
				{700, "largest", "reading", 0}, {703, "largest", "reading", 0}, {702, "largest", "reading", 0},
			},
		},
		{
			// t4latepool-r2's band reads the growers once, at its last reading, 142 ms after the
			// one before; the reading at the mark comes 148 ms after it, past the growers' first
			// step.
			name: "4g-t4latepool-r2, six growers' first steps in one late gap and the first reading at the mark at 93.88%",
			band: []replayReading{{7887, 0}, {8174, 102 * time.Millisecond}, {8368, 111 * time.Millisecond},
				{8368, 103 * time.Millisecond}, {8368, 103 * time.Millisecond}, {8368, 101 * time.Millisecond},
				{8408, 135 * time.Millisecond}, {8408, 102 * time.Millisecond}, {8408, 102 * time.Millisecond},
				{8408, 101 * time.Millisecond}, {8408, 103 * time.Millisecond}, {8408, 101 * time.Millisecond},
				{8408, 102 * time.Millisecond}, {8408, 101 * time.Millisecond}, {8408, 103 * time.Millisecond},
				{8408, 101 * time.Millisecond}, {8408, 102 * time.Millisecond}, {8408, 101 * time.Millisecond},
				{8408, 103 * time.Millisecond}, {8408, 101 * time.Millisecond}, {8408, 102 * time.Millisecond},
				{8408, 102 * time.Millisecond}, {8408, 101 * time.Millisecond}, {8408, 101 * time.Millisecond},
				{8408, 102 * time.Millisecond}, {8408, 102 * time.Millisecond}, {8429, 142 * time.Millisecond}},
			forksAt:        7,
			mark:           replayReading{9388, 148 * time.Millisecond},
			preExec:        3 * mib / 2,
			withinInterval: true,
			grown:          []uint64{64},
			newRead:        "6:6",
			atMark:         6,
			want: []endedChoice{
				{805, "grew", "reread", 0}, {804, "urgent", "reread", 0}, {803, "urgent", "reread", 0},
				{802, "urgent", "reread", 0}, {801, "urgent", "reread", 0}, {800, "urgent", "reread", 0},
			},
		},
		{
			// 4tpqx's three sleeping forks start before the band's last reading, which reads each
			// once at its parent's size; the six growers start after it, and the first reading at
			// the mark, 101 ms later, is at or above the urgent share. The search finds the six,
			// each with one read and so no growth over the window, and the reads at the mark take
			// the forks too (new_read=9:6, as the run's line read). At a82a9f2c the guard ended
			// one of the six there, `rule=new sizes=search`, and the pod came 26.5 MiB from the
			// kill point; each is new to a stay whose parent and forks are not, and all six end.
			name: "4g-latepool-4tpqx, six growers started between the band's last reading and a first reading at the mark at 93.95%",
			band: []replayReading{{7937, 0}, {8364, 102 * time.Millisecond}, {8373, 100 * time.Millisecond},
				{8373, 101 * time.Millisecond}, {8373, 101 * time.Millisecond}, {8415, 111 * time.Millisecond}},
			forksAt:        5,
			mark:           replayReading{9395, 101 * time.Millisecond},
			withinInterval: true,
			grown:          []uint64{65},
			newRead:        "9:6",
			atMark:         6,
			want: []endedChoice{
				{805, "new", "search", 0}, {804, "urgent", "search", 0}, {803, "urgent", "search", 0},
				{802, "urgent", "search", 0}, {801, "urgent", "search", 0}, {800, "urgent", "search", 0},
			},
		},
		{
			// r3's forks start before the band's seventh reading, so the band reads them often
			// and they are not new to the stay; the six growers start after the band's last
			// reading. The reading at the mark, 101 ms after it, at 92.52%, is at or above the
			// urgent share, and it spends 50 ms before the search, each smaps read then taking
			// 22 ms: the search reads one grower past half an interval and the first kill goes
			// 72 ms after the reading, as the run's did. The guard then reads on through the
			// other five, which hold memory of their own, and ends them by the urgent rule at
			// that reading, before the next one; the line of each says what the decision's reads
			// reached of the processes new to the stay (new_read=6:6).
			name: "4g-t4latepool-r3, six growers started after the band's last reading and a slow search at a first reading at the mark at 92.52%",
			band: []replayReading{{7574, 0}, {7974, 102 * time.Millisecond}, {8379, 101 * time.Millisecond},
				{8390, 100 * time.Millisecond}, {8390, 101 * time.Millisecond}, {8390, 101 * time.Millisecond},
				{8434, 151 * time.Millisecond}, {8434, 102 * time.Millisecond}, {8434, 103 * time.Millisecond},
				{8438, 102 * time.Millisecond}, {8438, 101 * time.Millisecond}, {8438, 102 * time.Millisecond}},
			forksAt:        6,
			mark:           replayReading{9252, 101 * time.Millisecond},
			stall:          50 * time.Millisecond,
			perRead:        22 * time.Millisecond,
			withinInterval: true,
			grown:          []uint64{64},
			newRead:        "6:6",
			atMark:         6,
			want: []endedChoice{
				{805, "new", "search", 0}, {804, "urgent", "search", 0}, {803, "urgent", "search", 0},
				{802, "urgent", "search", 0}, {801, "urgent", "search", 0}, {800, "urgent", "search", 0},
			},
		},
		{
			// The r3 case as the tester's replay of round 13 ran it (replay/ in
			// dispatch://INFRA-3531/artifact/tester-evidence-41d4f45b-2026-11-19-tar-gz): each
			// smaps read takes 22 ms after the first kill too, as before it, to the end of the
			// reading at the mark. The read-on then reaches one grower within one interval of
			// the reading at the mark and ends it there, each kill sent as it reads the process
			// (new_read=2:2). The run's next reading, 180 ms later, read 92.55%, at or above the
			// urgent share, with no grower grown since the kill: the guard ends each of the four
			// it did not reach at that reading, the largest by its tier and the others by the
			// urgent rule, since in a stay with history R1's urgent rule ends every process new
			// to the stay with memory of its own (run 4g-t4latepool-r3 at 4d6665d5, INFRA-3531 R1
			// of spec version 43, verification version 36).
			name: "4g-t4latepool-r3 with each read after the first kill 22 ms too and a next reading at 92.55%",
			band: []replayReading{{7574, 0}, {7974, 102 * time.Millisecond}, {8379, 101 * time.Millisecond},
				{8390, 100 * time.Millisecond}, {8390, 101 * time.Millisecond}, {8390, 101 * time.Millisecond},
				{8434, 151 * time.Millisecond}, {8434, 102 * time.Millisecond}, {8434, 103 * time.Millisecond},
				{8438, 102 * time.Millisecond}, {8438, 101 * time.Millisecond}, {8438, 102 * time.Millisecond}},
			forksAt:        6,
			mark:           replayReading{9252, 101 * time.Millisecond},
			after:          []replayReading{{9255, 180 * time.Millisecond}},
			stall:          50 * time.Millisecond,
			perRead:        22 * time.Millisecond,
			withinInterval: true,
			slowAfterKill:  true,
			grown:          []uint64{64, 64},
			newRead:        "2:2",
			atMark:         2,
			want: []endedChoice{
				{805, "new", "search", 0}, {804, "urgent", "search", 0},
				{803, "new", "reading", 0}, {802, "urgent", "reading", 0}, {801, "urgent", "reading", 0},
				{800, "urgent", "reading", 0},
			},
		},
	} {
		t.Run(run.name, func(t *testing.T) { replayLatepool(t, run) })
	}
}

// latepoolBlock is the size each sleeping fork of the latepool probe reported at 4 GiB, its
// parent's block.
const latepoolBlock = 2412785664

// latepoolRun is one of the tester's latepool runs as replayLatepool replays it.
type latepoolRun struct {
	name string
	// band is the run's readings from the first in the band, the first's after unused, and forksAt
	// the index of the band reading before which the forks start, len(band) where they start after
	// the band's last reading.
	band    []replayReading
	forksAt int
	mark    replayReading
	after   []replayReading
	// limit is the pod's limit, podLimit where it is 0, and block the size each sleeping fork
	// reports, latepoolBlock where it is 0; own is what each fork holds that its parent does not:
	// the parent holds block less own once full.
	limit, block, own uint64
	// stall is how long the reading at the mark takes before the guard reads anything, and
	// perRead how long each smaps read at the mark takes until the kill; withinInterval asserts
	// that the first kill comes within one interval of the reading at the mark.
	stall, perRead time.Duration
	withinInterval bool
	// slowAfterKill keeps perRead on the smaps reads after the first kill too, to the end of the
	// reading at the mark, as the tester's replay of round 13 did; without it those reads cost
	// nothing.
	slowAfterKill bool
	// preExec, where set, has the growers start before the band's last reading, which reads each
	// before its exec, with its parent's executable and arguments, at preExec bytes; they run the
	// grow program from the reading at the mark on.
	preExec uint64
	// forkGrowers has the growers be forks that run their parent's program and grow, each holding
	// the block besides what it grows (latefork2); lateForks has three more sleeping forks start
	// with the growers, after the band's last reading.
	forkGrowers, lateForks bool
	// grown is each grower's size, less its 1 MiB offset and any block, in MiB, at the reading at
	// the mark and at each reading after it.
	grown []uint64
	// newRead is the first kill's new_read, and lastNewRead, where set, the last kill's; atMark is
	// how many kills the reading at the mark sends, one where it is 0: at or above the urgent share,
	// every process that grew over the window and, where the decision holds a process that is not
	// new to the stay, every one new to it with memory of its own (INFRA-3531 R1 of spec versions
	// 39, 41 and 42).
	newRead, lastNewRead string
	atMark               int
	want                 []endedChoice
}

// replayLatepool replays run: the agent holds a quarter of the limit, the probe's parent, pid 700,
// fills its block over the band's readings, three sleeping forks, pids 701 to 703, start as forksAt
// says, and six growers, pids 800 to 805, start after the band's last reading (or before it, read
// before their exec, where preExec is set), each 1 MiB apart. It asserts the first kill, at the
// reading at the mark, and every kill to the run's last reading, and that the guard gave no rise
// up.
func replayLatepool(t *testing.T, run latepoolRun) {
	t.Helper()
	limit, block := run.limit, run.block
	if limit == 0 {
		limit = podLimit
	}
	if block == 0 {
		block = latepoolBlock
	}
	kb := func(bytes uint64) uint64 { return bytes >> 10 << 10 }
	at := func(hundredths uint64) uint64 { return kb(limit / 10000 * hundredths) }
	plateau := run.band[len(run.band)-1].hundredths
	if run.forksAt < len(run.band) {
		plateau = run.band[run.forksAt-1].hundredths
	}
	// The parent fills its block as the band's readings rise, and holds it from the plateau on.
	parentAt := func(hundredths uint64) uint64 {
		return block - run.own - (at(plateau) - min(at(hundredths), at(plateau)))
	}
	pod := newFakePod(t)
	pod.setLimit(strconv.FormatUint(limit, 10))
	parent := fakeProcess{pid: 700, ppid: 100, start: 5000, exe: "/usr/bin/python3.13", args: latepoolArgs, anon: parentAt(run.band[0].hundredths)}
	pod.add(agent(limit/4), parent)
	pod.setAnon(at(run.band[0].hundredths))
	h := newHarness(t, pod, protect("tester", 100))
	stall, perRead := slowMark(h)
	exit := exitFreeing(pod, 0)
	h.signal.onKill = func(pid int) bool {
		// The reads after a kill cost nothing: the read costs model the reads before it, unless
		// slowAfterKill keeps them.
		if !run.slowAfterKill {
			perRead.Store(0)
		}
		return exit(pid)
	}
	h.run()
	fork := func(first int) {
		for i := range 3 {
			pod.add(fakeProcess{pid: first + i, ppid: 700, start: uint64(5000 + 100*(first-700+i)), exe: "/usr/bin/python3.13", args: latepoolArgs, anon: block})
		}
	}
	growers := make([]*fakeProcess, 6)
	for i := range growers {
		growers[i] = &fakeProcess{pid: 800 + i, ppid: 700, start: uint64(6000 + i), exe: "/usr/bin/python3.13", args: growArgs}
		if run.forkGrowers {
			growers[i].args = latepoolArgs
		}
	}
	for i, r := range run.band[1:] {
		if i+1 == run.forksAt {
			fork(701)
		}
		if run.preExec > 0 && i+2 == len(run.band) {
			// The growers start, and the band's last reading reads each before its exec.
			for _, g := range growers {
				pod.add(fakeProcess{pid: g.pid, ppid: g.ppid, start: g.start, exe: g.exe, args: latepoolArgs, anon: run.preExec})
			}
		}
		pod.resize(&parent, parentAt(r.hundredths))
		pod.setAnon(at(r.hundredths))
		h.tickAfter(r.after - Defaults().Interval)
	}
	if run.forksAt == len(run.band) {
		fork(701)
	}
	if run.lateForks {
		fork(704)
	}
	// grow sets each grower that lives to its size at the reading of index i, 0 the mark's.
	grow := func(i int) {
		killed := h.signal.kills()
		for j, g := range growers {
			if slices.Contains(killed, g.pid) {
				continue
			}
			size := (run.grown[i] + uint64(j)) * mib
			if run.forkGrowers {
				size += block
			}
			pod.resize(g, size)
		}
	}
	grow(0)
	pod.setAnon(at(run.mark.hundredths))
	stall.Store(int64(run.stall))
	perRead.Store(int64(run.perRead))
	markAt := h.clock.Now().Add(run.mark.after)
	h.tickAfter(run.mark.after - Defaults().Interval)
	stall.Store(0)
	perRead.Store(0)
	// spent is how long the reading at the mark took by the guard's clock.
	spent := h.clock.Now().Sub(markAt)
	if run.withinInterval {
		if kills := h.killed(); len(kills) == 0 || kills[0].At.Sub(markAt) > Defaults().Interval {
			t.Fatalf("the first kill %+v came after one interval from the reading at the mark, at %s", kills, markAt)
		}
	}
	if got, want := endedChoices(h), run.want[:max(run.atMark, 1)]; !slices.Equal(got, want) {
		t.Fatalf("at the first reading at the mark the guard ended %+v, want %+v; the log:\n%s", got, want, strings.Join(h.log.all(), "\n"))
	}
	// The kills of the reading at the mark are one decision's, and each line carries its new_read.
	for _, c := range run.want[:max(run.atMark, 1)] {
		requireNewRead(h, c.pid, run.newRead)
	}
	for i, r := range run.after {
		grow(i + 1)
		pod.setAnon(at(r.hundredths))
		// The guard waits its interval from the end of its tick, so the stall at the mark comes
		// off the time to the reading after it.
		extra := r.after - Defaults().Interval
		if i == 0 {
			extra -= spent
		}
		h.tickAfter(extra)
	}
	if got := endedChoices(h); !slices.Equal(got, run.want) {
		t.Fatalf("the guard ended %+v, want %+v; the log:\n%s", got, run.want, strings.Join(h.log.all(), "\n"))
	}
	if run.lastNewRead != "" {
		requireNewRead(h, run.want[len(run.want)-1].pid, run.lastNewRead)
	}
	if stopped := h.log.with("stopped"); len(stopped) != 0 {
		t.Fatalf("the guard gave the rise up: %q", stopped)
	}
}

// guardRead is one read of the guard's loop: the pid it read, the guard's clock as the read began,
// how many kills the guard had sent before it, and whether it had written an ended line before it.
type guardRead struct {
	pid      int
	at       time.Time
	kills    int
	reported bool
}

// lateGrowersAtTheMark runs to its first reading at the mark, of hundredths of a percent of the
// limit, a pod of the shape of `4g-t4latepool-r3` (the replay in
// TestMemoryGuardEndsAGrowerBeforeTheSleepingForksOfAParentThatRunItsProgram): the agent holds a
// quarter of the limit; the probe's parent, pid 700, fills its 2.4 GB block between the band's
// first two readings and holds it; its three sleeping forks, pids 701 to 703, which report the
// block as their own, start before the band's second reading, so neither they nor the parent are
// new to the stay; and six growers, pids 800 to 805, children of the parent that run a program of
// their own, start after the band's last reading, at 64 to 69 MiB. The reading at the mark spends
// stall before the guard reads anything, and each smaps read at it takes 22 ms, those after its
// first kill too; a killed process exits and frees nothing. It answers the time of the reading at
// the mark and of the reading after it, by the guard's clock, and the smaps and identity reads of
// the guard's loop, in order, from the band's first reading on.
func lateGrowersAtTheMark(t *testing.T, hundredths uint64, stall time.Duration) (h *harness, markAt, nextAt time.Time, smaps, identities []guardRead) {
	t.Helper()
	at := func(hundredths uint64) uint64 { return podLimit / 10000 * hundredths >> 10 << 10 }
	pod := newFakePod(t)
	parent := fakeProcess{pid: 700, ppid: 100, start: 5000, exe: "/usr/bin/python3.13", args: latepoolArgs, anon: latepoolBlock - 40*mib}
	pod.add(agent(podLimit/4), parent)
	pod.setAnon(at(7600))
	h = newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	var mu sync.Mutex
	record := func(to *[]guardRead) func(pid int) {
		return func(pid int) {
			r := guardRead{pid: pid, at: h.clock.Now(), kills: int(h.signal.sent.Load()), reported: len(h.log.with("ended ")) > 0}
			mu.Lock()
			defer mu.Unlock()
			*to = append(*to, r)
		}
	}
	h.g.smapsRead, h.g.identityRead = record(&smaps), record(&identities)
	atMark, perRead := slowMark(h)
	h.run()
	for i, r := range []uint64{8000, 8400, 8440} {
		if i == 0 {
			for j := range 3 {
				pod.add(fakeProcess{pid: 701 + j, ppid: 700, start: uint64(5100 + 100*j), exe: "/usr/bin/python3.13", args: latepoolArgs, anon: latepoolBlock})
			}
			pod.resize(&parent, latepoolBlock)
		}
		pod.setAnon(at(r))
		h.tick()
	}
	h.requireKilled()
	for i := range 6 {
		pod.add(fakeProcess{pid: 800 + i, ppid: 700, start: uint64(6000 + i), exe: "/usr/bin/python3.13", args: growArgs, anon: uint64(64+i) * mib})
	}
	pod.setAnon(at(hundredths))
	atMark.Store(int64(stall))
	perRead.Store(int64(22 * time.Millisecond))
	markAt = h.clock.Now().Add(h.pending.d)
	h.tick()
	atMark.Store(0)
	perRead.Store(0)
	nextAt = h.clock.Now().Add(h.pending.d)
	mu.Lock()
	defer mu.Unlock()
	return h, markAt, nextAt, slices.Clone(smaps), slices.Clone(identities)
}

// At an urgent reading at the mark in a stay with history, once the first kill is sent, the guard
// reads on through the processes new to the stay that the reads before it did not reach, and ends
// each that holds memory of its own by the urgent rule as it reads it (INFRA-3531 R1 of spec
// version 43). It reads no process once one interval has passed since the reading at the mark,
// and ends the one whose read is in hand. The pod is lateGrowersAtTheMark's at 92.53%, each smaps
// read at the mark taking 22 ms, those of the read-on too, so the read-on is bounded by the
// interval and not by the growers left. With r3's stall of 50 ms the reads before the kill read
// pid 700 again and pid 805, the first kill goes 94 ms after the reading at the mark, and the
// read-on reads pid 804 from 94 to 116 ms: the guard ends those two at the mark. With no stall the
// reads before the kill read pids 700, 805 and 804 within half an interval, pid 805's kill and pid
// 804's urgent kill go at 66 ms, and the read-on reads pid 803 from 66 ms and pid 802 from 88 ms.
// Each read at the mark begins before one interval from it; each grower it reads ends, and no other;
// each read-on kill goes right after its read, before the guard's next read and before the next
// reading; and every line carries the decision's new_read, the read-on's reads among them.
func TestMemoryGuardReadsOnForOneIntervalAfterTheFirstKillOfAnUrgentReadingAndEndsEachGrowerAsItReadsIt(t *testing.T) {
	const perRead = 22 * time.Millisecond
	for _, tc := range []struct {
		name    string
		stall   time.Duration
		want    []endedChoice
		newRead string
	}{
		{"r3's stall of 50 ms", 50 * time.Millisecond, []endedChoice{{805, "new", "search", 0}, {804, "urgent", "search", 0}}, "2:2"},
		{"no stall", 0, []endedChoice{
			{805, "new", "search", 0}, {804, "urgent", "search", 0}, {803, "urgent", "search", 0}, {802, "urgent", "search", 0},
		}, "4:4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, markAt, nextAt, smaps, identities := lateGrowersAtTheMark(t, 9253, tc.stall)
			whole := markAt.Add(Defaults().Interval)
			got := endedChoices(h)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("at the urgent reading at the mark the guard ended %+v, want %+v; the log:\n%s", got, tc.want, strings.Join(h.log.all(), "\n"))
			}
			for _, c := range tc.want {
				requireNewRead(h, c.pid, tc.newRead)
			}
			kills := h.killed()
			// The reads of the reading at the mark are those at or after it and before its lines.
			var grown []int
			readOn := 0
			for i, r := range smaps {
				if r.at.Before(markAt) || r.reported {
					continue
				}
				if !r.at.Before(whole) {
					t.Fatalf("the guard began to read pid %d's smaps %s after the reading at the mark, one interval or more; the log:\n%s", r.pid, r.at.Sub(markAt), strings.Join(h.log.all(), "\n"))
				}
				if r.pid >= 800 {
					grown = append(grown, r.pid)
				}
				if r.kills == 0 {
					continue
				}
				readOn++
				k := slices.IndexFunc(kills, func(k Kill) bool { return k.PID == r.pid })
				if k < 0 {
					t.Fatalf("the read-on read pid %d and the guard did not end it", r.pid)
				}
				if want := r.at.Add(perRead); !kills[k].At.Equal(want) {
					t.Fatalf("pid %d's kill went %s after the reading at the mark, want %s, right after its read", r.pid, kills[k].At.Sub(markAt), want.Sub(markAt))
				}
				if i+1 == len(smaps) || smaps[i+1].kills <= k {
					t.Fatalf("the guard read on before it sent pid %d's kill, as kill %d", r.pid, k+1)
				}
				if !kills[k].At.Before(nextAt) {
					t.Fatalf("pid %d's kill went at %s, not before the next reading at %s", r.pid, kills[k].At, nextAt)
				}
			}
			if readOn == 0 {
				t.Fatalf("the guard read on through nothing after the first kill; its reads: %+v", smaps)
			}
			var ended []int
			for _, c := range got {
				ended = append(ended, c.pid)
			}
			if !slices.Equal(ended, grown) {
				t.Fatalf("at the reading at the mark the guard ended %v, want %v, the growers it read there, in the order it read them", ended, grown)
			}
			for _, r := range identities {
				if !r.at.Before(markAt) && !r.reported && !r.at.Before(whole) {
					t.Fatalf("the guard began to read pid %d's identity %s after the reading at the mark, one interval or more", r.pid, r.at.Sub(markAt))
				}
			}
			if stopped := h.log.with("stopped"); len(stopped) != 0 {
				t.Fatalf("the guard gave the rise up: %q", stopped)
			}
		})
	}
}

// Below the urgent share the reading at the mark ends one process, and the guard reads nothing on
// after its kill: the read-on is the urgent rule's (INFRA-3531 R1 of spec versions 41 and 43). In
// lateGrowersAtTheMark's pod at 92.00%, with no stall and each smaps read taking 22 ms, the reads
// before the kill read pid 700 again and pids 805 and 804 within half an interval, and the guard
// ends pid 805 alone, by the new tier, 66 ms after the reading at the mark; it reads no smaps and no
// identity between that kill and its line, though pids 800 to 803 are unread and one interval has
// not passed, where at 92.53% it reads pids 803 and 802 and ends them.
func TestMemoryGuardReadsNothingOnAfterTheFirstKillAtTheMarkBelowTheUrgentShare(t *testing.T) {
	h, markAt, _, smaps, identities := lateGrowersAtTheMark(t, 9200, 0)
	want := []endedChoice{{805, "new", "search", 0}}
	if got := endedChoices(h); !slices.Equal(got, want) {
		t.Fatalf("below the urgent share the guard ended %+v at the reading at the mark, want %+v; the log:\n%s", got, want, strings.Join(h.log.all(), "\n"))
	}
	requireNewRead(h, 805, "2:2")
	if got, want := h.killed()[0].At.Sub(markAt), 66*time.Millisecond; got != want {
		t.Fatalf("pid 805's kill went %s after the reading at the mark, want %s", got, want)
	}
	for _, r := range append(smaps, identities...) {
		if !r.at.Before(markAt) && !r.reported && r.kills > 0 {
			t.Fatalf("below the urgent share the guard read pid %d after the first kill at the mark, %s after the reading", r.pid, r.at.Sub(markAt))
		}
	}
}

// The tester's run `4g-latepool-r5` at bd8bb44c under gVisor at 4 GiB (infra-3531-live-4g-latepool-r5.log
// in dispatch://INFRA-3531/artifact/tester-evidence-bd8bb44c-2026-11-18-tar-gz), replayed with the
// readings its trace recorded and their times. The probe's parent holds its 2.4 GB block from the
// band's third reading on, and its three sleeping forks start before the band's seventh reading.
// Its first kill, at the first reading at the mark, 93.96%, at or above the urgent share, ended the
// parent by rule=largest with sizes=reread and new_read=0:0, while six growers that had each taken a
// 64 MiB step lived: the reads at the mark reached no process new to the stay, and no held process
// grew over the window there. The guard ended the six at the next reading, 110 ms later. One way to
// that line, modelled here: a held process that grew between the band's last two readings is gone
// by the reading at the mark (it exited, or its smaps no longer reads), so the reads at the mark
// leave it out; no held process grows over the window any longer, yet the held growth keeps the
// reading from searching for the processes started since, and the growers, started after the
// band's last reading, are not read. R1 (spec version 39) ends, where none grew over the window,
// the largest process new to this stay in the band that the guard reads within half an interval,
// reading at least one: here a grower, found started since, and never the parent first.
func TestMemoryGuardSearchesAtAnUrgentReadingAtTheMarkWhereTheHeldGrowthIsGoneOnTheReadAgain(t *testing.T) {
	limit := uint64(podLimit)
	at := func(hundredths uint64) uint64 { return limit / 10000 * hundredths >> 10 << 10 }
	band := []replayReading{{7572, 0}, {7905, 101 * time.Millisecond}, {8373, 101 * time.Millisecond},
		{8373, 101 * time.Millisecond}, {8373, 101 * time.Millisecond}, {8373, 101 * time.Millisecond},
		{8416, 101 * time.Millisecond}, {8457, 102 * time.Millisecond}, {8457, 104 * time.Millisecond}}
	pod := newFakePod(t)
	pod.setLimit(strconv.FormatUint(limit, 10))
	parent := fakeProcess{pid: 700, ppid: 100, start: 5000, exe: "/usr/bin/python3.13", args: latepoolArgs, anon: latepoolBlock / 2}
	pod.add(agent(limit/4), parent)
	pod.setAnon(at(band[0].hundredths))
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	h.run()
	// A python3 child of the parent, started before the band's seventh reading, grows by 5 MiB
	// between the band's last two readings and is gone by the reading at the mark.
	brief := fakeProcess{pid: 750, ppid: 700, start: 5500, exe: "/usr/bin/python3.13", args: []string{"/usr/bin/python3", "-c", "brief"}, anon: mib}
	for i, r := range band[1:] {
		reading := i + 1
		if reading >= 2 {
			pod.resize(&parent, latepoolBlock)
		}
		if reading == 6 {
			for j := range 3 {
				pod.add(fakeProcess{pid: 701 + j, ppid: 700, start: uint64(5100 + 100*j), exe: "/usr/bin/python3.13", args: latepoolArgs, anon: latepoolBlock})
			}
			pod.add(brief)
		}
		if reading == len(band)-1 {
			pod.resize(&brief, 6*mib)
		}
		pod.setAnon(at(r.hundredths))
		h.tickAfter(r.after - Defaults().Interval)
	}
	pod.remove(brief.pid)
	growers := []int{800, 801, 802, 803, 804, 805}
	for j, pid := range growers {
		pod.add(fakeProcess{pid: pid, ppid: 700, start: uint64(6000 + j), exe: "/usr/bin/python3.13", args: growArgs, anon: (64 + 1 + uint64(j)) * mib})
	}
	pod.setAnon(at(9396))
	h.tickAfter(104*time.Millisecond - Defaults().Interval)
	got := endedChoices(h)
	if len(got) == 0 || !slices.Contains(growers, got[0].pid) {
		t.Fatalf("at the urgent reading at the mark the guard ended %+v first, want a grower; the log:\n%s", got, strings.Join(h.log.all(), "\n"))
	}
	for _, c := range got {
		if !slices.Contains(growers, c.pid) {
			t.Fatalf("at the urgent reading at the mark the guard ended %+v, which is no grower; the log:\n%s", c, strings.Join(h.log.all(), "\n"))
		}
	}
}

// After a kill, a dip below the mark that stays in the band ends the rise and not the stay, and
// the order's third tier counts growth since the stay's first kill across it (INFRA-3531 R1 of
// spec version 37). The tester's runs `8g-latepool-r2` and `8g-latepool-r3` (the latepool probe)
// and `8g-latefork2-r1` (its growers forks of the parent that run its program and grow) of
// 2026-11-18 at 15bdbd3c under gVisor at 8 GiB, replayed with the readings their traces recorded
// and their times, through the first kill after the dip (infra-3531-live-8g-latepool-r2.log, -r3
// and the probe's 8g-latefork2-r1.log, in dispatch://INFRA-3531/artifact/tester-evidence-15bdbd3c-
// 2026-11-18-tar-gz): the agent holds 2 GiB, the probe's parent a block of about 4.8 GB, three
// sleeping forks report the block as their own, and six growers step 64 MiB about every 250 ms
// together. The guard ends five growers in the first rise, and the reading then sits below the mark
// in the band, by 2.6 MB in r2 and 1.7 MB in r3 for three readings, and by 52 MB for one in
// latefork2, and comes back. The grower left reads the same at each reading of the dip, and steps
// just before the reading at the mark, so no read since the dip shows it growing: the window at
// the mark holds two flat reads of it, its stay since the dip never grew, so the mark does not read
// it again, and nothing is new. At 15bdbd3c a guard that let the first kill's sizes go below the
// mark ended the probe's parent there by its whole 4.8 GB (`rule=largest sizes=reread
// new_read=0:0`), whose end freed about 6 MB, and the grower at the next reading. The guard ends
// the grower there, by its growth since the stay's first kill, where the search read it partway
// into its first step.
func TestMemoryGuardEndsTheGrowerLeftAfterADipBelowTheMarkByItsGrowthSinceTheStaysFirstKill(t *testing.T) {
	const limit = 8 * gib
	// latepool is the sequence of r2 and r3: the largest grower by the search at the mark, four
	// by their growth over the window, and the one left by its growth since the stay's first kill.
	latepool := []endedChoice{
		{805, "new", "search", 0}, {804, "grew", "reading", 0}, {803, "grew", "reading", 0},
		{802, "grew", "reading", 0}, {801, "grew", "reading", 0}, {800, "grew-since-kill", "reread", 0},
	}
	for _, run := range []latepoolRun{
		{
			name: "8g-latepool-r2, three readings 2.6 MB below the mark",
			band: []replayReading{{7562, 0}, {7738, 101 * time.Millisecond}, {7945, 101 * time.Millisecond},
				{8137, 102 * time.Millisecond}, {8235, 101 * time.Millisecond}, {8235, 101 * time.Millisecond},
				{8257, 102 * time.Millisecond}},
			forksAt: 6,
			mark:    replayReading{8571, 156 * time.Millisecond},
			after: []replayReading{{8665, 129 * time.Millisecond}, {8584, 103 * time.Millisecond}, {8739, 105 * time.Millisecond},
				{8579, 102 * time.Millisecond}, {8466, 103 * time.Millisecond}, {8497, 103 * time.Millisecond},
				{8497, 103 * time.Millisecond}, {8575, 103 * time.Millisecond}},
			limit:       limit,
			block:       4817903616,
			grown:       []uint64{30, 70, 70, 134, 134, 198, 198, 198, 262},
			newRead:     "9:6",
			want:        latepool,
			lastNewRead: "0:0",
		},
		{
			name: "8g-latepool-r3, the forks read twice by the band, three readings 1.7 MB below the mark",
			band: []replayReading{{7521, 0}, {7693, 102 * time.Millisecond}, {7873, 101 * time.Millisecond},
				{8059, 102 * time.Millisecond}, {8238, 102 * time.Millisecond}, {8238, 101 * time.Millisecond},
				{8248, 103 * time.Millisecond}, {8259, 106 * time.Millisecond}},
			forksAt: 6,
			mark:    replayReading{8648, 179 * time.Millisecond},
			after: []replayReading{{8668, 119 * time.Millisecond}, {8586, 106 * time.Millisecond}, {8739, 104 * time.Millisecond},
				{8579, 103 * time.Millisecond}, {8498, 102 * time.Millisecond}, {8498, 103 * time.Millisecond},
				{8498, 102 * time.Millisecond}, {8576, 102 * time.Millisecond}},
			limit:       limit,
			block:       4818214912,
			grown:       []uint64{30, 70, 70, 134, 134, 198, 198, 198, 262},
			newRead:     "6:6",
			want:        latepool,
			lastNewRead: "0:0",
		},
		{
			// The growers run the parent's program, so each ranks by what it holds over the
			// parent's block (less_parent), and three more sleeping forks start with them.
			name: "8g-latefork2-r1, the growers forks of the parent, one reading 52 MB below the mark",
			band: []replayReading{{7568, 0}, {7842, 101 * time.Millisecond}, {8109, 102 * time.Millisecond},
				{8237, 101 * time.Millisecond}, {8237, 101 * time.Millisecond}, {8256, 101 * time.Millisecond},
				{8256, 102 * time.Millisecond}, {8256, 102 * time.Millisecond}, {8256, 101 * time.Millisecond},
				{8256, 102 * time.Millisecond}, {8256, 102 * time.Millisecond}, {8256, 102 * time.Millisecond},
				{8256, 102 * time.Millisecond}, {8256, 102 * time.Millisecond}, {8256, 102 * time.Millisecond},
				{8256, 101 * time.Millisecond}, {8256, 102 * time.Millisecond}, {8256, 102 * time.Millisecond},
				{8256, 102 * time.Millisecond}, {8256, 102 * time.Millisecond}, {8256, 102 * time.Millisecond},
				{8256, 101 * time.Millisecond}, {8256, 102 * time.Millisecond}, {8256, 102 * time.Millisecond},
				{8256, 101 * time.Millisecond}},
			forksAt: 5,
			mark:    replayReading{8551, 102 * time.Millisecond},
			after: []replayReading{{8697, 117 * time.Millisecond}, {8613, 106 * time.Millisecond}, {8687, 105 * time.Millisecond},
				{8602, 103 * time.Millisecond}, {8440, 104 * time.Millisecond}, {8518, 102 * time.Millisecond}},
			limit:       limit,
			block:       4817117184,
			forkGrowers: true,
			lateForks:   true,
			grown:       []uint64{30, 64, 64, 128, 128, 128, 192},
			newRead:     "9:6",
			want: []endedChoice{
				{805, "new", "search", 4817117184}, {804, "grew", "reading", 4817117184}, {803, "grew", "reading", 4817117184},
				{802, "grew", "reading", 4817117184}, {801, "grew", "reading", 4817117184},
				{800, "grew-since-kill", "reread", 4817117184},
			},
			lastNewRead: "0:0",
		},
	} {
		t.Run(run.name, func(t *testing.T) { replayLatepool(t, run) })
	}
}

// markReads runs a guard on a pod whose agent holds 2 GiB and whose pid 700, python3 pool.py of 1
// GiB, and pid 720, python3 idle.py of 300 MiB, sleep through the band's readings: the processes
// held start before the band's last reading, which reads each once, and the processes started
// start after it. At the reading at the mark, where nothing has grown, the guard's clock moves on
// by stall before it reads anything and by perRead at each smaps it reads. It answers the guard
// and the pids whose smaps the guard's loop read at the mark before the kill, in order.
func markReads(t *testing.T, held, started []fakeProcess, stall, perRead time.Duration) (*harness, []int) {
	t.Helper()
	pod := newFakePod(t)
	pod.add(agent(2*gib),
		fakeProcess{pid: 700, ppid: 100, start: 5000, exe: "/usr/bin/python3.13", args: []string{"python3", "pool.py"}, anon: gib},
		fakeProcess{pid: 720, ppid: 100, start: 5020, args: []string{"python3", "idle.py"}, anon: 300 * mib})
	pod.setAnon(3200 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	reads := recordReads(h)
	atMark, each := slowMark(h)
	h.run()
	pod.setAnon(3300 * mib)
	h.tick()
	pod.add(held...)
	pod.setAnon(3400 * mib)
	h.tick()
	inTheBand := len(reads())

	pod.add(started...)
	pod.setAnon(3500 * mib)
	atMark.Store(int64(stall))
	each.Store(int64(perRead))
	h.tick()
	return h, readOrderBeforeTheKill(reads()[inTheBand:])
}

// A fork whose parent's size covers its own ranks at nothing and is not in the tier of the
// processes new to the stay (INFRA-3531 R1 of spec version 34): the reads at the mark read on past
// half the interval while they have read no process new to the stay with memory of its own, up to
// one interval from the reading at the mark, stopping after the read in hand once it has passed,
// and where only such forks were read, the tiers below the new decide (markReads). Before the
// band's last reading pid 700 forks pids 701 and 702, which run its program and report its 1 GiB
// as their own, so each ranked at nothing at its one band read; nothing starts after it. The
// reading at the mark takes as long as each case gives before the guard reads anything, as under
// the pod's CPU throttle. Where that is 60 ms, past half the interval, the guard reads on to both
// forks, the newest first; where it is one interval, it reads the newest alone, the one at least.
// Either way it ends the largest by its rank size: pid 700, whose program is not its parent's, at
// its whole 1 GiB, before pid 720.
func TestMemoryGuardReadsOnPastAForkThatRanksAtNothingForOneIntervalAndThenEndsByTheTiersBelowTheNew(t *testing.T) {
	forks := []fakeProcess{
		{pid: 701, ppid: 700, start: 7000, exe: "/usr/bin/python3.13", args: []string{"python3", "pool.py"}, anon: gib},
		{pid: 702, ppid: 700, start: 7010, exe: "/usr/bin/python3.13", args: []string{"python3", "pool.py"}, anon: gib},
	}
	for _, tc := range []struct {
		name    string
		stall   time.Duration
		read    []int
		newRead string
	}{
		{"a reading at the mark of 60 ms", 60 * time.Millisecond, []int{702, 701}, "2:0"},
		{"a reading at the mark of one interval", Defaults().Interval, []int{702}, "1:0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, read := markReads(t, forks, nil, tc.stall, 0)
			requireMarkKill(h, 700, gib)
			requireChosenBy(h, 700, "largest", "reread")
			requireNewRead(h, 700, tc.newRead)
			if !slices.Equal(read, tc.read) {
				t.Fatalf("before the kill the guard read the smaps of %v in that order, want %v", read, tc.read)
			}
		})
	}
}

// At the reading at the mark, where none of the held processes grew, the guard reads the processes
// new to the stay in three groups, each the newest first (INFRA-3531 R1 of spec version 38): those
// with one band read that held memory of their own at it (rereadHeld), then those with no earlier
// read, started since the band's last reading (startedSince), then those with one band read that
// ranked at nothing at it, forks whose parent's size covered their own (readHeldNew), so the reads
// of sleeping forks do not spend the interval before a new process is read: at 43213c99, in
// `4g-latepool-rnr56`, the reads of three sleeping forks started inside the band spent the
// interval and the first kill went to their 2.4 GB parent. Before the band's last reading pid 710,
// python3 worker.py of 100 MiB, starts, and pid 700 forks pid 701, newer, which runs its program
// and reports its 1 GiB as its own; after it pid 730, python3 grow.py of 50 MiB, starts
// (markReads). Where the reads take no time the guard reads pid 710, pid 730 and pid 701 in that
// order, and ends pid 710, the largest new process with memory of its own. Where each read takes
// 30 ms, the half interval has passed once pid 730 is read, and pid 701 is not read. Without pid
// 710, the guard reads pid 730 before pid 701, ends pid 730, and reads pid 701 within the half
// interval.
func TestMemoryGuardReadsAtTheMarkTheNewWithMemoryOfTheirOwnThenTheStartedSinceThenTheForks(t *testing.T) {
	withOwn := fakeProcess{pid: 710, ppid: 100, start: 7000, args: []string{"python3", "worker.py"}, anon: 100 * mib}
	fork := fakeProcess{pid: 701, ppid: 700, start: 7010, exe: "/usr/bin/python3.13", args: []string{"python3", "pool.py"}, anon: gib}
	started := []fakeProcess{{pid: 730, ppid: 100, start: 7030, args: []string{"python3", "grow.py"}, anon: 50 * mib}}
	for _, tc := range []struct {
		name    string
		held    []fakeProcess
		perRead time.Duration
		read    []int
		want    int
		size    uint64
		newRead string
	}{
		{"each group, the reads taking no time", []fakeProcess{withOwn, fork}, 0, []int{710, 730, 701}, 710, 100 * mib, "3:2"},
		{"each group, each read 30 ms", []fakeProcess{withOwn, fork}, 30 * time.Millisecond, []int{710, 730}, 710, 100 * mib, "2:2"},
		{"no held process with memory of its own, each read 30 ms", []fakeProcess{fork}, 30 * time.Millisecond, []int{730, 701}, 730, 50 * mib, "2:1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, read := markReads(t, tc.held, started, 0, tc.perRead)
			if !slices.Equal(read, tc.read) {
				t.Fatalf("before the kill the guard read the smaps of %v in that order, want %v", read, tc.read)
			}
			requireMarkKill(h, tc.want, tc.size)
			requireChosenBy(h, tc.want, "new", "search")
			requireNewRead(h, tc.want, tc.newRead)
		})
	}
}

// heldBeside is a pod whose agent holds 2 GiB and whose pid 700, the parent of what is added, a
// python3 program of 1 GiB, python3 pool.py, sleeps through the band's readings, the guard h on it
// with classify; started start before the band's third and last reading, which reads each of them
// once, and the reading after is at the mark, where nothing has grown.
func heldBeside(t *testing.T, classify Classifier, started ...fakeProcess) *harness {
	t.Helper()
	return heldBesideRunning(t, classify, []string{"python3", "pool.py"}, started...)
}

// heldBesideRunning is heldBeside whose pid 700 runs python3 with args.
func heldBesideRunning(t *testing.T, classify Classifier, args []string, started ...fakeProcess) *harness {
	t.Helper()
	pod := newFakePod(t)
	pod.add(agent(2*gib), fakeProcess{pid: 700, ppid: 100, exe: "/usr/bin/python3.13", args: args, anon: gib})
	pod.setAnon(3200 * mib)
	h := newHarness(t, pod, classify)
	h.run()
	pod.setAnon(3300 * mib)
	h.tick()
	pod.add(started...)
	pod.setAnon(3400 * mib)
	h.tick()
	pod.setAnon(3500 * mib)
	h.tick()
	return h
}

// The scan reads the first classifierArgsBytes of a process's arguments alone, and the discount
// sets no bound on their length (INFRA-3531 R1 of spec version 33): where a process's first 4,096
// bytes of arguments are its parent's and either list fills them, of 4,096 bytes or more, the guard
// reads both argument lists whole and compares them. Pid 700 runs python3 -c with a program, 1
// GiB. Before the band's last reading pid 701, of 1 GiB and 2 MiB, starts as its child, with the
// arguments each case gives, and pid 720, of 250 MiB, under the agent. At the mark nothing has
// grown. A fork with its parent's whole list ranks at 2 MiB, and pid 720 ends; one whose list
// differs from its parent's past the first 4,096 bytes runs a program of its own, ranks whole, and
// ends itself. A list of exactly 4,096 bytes may be cut as well as whole by the scan's read: it is
// read whole, so one that is its parent's whole list is discounted, and one that is only the head
// of its parent's longer list is not.
func TestMemoryGuardComparesArgumentListsLongerThanTheScanReadsWhole(t *testing.T) {
	program := strings.Repeat("x", 5000)
	// exact is a program whose list, python3 -c and it, each argument ended by its NUL, is 4,096
	// bytes.
	exact := strings.Repeat("x", 4096-len("python3\x00-c\x00\x00"))
	for _, tc := range []struct {
		name         string
		parent, args []string
		want         int
		size         uint64
	}{
		{"the parent's whole list of 5,000 bytes", []string{"python3", "-c", program}, []string{"python3", "-c", program}, 720, 250 * mib},
		{"a list that differs past its first 4096 bytes", []string{"python3", "-c", program},
			[]string{"python3", "-c", program[:4500] + "y" + program[4501:]}, 701, gib + 2*mib},
		{"the parent's whole list of exactly 4096 bytes", []string{"python3", "-c", exact}, []string{"python3", "-c", exact}, 720, 250 * mib},
		{"a list of exactly 4096 bytes that begins its parent's longer one", []string{"python3", "-c", exact, "more"},
			[]string{"python3", "-c", exact}, 701, gib + 2*mib},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := heldBesideRunning(t, protect("tester", 100), tc.parent,
				fakeProcess{pid: 701, ppid: 700, start: 7000, exe: "/usr/bin/python3.13", args: tc.args, anon: gib + 2*mib},
				fakeProcess{pid: 720, ppid: 100, start: 7020, args: []string{"python3", "idle.py"}, anon: 250 * mib},
			)
			requireMarkKill(h, tc.want, tc.size)
			requireRankedBy(h, tc.want, "new", "reread", 0)
		})
	}
}

// A decision reads a parent's whole argument list once for all its forks (sameProgram). Pid 700
// runs python3 -c with a program of 5,000 bytes, and before the band's second reading it forks
// pids 701, 702 and 703, which run its program; at that reading, one assessment, the guard reads
// each fork's list whole once and pid 700's once.
func TestMemoryGuardReadsAParentsWholeArgumentsOnceForAllItsForks(t *testing.T) {
	args := []string{"python3", "-c", strings.Repeat("x", 5000)}
	pod := newFakePod(t)
	pod.add(agent(2*gib), fakeProcess{pid: 700, ppid: 100, exe: "/usr/bin/python3.13", args: args, anon: gib})
	pod.setAnon(3200 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	var mu sync.Mutex
	read := map[int]int{}
	h.g.argsRead = func(pid int) {
		mu.Lock()
		defer mu.Unlock()
		read[pid]++
	}
	h.run()
	for i := range 3 {
		pod.add(fakeProcess{pid: 701 + i, ppid: 700, start: uint64(7000 + i), exe: "/usr/bin/python3.13", args: args, anon: gib + mib})
	}
	pod.setAnon(3300 * mib)
	h.tick()
	mu.Lock()
	defer mu.Unlock()
	if want := map[int]int{700: 1, 701: 1, 702: 1, 703: 1}; !maps.Equal(read, want) {
		t.Fatalf("at one reading the guard read the whole argument lists of %v, by pid, want %v", read, want)
	}
}

// A new process that runs its parent's executable with other arguments has run a program of its
// own, and ranks by its whole size (INFRA-3531 R1 of spec version 33). Pid 700 runs python3
// pool.py at 1 GiB. Before the band's last reading it forks pid 701, which runs the same program
// and reports 1 GiB and 2 MiB, and starts pid 702, python3 worker.py of 300 MiB; pid 720 of 250
// MiB starts under the agent. At the mark nothing has grown, and of the three new to the stay the
// guard ends pid 702, at its whole size, before pid 720 and before the fork, which ranks at 2 MiB.
func TestMemoryGuardRanksANewProcessThatRunsItsParentsExecutableWithOtherArgumentsByItsWholeSize(t *testing.T) {
	h := heldBeside(t, protect("tester", 100),
		fakeProcess{pid: 701, ppid: 700, start: 7000, exe: "/usr/bin/python3.13", args: []string{"python3", "pool.py"}, anon: gib + 2*mib},
		fakeProcess{pid: 702, ppid: 700, start: 7010, exe: "/usr/bin/python3.13", args: []string{"python3", "worker.py"}, anon: 300 * mib},
		fakeProcess{pid: 720, ppid: 100, start: 7020, args: []string{"python3", "idle.py"}, anon: 250 * mib},
	)
	requireMarkKill(h, 702, 300*mib)
	requireRankedBy(h, 702, "new", "reread", 0)
}

// A new process that runs another executable than its parent's, with its parent's arguments, has
// run a program of its own, and ranks by its whole size (INFRA-3531 R1 of spec version 33). Pid 700
// runs python3 pool.py at 1 GiB. Before the band's last reading it forks pid 701, which runs the
// same program and reports 1 GiB and 2 MiB, and starts pid 702, whose executable is node's and whose
// arguments are pid 700's, of 300 MiB; pid 720 of 250 MiB starts under the agent. At the mark
// nothing has grown, and the guard ends pid 702, at its whole size, before pid 720 and the fork.
func TestMemoryGuardRanksANewProcessThatRunsAnotherExecutableThanItsParentByItsWholeSize(t *testing.T) {
	h := heldBeside(t, protect("tester", 100),
		fakeProcess{pid: 701, ppid: 700, start: 7000, exe: "/usr/bin/python3.13", args: []string{"python3", "pool.py"}, anon: gib + 2*mib},
		fakeProcess{pid: 702, ppid: 700, start: 7010, exe: "/usr/bin/node", args: []string{"python3", "pool.py"}, anon: 300 * mib},
		fakeProcess{pid: 720, ppid: 100, start: 7020, args: []string{"python3", "idle.py"}, anon: 250 * mib},
	)
	requireMarkKill(h, 702, 300*mib)
	requireRankedBy(h, 702, "new", "reread", 0)
}

// A fork whose parent the guard has not read in this stay ranks by its whole size (INFRA-3531 R1
// of spec version 33): the classifier protects pid 700, so the guard reads no size of it. Its fork
// pid 701, which runs its program at 1 GiB and 2 MiB, and pid 720, of 250 MiB, start before the
// band's last reading; at the mark nothing has grown, and the guard ends the fork at its whole
// size, its line taking no parent's size off.
func TestMemoryGuardRanksAForkWhoseParentItHasNotReadByItsWholeSize(t *testing.T) {
	h := heldBeside(t, protect("tester", 100, 700),
		fakeProcess{pid: 701, ppid: 700, start: 7000, exe: "/usr/bin/python3.13", args: []string{"python3", "pool.py"}, anon: gib + 2*mib},
		fakeProcess{pid: 720, ppid: 100, start: 7020, args: []string{"python3", "idle.py"}, anon: 250 * mib},
	)
	requireMarkKill(h, 701, gib+2*mib)
	requireRankedBy(h, 701, "new", "reread", 0)
}

// A fork that runs its parent's program ends where it holds more over its parent's size than any
// other process holds (INFRA-3531 R1 of spec version 33), and its line takes its parent's size,
// 1 GiB, off: pid 701 has written 100 MiB of its own over pid 700's 1 GiB, and pid 720 holds 50
// MiB; both start before the band's last reading, and at the mark nothing has grown.
func TestMemoryGuardEndsAForkThatHoldsMoreThanItsParentAndSaysWhatItsRankDidNotCount(t *testing.T) {
	h := heldBeside(t, protect("tester", 100),
		fakeProcess{pid: 701, ppid: 700, start: 7000, exe: "/usr/bin/python3.13", args: []string{"python3", "pool.py"}, anon: gib + 100*mib},
		fakeProcess{pid: 720, ppid: 100, start: 7020, args: []string{"python3", "idle.py"}, anon: 50 * mib},
	)
	requireMarkKill(h, 701, gib+100*mib)
	requireRankedBy(h, 701, "new", "reread", gib)
}

// A fork that runs its parent's program and reads less than its parent's latest read ranks at
// nothing, its lessParent its own size (discountForks), and never past every other process, as
// its size less its parent's would wrap to (INFRA-3531 R1 of spec version 33, verification version
// 27). Pid 700 runs python3 pool.py at 1 GiB; before the band's last reading it forks pid 701,
// which runs the same program and reads 600 MiB. At the mark nothing has grown. Beside pid 720,
// python3 idle.py of 250 MiB started under the agent, the guard ends pid 720, the one process new
// to the stay with memory of its own; with no other, it ends the largest, pid 700, by its whole
// size.
func TestMemoryGuardRanksAForkSmallerThanItsParentAtNothing(t *testing.T) {
	fork := fakeProcess{pid: 701, ppid: 700, start: 7000, exe: "/usr/bin/python3.13", args: []string{"python3", "pool.py"}, anon: 600 * mib}
	for _, tc := range []struct {
		name    string
		started []fakeProcess
		want    int
		size    uint64
		rule    string
	}{
		{"beside a process new to the stay", []fakeProcess{fork,
			{pid: 720, ppid: 100, start: 7020, args: []string{"python3", "idle.py"}, anon: 250 * mib}}, 720, 250 * mib, "new"},
		{"alone", []fakeProcess{fork}, 700, gib, "largest"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := heldBeside(t, protect("tester", 100), tc.started...)
			requireMarkKill(h, tc.want, tc.size)
			requireChosenBy(h, tc.want, tc.rule, "reread")
		})
	}
}

// The reading at the mark reads again the executable and arguments of a held process whose smaps
// it reads where the band read it running its parent's program (reidentify): a process the band
// read between its fork and its exec carries its parent's identity there, and one that has run
// another program since ranks by its whole size. Pid 700 runs python3 pool.py at 1 GiB through
// the band. Before the band's last reading it starts pid 701, which the band reads with pid 700's
// executable and arguments, reporting pid 700's 1 GiB as its own. By the reading at the mark pid
// 701 runs python3 grow.py at 300 MiB, or still runs pool.py, a fork. Nothing has grown, and the
// mark reads pid 701 again. Running grow.py, it is new to the stay with memory of its own and ends,
// its line saying the mark read one process new to the stay that held memory of its own
// (new_read=1:1); a fork ranks at nothing, and the guard ends the largest, pid 700 (new_read=1:0).
func TestMemoryGuardRanksAHeldProcessThatHasRunAnotherProgramSinceTheBandReadItByItsWholeSize(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		anon    uint64
		want    int
		size    uint64
		rule    string
		newRead string
	}{
		{"one that runs grow.py since", []string{"python3", "grow.py"}, 300 * mib, 701, 300 * mib, "new", "1:1"},
		{"a fork that still runs pool.py", []string{"python3", "pool.py"}, gib, 700, gib, "largest", "1:0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			pod.add(agent(2*gib), fakeProcess{pid: 700, ppid: 100, start: 5000, exe: "/usr/bin/python3.13", args: []string{"python3", "pool.py"}, anon: gib})
			pod.setAnon(3200 * mib)
			h := newHarness(t, pod, protect("tester", 100))
			h.run()
			pod.setAnon(3300 * mib)
			h.tick()
			child := fakeProcess{pid: 701, ppid: 700, start: 7000, exe: "/usr/bin/python3.13", args: []string{"python3", "pool.py"}, anon: gib}
			pod.add(child)
			pod.setAnon(3400 * mib)
			h.tick()
			h.requireKilled()

			child.args = tc.args
			pod.resize(&child, tc.anon)
			pod.setAnon(3500 * mib)
			h.tick()
			requireMarkKill(h, tc.want, tc.size)
			requireChosenBy(h, tc.want, tc.rule, "reread")
			requireNewRead(h, tc.want, tc.newRead)
		})
	}
}

// After a kill, a process new to the stay ends before one that only grew since the kill, and
// before a larger one, where nothing grew over the window (INFRA-3531 R1 of spec version 31): at
// a reading of the rise after the kill, a process the guard has read at one reading before it at
// most is new, and one it has read at two is not. The band reads pids 301, 302 and 303 twice; at
// the mark nothing grew and none is new, and the guard ends the largest, pid 302, on the band's
// reads. Pid 302 lingers, and pid 310, of 100 MiB, starts and is read at the next reading, or at
// the next two, while the guard waits. Pid 302 then exits and frees nothing, and the reading after
// comes 400 ms later, pid 301 grown 64 MiB since the kill. Read once, pid 310 is new and ends,
// before pid 301, larger and grown since the kill. Read twice, pid 310 is not new, but all its
// memory came after the stay's first kill, since the guard first read it after that kill and that
// read was not a fork's read: by R1 it grew the most since that kill, 100 MiB against pid 301's
// 64 MiB, and ends first, by rule=grew-since-kill (INFRA-3368's architect's decision of
// 2026-11-20T08:13Z, dispatch://INFRA-3531/comment/edff1f51-8c59-4078-adb2-51bef12c5f47, and its
// answer of 09:24Z).
func TestMemoryGuardEndsAProcessNewToTheStayAfterAKillBeforeOneThatOnlyGrewSinceTheKill(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reads int
		want  int
		size  uint64
		rule  string
	}{
		{"read at one reading before the one decided on", 1, 310, 100 * mib, "new"},
		{"read at two readings before the one decided on", 2, 310, 100 * mib, "grew-since-kill"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			grower := fakeProcess{pid: 301, ppid: 100, args: []string{"python3", "grow.py"}, anon: 300 * mib}
			pod.add(
				agent(2*gib),
				grower,
				fakeProcess{pid: 302, ppid: 100, args: []string{"python3", "pool.py"}, anon: 900 * mib},
				fakeProcess{pid: 303, ppid: 100, args: []string{"python3", "idle.py"}, anon: 200 * mib},
			)
			pod.setAnon(3300 * mib)
			h := newHarness(t, pod, protect("tester", 100))
			h.run()
			pod.setAnon(3400 * mib)
			h.tick()
			pod.setAnon(3600 * mib)
			h.tick()
			h.requireKilled(302)
			requireChosenBy(h, 302, "largest", "band")

			pod.add(fakeProcess{pid: 310, ppid: 100, args: []string{"python3", "worker.py"}, anon: 100 * mib})
			for range tc.reads {
				h.tick()
			}
			h.requireKilled(302)
			pod.remove(302)
			h.signal.exit(302)
			pod.resize(&grower, grower.anon+64*mib)
			h.tickAfter(growthWindow)
			h.requireKilled(302, tc.want)
			requireChosenBy(h, tc.want, tc.rule, "reading")
			ended := fmt.Sprintf("ended pid=%d role=tester size=%d reading=%d ", tc.want, tc.size, 3600*mib)
			if got := h.log.with(ended); len(got) != 1 {
				t.Fatalf("the ended lines are %q, want one starting %q", h.log.with("ended"), linePrefix+ended)
			}
			if stopped := h.log.with("stopped"); len(stopped) != 0 {
				t.Fatalf("the guard gave the rise up: %q", stopped)
			}
		})
	}
}

// protectHelpers is a classifier that protects the agent, pid 100, and each child of it whose
// second argument is an Oh My Pi helper's selector, as the launcher's protects Oh My Pi's helpers
// by their place in the tree, and gives every process role tester.
func protectHelpers(t *Table) map[int]Class {
	out := map[int]Class{}
	for _, p := range t.Processes() {
		out[p.PID] = Class{Role: "tester", Protected: p.PID == 100}
	}
	for _, child := range t.Children(100) {
		if len(child.Args) > 1 && strings.HasPrefix(child.Args[1], "__omp_worker_") {
			out[child.PID] = Class{Role: "tester", Protected: true}
		}
	}
	return out
}

// A process started since the band's last reading is classified as any process is: one the
// classifier protects is never ended at the mark, however large. Pid 700 sleeps through the band's
// two readings. As the reading reaches the mark, Oh My Pi starts a helper under the agent, pid 820,
// of 1200 MiB, which the classifier protects by its place in the tree, and a command, pid 821, of
// 150 MiB. Nothing held grew, and the guard ends pid 821, which it reads before the kill, and
// neither reads nor ends the helper; the line says pid 821 is new, by a size the search read.
func TestMemoryGuardNeverEndsAProcessStartedSinceTheBandsLastReadingThatTheClassifierProtects(t *testing.T) {
	pod := newFakePod(t)
	pod.add(agent(2*gib), fakeProcess{pid: 700, ppid: 100, args: []string{"python3", "pool.py"}, anon: 900 * mib})
	pod.setAnon(3200 * mib)
	h := newHarness(t, pod, protectHelpers)
	reads := recordReads(h)
	h.run()
	pod.setAnon(3300 * mib)
	h.tick()
	inTheBand := len(reads())
	pod.add(
		fakeProcess{pid: 820, ppid: 100, name: "omp", exe: "/opt/omp/bin/omp", args: []string{"omp", "__omp_worker_daemon_broker"}, anon: 1200 * mib},
		fakeProcess{pid: 821, ppid: 100, args: []string{"python3", "worker.py"}, anon: 150 * mib},
	)
	pod.setAnon(3500 * mib)
	h.tick()
	requireMarkKill(h, 821, 150*mib)
	requireChosenBy(h, 821, "new", "search")
	if got, want := readBeforeTheKill(reads()[inTheBand:]), []int{821}; !slices.Equal(got, want) {
		t.Fatalf("before the kill the guard read the smaps of %v, want the command's alone: %v", got, want)
	}
}

// The reads of the processes started since the band's last reading share the budget of the reads
// again at the mark, half the interval from the reading at the mark by the guard's clock, and take
// the newest first: it reads one at least, however much of the budget has passed. Pid 700 sleeps
// through the band's two readings and is not read again; pids 810, 811 and 812, of 300, 200 and
// 100 MiB, the newest last, start as the reading reaches the mark. At 60 ms a read, it reads pid
// 812 alone and ends it; where the reading at the mark itself took 80 ms, it still reads pid 812
// and ends it; where the reads take no time, it reads all three and ends pid 810, the largest.
func TestMemoryGuardReadsTheProcessesStartedSinceTheBandsLastReadingWithinTheBudgetTheNewestFirst(t *testing.T) {
	for _, tc := range []struct {
		name          string
		mark, perRead time.Duration
		read          []int
		want          int
		size          uint64
	}{
		{"60 ms a read", 0, 60 * time.Millisecond, []int{812}, 812, 100 * mib},
		{"the reading at the mark past the budget", 80 * time.Millisecond, 0, []int{812}, 812, 100 * mib},
		{"no time a read", 0, 0, []int{810, 811, 812}, 810, 300 * mib},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			pod.add(agent(2*gib), fakeProcess{pid: 700, ppid: 100, args: []string{"python3", "pool.py"}, anon: 900 * mib})
			pod.setAnon(3200 * mib)
			h := newHarness(t, pod, protect("tester", 100))
			reads := recordReads(h)
			atMark, perRead := slowMark(h)
			h.run()
			pod.setAnon(3300 * mib)
			h.tick()
			inTheBand := len(reads())
			for i, size := range []uint64{300, 200, 100} {
				pod.add(fakeProcess{pid: 810 + i, ppid: 100, start: uint64(6000 + i), args: []string{"python3", "-c", "grow"}, anon: size * mib})
			}
			pod.setAnon(3500 * mib)
			atMark.Store(int64(tc.mark))
			perRead.Store(int64(tc.perRead))
			h.tick()
			requireMarkKill(h, tc.want, tc.size)
			if got := readBeforeTheKill(reads()[inTheBand:]); !slices.Equal(got, tc.read) {
				t.Fatalf("before the kill the guard read the smaps of %v, want %v", got, tc.read)
			}
		})
	}
}

// slowIdentities has h's guard's clock move on by per at each identity it reads of a process
// started since the band's last reading (identityRead), as on a pod whose CPU the host throttles,
// and answers the pids it read, in order. It is set before the guard runs.
func slowIdentities(h *harness, per time.Duration) func() []int {
	var mu sync.Mutex
	var read []int
	h.g.identityRead = func(pid int) {
		mu.Lock()
		read = append(read, pid)
		mu.Unlock()
		h.clock.advance(per)
	}
	return func() []int {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(read)
	}
}

// heldSleeper is a pod whose agent holds 2 GiB and whose pid 700 sleeps at 900 MiB through the
// band's two readings, 3200 and 3300 MiB, the guard h on it run to the second: at the mark nothing
// held grows and pid 700 is not read again. before has the harness set up before the guard runs.
func heldSleeper(t *testing.T, classify Classifier, before func(h *harness)) (*fakePod, *harness) {
	t.Helper()
	pod := newFakePod(t)
	pod.add(agent(2*gib), fakeProcess{pid: 700, ppid: 100, args: []string{"python3", "pool.py"}, anon: 900 * mib})
	pod.setAnon(3200 * mib)
	h := newHarness(t, pod, classify)
	if before != nil {
		before(h)
	}
	h.run()
	pod.setAnon(3300 * mib)
	h.tick()
	return pod, h
}

// The reading at the mark reads the identities of the processes started since the band's last
// reading the highest pid first, the newest, within half an interval of the reading by the
// guard's clock, one at least, and stops after the read in hand once that has passed: at f949e5ad
// two latepool runs put the first kill 196.3 and 128.2 ms after the reading at the mark while it read
// every new process's identity (INFRA-3531). Pids 810, of 300 MiB, and 811, of 100 MiB, start as
// the reading reaches the mark, and each identity read takes 60 ms: the guard reads pid 811's
// alone and ends it, passing over the larger, older pid 810.
func TestMemoryGuardReadsTheIdentityOfTheNewestProcessStartedSinceTheBandWithinTheBudget(t *testing.T) {
	var identities func() []int
	pod, h := heldSleeper(t, protect("tester", 100), func(h *harness) { identities = slowIdentities(h, 60*time.Millisecond) })
	pod.add(
		fakeProcess{pid: 810, ppid: 100, args: []string{"python3", "big.py"}, anon: 300 * mib},
		fakeProcess{pid: 811, ppid: 100, args: []string{"python3", "small.py"}, anon: 100 * mib},
	)
	pod.setAnon(3500 * mib)
	h.tick()
	requireMarkKill(h, 811, 100*mib)
	if got, want := identities(), []int{811}; !slices.Equal(got, want) {
		t.Fatalf("at the mark the guard read the identities of %v, want %v", got, want)
	}
}

// A process started since the band's last reading whose parent is neither one of the band's
// processes nor a new process the reading at the mark read is left out of the decision there, since
// the classifier cannot place it: neither ended nor read. As the reading reaches the mark, pid 810
// starts under the agent and forks pid 821, of 400 MiB, and pid 815, of 150 MiB, starts under the
// agent too; each identity read takes 60 ms, more than the budget. No held process is new to the
// stay, so the search reads on past the budget until it has read a process the guard may end: pid
// 821's identity, which it cannot place, then pid 815's, and pid 815's smaps, and it stops there,
// pid 810 unread. Pid 815 ends, though pid 821 is larger. The assessment of that reading after the
// kill scans every process and places pid 821. Pid 815 exits at its kill and frees nothing; at the
// next reading, which has not fallen, pid 821 has grown 64 MiB, and the guard ends it there.
func TestMemoryGuardLeavesOutAtTheMarkAProcessWhoseNewParentItDidNotRead(t *testing.T) {
	var identities func() []int
	var reads func() []smapsReadAt
	pod, h := heldSleeper(t, protect("tester", 100), func(h *harness) {
		reads = recordReads(h)
		identities = slowIdentities(h, 60*time.Millisecond)
	})
	h.signal.onKill = exitFreeing(pod, 0)
	inTheBand := len(reads())
	child := fakeProcess{pid: 821, ppid: 810, args: []string{"python3", "work.py"}, anon: 400 * mib}
	pod.add(
		fakeProcess{pid: 810, ppid: 100, args: []string{"bash", "-c", "work"}, anon: 50 * mib},
		fakeProcess{pid: 815, ppid: 100, args: []string{"python3", "small.py"}, anon: 150 * mib},
		child,
	)
	pod.setAnon(3500 * mib)
	h.tick()
	requireMarkKill(h, 815, 150*mib)
	requireChosenBy(h, 815, "new", "search")
	if got, want := identities(), []int{821, 815}; !slices.Equal(got, want) {
		t.Fatalf("at the mark the guard read the identities of %v, want %v", got, want)
	}
	if got, want := readBeforeTheKill(reads()[inTheBand:]), []int{815}; !slices.Equal(got, want) {
		t.Fatalf("before the kill the guard read the smaps of %v, want %v", got, want)
	}

	pod.resize(&child, child.anon+64*mib)
	h.tick()
	h.requireKilled(815, 821)
	ended := fmt.Sprintf("ended pid=821 role=tester size=%d reading=%d ", 464*mib, 3500*mib)
	if got := h.log.with(ended); len(got) != 1 {
		t.Fatalf("the ended lines are %q, want one starting %q", h.log.with("ended"), linePrefix+ended)
	}
	if stopped := h.log.with("stopped"); len(stopped) != 0 {
		t.Fatalf("the guard gave the rise up: %q", stopped)
	}
}

// The reading at the mark takes the band's processes as the band read them and reads no stat of
// them: a pid another process took within one interval is improbable, and the kill reads its
// target's start time before it signals it. Pid 710, a held process of 100 MiB that the band's
// last two readings read, so one not new to the stay, reads another start time at the mark, as a
// process that took its pid would; the guard does not take it for a process started since, reads
// no identity, and ends pid 700, the largest held process.
func TestMemoryGuardTakesTheBandsProcessesAsTheBandReadThemAtTheMark(t *testing.T) {
	var identities func() []int
	pod, h := heldSleeper(t, protect("tester", 100), func(h *harness) { identities = slowIdentities(h, 0) })
	// Pid 710 is held too: it starts before the band's last two readings.
	pod.add(fakeProcess{pid: 710, ppid: 100, args: []string{"python3", "idle.py"}, anon: 100 * mib})
	for range 2 {
		pod.setAnon(3300 * mib)
		h.tick()
	}
	pod.restart(710, 99999)
	pod.setAnon(3500 * mib)
	h.tick()
	requireMarkKill(h, 700, 900*mib)
	if got := identities(); len(got) != 0 {
		t.Fatalf("at the mark the guard read the identities of %v, want none", got)
	}
}

// Growth over the window comes before a process new to the stay (INFRA-3531 R1 of spec version
// 31): where a held process grew by the band's reads, the guard ends it on the held reads, with no
// smaps read and no process looked for before the kill, though a process larger than it started as
// the reading reached the mark. Pid 710 grows 40 MiB between the band's two readings beside pid
// 700, a sleeper; pid 820, of 1 GiB, starts at the mark. The line says the process grew, by the
// band's reads.
func TestMemoryGuardEndsAHeldGrowerBeforeAProcessStartedSinceTheBandsLastReading(t *testing.T) {
	pod := newFakePod(t)
	grower := fakeProcess{pid: 710, ppid: 100, args: []string{"python3", "grow.py"}, anon: 300 * mib}
	pod.add(agent(2*gib), grower, fakeProcess{pid: 700, ppid: 100, args: []string{"python3", "pool.py"}, anon: 900 * mib})
	pod.setAnon(3200 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	reads := recordReads(h)
	h.run()
	pod.resize(&grower, 340*mib)
	pod.setAnon(3300 * mib)
	h.tick()
	inTheBand := len(reads())
	pod.add(fakeProcess{pid: 820, ppid: 100, args: []string{"python3", "worker.py"}, anon: gib})
	pod.setAnon(3500 * mib)
	h.tick()
	requireMarkKill(h, 710, 340*mib)
	requireChosenBy(h, 710, "grew", "band")
	if got := readBeforeTheKill(reads()[inTheBand:]); len(got) != 0 {
		t.Fatalf("before the kill the guard read the smaps of %v, want none", got)
	}
}

// After a kill, the next in the order is the one that grew the most since that kill where nothing
// grew over the window and no process is new to the stay (INFRA-3531 R1 of spec version 31): a
// throttled pod's readings come more than the window apart, so the window holds one read of each
// process and shows no growth. A parent holds a block of 1.5 GiB and three children it forked
// sleep, each reporting the block as its own, beside a grower smaller than the block; the band
// reads each of them twice. At the first reading at the mark nothing has grown and none is new,
// and the guard ends the largest on the band's reads: the parent, since each fork runs its program
// and ranks by what it holds over the parent's size (INFRA-3531 R1 of spec version 33). It exits
// and frees nothing, its forks keeping its pages. The next reading comes 400 ms later, the grower
// 64 MiB larger, and the reading has not fallen: over the window nothing grew, but the grower grew
// since the kill, and the guard ends it, not a fork, which no read parent discounts any longer.
// Each line names its rule and where its sizes came from.
func TestMemoryGuardEndsTheMostGrownSinceTheKillNextWhereReadingsComeWiderApartThanTheWindow(t *testing.T) {
	const block = 1536 * mib
	pod := newFakePod(t)
	pod.add(
		agent(gib),
		fakeProcess{pid: 700, ppid: 100, start: 5000, args: []string{"python3", "pool.py"}, anon: block},
		fakeProcess{pid: 701, ppid: 700, start: 5100, args: []string{"python3", "pool.py"}, anon: block},
		fakeProcess{pid: 702, ppid: 700, start: 5200, args: []string{"python3", "pool.py"}, anon: block},
		fakeProcess{pid: 703, ppid: 700, start: 5300, args: []string{"python3", "pool.py"}, anon: block},
	)
	grower := fakeProcess{pid: 710, ppid: 100, start: 5400, args: []string{"python3", "grow.py"}, anon: 1000 * mib}
	pod.add(grower)
	// The agent, the block once and the grower: 3560 MiB, at the mark, after two readings in the
	// band.
	reading := func() uint64 { return gib + block + grower.anon }
	pod.setAnon(3300 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	h.run()
	pod.setAnon(3400 * mib)
	h.tick()
	pod.setAnon(reading())
	h.tick()
	h.requireKilled(700)
	requireChosenBy(h, 700, "largest", "band")

	pod.resize(&grower, grower.anon+64*mib)
	pod.setAnon(reading())
	h.tickAfter(growthWindow)
	h.requireKilled(700, 710)
	requireChosenBy(h, 710, "grew-since-kill", "reading")
	if reads := h.g.sizes[procKey{pid: 710, start: 5400}].window; len(reads) != 1 {
		t.Fatalf("the guard keeps %d reads of the grower in the window, want the one of this reading", len(reads))
	}
	ended := fmt.Sprintf("ended pid=710 role=tester size=%d reading=%d ", 1064*mib, reading())
	if got := h.log.with(ended); len(got) != 1 {
		t.Fatalf("the ended lines are %q, want one starting %q", h.log.with("ended"), linePrefix+ended)
	}
	if stopped := h.log.with("stopped"); len(stopped) != 0 {
		t.Fatalf("the guard gave the rise up while the grower grew: %q", stopped)
	}
}

// After a kill whose process exits at once, a reading that has not fallen below the reading at the
// kill, with nothing the guard may end grown since the kill, ends nothing and gives nothing up:
// the guard decides again at each reading, and only at the reading at which the wait has passed
// does it give the rise up, with reason not fallen (INFRA-3531 R1, spec version 25). Pid 302, the
// largest, is a fork whose end frees nothing. The sizes as of the kill it keeps are those of the
// processes it may end, and none once the rise is given up.
func TestMemoryGuardEndsNothingAfterAnExitWithNoFallAndNothingGrownUntilTheWaitPassesAndThenStops(t *testing.T) {
	pod := newFakePod(t)
	pod.add(
		agent(2*gib),
		fakeProcess{pid: 301, ppid: 100, args: []string{"python3", "idle.py"}, anon: 300 * mib},
		fakeProcess{pid: 302, ppid: 100, args: []string{"python3", "pool.py"}, anon: 900 * mib},
		fakeProcess{pid: 303, ppid: 100, args: []string{"python3", "idle.py"}, anon: 200 * mib},
	)
	pod.setAnon(3600 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	h.run()
	h.requireKilled(302)
	readings := int(Defaults().Wait / Defaults().Interval)
	for i := 1; i < readings; i++ {
		h.tick()
		h.requireKilled(302)
		if stopped := h.log.with("stopped"); len(stopped) != 0 {
			t.Fatalf("at reading %d after the exit, before the wait passed, the guard gave the rise up: %q", i, stopped)
		}
		if len(h.g.atKill) != 2 {
			t.Fatalf("at reading %d after the exit the guard keeps the sizes as of the kill of %d processes, want the 2 it may end", i, len(h.g.atKill))
		}
	}
	h.tick()
	h.requireKilled(302)
	want := fmt.Sprintf("launcher: memory guard: stopped for this rise reason=not fallen reading=%d endable=%d ", 3600*mib, 500*mib)
	if stopped := h.log.with("stopped"); len(stopped) != 1 || !strings.HasPrefix(stopped[0], want) {
		t.Fatalf("at the reading at which the wait passed the stopped lines are %q, want one starting %q", stopped, want)
	}
	if len(h.g.atKill) != 0 {
		t.Fatalf("once the rise is given up the guard keeps the sizes as of the kill of %d processes, want none", len(h.g.atKill))
	}
}

// A process first read after a kill, pid 310, forked after it, has that first read kept as its
// size as of the kill: at that read it has not grown, however large, and it counts as grown once
// its size is growthNoise past that first read, here after two steps of 600 KiB, neither of which
// is growthNoise on its own (INFRA-3531 R1, spec version 25). Pid 302, the largest at the mark,
// exits at its kill and frees nothing.
func TestMemoryGuardCountsAProcessFirstReadAfterAKillAsGrownOncePastItsFirstRead(t *testing.T) {
	pod := newFakePod(t)
	pod.add(
		agent(2*gib),
		fakeProcess{pid: 302, ppid: 100, args: []string{"python3", "pool.py"}, anon: 900 * mib},
		fakeProcess{pid: 303, ppid: 100, args: []string{"python3", "idle.py"}, anon: 200 * mib},
	)
	pod.setAnon(3600 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	h.run()
	h.requireKilled(302)
	fresh := fakeProcess{pid: 310, ppid: 100, args: []string{"python3", "worker.py"}, anon: 400 * mib}
	pod.add(fresh)
	h.tick()
	h.requireKilled(302)
	pod.resize(&fresh, fresh.anon+600*kib)
	h.tick()
	h.requireKilled(302)
	pod.resize(&fresh, fresh.anon+600*kib)
	h.tick()
	h.requireKilled(302, 310)
	if stopped := h.log.with("stopped"); len(stopped) != 0 {
		t.Fatalf("the guard gave the rise up while pid 310 grew: %q", stopped)
	}
}

// A kill on the band's held reads has as each process's size as of it the size the decision read,
// and not a read made after the kill (INFRA-3531 R1: a process's growth since the kill is its size
// at this reading less its size at the reading the kill was sent at). The shape of
// `8g-latepool-q56hm` at 7356e0f6: three growers, pids 800 to 802, step 64 MiB at each reading of
// the band, and at the first reading at the mark, 3500 MiB, the guard ends pid 802, the largest of
// equal growth, on the band's held sizes. The two left step 64 MiB between that reading and the
// guard's read after the kill, and then not again; the next reading, 100 ms later, is 3528 MiB, not
// fallen. At that reading, pid 802 having exited at its kill, each of them has grown 64 MiB since
// the kill, and the guard ends the larger, pid 801. A guard that kept the read after the kill as
// their sizes as of it saw no growth there and waited, as q56hm's did for two readings.
func TestMemoryGuardMeasuresGrowthSinceAKillOnHeldSizesFromTheSizesTheDecisionRead(t *testing.T) {
	pod := newFakePod(t)
	growers := []*fakeProcess{
		{pid: 800, ppid: 100, start: 6000, args: []string{"python3", "grow.py"}, anon: 200 * mib},
		{pid: 801, ppid: 100, start: 6001, args: []string{"python3", "grow.py"}, anon: 210 * mib},
		{pid: 802, ppid: 100, start: 6002, args: []string{"python3", "grow.py"}, anon: 220 * mib},
	}
	pod.add(agent(2 * gib))
	for _, g := range growers {
		pod.add(*g)
	}
	pod.setAnon(3200 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	exit := exitFreeing(pod, 0)
	h.signal.onKill = func(pid int) bool {
		// The growers left step between the reading at the mark and the guard's read after the
		// kill.
		for _, g := range growers {
			if g.pid != pid {
				pod.resize(g, g.anon+64*mib)
			}
		}
		return exit(pid)
	}
	h.run()
	for _, inTheBand := range []uint64{3300, 3400} {
		for _, g := range growers {
			pod.resize(g, g.anon+64*mib)
		}
		pod.setAnon(inTheBand * mib)
		h.tick()
	}
	h.requireKilled()

	pod.setAnon(3500 * mib)
	h.tick()
	h.requireKilled(802)
	requireChosenBy(h, 802, "grew", "band")

	pod.setAnon(3528 * mib)
	h.tick()
	h.requireKilled(802, 801)
	ended := fmt.Sprintf("ended pid=801 role=tester size=%d reading=%d ", 402*mib, 3528*mib)
	if got := h.log.with(ended); len(got) != 1 {
		t.Fatalf("the ended lines are %q, want one starting %q", h.log.with("ended"), linePrefix+ended)
	}
	if stopped := h.log.with("stopped"); len(stopped) != 0 {
		t.Fatalf("the guard gave the rise up: %q", stopped)
	}
}

// A process the reading's table lists but whose smaps the reading could not read keeps its sizes
// as of the kill and as of the stay's first kill (dropEnded, INFRA-3531 R1): only a process the
// table no longer lists by its pid and start time has them dropped. Readings come 400 ms apart,
// wider than the window, so no read in the window shows growth. At the first reading at the mark
// the guard ends pid 300, of 900 MiB, the largest, which lingers. Pid 301, python3 grow.py of 300
// MiB, grows 64 MiB while the next reading cannot read its smaps, and reads 364 MiB at the two
// after, while the guard waits for pid 300; pid 302, python3 idle.py of 600 MiB, never grows. Pid
// 300 then exits, freeing nothing, and at the reading after, not fallen, pid 301 has grown 64 MiB
// since the kill: the guard goes on, and ends it by its growth since the stay's first kill, before
// the larger pid 302. A guard that dropped its sizes at the reading that did not read it took 364
// MiB, read after its step, as its size as of the kill, saw nothing grown and waited.
func TestMemoryGuardMeasuresGrowthSinceAKillAcrossAReadingThatCouldNotReadTheProcess(t *testing.T) {
	pod := newFakePod(t)
	grower := fakeProcess{pid: 301, ppid: 100, start: 3010, args: []string{"python3", "grow.py"}, anon: 300 * mib}
	pod.add(agent(2*gib), grower,
		fakeProcess{pid: 300, ppid: 100, start: 3000, args: []string{"python3", "big.py"}, anon: 900 * mib},
		fakeProcess{pid: 302, ppid: 100, start: 3020, args: []string{"python3", "idle.py"}, anon: 600 * mib})
	pod.setAnon(3600 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = func(int) bool { return false }
	h.run()
	h.requireKilled(300)

	const apart = 400*time.Millisecond - 100*time.Millisecond
	grower.unreadableSmaps = true
	pod.resize(&grower, 364*mib)
	h.tickAfter(apart)
	grower.unreadableSmaps = false
	pod.add(grower)
	h.tickAfter(apart)
	h.tickAfter(apart)
	h.requireKilled(300)

	h.signal.exit(300)
	pod.remove(300)
	h.tickAfter(apart)
	h.requireKilled(300, 301)
	requireChosenBy(h, 301, "grew-since-kill", "reading")
	if stopped := h.log.with("stopped"); len(stopped) != 0 {
		t.Fatalf("the guard gave the rise up while pid 301 grew: %q", stopped)
	}
}

// At the reading at the mark of a rise after a dip, a held process whose smaps the reads again
// cannot read is left out of that decision and keeps its size as of the stay's first kill, since
// the band's table still lists it (dropEnded, INFRA-3531 R1). Readings come 400 ms apart. At the
// first reading at the mark the guard ends pid 300, of 900 MiB, the largest, which exits; two
// readings follow in the band, below the mark, and pid 301, python3 grow.py of 300 MiB, grows 64
// MiB between them. At the next reading at the mark its smaps cannot be read: the guard ends the
// largest held process, pid 302, and pid 301's size as of the stay's first kill is still 300 MiB.
func TestMemoryGuardKeepsTheSizeAsOfTheStaysFirstKillOfAHeldProcessItCannotReadAgainAtTheMark(t *testing.T) {
	pod := newFakePod(t)
	grower := fakeProcess{pid: 301, ppid: 100, start: 3010, args: []string{"python3", "grow.py"}, anon: 300 * mib}
	pod.add(agent(2*gib), grower,
		fakeProcess{pid: 300, ppid: 100, start: 3000, args: []string{"python3", "big.py"}, anon: 900 * mib},
		fakeProcess{pid: 302, ppid: 100, start: 3020, args: []string{"python3", "idle.py"}, anon: 700 * mib},
		fakeProcess{pid: 303, ppid: 100, start: 3030, args: []string{"python3", "idle.py"}, anon: 500 * mib})
	pod.setAnon(3600 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	h.run()
	h.requireKilled(300)

	const apart = 400*time.Millisecond - 100*time.Millisecond
	pod.setAnon(3400 * mib)
	h.tickAfter(apart)
	pod.resize(&grower, 364*mib)
	h.tickAfter(apart)
	grower.unreadableSmaps = true
	pod.add(grower)
	pod.setAnon(3600 * mib)
	h.tickAfter(apart)
	h.requireKilled(300, 302)
	key := procKey{pid: 301, start: 3010}
	if got, kept := h.g.atFirstKill[key]; !kept || got.size != 300*mib {
		t.Fatalf("pid 301's size as of the stay's first kill is %d (kept %t), want %d", got.size, kept, 300*mib)
	}
}

// A band reading that cannot read a process its table still lists leaves its stay in the band as
// it was (keepStays, INFRA-3531 R1: "grew in the band" is by two of its reads in the band). Band
// readings come 200 ms apart. Pid 310, python3 slow.py, reads 300 MiB at the band's first reading,
// cannot be read at the second, and reads 302 MiB at the third, 2 MiB above its least, as pid 320,
// python3 new.py of 500 MiB, starts; pid 330 sleeps at 600 MiB. At the reading at the mark, where
// each smaps read takes 60 ms, pid 310 has stepped 64 MiB: the guard reads it first, as the band's
// grower, before pid 320, the larger and newer process new to the stay, sees its step and ends it.
// A guard that dropped its stay at the reading that could not read it read pid 320 first, spent
// the half interval on it, and ended it.
func TestMemoryGuardReadsAgainFirstAtTheMarkABandGrowerOneBandReadingCouldNotRead(t *testing.T) {
	pod := newFakePod(t)
	slow := fakeProcess{pid: 310, ppid: 100, start: 3010, args: []string{"python3", "slow.py"}, anon: 300 * mib}
	pod.add(agent(2*gib), slow, fakeProcess{pid: 330, ppid: 100, start: 3030, args: []string{"python3", "idle.py"}, anon: 600 * mib})
	pod.setAnon(3200 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	reads := recordReads(h)
	_, perRead := slowMark(h)
	h.run()
	const apart = 200*time.Millisecond - 100*time.Millisecond

	slow.unreadableSmaps = true
	pod.resize(&slow, 301*mib)
	pod.setAnon(3300 * mib)
	h.tickAfter(apart)
	slow.unreadableSmaps = false
	pod.resize(&slow, 302*mib)
	pod.add(fakeProcess{pid: 320, ppid: 100, start: 3040, args: []string{"python3", "new.py"}, anon: 500 * mib})
	pod.setAnon(3400 * mib)
	h.tickAfter(apart)
	h.requireKilled()
	inTheBand := len(reads())

	pod.resize(&slow, 366*mib)
	pod.setAnon(3500 * mib)
	perRead.Store(int64(60 * time.Millisecond))
	h.tickAfter(apart)
	if got, want := readOrderBeforeTheKill(reads()[inTheBand:]), []int{310}; !slices.Equal(got, want) {
		t.Fatalf("before the kill the guard read the smaps of %v in that order, want %v", got, want)
	}
	requireMarkKill(h, 310, 366*mib)
	requireChosenBy(h, 310, "grew", "reread")
}

// A reading that cannot read a process its table still lists keeps its reads within the window,
// so its growth over the window counts once it is read again within growthWindow of them, and
// restarts its count of readings, so it is new to the stay again (keepSizes, INFRA-3531 R1).
// Readings come 100 ms apart. At the first reading, at the mark, the guard ends pid 300, of 900
// MiB, the largest, which exits and frees nothing. At the next reading pid 301, python3 grow.py of
// 300 MiB, cannot be read, and pid 303, python3 new.py of 700 MiB, starts. At the reading after,
// not fallen, pid 301 reads 364 MiB, 64 MiB above its read 200 ms before: it ranks by its growth
// over the window ahead of pid 303, the larger process new to the stay, and ends. A guard that
// dropped its reads at the reading that could not read it saw no growth over the window and ended
// pid 303.
func TestMemoryGuardRanksByItsGrowthOverTheWindowAGrowerOneReadingCouldNotRead(t *testing.T) {
	pod := newFakePod(t)
	grower := fakeProcess{pid: 301, ppid: 100, start: 3010, args: []string{"python3", "grow.py"}, anon: 300 * mib}
	pod.add(agent(2*gib), grower,
		fakeProcess{pid: 300, ppid: 100, start: 3000, args: []string{"python3", "big.py"}, anon: 900 * mib},
		fakeProcess{pid: 302, ppid: 100, start: 3020, args: []string{"python3", "idle.py"}, anon: 600 * mib})
	pod.setAnon(3600 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	h.run()
	h.requireKilled(300)

	grower.unreadableSmaps = true
	pod.add(grower, fakeProcess{pid: 303, ppid: 100, start: 3030, args: []string{"python3", "new.py"}, anon: 700 * mib})
	h.tick()
	h.requireKilled(300)
	grower.unreadableSmaps = false
	pod.resize(&grower, 364*mib)
	h.tick()
	h.requireKilled(300, 301)
	requireChosenBy(h, 301, "grew", "reading")
	r := h.g.sizes[procKey{pid: 301, start: 3010}]
	if len(r.window) != 2 || r.window[0].size != 300*mib || r.readings != 1 {
		t.Fatalf("pid 301's reads are %+v, want its read before the reading that could not read it, its read since, and one reading of the stay in a row", r)
	}
}

// A killed process that has not exited when the wait passes is waited on no longer. At the reading
// at which the wait has passed, the reading not fallen, the guard ends the next in the order where
// a process it may end has grown since the kill, and otherwise gives the rise up with reason not
// fallen (INFRA-3531 R1, spec version 25). Pid 302, which grew over the band's readings before the
// mark, is killed first and stays. Pid 301 grows 20 MiB at the first reading after the kill and no
// more: the guard ends nothing while it waits for pid 302's exit, and when the wait has passed that
// step is far older than the window, so it counts only as growth since the kill, and pid 301 is
// ended. Pid 302, which has not exited, is none of what the guard may end, though its stopped line
// still counts it in endable, since it still holds its memory.
func TestMemoryGuardEndsAProcessGrownSinceTheKillOrStopsAtAWaitThatPassesBeforeTheExit(t *testing.T) {
	for _, tc := range []struct {
		name  string
		grows bool
		want  []int
	}{
		{"one grown since the kill", true, []int{302, 301}},
		{"none grown since the kill", false, []int{302}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			fast := fakeProcess{pid: 302, ppid: 100, args: []string{"python3", "fast.py"}, anon: 300 * mib}
			grower := fakeProcess{pid: 301, ppid: 100, args: []string{"python3", "grow.py"}, anon: 600 * mib}
			pod.add(agent(2*gib), fast, grower)
			pod.setAnon(3300 * mib)
			h := newHarness(t, pod, protect("tester", 100))
			// Pid 302's exit never comes.
			h.signal.onKill = func(int) bool { return false }
			h.run()
			pod.resize(&fast, fast.anon+40*mib)
			pod.setAnon(3400 * mib)
			h.tick()
			pod.setAnon(3600 * mib)
			h.tick()
			h.requireKilled(302)
			readings := int(Defaults().Wait / Defaults().Interval)
			for i := 1; i < readings; i++ {
				if i == 1 && tc.grows {
					pod.resize(&grower, grower.anon+20*mib)
				}
				h.tick()
				h.requireKilled(302)
			}
			h.tick()
			h.requireKilled(tc.want...)
			stopped := h.log.with("stopped")
			if tc.grows {
				if len(stopped) != 0 {
					t.Fatalf("the guard gave the rise up though pid 301 grew since the kill: %q", stopped)
				}
				return
			}
			want := fmt.Sprintf("launcher: memory guard: stopped for this rise reason=not fallen reading=%d endable=%d ", 3600*mib, 940*mib)
			if len(stopped) != 1 || !strings.HasPrefix(stopped[0], want) {
				t.Fatalf("the stopped lines are %q, want one starting %q", stopped, want)
			}
		})
	}
}

// A process the guard has killed is never ended or reported again while it has not exited, even
// where it is the largest and still first in the order when the wait passes: pid 302, a fork of
// 900 MiB whose end frees nothing, never exits. While it lingers it is left out of what the guard
// may end, of their sum against the floor and of the growth since the kill. Where pid 301 has
// grown since the kill and pids 301 and 303 hold the floor, the guard ends pid 301 at the reading
// at which the wait has passed. Where only pid 302 itself has grown, or pid 301 has but what the
// guard may still end, without pid 303, is under the floor, it gives the rise up with reason not
// fallen, and its stopped line counts pid 302, which still holds its memory, in endable and not in
// what it protects.
func TestMemoryGuardNeverEndsAKilledProcessAgainWhileItHasNotExited(t *testing.T) {
	for _, tc := range []struct {
		name string
		// grower is the pid that grows 20 MiB at the first reading after the kill, and idle
		// whether pid 303 is there.
		grower int
		idle   bool
		want   []int
		// endable is what the stopped line counts in endable, pid 302 among them, 0 where the
		// guard does not stop.
		endable uint64
	}{
		{"another grown since the kill", 301, true, []int{302, 301}, 0},
		{"only the killed process grown", 302, true, []int{302}, 920*mib + 500*mib},
		{"another grown, under the floor without the killed process", 301, false, []int{302}, 900*mib + 320*mib},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			procs := map[int]*fakeProcess{
				301: {pid: 301, ppid: 100, args: []string{"python3", "grow.py"}, anon: 300 * mib},
				302: {pid: 302, ppid: 100, args: []string{"python3", "pool.py"}, anon: 900 * mib},
			}
			if tc.idle {
				procs[303] = &fakeProcess{pid: 303, ppid: 100, args: []string{"python3", "idle.py"}, anon: 200 * mib}
			}
			pod.add(agent(2 * gib))
			for _, fp := range procs {
				pod.add(*fp)
			}
			pod.setAnon(3600 * mib)
			h := newHarness(t, pod, protect("tester", 100))
			// Pid 302's exit never comes.
			h.signal.onKill = func(int) bool { return false }
			h.run()
			h.requireKilled(302)
			readings := int(Defaults().Wait / Defaults().Interval)
			for i := 1; i < readings; i++ {
				if i == 1 {
					pod.resize(procs[tc.grower], procs[tc.grower].anon+20*mib)
				}
				h.tick()
				h.requireKilled(302)
			}
			h.tick()
			h.requireKilled(tc.want...)
			if tried := h.signal.attempts(); !slices.Equal(tried, tc.want) {
				t.Fatalf("the guard tried to kill %v, want %v, each once", tried, tc.want)
			}
			stopped := h.log.with("stopped")
			if tc.endable == 0 {
				if len(stopped) != 0 {
					t.Fatalf("the guard gave the rise up though pid 301 grew since the kill: %q", stopped)
				}
				return
			}
			want := fmt.Sprintf("launcher: memory guard: stopped for this rise reason=not fallen reading=%d endable=%d protected=%d unread=0 ",
				3600*mib, tc.endable, 2*gib)
			if len(stopped) != 1 || !strings.HasPrefix(stopped[0], want) {
				t.Fatalf("the stopped lines are %q, want one starting %q", stopped, want)
			}
		})
	}
}

// Growth since a kill under growthNoise, 1 MiB, is none: after the kill of pid 302, which exits
// and frees nothing, pid 301 grows 1020 KiB, and the guard ends nothing and, once the wait has
// passed, gives the rise up with reason not fallen; 1 MiB larger, pid 301 is ended at once.
func TestMemoryGuardCountsGrowthSinceAKillUnderOneMebibyteAsNone(t *testing.T) {
	for _, tc := range []struct {
		name   string
		growth uint64
		want   []int
	}{
		{"1020 KiB", 1020 * kib, []int{302}},
		{"1 MiB", mib, []int{302, 301}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			grower := fakeProcess{pid: 301, ppid: 100, args: []string{"python3", "grow.py"}, anon: 300 * mib}
			pod.add(
				agent(2*gib),
				grower,
				fakeProcess{pid: 302, ppid: 100, args: []string{"python3", "pool.py"}, anon: 900 * mib},
				fakeProcess{pid: 303, ppid: 100, args: []string{"python3", "idle.py"}, anon: 200 * mib},
			)
			pod.setAnon(3600 * mib)
			h := newHarness(t, pod, protect("tester", 100))
			h.signal.onKill = exitFreeing(pod, 0)
			h.run()
			h.requireKilled(302)
			pod.resize(&grower, grower.anon+tc.growth)
			h.tick()
			h.requireKilled(tc.want...)
			if stopped := h.log.with("stopped"); len(stopped) != 0 {
				t.Fatalf("the guard gave the rise up before the wait passed: %q", stopped)
			}
			if len(tc.want) == 2 {
				return
			}
			h.tickAfter(Defaults().Wait)
			h.requireKilled(tc.want...)
			want := fmt.Sprintf("launcher: memory guard: stopped for this rise reason=not fallen reading=%d endable=%d ",
				3600*mib, 500*mib+tc.growth)
			if stopped := h.log.with("stopped"); len(stopped) != 1 || !strings.HasPrefix(stopped[0], want) {
				t.Fatalf("the stopped lines are %q, want one starting %q", stopped, want)
			}
		})
	}
}

// A rise that is a protected process's own still costs at most one kernel at the controller pod's
// settings, though the guard decides at each reading once the killed kernel has exited: Oh My Pi
// grows at every reading, the reading never falls, and neither kernel grows, so at none of the
// readings of the controller's wait of 1 second does the guard end the other kernel or give up,
// and at the reading at which the wait has passed it gives the rise up with reason not fallen and
// ends nothing more, however far Oh My Pi grows.
func TestMemoryGuardEndsOneKernelForAProtectedRiseThoughItDecidesAtEachReadingAfterTheExit(t *testing.T) {
	pod := newFakePod(t)
	omp := agent(2000 * mib)
	pod.add(
		omp,
		fakeProcess{pid: 200, ppid: 100, args: []string{"python3", "-m", "kernel"}, anon: 600 * mib},
		fakeProcess{pid: 201, ppid: 100, args: []string{"bun", "eval.js"}, anon: 500 * mib},
	)
	pod.setAnon(3100 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	settings := ControllerDefaults()
	h.g.Apply("tester", &shimwire.LauncherMemoryGuard{
		ActPercent: settings.ActPercent, FloorPercent: settings.FloorPercent,
		WaitSeconds: int(settings.Wait / time.Second), IntervalMilliseconds: int(settings.Interval / time.Millisecond),
	}, false)
	h.signal.onKill = exitFreeing(pod, 0)
	h.run()
	grow := func(by uint64) {
		t.Helper()
		pod.resize(&omp, omp.anon+by)
		pod.setAnon(pod.anon + by)
	}
	for range 4 {
		grow(100 * mib)
		h.tick()
	}
	h.requireKilled(200)
	readings := int(settings.Wait / settings.Interval)
	for i := 1; i < readings; i++ {
		grow(40 * mib)
		h.tick()
		h.requireKilled(200)
		if stopped := h.log.with("stopped"); len(stopped) != 0 {
			t.Fatalf("at reading %d after the kernel's exit, before the wait passed, the guard gave the rise up: %q", i, stopped)
		}
	}
	grow(40 * mib)
	h.tick()
	want := fmt.Sprintf("launcher: memory guard: stopped for this rise reason=not fallen reading=%d endable=%d ", 3900*mib, 500*mib)
	for range 3 {
		grow(10 * mib)
		h.tick()
	}
	h.requireKilled(200)
	if stopped := h.log.with("stopped"); len(stopped) != 1 || !strings.HasPrefix(stopped[0], want) {
		t.Fatalf("the stopped lines are %q, want one starting %q", stopped, want)
	}
}

// The sizes as of a kill keep their storage from one reading to the next: measuring the growth
// since the kill of processes it has read since the kill allocates nothing, and keeps one size for
// each of them. Each process is read at a reading before the kill's (keepSize at testStart, the
// wait's at being zero), so keepKillSizes keeps that read as its size as of the kill.
func TestMemoryGuardMeasuresGrowthSinceAKillAllocatingNothingForAProcessReadBefore(t *testing.T) {
	h := newHarness(t, newFakePod(t), nil)
	cs := make([]candidate, 50)
	table := &Table{byPID: make(map[int]*Process, len(cs))}
	for i := range cs {
		cs[i] = candidate{Process: &Process{PID: 1000 + i, StartTime: uint64(i)}, size: uint64(i) * mib}
		table.byPID[cs[i].PID] = cs[i].Process
		h.g.keepSize(testStart, &cs[i])
	}
	h.g.keepKillSizes()
	if len(h.g.atKill) != len(cs) {
		t.Fatalf("the guard keeps the sizes as of the kill of %d processes, want %d", len(h.g.atKill), len(cs))
	}
	allocs := testing.AllocsPerRun(100, func() {
		if h.g.grownSinceKill(cs, table) {
			t.Fatal("a process whose size has not changed since the kill counts as grown")
		}
	})
	if allocs != 0 {
		t.Fatalf("a reading's measure of growth since the kill allocates %v times, want none", allocs)
	}
}

// At an interval above the window, 500 ms, no read has an earlier one within 300 ms of it: no
// process counts as grown, and the guard ends the largest first, though pid 300 grew 50 MiB at
// each reading.
func TestMemoryGuardEndsTheLargestFirstAtAnIntervalAboveTheWindow(t *testing.T) {
	pod := newFakePod(t)
	grower := fakeProcess{pid: 300, ppid: 100, args: []string{"python3", "grow.py"}, anon: 400 * mib}
	pod.add(agent(2*gib), grower, fakeProcess{pid: 301, ppid: 100, args: []string{"python3", "idle.py"}, anon: 800 * mib})
	pod.setAnon(3100 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.g.Apply("tester", &shimwire.LauncherMemoryGuard{ActPercent: 85, FloorPercent: 10, WaitSeconds: 5, IntervalMilliseconds: 500}, false)
	h.run()
	if h.pending.d != 500*time.Millisecond {
		t.Fatalf("the guard waits %v between readings, want 500ms", h.pending.d)
	}
	for _, reading := range []uint64{3300, 3500} {
		pod.resize(&grower, grower.anon+50*mib)
		pod.setAnon(reading * mib)
		h.tick()
	}
	h.requireKilled(301)
}

// underTheFloor is a pod at 3500 MiB, above the mark, whose processes the guard may end hold 400
// MiB between them, under the floor: each crossing of the mark is a stop with nothing to end. Its
// agent, pid 100, is the one protected process.
func underTheFloor(t *testing.T) *fakePod {
	t.Helper()
	pod := newFakePod(t)
	pod.add(agent(3 * gib))
	for i := range 10 {
		pod.add(fakeProcess{pid: 500 + i, ppid: 100, args: []string{"sleep", "600"}, anon: 40 * mib})
	}
	pod.setAnon(3500 * mib)
	return pod
}

// A stop that repeats writes its line at most once a minute by the guard's clock. The reading
// crosses the mark up and down within the minute with nothing to end: the first stop writes its
// line and each later one is left out, and the first stop after the minute writes the line again,
// counting the stops left out. Only a written line reads the smaps of the processes the guard may
// not end; every crossing reads the smaps of those it may end twice, at the reading of 3400 MiB in
// the band below the mark (3072 to 3481.6 MiB), which ends the stopped phase, and at the reading
// at the mark, which decides whether it acts: the sizes the band held are under the floor, so that
// reading assesses its own (decide).
func TestMemoryGuardWritesARepeatingStopsLineAtMostOnceAMinute(t *testing.T) {
	h := newHarness(t, underTheFloor(t), protect("tester", 100))
	var mu sync.Mutex
	reads := map[int]int{}
	h.g.smapsRead = func(pid int) {
		mu.Lock()
		defer mu.Unlock()
		reads[pid]++
	}
	readsOf := func(pid int) int {
		mu.Lock()
		defer mu.Unlock()
		return reads[pid]
	}
	stopped := func(leftOut int) string {
		return fmt.Sprintf("launcher: memory guard: stopped for this rise reason=nothing to end reading=%d endable=%d protected=%d unread=0 unheld=%d limit=%d left_out=%d unread_processes=none",
			3500*mib, 400*mib, 3*gib, 28*mib, podLimit, leftOut)
	}
	h.run()
	if got := h.log.with("stopped"); !slices.Equal(got, []string{stopped(0)}) {
		t.Fatalf("the stopped lines are %q, want %q", got, stopped(0))
	}
	if agent, endable := readsOf(100), readsOf(500); agent != 1 || endable != 1 {
		t.Fatalf("the first stop read the agent's smaps %d times and an endable process's %d, want once each", agent, endable)
	}

	const crossings = 4
	for i := range crossings {
		h.pod.setAnon(3400 * mib)
		h.tick()
		h.pod.setAnon(3500 * mib)
		h.tick()
		if got := h.log.with("stopped"); len(got) != 1 {
			t.Fatalf("after crossing %d within the minute the stopped lines are %q, want the first alone", i+1, got)
		}
		if agent, endable := readsOf(100), readsOf(500); agent != 1 || endable != 1+2*(i+1) {
			t.Fatalf("after crossing %d the agent's smaps were read %d times and an endable process's %d, want 1 and %d",
				i+1, agent, endable, 1+2*(i+1))
		}
	}
	if spent := h.clock.Now().Sub(testStart); spent >= stoppedEvery {
		t.Fatalf("the crossings took %s, not within the minute", spent)
	}

	h.pod.setAnon(3400 * mib)
	h.tick()
	h.pod.setAnon(3500 * mib)
	h.tickAfter(stoppedEvery)
	if got, want := h.log.with("stopped"), []string{stopped(0), stopped(crossings)}; !slices.Equal(got, want) {
		t.Fatalf("after the minute the stopped lines are\n%q\nwant\n%q", got, want)
	}
	if agent, endable := readsOf(100), readsOf(500); agent != 2 || endable != 1+2*(crossings+1) {
		t.Fatalf("after the minute the agent's smaps were read %d times and an endable process's %d, want 2 and %d",
			agent, endable, 1+2*(crossings+1))
	}
	h.requireKilled()
}

// A stop left out of the log changes nothing the guard does: within the minute of a written
// stopped line, after a stop it left out, a crossing at which the processes it may end hold the
// floor ends the largest of them at once.
func TestMemoryGuardEndsAtOnceOnACrossingWithinTheMinuteOfAStoppedLine(t *testing.T) {
	pod := underTheFloor(t)
	h := newHarness(t, pod, protect("tester", 100)).run()
	pod.setAnon(3400 * mib)
	h.tick()
	pod.setAnon(3500 * mib)
	h.tick()
	if got := h.log.with("stopped"); len(got) != 1 {
		t.Fatalf("the stopped lines are %q, want the first alone", got)
	}

	// Something the guard may end grows below the mark, and the next crossing ends it.
	pod.setAnon(3400 * mib)
	pod.add(fakeProcess{pid: 520, ppid: 100, args: []string{"python3", "grow.py"}, anon: 500 * mib})
	h.tick()
	h.requireKilled()
	pod.setAnon(4000 * mib)
	h.tick()
	h.requireKilled(520)
	if spent := h.clock.Now().Sub(testStart); spent >= stoppedEvery {
		t.Fatalf("the crossings took %s, not within the minute", spent)
	}
	if got := h.log.with("stopped"); len(got) != 1 {
		t.Fatalf("the stopped lines are %q, want the first alone", got)
	}
}

func TestMemoryGuardDoesNotKillAPidWhoseStartTimeChanged(t *testing.T) {
	pod := newFakePod(t)
	pod.add(agent(2600*mib), fakeProcess{pid: 800, ppid: 100, start: 7000, args: []string{"python3", "grow.py"}, anon: gib})
	pod.setAnon(3700 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onOpen = func(pid int) { pod.restart(pid, 9999) }
	h.run()
	h.requireKilled()
	if lines := h.log.with("ended"); len(lines) != 0 {
		t.Fatalf("the guard logged a kill it did not send: %q", lines)
	}
	if held := h.signal.held(); held != 0 {
		t.Fatalf("the guard still holds %d processes after giving the kill up", held)
	}
}

// A process can exit between the scan's read of its stat and the kill, and until its parent reaps
// it, it keeps its stat and its start time: Open holds it, the start time reads unchanged, and the
// kill answers no error. In a gVisor pod on 2026-11-14, pidfd_send_signal to a child that had
// exited and that its parent had not reaped answered no error, and the child's pidfd read readable
// about 1 ms after its exit. A guard that sent the kill would tell the role it had ended with
// SIGKILL a process that ended on its own. The guard asks the handle first: it sends no kill, logs
// no ended line, reports nothing and takes no sequence, and the next reading, whose scan leaves
// the zombie out, ends the next largest as the first kill it reports.
func TestMemoryGuardDoesNotKillOrReportAProcessThatExitedBeforeTheKill(t *testing.T) {
	pod := newFakePod(t)
	grow := fakeProcess{pid: 810, ppid: 100, start: 7000, args: []string{"python3", "grow.py"}, anon: gib}
	load := fakeProcess{pid: 811, ppid: 100, start: 7100, args: []string{"python3", "load.py"}, anon: 600 * mib}
	pod.add(agent(2600*mib), grow, load)
	pod.setAnon(3700 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	// Pid 810 exits once the scan has read it: at its Open its stat reads a zombie's, with the
	// same start time, and its handle reads exited.
	h.signal.exit(810)
	h.signal.onOpen = func(pid int) {
		if pid == 810 {
			zombie := grow
			zombie.zombie = true
			pod.add(zombie)
		}
	}
	h.run()
	if tried := h.signal.attempts(); len(tried) != 0 {
		t.Fatalf("the guard tried to kill %v, a process that had exited; the log:\n%s", tried, strings.Join(h.log.all(), "\n"))
	}
	h.requireKilled()
	if lines := h.log.with("ended"); len(lines) != 0 {
		t.Fatalf("the guard logged a kill it did not send: %q", lines)
	}
	if held := h.signal.held(); held != 0 {
		t.Fatalf("the guard still holds %d processes after giving the kill up", held)
	}

	// Pid 810's memory went with its exit, and pid 811 grows the pod back to the mark.
	load.anon = 1100 * mib
	pod.add(load)
	pod.setAnon(3700 * mib)
	h.tick()
	h.requireKilled(811)
	if lines := h.log.with("ended"); len(lines) != 1 {
		t.Fatalf("the ended lines are %q, want pid 811's alone", lines)
	}
}

func TestMemoryGuardParsesAStatWhoseNameHoldsSpacesAndAParenthesis(t *testing.T) {
	for _, tc := range []struct{ name string }{{"omp daemon brok"}, {"x) S 1 2 3 4 (y"}, {"a)"}} {
		p, err := parseStat([]byte(statLine(42, tc.name, 7, 4242, 0)))
		if err != nil {
			t.Fatalf("parseStat of the name %q: %v", tc.name, err)
		}
		if p.Name != tc.name || p.PPID != 7 || p.StartTime != 4242 {
			t.Fatalf("parseStat of the name %q = %+v, want the name whole, parent 7 and start 4242", tc.name, *p)
		}
	}
	// And through the scan, where the classifier reads it.
	pod := newFakePod(t)
	pod.add(fakeProcess{pid: 900, ppid: 7, start: 4242, name: "x) S 1 2 3 4 (y", exe: "/usr/bin/x", args: []string{"x"}})
	table, err := Scan(pod.proc)
	if err != nil {
		t.Fatal(err)
	}
	p, ok := table.Get(900)
	if !ok || p.Name != "x) S 1 2 3 4 (y" || p.PPID != 7 || p.StartTime != 4242 || p.Exe != "/usr/bin/x" ||
		p.PIDNamespace != "pid:[4026531836]" || !slices.Equal(p.Args, []string{"x"}) {
		t.Fatalf("the scan read %+v", p)
	}
	if kids := table.Children(7); len(kids) != 1 || kids[0].PID != 900 {
		t.Fatalf("the children of 7 are %v", kids)
	}
}

func TestMemoryGuardTurnsOffWithOneLineWhenItCannotRead(t *testing.T) {
	for _, tc := range []struct {
		name  string
		spoil func(pod *fakePod)
		want  string
	}{
		{"no AnonPages", func(pod *fakePod) {
			pod.writeInPlace(filepath.Join(pod.proc, "meminfo"), "MemTotal: 20971520 kB\nShmem: 32 kB\n")
		}, "off reason=no AnonPages line in %s/meminfo"},
		{"no limit", func(pod *fakePod) {
			if err := os.Remove(filepath.Join(pod.cgroup, "memory.limit_in_bytes")); err != nil {
				t.Fatal(err)
			}
		}, "off reason=no readable limit in %s/memory.limit_in_bytes: open "},
		{"a limit of no limit", func(pod *fakePod) {
			pod.setLimit("9223372036854771712")
		}, "off reason=the limit 9223372036854771712 in %s/memory.limit_in_bytes is no limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			pod.add(fakeProcess{pid: 200, ppid: 1, args: []string{"python3", "grow.py"}, anon: 3 * gib})
			pod.setAnon(3900 * mib)
			tc.spoil(pod)
			h := newHarness(t, pod, nil)
			h.start()
			testwait.Eventually(t, "the off line", func() bool { return len(h.log.all()) > 0 })
			h.stop()
			dir := pod.proc
			if tc.name != "no AnonPages" {
				dir = pod.cgroup
			}
			lines := h.log.all()
			if len(lines) != 1 || !strings.HasPrefix(lines[0], linePrefix+fmt.Sprintf(tc.want, dir)) {
				t.Fatalf("the log is %q, want one line starting %q", lines, linePrefix+fmt.Sprintf(tc.want, dir))
			}
			if len(h.clock.waits) != 0 {
				t.Fatalf("the guard waited for another reading after it turned off")
			}
			h.requireKilled()
		})
	}
}

// A panic in the guard's scan for the largest process, which runs on a goroutine of its own and
// would end the launcher with it, turns the guard off for good at its next reading, on its loop
// and before it decides on that reading: one off line names the panic and where it was raised,
// the guard ends nothing though that reading is at the mark, asks for no next reading, and Run
// returns at its context's end alone. The guard's first reading starts the scan.
func TestMemoryGuardTurnsOffAtTheReadingAfterItsScanPanicked(t *testing.T) {
	pod := newFakePod(t)
	pod.add(fakeProcess{pid: 200, ppid: 1, args: []string{"python3", "grow.py"}, anon: 3000 * mib})
	pod.setAnon(1000 * mib)
	h := newHarness(t, pod, nil)
	h.g.scanSmapsRead = func(int) { panic("a test's scan panics") }
	h.run()
	pod.setAnon(3600 * mib)
	w := h.pending
	w.fire <- h.clock.advance(w.d)
	if !testwait.Holds(testwait.Bounded(t, time.Minute, time.Second), time.Millisecond, func() bool { return len(h.log.with("off ")) > 0 }) {
		t.Fatalf("the guard wrote no off line after its scan panicked; the log:\n%s", strings.Join(h.log.all(), "\n"))
	}
	want := "launcher: memory guard: off reason=panic in the scan for the largest process: a test's scan panics at "
	if off := h.log.with("off "); len(off) != 1 || !strings.HasPrefix(off[0], want) || !strings.Contains(off[0], "memoryguard_test.go:") {
		t.Fatalf("the guard's off lines are %q, want one starting %q that names this test's file", off, want)
	}
	h.stop()
	if len(h.clock.waits) != 0 {
		t.Fatalf("the guard waited for another reading after its scan panicked")
	}
	h.requireKilled()
}

// A scan for the largest process that panics keeps its panic until the loop takes it (INFRA-3531
// R1): no scan replaces it, and the next reading turns the guard off for good with the panic as its
// reason, as docs/kubernetes/the-memory-guard-in-an-issue-pod.md says a panic in the scan does. The first reading, at 1000 MiB,
// starts a scan that the test holds at its first smaps read. The next, at 1200 MiB, a new high of
// the hour, comes 5 seconds later, so it reads the counter after it has taken the finished scans
// and before it starts the next: there the held scan panics and finishes, and the hour's start
// that follows finds the slot busy, since a scan that ended keeps it until the loop has taken it
// (takeScan), and starts no second scan to finish before the reading after.
func TestMemoryGuardKeepsAScanPanicUntilTheLoopTakesIt(t *testing.T) {
	pod := newFakePod(t)
	pod.add(fakeProcess{pid: 200, ppid: 1, args: []string{"python3", "grow.py"}, anon: 3000 * mib})
	pod.setAnon(1000 * mib)
	h := newHarness(t, pod, nil)
	held, release := make(chan struct{}), make(chan struct{})
	releaseScan := sync.OnceFunc(func() { close(release) })
	var scanReads atomic.Int32
	h.g.scanSmapsRead = func(int) {
		if scanReads.Add(1) == 1 {
			close(held)
			<-release
			panic("a test's scan panics")
		}
	}
	// The loop alone reads and writes counterReads.
	counterReads := 0
	h.g.counterRead = func() {
		if counterReads++; counterReads == 2 {
			releaseScan()
			h.g.scans.Wait()
		}
	}
	h.start()
	// A test that fails before the second reading still lets the held scan end, so Run returns.
	t.Cleanup(releaseScan)
	next := func() fakeWait {
		t.Helper()
		select {
		case w := <-h.clock.waits:
			return w
		case <-time.After(testwait.Bounded(t, time.Minute, time.Second)):
			t.Fatalf("the guard never waited for its next reading; the log:\n%s", strings.Join(h.log.all(), "\n"))
		}
		return fakeWait{}
	}
	first := next()
	select {
	case <-held:
	case <-time.After(testwait.Bounded(t, time.Minute, time.Second)):
		t.Fatalf("the first reading's scan read no smaps; the log:\n%s", strings.Join(h.log.all(), "\n"))
	}
	pod.setAnon(1200 * mib)
	first.fire <- h.clock.advance(first.d + counterEvery)
	second := next()
	h.g.scans.Wait()
	if n := scanReads.Load(); n != 1 {
		t.Fatalf("the scans read %d smaps by the second reading's end, want 1: the held scan's alone, since its slot stays busy until the loop takes it", n)
	}
	second.fire <- h.clock.advance(second.d)
	if !testwait.Holds(testwait.Bounded(t, time.Minute, time.Second), time.Millisecond, func() bool {
		return len(h.log.with("off ")) > 0 || len(h.clock.waits) > 0
	}) {
		t.Fatalf("the guard neither turned off nor waited for another reading; the log:\n%s", strings.Join(h.log.all(), "\n"))
	}
	want := "launcher: memory guard: off reason=panic in the scan for the largest process: a test's scan panics at "
	if off := h.log.with("off "); len(off) != 1 || !strings.HasPrefix(off[0], want) {
		t.Fatalf("the guard's off lines are %q, want one starting %q: the next scan replaced the panicked one; the log:\n%s", off, want, strings.Join(h.log.all(), "\n"))
	}
	h.stop()
	if len(h.clock.waits) != 0 {
		t.Fatalf("the guard waited for another reading after its scan panicked")
	}
	h.requireKilled()
}

// The reason a recovered panic gives (panicReason) names the function, the file and the line that
// raised it, where the panic was raised two calls below the function that deferred the recover and
// a helper stands between the deferred function and the walk of the stack (panicSite; INFRA-3531
// R1, thread PRRT_kwDORFy7ds66JVWR of review round 4 of cybermonklabs/legion#4273). A panicSite
// that skipped a fixed number of frames named the deferred function there.
func TestMemoryGuardPanicReasonNamesTheLineThatPanickedTwoCallsDeep(t *testing.T) {
	var reason string
	var line int
	func() {
		defer func() {
			if p := recover(); p != nil {
				reason = panicReason("panic", p)
			}
		}()
		panicTwoCallsDeep(&line)
	}()
	t.Logf("the reason: %s", reason)
	prefix := "panic: a test's panic two calls deep at "
	suffix := fmt.Sprintf(".panicHere (memoryguard_test.go:%d)", line)
	if !strings.HasPrefix(reason, prefix) || !strings.HasSuffix(reason, suffix) {
		t.Fatalf("the reason is %q, want one starting %q and ending %q", reason, prefix, suffix)
	}
}

// panicTwoCallsDeep panics one call below itself (panicHere), with the line of that panic in line.
func panicTwoCallsDeep(line *int) { panicHere(line) }

// panicHere panics, with the line of its panic in line: callerLine runs inside the panic's own
// argument, so the line it gives is the panic's, wherever that line moves (thread
// PRRT_kwDORFy7ds66UWB8 of review round 5 of cybermonklabs/legion#4273).
func panicHere(line *int) {
	panic(callerLine(line, "a test's panic two calls deep"))
}

// callerLine sets line to the line of the call of it, its caller's, and is msg.
func callerLine(line *int, msg string) string {
	_, _, *line, _ = runtime.Caller(1)
	return msg
}

// A panic while the guard reads the smaps of its processes lets go of a smaps buffer that a large
// smaps grew past maxHeldFile, as the end of every read does (keepSmaps), so the guard, off for
// good, does not hold that memory for the pod's life (INFRA-3531 R1): the loop's buffer, which a
// panic at a reading leaves, and the scan for the largest process's, which a panic in that scan
// leaves. Pid 200's smaps is 1.5 MiB, and the read of pid 201's, after it in pid order, panics.
// The loop reads them at a first reading in the band, and the scan at a first reading below it.
func TestMemoryGuardLetsGoOfALargeSmapsBufferOnAPanic(t *testing.T) {
	for _, tc := range []struct {
		name string
		// anon is the first reading.
		anon   uint64
		hook   func(g *Guard, read func(pid int))
		buffer func(g *Guard) []byte
	}{
		{"the loop's", 3100 * mib, func(g *Guard, read func(int)) { g.smapsRead = read }, func(g *Guard) []byte { return g.smaps }},
		{"the scan's", 1000 * mib, func(g *Guard, read func(int)) { g.scanSmapsRead = read }, func(g *Guard) []byte { return g.scanSmaps }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			pod.add(fakeProcess{pid: 200, ppid: 1, args: []string{"python3", "map.py"}, anon: 300 * mib},
				fakeProcess{pid: 201, ppid: 1, args: []string{"python3", "idle.py"}, anon: 100 * mib})
			pod.padSmaps(200, maxHeldFile*3/2)
			pod.setAnon(tc.anon)
			h := newHarness(t, pod, nil)
			var panicked atomic.Bool
			tc.hook(h.g, func(pid int) {
				if pid == 201 {
					panicked.Store(true)
					panic("a test's smaps read panics")
				}
			})
			h.start()
			testwait.Eventually(t, "the panic at the read of pid 201's smaps", panicked.Load)
			// Run returns once the loop and the scan are done, so the buffers are read after both.
			h.stop()
			if c := cap(tc.buffer(h.g)); c > maxHeldFile {
				t.Fatalf("after the panic the guard holds a smaps buffer of %d bytes, want none past %d", c, maxHeldFile)
			}
		})
	}
}

// A panic between an urgent reading's early kills and the end of its full read closes each handle
// of the wait before them once: endKnown closes them once the early kill is sent, so a panic after
// it finds them closed, and from endKnown's copy of the wait's kills until that kill is sent, they
// are the wait's own, which the end of the wait closes (INFRA-3531 R1). The pod is
// TestMemoryGuardEndsForUrgencyAfterTheEarlyKillsWhatTheReadsAgainDidNotReach's without pid 900:
// the reading at the mark, 87%, ends pid 800, and at the next, 93%, at or above the urgent share,
// pid 801 has grown since that kill, so the reads again end it before the full read lists the
// processes. A panic there, in the classifier, leaves pid 800's handle as the wait's before; one in
// the open of pid 801's kill leaves it as the wait's own. By the time Run returns, the guard has
// closed every handle it opened once.
func TestMemoryGuardClosesTheHandlesOfTheWaitBeforeAnEarlyKillOnceOnAPanic(t *testing.T) {
	for _, tc := range []struct {
		name string
		// arm has the guard panic once panicking holds.
		arm func(h *harness, panicking *atomic.Bool)
		// killed are the kills the guard sent.
		killed []int
	}{
		{"in the full read", func(h *harness, panicking *atomic.Bool) {
			classify := h.g.classify
			h.g.classify = func(t *Table) map[int]Class {
				if panicking.Load() {
					panic("a test's classifier panics")
				}
				return classify(t)
			}
		}, []int{800, 801}},
		{"in the early kill's open", func(h *harness, panicking *atomic.Bool) {
			h.signal.onOpen = func(int) {
				if panicking.Load() {
					panic("a test's open panics")
				}
			}
		}, []int{800}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at := func(hundredths uint64) uint64 { return podLimit / 10000 * hundredths >> 10 << 10 }
			pod := newFakePod(t)
			parent := fakeProcess{pid: 700, ppid: 100, start: 5000, exe: "/usr/bin/python3.13", args: latepoolArgs, anon: latepoolBlock}
			a := fakeProcess{pid: 800, ppid: 100, start: 6000, exe: "/usr/bin/python3.13", args: growArgs, anon: 200 * mib}
			b := fakeProcess{pid: 801, ppid: 100, start: 6100, exe: "/usr/bin/python3.13", args: growArgs, anon: 100 * mib}
			pod.add(agent(gib), parent, a, b)
			pod.setAnon(at(7800))
			h := newHarness(t, pod, protect("tester", 100))
			h.signal.onKill = exitFreeing(pod, 0)
			var panicking atomic.Bool
			tc.arm(h, &panicking)
			h.run()
			for i, r := range []uint64{8000, 8200, 8400} {
				pod.resize(&a, a.anon+40*mib)
				if i > 0 {
					pod.resize(&b, b.anon+10*mib)
				}
				pod.setAnon(at(r))
				h.tick()
			}
			pod.resize(&a, a.anon+40*mib)
			pod.setAnon(at(8700))
			h.tick()
			h.requireKilled(800)
			pod.resize(&b, b.anon+64*mib)
			pod.setAnon(at(9300))
			panicking.Store(true)
			w := h.pending
			w.fire <- h.clock.advance(w.d)
			if !testwait.Holds(testwait.Bounded(t, time.Minute, time.Second), time.Millisecond, func() bool { return len(h.log.with("off ")) > 0 }) {
				t.Fatalf("the guard wrote no off line after the panic; the log:\n%s", strings.Join(h.log.all(), "\n"))
			}
			h.stop()
			if got := h.signal.kills(); !slices.Equal(got, tc.killed) {
				t.Fatalf("the guard killed %v, want %v; the log:\n%s", got, tc.killed, strings.Join(h.log.all(), "\n"))
			}
			if pids := h.signal.notClosedOnce(); len(pids) != 0 {
				t.Fatalf("after the panic the guard had closed the handles of pids %v other than once, want every handle closed once; the log:\n%s", pids, strings.Join(h.log.all(), "\n"))
			}
		})
	}
}

// A panic in a read again after an urgent reading's early kill, before the full read, closes each
// handle of the wait before that kill once: endKnown closes them by a defer once that kill is
// sent, which a panic in a later step of its loop still runs (INFRA-3531 R1; D3 of the code-reuse
// review in the simplify pass of 6a1d8e2f). The stay is that of
// TestMemoryGuardEndsEveryProcessThatGrewAtAnUrgentReadingAfterAKill (urgentBand): the reading at
// the mark, 3600 MiB, below the urgent share, ends pid 302, which exits, and at the next, 3850 MiB,
// at or above the urgent share, pids 301 and 300 have grown since that kill, so the reads again
// end pid 301 first and then read the next process, a read that panics here. By the time Run
// returns, the guard has closed every handle it opened once. At 6a1d8e2f endKnown closed pid
// 302's handle, the wait's before the early kill, after its loop with no defer, so the panic left
// it open.
func TestMemoryGuardClosesTheHandlesOfTheWaitBeforeAnEarlyKillOnceOnAPanicInALaterReadAgain(t *testing.T) {
	pod, h, grow, _ := urgentBand(t, func(pod *fakePod) func(int) bool { return exitFreeing(pod, 0) })
	grow()
	pod.setAnon(3600 * mib)
	h.tick()
	h.requireKilled(302)
	grow()
	h.g.smapsRead = func(int) {
		// The reads again's first read after their early kill, pid 301's.
		if h.signal.sent.Load() == 2 {
			panic("a test's smaps read panics")
		}
	}
	pod.setAnon(3850 * mib)
	w := h.pending
	w.fire <- h.clock.advance(w.d)
	if !testwait.Holds(testwait.Bounded(t, time.Minute, time.Second), time.Millisecond, func() bool { return len(h.log.with("off ")) > 0 }) {
		t.Fatalf("the guard wrote no off line after the panic; the log:\n%s", strings.Join(h.log.all(), "\n"))
	}
	h.stop()
	if got := h.signal.kills(); !slices.Equal(got, []int{302, 301}) {
		t.Fatalf("the guard killed %v, want [302 301]: the reads again end pid 301 and panic at their next read; the log:\n%s", got, strings.Join(h.log.all(), "\n"))
	}
	if pids := h.signal.notClosedOnce(); len(pids) != 0 {
		t.Fatalf("after the panic the guard had closed the handles of pids %v other than once, want every handle closed once; the log:\n%s", pids, strings.Join(h.log.all(), "\n"))
	}
}

func TestMemoryGuardTurnsOffWhenPidfdOpenIsUnsupported(t *testing.T) {
	pod := newFakePod(t)
	pod.setAnon(3900 * mib)
	h := newHarness(t, pod, nil)
	h.signal.openErr = os.NewSyscallError("pidfd_open", syscall.ENOSYS)
	h.start()
	testwait.Eventually(t, "the off line", func() bool { return len(h.log.all()) > 0 })
	h.stop()
	want := []string{"launcher: memory guard: off reason=pidfd_open is not supported here: pidfd_open: " + syscall.ENOSYS.Error()}
	if got := h.log.all(); !slices.Equal(got, want) {
		t.Fatalf("the log is %q, want %q", got, want)
	}
	h.g.Apply("tester", &shimwire.LauncherMemoryGuard{ActPercent: 60, FloorPercent: 10, WaitSeconds: 5, IntervalMilliseconds: 100}, false)
	if got := h.log.all(); len(got) != 1 {
		t.Fatalf("a guard that is off for good took settings: %q", got)
	}
}

func TestMemoryGuardTakesSettingsInPlace(t *testing.T) {
	pod := newFakePod(t)
	pod.add(agent(gib), fakeProcess{pid: 200, ppid: 100, args: []string{"python3", "grow.py"}, anon: 1500 * mib})
	// 63% of the limit: under the mark it starts at, over a mark of 60%.
	pod.setAnon(2600 * mib)
	h := newHarness(t, pod, protect("tester", 100)).run()
	h.tick()
	h.requireKilled()
	if h.pending.d != 100*time.Millisecond {
		t.Fatalf("before any acknowledgement the guard waits %v, want the default 100ms", h.pending.d)
	}

	settings := &shimwire.LauncherMemoryGuard{ActPercent: 60, FloorPercent: 10, WaitSeconds: 5, IntervalMilliseconds: 200}
	h.g.Apply("tester", settings, false)
	h.g.Apply("tester", settings, false)
	want := []string{"launcher: memory guard: settings act_percent=60 floor_percent=10 wait=5s interval=200ms"}
	if got := h.log.with("settings"); !slices.Equal(got, want) {
		t.Fatalf("the settings lines are %q, want %q", got, want)
	}
	h.tick()
	h.requireKilled(200)
	if h.pending.d != 200*time.Millisecond {
		t.Fatalf("after the settings the guard waits %v, want 200ms", h.pending.d)
	}
	if got := len(h.log.with("started")); got != 1 {
		t.Fatalf("%d start lines, want 1", got)
	}
}

func TestMemoryGuardRefusesSettingsOutsideTheirRanges(t *testing.T) {
	pod := newFakePod(t)
	h := newHarness(t, pod, nil)
	h.g.Apply("tester", &shimwire.LauncherMemoryGuard{ActPercent: 96, FloorPercent: 10, WaitSeconds: 5, IntervalMilliseconds: 100}, false)
	want := []string{"launcher: memory guard: settings refused: shimwire: malformed frame: launcher_hello_ack memoryGuard.actPercent is 96, not between 50 and 95; nothing changes"}
	if got := h.log.all(); !slices.Equal(got, want) {
		t.Fatalf("the log is %q, want %q", got, want)
	}
	if s, on := h.g.current(); s != harnessStart || !on {
		t.Fatalf("after a refusal the guard runs by %+v, on %v; want the settings it started at, %+v, on", s, on, harnessStart)
	}
}

// An issue pod's guard starts at an act share of 75% of the limit (Defaults), so its band starts at
// 65% and its urgent share is 87.5%, with the floor of 10%, the wait of 5 s and the interval of
// 100 ms. The controller pod's acts at 85%: with its own wait of 1 s in the launcher's single-role
// form (ControllerDefaults), and with an issue pod's 5 s in the roles-dir form
// (ControllerRolesDirStart). A guard whose Start is zero runs by Defaults, and its start line says
// so.
func TestMemoryGuardDefaultsActAtSeventyFivePercentAndTheControllersAtEightyFive(t *testing.T) {
	for _, tc := range []struct {
		name      string
		got, want Settings
	}{
		{"Defaults", Defaults(), Settings{ActPercent: 75, FloorPercent: 10, Wait: 5 * time.Second, Interval: 100 * time.Millisecond}},
		{"ControllerDefaults", ControllerDefaults(), Settings{ActPercent: 85, FloorPercent: 10, Wait: time.Second, Interval: 100 * time.Millisecond}},
		{"ControllerRolesDirStart", ControllerRolesDirStart(), Settings{ActPercent: 85, FloorPercent: 10, Wait: 5 * time.Second, Interval: 100 * time.Millisecond}},
	} {
		if tc.got != tc.want {
			t.Errorf("%s() = %+v, want %+v", tc.name, tc.got, tc.want)
		}
	}
	// At a limit of 4000 MiB, of which each whole percent is a whole number of bytes.
	const limit = 4000 * mib
	act := Defaults().ActPercent
	if got, want := bandStart(limit, act), 2600*mib; got != want {
		t.Errorf("at the default act share the band starts at %d, want 65%% of the limit, %d", got, want)
	}
	if got, want := urgentShare(limit, act), 3500*mib; got != want {
		t.Errorf("at the default act share the urgent share is %d, want 87.5%% of the limit, %d", got, want)
	}

	pod := newFakePod(t)
	h := newHarnessWith(t, pod, nil, Config{}).run()
	started := fmt.Sprintf("launcher: memory guard: started act_percent=75 floor_percent=10 wait=5s interval=100ms limit=%d reading=%d", podLimit, gib)
	if got := h.log.with("started"); !slices.Equal(got, []string{started}) {
		t.Fatalf("a guard of zero Start logged the start lines %q, want %q", got, started)
	}
	if s, on := h.g.current(); s != Defaults() || !on {
		t.Fatalf("a guard of zero Start runs by %+v, on %v; want the defaults %+v, on", s, on, Defaults())
	}
}

// A guard whose Start is zero, at the defaults, reads the sizes of what it may end from 65% of the
// limit and ends a grower at 75%: a reading one byte under the band's start reads
// no smaps of the grower, one at it reads the grower's, a reading one byte under the mark ends
// nothing, and one at it ends the grower. AnonPages reads in kB, so the readings stay at whole MiB
// and the limit moves instead: 2600 MiB and 3000 MiB are 65% and 75% of a limit of 4000 MiB
// exactly, and at a limit two bytes above it, whose 75% (share) is one byte more and whose 10% is
// not, the guard's band start and mark are each one byte above them.
func TestMemoryGuardAtItsDefaultsEndsAGrowerAtSeventyFivePercentAndReadsSizesFromSixtyFive(t *testing.T) {
	const limit = 4000 * mib
	at, under := strconv.FormatUint(limit, 10), strconv.FormatUint(limit+2, 10)
	if bandStart(limit, 75) != 2600*mib || share(limit, 75) != 3000*mib ||
		bandStart(limit+2, 75) != 2600*mib+1 || share(limit+2, 75) != 3000*mib+1 {
		t.Fatalf("the limits do not put the band's start and the mark where this test needs them: %d and %d at %d, %d and %d at %d",
			bandStart(limit, 75), share(limit, 75), limit, bandStart(limit+2, 75), share(limit+2, 75), limit+2)
	}
	pod := newFakePod(t)
	pod.add(agent(gib), fakeProcess{pid: 300, ppid: 100, args: []string{"python3", "grow.py"}, anon: 600 * mib})
	pod.setLimit(under)
	h := newHarnessWith(t, pod, protect("tester", 100), Config{})
	reads := countReads(h)
	h.run()

	pod.setAnon(2600 * mib)
	h.tick()
	if n := reads(300); n != 0 {
		t.Fatalf("one byte under the band's start the guard read the grower's smaps %d times, want none; the log:\n%s", n, strings.Join(h.log.all(), "\n"))
	}
	pod.setLimit(at)
	h.tick()
	if n := reads(300); n == 0 {
		t.Fatalf("at 65%% of the limit, the band's start, the guard read no smaps of the grower, want its size; the log:\n%s", strings.Join(h.log.all(), "\n"))
	}
	h.requireKilled()

	pod.setLimit(under)
	pod.setAnon(3000 * mib)
	h.tick()
	h.requireKilled()
	pod.setLimit(at)
	h.tick()
	h.requireKilled(300)
	ended := fmt.Sprintf("launcher: memory guard: ended pid=300 role=tester size=%d reading=%d ", 600*mib, 3000*mib)
	if got := h.log.with("ended"); len(got) != 1 || !strings.HasPrefix(got[0], ended) || !strings.Contains(got[0], fmt.Sprintf(" limit=%d ", limit)) {
		t.Fatalf("the kill lines are %q, want one starting %q at the limit %d", got, ended, limit)
	}
}

func TestMemoryGuardTurnsOffAndOnWithTheHourlyCountUnchanged(t *testing.T) {
	pod := newFakePod(t)
	pod.add(agent(gib), fakeProcess{pid: 200, ppid: 100, args: []string{"python3", "grow.py"}, anon: 2500 * mib})
	pod.setAnon(2000 * mib)
	h := newHarness(t, pod, protect("tester", 100)).run()

	h.g.Apply("tester", nil, false)
	h.g.Apply("tester", nil, false)
	if got := h.log.with("off"); !slices.Equal(got, []string{"launcher: memory guard: off: the daemon's acknowledgement carries no settings"}) {
		t.Fatalf("the off lines are %q, want one", got)
	}
	pod.setAnon(3700 * mib)
	h.tickAfter(10 * time.Minute)
	h.tick()
	h.requireKilled()

	h.g.Apply("tester", &shimwire.LauncherMemoryGuard{ActPercent: 85, FloorPercent: 10, WaitSeconds: 5, IntervalMilliseconds: 100}, false)
	if got := h.log.with("settings"); len(got) != 1 {
		t.Fatalf("the settings lines are %q, want the one that turned the guard on", got)
	}
	h.tick()
	h.requireKilled(200)

	pod.setAnon(2000 * mib)
	h.tickAfter(time.Hour)
	hours := h.log.with("hour")
	if len(hours) != 1 || !strings.HasPrefix(hours[0], "launcher: memory guard: hour start=2026-11-14T03:00:00Z end=2026-11-14T04:00:00Z ") {
		t.Fatalf("the hourly lines are %q, want one for the hour from the guard's start", hours)
	}
	if got := len(h.log.with("started")); got != 1 {
		t.Fatalf("%d start lines, want 1", got)
	}
}

func TestMemoryGuardHourlyLine(t *testing.T) {
	pod := newFakePod(t)
	python := fakeProcess{pid: 200, ppid: 100, args: []string{"python3", "-c", "work()"}, anon: 500 * mib}
	pod.add(agent(gib), python)
	pod.setAnon(2000 * mib)
	pod.setCounter(2560 * mib)
	h := newHarness(t, pod, protect("tester", 100)).run()

	python.anon = 1500 * mib
	pod.add(python)
	pod.setAnon(3000 * mib)
	pod.setCounter(3584 * mib)
	h.tickAfter(10 * time.Minute)
	highAt := h.clock.Now()

	pod.setAnon(1200 * mib)
	pod.setCounter(1536 * mib)
	h.tickAfter(10 * time.Minute)

	// The next hour: python has shrunk, and the agent is the largest.
	python.anon = 200 * mib
	pod.add(python)
	pod.setAnon(2200 * mib)
	pod.setCounter(2 * gib)
	h.tickAfter(45 * time.Minute)
	secondStart := h.clock.Now()
	if !secondStart.After(testStart.Add(time.Hour)) {
		t.Fatalf("the reading at %s is not in the second hour", secondStart)
	}

	pod.setAnon(2500 * mib)
	pod.setCounter(3 * gib)
	h.tickAfter(time.Hour)

	want := []string{
		fmt.Sprintf(`launcher: memory guard: hour start=2026-11-14T03:00:00Z end=2026-11-14T04:00:00Z reading_high=%d reading_high_at=%s reading_low=%d counter_high=%d counter_low=%d largest_pid=200 largest_role=tester largest_size=%d largest_executable="python3"`,
			3000*mib, highAt.Format(time.RFC3339), 1200*mib, 3584*mib, 1536*mib, 1500*mib),
		fmt.Sprintf(`launcher: memory guard: hour start=2026-11-14T04:00:00Z end=2026-11-14T05:00:00Z reading_high=%d reading_high_at=%s reading_low=%d counter_high=%d counter_low=%d largest_pid=100 largest_role=tester largest_size=%d largest_executable="omp"`,
			2200*mib, secondStart.Format(time.RFC3339), 2200*mib, 2*gib, 2*gib, gib),
	}
	if got := h.log.with("hour"); !slices.Equal(got, want) {
		t.Fatalf("the hourly lines are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// The start line and the kill's line carry their fields, and the kill's line and its report name
// the process by the base name of its executable alone: no argument shows in any line, a token
// among them, and neither does a control character or a character that does not print. The guard
// starts at the mark, so no reading of a stay came before the kill and every process is new to it:
// the line says the new tier chose pid 900, on the sizes of the reading it is sent at, no warm-up
// set among the decision's processes and the decision's first kill. A name that holds spaces,
// quotes and the text of the line's own fields reads back whole, and the fields before it as the
// guard wrote them (requireKillNamesAlone).
func TestMemoryGuardLinesCarryTheirFieldsAndTheExecutableWithNoArgument(t *testing.T) {
	token := "ghp_" + strings.Repeat("A1", 18)
	pod := newFakePod(t)
	pod.add(agent(2*gib), fakeProcess{pid: 900, ppid: 100, exe: "/usr/bin/python3.13", anon: 1500 * mib, args: []string{
		"python3", "-c", "import os\nprint(1)", "\x1b[31mred", "\u202eabc", "--token", token, strings.Repeat("é", 400),
	}})
	pod.setShmem(64 * mib)
	pod.setAnon(3600 * mib)
	pod.setCounter(3900 * mib)
	h := newHarness(t, pod, protect("tester", 100)).run()
	h.requireKilled(900)

	started := fmt.Sprintf("launcher: memory guard: started act_percent=85 floor_percent=10 wait=5s interval=100ms limit=%d reading=%d", podLimit, 3600*mib)
	if got := h.log.with("started"); !slices.Equal(got, []string{started}) {
		t.Fatalf("the start lines are %q, want %q", got, started)
	}
	ended := fmt.Sprintf(`launcher: memory guard: ended pid=900 role=tester size=%d reading=%d counter=%d shmem=%d limit=%d rule=new sizes=reading less_parent=0 new_read=- warm_up=none first=yes executable="python3.13"`,
		1500*mib, 3600*mib, 3900*mib, 64*mib, podLimit)
	if got := h.log.with("ended"); !slices.Equal(got, []string{ended}) {
		t.Fatalf("the kill lines are\n%q\nwant\n%q", got, ended)
	}
	k := h.killed()[0]
	want := Kill{LauncherMemoryKill: shimwire.LauncherMemoryKill{Guard: h.g.ID(), Sequence: 1, PID: 900, Executable: "python3.13",
		SizeBytes: 1500 * mib, ReadingBytes: 3600 * mib, CounterBytes: 3900 * mib, LimitBytes: podLimit, At: testStart},
		Role: "tester", Rule: "new", Sizes: "reading", WarmUp: warmUpNone, First: firstYes}
	if k != want {
		t.Fatalf("the report is %+v, want %+v", k, want)
	}
	if !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(k.Guard) {
		t.Fatalf("the guard id is %q, want 16 hex digits", k.Guard)
	}
	if err := k.LauncherMemoryKill.Validate(); err != nil {
		t.Fatalf("the kill does not make a valid report: %v", err)
	}
	for _, line := range h.log.all() {
		if strings.Contains(line, token) || strings.Contains(line, "import os") || strings.Contains(line, "é") || strings.ContainsAny(line, "\n\t\x1b\u202e") {
			t.Fatalf("a line holds an argument, a control character or a rune that does not print: %q", line)
		}
	}
	for _, name := range []string{`my tool`, `a "quoted" name`, `x" new_read=1:1 warm_up=1 first=no executable="y`} {
		t.Run(name, func(t *testing.T) {
			requireKillNamesAlone(t, name, newFakePod(t), fakeProcess{exe: "/opt/bin/" + name, args: []string{"tool"}}, name)
		})
	}
}

// requireKillNamesAlone has the guard end fp as pid 900, a child of a protected agent that holds
// most of pod's memory, at a reading of 3600 MiB and a counter of 3900 MiB, and fails, naming
// label, unless the kill's line and its report name the process by want alone. The line is matched
// whole, so it holds none of fp's arguments, and read back as a reader of the line reads it: its
// fields before the first `executable="`, and its name from there to the line's last quote,
// whatever the name holds. hidden are texts of those arguments that no other line of the guard's
// may hold either.
func requireKillNamesAlone(t *testing.T, label string, pod *fakePod, fp fakeProcess, want string, hidden ...string) {
	t.Helper()
	fp.pid, fp.ppid, fp.anon = 900, 100, 1500*mib
	pod.add(agent(2*gib), fp)
	pod.setAnon(3600 * mib)
	pod.setCounter(3900 * mib)
	h := newHarness(t, pod, protect("tester", 100)).run()
	defer h.stop()
	h.requireKilled(900)
	fields := fmt.Sprintf(`launcher: memory guard: ended pid=900 role=tester size=%d reading=%d counter=%d shmem=%d limit=%d rule=new sizes=reading less_parent=0 new_read=- warm_up=none first=yes`,
		1500*mib, 3600*mib, 3900*mib, pod.shmem, podLimit)
	ended := fields + ` executable="` + want + `"`
	got := h.log.with("ended")
	if !slices.Equal(got, []string{ended}) {
		t.Fatalf("%s: the kill lines are\n%q\nwant\n%q", label, got, ended)
	}
	before, name, _ := strings.Cut(got[0], ` executable="`)
	if name = name[:strings.LastIndex(name, `"`)]; before != fields || name != want {
		t.Fatalf("%s: the kill line reads back the fields %q and the name %q, want %q and %q", label, before, name, fields, want)
	}
	if k := h.killed()[0]; k.Executable != want {
		t.Fatalf("%s: the report names %q, want %q", label, k.Executable, want)
	}
	for _, line := range h.log.all() {
		for _, text := range hidden {
			if strings.Contains(line, text) {
				t.Fatalf("%s: a line shows %q: %q", label, text, line)
			}
		}
	}
}

// No argument of a process shows in its kill's line or its report: the guard names the process by
// its executable alone (processName), which reads none of them (dispatch://INFRA-3557, W4). The
// input is the tester's, a token that is a URL with no `@` after a bearer label: measured in a
// gVisor issue pod on 2026-11-15 at 63bf5151 by the implementer (its handoff, version 8), the
// masking rules the guard then ran over its arguments gave `Bearer ***://u:SECRETPASS` for it.
func TestMemoryGuardKillShowsNoArgumentWithATokenThatIsAURLWithNoAtSignAfterALabel(t *testing.T) {
	requireKillNamesAlone(t, "curl -H Bearer http://u:SECRETPASS", newFakePod(t),
		fakeProcess{args: []string{"curl", "-H", "Bearer", "http://u:SECRETPASS"}}, "curl", "SECRETPASS", "Bearer", "-H")
}

// No argument of a process shows in its kill's line or its report however far its list runs: not
// a secret within the classifierArgsBytes the scan reads of it, and not one past them.
func TestMemoryGuardKillShowsNoArgumentWithASecretInsideOrPastClassifierArgsBytes(t *testing.T) {
	args := slices.Concat([]string{"curl", "--password=INSIDEPASS"}, slices.Repeat([]string{"w"}, 3000), []string{"--password=PASTPASS"})
	// The second secret must start past the bound, or the list proves nothing of what the scan
	// leaves unread.
	if at := strings.Index(strings.Join(args, "\x00"), "PASTPASS"); at < classifierArgsBytes {
		t.Fatalf("the last secret starts at byte %d of the arguments, within classifierArgsBytes (%d)", at, classifierArgsBytes)
	}
	requireKillNamesAlone(t, "a list past classifierArgsBytes", newFakePod(t), fakeProcess{args: args},
		"curl", "INSIDEPASS", "PASTPASS", "--password")
}

// A process is named by the base name of its executable where the scan read its `exe` link, and by
// its stat name where it could not, and never by an argument. Each character of either that does
// not print is escaped, and a name longer than shimwire.MemoryKillExecutableBytes, its escapes
// counted, is cut after the last character or escape that leaves room for the ellipsis.
func TestMemoryGuardNamesAProcessByItsExecutablesBaseNameOrItsStatName(t *testing.T) {
	longest := strings.Repeat("a", 255)
	for _, tc := range []struct {
		name string
		p    Process
		want string
	}{
		{"the executable's base name", Process{Name: "python3", Exe: "/usr/bin/python3.13", Args: []string{"python3", "-c", "SECRETPASS"}}, "python3.13"},
		{"the stat name where the exe link is unread", Process{Name: "grow", Args: []string{"/opt/bin/grow", "--password", "SECRETPASS"}}, "grow"},
		{"a control character in the executable", Process{Name: "grow", Exe: "/tmp/gr\x1b[31mow\n"}, `gr\x1b[31mow\n`},
		{"a control character in the stat name", Process{Name: "gr\tow\u202e"}, `gr\tow\u202e`},
		{"a byte that is not UTF-8", Process{Name: "grow", Exe: "/tmp/gr\xffow"}, `gr\xffow`},
		{"the longest base name, whole", Process{Name: "aaa", Exe: "/usr/bin/" + longest}, longest},
		{"an overlong name, cut between characters", Process{Name: "é", Exe: "/tmp/" + strings.Repeat("é", 200)}, strings.Repeat("é", 126) + "…"},
		{"an overlong name, cut between escapes", Process{Name: "x", Exe: "/tmp/" + strings.Repeat("\x01", 100)}, strings.Repeat(`\x01`, 63) + "…"},
	} {
		got := processName(&tc.p)
		if got != tc.want || len(got) > shimwire.MemoryKillExecutableBytes || !utf8.ValidString(got) {
			t.Errorf("%s: the name is %q (%d bytes), want %q", tc.name, got, len(got), tc.want)
		}
	}

	// The scan gives each its source: the link it read, and the stat of a process whose link it
	// could not read.
	pod := newFakePod(t)
	pod.add(
		fakeProcess{pid: 900, ppid: 1, exe: "/opt/tool/bin/gr\now", args: []string{"grow", "SECRETPASS"}},
		fakeProcess{pid: 901, ppid: 1, name: "gr\x1bow", unreadableExe: true, args: []string{"grow", "SECRETPASS"}},
	)
	table, err := Scan(pod.proc)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		pid  int
		want string
	}{{900, `gr\now`}, {901, `gr\x1bow`}} {
		p, ok := table.Get(tc.pid)
		if !ok {
			t.Fatalf("the scan did not read pid %d", tc.pid)
		}
		if got := processName(p); got != tc.want {
			t.Errorf("pid %d is named %q, want %q", tc.pid, got, tc.want)
		}
	}
}

// The scan reads a process's arguments up to classifierArgsBytes and no further. Of a linker's
// mebibyte of arguments it reads the first ones intact, cuts the one the bound falls in, and reads
// none after it: the guard's loop runs a scan before its next reading after a kill, so the bound is
// what keeps a process's arguments from delaying that reading.
func TestMemoryGuardScanReadsAtMostClassifierArgsBytesOfAMebibyteOfArguments(t *testing.T) {
	pod := newFakePod(t)
	pod.add(fakeProcess{pid: 900, ppid: 1, args: []string{"/usr/bin/ld"}})
	var b strings.Builder
	b.WriteString("/usr/bin/ld\x00-o\x00app\x00")
	for i := 0; b.Len() < 1<<20; i++ {
		fmt.Fprintf(&b, "build/obj/module%05d.o\x00", i)
	}
	cmdline := b.String()
	pod.writeWhole(filepath.Join(pod.proc, "900", "cmdline"), cmdline)
	table, err := Scan(pod.proc)
	if err != nil {
		t.Fatal(err)
	}
	p, ok := table.Get(900)
	if !ok {
		t.Fatal("the scan did not read pid 900")
	}
	// Joined by NUL, the arguments are the bytes of cmdline the scan read, less a NUL that ends them.
	read := strings.Join(p.Args, "\x00")
	if len(read) > classifierArgsBytes {
		t.Fatalf("the scan read %d bytes of the arguments, want at most classifierArgsBytes, %d", len(read), classifierArgsBytes)
	}
	if read == strings.TrimSuffix(cmdline, "\x00") {
		t.Fatalf("the scan read all %d bytes of a linker's mebibyte of arguments, want classifierArgsBytes (%d) to cut them", len(read), classifierArgsBytes)
	}
	if want := strings.TrimSuffix(cmdline[:min(len(cmdline), classifierArgsBytes)], "\x00"); read != want {
		t.Fatalf("the scan read the arguments as %.80q… (%d bytes), want the first %d bytes of cmdline, %.80q…", read, len(read), len(want), want)
	}
}

func TestMemoryGuardHonoursTheClassifier(t *testing.T) {
	const roleInit, shim, omp, kernel, eval = 110, 111, 112, 113, 114
	pod := newFakePod(t)
	pod.add(
		fakeProcess{pid: roleInit, ppid: 1, exe: "/usr/local/bin/legion", args: []string{"legion", "role-init"}, ns: "pid:[4026532001]"},
		fakeProcess{pid: shim, ppid: roleInit, exe: "/usr/local/bin/legion", args: []string{"legion", "worker-shim"}, ns: "pid:[4026532001]"},
		// The agent holds the most memory of all, and is spared.
		fakeProcess{pid: omp, ppid: shim, exe: "/opt/omp/bin/omp", args: []string{"omp"}, ns: "pid:[4026532001]", anon: 2 * gib},
		fakeProcess{pid: kernel, ppid: omp, exe: "/usr/bin/python3", args: []string{"python3", "-m", "kernel"}, ns: "pid:[4026532001]", anon: 700 * mib},
		fakeProcess{pid: eval, ppid: omp, exe: "/usr/bin/bun", args: []string{"bun", "eval.js"}, ns: "pid:[4026532001]", anon: 450 * mib},
	)
	// The guard's own process, which no classifier names, is never ended.
	pod.addSelf(fakeProcess{ppid: 1, name: "legion", args: []string{"legion", "launcher"}, anon: 3 * gib})
	pod.setAnon(3800 * mib)
	// A classifier of the launcher's kind: the role by the role-init ancestor, the agent and
	// Legion's own processes protected by their place in the tree and their executable.
	classify := func(t *Table) map[int]Class {
		out := map[int]Class{}
		ri, ok := t.Get(roleInit)
		if !ok {
			return out
		}
		out[roleInit] = Class{Role: "tester", Protected: true}
		for _, s := range t.Children(ri.PID) {
			if s.Exe == ri.Exe && len(s.Args) > 1 && s.Args[1] == "worker-shim" {
				out[s.PID] = Class{Role: "tester", Protected: true}
				for _, a := range t.Children(s.PID) {
					out[a.PID] = Class{Role: "tester", Protected: true}
				}
				break
			}
		}
		for _, p := range t.Processes() {
			for q := p; q != nil; {
				if q.PID == roleInit {
					if _, named := out[p.PID]; !named {
						out[p.PID] = Class{Role: "tester"}
					}
					break
				}
				q, _ = t.Get(q.PPID)
			}
		}
		return out
	}
	h := newHarness(t, pod, classify)
	h.signal.onKill = exitFreeing(pod, 700*mib)
	h.run()
	h.requireKilled(kernel)
	if k := h.killed()[0]; k.Role != "tester" {
		t.Fatalf("the report's role is %q, want the role-init ancestor's", k.Role)
	}
	// The kill took the reading below the mark; the next rise is acted on afresh.
	h.tick()
	pod.setAnon(3800 * mib)
	h.tick()
	h.requireKilled(kernel, eval)
}

// When the guard stops for a rise, its line names each process it could not read: the pid, and the
// size where its memory map reads; it ends neither (INFRA-3531 R3 of spec version 29). Pid 960's
// exe and smaps do not read, as a non-dumpable process's in the container's own user namespace did
// under gVisor; pid 961's exe does not read and its smaps reads 500 MiB, as a process whose main
// thread exited while another holds its memory. Beside the agent, the processes the guard may end
// hold 200 MiB, under the floor, so at the mark it gives the rise up with reason nothing to end,
// and its line reads unread_processes=960,961:524288000 after every field it carried before.
func TestMemoryGuardNamesInItsStoppedLineEachProcessItCouldNotReadAndEndsNone(t *testing.T) {
	pod := newFakePod(t)
	pod.add(agent(3 * gib))
	for i := range 5 {
		pod.add(fakeProcess{pid: 500 + i, ppid: 100, args: []string{"sleep", "600"}, anon: 40 * mib})
	}
	pod.add(
		fakeProcess{pid: 960, ppid: 100, args: []string{"python3", "private.py"}, anon: gib, unreadableExe: true, unreadableSmaps: true},
		fakeProcess{pid: 961, ppid: 100, args: []string{"python3", "threads.py"}, anon: 500 * mib, unreadableExe: true},
	)
	pod.setAnon(3500 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.run()
	h.tick()
	h.requireKilled()
	if tried := h.signal.attempts(); len(tried) != 0 {
		t.Fatalf("the guard tried to kill %v, want none", tried)
	}
	endable, unread := 200*mib, 500*mib
	want := fmt.Sprintf("launcher: memory guard: stopped for this rise reason=nothing to end reading=%d endable=%d protected=%d unread=%d unheld=%d limit=%d left_out=0 unread_processes=960,961:%d",
		3500*mib, endable, 3*gib, unread, int64(3500*mib)-int64(endable+3*gib+unread), podLimit, unread)
	if got := h.log.with("stopped"); !slices.Equal(got, []string{want}) {
		t.Fatalf("the stopped lines are %q, want %q", got, want)
	}
}

// A live process whose exe is missing counts unread, is never ended, and the stopped line names it
// (INFRA-3531 plan version 31): the scan asks whether the process has ended since its stat was read
// before it takes a missing exe for its end. Pid 970's main thread has exited while another thread
// holds its memory: its stat reads Z with two threads, its exe is missing, as Linux answers for such
// a leader, and its smaps reads no Anonymous, as gVisor's does. Pid 971 runs and its exe is missing;
// its smaps reads 1 GiB. Pid 972, 600 MiB, may be ended. At the mark the guard ends pid 972, though
// pid 971 is larger, and logs an unread line for each of the other two. At the next rise nothing it
// may end is left, and its stopped line names pid 970 by its pid alone, a Z whose smaps would read
// as a size of 0 (INFRA-3531 R3 of spec version 30), and pid 971 with its size.
func TestMemoryGuardCountsUnreadAndNeverEndsALiveProcessWhoseExeIsMissing(t *testing.T) {
	pod := newFakePod(t)
	pod.add(
		agent(2*gib),
		fakeProcess{pid: 970, ppid: 100, args: []string{"python3", "threads.py"}, zombie: true, threads: 2, noExe: true},
		fakeProcess{pid: 971, ppid: 100, args: []string{"python3", "running.py"}, anon: gib, noExe: true},
		fakeProcess{pid: 972, ppid: 100, args: []string{"python3", "grow.py"}, anon: 600 * mib},
	)
	pod.setAnon(3700 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 600*mib)
	h.run()
	h.requireKilled(972)
	unread := h.log.with("unread")
	if len(unread) != 2 || !strings.HasPrefix(unread[0], "launcher: memory guard: unread pid=970 reason=read the exe: ") ||
		!strings.HasPrefix(unread[1], "launcher: memory guard: unread pid=971 reason=read the exe: ") {
		t.Fatalf("the unread lines are %q, want one for pid 970 and one for pid 971", unread)
	}

	h.tick()
	pod.setAnon(3700 * mib)
	h.tick()
	h.requireKilled(972)
	want := fmt.Sprintf("launcher: memory guard: stopped for this rise reason=nothing to end reading=%d endable=0 protected=%d unread=%d unheld=%d limit=%d left_out=0 unread_processes=970,971:%d",
		3700*mib, 2*gib, gib, 3700*mib-3*gib, podLimit, gib)
	if got := h.log.with("stopped"); !slices.Equal(got, []string{want}) {
		t.Fatalf("the stopped lines are %q, want %q", got, want)
	}
}

// A process whose stat reads Z is named in the stopped line by its pid alone, and adds nothing to
// its unread sum, even where its own smaps reads a size (INFRA-3531 R3 of spec version 30): the
// memory of a process whose main thread has exited is its live threads', which the leader's smaps
// does not show the same under every kernel. Pid 975's stat reads Z with two threads, its exe does
// not read, as gVisor answers EACCES, and its smaps reads 300 MiB. Beside the agent, what the guard
// may end holds 200 MiB, under the floor: at the mark it gives the rise up, ends nothing, and its
// line reads unread=0 and unread_processes=975.
func TestMemoryGuardNamesAZombieLeaderWithThreadsLeftByItsPidAloneThoughItsSmapsReadsASize(t *testing.T) {
	pod := newFakePod(t)
	pod.add(agent(2 * gib))
	for i := range 5 {
		pod.add(fakeProcess{pid: 500 + i, ppid: 100, args: []string{"sleep", "600"}, anon: 40 * mib})
	}
	pod.add(fakeProcess{pid: 975, ppid: 100, args: []string{"python3", "threads.py"}, anon: 300 * mib, zombie: true, threads: 2, unreadableExe: true})
	pod.setAnon(3500 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.run()
	h.requireKilled()
	if unread := h.log.with("unread"); len(unread) != 1 || !strings.HasPrefix(unread[0], "launcher: memory guard: unread pid=975 reason=read the exe: ") {
		t.Fatalf("the unread lines are %q, want one for pid 975", unread)
	}
	endable := 200 * mib
	want := fmt.Sprintf("launcher: memory guard: stopped for this rise reason=nothing to end reading=%d endable=%d protected=%d unread=0 unheld=%d limit=%d left_out=0 unread_processes=975",
		3500*mib, endable, 2*gib, 3500*mib-endable-2*gib, podLimit)
	if got := h.log.with("stopped"); !slices.Equal(got, []string{want}) {
		t.Fatalf("the stopped lines are %q, want %q", got, want)
	}
}

// A zombie with no thread left holds no memory, and a missing exe of it leaves it out of the scan as
// before: pid 980's stat reads Z with one thread and its exe is missing. The guard ends pid 981,
// logs no unread line, and the stopped line of the next rise names no process it could not read.
func TestMemoryGuardLeavesOutAZombieWithNoThreadLeftWhoseExeIsMissing(t *testing.T) {
	pod := newFakePod(t)
	pod.add(
		agent(2*gib),
		fakeProcess{pid: 980, ppid: 100, args: []string{"python3", "done.py"}, anon: gib, zombie: true, threads: 1, noExe: true},
		fakeProcess{pid: 981, ppid: 100, args: []string{"python3", "grow.py"}, anon: 600 * mib},
	)
	pod.setAnon(3700 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 600*mib)
	h.run()
	h.requireKilled(981)
	h.tick()
	pod.setAnon(3700 * mib)
	h.tick()
	h.requireKilled(981)
	if unread := h.log.with("unread"); len(unread) != 0 {
		t.Fatalf("the unread lines are %q, want none", unread)
	}
	if stopped := h.log.with("stopped"); len(stopped) != 1 || !strings.HasSuffix(stopped[0], " unread=0 unheld="+strconv.FormatUint(3700*mib-2*gib, 10)+
		" limit="+strconv.FormatUint(podLimit, 10)+" left_out=0 unread_processes=none") {
		t.Fatalf("the stopped lines are %q, want one naming no process it could not read", stopped)
	}
}

func TestMemoryGuardDoesNotEndAProcessItCannotRead(t *testing.T) {
	pod := newFakePod(t)
	pod.add(
		agent(gib),
		fakeProcess{pid: 950, ppid: 1, args: []string{"mystery"}, anon: 2 * gib, unreadableExe: true},
		fakeProcess{pid: 951, ppid: 100, args: []string{"python3", "grow.py"}, anon: 600 * mib},
	)
	pod.setAnon(3700 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 600*mib)
	h.run()
	h.requireKilled(951)
	h.tick()
	pod.setAnon(3700 * mib)
	h.tick()
	h.requireKilled(951)
	unread := h.log.with("unread")
	if len(unread) != 1 || !strings.HasPrefix(unread[0], "launcher: memory guard: unread pid=950 reason=read the exe: ") {
		t.Fatalf("the unread lines are %q, want one for pid 950", unread)
	}
	want := fmt.Sprintf("launcher: memory guard: stopped for this rise reason=nothing to end reading=%d endable=0 protected=%d unread=%d unheld=%d limit=%d left_out=0 unread_processes=950:%d",
		3700*mib, gib, 2*gib, 3700*mib-3*gib, podLimit, 2*gib)
	if got := h.log.with("stopped"); !slices.Equal(got, []string{want}) {
		t.Fatalf("the stopped lines are %q, want %q", got, want)
	}
}

// A zombie has exited and holds no memory, whatever its exe link answers. Linux answers a zombie's
// exe link with ENOENT, which the scan already takes for an ended process. gVisor answers EACCES,
// because its procfs refuses the exe link of a task with no memory manager: in a gVisor pod on
// 2026-11-14, the head's launcher, run as the container's first process, logged
// `unread pid=5684 reason=read the exe: readlink /proc/5684/exe: permission denied` right after it
// ended pid 5684, a pool worker whose parent had not reaped it yet, and the same for the next two
// workers it ended. The guard leaves a zombie out of its scan whatever its exe link answers (a
// plain file stands in for gVisor's refusal here), so it logs no unread line for one, and the
// process it may end is still ended.
func TestMemoryGuardLeavesAZombieOutWhateverItsExeLinkAnswers(t *testing.T) {
	pod := newFakePod(t)
	pod.add(
		agent(gib),
		fakeProcess{pid: 961, ppid: 100, args: []string{"python3", "pool.py"}, anon: 600 * mib},
		fakeProcess{pid: 960, ppid: 961, args: []string{"python3", "pool.py"}, zombie: true, unreadableExe: true},
	)
	pod.setAnon(3700 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.run()
	h.requireKilled(961)
	if unread := h.log.with("unread"); len(unread) != 0 {
		t.Fatalf("the guard logged %q for a zombie, which holds no memory; the log:\n%s", unread, strings.Join(h.log.all(), "\n"))
	}
}

// A process whose main thread alone has exited (pthread_exit) while its other threads run reads
// `Z` in its stat, its main thread's state, as a zombie does, yet it is alive and holds all of its
// memory; its status counts the threads left. The guard reads a process in state Z whose status
// counts more than one thread as a live one: the scan lists it, and the guard ends it as the
// largest it may end.
func TestMemoryGuardEndsAProcessInStateZWhoseOtherThreadsRun(t *testing.T) {
	pod := newFakePod(t)
	pod.add(
		agent(gib),
		fakeProcess{pid: 970, ppid: 100, args: []string{"python3", "threads.py"}, anon: 1500 * mib, zombie: true, threads: 3},
		fakeProcess{pid: 971, ppid: 100, args: []string{"python3", "grow.py"}, anon: 600 * mib},
	)
	table, err := Scan(pod.proc)
	if err != nil {
		t.Fatal(err)
	}
	if p, ok := table.Get(970); !ok || p.Exe != "/usr/bin/python3" {
		t.Fatalf("the scan read pid 970 as %+v, listed %v; want it listed with its exe", p, ok)
	}
	pod.setAnon(3700 * mib)
	h := newHarness(t, pod, protect("tester", 100)).run()
	h.requireKilled(970)
	if k := h.killed()[0]; k.SizeBytes != 1500*mib {
		t.Fatalf("the killed process's size is %d, want %d", k.SizeBytes, 1500*mib)
	}
	if unread := h.log.with("unread"); len(unread) != 0 {
		t.Fatalf("the unread lines are %q, want none", unread)
	}
}

// A process can exit between the scan's read of its stat and a later read of its files, and under
// gVisor a zombie answers the read of its exe link with EACCES. The guard reads the stat of a
// process whose exe, ns/pid or smaps it could not read again before it counts the process unread,
// and leaves out one that has exited since: no unread line, and not among the processes it may
// end. Here pid 980's stat reads S at the scan's first read and Z at any later one, and either its
// exe link cannot be read (a plain file stands in for gVisor's refusal) or its smaps cannot (a
// directory, whose read answers EISDIR). A process whose exe cannot be read while it runs still
// counts unread (TestMemoryGuardDoesNotEndAProcessItCannotRead).
func TestMemoryGuardLeavesOutAProcessThatExitsWhileItIsRead(t *testing.T) {
	for _, tc := range []struct {
		name          string
		unreadableExe bool
		// listed is whether the scan lists pid 980: it does when the read that fails is assess's
		// of the smaps, after the scan.
		listed bool
		exits  func(pod *fakePod, h *harness)
	}{
		{"its exe", true, false, func(pod *fakePod, _ *harness) { pod.exitAsItsCmdlineIsRead(980) }},
		{"its smaps", false, true, func(pod *fakePod, h *harness) {
			h.g.smapsRead = func(pid int) {
				if pid != 980 {
					return
				}
				dir := filepath.Join(pod.proc, strconv.Itoa(pid))
				stat, err := os.ReadFile(filepath.Join(dir, "stat"))
				if err != nil {
					pod.t.Fatal(err)
				}
				pod.writeWhole(filepath.Join(dir, "stat"), strings.Replace(string(stat), ") S ", ") Z ", 1))
				if err := os.Remove(filepath.Join(dir, "smaps")); err != nil {
					pod.t.Fatal(err)
				}
				if err := os.Mkdir(filepath.Join(dir, "smaps"), 0o755); err != nil {
					pod.t.Fatal(err)
				}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			pod.add(
				agent(gib),
				fakeProcess{pid: 980, ppid: 100, args: []string{"python3", "pool.py"}, anon: 600 * mib, unreadableExe: tc.unreadableExe},
				fakeProcess{pid: 981, ppid: 100, args: []string{"python3", "grow.py"}, anon: 500 * mib},
			)
			h := newHarness(t, pod, protect("tester", 100))
			tc.exits(pod, h)
			a, err := h.g.assess(h.clock.Now(), readAgain{})
			if err != nil {
				t.Fatal(err)
			}
			if unread := h.log.with("unread"); len(unread) != 0 {
				t.Fatalf("the guard logged %q for a process that exited while it was read", unread)
			}
			if err, unread := a.table.unread[980]; unread {
				t.Fatalf("pid 980 counts unread (%v), want it left out", err)
			}
			if _, listed := a.table.Get(980); listed != tc.listed {
				t.Fatalf("pid 980 listed %v, want %v", listed, tc.listed)
			}
			var endable []int
			for _, c := range a.endable {
				endable = append(endable, c.PID)
			}
			if !slices.Equal(endable, []int{981}) {
				t.Fatalf("the processes the guard may end are %v, want 981 alone", endable)
			}
		})
	}
}

// A kill the kernel refuses for a reason other than the process having ended is logged once, and
// the process counts unread from then on: the guard ends the next largest at its next reading and
// never tries the refused process again, rather than picking it at every reading.
func TestMemoryGuardMovesToTheNextLargestWhenAKillFails(t *testing.T) {
	pod := newFakePod(t)
	pod.add(
		agent(2*gib),
		fakeProcess{pid: 1000, ppid: 100, args: []string{"python3", "held.py"}, anon: gib},
		fakeProcess{pid: 1001, ppid: 100, args: []string{"python3", "grow.py"}, anon: 600 * mib},
	)
	pod.setAnon(3800 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.killErr = func(pid int) error {
		if pid == 1000 {
			return os.NewSyscallError("pidfd_send_signal", syscall.EPERM)
		}
		return nil
	}
	h.signal.onKill = exitFreeing(pod, 600*mib)
	h.run()
	h.requireKilled()
	want := []string{"launcher: memory guard: kill failed pid=1000 reason=pidfd_send_signal: " + syscall.EPERM.Error()}
	if got := h.log.with("kill failed"); !slices.Equal(got, want) {
		t.Fatalf("the kill failed lines are %q, want %q", got, want)
	}
	if held := h.signal.held(); held != 0 {
		t.Fatalf("the guard still holds %d processes after a failed kill", held)
	}

	h.tick()
	h.requireKilled(1001)
	// The kill took the reading below the mark; the next rise finds nothing it may end but the
	// refused process, which counts under unread.
	h.tick()
	pod.setAnon(3800 * mib)
	h.tick()
	h.tick()
	h.requireKilled(1001)
	if got := h.signal.attempts(); !slices.Equal(got, []int{1000, 1001}) {
		t.Fatalf("the guard tried to kill %v, want 1000 once and then 1001", got)
	}
	if got := h.log.with("kill failed"); len(got) != 1 {
		t.Fatalf("the kill failed lines are %q, want one", got)
	}
	if got := h.log.with("unread"); len(got) != 0 {
		t.Fatalf("the refused process was logged unread as well: %q", got)
	}
	stopped := fmt.Sprintf("launcher: memory guard: stopped for this rise reason=nothing to end reading=%d endable=0 protected=%d unread=%d unheld=%d limit=%d left_out=0 unread_processes=1000:%d",
		3800*mib, 2*gib, gib, 3800*mib-3*gib, podLimit, gib)
	if got := h.log.with("stopped"); !slices.Equal(got, []string{stopped}) {
		t.Fatalf("the stopped lines are %q, want %q", got, stopped)
	}
}

func TestMemoryGuardReadingAllocatesNothing(t *testing.T) {
	pod := newFakePod(t)
	h := newHarness(t, pod, nil)
	if _, _, reason := h.g.sample(); reason != "" {
		t.Fatal(reason)
	}
	allocs := testing.AllocsPerRun(100, func() {
		if _, _, reason := h.g.sample(); reason != "" {
			t.Fatal(reason)
		}
	})
	if allocs != 0 {
		t.Fatalf("a reading allocates %v times, want none", allocs)
	}
}

// The pidfd kill itself, on a real process: it holds the process, ends it with SIGKILL, and says
// when it has exited.
func TestMemoryGuardPidfdKillEndsTheProcessItHolds(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the pidfd kill is Linux's")
	}
	cmd := exec.Command("sleep", "600")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	reaped := false
	t.Cleanup(func() {
		if !reaped {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	h, err := defaultSignal().Open(cmd.Process.Pid)
	if err != nil {
		t.Fatalf("pidfd_open: %v", err)
	}
	defer h.Close()
	if h.Exited() {
		t.Fatal("a running process reads as exited")
	}
	if err := h.Kill(); err != nil {
		t.Fatalf("pidfd_send_signal: %v", err)
	}
	testwait.Eventually(t, "the pidfd to read as exited", h.Exited)
	err = cmd.Wait()
	reaped = true
	if status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
		t.Fatalf("the process ended with %v, want SIGKILL", err)
	}
}

// At an urgent reading at the mark in a stay with history, the read-on after the first kill does
// not end for urgency a fork whose parent's size covers its own: it ranks at nothing (INFRA-3531
// R1 of spec version 43, "a fork that ranks at nothing does not"). The run is r3's (the case
// of TestMemoryGuardEndsAGrowerBeforeTheSleepingForksOfAParentThatRunItsProgram), with three
// more sleeping forks of pid 700, pids 704 to 706, started with the six growers after the band's
// last reading. The search reads the growers first, the highest pid first, and one of them before
// the first kill; the read-on reads the other five and the three forks, ends the five, and leaves
// the forks, each reporting its parent's block as its own.
func TestMemoryGuardReadsOnPastTheLateForksOfAParentAndEndsOnlyTheGrowersForUrgency(t *testing.T) {
	replayLatepool(t, latepoolRun{
		name: "r3 with three late forks",
		band: []replayReading{{7574, 0}, {7974, 102 * time.Millisecond}, {8379, 101 * time.Millisecond},
			{8390, 100 * time.Millisecond}, {8390, 101 * time.Millisecond}, {8390, 101 * time.Millisecond},
			{8434, 151 * time.Millisecond}, {8434, 102 * time.Millisecond}, {8434, 103 * time.Millisecond},
			{8438, 102 * time.Millisecond}, {8438, 101 * time.Millisecond}, {8438, 102 * time.Millisecond}},
		forksAt:        6,
		lateForks:      true,
		mark:           replayReading{9252, 101 * time.Millisecond},
		stall:          50 * time.Millisecond,
		perRead:        22 * time.Millisecond,
		withinInterval: true,
		grown:          []uint64{64},
		newRead:        "9:6",
		atMark:         6,
		want: []endedChoice{
			{805, "new", "search", 0}, {804, "urgent", "search", 0}, {803, "urgent", "search", 0},
			{802, "urgent", "search", 0}, {801, "urgent", "search", 0}, {800, "urgent", "search", 0},
		},
	})
}

// At an urgent reading at the mark in a stay with history, the read-on after the first kill reads
// the held processes new to the stay that no read at the mark reached, and ends each that holds
// memory of its own (INFRA-3531 R1 of spec version 43). Pid 700 holds its block through the
// band's three readings, so the stay has history; six growers, pids 800 to 805, python3 grow.py,
// start before the band's last reading, which reads each once at 8 MiB of its own. Each then
// takes a 64 MiB step, and the reading at the mark, 92.53%, is at or above the urgent share. It
// spends 50 ms before the guard reads anything and each smaps read before the first kill takes
// 22 ms, so the reads again read pid 805 alone and end it, the half interval passed; the read-on
// then reads pids 804 to 800 and ends each at that reading.
func TestMemoryGuardReadsOnThroughTheHeldNewProcessesNoReadAtTheMarkReached(t *testing.T) {
	at := func(hundredths uint64) uint64 { return podLimit / 10000 * hundredths >> 10 << 10 }
	pod := newFakePod(t)
	parent := fakeProcess{pid: 700, ppid: 100, start: 5000, exe: "/usr/bin/python3.13", args: latepoolArgs, anon: latepoolBlock - 40*mib}
	pod.add(agent(podLimit/4), parent)
	pod.setAnon(at(7600))
	h := newHarness(t, pod, protect("tester", 100))
	stall, perRead := slowMark(h)
	exit := exitFreeing(pod, 0)
	h.signal.onKill = func(pid int) bool {
		// The reads after a kill cost nothing, as replayLatepool's do.
		perRead.Store(0)
		return exit(pid)
	}
	h.run()
	growers := make([]*fakeProcess, 6)
	for i, r := range []uint64{8000, 8400, 8440} {
		if i == 0 {
			pod.resize(&parent, latepoolBlock)
		}
		if i == 2 {
			for j := range growers {
				growers[j] = &fakeProcess{pid: 800 + j, ppid: 700, start: uint64(6000 + j), exe: "/usr/bin/python3.13", args: growArgs, anon: 8 * mib}
				pod.add(*growers[j])
			}
		}
		pod.setAnon(at(r))
		h.tick()
	}
	h.requireKilled()
	for j, g := range growers {
		pod.resize(g, uint64(72+j)*mib)
	}
	pod.setAnon(at(9253))
	stall.Store(int64(50 * time.Millisecond))
	perRead.Store(int64(22 * time.Millisecond))
	h.tick()
	want := []endedChoice{
		{805, "grew", "reread", 0}, {804, "urgent", "reread", 0}, {803, "urgent", "reread", 0},
		{802, "urgent", "reread", 0}, {801, "urgent", "reread", 0}, {800, "urgent", "reread", 0},
	}
	if got := endedChoices(h); !slices.Equal(got, want) {
		t.Fatalf("at the urgent reading at the mark the guard ended %+v, want %+v; the log:\n%s", got, want, strings.Join(h.log.all(), "\n"))
	}
}

// The read-on after the first kill of an urgent reading at the mark reads the held processes new
// to the stay with memory of their own before the held forks that ranked at nothing at their band
// read, as the decision's reads do, so the forks' reads do not spend the interval before a grower
// is read (INFRA-3531 R1 of spec versions 38 and 43). As in
// TestMemoryGuardReadsOnThroughTheHeldNewProcessesNoReadAtTheMarkReached, six growers, pids 800
// to 805, are read once at the band's last reading at 8 MiB of their own, and so are three newer
// sleeping forks of pid 700, pids 806 to 808, which run its program and report its block. The
// reading at the mark, 92.53%, spends 50 ms before the guard reads anything, and every smaps read
// at it takes 22 ms, those of the read-on too. The reads again read pid 700, grown in the band,
// and pid 805, and end pid 805, 94 ms after the reading; the read-on reads pid 804, begun before
// one interval, and ends it. A read-on that read the forks first read pid 808 there and ended no
// grower beside pid 805.
func TestMemoryGuardReadsOnTheHeldNewProcessesBeforeTheHeldForks(t *testing.T) {
	at := func(hundredths uint64) uint64 { return podLimit / 10000 * hundredths >> 10 << 10 }
	pod := newFakePod(t)
	parent := fakeProcess{pid: 700, ppid: 100, start: 5000, exe: "/usr/bin/python3.13", args: latepoolArgs, anon: latepoolBlock - 40*mib}
	pod.add(agent(podLimit/4), parent)
	pod.setAnon(at(7600))
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	stall, perRead := slowMark(h)
	h.run()
	growers := make([]*fakeProcess, 6)
	for i, r := range []uint64{8000, 8400, 8440} {
		if i == 0 {
			pod.resize(&parent, latepoolBlock)
		}
		if i == 2 {
			for j := range growers {
				growers[j] = &fakeProcess{pid: 800 + j, ppid: 700, start: uint64(6000 + j), exe: "/usr/bin/python3.13", args: growArgs, anon: 8 * mib}
				pod.add(*growers[j])
			}
			for j := range 3 {
				pod.add(fakeProcess{pid: 806 + j, ppid: 700, start: uint64(6100 + j), exe: "/usr/bin/python3.13", args: latepoolArgs, anon: latepoolBlock})
			}
		}
		pod.setAnon(at(r))
		h.tick()
	}
	h.requireKilled()
	for j, g := range growers {
		pod.resize(g, uint64(72+j)*mib)
	}
	pod.setAnon(at(9253))
	stall.Store(int64(50 * time.Millisecond))
	perRead.Store(int64(22 * time.Millisecond))
	h.tick()
	want := []endedChoice{{805, "grew", "reread", 0}, {804, "urgent", "reread", 0}}
	if got := endedChoices(h); !slices.Equal(got, want) {
		t.Fatalf("at the urgent reading at the mark the guard ended %+v, want %+v; the log:\n%s", got, want, strings.Join(h.log.all(), "\n"))
	}
}

// At an urgent reading at the mark in a stay with history, the guard ends for urgency every
// grower and every process new to the stay with memory of its own, and not a fork new to the stay
// whose parent's size covers its own: it ranks at nothing (INFRA-3531 R1 of spec version 43, "a
// fork that ranks at nothing does not"). Pid 700, python3 latepool, holds its block through the
// band and grows 40 MiB at each of its readings, so the stay has history and pid 700 grew over the
// window. Before the band's last reading six growers start, pids 800 to 805, at 8 MiB each, and
// three sleeping forks of pid 700, pids 806 to 808, which run its program and report its block as
// their own. Each grower then takes a 64 MiB step, and the reading at the mark is 92.53%. The reads
// cost nothing, so the guard reads every process at that reading: it ends pid 700 and the six
// growers, and leaves the three forks.
func TestMemoryGuardEndsForUrgencyNoForkThatRanksAtNothingInAStayWithHistory(t *testing.T) {
	at := func(hundredths uint64) uint64 { return podLimit / 10000 * hundredths >> 10 << 10 }
	pod := newFakePod(t)
	parent := fakeProcess{pid: 700, ppid: 100, start: 5000, exe: "/usr/bin/python3.13", args: latepoolArgs, anon: latepoolBlock - 160*mib}
	pod.add(agent(podLimit/4), parent)
	pod.setAnon(at(7600))
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	h.run()
	growers := make([]*fakeProcess, 6)
	for i, r := range []uint64{8000, 8400, 8440} {
		pod.resize(&parent, parent.anon+40*mib)
		if i == 2 {
			for j := range growers {
				growers[j] = &fakeProcess{pid: 800 + j, ppid: 700, start: uint64(6000 + j), exe: "/usr/bin/python3.13", args: growArgs, anon: 8 * mib}
				pod.add(*growers[j])
			}
			for j := range 3 {
				pod.add(fakeProcess{pid: 806 + j, ppid: 700, start: uint64(6100 + j), exe: "/usr/bin/python3.13", args: latepoolArgs, anon: latepoolBlock})
			}
		}
		pod.setAnon(at(r))
		h.tick()
	}
	h.requireKilled()
	pod.resize(&parent, parent.anon+40*mib)
	for j, g := range growers {
		pod.resize(g, uint64(72+j)*mib)
	}
	pod.setAnon(at(9253))
	h.tick()
	killed := h.signal.kills()
	for _, pid := range []int{700, 800, 801, 802, 803, 804, 805} {
		if !slices.Contains(killed, pid) {
			t.Fatalf("at the urgent reading at the mark the guard killed %v, want pid %d among them; the log:\n%s", killed, pid, strings.Join(h.log.all(), "\n"))
		}
	}
	for _, pid := range []int{806, 807, 808} {
		if slices.Contains(killed, pid) {
			t.Fatalf("at the urgent reading at the mark the guard killed %v, the fork %d among them, which ranks at nothing; the log:\n%s", killed, pid, strings.Join(h.log.all(), "\n"))
		}
	}
}

// The tester's probe run r17 at 41d4f45b under gVisor at 4 GiB (r17.log, the controller pod's
// latepool shape): an agent, protected, a parent of a 2.4 GB block read across the band, three
// sleeping forks of it and six growers. Its kills at 86.60% and 89.96% each ended one grower; its
// next two readings, 90.92%, showed that run's guard nothing grown since the kill; and at the next,
// 95.16%, at or above the urgent share, the guard read every process for 205 ms before it ended the
// four growers left, and the reading came 12.3 MiB from the 4 GiB kill point. At an urgent reading
// after a kill every process the guard already knows grew since the previous kill ends before the
// guard reads the other processes for that reading (INFRA-3531 R1 of spec version 43, verification
// version 36). The replay keeps r17's readings and steps. A process's size as of a kill is the
// lowest of its reads from its last read before the kill's reading up to the decision's read
// (INFRA-3368's architect's decision of 2026-11-20), and the growers step after their reads at
// 86.60% and before the reading at 89.96%: at the first reading at 90.92% they have grown since
// that kill, and the guard goes on and ends a third grower; the second shows nothing grown since.
// The three growers left then step, so the urgent reading at 95.16% holds three growers the guard
// knows. Here every smaps read at the urgent reading takes 25 ms, and a fork of the parent started
// since the reading before is listed there: the guard reads again first the processes it read at
// the reading before, in the order that reading ranked them, the growers first, and sends each
// grower's kill right after its own read, before it reads the parent or a fork and before it lists
// the processes; every grower alive at that reading ends at it, and no fork and not the parent.
func TestMemoryGuardEndsAtAnUrgentReadingAfterAKillEachGrowerItKnowsAsItReadsItBeforeTheFullRead(t *testing.T) {
	const perRead = 25 * time.Millisecond
	at := func(hundredths uint64) uint64 { return podLimit / 10000 * hundredths >> 10 << 10 }
	pod := newFakePod(t)
	parent := fakeProcess{pid: 700, ppid: 100, start: 5000, exe: "/usr/bin/python3.13", args: latepoolArgs, anon: latepoolBlock - 40*mib}
	pod.add(agent(gib), parent)
	pod.setAnon(at(7600))
	var h *harness
	var mu sync.Mutex
	// smaps are the smaps reads of the guard's loop, and listings its calls of the classifier, one
	// for each listing of the processes, each with the kills sent before it.
	var smaps, listings []guardRead
	record := func(to *[]guardRead, pid int) {
		r := guardRead{pid: pid, at: h.clock.Now(), kills: int(h.signal.sent.Load())}
		mu.Lock()
		defer mu.Unlock()
		*to = append(*to, r)
	}
	classify := protect("tester", 100)
	h = newHarness(t, pod, func(t *Table) map[int]Class {
		record(&listings, 0)
		return classify(t)
	})
	h.signal.onKill = exitFreeing(pod, 0)
	h.g.smapsRead = func(pid int) { record(&smaps, pid) }
	_, slow := slowMark(h)
	h.run()
	for i, r := range []uint64{8000, 8400, 8440} {
		if i == 0 {
			for j := range 3 {
				pod.add(fakeProcess{pid: 701 + j, ppid: 700, start: uint64(5100 + 100*j), exe: "/usr/bin/python3.13", args: latepoolArgs, anon: latepoolBlock})
			}
			pod.resize(&parent, latepoolBlock)
		}
		pod.setAnon(at(r))
		h.tick()
	}
	h.requireKilled()
	growers := make([]*fakeProcess, 6)
	for i := range growers {
		growers[i] = &fakeProcess{pid: 800 + i, ppid: 700, start: uint64(6000 + i), exe: "/usr/bin/python3.13", args: growArgs, anon: uint64(64+i) * mib}
		pod.add(*growers[i])
	}
	// step has each grower that lives take its next 64 MiB step.
	step := func() {
		killed := h.signal.kills()
		for _, g := range growers {
			if !slices.Contains(killed, g.pid) {
				pod.resize(g, g.anon+64*mib)
			}
		}
	}
	pod.setAnon(at(8660))
	h.tick()
	h.requireKilled(805)
	step()
	pod.setAnon(at(8996))
	h.tick()
	h.requireKilled(805, 804)
	for range 2 {
		pod.setAnon(at(9092))
		h.tick()
		h.requireKilled(805, 804, 803)
	}
	step()
	pod.add(fakeProcess{pid: 704, ppid: 700, start: 7000, exe: "/usr/bin/python3.13", args: latepoolArgs, anon: latepoolBlock})
	pod.setAnon(at(9516))
	slow.Store(int64(perRead))
	urgentAt := h.clock.Now().Add(h.pending.d)
	h.tick()
	slow.Store(0)
	log := strings.Join(h.log.all(), "\n")
	mu.Lock()
	// The reads and the listings of the urgent reading.
	beforeIt := func(r guardRead) bool { return r.at.Before(urgentAt) }
	reads, listed := slices.DeleteFunc(slices.Clone(smaps), beforeIt), slices.DeleteFunc(slices.Clone(listings), beforeIt)
	mu.Unlock()
	var shown []string
	for _, r := range reads {
		shown = append(shown, fmt.Sprintf("pid %d at +%s after %d kills", r.pid, r.at.Sub(urgentAt), r.kills))
	}
	kills := h.killed()
	before := len(kills)
	for i, k := range kills {
		if !k.At.Before(urgentAt) {
			before = i
			break
		}
	}
	var ended []int
	for _, k := range kills[before:] {
		ended = append(ended, k.PID)
	}
	slices.Sort(ended)
	if want := []int{800, 801, 802}; !slices.Equal(ended, want) {
		t.Fatalf("at the urgent reading the guard ended %v, want %v, every grower alive at it; the log:\n%s", ended, want, log)
	}
	// done is how many kills the guard has sent once every grower's kill at the urgent reading is.
	done := len(kills)
	for i, r := range reads {
		if r.pid < 800 {
			if r.kills < done {
				t.Fatalf("at the urgent reading the guard read pid %d's smaps with %d kills sent, before every grower's kill; its smaps reads there: %s; the log:\n%s", r.pid, r.kills, strings.Join(shown, ", "), log)
			}
			continue
		}
		k := slices.IndexFunc(kills, func(k Kill) bool { return k.PID == r.pid })
		if want := r.at.Add(perRead); !kills[k].At.Equal(want) {
			t.Fatalf("pid %d's kill went +%s after the urgent reading, want +%s, right after its read; its smaps reads there: %s; the log:\n%s", r.pid, kills[k].At.Sub(urgentAt), want.Sub(urgentAt), strings.Join(shown, ", "), log)
		}
		if i+1 < len(reads) && reads[i+1].kills <= k {
			t.Fatalf("the guard read pid %d's smaps before it sent pid %d's kill; its smaps reads there: %s", reads[i+1].pid, r.pid, strings.Join(shown, ", "))
		}
	}
	for _, r := range listed {
		if r.kills < done {
			t.Fatalf("at the urgent reading the guard listed the processes at +%s with %d kills sent, before every grower's kill; the log:\n%s", r.at.Sub(urgentAt), r.kills, log)
		}
	}
	if !slices.ContainsFunc(reads, func(r guardRead) bool { return r.pid == 704 }) {
		t.Fatalf("at the urgent reading the guard did not read pid 704, the fork started since the reading before; its smaps reads there: %s", strings.Join(shown, ", "))
	}
	for _, pid := range h.signal.kills() {
		if pid < 800 {
			t.Fatalf("the guard ended pid %d, the parent or a fork, while the growers lived; the log:\n%s", pid, log)
		}
	}
	want := []endedChoice{
		{805, "new", "search", 0}, {804, "grew", "reading", 0}, {803, "grew", "reading", 0},
		{802, "grew", "reading", 0}, {801, "urgent", "reading", 0}, {800, "urgent", "reading", 0},
	}
	if got := endedChoices(h); !slices.Equal(got, want) {
		t.Fatalf("the guard ended %+v, want %+v; the log:\n%s", got, want, log)
	}
}

// Every kill of a reading is sent before the guard reads the cgroup's counter for that reading,
// which costs about 18 ms under gVisor (reportKills), and a test sees that order through the hook
// on the counter read (counterRead), as it sees the smaps reads through theirs (INFRA-3531 R1 of
// spec version 43, verification version 36). The pod has lateGrowersAtTheMark's shape: an agent,
// a parent of a 2.4 GB block and its three sleeping forks read across the band, and six growers
// started after the band's last reading. At the first reading at the mark, 92.53%, at or above
// the urgent share, with each smaps read taking 22 ms, the guard ends pid 805 by the new tier and
// pid 804 beside it by the urgent rule, and reads on to end pids 803 and 802 (readOn). At the next
// reading, 93.00%, pids 801 and 800 have grown since that kill: the guard reads them again first
// and ends each as it reads it, before it lists the processes (endKnown), pid 801 by the new tier,
// since the reading at the mark first read it after its kill, and pid 800 by the urgent rule. At
// both readings the counter is read only once the last kill is sent; a guard that read it in
// endUrgent, before the urgent kills, would read it between the kills of the reading at the mark.
func TestMemoryGuardReadsTheCounterOfAnUrgentReadingOnlyAfterItsLastKillAtTheMarkAndInTheWait(t *testing.T) {
	at := func(hundredths uint64) uint64 { return podLimit / 10000 * hundredths >> 10 << 10 }
	pod := newFakePod(t)
	parent := fakeProcess{pid: 700, ppid: 100, start: 5000, exe: "/usr/bin/python3.13", args: latepoolArgs, anon: latepoolBlock - 40*mib}
	pod.add(agent(podLimit/4), parent)
	pod.setAnon(at(7600))
	var mu sync.Mutex
	// readings are the events of each reading in order: its listings of the processes (the
	// classifier's calls), its smaps reads, its kills (the signal's) and its counter reads.
	var readings [][]string
	note := func(event string) {
		mu.Lock()
		defer mu.Unlock()
		readings[len(readings)-1] = append(readings[len(readings)-1], event)
	}
	classify := protect("tester", 100)
	h := newHarness(t, pod, func(t *Table) map[int]Class {
		note("list")
		return classify(t)
	})
	exit := exitFreeing(pod, 0)
	h.signal.onKill = func(pid int) bool {
		note("kill " + strconv.Itoa(pid))
		return exit(pid)
	}
	h.g.counterRead = func() { note("counter") }
	h.g.smapsRead = func(pid int) { note("read " + strconv.Itoa(pid)) }
	_, perRead := slowMark(h)
	slow := h.g.observe
	h.g.observe = func(now time.Time, reading, limit uint64) {
		mu.Lock()
		readings = append(readings, nil)
		mu.Unlock()
		slow(now, reading, limit)
	}
	h.run()
	for i, r := range []uint64{8000, 8400, 8440} {
		if i == 0 {
			for j := range 3 {
				pod.add(fakeProcess{pid: 701 + j, ppid: 700, start: uint64(5100 + 100*j), exe: "/usr/bin/python3.13", args: latepoolArgs, anon: latepoolBlock})
			}
			pod.resize(&parent, latepoolBlock)
		}
		pod.setAnon(at(r))
		h.tick()
	}
	h.requireKilled()
	growers := make([]*fakeProcess, 6)
	for i := range growers {
		growers[i] = &fakeProcess{pid: 800 + i, ppid: 700, start: uint64(6000 + i), exe: "/usr/bin/python3.13", args: growArgs, anon: uint64(64+i) * mib}
		pod.add(*growers[i])
	}
	pod.setAnon(at(9253))
	perRead.Store(int64(22 * time.Millisecond))
	h.tick()
	perRead.Store(0)
	h.requireKilled(805, 804, 803, 802)
	for _, g := range growers[:2] {
		pod.resize(g, g.anon+64*mib)
	}
	pod.setAnon(at(9300))
	h.tick()
	h.requireKilled(805, 804, 803, 802, 801, 800)
	mu.Lock()
	events := slices.Clone(readings)
	mu.Unlock()
	for i, reading := range events {
		counted := false
		for _, e := range reading {
			switch {
			case e == "counter":
				counted = true
			case counted && strings.HasPrefix(e, "kill "):
				t.Fatalf("at reading %d the guard sent the %s after it read the counter for that reading; that reading's events: %q", i+1, e, reading)
			}
		}
	}
	// inOrder is whether want are events of got in that order, other events between them.
	inOrder := func(got, want []string) bool {
		for _, e := range got {
			if len(want) > 0 && e == want[0] {
				want = want[1:]
			}
		}
		return len(want) == 0
	}
	if want := []string{"kill 805", "kill 804", "read 803", "kill 803", "read 802", "kill 802", "counter"}; !inOrder(events[4], want) {
		t.Fatalf("the reading at the mark's events are %q, want %q among them in that order: the read-on's kills after the first two", events[4], want)
	}
	if want := []string{"read 801", "kill 801", "read 800", "kill 800", "list", "counter"}; !inOrder(events[5], want) {
		t.Fatalf("the urgent reading of the wait's events are %q, want %q among them in that order: the early kills before the listing", events[5], want)
	}
	want := []endedChoice{
		{805, "new", "search", 0}, {804, "urgent", "search", 0}, {803, "urgent", "search", 0}, {802, "urgent", "search", 0},
		{801, "new", "reading", 0}, {800, "urgent", "reading", 0},
	}
	if got := endedChoices(h); !slices.Equal(got, want) {
		t.Fatalf("the guard ended %+v, want %+v; the log:\n%s", got, want, strings.Join(h.log.all(), "\n"))
	}
}

// At an urgent reading of the wait after a kill, the guard ends no process it read at the reading
// before that grew since the kill where the processes it may end hold less than the floor between
// them: ending one would free too little to matter, and the reads again before the full read take
// the floor as the full read does (INFRA-3531 R1 of spec version 43; c-choice's "where the
// processes it may end hold at least the floor share between them"). The agent, protected, holds
// 2.5 GiB; pid 300, python3 grow.py of 300 MiB, and pid 301, python3 grow.py of 150 MiB, grow
// through the band, together above the floor of 409.6 MiB. The reading at the mark ends pid 300.
// At the next reading, at or above the urgent share, the agent's own growth has taken the pod
// up, and pid 301, the one process left that the guard may end, has grown 20 MiB since the kill:
// it holds 170 MiB, under the floor, and is not ended.
func TestMemoryGuardEndsNoKnownGrowerAtAnUrgentReadingOfTheWaitUnderTheFloor(t *testing.T) {
	pod := newFakePod(t)
	ag := agent(2560 * mib)
	big := fakeProcess{pid: 300, ppid: 100, start: 5000, args: []string{"python3", "grow.py"}, anon: 260 * mib}
	small := fakeProcess{pid: 301, ppid: 100, start: 5100, args: []string{"python3", "grow.py"}, anon: 120 * mib}
	pod.add(ag, big, small)
	pod.setAnon(3100 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	h.run()
	for i, r := range []uint64{3200, 3300, 3400} {
		pod.resize(&big, big.anon+uint64(10+i*5)*mib)
		pod.resize(&small, small.anon+10*mib)
		pod.setAnon(r * mib)
		h.tick()
	}
	h.requireKilled()
	pod.resize(&big, big.anon+10*mib)
	pod.setAnon(3500 * mib)
	h.tick()
	h.requireKilled(300)
	pod.resize(&ag, 3400*mib)
	pod.resize(&small, small.anon+20*mib)
	pod.setAnon(3850 * mib)
	h.tick()
	h.requireKilled(300)
}

// At an urgent reading of the wait, the reads again before the full read (endKnown) are the full
// read's reads of those processes: the guard reads each process's smaps once at that reading,
// whether or not the reads again sent a kill (INFRA-3531 R1 of spec version 43). A 2.4 GB
// parent's smaps read costs tens of milliseconds under gVisor, and the full read comes before the
// kills the urgent rule adds. The pod is r17's at 41d4f45b, as in
// TestMemoryGuardEndsAtAnUrgentReadingAfterAKillEachGrowerItKnowsAsItReadsItBeforeTheFullRead: an
// agent, a parent of a 2.4 GB block, three sleeping forks of it and six growers; the kills at
// 86.60% and 89.96% end two growers. A process's size as of a kill is the lowest of its reads from
// its last read before the kill's reading up to the decision's read (INFRA-3368's architect's
// decision of 2026-11-20), so the growers' step after their reads at 86.60% and before the reading
// at 89.96% is growth since that kill: the first reading at 90.92% ends a third grower, and the
// second shows nothing grown since. At the urgent reading, 95.16%, the three growers left have
// taken a step, and the reads again end each before the full read. No smaps is read twice there.
func TestMemoryGuardReadsEachProcessOnceAtAnUrgentReadingOfTheWait(t *testing.T) {
	at := func(hundredths uint64) uint64 { return podLimit / 10000 * hundredths >> 10 << 10 }
	pod := newFakePod(t)
	parent := fakeProcess{pid: 700, ppid: 100, start: 5000, exe: "/usr/bin/python3.13", args: latepoolArgs, anon: latepoolBlock - 40*mib}
	pod.add(agent(gib), parent)
	pod.setAnon(at(7600))
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	var mu sync.Mutex
	var reads []guardRead
	h.g.smapsRead = func(pid int) {
		mu.Lock()
		defer mu.Unlock()
		reads = append(reads, guardRead{pid: pid, at: h.clock.Now()})
	}
	h.run()
	for i, r := range []uint64{8000, 8400, 8440} {
		if i == 0 {
			for j := range 3 {
				pod.add(fakeProcess{pid: 701 + j, ppid: 700, start: uint64(5100 + 100*j), exe: "/usr/bin/python3.13", args: latepoolArgs, anon: latepoolBlock})
			}
			pod.resize(&parent, latepoolBlock)
		}
		pod.setAnon(at(r))
		h.tick()
	}
	growers := make([]*fakeProcess, 6)
	for i := range growers {
		growers[i] = &fakeProcess{pid: 800 + i, ppid: 700, start: uint64(6000 + i), exe: "/usr/bin/python3.13", args: growArgs, anon: uint64(64+i) * mib}
		pod.add(*growers[i])
	}
	step := func() {
		killed := h.signal.kills()
		for _, g := range growers {
			if !slices.Contains(killed, g.pid) {
				pod.resize(g, g.anon+64*mib)
			}
		}
	}
	pod.setAnon(at(8660))
	h.tick()
	step()
	pod.setAnon(at(8996))
	h.tick()
	for range 2 {
		pod.setAnon(at(9092))
		h.tick()
		h.requireKilled(805, 804, 803)
	}
	step()
	pod.setAnon(at(9516))
	urgentAt := h.clock.Now().Add(h.pending.d)
	h.tick()
	h.requireKilled(805, 804, 803, 802, 801, 800)
	mu.Lock()
	defer mu.Unlock()
	seen := map[int]int{}
	for _, r := range reads {
		if !r.at.Before(urgentAt) {
			seen[r.pid]++
		}
	}
	for pid, n := range seen {
		if n > 1 {
			t.Fatalf("at the urgent reading of the wait the guard read pid %d's smaps %d times, want once; reads by pid: %v", pid, n, seen)
		}
	}
	for _, pid := range []int{700, 701, 702, 703} {
		if seen[pid] != 1 {
			t.Fatalf("at the urgent reading of the wait the guard read pid %d's smaps %d times, want once; reads by pid: %v", pid, seen[pid], seen)
		}
	}
}

// At a reading of the wait at or above the urgent share in a stay with history, a process new to
// the stay is a reason to go on only where it holds memory of its own: a fork whose parent's size
// covers its own ranks at nothing, and with nothing grown since the kill the guard ends nothing
// for it (INFRA-3531 R1 of spec version 43, verification version 36; urgentFirst). Pid 700, python3
// latepool, holds its block through the band; pid 800, python3 grow.py, grows 30 MiB at each band
// reading, and the reading at the mark, 87%, below the urgent share, ends it. At the next reading,
// 93%, at or above the urgent share, pid 701, a new fork of pid 700 that runs its program and
// reports its block as its own, is listed, and nothing has grown since the kill: the guard ends
// neither pid 700 nor the fork.
func TestMemoryGuardEndsNothingInTheWaitForANewForkThatRanksAtNothing(t *testing.T) {
	at := func(hundredths uint64) uint64 { return podLimit / 10000 * hundredths >> 10 << 10 }
	pod := newFakePod(t)
	parent := fakeProcess{pid: 700, ppid: 100, start: 5000, exe: "/usr/bin/python3.13", args: latepoolArgs, anon: latepoolBlock}
	grower := fakeProcess{pid: 800, ppid: 100, start: 6000, exe: "/usr/bin/python3.13", args: growArgs, anon: 200 * mib}
	pod.add(agent(gib), parent, grower)
	pod.setAnon(at(7800))
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	h.run()
	for _, r := range []uint64{8000, 8200, 8400} {
		pod.resize(&grower, grower.anon+30*mib)
		pod.setAnon(at(r))
		h.tick()
	}
	h.requireKilled()
	pod.resize(&grower, grower.anon+30*mib)
	pod.setAnon(at(8700))
	h.tick()
	h.requireKilled(800)
	pod.add(fakeProcess{pid: 701, ppid: 700, start: 7000, exe: "/usr/bin/python3.13", args: latepoolArgs, anon: latepoolBlock})
	pod.setAnon(at(9300))
	h.tick()
	h.requireKilled(800)
}

// The early kills of an urgent reading of the wait start the wait afresh, and growth since them is
// measured from each process's size as of them alone, not as of the kill before them: the lowest
// of its reads from its last read before their reading up to the decision's read, so a process
// that reading could not read keeps its last read before it (INFRA-3531 R1 of spec version 43, by
// INFRA-3368's architect's decision of 2026-11-20). Three growers, pids 300 to 302, pid 303,
// python3 worker.py of 500 MiB, and pid 304, python3 cache.py of 450 MiB, run beside the agent.
// The reading at the mark, 86%, ends pid 302, the largest grower, on the band's reads. Pid 304
// stepped 40 MiB before that reading and after the band's last one: its size as of that kill is
// 450 MiB, and its read after the kill is 490 MiB. Pid 303 then grows 50 MiB, and neither pid
// 303's smaps nor pid 304's can be read at the next reading, 93%, at or above the urgent share,
// whose reads again end pids 301 and 300. At 93.3%, pid 304 reads again at 490 MiB, its last read
// before the early kills' reading: it has not grown since them, and the guard ends nothing, where
// sizes kept as of the kill at the mark would end it. At 93.5%, pid 303 reads again at 550 MiB,
// 50 MiB above its last read before the early kills' reading: it has grown since them, and the
// guard ends it, and not pid 304, which has not.
func TestMemoryGuardMeasuresGrowthSinceEarlyKillsFromTheirReadingAlone(t *testing.T) {
	pod := newFakePod(t)
	growers := []*fakeProcess{
		{pid: 300, ppid: 100, start: 5000, args: []string{"python3", "grow.py"}, anon: 200 * mib},
		{pid: 301, ppid: 100, start: 5100, args: []string{"python3", "grow.py"}, anon: 250 * mib},
		{pid: 302, ppid: 100, start: 5200, args: []string{"python3", "grow.py"}, anon: 300 * mib},
	}
	worker := fakeProcess{pid: 303, ppid: 100, start: 5300, args: []string{"python3", "worker.py"}, anon: 500 * mib}
	cache := fakeProcess{pid: 304, ppid: 100, start: 5400, args: []string{"python3", "cache.py"}, anon: 450 * mib}
	pod.add(agent(2*gib), *growers[0], *growers[1], *growers[2], worker, cache)
	pod.setAnon(3100 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	h.run()
	grow := func(by uint64) {
		killed := h.signal.kills()
		for i, g := range growers {
			if !slices.Contains(killed, g.pid) {
				pod.resize(g, g.anon+by*uint64(i+1)*mib)
			}
		}
	}
	for _, r := range []uint64{3200, 3300, 3400} {
		grow(10)
		pod.setAnon(r * mib)
		h.tick()
	}
	h.requireKilled()
	grow(10)
	pod.resize(&cache, cache.anon+40*mib)
	pod.setAnon(3523 * mib)
	h.tick()
	h.requireKilled(302)
	grow(20)
	pod.resize(&worker, worker.anon+50*mib)
	worker.unreadableSmaps, cache.unreadableSmaps = true, true
	pod.add(worker, cache)
	pod.setAnon(3810 * mib)
	h.tick()
	if got := h.signal.kills(); len(got) != 3 || !slices.Contains(got, 300) || !slices.Contains(got, 301) {
		t.Fatalf("at the urgent reading of the wait the guard killed %v, want 302 then 301 and 300; the log:\n%s", got, strings.Join(h.log.all(), "\n"))
	}
	cache.unreadableSmaps = false
	pod.add(cache)
	pod.setAnon(3820 * mib)
	h.tick()
	if got := h.signal.kills(); len(got) != 3 {
		t.Fatalf("after the early kills the guard killed %v, want no more: pid 304 has not grown since its last read before their reading; the log:\n%s", got, strings.Join(h.log.all(), "\n"))
	}
	worker.unreadableSmaps = false
	pod.add(worker)
	pod.setAnon(3830 * mib)
	h.tick()
	if got := h.signal.kills(); !slices.Equal(got[3:], []int{303}) {
		t.Fatalf("after the early kills the guard killed %v, want 303 alone after them: pid 303 has grown 50 MiB since them, and pid 304 has not grown; the log:\n%s", got, strings.Join(h.log.all(), "\n"))
	}
}

// After the early kills of an urgent reading of the wait, the urgent rule still ends at that
// reading each process the reads again did not reach that it ends at an urgent reading: in a stay
// with history, a process new to the stay with memory of its own (INFRA-3531 R1 of spec version
// 43; endUrgent after endKnown). Pid 700, python3 latepool, holds its block through the band, and
// pid 800, python3 grow.py, grows at each band reading and pid 801 beside it at the last two. The
// reading at the mark, 87%, ends pid 800. At the next reading, 93%, at or above the urgent share,
// pid 801 has grown since the kill, and pid 900, python3 worker.py of 120 MiB, started since the
// reading before: the reads again end pid 801, and the urgent rule ends pid 900 at the same
// reading.
func TestMemoryGuardEndsForUrgencyAfterTheEarlyKillsWhatTheReadsAgainDidNotReach(t *testing.T) {
	at := func(hundredths uint64) uint64 { return podLimit / 10000 * hundredths >> 10 << 10 }
	pod := newFakePod(t)
	parent := fakeProcess{pid: 700, ppid: 100, start: 5000, exe: "/usr/bin/python3.13", args: latepoolArgs, anon: latepoolBlock}
	a := fakeProcess{pid: 800, ppid: 100, start: 6000, exe: "/usr/bin/python3.13", args: growArgs, anon: 200 * mib}
	b := fakeProcess{pid: 801, ppid: 100, start: 6100, exe: "/usr/bin/python3.13", args: growArgs, anon: 100 * mib}
	pod.add(agent(gib), parent, a, b)
	pod.setAnon(at(7800))
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	h.run()
	for i, r := range []uint64{8000, 8200, 8400} {
		pod.resize(&a, a.anon+40*mib)
		if i > 0 {
			pod.resize(&b, b.anon+10*mib)
		}
		pod.setAnon(at(r))
		h.tick()
	}
	h.requireKilled()
	pod.resize(&a, a.anon+40*mib)
	pod.setAnon(at(8700))
	h.tick()
	h.requireKilled(800)
	pod.resize(&b, b.anon+64*mib)
	pod.add(fakeProcess{pid: 900, ppid: 100, start: 7000, exe: "/usr/bin/python3.13", args: []string{"python3", "worker.py"}, anon: 120 * mib})
	pod.setAnon(at(9300))
	h.tick()
	h.requireKilled(800, 801, 900)
}

// At an urgent reading of the wait, the processes the guard reads again first are those it read
// at the reading before, a reading of the wait included, and not only those of the kill's own
// reading: a process first read after the kill that grew since is ended before the guard lists
// the processes (INFRA-3531 R1 of spec version 43, verification version 36; endKnown, lastRead).
// Pid 700, python3 latepool, holds its block through the band, and pid 800, python3 grow.py,
// grows at each band reading; the reading at the mark, 87%, ends it. Pid 801, python3 grow.py of
// 100 MiB, starts after that reading and is first read at the next, 88%, which ends nothing. At
// the reading after, 93%, at or above the urgent share, pid 801 has grown 64 MiB since its first
// read: the guard ends it before it lists the processes.
func TestMemoryGuardReadsFirstAtAnUrgentReadingWhatTheWaitsLastReadingRead(t *testing.T) {
	at := func(hundredths uint64) uint64 { return podLimit / 10000 * hundredths >> 10 << 10 }
	pod := newFakePod(t)
	parent := fakeProcess{pid: 700, ppid: 100, start: 5000, exe: "/usr/bin/python3.13", args: latepoolArgs, anon: latepoolBlock}
	a := fakeProcess{pid: 800, ppid: 100, start: 6000, exe: "/usr/bin/python3.13", args: growArgs, anon: 200 * mib}
	pod.add(agent(gib), parent, a)
	pod.setAnon(at(7800))
	var mu sync.Mutex
	var events []string
	note := func(e string) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, e)
	}
	classify := protect("tester", 100)
	h := newHarness(t, pod, func(t *Table) map[int]Class {
		note("list")
		return classify(t)
	})
	exit := exitFreeing(pod, 0)
	h.signal.onKill = func(pid int) bool {
		note("kill " + strconv.Itoa(pid))
		return exit(pid)
	}
	h.run()
	for _, r := range []uint64{8000, 8200, 8400} {
		pod.resize(&a, a.anon+40*mib)
		pod.setAnon(at(r))
		h.tick()
	}
	pod.resize(&a, a.anon+40*mib)
	pod.setAnon(at(8700))
	h.tick()
	h.requireKilled(800)
	b := fakeProcess{pid: 801, ppid: 100, start: 7000, exe: "/usr/bin/python3.13", args: growArgs, anon: 100 * mib}
	pod.add(b)
	pod.setAnon(at(8800))
	h.tick()
	h.requireKilled(800)
	pod.resize(&b, b.anon+64*mib)
	pod.setAnon(at(9300))
	mu.Lock()
	events = nil
	mu.Unlock()
	h.tick()
	h.requireKilled(800, 801)
	mu.Lock()
	defer mu.Unlock()
	if len(events) == 0 || events[0] != "kill 801" {
		t.Fatalf("at the urgent reading of the wait the guard's events are %q, want pid 801's kill before it lists the processes", events)
	}
}

// A process's size as of a kill, as INFRA-3531 R1 of spec version 43 asks for it by INFRA-3368's
// architect's decision of 2026-11-20
// (dispatch://INFRA-3531/comment/b3d48079-f88b-4b86-838b-dd06ccb53837), which follows the ruling on
// run r40 at 7512cc38 (dispatch://INFRA-3531/comment/0aa53120-89cf-498a-aac5-75d0727c9991), is the
// lowest of its reads of the program it runs now, from its last read that finished before the
// kill's reading up to the decision's read; where every read of it before the kill is of another
// program, it is 0; and only a process the guard never read before the kill takes its first read
// after it. It holds for the sizes as of the stay's first kill, which the order's third tier
// measures from, and as of the previous kill, which the go-on after a kill measures from. The two
// tests on heldGrowerUnreadAtTheMark and the replays of r40 and r31 below each fail where the guard
// keeps a read made after the step instead.

// heldGrowerUnreadAtTheMark runs the ruled case up to the first reading at the mark, and answers
// the harness. The probe's parent, pid 700, and its three sleeping forks hold the latepool block
// through the band. Three growers start before the band's last reading, which reads each once:
// pid 800 at 5 MiB, pid 801 at 25 MiB and pid 802 at 9 MiB. By the reading at the mark, 3600 MiB
// and below the urgent share, pid 801 has stepped to 89 MiB and pid 802 to 59 MiB. The guard reads
// the growers again, the newest first: its read of pid 802 fails, so pid 802 is out of the
// decision, and it ends pid 801, which grew the most. Pid 802 steps to 69 MiB between that kill and
// the guard's next read of it, the read of the assessment after the kill. So pid 802's latest read
// before the kill is the band's, 9 MiB, and the read after the kill is 69 MiB.
func heldGrowerUnreadAtTheMark(t *testing.T) *harness {
	t.Helper()
	pod := newFakePod(t)
	pod.add(agent(gib), fakeProcess{pid: 700, ppid: 100, start: 5000, exe: "/usr/bin/python3.13", args: latepoolArgs, anon: latepoolBlock})
	for j := range 3 {
		pod.add(fakeProcess{pid: 701 + j, ppid: 700, start: uint64(5100 + 100*j), exe: "/usr/bin/python3.13", args: latepoolArgs, anon: latepoolBlock})
	}
	pod.setAnon(3200 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	most := fakeProcess{pid: 801, ppid: 700, start: 6001, exe: "/usr/bin/python3.13", args: growArgs, anon: 25 * mib}
	late := fakeProcess{pid: 802, ppid: 700, start: 6002, exe: "/usr/bin/python3.13", args: growArgs, anon: 9 * mib}
	atMark := false
	h.g.smapsRead = func(pid int) {
		if pid != late.pid || !atMark {
			return
		}
		if h.signal.sent.Load() == 0 {
			// The read at the mark, before the kill, fails.
			late.unreadableSmaps = true
			pod.add(late)
		} else if late.unreadableSmaps {
			// The guard's next read of it, after the kill: its step lands first.
			late.unreadableSmaps = false
			pod.resize(&late, 69*mib)
		}
	}
	h.run()
	pod.setAnon(3250 * mib)
	h.tick()
	pod.add(fakeProcess{pid: 800, ppid: 700, start: 6000, exe: "/usr/bin/python3.13", args: growArgs, anon: 5 * mib}, most, late)
	pod.setAnon(3300 * mib)
	h.tick()
	h.requireKilled()

	pod.resize(&most, 89*mib)
	pod.resize(&late, 59*mib)
	pod.setAnon(3600 * mib)
	atMark = true
	h.tick()
	h.requireKilled(801)
	requireChosenBy(h, 801, "grew", "reread")
	requireNewRead(h, 801, "2:2")
	return h
}

// The ruled case, for the order's third tier (INFRA-3531 R1 of spec version 43: "a grower whose
// steps fall between the reads after a kill ... still ranks before a process that never grew"). At
// the reading at the mark the guard's read of pid 802 fails and it ends pid 801; pid 802 steps from
// 59 to 69 MiB before its read after that kill (heldGrowerUnreadAtTheMark). The next reading comes
// 250 ms later, as a throttled pod's do, and has fallen, 3550 MiB, still above the mark: pid 802
// has not grown over the window, which no longer holds its band read, nor since that read after
// the kill, and it is not new to the stay. Its latest read before the stay's first kill is the
// band's, 9 MiB: it has grown 60 MiB since that kill, and the guard ends it, by that tier, and not
// the parent, pid 700, which never grew, by rule=largest. At 83d6a910 the guard kept the read after
// the kill, 69 MiB, as pid 802's size as of the stay's first kill and ended the parent.
func TestMemoryGuardRanksAGrowerWhoseReadAtTheMarkFailedByItsGrowthSinceTheStaysFirstKill(t *testing.T) {
	h := heldGrowerUnreadAtTheMark(t)
	h.pod.setAnon(3550 * mib)
	h.tickAfter(150 * time.Millisecond)
	h.requireKilled(801, 802)
	requireChosenBy(h, 802, "grew-since-kill", "reading")
}

// The ruled case, for the go-on after a kill (INFRA-3531 R1 of spec version 43: "where the reading
// has not fallen below the reading at the kill, it ends the next process in the same order at once,
// but only while a process it may end has grown since the previous kill of this rise"). At the
// reading at the mark the guard's read of pid 802 fails and it ends pid 801, which exits; pid 802
// steps from 59 to 69 MiB before its read after that kill (heldGrowerUnreadAtTheMark). The next
// reading, 100 ms later, is 3620 MiB, not fallen and below the urgent share, and nothing else has
// grown. Pid 802's latest read before the kill is the band's, 9 MiB: it has grown 60 MiB since the
// kill, so the guard goes on at that reading and ends it. At 83d6a910 the guard kept the read
// after the kill, 69 MiB, as pid 802's size as of the kill, saw nothing grown and ended nothing.
func TestMemoryGuardGoesOnAfterAKillForAGrowerWhoseReadAtTheMarkFailed(t *testing.T) {
	h := heldGrowerUnreadAtTheMark(t)
	h.pod.setAnon(3620 * mib)
	h.tick()
	h.requireKilled(801, 802)
	requireChosenBy(h, 802, "grew", "reading")
}

// Run r40 of the tester's latepool probe at 7512cc38 under gVisor at 4 GiB, replayed with the
// readings and the times of its trace and the sizes of its sizes log (INFRA-3531 R1 of spec version
// 43; INFRA-3368's architect's decision of 2026-11-20,
// dispatch://INFRA-3531/comment/b3d48079-f88b-4b86-838b-dd06ccb53837). The agent holds 1.03 GiB;
// the probe's parent, pid 700 (7115), and its sleeping forks, pids 701 to 703 (7118 to 7120), hold
// the 2.4 GB block through the band. Three growers start before the band's last reading, +3651 ms:
// pids 800 (7121) and 801 (7122) run the grow program at 4.6 and 24.5 MiB, and the band reads pid
// 802 (7123) between its fork and its exec, with its parent's executable and arguments and its
// parent's 2.4 GB as its own, as a fork reports them under gVisor, so it ranks at nothing. At the
// reading at the mark, +3754 ms, below the urgent share, the reads again reach pids 801 and 800, and
// the guard ends pid 801, which grew the most (`rule=grew sizes=reread new_read=2:2`, as in r40).
// Pid 802 has run the grow program since, at 59.15 MiB, and steps to 69.15 MiB before the guard's
// read of it after the kill, which is its first read of that program; pids 803 to 805 (7124 to
// 7126) start. At +3938 ms, at or above the urgent share, the guard ends pid 800 and pids 803 to
// 805, and at +4041 ms the reading has fallen and is still above the mark. Every read of pid 802
// before the stay's first kill is of another program, so its size as of that kill is 0 and it has
// grown 69.15 MiB since: it ends before the parent, and no rule=largest kill comes while it lives.
// At 83d6a910, as in r40, its identity changed since the band read, so the guard took its read
// after the kill, 69.15 MiB, as its size as of that kill, saw no growth since it at +3938 or
// +4041 ms, ended the parent by rule=largest at +4041 ms and pid 802 only at +4144 ms.
func TestMemoryGuardEndsAGrowerTheBandReadBeforeItsExecBeforeTheParentAfterAFall(t *testing.T) {
	pod := newFakePod(t)
	pod.add(agent(1101770752), fakeProcess{pid: 700, ppid: 100, start: 5000, exe: "/usr/bin/python3.13", args: latepoolArgs, anon: 2413174784})
	for j := range 3 {
		pod.add(fakeProcess{pid: 701 + j, ppid: 700, start: uint64(5100 + 100*j), exe: "/usr/bin/python3.13", args: latepoolArgs, anon: 2413174784})
	}
	pod.setAnon(3639930880)
	h := newHarness(t, pod, protect("tester", 100))
	exit := exitFreeing(pod, 0)
	fresh := fakeProcess{pid: 801, ppid: 700, start: 6001, exe: "/usr/bin/python3.13", args: growArgs, anon: 25649152}
	other := fakeProcess{pid: 800, ppid: 700, start: 6000, exe: "/usr/bin/python3.13", args: growArgs, anon: 4853760}
	// Pid 802 between its fork and its exec: its parent's program, and its parent's block as its own.
	late := fakeProcess{pid: 802, ppid: 700, start: 6002, exe: "/usr/bin/python3.13", args: latepoolArgs, anon: 2413174784}
	started := []fakeProcess{
		{pid: 803, ppid: 700, start: 6003, exe: "/usr/bin/python3.13", args: growArgs, anon: 53489664},
		{pid: 804, ppid: 700, start: 6004, exe: "/usr/bin/python3.13", args: growArgs, anon: 72220672},
		{pid: 805, ppid: 700, start: 6005, exe: "/usr/bin/python3.13", args: growArgs, anon: 71761920},
	}
	stepAfterTheKill := false
	h.signal.onKill = func(pid int) bool {
		if pid == 801 {
			// After the first kill: pid 802 runs the grow program, and three growers start.
			late.args, late.anon = growArgs, 62021632
			pod.add(late)
			pod.add(started...)
			stepAfterTheKill = true
		}
		return exit(pid)
	}
	h.g.smapsRead = func(pid int) {
		if pid == late.pid && stepAfterTheKill {
			// Pid 802's step from 59.15 to 69.15 MiB lands before the guard's read of it after the kill.
			stepAfterTheKill = false
			pod.resize(&late, 72507392)
		}
	}
	h.run()
	pod.setAnon(3639947264)
	h.tickAfter(time.Millisecond)
	pod.setAnon(3639951360)
	h.tickAfter(3 * time.Millisecond)
	pod.add(other, fresh, late)
	pod.setAnon(3646406656)
	h.tickAfter(4 * time.Millisecond)
	h.requireKilled()

	pod.resize(&fresh, 71786496)
	pod.resize(&other, 31457280)
	pod.setAnon(3949195264)
	h.tickAfter(3 * time.Millisecond)
	h.requireKilled(801)
	requireChosenBy(h, 801, "grew", "reread")
	requireNewRead(h, 801, "2:2")
	// Pid 802's one read before the kill, the band's, is a fork's read of its parent's program, and
	// it runs the grow program now: its sizes as of the kill, the stay's first, are 0, no fork's
	// (row (3) of asOfKill's table).
	late802 := procKey{pid: late.pid, start: late.start}
	requireSizeAsOfKill(t, h.g.atKill, late802, forkRead{},
		"as of the kill of pid 801: its one read before that kill, the band's, is a fork's read of another program than the grow program it runs now")
	requireSizeAsOfKill(t, h.g.atFirstKill, late802, forkRead{},
		"as of the stay's first kill, the kill of pid 801: its one read before that kill, the band's, is a fork's read of another program than the grow program it runs now")

	pod.resize(&other, 72237056)
	pod.resize(&started[0], 72364032)
	pod.setAnon(3994968064)
	h.tickAfter(84 * time.Millisecond)
	pod.setAnon(3714363392)
	h.tickAfter(3 * time.Millisecond)
	if !slices.Contains(h.signal.kills(), 802) {
		pod.resize(&late, 139620352)
	}
	pod.setAnon(3777683456)
	h.tickAfter(3 * time.Millisecond)
	choices := endedChoices(h)
	grower := slices.IndexFunc(choices, func(c endedChoice) bool { return c.pid == 802 })
	largest := slices.IndexFunc(choices, func(c endedChoice) bool { return c.rule == "largest" })
	if grower < 0 || largest >= 0 && largest < grower {
		t.Fatalf("the guard ended %v: a rule=largest kill came while pid 802 lived, which had grown since the stay's first kill; the log:\n%s",
			choices, strings.Join(h.log.all(), "\n"))
	}
}

// Run r40's shape with the fork's exec after the kill's reading (INFRA-3531 R1 of spec version 43;
// INFRA-3368's architect's decision of 2026-11-20,
// dispatch://INFRA-3531/comment/b3d48079-f88b-4b86-838b-dd06ccb53837, and ruling of 2026-11-20,
// dispatch://INFRA-3531/comment/a81dfa03-66d1-4f14-a0c8-d5ad7af91df9: the program a process runs
// now is the one it runs at the reading that measures its growth, and a size kept as of a kill
// counts only while it runs that program). The agent holds 1.03 GiB; the probe's parent, pid 700,
// and its sleeping forks, pids 701 to 703, hold the 2.4 GB block through the band. Before the
// band's last reading pid 801 runs the grow program at 24.5 MiB, and pid 802 has forked: every
// read of pid 802 up to the last of the kill's reading finds its parent's program and its parent's
// 2.4 GB, as a fork reports them under gVisor. At the reading at the mark, below the urgent share,
// the guard reads pid 801 again at 68.5 MiB and ends it. Pid 802 runs another program after that
// reading, so its size as of that kill, its parent's 2.4 GB, is of another program: for the
// program it runs it is 0.
//   - grower after a fall: pid 802 runs the grow program at 69.15 MiB. The next reading has fallen
//     and is still above the mark, and pid 802 has grown 69.15 MiB since the stay's first kill: the
//     guard ends it by that tier, and not the parent by rule=largest. At e30d7240 the guard kept
//     the parent's 2.4 GB as pid 802's size as of the kill, saw no growth and ended the parent.
//   - small program, not fallen: pid 802 runs a program of 512 KiB, less than growthNoise. The next
//     reading has not fallen and nothing else has grown since the kill. Growth from 0 counts only
//     from growthNoise on, as any growth does, so the guard does not go on.
func TestMemoryGuardMeasuresFromNothingAForkThatRunsAnotherProgramAfterTheKillsReading(t *testing.T) {
	for _, tc := range []struct {
		name          string
		exe           string
		args          []string
		anon, reading uint64
		want          []int
	}{
		{"grower after a fall", "/usr/bin/python3.13", growArgs, 72507392, 3714363392, []int{801, 802}},
		{"small program, not fallen", "/usr/bin/sleep", []string{"sleep", "600"}, 512 * kib, 3949195264, []int{801}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			pod.add(agent(1101770752), fakeProcess{pid: 700, ppid: 100, start: 5000, exe: "/usr/bin/python3.13", args: latepoolArgs, anon: 2413174784})
			for j := range 3 {
				pod.add(fakeProcess{pid: 701 + j, ppid: 700, start: uint64(5100 + 100*j), exe: "/usr/bin/python3.13", args: latepoolArgs, anon: 2413174784})
			}
			pod.setAnon(3639930880)
			h := newHarness(t, pod, protect("tester", 100))
			h.signal.onKill = exitFreeing(pod, 0)
			fresh := fakeProcess{pid: 801, ppid: 700, start: 6001, exe: "/usr/bin/python3.13", args: growArgs, anon: 25649152}
			// Pid 802 between its fork and its exec: its parent's program, and its parent's block as its own.
			late := fakeProcess{pid: 802, ppid: 700, start: 6002, exe: "/usr/bin/python3.13", args: latepoolArgs, anon: 2413174784}
			h.run()
			pod.setAnon(3639947264)
			h.tickAfter(time.Millisecond)
			pod.setAnon(3639951360)
			h.tickAfter(3 * time.Millisecond)
			pod.add(fresh, late)
			pod.setAnon(3646406656)
			h.tickAfter(4 * time.Millisecond)
			h.requireKilled()

			pod.resize(&fresh, 71786496)
			pod.setAnon(3949195264)
			h.tickAfter(3 * time.Millisecond)
			h.requireKilled(801)
			requireChosenBy(h, 801, "grew", "reread")

			// After the kill's reading: pid 802 runs another program.
			late.exe, late.args, late.anon = tc.exe, tc.args, tc.anon
			pod.add(late)
			pod.setAnon(tc.reading)
			h.tickAfter(3 * time.Millisecond)
			h.requireKilled(tc.want...)
			if slices.Contains(tc.want, 802) {
				requireChosenBy(h, 802, "grew-since-kill", "reading")
			}
		})
	}
}

// A reading that reads a process more than once before its kill keeps the lowest of those reads of
// the program it runs as its size as of the kill, not the latest (INFRA-3531 R1 of spec version 43;
// INFRA-3368's architect's decision of 2026-11-20,
// dispatch://INFRA-3531/comment/b3d48079-f88b-4b86-838b-dd06ccb53837: the lowest of its reads of
// the program it runs now, from its last read that finished before the kill's reading up to the
// decision's read). The probe's parent, pid 700, and its sleeping forks, pids 701 to 703, hold the
// 2.4 GB block through the band. At the band's last reading pids 800 and 801 run the grow program
// at 90 and 100 MiB, and the band reads pid 802 between its fork and its exec, with its parent's
// program and its parent's 2.4 GB. By the reading at the mark, below the urgent share, pid 802 runs
// the grow program at 9 MiB, and neither grower has grown: the reads at the mark read pids 801, 800
// and then 802, at 9 MiB, and the largest of them new to the stay, pid 801, comes first. It ends
// before its kill, so the guard reads every process at that reading and ends the largest one new to
// the stay, pid 800. Pid 802 steps to 73 MiB between its read at the mark and that later read, both
// before the kill. At the next reading, not fallen, pid 802 has grown 64 MiB since the kill, from
// the lower of those two reads: the guard goes on and ends it. A guard that kept the later read,
// 73 MiB, saw nothing grown since the kill and ended nothing.
func TestMemoryGuardGoesOnForAProcessThatSteppedBetweenTwoReadsBeforeTheKill(t *testing.T) {
	pod := newFakePod(t)
	pod.add(agent(1101770752), fakeProcess{pid: 700, ppid: 100, start: 5000, exe: "/usr/bin/python3.13", args: latepoolArgs, anon: 2413174784})
	for j := range 3 {
		pod.add(fakeProcess{pid: 701 + j, ppid: 700, start: uint64(5100 + 100*j), exe: "/usr/bin/python3.13", args: latepoolArgs, anon: 2413174784})
	}
	pod.setAnon(3639930880)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	other := fakeProcess{pid: 800, ppid: 700, start: 6000, exe: "/usr/bin/python3.13", args: growArgs, anon: 90 * mib}
	ended := fakeProcess{pid: 801, ppid: 700, start: 6001, exe: "/usr/bin/python3.13", args: growArgs, anon: 100 * mib}
	// Pid 802 between its fork and its exec: its parent's program, and its parent's block as its own.
	late := fakeProcess{pid: 802, ppid: 700, start: 6002, exe: "/usr/bin/python3.13", args: latepoolArgs, anon: 2413174784}
	atMark, lateReads := false, 0
	h.g.smapsRead = func(pid int) {
		if pid != late.pid || !atMark {
			return
		}
		if lateReads++; lateReads == 2 {
			// Pid 802's step lands between its read at the mark and the guard's next read of it.
			pod.resize(&late, 73*mib)
		}
	}
	h.signal.onOpen = func(pid int) {
		if pid == ended.pid {
			// Pid 801 ends between the reads at the mark and its kill.
			pod.remove(pid)
		}
	}
	h.run()
	pod.setAnon(3639947264)
	h.tickAfter(time.Millisecond)
	pod.setAnon(3639951360)
	h.tickAfter(3 * time.Millisecond)
	pod.add(other, ended, late)
	pod.setAnon(3646406656)
	h.tickAfter(4 * time.Millisecond)
	h.requireKilled()

	late.args, late.anon = growArgs, 9*mib
	pod.add(late)
	pod.setAnon(3949195264)
	atMark = true
	h.tickAfter(3 * time.Millisecond)
	atMark = false
	if lateReads != 2 {
		t.Fatalf("at the reading at the mark the guard read pid 802's smaps %d times, want twice before the kill", lateReads)
	}
	h.requireKilled(800)
	requireChosenBy(h, 800, "new", "reading")

	h.tick()
	h.requireKilled(800, 802)
	requireChosenBy(h, 802, "grew-since-kill", "reading")
}

// Run r31 of the tester's latepool probe at 0028eb7d under gVisor at 4 GiB, replayed with the
// readings and the times of its trace (INFRA-3531 R1 of spec version 43; INFRA-3368's architect's
// decision of 2026-11-20, dispatch://INFRA-3531/comment/b3d48079-f88b-4b86-838b-dd06ccb53837). The
// agent holds 1 GiB; the probe's parent, pid 700 (7115), and its sleeping forks, pids 701 to 703
// (7116 to 7118), hold the latepool block through the band. Six growers, pids 800 to 805 (7119 to
// 7124), start after the band's last reading; at the reading at the mark, +4005 ms, the search
// reads them, and the guard ends the largest, pid 800, by the tier of the new
// (`rule=new sizes=search new_read=6:6`, as in r31). At +4167 ms, 3742900224 bytes, pid 804 (7123)
// has stepped to 72896512 bytes, and the guard goes on and ends it (`rule=grew`, as in r31). The
// other four step 64 MiB between that reading and the guard's reads of them, which come before that
// kill and after the reading; r31's counter, read at that kill, was 219 MB further above the reading
// than at every other kill of the run. At +4272 ms the reading is 3905376256 bytes, 155 MiB above
// the reading at the kill, pid 804 has exited, and nothing has stepped since. Each of the four has
// grown 64 MiB since its last read before the kill's reading, the lowest of its reads from that
// one to the decision's, so the guard goes on at that reading. At 83d6a910, as in r31, the guard
// kept its reads of that reading, made after the steps, as the sizes as of the kill, saw nothing
// grown since it and ended nothing at +4272 ms.
func TestMemoryGuardGoesOnAfterAKillWhoseReadsCameAfterTheGrowersStepped(t *testing.T) {
	pod := newFakePod(t)
	pod.add(agent(gib), fakeProcess{pid: 700, ppid: 100, start: 5000, exe: "/usr/bin/python3.13", args: latepoolArgs, anon: latepoolBlock})
	for j := range 3 {
		pod.add(fakeProcess{pid: 701 + j, ppid: 700, start: uint64(5100 + 100*j), exe: "/usr/bin/python3.13", args: latepoolArgs, anon: latepoolBlock})
	}
	pod.setAnon(3624742912)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	h.run()
	h.tickAfter(3 * time.Millisecond)
	h.tickAfter(2 * time.Millisecond)
	h.requireKilled()

	growers := make([]*fakeProcess, 6)
	for i, size := range []uint64{26976256, 20 * mib, 18 * mib, 16 * mib, 4 * mib, 14 * mib} {
		growers[i] = &fakeProcess{pid: 800 + i, ppid: 700, start: uint64(6000 + i), exe: "/usr/bin/python3.13", args: growArgs, anon: size}
		pod.add(*growers[i])
	}
	pod.setAnon(3677966336)
	h.tickAfter(7 * time.Millisecond)
	h.requireKilled(800)
	requireChosenBy(h, 800, "new", "search")
	requireNewRead(h, 800, "6:6")

	// The four step inside the reading's reads: after the reading, before the guard reads them.
	stepped := map[int]bool{804: true}
	inside := true
	h.g.smapsRead = func(pid int) {
		if i := pid - 800; inside && i > 0 && i < len(growers) && !stepped[pid] {
			stepped[pid] = true
			pod.resize(growers[i], growers[i].anon+64*mib)
		}
	}
	pod.resize(growers[4], 72896512)
	pod.setAnon(3742900224)
	h.tickAfter(62 * time.Millisecond)
	h.requireKilled(800, 804)
	requireChosenBy(h, 804, "grew", "reading")

	inside = false
	pod.setAnon(3905376256)
	h.tickAfter(5 * time.Millisecond)
	kills := h.signal.kills()
	if len(kills) != 3 || !slices.Contains([]int{801, 802, 803, 805}, kills[2]) {
		t.Fatalf("at the reading 155 MiB above the reading at the kill, the killed grower exited, the guard killed %v, want one of the growers 801, 802, 803 or 805 after pids 800 and 804; the log:\n%s",
			kills, strings.Join(h.log.all(), "\n"))
	}
}

// A process that rewrites its own arguments after a kill, as setproctitle or a Node process.title
// does, and holds the same memory throughout, has not grown since the kill: the guard does not
// end it for growth it did not make (INFRA-3531 R1; c-choice of verification version 37: "it ends
// the next in that order at the next reading, only while a process it may end has grown since the
// previous kill", and "where the reading has not fallen when the wait has passed and no process it
// may end grows ... it ends nothing more for that rise"). Pid 300, python3 grow.py, grows through
// the band and the reading at the mark ends it. Pid 301, python3 worker.py, holds 600 MiB and
// never grows; after the kill it rewrites its arguments to python3 worker.py --state=busy, with
// the same executable. The three readings after the kill stay above the kill's reading, and
// nothing grows: the guard ends no second process. At 0028eb7d it ended none; at 28732f65 it
// ends pid 301 as rule=grew-since-kill, measuring the 600 MiB it always held from nothing.
func TestMemoryGuardTakesNoGrowthSinceAKillFromAProcessThatRewritesItsArguments(t *testing.T) {
	pod := newFakePod(t)
	grower := fakeProcess{pid: 300, ppid: 100, start: 5000, args: []string{"python3", "grow.py"}, anon: 300 * mib}
	worker := fakeProcess{pid: 301, ppid: 100, start: 5100, args: []string{"python3", "worker.py"}, anon: 600 * mib}
	pod.add(agent(2*gib), grower, worker)
	pod.setAnon(3100 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	h.run()
	for _, r := range []uint64{3200, 3300, 3400} {
		pod.resize(&grower, grower.anon+20*mib)
		pod.setAnon(r * mib)
		h.tick()
	}
	pod.resize(&grower, grower.anon+20*mib)
	pod.setAnon(3500 * mib)
	h.tick()
	h.requireKilled(300)
	worker.args = []string{"python3", "worker.py", "--state=busy"}
	pod.add(worker)
	for _, r := range []uint64{3520, 3530, 3540} {
		pod.setAnon(r * mib)
		h.tick()
	}
	h.requireKilled(300)
}

// A panic in the guard's loop turns the guard off for good there: one off line names the panic,
// and the guard asks for no next reading, so it reads the pod's memory no more and Run returns at
// its context's end alone (INFRA-3531 R1; the launcher's PID 1 serves on with the guard off). Pid
// 200, python3 grow.py of 3000 MiB, is the one process the guard may end; the reading at 3600 MiB
// is at the mark, and the guard's read of pid 200's smaps there panics.
func TestMemoryGuardAsksForNoReadingAfterAPanicInItsLoop(t *testing.T) {
	pod := newFakePod(t)
	pod.add(fakeProcess{pid: 200, ppid: 1, args: []string{"python3", "grow.py"}, anon: 3000 * mib})
	pod.setAnon(1000 * mib)
	h := newHarness(t, pod, nil)
	var readings atomic.Int32
	h.g.observe = func(time.Time, uint64, uint64) { readings.Add(1) }
	h.run()
	h.g.smapsRead = func(int) { panic("a test's smaps read panics") }
	pod.setAnon(3600 * mib)
	w := h.pending
	w.fire <- h.clock.advance(w.d)
	if !testwait.Holds(testwait.Bounded(t, time.Minute, time.Second), time.Millisecond, func() bool { return len(h.log.with("off ")) > 0 }) {
		t.Fatalf("the guard wrote no off line after the panic in its loop; the log:\n%s", strings.Join(h.log.all(), "\n"))
	}
	seen := readings.Load()
	h.stop()
	if len(h.clock.waits) != 0 {
		t.Fatalf("the guard waited for another reading after the panic in its loop")
	}
	if got := readings.Load(); got != seen {
		t.Fatalf("the guard took %d readings after the panic in its loop, want none", got-seen)
	}
	h.requireKilled()
}

// Run `8g-latepool-r2` of the tester's latepool probe at 28732f65 under gVisor at 8 GiB, replayed
// with the readings and the times of its sizes log, the sizes it read there, its kill lines and the
// part its trace names for each pid (INFRA-3531 R1 of spec version 43; INFRA-3368's architect's
// decision of 2026-11-20T08:13Z, item 2: in the order's third tier, growth since the stay's first
// kill, a process the guard never read before that kill counts from 0 where its first read after
// it is not a fork's read). The shim, pid 99 (7160), and the agent, pid 100 (7165), which holds
// 2.17 GB, are protected. The probe's parent, pid 700 (7172), grows to 4.8 GB through the band, and
// its three sleeping forks, pids 701 to 703 (7174 to 7176), start between the band's last two
// readings, each reporting its parent's 4.8 GB as its own. Six growers, pids 800 to 805 (7177 to
// 7182), children of the parent that run the grow program, start after the band's last reading. At
// the reading at the mark, 86.83% and below the urgent share, nothing held has grown: the guard
// reads the parent again and, its reads slow, the newest grower alone, and ends it 70 ms after the
// reading (`rule=new sizes=search new_read=1:1`, as in r2). It reads pids 800 to 804 first after
// that kill, and before those reads pid 802 (7179) steps from 60.6 to 68.6 MiB and pid 800 (7177)
// from 67.6 to 69.6 MiB. At the next reading, fallen, the guard ends pid 804, the largest new to
// the stay (`rule=new sizes=reading`, as in r2). At the reading after, fallen again with no
// grower's step in the window, none is new to the stay: pids 800 to 803 have grown since the
// stay's first kill from 0, and rank before the parent, which never grew. So the guard ends every
// grower before the parent or a sleeping fork, and no rule=largest kill comes while a grower lives.
// At a28d75a8, as in r2, the guard took each grower's first read after the kill as its size as of
// that kill, saw none grown since it, and its third kill ended the parent by rule=largest while
// pids 800 to 803 lived.
func TestMemoryGuardRanksAGrowerFirstReadAfterTheStaysFirstKillBeforeALargeProcessThatNeverGrew(t *testing.T) {
	pod := newFakePod(t)
	pod.setLimit(strconv.FormatUint(8*gib, 10))
	shim := fakeProcess{pid: 99, ppid: 1, exe: "/scratch/bin/launcher.test", args: []string{"/scratch/bin/launcher.test", "worker-shim"}, anon: 28446720}
	omp := agent(2174492672)
	omp.ppid = shim.pid
	// The parent's command line is the 8 GiB run's, whose sixth argument is its block's size.
	args := slices.Clone(latepoolArgs)
	args[6] = "4810363372"
	parent := fakeProcess{pid: 700, ppid: 100, start: 5000, exe: "/usr/bin/python3.13", args: args, anon: 4268990464}
	pod.add(shim, omp, parent)
	pod.setAnon(6529400832)
	h := newHarness(t, pod, protect("controller", 99, 100))
	reads := recordReads(h)
	_, perRead := slowMark(h)
	growers := make([]*fakeProcess, 6)
	for i := range growers {
		growers[i] = &fakeProcess{pid: 800 + i, ppid: 700, start: uint64(6000 + i), exe: "/usr/bin/python3.13", args: growArgs}
	}
	exit := exitFreeing(pod, 0)
	h.signal.onKill = func(pid int) bool {
		// The reads after a kill cost nothing.
		perRead.Store(0)
		if pid == 805 {
			// Pids 800 and 802 step after the first kill, before the guard's first reads of them.
			pod.resize(growers[0], 73019392)
			pod.resize(growers[2], 71901184)
		}
		return exit(pid)
	}
	h.run()
	// band takes a reading of the band gap after the one before, the parent at anon.
	band := func(reading, anon uint64, gap time.Duration) {
		pod.resize(&parent, anon)
		pod.setAnon(reading)
		h.tickAfter(gap - Defaults().Interval)
	}
	band(6711869440, 4453539840, 102*time.Millisecond)
	band(6888620032, 4635992064, 101*time.Millisecond)
	band(7071072256, 4818444288, 102*time.Millisecond)
	band(7085457408, 4818444288, 102*time.Millisecond)
	band(7085461504, 4818444288, 101*time.Millisecond)
	for j := range 3 {
		pod.add(fakeProcess{pid: 701 + j, ppid: 700, start: uint64(5100 + 100*j), exe: "/usr/bin/python3.13", args: args, anon: 4818444288})
	}
	band(7103791104, 4818444288, 119*time.Millisecond)
	h.requireKilled()

	for i, size := range []uint64{70922240, 73392128, 63512576, 71929856, 73719808, 73564160} {
		pod.resize(growers[i], size)
	}
	pod.setAnon(7458320384)
	inTheBand := len(reads())
	perRead.Store(int64(35 * time.Millisecond))
	markAt := h.clock.Now().Add(102 * time.Millisecond)
	h.tickAfter(2 * time.Millisecond)
	perRead.Store(0)
	// spent is how long the reading at the mark took by the guard's clock.
	spent := h.clock.Now().Sub(markAt)
	h.requireKilled(805)
	requireChosenBy(h, 805, "new", "search")
	requireNewRead(h, 805, "1:1")
	readAfter := map[int]bool{}
	for _, r := range reads()[inTheBand:] {
		switch {
		case r.scan || r.pid < 800:
		case r.killsBefore == 0 && r.pid != 805:
			t.Fatalf("the guard read pid %d before the first kill at the reading at the mark, where r2's guard first read it after that kill; its reads there: %+v; the log:\n%s",
				r.pid, reads()[inTheBand:], strings.Join(h.log.all(), "\n"))
		case r.killsBefore > 0:
			readAfter[r.pid] = true
		}
	}
	for pid := 800; pid <= 804; pid++ {
		if !readAfter[pid] {
			t.Fatalf("the guard did not read pid %d after the first kill at the reading at the mark; its reads there: %+v", pid, reads()[inTheBand:])
		}
	}

	for i, r := range []struct {
		reading uint64
		gap     time.Duration
		// sizes are pids 800 to 804's at the reading, by the run's sizes log; one the log no longer
		// lists, ended there, keeps its last size.
		sizes [5]uint64
	}{
		{7454584832, 190 * time.Millisecond, [5]uint64{73019392, 73392128, 71901184, 71929856, 73719808}},
		{7384449024, 104 * time.Millisecond, [5]uint64{73019392, 73392128, 71901184, 71929856, 73719808}},
		{7647019008, 103 * time.Millisecond, [5]uint64{140132352, 140505088, 139014144, 139042816, 73719808}},
		{7509762048, 103 * time.Millisecond, [5]uint64{140132352, 140505088, 139014144, 139042816, 73719808}},
		{7439613952, 102 * time.Millisecond, [5]uint64{140132352, 140505088, 139014144, 206155776, 73719808}},
		{7302352896, 102 * time.Millisecond, [5]uint64{140132352, 140505088, 206127104, 206155776, 73719808}},
	} {
		killed := h.signal.kills()
		for j, size := range r.sizes {
			if !slices.Contains(killed, growers[j].pid) {
				pod.resize(growers[j], size)
			}
		}
		pod.setAnon(r.reading)
		// The guard waits its interval from the end of its tick, so the time the reading at the
		// mark took comes off the gap to the reading after it.
		extra := r.gap - Defaults().Interval
		if i == 0 {
			extra -= spent
		}
		h.tickAfter(extra)
	}
	choices := endedChoices(h)
	ended := make([]int, len(choices))
	for i, c := range choices {
		ended[i] = c.pid
	}
	if kills := h.signal.kills(); !slices.Equal(ended, kills) {
		t.Fatalf("the guard killed %v and its ended lines name %v; the log:\n%s", kills, ended, strings.Join(h.log.all(), "\n"))
	}
	if len(choices) < 2 || choices[1] != (endedChoice{804, "new", "reading", 0}) {
		t.Fatalf("the guard ended %+v, want pid 804 second by rule=new sizes=reading, as in r2; the log:\n%s", choices, strings.Join(h.log.all(), "\n"))
	}
	living := []int{800, 801, 802, 803, 804, 805}
	for i, c := range choices {
		if slices.Contains(living, c.pid) {
			living = slices.DeleteFunc(living, func(pid int) bool { return pid == c.pid })
			continue
		}
		if len(living) > 0 {
			t.Fatalf("the guard's kill %d ended pid %d by rule=%s while growers %v lived, each grown since the stay's first kill and first read after it; it ended %+v; the log:\n%s",
				i+1, c.pid, c.rule, living, choices, strings.Join(h.log.all(), "\n"))
		}
	}
	if len(living) > 0 {
		t.Fatalf("the guard left growers %v, each grown since the stay's first kill, at the run's last reading; it ended %+v; the log:\n%s",
			living, choices, strings.Join(h.log.all(), "\n"))
	}
}

// A read after a kill never lowers a process's size as of that kill (INFRA-3531 R1 of spec version
// 43; INFRA-3368's architect's decision of 2026-11-20T08:13Z, item 3: "a process whose read after
// the kill is below the decision's read, then grows back to that size, gives no go-on. Reads after
// a kill never lower a size as of it"). Pid 300, python3 grow.py, and pid 301, python3 worker.py of
// 600 MiB, start before the band's last reading, which reads each once. At the reading at the
// mark, below the urgent share, nothing has grown by the held reads, so the guard reads both again
// before its kill: pid 301 reads 600 MiB, and pid 300 has grown 100 MiB, and the guard ends it.
// Between that kill and the guard's read of pid 301 after it, at the same reading, pid 301 reads 20
// MiB less, 580 MiB; by the next reading it holds 600 MiB again. The three readings after the kill
// stay at or above the reading at the kill and nothing else grows: pid 301's size as of the kill is
// the decision's read, 600 MiB, it has not grown since, and the guard ends no second process. With
// the tester's mutant k10, which lets that read after the kill lower the size as of the kill to 580
// MiB, the guard sees 20 MiB of growth since the kill, goes on and ends pid 301.
func TestMemoryGuardTakesNoGrowthSinceAKillFromAReadAfterItBelowTheDecisionsRead(t *testing.T) {
	pod := newFakePod(t)
	pod.add(agent(2 * gib))
	pod.setAnon(3100 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	reads := recordReads(h)
	grower := fakeProcess{pid: 300, ppid: 100, start: 5000, args: []string{"python3", "grow.py"}, anon: 100 * mib}
	worker := fakeProcess{pid: 301, ppid: 100, start: 5100, args: []string{"python3", "worker.py"}, anon: 600 * mib}
	exit := exitFreeing(pod, 0)
	h.signal.onKill = func(pid int) bool {
		if pid == grower.pid {
			// After the kill, before the guard's read of pid 301 after it.
			pod.resize(&worker, 580*mib)
		}
		return exit(pid)
	}
	h.run()
	pod.add(grower, worker)
	pod.setAnon(3200 * mib)
	h.tick()
	h.requireKilled()

	pod.resize(&grower, 200*mib)
	pod.setAnon(3500 * mib)
	inTheBand := len(reads())
	h.tick()
	h.requireKilled(300)
	requireChosenBy(h, 300, "grew", "reread")
	var before, after int
	for _, r := range reads()[inTheBand:] {
		switch {
		case r.scan || r.pid != worker.pid:
		case r.killsBefore == 0:
			before++
		default:
			after++
		}
	}
	if before != 1 || after != 1 {
		t.Fatalf("at the reading at the mark the guard read pid 301 %d times before the kill and %d times after it, want once each", before, after)
	}

	pod.resize(&worker, 600*mib)
	for _, r := range []uint64{3500, 3510, 3520} {
		pod.setAnon(r * mib)
		h.tick()
	}
	h.requireKilled(300)
}

// endedAtReading are the guard's ended lines, read as endedChoices, of the kills whose reports
// carry reading bytes: the kills it sent at that reading, in order. It fails unless the ended lines
// and the reports name the same processes in the same order.
func endedAtReading(h *harness, reading uint64) []endedChoice {
	h.t.Helper()
	choices, reports := endedChoices(h), h.killed()
	if len(choices) != len(reports) {
		h.t.Fatalf("the guard wrote %d ended lines and %d reports; the log:\n%s", len(choices), len(reports), strings.Join(h.log.all(), "\n"))
	}
	var out []endedChoice
	for i, k := range reports {
		if choices[i].pid != k.PID {
			h.t.Fatalf("ended line %d names pid %d and report %d pid %d; the log:\n%s", i, choices[i].pid, i, k.PID, strings.Join(h.log.all(), "\n"))
		}
		if k.ReadingBytes == reading {
			out = append(out, choices[i])
		}
	}
	return out
}

// endedPIDs are the pids of cs, in order of pid.
func endedPIDs(cs []endedChoice) []int {
	pids := make([]int, 0, len(cs))
	for _, c := range cs {
		pids = append(pids, c.pid)
	}
	slices.Sort(pids)
	return pids
}

// Run `4g-r15latepool-r206` of the latepool probe at 00405eb3 under gVisor at 4 GiB, the
// controller pod's shape, replayed with the readings and times of its trace, the sizes its sizes
// log read at each reading and its kill lines (INFRA-3531 R1 of spec version 45; INFRA-3368's
// architect's ruling of 2026-11-20T13:55Z on r206, and decision of 14:00Z on the sets the urgent
// rule ends). The shim, pid 99 (7136), and the agent, pid 100 (7142), which holds 1.1 GB, are
// protected. The probe's parent, pid 700 (7147), grows from 2.08 to 2.41 GB over the band's first
// readings, the first at 1033 ms, and is flat from 1351 ms. Its three sleeping forks, pids 701 to
// 703 (7151 to 7153), start at 1773 ms, during the stay, each reporting the parent's 2.41 GB as its
// own. Six growers, pids 800 to 805 (7154 to 7159), start after the band's last reading, 3712 ms.
// At the reading at the mark, 3814 ms and below the urgent share, the guard reads the parent again
// and, its reads slow, the newest grower alone, and ends it (`rule=new sizes=search new_read=1:1`,
// as in r206). At 4006 ms, below the urgent share, nothing has grown since that kill. At 4109 ms,
// 4034203648 bytes, at or above the urgent share, pid 803 (7157) has stepped to 139 MB, and the four
// other growers read about 73 MB for the third time. Each of the five started during the stay, and
// grew since the stay's first kill from nothing, as none is a fork: the guard ends pid 803 and, by
// the urgent rule, pids 800, 801, 802 and 804 at that reading. It ends neither the parent, which
// grew in the band before the first kill and has been flat since, nor a sleeping fork, which ranks
// at nothing. At 00405eb3, as in r206, the guard ended pid 803 alone there; the four stepped about
// 67 MB each within the next 131 ms, and the pod came 2.3 MiB from the kill point.
func TestMemoryGuardEndsAtAnUrgentReadingEveryGrowerThatStartedDuringTheStayInTheBand(t *testing.T) {
	const urgentReading = 4034203648
	pod := newFakePod(t)
	shim := fakeProcess{pid: 99, ppid: 1, exe: "/scratch/bin/launcher.test", args: []string{"/scratch/bin/launcher.test", "worker-shim"}, anon: 25559040}
	omp := agent(1097945088)
	omp.ppid = shim.pid
	parent := fakeProcess{pid: 700, ppid: 100, start: 5000, exe: "/usr/bin/python3.13", args: latepoolArgs, anon: 2080919552}
	pod.add(shim, omp, parent)
	// The guard's first reading is r206's, below the band.
	pod.setAnon(74711040)
	h := newHarness(t, pod, protect("controller", 99, 100))
	_, perRead := slowMark(h)
	exit := exitFreeing(pod, 0)
	h.signal.onKill = func(pid int) bool {
		// The reads after a kill cost nothing.
		perRead.Store(0)
		return exit(pid)
	}
	h.run()
	// The band by r206's trace: each reading's time in ms after the guard's start and the reading,
	// with the parent's size where its sizes log read it change.
	parentAt := map[int]uint64{1033: 2080919552, 1135: 2171097088, 1250: 2315800576, 1351: 2412269568}
	before := 0
	for _, r := range []struct {
		ms      int
		reading uint64
	}{
		{1033, 3255566336}, {1135, 3337756672}, {1250, 3492978688}, {1351, 3595943936}, {1452, 3595952128},
		{1553, 3595952128}, {1654, 3595960320}, {1773, 3614130176}, {1875, 3614134272}, {1977, 3614142464},
		{2080, 3614142464}, {2182, 3614154752}, {2284, 3614162944}, {2386, 3614162944}, {2489, 3616264192},
		{2591, 3616264192}, {2692, 3616264192}, {2794, 3616276480}, {2896, 3616280576}, {2998, 3616280576},
		{3100, 3616280576}, {3202, 3616280576}, {3303, 3616280576}, {3406, 3616292864}, {3508, 3616292864},
		{3610, 3616292864}, {3712, 3616296960},
	} {
		if size, ok := parentAt[r.ms]; ok {
			pod.resize(&parent, size)
		}
		if r.ms == 1773 {
			for j := range 3 {
				pod.add(fakeProcess{pid: 701 + j, ppid: 700, start: uint64(5100 + 100*j), exe: "/usr/bin/python3.13", args: latepoolArgs, anon: 2412269568})
			}
		}
		pod.setAnon(r.reading)
		h.tickAfter(time.Duration(r.ms-before)*time.Millisecond - Defaults().Interval)
		before = r.ms
	}
	h.requireKilled()

	growers := make([]*fakeProcess, 6)
	for i, size := range []uint64{73072640, 72310784, 73650176, 72306688, 72638464, 67383296} {
		growers[i] = &fakeProcess{pid: 800 + i, ppid: 700, start: uint64(6000 + i), exe: "/usr/bin/python3.13", args: growArgs, anon: size}
		pod.add(*growers[i])
	}
	pod.setAnon(3959226368)
	// Each smaps read at the reading at the mark takes 35 ms, so the search reads one grower there.
	perRead.Store(int64(35 * time.Millisecond))
	markAt := h.clock.Now().Add(102 * time.Millisecond)
	h.tickAfter(2 * time.Millisecond)
	perRead.Store(0)
	// spent is how long the reading at the mark took by the guard's clock, which comes off the gap
	// to the reading after it, since the guard waits its interval from the end of its tick.
	spent := h.clock.Now().Sub(markAt)
	h.requireKilled(805)
	requireChosenBy(h, 805, "new", "search")
	requireNewRead(h, 805, "1:1")

	pod.setAnon(3967090688)
	h.tickAfter(192*time.Millisecond - Defaults().Interval - spent)
	h.requireKilled(805)

	pod.resize(growers[3], 139419648)
	pod.setAnon(urgentReading)
	h.tickAfter(103*time.Millisecond - Defaults().Interval)
	log := strings.Join(h.log.all(), "\n")
	at := endedAtReading(h, urgentReading)
	rules := map[int]string{}
	for _, c := range at {
		rules[c.pid] = c.rule
	}
	want := map[int]string{803: "grew", 800: "urgent", 801: "urgent", 802: "urgent", 804: "urgent"}
	if len(at) != len(want) || !maps.Equal(rules, want) {
		t.Fatalf("at r206's 4109 ms reading, 4034203648 bytes, at or above the urgent share, the guard ended %+v, want pid 803 (7157) by rule=grew and pids 800, 801, 802 and 804 (7154, 7155, 7156 and 7158), each started during the stay and grown since its first kill, by rule=urgent; the log:\n%s",
			at, log)
	}
	for _, pid := range h.signal.kills() {
		if pid < 800 {
			t.Fatalf("the guard ended pid %d, the parent, flat since before the stay's first kill, or a sleeping fork, which ranks at nothing; it ended %+v; the log:\n%s", pid, endedChoices(h), log)
		}
	}
}

// At a reading at or above the urgent share in a stay with history, the guard ends a process that
// grew since the stay's first kill by more than growthNoise, though it grew neither over the window
// nor since the previous kill (INFRA-3531 R1 of spec version 45; INFRA-3368's architect's ruling of
// 2026-11-20T13:55Z and decision of 14:00Z, set a). The stay's first table lists pids 300 to 304.
// At the reading at the mark, 3500 MiB, below the urgent share, nothing has grown, and the guard
// ends pid 303, the largest, which then lingers. Pid 300 steps from 300 to 400 MiB after that kill
// and pid 301 from 200 to 350 MiB; once pid 303 has exited the guard ends pid 301, the one grown
// most over the window, at 3600 MiB. Pid 300 is read at 400 MiB at that reading's decision, so it
// has not grown since that kill, and by the urgent reading, 3800 MiB, its step is older than the
// window; it grew 100 MiB since the stay's first kill. Where pid 302 steps before the urgent
// reading, the guard ends it there, grown since the previous kill, and pid 300 beside it; where
// nothing steps, pid 300 is the one reason to act in the wait, and the guard ends it. Pid 304,
// flat at 100 MiB, is ended at neither. At 00405eb3 the guard ended pid 302 alone at that reading
// in the first case and nothing in the second.
func TestMemoryGuardEndsAtAnUrgentReadingAProcessThatGrewSinceTheStaysFirstKill(t *testing.T) {
	for _, tc := range []struct {
		name string
		// step is whether pid 302 steps before the urgent reading.
		step bool
		want []int
	}{
		{"beside a process grown since the previous kill", true, []int{300, 302}},
		{"as the one reason to act in the wait after a kill", false, []int{300}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			worker := fakeProcess{pid: 300, ppid: 100, start: 3000, args: []string{"python3", "worker.py"}, anon: 300 * mib}
			grower := fakeProcess{pid: 301, ppid: 100, start: 3010, args: []string{"python3", "grow.py"}, anon: 200 * mib}
			stepper := fakeProcess{pid: 302, ppid: 100, start: 3020, args: []string{"python3", "grow.py"}, anon: 150 * mib}
			big := fakeProcess{pid: 303, ppid: 100, start: 3030, args: []string{"python3", "big.py"}, anon: 600 * mib}
			idle := fakeProcess{pid: 304, ppid: 100, start: 3040, args: []string{"python3", "idle.py"}, anon: 100 * mib}
			pod.add(agent(2*gib), worker, grower, stepper, big, idle)
			pod.setAnon(3000 * mib)
			h := newHarness(t, pod, protect("tester", 100))
			exit := exitFreeing(pod, 0)
			h.signal.onKill = func(pid int) bool {
				// Pid 303 lingers after its kill until the test has it exit.
				if pid == big.pid {
					return false
				}
				return exit(pid)
			}
			h.run()
			for _, r := range []uint64{3200, 3300} {
				pod.setAnon(r * mib)
				h.tick()
			}
			h.requireKilled()
			pod.setAnon(3500 * mib)
			h.tick()
			h.requireKilled(303)
			requireChosenBy(h, 303, "largest", "band")
			pod.resize(&worker, 400*mib)
			pod.resize(&grower, 350*mib)
			pod.setAnon(3600 * mib)
			h.tick()
			h.requireKilled(303)
			h.signal.exit(big.pid)
			pod.remove(big.pid)
			h.tick()
			h.requireKilled(303, 301)
			h.tick()
			h.requireKilled(303, 301)
			if tc.step {
				pod.resize(&stepper, 250*mib)
			}
			pod.setAnon(3800 * mib)
			h.tick()
			if got := endedPIDs(endedAtReading(h, 3800*mib)); !slices.Equal(got, tc.want) {
				t.Fatalf("at the urgent reading the guard ended %v, want %v: pid 300 grew 100 MiB since the stay's first kill; it ended %+v; the log:\n%s",
					got, tc.want, endedChoices(h), strings.Join(h.log.all(), "\n"))
			}
		})
	}
}

// At a reading at or above the urgent share in a stay with history, the guard ends a process that
// started during the stay and holds memory of its own, though it grew neither over the window nor
// since the stay's first kill and is not new to the stay; and in the wait after a kill such a
// process is a reason to act (INFRA-3531 R1 of spec version 45; INFRA-3368's architect's ruling of
// 2026-11-20T13:55Z and decision of 14:00Z, set b). The stay's first table, at 3200 MiB, lists
// pids 300 and 301; pid 310 starts after it, so no earlier table of the stay lists it, and the
// band's next two readings read it flat. Pid 300 grows 60 MiB in the band. Where the first reading
// at the mark is at or above the urgent share, 3800 MiB, the guard ends pid 300, which grew, and
// pid 310 beside it; where it is below, 3500 MiB, the guard ends pid 300 there, and at the next
// reading, 3800 MiB, nothing has grown since that kill and pid 310 is the one reason to act: the
// guard ends it. Pid 301, which the first table listed, flat, is ended at neither. At 00405eb3 the
// guard ended pid 300 alone at the reading at the mark in the first case, and nothing at the urgent
// reading in the second.
func TestMemoryGuardEndsAtAnUrgentReadingAProcessThatStartedDuringTheStayWithMemoryOfItsOwn(t *testing.T) {
	for _, tc := range []struct {
		name string
		// mark is the first reading at the mark, in MiB; worker and idle are the sizes of pids 310
		// and 301, in MiB.
		mark, worker, idle uint64
		want               []int
	}{
		{"at the reading at the mark", 3800, 250, 300, []int{300, 310}},
		{"as the one reason to act in the wait after a kill", 3500, 300, 150, []int{310}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			grower := fakeProcess{pid: 300, ppid: 100, start: 3000, args: []string{"python3", "grow.py"}, anon: 200 * mib}
			pod.add(agent(2*gib), grower, fakeProcess{pid: 301, ppid: 100, start: 3010, args: []string{"python3", "idle.py"}, anon: tc.idle * mib})
			pod.setAnon(3000 * mib)
			h := newHarness(t, pod, protect("tester", 100))
			h.signal.onKill = exitFreeing(pod, 0)
			h.run()
			pod.setAnon(3200 * mib)
			h.tick()
			pod.add(fakeProcess{pid: 310, ppid: 100, start: 3100, args: []string{"python3", "worker.py"}, anon: tc.worker * mib})
			pod.setAnon(3300 * mib)
			h.tick()
			pod.resize(&grower, 260*mib)
			pod.setAnon(3400 * mib)
			h.tick()
			h.requireKilled()
			pod.setAnon(tc.mark * mib)
			h.tick()
			if tc.mark < 3800 {
				h.requireKilled(300)
				pod.setAnon(3800 * mib)
				h.tick()
			}
			if got := endedPIDs(endedAtReading(h, 3800*mib)); !slices.Equal(got, tc.want) {
				t.Fatalf("at the urgent reading the guard ended %v, want %v: pid 310 started during the stay and holds memory of its own; it ended %+v; the log:\n%s",
					got, tc.want, endedChoices(h), strings.Join(h.log.all(), "\n"))
			}
		})
	}
}

// At a reading at or above the urgent share in a stay with history, the guard does not end a
// parent that grew in the band before the stay's first kill and has been flat since, as r206's 2.4
// GB parent (INFRA-3531 R1 of spec version 45; INFRA-3368's architect's ruling of
// 2026-11-20T13:55Z and decision of 14:00Z: growth since the stay's first kill, not growth during
// the stay, decides). Pid 700 grows from 500 to 800 MiB between the band's first two readings and
// holds; its child pid 800 steps 50 MiB at the band's last reading, and the guard ends it at the
// reading at the mark, 3500 MiB. Its child pid 801 steps 64 MiB after that kill, and at the urgent
// reading, 3800 MiB, the guard ends it, grown since the kill, and not the parent. At 00405eb3 the
// guard did the same.
func TestMemoryGuardDoesNotEndAtAnUrgentReadingAParentThatGrewInTheBandBeforeTheFirstKillAndHasBeenFlatSince(t *testing.T) {
	pod := newFakePod(t)
	parent := fakeProcess{pid: 700, ppid: 100, start: 5000, args: []string{"python3", "pool.py"}, anon: 500 * mib}
	first := fakeProcess{pid: 800, ppid: 700, start: 6000, args: []string{"python3", "grow.py"}, anon: 100 * mib}
	second := fakeProcess{pid: 801, ppid: 700, start: 6010, args: []string{"python3", "grow.py"}, anon: 120 * mib}
	pod.add(agent(2*gib), parent, first, second)
	pod.setAnon(3000 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	h.run()
	pod.setAnon(3200 * mib)
	h.tick()
	pod.resize(&parent, 800*mib)
	pod.setAnon(3300 * mib)
	h.tick()
	pod.setAnon(3400 * mib)
	h.tick()
	pod.resize(&first, 150*mib)
	pod.setAnon(3450 * mib)
	h.tick()
	h.requireKilled()
	pod.setAnon(3500 * mib)
	h.tick()
	h.requireKilled(800)
	pod.resize(&second, 184*mib)
	pod.setAnon(3800 * mib)
	h.tick()
	if slices.Contains(h.signal.kills(), parent.pid) {
		t.Fatalf("the guard ended the parent, pid 700, which grew in the band before the stay's first kill and has been flat since; it ended %+v; the log:\n%s",
			endedChoices(h), strings.Join(h.log.all(), "\n"))
	}
	h.requireKilled(800, 801)
}

// At a reading at or above the urgent share in a stay with history, the guard does not end a fork
// that started during the stay and ranks at nothing, its parent's read size covering its own: it
// holds no memory of its own (INFRA-3531 R1 of spec version 45; INFRA-3368's architect's ruling of
// 2026-11-20T13:55Z: "A fork still ranks by its size less its parent's, so a sleeping fork is not
// ended by this", and decision of 14:00Z, set b). The stay's first table lists the parent, pid 700,
// of 800 MiB, and its children pids 800 and 801, which run the grow program; pid 701, a fork of the
// parent that runs its program and reports its 800 MiB as its own, starts after that table, and
// the band reads it twice. The guard ends pid 800, which grew in the band, at the reading at the
// mark, 3500 MiB, and pid 801, grown since that kill, at the urgent reading, 3800 MiB, and not pid
// 701. At 00405eb3 the guard did the same.
func TestMemoryGuardDoesNotEndAtAnUrgentReadingAForkThatStartedDuringTheStayAndRanksAtNothing(t *testing.T) {
	pod := newFakePod(t)
	first := fakeProcess{pid: 800, ppid: 700, start: 6000, args: []string{"python3", "grow.py"}, anon: 100 * mib}
	second := fakeProcess{pid: 801, ppid: 700, start: 6010, args: []string{"python3", "grow.py"}, anon: 120 * mib}
	pod.add(agent(2*gib), fakeProcess{pid: 700, ppid: 100, start: 5000, args: []string{"python3", "pool.py"}, anon: 800 * mib}, first, second)
	pod.setAnon(3000 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	h.run()
	pod.setAnon(3200 * mib)
	h.tick()
	pod.add(fakeProcess{pid: 701, ppid: 700, start: 5100, args: []string{"python3", "pool.py"}, anon: 800 * mib})
	pod.setAnon(3300 * mib)
	h.tick()
	pod.resize(&first, 150*mib)
	pod.setAnon(3400 * mib)
	h.tick()
	h.requireKilled()
	pod.setAnon(3500 * mib)
	h.tick()
	h.requireKilled(800)
	pod.resize(&second, 184*mib)
	pod.setAnon(3800 * mib)
	h.tick()
	if slices.Contains(h.signal.kills(), 701) {
		t.Fatalf("the guard ended pid 701, a fork that started during the stay and ranks at nothing; it ended %+v; the log:\n%s",
			endedChoices(h), strings.Join(h.log.all(), "\n"))
	}
	h.requireKilled(800, 801)
}

// Where every process the guard may end is new to the stay, an urgent reading ends the window's
// growers alone beside its first kill, and no process that started during the stay or is new to it
// with memory of its own (INFRA-3531 R1 of spec version 45; INFRA-3368's architect's decision of
// 2026-11-20T14:00Z, on the ruling of 13:55Z: sets a and b apply only where the decision also
// holds a process it may end that is not new to the stay).
// TestMemoryGuardEndsAtAnUrgentReadingWhereEveryProcessIsNewTheFirstAndTheWindowsGrowersAlone
// holds no process started during the stay. Here the band holds one reading, 3400 MiB, after one
// below it, and its table lists pids 300, 301 and 303; pid 310, of 250 MiB, starts after it. At the
// reading at the mark, 3800 MiB, the reads again show pid 300 grown 60 MiB and pid 301 40 MiB, and
// the search finds pid 310. The guard ends pid 300 by its tier and pid 301 by the urgent rule, and
// neither pid 303 nor pid 310. At 00405eb3 the guard did the same.
func TestMemoryGuardEndsAtAnUrgentReadingWhereEveryProcessIsNewTheWindowsGrowersAloneThoughOneStartedDuringTheStay(t *testing.T) {
	pod := newFakePod(t)
	g300 := fakeProcess{pid: 300, ppid: 100, start: 3000, args: []string{"python3", "grow.py"}, anon: 200 * mib}
	g301 := fakeProcess{pid: 301, ppid: 100, start: 3010, args: []string{"python3", "grow.py"}, anon: 300 * mib}
	pod.add(agent(2*gib), g300, g301, fakeProcess{pid: 303, ppid: 100, start: 3030, args: []string{"python3", "idle.py"}, anon: 700 * mib})
	pod.setAnon(3000 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	h.run()
	pod.setAnon(3400 * mib)
	h.tick()
	h.requireKilled()
	pod.resize(&g300, g300.anon+60*mib)
	pod.resize(&g301, g301.anon+40*mib)
	pod.add(fakeProcess{pid: 310, ppid: 100, start: 3100, args: []string{"python3", "worker.py"}, anon: 250 * mib})
	pod.setAnon(3800 * mib)
	h.tick()
	got := endedChoices(h)
	var ended []string
	for _, c := range got {
		ended = append(ended, fmt.Sprintf("%d %s", c.pid, c.rule))
	}
	if want := []string{"300 grew", "301 urgent"}; !slices.Equal(ended, want) {
		t.Fatalf("at the urgent reading at the mark where every process is new the guard ended %+v, want pid 300 by rule=grew and pid 301 by rule=urgent alone; the log:\n%s",
			got, strings.Join(h.log.all(), "\n"))
	}
}

// A process that started in the interval just before the stay's first reading is listed by that
// reading's table, so it did not start during the stay: at a reading at or above the urgent share
// in a stay with history, where it has not grown since the stay's first kill nor over the window,
// the guard does not end it (INFRA-3531 R1 of spec version 45: "a process started during the stay
// is one that no earlier process table of the stay listed, by its pid and start time";
// INFRA-3368's architect's decision of 2026-11-20T14:06Z, on the ruling of 13:55Z and the decision
// of 14:00Z). The guard's reading before the stay, 3000 MiB, lists pids 300 and 301; pid 310, of
// 300 MiB, starts after it, and the stay's first reading, 3200 MiB, lists it. Pid 300 grows 50
// MiB in the band, and the guard ends it at the reading at the mark, 3500 MiB; pid 301 steps 64 MiB
// after that kill, and the guard ends it at the urgent reading, 3800 MiB, and not pid 310, flat
// since its start. At 00405eb3 the guard did the same.
func TestMemoryGuardDoesNotEndAtAnUrgentReadingAProcessTheStaysFirstTableListedThoughItStartedJustBeforeIt(t *testing.T) {
	pod := newFakePod(t)
	g300 := fakeProcess{pid: 300, ppid: 100, start: 3000, args: []string{"python3", "grow.py"}, anon: 200 * mib}
	g301 := fakeProcess{pid: 301, ppid: 100, start: 3010, args: []string{"python3", "grow.py"}, anon: 120 * mib}
	pod.add(agent(2*gib), g300, g301)
	pod.setAnon(3000 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	h.run()
	pod.add(fakeProcess{pid: 310, ppid: 100, start: 3100, args: []string{"python3", "worker.py"}, anon: 300 * mib})
	pod.setAnon(3200 * mib)
	h.tick()
	pod.setAnon(3300 * mib)
	h.tick()
	pod.resize(&g300, 250*mib)
	pod.setAnon(3400 * mib)
	h.tick()
	h.requireKilled()
	pod.setAnon(3500 * mib)
	h.tick()
	h.requireKilled(300)
	pod.resize(&g301, 184*mib)
	pod.setAnon(3800 * mib)
	h.tick()
	if slices.Contains(h.signal.kills(), 310) {
		t.Fatalf("the guard ended pid 310, which the stay's first table listed and which has not grown; it ended %+v; the log:\n%s",
			endedChoices(h), strings.Join(h.log.all(), "\n"))
	}
	h.requireKilled(300, 301)
}

// A fork that the search at the mark reads before its parent has no growth since the stay's first
// kill: its parent's read at that reading makes it a fork whether that read came before or after
// its own (discountFork), and a read that is a fork's read is its size as of that kill
// (firstReadSince; INFRA-3531 R1 of spec version 43, the order's third tier, and of spec version
// 46, the sets the urgent rule ends; INFRA-3368's architect's decision of 2026-11-20T08:13Z, item
// 2, and ruling of 13:55Z, by which a sleeping fork is not ended by the urgent clause). This is the
// finding of thread PRRT_kwDORFy7ds66JVV0 of review round 4 of cybermonklabs/legion#4273, and the
// deep review's two probes at 98207b42. Pid 400, python3 pool.py of 300 MiB, its fork pid 401,
// which runs its program and reports its pages as its own, and pid 402, python3 new.py of 450 MiB,
// start after the band's last reading. Where each smaps read at the mark takes 20 or 30 ms, the
// search reads pid 402, then pid 401, and stops before pid 400. With 0 ms reads it reads pid 400
// too, and the guard spares pid 401 at this head: those are the controls. Pid 401 never grows, so
// no rule ends it while its parent lives.
//   - At a later mark of the stay (forkReadBeforeItsParentAtALaterMark): at 98207b42 the search's
//     read of pid 401 gave it 0 as its size as of the stay's first kill (growthSinceStayKill).
//     Below the urgent share, after a fall to 3490 MiB, the guard ended pid 401 by
//     rule=grew-since-kill with less_parent=314572800, its whole size counted as growth, while pid
//     400 and the grower pid 301 lived. At the urgent share, at 3800 MiB, it ended pid 400 and, by
//     rule=urgent, pid 401.
//   - At the stay's first kill (forkReadBeforeItsParentAtTheFirstKill): the search reads after that
//     kill, which goes before it (endHeld), and at 98207b42 the guard kept the fork's first read, a
//     read made before its parent's, as its size as of that kill (keepKillSizes): 0. After a fall
//     to 3650 MiB it ended pid 401 by rule=grew-since-kill while pid 400 lived.
func TestMemoryGuardCountsNoGrowthSinceTheStaysFirstKillForAForkTheSearchReadBeforeItsParent(t *testing.T) {
	laterMark := func(urgent bool) func(*testing.T, time.Duration) (*harness, uint64) {
		return func(t *testing.T, perRead time.Duration) (*harness, uint64) {
			return forkReadBeforeItsParentAtALaterMark(t, urgent, perRead)
		}
	}
	for _, tc := range []struct {
		name string
		// run runs the case with each smaps read at the mark taking perRead, and answers the
		// harness and the case's last reading, in MiB.
		run     func(t *testing.T, perRead time.Duration) (*harness, uint64)
		perRead time.Duration
	}{
		{"later mark below the urgent share, parent left unread by the budget", laterMark(false), 20 * time.Millisecond},
		{"later mark below the urgent share, parent read at the mark", laterMark(false), 0},
		{"later mark at the urgent share, parent left unread by the budget", laterMark(true), 30 * time.Millisecond},
		{"later mark at the urgent share, parent read at the mark", laterMark(true), 0},
		{"stay's first kill, parent left unread by the budget", forkReadBeforeItsParentAtTheFirstKill, 20 * time.Millisecond},
		{"stay's first kill, parent read at the mark", forkReadBeforeItsParentAtTheFirstKill, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, last := tc.run(t, tc.perRead)
			log := strings.Join(h.log.all(), "\n")
			if len(endedAtReading(h, last*mib)) == 0 {
				t.Fatalf("the guard ended nothing at the last reading, %d MiB; it ended %+v; the log:\n%s", last, endedChoices(h), log)
			}
			for _, c := range endedChoices(h) {
				if c.pid == 401 {
					t.Fatalf("the guard ended pid 401 by rule=%s less_parent=%d, a fork of pid 400 that has not grown since its first read, while its parent lived; it ended %+v; the log:\n%s",
						c.rule, c.lessParent, endedChoices(h), log)
				}
			}
		})
	}
}

// forkReadBeforeItsParentAtALaterMark runs the deep review's probe of
// TestMemoryGuardCountsNoGrowthSinceTheStaysFirstKillForAForkTheSearchReadBeforeItsParent at a
// later mark of the stay, at the urgent share where urgent is set and below it otherwise, each
// smaps read at that mark taking perRead. It answers the harness and the last reading, in MiB.
// The stay to that mark's kill is forkAtALaterMark's, pid 401 running its parent's program: pid
// 300, python3 grow.py, grows in the band, and the reading at the mark, 3500 MiB, ends it: the
// stay's first kill. The reading dips below the mark in the band, which ends the rise and not the
// stay, and pids 400 to 402 start after the dip's last reading. The next reading at the mark,
// 3500 MiB, ends pid 402 by the new tier. Pid 402 lingers through the next reading and then exits.
//   - Below the urgent share: pid 301, python3 grow2.py, grows 100 MiB since the stay's first kill
//     in the dip, and the mark reads it again first, since it grew in the band. Pid 401 holds 5
//     MiB over its parent. The last reading, 3490 MiB, has fallen, and the next in the order ends.
//   - At the urgent share: pid 401 holds what its parent holds, and the last reading is 3800 MiB.
func forkReadBeforeItsParentAtALaterMark(t *testing.T, urgent bool, perRead time.Duration) (*harness, uint64) {
	t.Helper()
	last := uint64(3490)
	if urgent {
		last = 3800
	}
	pod, h := forkAtALaterMark(t, urgent, []string{"python3", "pool.py"}, perRead, nil)
	pod.setAnon(3500 * mib)
	h.tick()
	h.requireKilled(300, 402)
	h.signal.exit(402)
	pod.remove(402)
	pod.setAnon(last * mib)
	h.tick()
	return h, last
}

// forkAtALaterMark runs the stay of forkReadBeforeItsParentAtALaterMark to its later mark, and
// answers the pod and the harness once that mark, 3500 MiB, has ended pid 402: at the urgent share
// where urgent is set and below it otherwise, with pid 401, the child of pid 400, running python3
// with args where that mark lists it, at 305 MiB below the urgent share and 300 at it, and each
// smaps read at that mark taking perRead up to the mark's first kill. Pid 402 lingers after its
// kill. before has the harness set up before the guard runs: after the kills' onKill is set, so it
// can wrap or replace it, and before slowMark, which calls any smapsRead it sets.
func forkAtALaterMark(t *testing.T, urgent bool, args []string, perRead time.Duration, before func(h *harness)) (*fakePod, *harness) {
	t.Helper()
	// fork is pid 401's size, and dip the readings of the dip, in MiB.
	fork, dip := uint64(305), []uint64{3400, 3420, 3430, 3450}
	if urgent {
		fork, dip = 300, []uint64{3400, 3450}
	}
	pod := newFakePod(t)
	grower := fakeProcess{pid: 300, ppid: 100, start: 3000, args: []string{"python3", "grow.py"}, anon: 200 * mib}
	second := fakeProcess{pid: 301, ppid: 100, start: 3010, args: []string{"python3", "grow2.py"}, anon: 150 * mib}
	pod.add(agent(2*gib), grower, fakeProcess{pid: 303, ppid: 100, start: 3030, args: []string{"python3", "big.py"}, anon: 500 * mib})
	if !urgent {
		pod.add(second)
	}
	pod.setAnon(3000 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	exit := exitFreeing(pod, 0)
	var each *atomic.Int64
	h.signal.onKill = func(pid int) bool {
		// The reads after a kill cost nothing.
		each.Store(0)
		if pid == 402 {
			return false
		}
		return exit(pid)
	}
	if before != nil {
		before(h)
	}
	_, each = slowMark(h)
	h.run()
	pod.setAnon(3200 * mib)
	h.tick()
	pod.resize(&grower, 260*mib)
	pod.setAnon(3300 * mib)
	h.tick()
	pod.setAnon(3500 * mib)
	h.tick()
	h.requireKilled(300)
	if !urgent {
		pod.resize(&second, 250*mib)
	}
	for _, r := range dip {
		pod.setAnon(r * mib)
		h.tick()
	}
	pod.add(fakeProcess{pid: 400, ppid: 100, start: 4000, args: []string{"python3", "pool.py"}, anon: 300 * mib},
		fakeProcess{pid: 401, ppid: 400, start: 4010, args: args, anon: fork * mib},
		fakeProcess{pid: 402, ppid: 100, start: 4020, args: []string{"python3", "new.py"}, anon: 450 * mib})
	each.Store(int64(perRead))
	pod.setAnon(3500 * mib)
	h.tick()
	h.requireKilled(300, 402)
	return pod, h
}

// forkReadBeforeItsParentAtTheFirstKill runs the case of
// TestMemoryGuardCountsNoGrowthSinceTheStaysFirstKillForAForkTheSearchReadBeforeItsParent at the
// stay's first kill, each smaps read at the mark taking perRead, after the kill too. It answers
// the harness and the last reading, in MiB. The stay to that kill is forkAtTheFirstKill's, pid
// 401 running its parent's program: the band holds one reading, 3400 MiB, which reads pid 300,
// python3 grow.py of 420 MiB, alone, so at the mark every process is new to the stay and the
// urgent rule adds no process for the stay. Pid 300 steps 64 MiB and pids 400 to 402 start, pid
// 401 at 5 MiB over its parent. The first reading at the mark, 3800 MiB, at or above the urgent
// share, reads pid 300 again, ends it before the search, and then searches. The reading falls to
// 3700 MiB, below the urgent share, which ends pid 402, the largest new to the stay, and then to
// 3650 MiB, where the next in the order ends.
func forkReadBeforeItsParentAtTheFirstKill(t *testing.T, perRead time.Duration) (*harness, uint64) {
	t.Helper()
	pod, h := forkAtTheFirstKill(t, []string{"python3", "pool.py"}, perRead, nil)
	pod.setAnon(3700 * mib)
	h.tick()
	h.requireKilled(300, 402)
	pod.setAnon(3650 * mib)
	h.tick()
	return h, 3650
}

// forkAtTheFirstKill runs the stay of forkReadBeforeItsParentAtTheFirstKill to its first reading
// at the mark, and answers the pod and the harness once that reading, 3800 MiB, has ended pid 300,
// the stay's first kill: with pid 401, the child of pid 400, running python3 with args where that
// reading lists it, at 305 MiB, and each smaps read at that reading taking perRead, before and
// after the kill. Every killed process exits at its kill. before has the harness set up before
// the guard runs: after the kills' onKill is set, and before slowMark, which calls any smapsRead
// it sets.
func forkAtTheFirstKill(t *testing.T, args []string, perRead time.Duration, before func(h *harness)) (*fakePod, *harness) {
	t.Helper()
	pod := newFakePod(t)
	grower := fakeProcess{pid: 300, ppid: 100, start: 3000, args: []string{"python3", "grow.py"}, anon: 420 * mib}
	pod.add(agent(2*gib), grower)
	pod.setAnon(3000 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	if before != nil {
		before(h)
	}
	_, each := slowMark(h)
	h.run()
	pod.setAnon(3400 * mib)
	h.tick()
	pod.resize(&grower, 484*mib)
	pod.add(fakeProcess{pid: 400, ppid: 100, start: 4000, args: []string{"python3", "pool.py"}, anon: 300 * mib},
		fakeProcess{pid: 401, ppid: 400, start: 4010, args: args, anon: 305 * mib},
		fakeProcess{pid: 402, ppid: 100, start: 4020, args: []string{"python3", "new.py"}, anon: 450 * mib})
	each.Store(int64(perRead))
	pod.setAnon(3800 * mib)
	h.tick()
	each.Store(0)
	h.requireKilled(300)
	return pod, h
}

// At an urgent reading of the wait after a kill, whether the decision holds a process that is not
// new to the stay is read on the processes it reads at that reading, once the reads have left out
// what ended, and not on the reading before's: where the one process not new to the stay has
// ended, the urgent rule ends no process for the stay there (INFRA-3531 R1 of spec version 46;
// docs/kubernetes/the-memory-guard-in-the-controllers-pod.md, "The processes of the three sets end so only where the processes the guard
// may end at that decision, once the reads at the mark have left out those they could not read or
// that have ended, hold one that is not new to the stay", at every reading it kills at, a reading
// after a kill included; endUrgent). This is the finding of thread PRRT_kwDORFy7ds66JVV7 of review
// round 4 of cybermonklabs/legion#4273, and the code-quality pass's probe at 98207b42. Pid 300,
// python3 parent.py of 600 MiB, is read at every reading of the stay. Pid 301, python3 grow.py,
// grows at each band reading, and the reading at the mark, 3523 MiB, ends it. Pid 400, python3
// grow.py b of 300 MiB, and pid 401, python3 worker.py, start after that reading and are first read
// at the next, 3600 MiB, which ends nothing. Pid 300 then exits, pid 400 grows 50 MiB, and the next
// reading is 3800 MiB, 92.8% of the limit, at or above the urgent share. Pid 401 is new to the stay
// and has not grown: the guard ends pid 400, grown since the kill, and not pid 401, whatever their
// rank at the reading before. At 98207b42 the guard ended pid 401 by rule=urgent where it held 150
// MiB and so ranked after pid 400 at the reading before, since the reads again counted the history
// of that reading's set (endKnown), and spared it at 350 MiB, where it ranked before pid 400.
func TestMemoryGuardEndsNoProcessForTheStayAtAnUrgentReadingOfTheWaitWhereTheOneNotNewToItHasEnded(t *testing.T) {
	for _, tc := range []struct {
		name string
		// worker is pid 401's size, in MiB.
		worker uint64
	}{
		{"401 ranks after 400", 150},
		{"401 ranks before 400", 350},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			first := fakeProcess{pid: 301, ppid: 100, start: 5100, args: []string{"python3", "grow.py"}, anon: 300 * mib}
			pod.add(agent(2*gib), fakeProcess{pid: 300, ppid: 100, start: 5000, args: []string{"python3", "parent.py"}, anon: 600 * mib}, first)
			pod.setAnon(3100 * mib)
			h := newHarness(t, pod, protect("tester", 100))
			h.signal.onKill = exitFreeing(pod, 0)
			h.run()
			for _, r := range []uint64{3200, 3300, 3400} {
				pod.resize(&first, first.anon+10*mib)
				pod.setAnon(r * mib)
				h.tick()
			}
			h.requireKilled()
			pod.resize(&first, first.anon+10*mib)
			pod.setAnon(3523 * mib)
			h.tick()
			h.requireKilled(301)
			grower := fakeProcess{pid: 400, ppid: 100, start: 7000, args: []string{"python3", "grow.py", "b"}, anon: 300 * mib}
			pod.add(grower, fakeProcess{pid: 401, ppid: 100, start: 7100, args: []string{"python3", "worker.py"}, anon: tc.worker * mib})
			pod.setAnon(3600 * mib)
			h.tick()
			h.requireKilled(301)
			pod.remove(300)
			pod.resize(&grower, grower.anon+50*mib)
			pod.setAnon(3800 * mib)
			h.tick()
			if got := h.signal.kills(); !slices.Equal(got, []int{301, 400}) {
				t.Fatalf("the guard killed %v, want [301 400]: at the urgent reading pid 300, the one process not new to the stay, has ended, so the urgent rule ends no process for the stay; it ended %+v; the log:\n%s",
					got, endedChoices(h), strings.Join(h.log.all(), "\n"))
			}
			h.requireKilled(301, 400)
		})
	}
}

// After a kill at a later mark of the stay, the processes the guard read at that reading are in
// the order of ends with their growth since the stay's first kill, the order's third tier, so the
// reads again at the next urgent reading of the wait take the growers before a larger process that
// never grew (endKnown, lastRead; INFRA-3531 R1 of spec versions 34 and 43, in the order
// verification version 36 states). This is the finding of thread PRRT_kwDORFy7ds66JVWL of review
// round 4 of cybermonklabs/legion#4273. Pid 700, python3 pool.py of 1 GiB, is flat throughout.
// Pid 300, python3 grow.py, grows in the band, and the reading at the mark, 3500 MiB, ends it: the
// stay's first kill. Pids 301 and 302, python3 grow.py of 150 and 160 MiB, then step 64 MiB each,
// and the reading dips below the mark in the band, where they are flat. Pid 303, python3 grow.py,
// steps at the dip's last reading, and the next reading at the mark, 3500 MiB, ends it on the
// band's reads. Pids 301 and 302 step again, and the next reading, 3800 MiB, is at or above the
// urgent share: the guard reads them again before pid 700. At 98207b42 the guard ranked that mark's
// reads after its kill with no growth since the stay's first kill, and read pid 700 first.
func TestMemoryGuardReadsAgainTheGrowersSinceTheStaysFirstKillBeforeALargerFlatProcessAfterAKillAtALaterMark(t *testing.T) {
	pod := newFakePod(t)
	parent := fakeProcess{pid: 700, ppid: 100, start: 5000, args: []string{"python3", "pool.py"}, anon: gib}
	first := fakeProcess{pid: 300, ppid: 700, start: 6000, args: []string{"python3", "grow.py"}, anon: 200 * mib}
	growers := []*fakeProcess{
		{pid: 301, ppid: 700, start: 6010, args: []string{"python3", "grow.py"}, anon: 150 * mib},
		{pid: 302, ppid: 700, start: 6020, args: []string{"python3", "grow.py"}, anon: 160 * mib},
	}
	late := fakeProcess{pid: 303, ppid: 700, start: 6030, args: []string{"python3", "grow.py"}, anon: 100 * mib}
	pod.add(agent(gib), parent, first, *growers[0], *growers[1], late)
	pod.setAnon(3000 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	reads := recordReads(h)
	h.signal.onKill = exitFreeing(pod, 0)
	h.run()
	pod.setAnon(3200 * mib)
	h.tick()
	pod.resize(&first, 260*mib)
	pod.setAnon(3300 * mib)
	h.tick()
	pod.setAnon(3500 * mib)
	h.tick()
	h.requireKilled(300)
	for _, g := range growers {
		pod.resize(g, g.anon+64*mib)
	}
	for _, r := range []uint64{3400, 3410, 3420} {
		pod.setAnon(r * mib)
		h.tick()
	}
	pod.resize(&late, 164*mib)
	pod.setAnon(3430 * mib)
	h.tick()
	pod.setAnon(3500 * mib)
	h.tick()
	h.requireKilled(300, 303)
	requireChosenBy(h, 303, "grew", "band")
	for _, g := range growers {
		pod.resize(g, g.anon+64*mib)
	}
	before := len(reads())
	pod.setAnon(3800 * mib)
	h.tick()
	var order []int
	for _, r := range reads()[before:] {
		if !r.scan {
			order = append(order, r.pid)
		}
	}
	parentAt := slices.Index(order, parent.pid)
	for _, g := range growers {
		if at := slices.Index(order, g.pid); at < 0 || parentAt >= 0 && parentAt < at {
			t.Fatalf("at the urgent reading of the wait the guard read the smaps of %v in that order, want pids 301 and 302, grown 64 MiB since the stay's first kill, before pid 700, flat since before it; the log:\n%s",
				order, strings.Join(h.log.all(), "\n"))
		}
	}
	h.requireKilled(300, 303, 302, 301)
}

// A fork first read after the stay's first kill takes its size at that first reading as its size as
// of the stay's first kill, since its first read is a fork's (firstReadSince), and keeps it at the
// readings after: a size taken again is taken only within that first reading (procReads.firstTaken,
// cleared at the process's next reading), so a step at a later reading counts as growth since the
// stay's first kill (INFRA-3531 R1 of spec version 43; INFRA-3368's architect's decision of
// 2026-11-20T08:13Z, item 2). As TestMemoryGuardEndsAtAnUrgentReadingAProcessThatGrewSinceTheStaysFirstKill,
// whose stay this is, with a flat pool parent, pid 400, python3 pool.py at 500 MiB, beside it: the
// guard ends pid 303, the largest, at the reading at the mark, and pid 400 forks pid 401, which runs
// its program and reports its 500 MiB as its own. The guard first reads pid 401 at the reading after
// that kill, at 500 MiB, and pid 401 steps to 600 MiB before the next, where pid 303 still lingers.
// Once pid 303 has exited the guard ends pid 301, the one grown most over the window, and three readings
// later, at the urgent reading, 3800 MiB, pid 401's step is older than the window and older than
// that second kill. The guard ends pid 401 there beside pid 300,
// each grown 100 MiB since the stay's first kill, and neither the parent nor pid 304.
func TestMemoryGuardKeepsTheFirstReadingsSizeOfAForkFirstReadAfterTheStaysFirstKill(t *testing.T) {
	pod := newFakePod(t)
	worker := fakeProcess{pid: 300, ppid: 100, start: 3000, args: []string{"python3", "worker.py"}, anon: 300 * mib}
	grower := fakeProcess{pid: 301, ppid: 100, start: 3010, args: []string{"python3", "grow.py"}, anon: 200 * mib}
	stepper := fakeProcess{pid: 302, ppid: 100, start: 3020, args: []string{"python3", "grow.py"}, anon: 150 * mib}
	big := fakeProcess{pid: 303, ppid: 100, start: 3030, args: []string{"python3", "big.py"}, anon: 600 * mib}
	idle := fakeProcess{pid: 304, ppid: 100, start: 3040, args: []string{"python3", "idle.py"}, anon: 100 * mib}
	parent := fakeProcess{pid: 400, ppid: 100, start: 3050, args: []string{"python3", "pool.py"}, anon: 500 * mib}
	pod.add(agent(2*gib), worker, grower, stepper, big, idle, parent)
	pod.setAnon(3000 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	exit := exitFreeing(pod, 0)
	h.signal.onKill = func(pid int) bool {
		// Pid 303 lingers after its kill until the test has it exit.
		if pid == big.pid {
			return false
		}
		return exit(pid)
	}
	h.run()
	for _, r := range []uint64{3200, 3300} {
		pod.setAnon(r * mib)
		h.tick()
	}
	h.requireKilled()
	pod.setAnon(3500 * mib)
	h.tick()
	h.requireKilled(303)
	requireChosenBy(h, 303, "largest", "band")
	fork := fakeProcess{pid: 401, ppid: 400, start: 3200, args: []string{"python3", "pool.py"}, anon: 500 * mib}
	pod.add(fork)
	pod.resize(&worker, 400*mib)
	pod.resize(&grower, 350*mib)
	pod.setAnon(3600 * mib)
	h.tick()
	h.requireKilled(303)
	pod.resize(&fork, 600*mib)
	h.tick()
	h.requireKilled(303)
	h.signal.exit(big.pid)
	pod.remove(big.pid)
	h.tick()
	h.requireKilled(303, 301)
	for range 2 {
		h.tick()
		h.requireKilled(303, 301)
	}
	pod.setAnon(3800 * mib)
	h.tick()
	if got, want := endedPIDs(endedAtReading(h, 3800*mib)), []int{300, 401}; !slices.Equal(got, want) {
		t.Fatalf("at the urgent reading the guard ended %v, want %v: pid 401, a fork first read after the stay's first kill at 500 MiB, grew 100 MiB at a later reading; it ended %+v; the log:\n%s",
			got, want, endedChoices(h), strings.Join(h.log.all(), "\n"))
	}
}

// At an urgent reading of the wait after a kill, a process not new to the stay that the reads again
// read and ended there is one the decision holds, so the urgent rule ends the stay's sets beside
// it, though the full read after that kill leaves it out (watchUrgent, endKnown's history;
// INFRA-3531 R1 of spec version 46; docs/kubernetes/the-memory-guard-in-the-controllers-pod.md, "The processes of the three sets end so
// only where the processes the guard may end at that decision ... hold one that is not new to the
// stay"). As TestMemoryGuardEndsNoProcessForTheStayAtAnUrgentReadingOfTheWaitWhereTheOneNotNewToItHasEnded,
// whose stay this is, but pid 300, python3 parent.py of 600 MiB and the one process not new to the
// stay, grows 50 MiB after the reading at 3600 MiB instead of exiting, and pid 400 stays flat. At the
// urgent reading, 3800 MiB, the reads again read pids 400 and 401, both new to the stay and flat,
// then pid 300, which grew since the kill, and end pid 300 and with it pids 400 and 401 by
// rule=urgent, each started during the stay with memory of its own, on the history they took
// before their first read: pid 300 is not new to the stay and still runs. The full read after
// those kills holds none of them, so this test does not reach the full read's history
// (watchUrgent), which
// TestMemoryGuardEndsAtTheFullReadOfAnUrgentReadingOfTheWaitTheStaysSetsOnTheHistoryItsReadsAgainTook
// covers. A guard that left the stay's sets to the full read and took its history from that read's
// processes alone, with no process not new to the stay left among them, ended pid 300 alone.
func TestMemoryGuardEndsTheStaysSetsAtAnUrgentReadingOfTheWaitWhereItsReadsAgainEndedTheOneNotNewToIt(t *testing.T) {
	pod := newFakePod(t)
	first := fakeProcess{pid: 301, ppid: 100, start: 5100, args: []string{"python3", "grow.py"}, anon: 300 * mib}
	old := fakeProcess{pid: 300, ppid: 100, start: 5000, args: []string{"python3", "parent.py"}, anon: 600 * mib}
	pod.add(agent(2*gib), old, first)
	pod.setAnon(3100 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	h.run()
	for _, r := range []uint64{3200, 3300, 3400} {
		pod.resize(&first, first.anon+10*mib)
		pod.setAnon(r * mib)
		h.tick()
	}
	h.requireKilled()
	pod.resize(&first, first.anon+10*mib)
	pod.setAnon(3523 * mib)
	h.tick()
	h.requireKilled(301)
	pod.add(fakeProcess{pid: 400, ppid: 100, start: 7000, args: []string{"python3", "grow.py", "b"}, anon: 300 * mib},
		fakeProcess{pid: 401, ppid: 100, start: 7100, args: []string{"python3", "worker.py"}, anon: 150 * mib})
	pod.setAnon(3600 * mib)
	h.tick()
	h.requireKilled(301)
	pod.resize(&old, old.anon+50*mib)
	pod.setAnon(3800 * mib)
	h.tick()
	got := slices.Sorted(slices.Values(h.signal.kills()))
	if !slices.Equal(got, []int{300, 301, 400, 401}) || h.signal.kills()[1] != 300 {
		t.Fatalf("the guard killed %v, want 301, then 300 and beside it 400 and 401: at the urgent reading the reads again ended pid 300, not new to the stay, so the decision holds it and the urgent rule ends the stay's sets; it ended %+v; the log:\n%s",
			h.signal.kills(), endedChoices(h), strings.Join(h.log.all(), "\n"))
	}
}

// At an urgent reading of the wait after a kill, the urgent rule's kills of the stay's sets that
// the reads again read go before the full read, where the decision holds a process not new to the
// stay: each one they read after their first kill as soon as they have read it, though they read
// that process after it, and each one they read before that kill with that kill, before the next
// read. The full read lists the processes and reads every smaps the reads again did not, and those
// kills must not wait for it (endKnown; INFRA-3531 R1 of spec version 43 in the order verification
// version 36 states, and of spec versions 46 and 48; INFRA-3368's architect, 2026-11-21T08:54Z,
// item 1: "The early kills at the wait's urgent reading must not wait for the full read"). This is
// the finding of thread PRRT_kwDORFy7ds66UWBx of review round 5 of cybermonklabs/legion#4273, and
// the deep review's probe at c1c86b9e. As
// TestMemoryGuardEndsTheStaysSetsAtAnUrgentReadingOfTheWaitWhereItsReadsAgainEndedTheOneNotNewToIt,
// whose stay this is: pid 300, python3 parent.py of 600 MiB, is read at every reading of the stay;
// pid 301, python3 grow.py, grows at each band reading, and the reading at the mark, 3523 MiB, ends
// it. Pid 400, python3 grow.py b of 300 MiB, and pid 401, python3 worker.py, start after that
// reading and are first read at the next, 3600 MiB, which ends nothing and ranks the two, both new
// to the stay, by size. Pid 400 then grows 50 MiB, and pid 302, a sleeping fork of pid 300 that
// runs its program, starts: the full read alone reads it, and its smaps read takes 200 ms of the
// guard's clock, as the full read of the tester's run r17 at 41d4f45b took 205 ms. At the urgent
// reading, 3800 MiB, the reads again read pids 400 and 401 in the order of the reading before, then
// pid 300, flat and the one process not new to the stay. They end pid 400, grown since the kill,
// first, and the guard ends pid 401, new to the stay and flat with memory of its own, by
// rule=urgent at pid 400's time, before the full read reads pid 302. Each subtest is one order:
//   - "401 ranks after 400": pid 401 holds 150 MiB, so the reading at 3600 MiB ranks them [400 401
//     300], the order of the deep review's probe, and the reads again end pid 401 as soon as they
//     have read it. At c1c86b9e the reads again took the history on the processes they had read
//     so far, so they spared pid 401, read before pid 300, and the full read's endUrgent ended it
//     200 ms after pid 400, with 2 kills sent before the full read reached pid 302; 98207b42 sent
//     all three kills before it.
//   - "401 ranks before 400": pid 401 holds 350 MiB, more than pid 400's 300 MiB, so the reading
//     at 3600 MiB ranks them [401 400 300], and the reads again end pid 401 with their first kill,
//     of pid 400: the order can put a process of the sets before the first that grew since the
//     kill. Where endKnown ended by the urgent rule only the processes it read after its first
//     kill, the full read's endUrgent ended pid 401 200 ms after pid 400, with 2 kills sent before
//     it read pid 302.
func TestMemoryGuardEndsAtAnUrgentReadingOfTheWaitTheSetsItReadAgainBeforeItReadsOneNotNewToTheStayBeforeTheFullRead(t *testing.T) {
	// fullRead is what the full read's smaps read of pid 302 takes of the guard's clock.
	const fullRead = 200 * time.Millisecond
	for _, tc := range []struct {
		name string
		// worker is pid 401's size, in MiB.
		worker uint64
		// first and then are pids 400 and 401 in the order the reads again read them, that of the
		// reading at 3600 MiB, which ranks the larger of the two first.
		first, then int
		// why is what the reads again read before the full read that ends pid 401 there.
		why string
	}{
		{"401 ranks after 400", 150, 400, 401, "the reads again read pid 401, of the stay's sets, and pid 300, not new to the stay, before the full read"},
		{"401 ranks before 400", 350, 401, 400, "the reads again read pid 401, of the stay's sets, before pid 400, the first they ended"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			first := fakeProcess{pid: 301, ppid: 100, start: 5100, args: []string{"python3", "grow.py"}, anon: 300 * mib}
			old := fakeProcess{pid: 300, ppid: 100, start: 5000, args: []string{"python3", "parent.py"}, anon: 600 * mib}
			pod.add(agent(2*gib), old, first)
			pod.setAnon(3100 * mib)
			h := newHarness(t, pod, protect("tester", 100))
			h.signal.onKill = exitFreeing(pod, 0)
			reads := recordReads(h)
			record := h.g.smapsRead
			h.g.smapsRead = func(pid int) {
				record(pid)
				if pid == 302 {
					h.clock.advance(fullRead)
				}
			}
			h.run()
			for _, r := range []uint64{3200, 3300, 3400} {
				pod.resize(&first, first.anon+10*mib)
				pod.setAnon(r * mib)
				h.tick()
			}
			h.requireKilled()
			pod.resize(&first, first.anon+10*mib)
			pod.setAnon(3523 * mib)
			h.tick()
			h.requireKilled(301)
			grower := fakeProcess{pid: 400, ppid: 100, start: 7000, args: []string{"python3", "grow.py", "b"}, anon: 300 * mib}
			pod.add(grower, fakeProcess{pid: 401, ppid: 100, start: 7100, args: []string{"python3", "worker.py"}, anon: tc.worker * mib})
			pod.setAnon(3600 * mib)
			h.tick()
			h.requireKilled(301)
			// Pid 400 steps after the reading at 3600 MiB, and pid 302, which the full read alone
			// reads, starts.
			pod.resize(&grower, grower.anon+50*mib)
			pod.add(fakeProcess{pid: 302, ppid: 300, start: 7200, args: []string{"python3", "parent.py"}, anon: 600 * mib})
			before := len(reads())
			pod.setAnon(3800 * mib)
			h.tick()
			log := strings.Join(h.log.all(), "\n")
			if got := h.signal.kills(); !slices.Equal(got, []int{301, 400, 401}) {
				t.Fatalf("the guard killed %v, want [301 400 401]; it ended %+v; the log:\n%s", got, endedChoices(h), log)
			}
			h.requireKilled(301, 400, 401)
			var order []int
			sentBefore := -1
			for _, r := range reads()[before:] {
				if r.scan {
					continue
				}
				order = append(order, r.pid)
				if r.pid == 302 {
					sentBefore = r.killsBefore
				}
			}
			if i, j := slices.Index(order, tc.first), slices.Index(order, tc.then); i < 0 || j < 0 || i > j {
				t.Fatalf("at the urgent reading the guard read the smaps of %v in that order, want pid %d before pid %d: the reading at 3600 MiB ranked pid %d, the larger of the two new to the stay, first; the log:\n%s",
					order, tc.first, tc.then, tc.first, log)
			}
			if sentBefore < 0 {
				t.Fatalf("at the urgent reading the full read did not read pid 302's smaps; the log:\n%s", log)
			}
			kills := h.killed()
			if grew, set := kills[1], kills[2]; set.Rule != ruleUrgent || !set.At.Equal(grew.At) || sentBefore != 3 {
				t.Fatalf("pid 401's kill by rule=%s went +%s after pid 400's, and the full read read pid 302's smaps with %d kills sent before it; want pid 401's kill by rule=urgent at pid 400's time, and 3 kills sent before that read: %s; the log:\n%s",
					set.Rule, set.At.Sub(grew.At), sentBefore, tc.why, log)
			}
		})
	}
}

// A fork that the search at a later mark reads before its parent has its size as of the kill that
// follows from a fork's read, whether the same search reads the parent after it (row (1) of the
// fork-flag table above asOfKill) or the budget stops the search before that parent, the kill
// goes, and the full read after the kill reads the parent (row (2)): the search's read found its
// parent's program, and the parent has a read at that reading, so it is a fork's read
// (startedSince in the first case, settleForks in the second; procReads.read), and firstReadSince
// takes the same per-read flag. So once the fork runs a program of its own, its size as of the
// kill counts from 0, all that program holds is growth since the kill, and the guard goes on
// (asOfKill, keepKillSizes, keepGrowth; INFRA-3531 R1 of spec versions 43 and 48: "ends the next
// process in the same order at once, but only while a process it may end has grown since the
// previous kill"; INFRA-3368's architect's decision of 2026-11-20T08:13Z, item 1, and its ruling of
// 2026-11-20 by which a size as of a kill from a fork's read counts from 0 at a reading that finds
// the process running another program; INFRA-3368's architect, 2026-11-21T08:54Z, item 2, and its
// rule of 2026-11-21T16:43Z, item 1). This is the finding of thread PRRT_kwDORFy7ds66UWB0 of review
// round 5 of cybermonklabs/legion#4273, and the deep review's probe at c1c86b9e, run r40's shape.
// The stay and the later mark are forkAtALaterMark's below the urgent share: the search at the
// mark, 3500 MiB, reads pid 402, python3 new.py of 450 MiB, then pid 401, a fork of pid 400,
// python3 pool.py, that runs its program at 305 MiB, and, where each smaps read takes 20 ms, stops
// before pid 400; with 0 ms reads it reads pid 400 too, the control. The guard ends pid 402 by the
// new tier, on the search's sizes. Each case's reads of pids 400 and 401 before that kill, and pid
// 401's reads at the kill's reading with the flags discountFork set on them, are those of its row,
// and pid 401's size as of the kill is 305 MiB from a fork's read. Pid 402 lingers through the next
// reading, where pid 401 runs python3 build.py at 40 MiB. Pid 402 then exits, pid 401 grows to 140
// MiB, and the next reading, 3505 MiB, has not fallen: the guard goes on there and ends pid 400,
// first in its order. At c1c86b9e, and at 98207b42, the control gave the kills [300 402 400]; where
// the budget stopped the search, asOfKill took the search's read of pid 401 by the flag
// discountFork set on it, no fork's, so its size as of the kill was 305 MiB, its program's 140 MiB
// were no growth since the kill, and the kills were [300 402]: no go-on.
func TestMemoryGuardCountsItsProgramsGrowthSinceTheKillForAForkTheSearchReadBeforeItsParentBeforeTheKill(t *testing.T) {
	for _, tc := range []struct {
		name string
		// perRead is what each smaps read at the later mark takes of the guard's clock.
		perRead time.Duration
		// search are pids 400 and 401 as the later mark read their smaps before its kill, in that
		// order, and atReading pid 401's reads at that mark with the flags discountFork set on them.
		search    []int
		atReading []forkRead
	}{
		{"control, the search reads pid 400 after pid 401", 0,
			[]int{401, 400}, []forkRead{{size: 305 * mib, fork: true}, {size: 305 * mib, fork: true}}},
		{"the budget stops the search before pid 400", 20 * time.Millisecond,
			[]int{401}, []forkRead{{size: 305 * mib}, {size: 305 * mib, fork: true}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads func() []smapsReadAt
			pod, h := forkAtALaterMark(t, false, []string{"python3", "pool.py"}, tc.perRead, func(h *harness) { reads = recordReads(h) })
			requireChosenBy(h, 402, "new", "search")
			// The reads of pids 400 and 401 before the kill of pid 402, the stay's second kill.
			var search []int
			for _, r := range reads() {
				if !r.scan && r.killsBefore == 1 && (r.pid == 400 || r.pid == 401) {
					search = append(search, r.pid)
				}
			}
			key := procKey{pid: 401, start: 4010}
			if r := h.g.sizes[key]; !slices.Equal(search, tc.search) || r.readBefore || r.beforeKill != 1 || !slices.Equal(r.atReading, tc.atReading) {
				t.Fatalf("before the kill of pid 402 the guard read the smaps of %v of pids 400 and 401 in that order, and pid 401's reads at that reading are %+v, %d of them before the kill (an earlier read %t); want %v, and %+v, one before the kill and none earlier: the case this test is about did not occur; the log:\n%s",
					search, r.atReading, r.beforeKill, r.readBefore, tc.search, tc.atReading, strings.Join(h.log.all(), "\n"))
			}
			requireSizeAsOfKill(t, h.g.atKill, key, forkRead{size: 305 * mib, fork: true},
				"as of the kill of pid 402: the search's read of it found its parent's program, which that reading read, so it is a fork's read")
			// Pid 401 runs a program of its own after the kill's reading; pid 402 lingers.
			pod.add(fakeProcess{pid: 401, ppid: 400, start: 4010, args: []string{"python3", "build.py"}, anon: 40 * mib})
			pod.setAnon(3500 * mib)
			h.tick()
			h.requireKilled(300, 402)
			if asOf, kept := h.g.atKill[procKey{pid: 401, start: 4010}]; !kept || !asOf.fork {
				t.Errorf("pid 401's size as of the kill of pid 402 is %d MiB from a read with fork=%t (kept %t), want a fork's read, which counts from 0 now that pid 401 runs python3 build.py (keepGrowth): every read of pid 401 at the kill's reading was a fork's read",
					asOf.size/mib, asOf.fork, kept)
			}
			h.signal.exit(402)
			pod.remove(402)
			// Pid 401's program grows 100 MiB; the reading has not fallen.
			pod.add(fakeProcess{pid: 401, ppid: 400, start: 4010, args: []string{"python3", "build.py"}, anon: 140 * mib})
			pod.setAnon(3505 * mib)
			h.tick()
			if got := h.signal.kills(); !slices.Equal(got, []int{300, 402, 400}) {
				t.Fatalf("the guard killed %v, want [300 402 400]: at 3505 MiB, not fallen, pid 401's program has grown 140 MiB since the kill of pid 402, counted from 0, so the guard goes on; it ended %+v; the log:\n%s",
					got, endedChoices(h), strings.Join(h.log.all(), "\n"))
			}
			h.requireKilled(300, 402, 400)
		})
	}
}

// A fork that the search at a later mark reads before its parent, where the budget stops the
// search before that parent and the kill goes, and that runs a program of its own before the full
// read after the kill, which reads the parent, has its size as of the kill 0, no fork's: the
// search's read found its parent's program and the parent has a read at that reading, so it is a
// fork's read, though discountFork set no flag on it and the full read finds the fork running
// another program (settleForks, procReads.read; row (2) of the fork-flag table above asOfKill).
// That read is the fork's one read before the kill, and it is of another program than the one the
// fork runs now, so the fork has no read of its program before the kill, and the guard read it
// before the kill (asOfKill; INFRA-3368's architect's rule of 2026-11-21T16:43Z on INFRA-3531 R1 of
// spec version 48, dispatch://INFRA-3531/comment/4c8b69b6-6047-4b2b-9380-55e6536809aa, item 1:
// "With no such read, the size is 0, unless the guard never read the process before the kill").
// All that program holds is growth since the kill, so the guard goes on (INFRA-3531 R1 of spec
// version 43: "ends the next process in the same order at once, but only while a process it may
// end has grown since the previous kill"). Its size as of the stay's first kill is the search's
// read, a fork's read, 305 MiB (firstReadSince). This is the probe of the efficiency review in the
// simplify pass of 6a1d8e2f. The stay and the later mark are the budget case of
// TestMemoryGuardCountsItsProgramsGrowthSinceTheKillForAForkTheSearchReadBeforeItsParentBeforeTheKill,
// but pid 401 runs python3 build.py from the kill of pid 402 on: the full read after that kill
// reads it at atKill MiB. Pid 402 lingers through the next reading and then exits, and the reading
// after, 3505 MiB, has not fallen.
//   - Its program grows from 40 to 140 MiB: 100 MiB over the window, since the full read's read of
//     it, so the order's first tier puts it first, and the guard ends it (rule=grew).
//   - Its program holds 140 MiB from the kill on: it grew over no window, and the guard ends pid
//     400, first by its growth since the stay's first kill, 300 MiB from 0, before pid 401's 140
//     MiB, counted from 0 now that it is no fork, and pid 301's 100 (rule=grew-since-kill). The
//     efficiency review's probe asked for these kills, [300 402 400], of the first case, whose
//     order its window growth decides.
//
// At 6a1d8e2f no read of pid 401 was a fork's read, so its size as of the kill was 305 MiB, no
// fork's, which counts whatever it runs, its program's growth since the kill was hidden, and the
// kills were [300 402]: no go-on.
func TestMemoryGuardCountsItsProgramsGrowthSinceTheKillForAForkThatRunsItsOwnProgramBeforeTheFullRead(t *testing.T) {
	for _, tc := range []struct {
		name string
		// atKill is pid 401's size from the kill of pid 402 on, at which it runs python3 build.py.
		atKill uint64
		// ended is the third kill, by rule.
		ended endedChoice
	}{
		{"its program grows over the window after the kill", 40, endedChoice{401, "grew", "reading", 0}},
		{"its program is flat after the kill", 140, endedChoice{400, "grew-since-kill", "reading", 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads func() []smapsReadAt
			pod, h := forkAtALaterMark(t, false, []string{"python3", "pool.py"}, 20*time.Millisecond, func(h *harness) {
				reads = recordReads(h)
				kill := h.signal.onKill
				h.signal.onKill = func(pid int) bool {
					if pid == 402 {
						h.pod.add(fakeProcess{pid: 401, ppid: 400, start: 4010, args: []string{"python3", "build.py"}, anon: tc.atKill * mib})
					}
					return kill(pid)
				}
			})
			// The reads of pids 400 and 401 after the kill of pid 300, at the later mark.
			var atMark []smapsReadAt
			for _, r := range reads() {
				if !r.scan && r.killsBefore > 0 && (r.pid == 400 || r.pid == 401) {
					atMark = append(atMark, smapsReadAt{pid: r.pid, killsBefore: r.killsBefore})
				}
			}
			key := procKey{pid: 401, start: 4010}
			want := []forkRead{{size: 305 * mib}, {size: tc.atKill * mib}}
			wantReads := []smapsReadAt{{pid: 401, killsBefore: 1}, {pid: 400, killsBefore: 2}, {pid: 401, killsBefore: 2}}
			if r := h.g.sizes[key]; !slices.Equal(atMark, wantReads) || r.readBefore || r.beforeKill != 1 || !slices.Equal(r.atReading, want) {
				t.Fatalf("at the later mark the guard read the smaps of pids 400 and 401 as %+v, and pid 401's reads there are %+v, %d of them before the kill (an earlier read %t); want %+v, the search's read of pid 401 before the kill of pid 402 and the full read's of both after it, and %+v, one before the kill and none earlier: the case this test is about did not occur; the log:\n%s",
					atMark, r.atReading, r.beforeKill, r.readBefore, wantReads, want, strings.Join(h.log.all(), "\n"))
			}
			requireSizeAsOfKill(t, h.g.atKill, key, forkRead{},
				"as of the kill of pid 402: its one read before that kill, the search's, is a fork's read of its parent's program, and it runs python3 build.py now")
			requireSizeAsOfKill(t, h.g.atFirstKill, key, forkRead{size: 305 * mib, fork: true},
				"as of the stay's first kill: its first read after that kill, the search's, found its parent's program, which that reading read")
			pod.setAnon(3500 * mib)
			h.tick()
			h.requireKilled(300, 402)
			h.signal.exit(402)
			pod.remove(402)
			pod.add(fakeProcess{pid: 401, ppid: 400, start: 4010, args: []string{"python3", "build.py"}, anon: 140 * mib})
			pod.setAnon(3505 * mib)
			h.tick()
			if got, want := h.signal.kills(), []int{300, 402, tc.ended.pid}; !slices.Equal(got, want) {
				t.Fatalf("the guard killed %v, want %v: at 3505 MiB, not fallen, pid 401's program has grown 140 MiB since the kill of pid 402, counted from 0, so the guard goes on; it ended %+v; the log:\n%s",
					got, want, endedChoices(h), strings.Join(h.log.all(), "\n"))
			}
			if got := endedChoices(h)[2]; got != tc.ended {
				t.Errorf("the guard's third kill is %+v, want %+v", got, tc.ended)
			}
		})
	}
}

// A fork that the search at a later mark reads before its parent, where the budget stops the
// search before that parent and the kill goes, and whose smaps the full read after the kill cannot
// read while it reads the parent, has the search's read as a fork's read: it found its parent's
// program, and that reading read the parent, though no pass of the reading reads the fork again
// (settleForks, procReads.read; row (2) of the fork-flag table above asOfKill; INFRA-3368's
// architect's rule of 2026-11-21T16:43Z on INFRA-3531 R1 of spec version 48,
// dispatch://INFRA-3531/comment/4c8b69b6-6047-4b2b-9380-55e6536809aa, item 1). That read is its
// size as of the kill, 305 MiB from a fork's read, and the program it found, its parent's, is the
// fork's program from then on (forkProgram). The stay and the later mark are forkAtALaterMark's,
// each smaps read there taking 20 ms, and pid 402 exits at its kill. Pid 400 then ends, and at the
// next reading, 3500 MiB, not fallen, pid 401, an orphan now that still runs that program at 305
// MiB, is still a fork (row (5); INFRA-3368's architect's answer of 2026-11-20T09:24Z), so that size
// counts, it has not grown since the kill, and the guard ends nothing. A guard that settled the
// read's flag and not the fork's program counted the orphan from 0, saw 305 MiB of growth since the
// kill and ended it; at 6a1d8e2f the search's read was no fork's read, so pid 401's size as of the
// kill was 305 MiB, no fork's.
func TestMemoryGuardTakesTheSearchsReadOfAForkAsAForksReadWhereTheFullReadReadsItsParentAndNotTheFork(t *testing.T) {
	// hide has the full read after the kill of pid 402 find no smaps of pid 401.
	hide := true
	pod, h := forkAtALaterMark(t, false, []string{"python3", "pool.py"}, 20*time.Millisecond, func(h *harness) {
		h.g.smapsRead = func(pid int) {
			if pid == 401 && hide && h.signal.sent.Load() == 2 {
				hide = false
				if err := os.Remove(filepath.Join(h.pod.proc, "401", "smaps")); err != nil {
					t.Errorf("hiding pid 401's smaps: %v", err)
				}
			}
		}
		// Pid 402 exits at its kill.
		kill, exit := h.signal.onKill, exitFreeing(h.pod, 0)
		h.signal.onKill = func(pid int) bool { return kill(pid) || exit(pid) }
	})
	key := procKey{pid: 401, start: 4010}
	want := []forkRead{{size: 305 * mib}}
	if r := h.g.sizes[key]; hide || r.readBefore || r.beforeKill != 1 || !slices.Equal(r.atReading, want) {
		t.Fatalf("pid 401's reads at the later mark are %+v, %d of them before the kill (an earlier read %t; the full read found no smaps of it: %t); want %+v, the search's alone, before the kill: the case this test is about did not occur; the log:\n%s",
			r.atReading, r.beforeKill, r.readBefore, !hide, want, strings.Join(h.log.all(), "\n"))
	}
	requireSizeAsOfKill(t, h.g.atKill, key, forkRead{size: 305 * mib, fork: true},
		"as of the kill of pid 402: the search's read of it found its parent's program, which the full read read")
	// Pid 400 ends; pid 401, an orphan now, still runs its program, and its smaps reads again.
	pod.remove(400)
	pod.add(fakeProcess{pid: 401, ppid: 1, start: 4010, args: []string{"python3", "pool.py"}, anon: 305 * mib})
	pod.setAnon(3500 * mib)
	h.tick()
	if got := h.signal.kills(); !slices.Equal(got, []int{300, 402}) {
		t.Fatalf("the guard killed %v, want [300 402]: at 3500 MiB, not fallen, pid 401 is an orphan that still runs its parent's program, a fork, at the 305 MiB of its fork's read before the kill of pid 402, so nothing has grown since that kill; it ended %+v; the log:\n%s",
			got, endedChoices(h), strings.Join(h.log.all(), "\n"))
	}
}

// A read of a fork that found its parent's program is no fork's read where the guard first reads
// that parent only at a later reading: the parent's program counts only as read at the same
// reading or earlier in the stay (settleForks, procReads.read; INFRA-3368's architect's rule of
// 2026-11-21T16:43Z on INFRA-3531 R1 of spec version 48,
// dispatch://INFRA-3531/comment/4c8b69b6-6047-4b2b-9380-55e6536809aa, item 1). The stay and the
// later mark are forkAtALaterMark's, with no budget, and pid 402 exits at its kill; but pid 400's
// smaps cannot be read at the later mark, so the search and the full read after the kill read pid
// 401, which runs pid 400's program at 305 MiB, and not pid 400. At the next reading, 3490 MiB,
// fallen and still at the mark, pid 400's smaps reads again and pid 401's cannot, so the guard
// reads pid 400 for the first time there and not pid 401, and ends the next in its order. Pid
// 401's size as of that kill is its last read, at the later mark, 305 MiB from no fork's read: no
// read of its parent came at that reading or before it. A guard that settled pid 401's reads of
// the later mark at the next reading, against pid 400's read there, took them for a fork's reads.
func TestMemoryGuardTakesNoForksReadFromAParentFirstReadAtALaterReading(t *testing.T) {
	// hidden is the pid whose smaps the guard's reads find missing, 0 for none.
	var hidden atomic.Int64
	hidden.Store(400)
	pod, h := forkAtALaterMark(t, false, []string{"python3", "pool.py"}, 0, func(h *harness) {
		h.g.smapsRead = func(pid int) {
			if int64(pid) == hidden.Load() {
				if err := os.Remove(filepath.Join(h.pod.proc, strconv.Itoa(pid), "smaps")); err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Errorf("hiding pid %d's smaps: %v", pid, err)
				}
			}
		}
		// Pid 402 exits at its kill.
		kill, exit := h.signal.onKill, exitFreeing(h.pod, 0)
		h.signal.onKill = func(pid int) bool { return kill(pid) || exit(pid) }
	})
	parent, key := procKey{pid: 400, start: 4000}, procKey{pid: 401, start: 4010}
	want := []forkRead{{size: 305 * mib}, {size: 305 * mib}}
	if r, kept := h.g.sizes[parent]; kept || !slices.Equal(h.g.sizes[key].atReading, want) {
		t.Fatalf("after the later mark the guard keeps pid 400's reads %+v (kept %t), and pid 401's reads there are %+v; want none of pid 400, and %+v: the case this test is about did not occur; the log:\n%s",
			r.atReading, kept, h.g.sizes[key].atReading, want, strings.Join(h.log.all(), "\n"))
	}
	hidden.Store(401)
	pod.add(fakeProcess{pid: 400, ppid: 100, start: 4000, args: []string{"python3", "pool.py"}, anon: 300 * mib})
	pod.setAnon(3490 * mib)
	h.tick()
	if got := h.signal.kills(); len(got) != 3 {
		t.Fatalf("the guard killed %v, want a third kill at 3490 MiB, fallen and still at the mark; the log:\n%s", got, strings.Join(h.log.all(), "\n"))
	}
	if r := h.g.sizes[key]; !slices.Equal(r.atReading, want) {
		t.Fatalf("pid 401's reads are %+v, want %+v, those of the later mark: the next reading did not read it; the log:\n%s", r.atReading, want, strings.Join(h.log.all(), "\n"))
	}
	requireSizeAsOfKill(t, h.g.atKill, key, forkRead{size: 305 * mib},
		"as of the third kill: its last read, at the later mark, where the guard read no smaps of its parent")
}

// A process whose reads at the reading of a kill, both before that kill, are first a fork's read
// and then, once it runs a program of its own, a read that is no fork's, has its size as of the
// kill from the read of the program it runs now, and that size counts whatever it runs next
// (asOfKill, anotherProgram, keepGrowth; INFRA-3531 R1 of spec version 43: "ends the next process
// in the same order at once, but only while a process it may end has grown since the previous
// kill"; INFRA-3368's architect's decision of 2026-11-20 that keepKillSizes states: "the lowest of
// the process's reads of the program it runs now"). This is the finding of thread
// PRRT_kwDORFy7ds66ZPu6 of review round 6 of cybermonklabs/legion#4273, and the deep review's
// probe at 6b8c4d9b (forkExecsAtTheMark): at the reading at the mark the reads again read pid 301,
// a fork of pid 300 that runs its program at 260 MiB, as a fork's read; between that read and the
// assessment's read of the same reading pid 301 runs python3 build.py of 150 MiB, and act then ends
// pid 300. Pid 301 is flat after the kill and the next reading has not fallen, so nothing grew
// since the kill: no go-on. In the control pid 301 runs its parent's program throughout, and its
// size as of the kill is its fork's read of 260 MiB. At 6b8c4d9b forkAtReading flagged both reads
// of the exec case a fork's, so pid 301's size as of the kill was 150 MiB from a fork's read, which
// counts from 0 once pid 301 is no fork: the guard saw 150 MiB of growth since the kill and ended
// pid 301 too, the kills [300 301]. The tester's mutants a2 and a4 (test handoff version 20) keep
// that fork test and fail here as 6b8c4d9b does. The mutant a1, the newest read's flag with no
// read of another program skipped, passes, since the new program's read is the lower one here;
// TestMemoryGuardTakesTheNewProgramsReadAsTheSizeAsOfAKillWhereTheForksReadAtThatReadingIsLower
// kills it.
func TestMemoryGuardTakesNoGrowthSinceAKillFromAForkThatRunsItsOwnProgramBetweenTwoReadsOfTheKillsReading(t *testing.T) {
	for _, tc := range []struct {
		name string
		exec forkExec
		// want is pid 301's size as of the kill of pid 300.
		want forkRead
	}{
		{"control: pid 301 stays a fork", noExec, forkRead{size: 260 * mib, fork: true}},
		{"pid 301 runs its own program between its two reads before the kill", execBetweenTheReads, forkRead{size: 150 * mib}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, asOf := forkExecsAtTheMark(t, 260, 260, tc.exec)
			if asOf != tc.want {
				t.Errorf("pid 301's size as of the kill of pid 300 is %d MiB from a read with fork=%t, want %d MiB with fork=%t: the size of the program pid 301 runs at its newest read before the kill",
					asOf.size/mib, asOf.fork, tc.want.size/mib, tc.want.fork)
			}
			if got := h.signal.kills(); !slices.Equal(got, []int{300}) {
				t.Fatalf("the guard killed %v, want [300]: pid 301 is flat since the kill of pid 300 and the reading has not fallen, so there is no go-on; it ended %+v; the log:\n%s",
					got, endedChoices(h), strings.Join(h.log.all(), "\n"))
			}
			h.requireKilled(300)
		})
	}
}

// As TestMemoryGuardTakesNoGrowthSinceAKillFromAForkThatRunsItsOwnProgramBetweenTwoReadsOfTheKillsReading,
// but the fork's read at the mark is the lower one: pid 301, at 260 MiB in the band, holds 100 MiB
// at the reads again, a fork's read, and then runs python3 build.py of 150 MiB before the
// assessment's read (forkExecsAtTheMark). Its size as of the kill of pid 300 is 150 MiB, no fork's,
// the read of the program it runs now: its fork's read of 100 MiB is of another program, so it is
// no size of that program (asOfKill, anotherProgram; INFRA-3531 R1 of spec version 43; INFRA-3368's
// architect's decision of 2026-11-20 that keepKillSizes states: "the lowest of the process's reads
// of the program it runs now"). Pid 301 is flat at 150 MiB after the kill and the next reading has
// not fallen, so the guard does not go on. This kills the tester's mutant a1 of thread
// PRRT_kwDORFy7ds66ZPu6 of review round 6 of cybermonklabs/legion#4273 (test handoff version 20):
// the newest read's flag given to every read of the kill's reading, with no read of another program
// skipped, takes the fork's 100 MiB as a size that is no fork's, sees 50 MiB of growth since the
// kill and ends pid 301. At 6b8c4d9b, and with the mutants a2 and a4, the size is 100 MiB from a
// fork's read, which counts from 0 now that pid 301 is no fork, and the guard ends pid 301 too: the
// finding of that thread.
func TestMemoryGuardTakesTheNewProgramsReadAsTheSizeAsOfAKillWhereTheForksReadAtThatReadingIsLower(t *testing.T) {
	h, asOf := forkExecsAtTheMark(t, 260, 100, execBetweenTheReads)
	if want := (forkRead{size: 150 * mib}); asOf != want {
		t.Errorf("pid 301's size as of the kill of pid 300 is %d MiB from a read with fork=%t, want %d MiB with fork=%t: its read of python3 build.py, and not its lower read of its parent's program",
			asOf.size/mib, asOf.fork, want.size/mib, want.fork)
	}
	if got := h.signal.kills(); !slices.Equal(got, []int{300}) {
		t.Fatalf("the guard killed %v, want [300]: pid 301's program held 150 MiB at a read before the kill of pid 300 and is flat since, and the reading has not fallen, so there is no go-on; it ended %+v; the log:\n%s",
			got, endedChoices(h), strings.Join(h.log.all(), "\n"))
	}
	h.requireKilled(300)
}

// A process that runs a program of its own between the band's last reading and the reading of the
// kill has its size as of the kill from its reads at that reading, and not from its last read
// before it, a fork's read of its parent's program, though that read is the lower one (asOfKill,
// anotherProgram; INFRA-3531 R1 of spec version 43; INFRA-3368's architect's decision of 2026-11-20
// that keepKillSizes states: "the lowest of the process's reads of the program it runs now, from
// its last read that finished before the kills' reading up to the decision's read", and of
// 2026-11-20T08:13Z, item 1, by which a read is of another program than a later one where it was a
// fork's read and the later one is not). Pid 301, a fork of pid 300 at 260 MiB in the band, holds
// 100 MiB at the band's last reading, a fork's read, and runs python3 build.py of 150 MiB before the
// reading at the mark (forkExecsAtTheMark), so both its reads there, before the kill of pid 300, are
// of that program. Its size as of the kill is 150 MiB, no fork's; it is flat after the kill and the
// next reading has not fallen, so the guard does not go on. This kills the tester's mutant a4 of
// thread PRRT_kwDORFy7ds66ZPu6 of review round 6 of cybermonklabs/legion#4273 (test handoff version
// 20): the reading before's read taken whatever its program keeps the fork's read of 100 MiB, which
// counts from 0 now that pid 301 is no fork, sees 150 MiB of growth since the kill and ends pid 301.
func TestMemoryGuardTakesTheNewProgramsReadAsTheSizeAsOfAKillWhereTheReadingBeforeReadAForkLower(t *testing.T) {
	h, asOf := forkExecsAtTheMark(t, 100, 0, execBeforeTheMark)
	if want := (forkRead{size: 150 * mib}); asOf != want {
		t.Errorf("pid 301's size as of the kill of pid 300 is %d MiB from a read with fork=%t, want %d MiB with fork=%t: its reads of python3 build.py at the kill's reading, and not its lower fork's read at the reading before",
			asOf.size/mib, asOf.fork, want.size/mib, want.fork)
	}
	if got := h.signal.kills(); !slices.Equal(got, []int{300}) {
		t.Fatalf("the guard killed %v, want [300]: pid 301's program held 150 MiB at each read of the kill's reading and is flat since, and the reading has not fallen, so there is no go-on; it ended %+v; the log:\n%s",
			got, endedChoices(h), strings.Join(h.log.all(), "\n"))
	}
	h.requireKilled(300)
}

// forkExec is where pid 301 of forkExecsAtTheMark runs a program of its own.
type forkExec int

const (
	// noExec: it runs its parent's program throughout.
	noExec forkExec = iota
	// execBetweenTheReads: between the reads again at the mark (endHeld) and the assessment's read
	// of that reading, both before the kill.
	execBetweenTheReads
	// execBeforeTheMark: between the band's last reading and the reading at the mark.
	execBeforeTheMark
)

// forkExecsAtTheMark runs the deep review's probe of thread PRRT_kwDORFy7ds66ZPu6 of review round 6
// of cybermonklabs/legion#4273 (6b8c4d9b), and answers the harness after the reading after the
// kill, with pid 301's size as of the kill as the reading at the mark kept it (atKill). The agent,
// pid 100, is protected at 2 GiB; pid 300, python3 pool.py, holds 600 MiB; pid 301, its fork, runs
// its program at 200 MiB at the band's first reading, at 260 MiB from the next, and at last MiB at
// the band's last reading; pid 303, python3 big.py, holds 500 MiB; and pid 302, python3 new.py of
// 450 MiB, starts before the band's last reading, so it is new to the stay at the mark. Pid 301
// holds atMark MiB at the reading at the mark, 3500 MiB, below the urgent share, where exec is not
// execBeforeTheMark. Nothing has grown by the held reads there, so the reads again read pid 301,
// which grew in the band, and pid 302, and choose pid 302 by the new tier; pid 302 has ended when
// its kill is to go (onOpen), so endHeld sends nothing and the assessment of the same reading reads
// pid 301 again. Where exec says, pid 301 runs python3 build.py of 150 MiB, a program of its own.
// Its band reads of 260 MiB are in the window at the mark, so no read of it there grew over the
// window, and act ends pid 300, the largest. The next reading, 3500 MiB, has not fallen, and pid
// 301 is flat. It fails unless pid 301's reads are those of the case: a fork's read of last MiB at
// the band's last reading, and two reads at the mark, both before the kill, each a fork's read of
// atMark MiB before the exec and a read of 150 MiB that is no fork's after it.
func forkExecsAtTheMark(t *testing.T, last, atMark uint64, exec forkExec) (*harness, forkRead) {
	t.Helper()
	pod := newFakePod(t)
	parent := fakeProcess{pid: 300, ppid: 100, start: 3000, args: []string{"python3", "pool.py"}, anon: 600 * mib}
	fork := fakeProcess{pid: 301, ppid: 300, start: 3010, args: []string{"python3", "pool.py"}, anon: 200 * mib}
	own := fakeProcess{pid: 301, ppid: 300, start: 3010, args: []string{"python3", "build.py"}, anon: 150 * mib}
	pod.add(agent(2*gib), parent, fork, fakeProcess{pid: 303, ppid: 100, start: 3030, args: []string{"python3", "big.py"}, anon: 500 * mib})
	pod.setAnon(3000 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	armed := false
	h.signal.onOpen = func(pid int) {
		if pid != 302 || !armed {
			return
		}
		armed = false
		// Pid 302 has ended since its read: its kill is not sent.
		pod.remove(302)
		if exec == execBetweenTheReads {
			pod.add(own)
		}
	}
	h.run()
	pod.setAnon(3100 * mib)
	h.tick()
	// Pid 301 grows in the band, then is flat for the window before the band's last reading.
	pod.resize(&fork, 260*mib)
	pod.setAnon(3150 * mib)
	h.tick()
	for _, r := range []uint64{3200, 3250, 3300} {
		pod.setAnon(r * mib)
		h.tick()
	}
	pod.add(fakeProcess{pid: 302, ppid: 100, start: 3020, args: []string{"python3", "new.py"}, anon: 450 * mib})
	pod.resize(&fork, last*mib)
	pod.setAnon(3350 * mib)
	h.tick()
	h.requireKilled()
	// Pid 301's reads at the mark: a fork's read of atMark MiB while it runs its parent's program,
	// and a read that is no fork's once it runs its own.
	want := []forkRead{{size: atMark * mib, fork: true}, {size: atMark * mib, fork: true}}
	switch exec {
	case execBeforeTheMark:
		pod.add(own)
		want[0], want[1] = forkRead{size: own.anon}, forkRead{size: own.anon}
	case execBetweenTheReads:
		pod.resize(&fork, atMark*mib)
		want[1] = forkRead{size: own.anon}
	default:
		pod.resize(&fork, atMark*mib)
	}
	armed = true
	pod.setAnon(3500 * mib)
	h.tick()
	if got := h.signal.kills(); !slices.Equal(got, []int{300}) {
		t.Fatalf("at the mark the guard killed %v, want [300]; it ended %+v; the log:\n%s", got, endedChoices(h), strings.Join(h.log.all(), "\n"))
	}
	key := procKey{pid: 301, start: 3010}
	if r, before := h.g.sizes[key], (forkRead{size: last * mib, fork: true}); !r.readBefore || r.before != before || r.beforeKill != 2 || !slices.Equal(r.atReading, want) {
		t.Fatalf("pid 301's last read before the reading at the mark is %+v (kept %t), and its reads there are %+v, %d of them before the kill; want %+v, and %+v, both before the kill: the case this test is about did not occur; the log:\n%s",
			r.before, r.readBefore, r.atReading, r.beforeKill, before, want, strings.Join(h.log.all(), "\n"))
	}
	asOf := h.g.atKill[key]
	// Not fallen, below the urgent share; pid 301 is flat.
	pod.setAnon(3500 * mib)
	h.tick()
	return h, asOf
}

// A fork that the guard first reads after a kill, at the kill's reading, has its size as of the
// kill from a fork's read where its first read there, made before its parent's, found its parent's
// program, though discountFork set no flag on that read: that reading read the parent, and its
// later read of the fork, made after the parent's, is a fork's read too (settleForks,
// procReads.read; row (2) of the fork-flag table above asOfKill). So once it runs a program of its
// own, that size counts from 0, all that program holds is growth since the kill, and the guard
// goes on (asOfKill, keepGrowth; INFRA-3531 R1 of spec version 43: "ends the next process in the
// same order at once, but only while a process it may end has grown since the previous kill";
// INFRA-3368's architect's decision of 2026-11-20 that keepKillSizes states: "its first read after
// the kills only where the guard never read it before them", and its ruling of 2026-11-20 by which
// a size as of a kill from a fork's read counts from 0 at a reading that finds the process running
// another program; INFRA-3368's architect, 2026-11-21T08:54Z, item 2). The stay is
// forkReadBeforeItsParentAtTheFirstKill's, each smaps read at the mark taking 20 ms: the first
// reading at the mark, 3800 MiB, at or above the urgent share, reads pid 300 again and ends it, the
// stay's first kill; the search after that kill reads pid 402, then pid 401, a fork of pid 400 that
// runs its program and reports 305 MiB, and stops before pid 400, so discountFork sets no flag on
// that read of pid 401; the full read after the kill reads pid 400 and flags its own read of pid
// 401 a fork's. Pid 401 then runs python3 build.py of 140 MiB, and the next reading, 3800 MiB, has
// not fallen: pid 401's program has grown 140 MiB since the kill, counted from 0, so the guard goes
// on and ends pid 402, the largest new to the stay. This kills the tester's mutant a2 of thread
// PRRT_kwDORFy7ds66ZPu6 of review round 6 of cybermonklabs/legion#4273 (test handoff version 20):
// the flag discountFork set on the first read after the kill keeps 305 MiB as a size that is no
// fork's, so the 140 MiB of pid 401's program are no growth since the kill, and the guard ends
// nothing. Where pid 401 runs a program of its own before the full read,
// TestMemoryGuardTakesTheSearchsForkReadAsTheSizeAsOfTheStaysFirstKillForAForkThatRunsItsOwnProgramBeforeTheFullRead
// has the case.
func TestMemoryGuardCountsItsProgramsGrowthSinceTheKillForAForkTheSearchReadBeforeItsParentAfterTheKill(t *testing.T) {
	pod := newFakePod(t)
	grower := fakeProcess{pid: 300, ppid: 100, start: 3000, args: []string{"python3", "grow.py"}, anon: 420 * mib}
	pod.add(agent(2*gib), grower)
	pod.setAnon(3000 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	reads := recordReads(h)
	_, each := slowMark(h)
	h.signal.onKill = exitFreeing(pod, 0)
	h.run()
	pod.setAnon(3400 * mib)
	h.tick()
	pod.resize(&grower, 484*mib)
	pod.add(fakeProcess{pid: 400, ppid: 100, start: 4000, args: []string{"python3", "pool.py"}, anon: 300 * mib},
		fakeProcess{pid: 401, ppid: 400, start: 4010, args: []string{"python3", "pool.py"}, anon: 305 * mib},
		fakeProcess{pid: 402, ppid: 100, start: 4020, args: []string{"python3", "new.py"}, anon: 450 * mib})
	each.Store(int64(20 * time.Millisecond))
	atMark := len(reads())
	pod.setAnon(3800 * mib)
	h.tick()
	each.Store(0)
	h.requireKilled(300)
	var afterKill []int
	for _, r := range reads()[atMark:] {
		if !r.scan && r.killsBefore > 0 && (r.pid == 400 || r.pid == 401) {
			afterKill = append(afterKill, r.pid)
		}
	}
	key := procKey{pid: 401, start: 4010}
	want := []forkRead{{size: 305 * mib}, {size: 305 * mib, fork: true}}
	if r := h.g.sizes[key]; !slices.Equal(afterKill, []int{401, 400, 401}) || r.readBefore || r.beforeKill != 0 || !slices.Equal(r.atReading, want) {
		t.Fatalf("after the kill of pid 300 the guard read the smaps of %v of pids 400 and 401 in that order, and pid 401's reads at that reading are %+v, %d of them before the kill (an earlier read %t); want [401 400 401], and %+v, none before the kill and none earlier: the case this test is about did not occur; the log:\n%s",
			afterKill, r.atReading, r.beforeKill, r.readBefore, want, strings.Join(h.log.all(), "\n"))
	}
	if asOf, kept := h.g.atKill[key]; !kept || asOf != (forkRead{size: 305 * mib, fork: true}) {
		t.Errorf("pid 401's size as of the kill of pid 300 is %d MiB from a read with fork=%t (kept %t), want 305 MiB from a fork's read, which counts from 0 once pid 401 runs a program of its own (keepGrowth): its last read at the kill's reading is a fork's read",
			asOf.size/mib, asOf.fork, kept)
	}
	// Pid 401 runs a program of its own; the reading has not fallen.
	pod.add(fakeProcess{pid: 401, ppid: 400, start: 4010, args: []string{"python3", "build.py"}, anon: 140 * mib})
	pod.setAnon(3800 * mib)
	h.tick()
	if got := h.signal.kills(); !slices.Equal(got, []int{300, 402}) {
		t.Fatalf("the guard killed %v, want [300 402]: at 3800 MiB, not fallen, pid 401's program has grown 140 MiB since the kill of pid 300, counted from 0, so the guard goes on and ends pid 402, the largest new to the stay; it ended %+v; the log:\n%s",
			got, endedChoices(h), strings.Join(h.log.all(), "\n"))
	}
	h.requireKilled(300, 402)
}

// A process the guard first reads after the stay's first kill, whose first read there finds it
// running a program of its own and whose later read at the same reading finds it running its
// parent's program, a fork's read, takes its sizes as of that kill by its first read's own flag,
// no fork's: a read's flag is never taken from a read of another program
// (procReads.read, asOfKill, firstReadSince; INFRA-3531 R1 of spec version 43: "ends the next
// process in the same order at once, but only while a process it may end has grown since the
// previous kill", and of spec versions 34 and 37, the order's third tier; INFRA-3368's architect's
// rule of 2026-11-21, dispatch://INFRA-3531/comment/4c8b69b6-6047-4b2b-9380-55e6536809aa, item 1:
// "The flag belongs to each read on its own. It is never copied from a read of another program",
// and its decision of 2026-11-20T08:13Z, item 2, by which a process that is no fork at its first
// read after the stay's first kill counts from 0 in the third tier). The stay is
// forkAtTheFirstKill's, as that of
// TestMemoryGuardCountsItsProgramsGrowthSinceTheKillForAForkTheSearchReadBeforeItsParentAfterTheKill,
// but pid 401, a child of pid 400, runs python3 build.py of 305 MiB where the search after the kill
// of pid 300 lists it, and runs its parent's program, python3 pool.py, from the search's smaps read
// of it on: the full read after that kill reads pid 400 and flags its own read of pid 401 a fork's.
// So pid 401's size as of the kill is its first read, 305 MiB from no fork's read, which counts
// whatever it runs next, and its size as of the stay's first kill is 0, from which the third tier
// counts it. At the next reading, 3800 MiB, not fallen, pid 401 holds 305 MiB, and nothing has
// grown since the kill, so the guard ends nothing, and pid 401's growth since the stay's first kill
// is its 305 MiB:
//   - It runs its parent's program. A guard that took the later read's flag for its first read, as
//     a guard that takes any read's flag does in firstReadSince, counted it in the third tier from
//     305 MiB, a fork's read, and saw no growth since the stay's first kill.
//   - It runs python3 build.py again. A guard that took the later read's flag for its first read,
//     as the newest read's flag or any read's at the kill's reading, counted it from 0 since the
//     kill, now that it is no fork, saw 305 MiB of growth since the kill and went on.
func TestMemoryGuardTakesNoForksFlagFromALaterReadOfItsParentsProgramForAProcessFirstReadAfterTheStaysFirstKill(t *testing.T) {
	for _, tc := range []struct {
		name string
		// args is what pid 401 runs at the reading after the kill.
		args []string
	}{
		{"it runs its parent's program", []string{"python3", "pool.py"}},
		{"it runs its own program again", []string{"python3", "build.py"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads func() []smapsReadAt
			// execs has pid 401 run its parent's program from its first smaps read on, the
			// search's after the kill of pid 300.
			execs := true
			pod, h := forkAtTheFirstKill(t, []string{"python3", "build.py"}, 20*time.Millisecond, func(h *harness) {
				reads = recordReads(h)
				record := h.g.smapsRead
				h.g.smapsRead = func(pid int) {
					record(pid)
					if pid == 401 && execs {
						execs = false
						h.pod.add(fakeProcess{pid: 401, ppid: 400, start: 4010, args: []string{"python3", "pool.py"}, anon: 305 * mib})
					}
				}
			})
			var afterKill []int
			for _, r := range reads() {
				if !r.scan && r.killsBefore > 0 && (r.pid == 400 || r.pid == 401) {
					afterKill = append(afterKill, r.pid)
				}
			}
			key := procKey{pid: 401, start: 4010}
			want := []forkRead{{size: 305 * mib}, {size: 305 * mib, fork: true}}
			if r := h.g.sizes[key]; execs || !slices.Equal(afterKill, []int{401, 400, 401}) || r.readBefore || r.beforeKill != 0 || !slices.Equal(r.atReading, want) {
				t.Fatalf("after the kill of pid 300 the guard read the smaps of %v of pids 400 and 401 in that order (pid 401's program changed at its first read: %t), and pid 401's reads at that reading are %+v, %d of them before the kill (an earlier read %t); want [401 400 401], and %+v, none before the kill and none earlier: the case this test is about did not occur; the log:\n%s",
					afterKill, !execs, r.atReading, r.beforeKill, r.readBefore, want, strings.Join(h.log.all(), "\n"))
			}
			requireSizeAsOfKill(t, h.g.atKill, key, forkRead{size: 305 * mib},
				"as of the kill of pid 300: its first read after the kill found python3 build.py, and takes no flag from its later read of its parent's program")
			requireSizeAsOfKill(t, h.g.atFirstKill, key, forkRead{},
				"as of the stay's first kill: its first read after that kill is no fork's read, so the third tier counts it from 0")
			pod.add(fakeProcess{pid: 401, ppid: 400, start: 4010, args: tc.args, anon: 305 * mib})
			pod.setAnon(3800 * mib)
			h.tick()
			if got := h.signal.kills(); !slices.Equal(got, []int{300}) {
				t.Fatalf("the guard killed %v, want [300]: at 3800 MiB, not fallen, nothing has grown since the kill of pid 300, pid 401 at the 305 MiB of its first read after it, from no fork's read; it ended %+v; the log:\n%s",
					got, endedChoices(h), strings.Join(h.log.all(), "\n"))
			}
			h.requireKilled(300)
			since, read := uint64(0), false
			for _, c := range h.g.lastRead {
				if c.PID == key.pid && c.StartTime == key.start {
					since, read = c.sinceFirstKill, true
				}
			}
			if !read || since != 305*mib {
				t.Fatalf("at the next reading pid 401's growth since the stay's first kill is %d MiB (read %t), want 305 MiB, from 0: its first read after that kill is no fork's read",
					since/mib, read)
			}
		})
	}
}

// A fork that the guard first reads after the stay's first kill, at that kill's reading, where the
// search reads it before its parent and stops, and that runs a program of its own before the full
// read after the kill, which reads the parent, has its sizes as of that kill from the search's read
// of it, a fork's read: that read found its parent's program and the parent has a read at that
// reading, though discountFork set no flag on it and the full read finds the fork running another
// program (settleForks, procReads.read; row (2) of the fork-flag table above asOfKill, with the kill
// before the search). The guard never read the fork before the kill, so its size as of the kill is
// its first read after it, with that read's own flag, and so is its size as of the stay's first
// kill (asOfKill, firstReadSince; INFRA-3368's architect's rule of 2026-11-21T16:43Z on INFRA-3531
// R1 of spec version 48, dispatch://INFRA-3531/comment/4c8b69b6-6047-4b2b-9380-55e6536809aa, item 1,
// and its decision of 2026-11-20 that keepKillSizes states: "its first read after the kills only
// where the guard never read it before them"). That size counts from 0 now that the fork is no
// fork, so all its program holds is growth since the kill (keepGrowth; INFRA-3531 R1 of spec
// version 43: "every process the guard already knows grew since the previous kill is ended before
// the guard reads the other processes for that reading"). The stay is forkAtTheFirstKill's, as that
// of TestMemoryGuardCountsItsProgramsGrowthSinceTheKillForAForkTheSearchReadBeforeItsParentAfterTheKill,
// each smaps read at the mark taking 20 ms, but pid 401 runs python3 build.py of 140 MiB once the
// search's reads are done, as the kill's line reads the cgroup's counter (reportKills): the full
// read reads pid 400, and pid 401 at 140 MiB, no fork's read. Pid 401 is flat, and the next reading,
// 3800 MiB, at or above the urgent share, has not fallen: its reads again find pid 401 grown 140 MiB
// since the kill, counted from 0, and end it first (endKnown), by the order's tier that puts it
// first, the new tier: it is new to the stay, and no fork now (rule=new). At 6a1d8e2f no read of
// pid 401 was a fork's read, so its size as of the kill was 305 MiB, no fork's, which counts
// whatever it runs, its size as of the stay's first kill was 0, and the guard ended nothing: the
// efficiency reviewer of the simplify pass of 6a1d8e2f inferred the case from its probe at a later
// mark.
func TestMemoryGuardTakesTheSearchsForkReadAsTheSizeAsOfTheStaysFirstKillForAForkThatRunsItsOwnProgramBeforeTheFullRead(t *testing.T) {
	var reads func() []smapsReadAt
	// execs has pid 401 run python3 build.py at the first read of the counter after the kill of
	// pid 300, once the search's reads are done.
	execs := true
	pod, h := forkAtTheFirstKill(t, []string{"python3", "pool.py"}, 20*time.Millisecond, func(h *harness) {
		reads = recordReads(h)
		h.g.counterRead = func() {
			if execs && h.signal.sent.Load() == 1 {
				execs = false
				h.pod.add(fakeProcess{pid: 401, ppid: 400, start: 4010, args: []string{"python3", "build.py"}, anon: 140 * mib})
			}
		}
	})
	var afterKill []int
	for _, r := range reads() {
		if !r.scan && r.killsBefore > 0 && (r.pid == 400 || r.pid == 401) {
			afterKill = append(afterKill, r.pid)
		}
	}
	key := procKey{pid: 401, start: 4010}
	want := []forkRead{{size: 305 * mib}, {size: 140 * mib}}
	if r := h.g.sizes[key]; execs || !slices.Equal(afterKill, []int{401, 400, 401}) || r.readBefore || r.beforeKill != 0 || !slices.Equal(r.atReading, want) {
		t.Fatalf("after the kill of pid 300 the guard read the smaps of %v of pids 400 and 401 in that order (pid 401 ran python3 build.py before the full read: %t), and pid 401's reads at that reading are %+v, %d of them before the kill (an earlier read %t); want [401 400 401], and %+v, none before the kill and none earlier: the case this test is about did not occur; the log:\n%s",
			afterKill, !execs, r.atReading, r.beforeKill, r.readBefore, want, strings.Join(h.log.all(), "\n"))
	}
	fork := forkRead{size: 305 * mib, fork: true}
	requireSizeAsOfKill(t, h.g.atKill, key, fork,
		"as of the kill of pid 300: its first read after the kill, the search's, found its parent's program, which that reading read")
	requireSizeAsOfKill(t, h.g.atFirstKill, key, fork,
		"as of the stay's first kill: its first read after that kill, the search's, found its parent's program, which that reading read")
	pod.setAnon(3800 * mib)
	h.tick()
	if got := h.signal.kills(); !slices.Equal(got, []int{300, 401}) {
		t.Fatalf("the guard killed %v, want [300 401]: at 3800 MiB, not fallen, pid 401's program has grown 140 MiB since the kill of pid 300, counted from 0, so its reads again end it; it ended %+v; the log:\n%s",
			got, endedChoices(h), strings.Join(h.log.all(), "\n"))
	}
	requireChosenBy(h, 401, "new", "reading")
}

// A process whose read before a kill at a later mark finds it running a program of its own, and
// whose read after that kill at the same reading finds it running its parent's program, a fork's
// read, has its size as of the kill from its read before the kill with that read's own flag, no
// fork's: a read's flag is never taken from a read of another program, the newest read's included
// (procReads.read, asOfKill; INFRA-3531 R1 of spec version 43: "ends the next process in the same
// order at once, but only while a process it may end has grown since the previous kill";
// INFRA-3368's architect's rule of 2026-11-21,
// dispatch://INFRA-3531/comment/4c8b69b6-6047-4b2b-9380-55e6536809aa, item 1: "The flag belongs to
// each read on its own. It is never copied from a read of another program"). The stay is
// forkAtALaterMark's, as the control of
// TestMemoryGuardCountsItsProgramsGrowthSinceTheKillForAForkTheSearchReadBeforeItsParentBeforeTheKill,
// but pid 401, a child of pid 400, runs python3 build.py of 305 MiB where the search at the later
// mark, 3500 MiB, lists it, and runs its parent's program, python3 pool.py, from the search's
// smaps read of it on, and pid 402 exits at its kill. The search reads pids 402, 401 and 400, and
// the guard ends pid 402 by the new tier; the full read after that kill reads pid 401 running its
// parent's program, a fork's read. So pid 401's size as of the kill is 305 MiB from no fork's
// read, which counts whatever it runs next. Pid 401 then runs python3 build.py again at 305 MiB,
// and the next reading, 3500 MiB, has not fallen: nothing has grown since the kill, and the guard
// ends nothing. A guard that gave the read before the kill the newest read's flag, as the deep
// review's remedy of thread PRRT_kwDORFy7ds66ZPu6 of review round 6 of cybermonklabs/legion#4273
// did, counted pid 401 from 0 once it was no fork, saw 305 MiB of growth since the kill and went
// on.
func TestMemoryGuardTakesNoForksFlagFromALaterReadOfItsParentsProgramForAReadBeforeAKillAtALaterMark(t *testing.T) {
	var reads func() []smapsReadAt
	// execs has pid 401 run its parent's program from its first smaps read on, the search's at the
	// later mark.
	execs := true
	pod, h := forkAtALaterMark(t, false, []string{"python3", "build.py"}, 0, func(h *harness) {
		reads = recordReads(h)
		record := h.g.smapsRead
		h.g.smapsRead = func(pid int) {
			record(pid)
			if pid == 401 && execs {
				execs = false
				h.pod.add(fakeProcess{pid: 401, ppid: 400, start: 4010, args: []string{"python3", "pool.py"}, anon: 305 * mib})
			}
		}
		// Pid 402 exits at its kill.
		h.signal.onKill = exitFreeing(h.pod, 0)
	})
	requireChosenBy(h, 402, "new", "search")
	// The reads of pids 400 and 401 before the kill of pid 402, the stay's second kill.
	var search []int
	for _, r := range reads() {
		if !r.scan && r.killsBefore == 1 && (r.pid == 400 || r.pid == 401) {
			search = append(search, r.pid)
		}
	}
	key := procKey{pid: 401, start: 4010}
	want := []forkRead{{size: 305 * mib}, {size: 305 * mib, fork: true}}
	if r := h.g.sizes[key]; execs || !slices.Equal(search, []int{401, 400}) || r.readBefore || r.beforeKill != 1 || !slices.Equal(r.atReading, want) {
		t.Fatalf("before the kill of pid 402 the guard read the smaps of %v of pids 400 and 401 in that order (pid 401's program changed at its first read: %t), and pid 401's reads at that reading are %+v, %d of them before the kill (an earlier read %t); want [401 400], and %+v, one before the kill and none earlier: the case this test is about did not occur; the log:\n%s",
			search, !execs, r.atReading, r.beforeKill, r.readBefore, want, strings.Join(h.log.all(), "\n"))
	}
	requireSizeAsOfKill(t, h.g.atKill, key, forkRead{size: 305 * mib},
		"as of the kill of pid 402: its read before the kill found python3 build.py, and takes no flag from its read after the kill of its parent's program")
	// Pid 401 runs python3 build.py again, flat; the reading has not fallen.
	pod.add(fakeProcess{pid: 401, ppid: 400, start: 4010, args: []string{"python3", "build.py"}, anon: 305 * mib})
	pod.setAnon(3500 * mib)
	h.tick()
	if got := h.signal.kills(); !slices.Equal(got, []int{300, 402}) {
		t.Fatalf("the guard killed %v, want [300 402]: at 3500 MiB, not fallen, nothing has grown since the kill of pid 402, pid 401 at the 305 MiB of its read before it, from no fork's read; it ended %+v; the log:\n%s",
			got, endedChoices(h), strings.Join(h.log.all(), "\n"))
	}
	h.requireKilled(300, 402)
}

// poolChildAtTheMark runs the stay of rows (5) to (8) of asOfKill's table, that of
// TestMemoryGuardTakesNoGrowthSinceAKillFromAProcessThatRewritesItsArguments with a pool beside
// the grower, and answers the harness once the reading at the mark has ended the grower. The
// agent, pid 100, is protected at 2 GiB; pid 300, python3 grow.py, grows 20 MiB at each band
// reading after the first, from 300 MiB; pid 310, python3 pool.py, holds 600 MiB; and child, pid
// 311, its child, holds 600 MiB at each band reading: a fork's read where it runs pid 310's
// program. change, where set, changes the pod after the band's last reading, 3400 MiB, and before
// the reading at the mark, 3500 MiB, which ends pid 300 on the band's reads, grown over the window,
// before it reads any process (rule=grew sizes=band): pid 311 has no read at that reading before
// the kill.
func poolChildAtTheMark(t *testing.T, child fakeProcess, change func(pod *fakePod)) *harness {
	t.Helper()
	pod := newFakePod(t)
	grower := fakeProcess{pid: 300, ppid: 100, start: 5000, args: []string{"python3", "grow.py"}, anon: 300 * mib}
	pod.add(agent(2*gib), grower, fakeProcess{pid: 310, ppid: 100, start: 5100, args: []string{"python3", "pool.py"}, anon: 600 * mib}, child)
	pod.setAnon(3100 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	h.run()
	for _, r := range []uint64{3200, 3300, 3400} {
		pod.resize(&grower, grower.anon+20*mib)
		pod.setAnon(r * mib)
		h.tick()
	}
	h.requireKilled()
	key := procKey{pid: child.pid, start: child.start}
	if r := h.g.sizes[key]; len(r.atReading) != 1 || r.atReading[0] != (forkRead{size: child.anon, fork: child.ppid == 310 && slices.Equal(child.args, []string{"python3", "pool.py"})}) {
		t.Fatalf("pid 311's read at the band's last reading is %+v, want one of %d MiB, a fork's read where it runs pid 310's program: the stay this test is about did not occur; the log:\n%s",
			r.atReading, child.anon/mib, strings.Join(h.log.all(), "\n"))
	}
	if change != nil {
		change(pod)
	}
	pod.setAnon(3500 * mib)
	h.tick()
	h.requireKilled(300)
	requireChosenBy(h, 300, "grew", "band")
	return h
}

// poolFork is pid 311 of poolChildAtTheMark as a fork of pid 310: it runs pid 310's program and
// reports pid 310's pages as its own.
var poolFork = fakeProcess{pid: 311, ppid: 310, start: 5110, args: []string{"python3", "pool.py"}, anon: 600 * mib}

// An orphan, a fork whose parent has ended, stays a fork while it runs its parent's program: each
// read of it that finds that program is a fork's read, its size as of a kill is such a read, and
// it counts while the orphan runs that program, and from 0 once its arguments change (row (5) of
// asOfKill's table; discountFork, keepGrowth; INFRA-3531 R1 of spec version 43; INFRA-3368's
// architect's answer of 2026-11-20T09:24Z on its decision of 08:13Z, item 1). In
// poolChildAtTheMark's stay pid 310 exits after the band's last reading, and pid 311, its fork,
// passes to the PID namespace's init. The reading at the mark ends pid 300; pid 311's read after
// that kill finds pid 310's program with pid 310 gone, a fork's read, so its last band read, 600
// MiB from a fork's read, is of the program it runs now and is its size as of the kill. The next
// three readings stay above the kill's reading, and pid 311, at 600 MiB, holds the floor alone.
//   - It runs its parent's program: it is still a fork, flat since the kill, and the guard ends no
//     second process. A guard that took the orphan for no fork would measure its 600 MiB from 0
//     and end it, as the fork test alone did to the sleeping forks of the latepool replays
//     (discountFork).
//   - Its arguments change to python3 pool.py --state=busy, and it holds 600 MiB still: it is no
//     fork, so its size as of the kill counts from 0, its 600 MiB are growth since the kill, and
//     the guard goes on and ends it.
func TestMemoryGuardKeepsAnOrphansForkReadAsItsSizeAsOfAKillUntilItsArgumentsChange(t *testing.T) {
	for _, tc := range []struct {
		name string
		// args is what pid 311 runs after the kill.
		args []string
		want []int
	}{
		{"it runs its parent's program", []string{"python3", "pool.py"}, []int{300}},
		{"its arguments change", []string{"python3", "pool.py", "--state=busy"}, []int{300, 311}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			orphan := poolFork
			orphan.ppid = 1
			h := poolChildAtTheMark(t, poolFork, func(pod *fakePod) {
				pod.remove(310)
				pod.add(orphan)
			})
			key := procKey{pid: orphan.pid, start: orphan.start}
			fork := forkRead{size: 600 * mib, fork: true}
			reads := h.g.sizes[key]
			if !reads.readBefore || reads.before != fork || reads.beforeKill != 0 || len(reads.atReading) != 1 {
				t.Fatalf("pid 311's last read before the reading at the mark is %+v (kept %t), and it has %d reads there, %d of them before the kill; want %+v, and one read after the kill: the case this test is about did not occur; the log:\n%s",
					reads.before, reads.readBefore, len(reads.atReading), reads.beforeKill, fork, strings.Join(h.log.all(), "\n"))
			}
			if got := reads.atReading[0]; got != fork {
				t.Errorf("pid 311's read after the kill of pid 300 is %d MiB with fork=%t, want a fork's read: an orphan's read of its parent's program is a fork's read",
					got.size/mib, got.fork)
			}
			requireSizeAsOfKill(t, h.g.atKill, key, fork, "as of the kill of pid 300: the orphan still runs the program of that read")
			orphan.args = tc.args
			h.pod.add(orphan)
			for _, r := range []uint64{3520, 3530, 3540} {
				h.pod.setAnon(r * mib)
				h.tick()
			}
			if got := h.signal.kills(); !slices.Equal(got, tc.want) {
				t.Fatalf("the guard killed %v, want %v: not fallen, pid 311, an orphan, has grown since the kill only where it no longer runs its parent's program; it ended %+v; the log:\n%s",
					got, tc.want, endedChoices(h), strings.Join(h.log.all(), "\n"))
			}
			h.requireKilled(tc.want...)
			if len(tc.want) > 1 {
				requireChosenBy(h, 311, "grew-since-kill", "reading")
			}
		})
	}
}

// An argument rewrite, as setproctitle or a Node process.title makes, with the same executable and
// the same memory, is no new program for a process that was no fork, so its size as of a kill, no
// fork's read, counts whatever its arguments become; a fork that rewrites them runs another program
// by the fork test, so its size as of a kill, a fork's read, counts from 0 once it has (row (6) of
// asOfKill's table; anotherProgram, discountFork, keepGrowth; INFRA-3531 R1 of spec version 43;
// INFRA-3368's architect's decision of 2026-11-20T08:13Z, item 1, which accepts that a fork that
// rewrites its arguments counts from 0, and its answer of 09:24Z). In poolChildAtTheMark's stay the
// reading at the mark ends pid 300, and after that kill pid 311 adds --state=busy to its arguments,
// holding 600 MiB throughout. The next three readings stay above the kill's reading.
//   - Pid 311 runs python3 worker.py, its own program: its size as of the kill is 600 MiB, no
//     fork's, it is flat since the kill, and the guard ends no second process, as in
//     TestMemoryGuardTakesNoGrowthSinceAKillFromAProcessThatRewritesItsArguments.
//   - Pid 311 is a fork of pid 310 that runs its program: its size as of the kill is 600 MiB from a
//     fork's read, which counts from 0 once it is no fork, so its 600 MiB are growth since the
//     kill, and the guard goes on and ends it.
func TestMemoryGuardCountsFromNothingAForkThatRewritesItsArgumentsAfterAKillAndNotAProcessThatWasNoFork(t *testing.T) {
	worker := poolFork
	worker.args = []string{"python3", "worker.py"}
	for _, tc := range []struct {
		name  string
		child fakeProcess
		// want is pid 311's size as of the kill of pid 300.
		want  forkRead
		kills []int
	}{
		{"pid 311 was no fork", worker, forkRead{size: 600 * mib}, []int{300}},
		{"pid 311 was a fork", poolFork, forkRead{size: 600 * mib, fork: true}, []int{300, 311}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := poolChildAtTheMark(t, tc.child, nil)
			key := procKey{pid: tc.child.pid, start: tc.child.start}
			requireSizeAsOfKill(t, h.g.atKill, key, tc.want, "as of the kill of pid 300: its band read, of the program it runs at the kill's reading")
			rewritten := tc.child
			rewritten.args = append(slices.Clone(tc.child.args), "--state=busy")
			h.pod.add(rewritten)
			for _, r := range []uint64{3520, 3530, 3540} {
				h.pod.setAnon(r * mib)
				h.tick()
			}
			if got := h.signal.kills(); !slices.Equal(got, tc.kills) {
				t.Fatalf("the guard killed %v, want %v: not fallen, pid 311 rewrote its arguments after the kill of pid 300 and holds what it held, which is growth since that kill only where it was a fork; it ended %+v; the log:\n%s",
					got, tc.kills, endedChoices(h), strings.Join(h.log.all(), "\n"))
			}
			h.requireKilled(tc.kills...)
			if len(tc.kills) > 1 {
				requireChosenBy(h, 311, "grew-since-kill", "reading")
			}
		})
	}
}

// A zombie, and a pid that another process now holds, give no read of the process the guard read
// before: a read is kept by pid and start time, the scan leaves a zombie out, and the reads of a
// process the reading's table no longer lists are dropped (keepSizes, dropEnded). So neither takes
// that process's size as of a kill or its fork flag (rows (7) and (8) of asOfKill's table;
// INFRA-3531 R1 of spec version 43). In poolChildAtTheMark's stay pid 311, a fork of pid 310 read
// at 600 MiB at each band reading, a fork's read, is gone by the reading at the mark, which ends pid
// 300, and the next three readings stay above the kill's reading.
//   - Its stat reads a zombie: the guard keeps no read and no size as of the kill of pid 311, and
//     sends it no kill.
//   - Its pid names a process started since, python3 build.py of 150 MiB, no fork: the guard never
//     read that process before the kill, so its size as of the kill is its first read after it,
//     150 MiB, no fork's, and it is flat since. A guard that took the earlier process's fork's read
//     as its size would count that size from 0, see 150 MiB of growth since the kill and go on.
func TestMemoryGuardTakesNoSizeOrFlagAsOfAKillFromAZombieOrFromAPidsEarlierProcess(t *testing.T) {
	started := fakeProcess{pid: 311, ppid: 310, start: 9999, args: []string{"python3", "build.py"}, anon: 150 * mib}
	for _, tc := range []struct {
		name string
		// gone makes pid 311 no longer the process the band read.
		gone func(pod *fakePod)
		// want is the size as of the kill of pid 300 of the process that holds pid 311, if any.
		want map[procKey]forkRead
	}{
		{"its stat reads a zombie", func(pod *fakePod) {
			zombie := poolFork
			zombie.zombie = true
			pod.add(zombie)
		}, map[procKey]forkRead{}},
		{"its pid names a process started since", func(pod *fakePod) {
			pod.add(started)
		}, map[procKey]forkRead{{pid: 311, start: 9999}: {size: 150 * mib}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := poolChildAtTheMark(t, poolFork, tc.gone)
			earlier := procKey{pid: poolFork.pid, start: poolFork.start}
			if r, kept := h.g.sizes[earlier]; kept {
				t.Fatalf("after the reading at the mark the guard keeps the reads %+v of pid 311 as the band read it, want none: that process is gone", r)
			}
			held := map[procKey]forkRead{}
			for key, asOf := range h.g.atKill {
				if key.pid == 311 {
					held[key] = asOf
				}
			}
			if !maps.Equal(held, tc.want) {
				t.Errorf("the sizes as of the kill of pid 300 kept for pid 311 are %v, want %v: none of the process the band read at 600 MiB from a fork's read",
					held, tc.want)
			}
			for _, r := range []uint64{3520, 3530, 3540} {
				h.pod.setAnon(r * mib)
				h.tick()
			}
			if got := h.signal.kills(); !slices.Equal(got, []int{300}) {
				t.Fatalf("the guard killed %v, want [300]: not fallen, and nothing that holds pid 311 has grown since the kill of pid 300; it ended %+v; the log:\n%s",
					got, endedChoices(h), strings.Join(h.log.all(), "\n"))
			}
			h.requireKilled(300)
		})
	}
}

// At an urgent reading of the wait after a kill, a process that the reads again read before their
// first kill and that grew since the previous kill, but at whose read the floor did not hold, ends
// with that first kill by rule=urgent, before the next read and before the full read, though it
// grew over no window and the urgent rule ends it for no set of the stay (endKnown; INFRA-3531 R1
// of spec version 43 in the order verification version 36 states: "at an urgent reading after a
// kill, every process the guard already knows grew since the previous kill is ended before the
// guard reads the other processes for that reading"; docs/kubernetes/the-memory-guard-in-an-issue-pod.md, "After a kill: the rise
// rule"). Pid 300, python3 parent.py of 600 MiB, is read at every reading of the stay; pid 301,
// python3 grow.py, grows at each band reading, and the reading at the mark, 3523 MiB, ends it. Pid
// 300 then exits, and pid 400, python3 grow.py a of 200 MiB, and pid 401, python3 grow.py b of 150
// MiB, start: the next reading, 3600 MiB, reads them first, ranks them [400 401] by the new tier
// and ends nothing, since neither has grown since the kill. Pid 400 then grows 30 MiB and pid 401
// 50 MiB, and pid 402, python3 idle.py of 10 MiB, starts: the full read alone reads it, and its
// smaps read takes 200 ms of the guard's clock. The next reading, 3800 MiB, at or above the urgent
// share, comes 400 ms after the one before, as a throttled pod's readings can come more than 300
// ms apart, so neither grower has a read in the window or grew over it. Both are new to the stay,
// which holds no process that is not. The reads again read pid 400 at 230 MiB, grown since the
// kill, with pid 401 at its 150 MiB: 380 MiB, under the floor of 409.6 MiB, so no kill goes. They
// then read pid 401 at 200 MiB, grown since the kill too: 430 MiB, and pid 401's kill goes. Pid
// 400's goes with it, at its time. Where endKnown ended with its first kill only the processes
// read before it that the urgent rule ends, pid 400 lived through the reading.
func TestMemoryGuardEndsWithTheFirstKillOfAnUrgentReadingOfTheWaitAGrowerItReadAgainUnderTheFloor(t *testing.T) {
	// fullRead is what the full read's smaps read of pid 402 takes of the guard's clock.
	const fullRead = 200 * time.Millisecond
	pod := newFakePod(t)
	first := fakeProcess{pid: 301, ppid: 100, start: 5100, args: []string{"python3", "grow.py"}, anon: 300 * mib}
	pod.add(agent(2*gib), fakeProcess{pid: 300, ppid: 100, start: 5000, args: []string{"python3", "parent.py"}, anon: 600 * mib}, first)
	pod.setAnon(3100 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	reads := recordReads(h)
	record := h.g.smapsRead
	h.g.smapsRead = func(pid int) {
		record(pid)
		if pid == 402 {
			h.clock.advance(fullRead)
		}
	}
	h.run()
	for _, r := range []uint64{3200, 3300, 3400} {
		pod.resize(&first, first.anon+10*mib)
		pod.setAnon(r * mib)
		h.tick()
	}
	h.requireKilled()
	pod.resize(&first, first.anon+10*mib)
	pod.setAnon(3523 * mib)
	h.tick()
	h.requireKilled(301)
	pod.remove(300)
	under := fakeProcess{pid: 400, ppid: 100, start: 7000, args: []string{"python3", "grow.py", "a"}, anon: 200 * mib}
	over := fakeProcess{pid: 401, ppid: 100, start: 7100, args: []string{"python3", "grow.py", "b"}, anon: 150 * mib}
	pod.add(under, over)
	pod.setAnon(3600 * mib)
	h.tick()
	h.requireKilled(301)
	pod.resize(&under, under.anon+30*mib)
	pod.resize(&over, over.anon+50*mib)
	pod.add(fakeProcess{pid: 402, ppid: 100, start: 7200, args: []string{"python3", "idle.py"}, anon: 10 * mib})
	before := len(reads())
	pod.setAnon(3800 * mib)
	// 400 ms after the reading before: no read of either grower is left in the window.
	h.tickAfter(growthWindow)
	log := strings.Join(h.log.all(), "\n")
	if got := h.signal.kills(); !slices.Equal(got, []int{301, 401, 400}) {
		t.Fatalf("the guard killed %v, want [301 401 400]: pid 400, read again under the floor before pid 401, grew since the kill, so it ends with pid 401's kill; it ended %+v; the log:\n%s",
			got, endedChoices(h), log)
	}
	h.requireKilled(301, 401, 400)
	sentBefore := -1
	for _, r := range reads()[before:] {
		if !r.scan && r.pid == 402 {
			sentBefore = r.killsBefore
		}
	}
	if sentBefore < 0 {
		t.Fatalf("at the urgent reading the full read did not read pid 402's smaps; the log:\n%s", log)
	}
	kills := h.killed()
	if firstKill, grower := kills[1], kills[2]; grower.Rule != ruleUrgent || !grower.At.Equal(firstKill.At) || sentBefore != 3 {
		t.Fatalf("pid 400's kill by rule=%s went +%s after pid 401's, and the full read read pid 402's smaps with %d kills sent before it; want pid 400's kill by rule=urgent at pid 401's time, and 3 kills sent before that read: pid 400 grew since the kill, read again before pid 401's kill; the log:\n%s",
			grower.Rule, grower.At.Sub(firstKill.At), sentBefore, log)
	}
}

// At an urgent reading of the wait after a kill where the reads again end the one process not new
// to the stay, the full read ends by rule=urgent a process of the stay's sets that it alone reads,
// on the history the reads again took before their first read, though the full read's processes,
// with the killed ones left out, hold none that is not new to the stay (watchUrgent, endKnown;
// INFRA-3531 R1 of spec versions 46 and 48; INFRA-3368's architect, 2026-11-21T08:54Z, item 1;
// docs/kubernetes/the-memory-guard-in-the-controllers-pod.md, "The processes of the three sets end so only where the processes the guard
// may end at that decision ... hold one that is not new to the stay"). As
// TestMemoryGuardEndsTheStaysSetsAtAnUrgentReadingOfTheWaitWhereItsReadsAgainEndedTheOneNotNewToIt,
// whose stay this is: pid 300, python3 parent.py of 600 MiB and the one process not new to the
// stay, grows 50 MiB after the reading at 3600 MiB, which ranked pids 400 and 401, new to the stay,
// before it. Pid 403, python3 job.py of 200 MiB and no fork, starts then, so the full read alone
// reads it. At the urgent reading, 3800 MiB, the reads again end pid 300, grown since the kill, and
// with it pids 400 and 401 by rule=urgent. The full read's processes are then pid 403 alone, new
// to the stay with memory of its own, and the guard ends it by rule=urgent. A guard whose full read
// took the history from its own processes alone spared pid 403.
func TestMemoryGuardEndsAtTheFullReadOfAnUrgentReadingOfTheWaitTheStaysSetsOnTheHistoryItsReadsAgainTook(t *testing.T) {
	pod := newFakePod(t)
	first := fakeProcess{pid: 301, ppid: 100, start: 5100, args: []string{"python3", "grow.py"}, anon: 300 * mib}
	old := fakeProcess{pid: 300, ppid: 100, start: 5000, args: []string{"python3", "parent.py"}, anon: 600 * mib}
	pod.add(agent(2*gib), old, first)
	pod.setAnon(3100 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	h.run()
	for _, r := range []uint64{3200, 3300, 3400} {
		pod.resize(&first, first.anon+10*mib)
		pod.setAnon(r * mib)
		h.tick()
	}
	h.requireKilled()
	pod.resize(&first, first.anon+10*mib)
	pod.setAnon(3523 * mib)
	h.tick()
	h.requireKilled(301)
	pod.add(fakeProcess{pid: 400, ppid: 100, start: 7000, args: []string{"python3", "grow.py", "b"}, anon: 300 * mib},
		fakeProcess{pid: 401, ppid: 100, start: 7100, args: []string{"python3", "worker.py"}, anon: 150 * mib})
	pod.setAnon(3600 * mib)
	h.tick()
	h.requireKilled(301)
	pod.resize(&old, old.anon+50*mib)
	pod.add(fakeProcess{pid: 403, ppid: 100, start: 7300, args: []string{"python3", "job.py"}, anon: 200 * mib})
	pod.setAnon(3800 * mib)
	h.tick()
	log := strings.Join(h.log.all(), "\n")
	if got := h.signal.kills(); !slices.Equal(got, []int{301, 300, 400, 401, 403}) {
		t.Fatalf("the guard killed %v, want [301 300 400 401 403]: the reads again end pid 300 and with it pids 400 and 401, and the full read ends pid 403 on the history they took, pid 300 not new to the stay; it ended %+v; the log:\n%s",
			got, endedChoices(h), log)
	}
	h.requireKilled(301, 300, 400, 401, 403)
	if k := h.killed()[4]; k.Rule != ruleUrgent {
		t.Fatalf("the guard ended pid 403 by rule=%s, want rule=urgent: the full read alone read it, new to the stay with memory of its own; the log:\n%s",
			k.Rule, log)
	}
}

// Where a process the search read at a later mark of the stay ends before the full read after
// that mark's kill, the guard goes on at the next reading, not fallen, and ends a process grown
// since the kill, with the order's third tier of each process first read at that mark counted
// from 0 (INFRA-3531 R1 of spec version 43: "ends the next process in the same order at once, but
// only while a process it may end has grown since the previous kill", and of spec versions 34 and
// 37, the order's third tier; INFRA-3368's architect's decision of 2026-11-20T08:13Z, item 2, by
// which a process first read after the stay's first kill that is no fork there counts from 0). The
// search takes each such process's size as of the stay's first kill from its read
// (takeFirstSince). Whether keepKillSizes then takes that size again for the process that ended,
// as it does, or only where atFirstKill still holds it, as c1c86b9e did, nothing reads that size,
// and the next reading's sinceStayKill drops it: the kills and the third tier of the processes
// that still run are the same, and this test asserts those, not that size (keepKillSizes;
// INFRA-3368's architect, 2026-11-21T10:09Z; threads PRRT_kwDORFy7ds66UWB6 of review round 5 and
// PRRT_kwDORFy7ds66ZPu_ of review round 6 of cybermonklabs/legion#4273; seeds 11 and 97 of
// TestMemoryGuardKeepsTheRulesOfR1WhereGrowersStepAtRandomInstants reach the same case). Pid 300,
// python3 grow.py, grows in the band, and the reading at the mark, 3500 MiB, ends it: the stay's
// first kill. Pid 303, python3 big.py of 500 MiB, is flat throughout. The reading dips below the
// mark in the band, which ends the rise and not the stay, and pid 400, python3 worker.py of 150
// MiB, and pid 402, python3 new.py of 450 MiB, start after the dip's last reading. The next reading
// at the mark, 3500 MiB, searches and reads both, takes 0 as the size as of the stay's first kill
// of each, since no read of them is a fork's (firstReadSince), and ends pid 402 by the new tier;
// pid 402 exits at once. Pid 400 then grows 60 MiB, and at the next reading, 3500 MiB and not
// fallen, it has grown since the kill, so the guard ends it. There its growth since the stay's
// first kill is 210 MiB, from 0, and pid 303's is none.
func TestMemoryGuardGoesOnWithTheThirdTierCountedFromNothingWhereAProcessReadAtALaterMarkEndedBeforeTheFullRead(t *testing.T) {
	pod := newFakePod(t)
	grower := fakeProcess{pid: 300, ppid: 100, start: 3000, args: []string{"python3", "grow.py"}, anon: 200 * mib}
	pod.add(agent(2*gib), grower, fakeProcess{pid: 303, ppid: 100, start: 3030, args: []string{"python3", "big.py"}, anon: 500 * mib})
	pod.setAnon(3000 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	h.run()
	pod.setAnon(3200 * mib)
	h.tick()
	pod.resize(&grower, 260*mib)
	pod.setAnon(3300 * mib)
	h.tick()
	pod.setAnon(3500 * mib)
	h.tick()
	h.requireKilled(300)
	for _, r := range []uint64{3400, 3450} {
		pod.setAnon(r * mib)
		h.tick()
	}
	worker := fakeProcess{pid: 400, ppid: 100, start: 4000, args: []string{"python3", "worker.py"}, anon: 150 * mib}
	pod.add(worker, fakeProcess{pid: 402, ppid: 100, start: 4020, args: []string{"python3", "new.py"}, anon: 450 * mib})
	pod.setAnon(3500 * mib)
	h.tick()
	h.requireKilled(300, 402)
	big, live, ended := procKey{pid: 303, start: 3030}, procKey{pid: 400, start: 4000}, procKey{pid: 402, start: 4020}
	kept := func(key procKey) bool {
		_, ok := h.g.atFirstKill[key]
		return ok
	}
	if !kept(big) || !kept(live) {
		t.Fatalf("after the kill at the later mark the sizes as of the stay's first kill are %v, want those of pids 303 and 400, which the full read lists",
			h.g.atFirstKill)
	}
	holds := func(cs []candidate) bool {
		return slices.ContainsFunc(cs, func(c candidate) bool { return c.PID == ended.pid && c.StartTime == ended.start })
	}
	if holds(h.g.lastRead) {
		t.Fatalf("the processes the next reading of the wait reads again first hold pid 402, which ended before the full read")
	}
	pod.resize(&worker, worker.anon+60*mib)
	pod.setAnon(3500 * mib)
	h.tick()
	if got := h.signal.kills(); !slices.Equal(got, []int{300, 402, 400}) {
		t.Fatalf("the guard killed %v, want [300 402 400]: at 3500 MiB, not fallen, pid 400 has grown 60 MiB since the kill of pid 402; it ended %+v; the log:\n%s",
			got, endedChoices(h), strings.Join(h.log.all(), "\n"))
	}
	h.requireKilled(300, 402, 400)
	if kept(ended) {
		t.Fatalf("after the next reading the guard still keeps pid 402's size as of the stay's first kill, %+v; want it dropped there (sinceStayKill)", h.g.atFirstKill[ended])
	}
	if holds(h.g.lastRead) {
		t.Fatalf("the next reading's processes hold pid 402, which ended before the full read of the reading before")
	}
	since := map[int]uint64{}
	for _, c := range h.g.lastRead {
		since[c.PID] = c.sinceFirstKill
	}
	if want := map[int]uint64{303: 0, 400: 210 * mib}; !maps.Equal(since, want) {
		t.Fatalf("at the next reading the growth since the stay's first kill of the processes that still run is %v, want %v: pid 303 flat since that kill, and pid 400 from 0", since, want)
	}
}

// At an urgent reading of the wait after a kill, a process of the reading before that is not new to
// the stay gives the decision its history only while it still runs, by its stat read at that reading
// (stillRuns): one that has exited and that its parent has not reaped, whose stat reads state Z, gives
// none, and nor does a process started since under its pid, whose stat shows another start time
// (INFRA-3531 R1 of spec version 46; docs/kubernetes/the-memory-guard-in-the-controllers-pod.md: "where one of the processes they are to read
// again is not new to the stay and still runs"). As
// TestMemoryGuardEndsNoProcessForTheStayAtAnUrgentReadingOfTheWaitWhereTheOneNotNewToItHasEnded, whose
// stay this is, but pid 300, python3 parent.py and the one process not new to the stay, is a zombie
// at the urgent reading, or its pid names a sleep started since: the guard ends pid 400, grown since
// the kill, and not pid 401, new to the stay and flat.
func TestMemoryGuardTakesNoHistoryAtAnUrgentReadingOfTheWaitFromAZombieOrAPidAnotherProcessNowHolds(t *testing.T) {
	for _, tc := range []struct {
		name string
		// gone makes pid 300 no longer the process the stay read.
		gone func(pod *fakePod, old fakeProcess)
	}{
		{"its stat reads a zombie", func(pod *fakePod, old fakeProcess) {
			old.zombie = true
			pod.add(old)
		}},
		{"its pid names a process started since", func(pod *fakePod, old fakeProcess) {
			pod.add(fakeProcess{pid: 300, ppid: 100, start: 9999, args: []string{"sleep", "60"}, anon: mib})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			old := fakeProcess{pid: 300, ppid: 100, start: 5000, args: []string{"python3", "parent.py"}, anon: 600 * mib}
			first := fakeProcess{pid: 301, ppid: 100, start: 5100, args: []string{"python3", "grow.py"}, anon: 300 * mib}
			pod.add(agent(2*gib), old, first)
			pod.setAnon(3100 * mib)
			h := newHarness(t, pod, protect("tester", 100))
			h.signal.onKill = exitFreeing(pod, 0)
			h.run()
			for _, r := range []uint64{3200, 3300, 3400} {
				pod.resize(&first, first.anon+10*mib)
				pod.setAnon(r * mib)
				h.tick()
			}
			h.requireKilled()
			pod.resize(&first, first.anon+10*mib)
			pod.setAnon(3523 * mib)
			h.tick()
			h.requireKilled(301)
			grower := fakeProcess{pid: 400, ppid: 100, start: 7000, args: []string{"python3", "grow.py", "b"}, anon: 300 * mib}
			pod.add(grower, fakeProcess{pid: 401, ppid: 100, start: 7100, args: []string{"python3", "worker.py"}, anon: 150 * mib})
			pod.setAnon(3600 * mib)
			h.tick()
			h.requireKilled(301)
			tc.gone(pod, old)
			pod.resize(&grower, grower.anon+50*mib)
			pod.setAnon(3800 * mib)
			h.tick()
			if got := h.signal.kills(); !slices.Equal(got, []int{301, 400}) {
				t.Fatalf("the guard killed %v, want [301 400]: at the urgent reading pid 300 no longer runs, so no process not new to the stay gives the decision its history; it ended %+v; the log:\n%s",
					got, endedChoices(h), strings.Join(h.log.all(), "\n"))
			}
		})
	}
}

// At an urgent reading of the wait after a kill, the reads again send each kill once: the sweep at
// their first kill passes over a process tried at that reading, the first itself among them, though
// it has not exited yet (endKnown, triedHere). As
// TestMemoryGuardEndsNoProcessForTheStayAtAnUrgentReadingOfTheWaitWhereTheOneNotNewToItHasEnded, whose
// stay this is, with pid 300 left running and pid 400, grown since the kill and the reads again's first
// kill, lingering after its kill: the guard signals pid 400 once at that reading.
func TestMemoryGuardSendsTheFirstKillOfAnUrgentReadingOfTheWaitOnceThoughItsProcessLingers(t *testing.T) {
	pod := newFakePod(t)
	first := fakeProcess{pid: 301, ppid: 100, start: 5100, args: []string{"python3", "grow.py"}, anon: 300 * mib}
	pod.add(agent(2*gib), fakeProcess{pid: 300, ppid: 100, start: 5000, args: []string{"python3", "parent.py"}, anon: 600 * mib}, first)
	pod.setAnon(3100 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	exit := exitFreeing(pod, 0)
	h.signal.onKill = func(pid int) bool {
		// Pid 400 lingers after its kill.
		if pid == 400 {
			return false
		}
		return exit(pid)
	}
	h.run()
	for _, r := range []uint64{3200, 3300, 3400} {
		pod.resize(&first, first.anon+10*mib)
		pod.setAnon(r * mib)
		h.tick()
	}
	h.requireKilled()
	pod.resize(&first, first.anon+10*mib)
	pod.setAnon(3523 * mib)
	h.tick()
	h.requireKilled(301)
	grower := fakeProcess{pid: 400, ppid: 100, start: 7000, args: []string{"python3", "grow.py", "b"}, anon: 300 * mib}
	pod.add(grower, fakeProcess{pid: 401, ppid: 100, start: 7100, args: []string{"python3", "worker.py"}, anon: 150 * mib})
	pod.setAnon(3600 * mib)
	h.tick()
	h.requireKilled(301)
	pod.resize(&grower, grower.anon+50*mib)
	pod.setAnon(3800 * mib)
	h.tick()
	if got := h.signal.kills(); len(slices.DeleteFunc(slices.Clone(got), func(pid int) bool { return pid != 400 })) != 1 {
		t.Fatalf("the guard killed %v: it signalled pid 400, the reads again's first kill, more than once at the urgent reading; it ended %+v; the log:\n%s",
			got, endedChoices(h), strings.Join(h.log.all(), "\n"))
	}
}

// A process's read at the reading before a kill's is taken with its own fork flag as the fork-flag
// rule settles it, not with the flag discountFork set when the read was made (keepSize's before,
// procReads.read; rows (2) and (3) of the fork-flag table above asOfKill; INFRA-3368's architect's
// rule of 2026-11-21T16:43Z on INFRA-3531 R1 of spec version 48, item 1). The stay and the later
// mark are TestMemoryGuardTakesTheSearchsReadOfAForkAsAForksReadWhereTheFullReadReadsItsParentAndNotTheFork's:
// pid 401's one read there is the search's, made before its parent's and flagged by settleForks,
// at 305 MiB. Pid 400 then ends, and pid 401 runs python3 build.py of 400 MiB, a program of its
// own. At the next reading, 3500 MiB, not fallen, pid 301 has grown 500 MiB since the kill of pid
// 402, the most, and the guard ends it. Pid 401's size as of that kill is its read there, 400 MiB
// of its own program: its read at the reading before is a fork's read of its parent's program, so
// it is not the size, though it is lower. At the reading after, 3500 MiB, not fallen, pid 401 is
// flat, so nothing has grown since the kill of pid 301 and the guard ends nothing. A guard that
// took that earlier read with discountFork's own flag, no fork's, kept 305 MiB as of the kill, saw
// 95 MiB of growth since it and ended pid 401.
func TestMemoryGuardTakesTheReadingBeforesReadWithItsSettledForkFlagAsOfAKill(t *testing.T) {
	// hide has the full read after the kill of pid 402 find no smaps of pid 401.
	hide := true
	pod, h := forkAtALaterMark(t, false, []string{"python3", "pool.py"}, 20*time.Millisecond, func(h *harness) {
		h.g.smapsRead = func(pid int) {
			if pid == 401 && hide && h.signal.sent.Load() == 2 {
				hide = false
				if err := os.Remove(filepath.Join(h.pod.proc, "401", "smaps")); err != nil {
					t.Errorf("hiding pid 401's smaps: %v", err)
				}
			}
		}
		// Pid 402 exits at its kill.
		kill, exit := h.signal.onKill, exitFreeing(h.pod, 0)
		h.signal.onKill = func(pid int) bool { return kill(pid) || exit(pid) }
	})
	key := procKey{pid: 401, start: 4010}
	if r := h.g.sizes[key]; hide || r.readBefore || r.beforeKill != 1 || !slices.Equal(r.atReading, []forkRead{{size: 305 * mib}}) {
		t.Fatalf("pid 401's reads at the later mark are %+v, %d of them before the kill; want the search's alone, before the kill: the case this test is about did not occur; the log:\n%s",
			r.atReading, r.beforeKill, strings.Join(h.log.all(), "\n"))
	}
	// Pid 400 ends; pid 401, an orphan now, runs a program of its own; pid 301 grows.
	pod.remove(400)
	pod.add(fakeProcess{pid: 401, ppid: 1, start: 4010, args: []string{"python3", "build.py"}, anon: 400 * mib})
	pod.resize(&fakeProcess{pid: 301, ppid: 100, start: 3010, args: []string{"python3", "grow2.py"}}, 750*mib)
	pod.setAnon(3500 * mib)
	h.tick()
	if got := h.signal.kills(); !slices.Equal(got, []int{300, 402, 301}) {
		t.Fatalf("the guard killed %v, want [300 402 301]: at 3500 MiB, not fallen, pid 301 grew the most since the kill of pid 402; it ended %+v; the log:\n%s",
			got, endedChoices(h), strings.Join(h.log.all(), "\n"))
	}
	requireSizeAsOfKill(t, h.g.atKill, key, forkRead{size: 400 * mib},
		"as of the kill of pid 301: its read of python3 build.py there, and not its fork's read of its parent's program at the reading before")
	pod.setAnon(3500 * mib)
	h.tick()
	if got := h.signal.kills(); !slices.Equal(got, []int{300, 402, 301}) {
		t.Fatalf("the guard killed %v, want [300 402 301]: at 3500 MiB, not fallen, pid 401 is flat at the 400 MiB of its own program since the kill of pid 301; it ended %+v; the log:\n%s",
			got, endedChoices(h), strings.Join(h.log.all(), "\n"))
	}
}
