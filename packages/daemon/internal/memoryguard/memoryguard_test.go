package memoryguard

import (
	"cmp"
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

	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"golang.org/x/sys/unix"
)

const (
	kib      = uint64(1) << 10
	mib      = uint64(1) << 20
	gib      = uint64(1) << 30
	podLimit = 4 * gib
)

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

type fakeProcess struct {
	pid, ppid       int
	start           uint64
	name, exe       string
	args            []string
	ns              string
	anon            uint64
	file            uint64
	shared          uint64
	memfd           uint64
	resident        uint64
	unreadableExe   bool
	noExe           bool
	unreadableSmaps bool
	zombie          bool
	fds             []string
	unreadableFDs   bool
	mapped          *fakeMemfd
	mappedRss       uint64
	threads         int
}

const fakeSelf = 1 << 22

func (p *fakePod) add(fps ...fakeProcess) {
	p.t.Helper()
	for _, fp := range fps {
		p.write(fp)
	}
}

func (p *fakePod) addSelf(fp fakeProcess) {
	fp.pid = fakeSelf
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

type fakeMemfd struct {
	name, path string
	dev, ino   uint64
}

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

func (p *fakePod) memfdPath(name string) string { return p.memfdLink() + name + " (deleted)" }

func (p *fakePod) memfdLink() string { return p.files + memfdPrefix }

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

func (p *fakePod) restart(pid int, start uint64) {
	p.writeWhole(filepath.Join(p.proc, strconv.Itoa(pid), "stat"), statLine(pid, "reused", 1, start, 0))
}

func (p *fakePod) remove(pid int) {
	p.t.Helper()
	if err := os.RemoveAll(filepath.Join(p.proc, strconv.Itoa(pid))); err != nil {
		p.t.Fatal(err)
	}
}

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

type openedPipe struct {
	writer *os.File
	err    error
}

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

type fakeSignal struct {
	mu      sync.Mutex
	openErr error
	onOpen  func(pid int)
	onKill  func(pid int) bool
	killErr func(pid int) error
	tried   []int
	killed  []int
	open    int
	handles []*fakeHandle
	exited  map[int]bool
	sent    atomic.Int32
}

type fakeHandle struct {
	s      *fakeSignal
	pid    int
	exited bool
	closed bool
	closes int
}

func (s *fakeSignal) Open(pid int) (Handle, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.openErr != nil {
		return nil, s.openErr
	}
	s.open++
	if s.onOpen != nil && pid != fakeSelf {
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

func (h *fakeHandle) Signal(_ syscall.Signal) error {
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

func (l *lineLog) with(what string) []string {
	var out []string
	for _, line := range l.all() {
		if strings.HasPrefix(line, linePrefix+what) {
			out = append(out, line)
		}
	}
	return out
}

type harness struct {
	t         *testing.T
	pod       *fakePod
	clock     *fakeClock
	signal    *fakeSignal
	log       *lineLog
	g         *Guard
	mu        sync.Mutex
	kills     []Kill
	pending   fakeWait
	cancel    context.CancelFunc
	done      chan struct{}
	stopped   sync.Once
	scansHeld bool
}

var harnessStart = Settings{ActPercent: 85, FloorPercent: 10, Wait: 5 * time.Second, Interval: 100 * time.Millisecond}

func newHarness(t *testing.T, pod *fakePod, classify Classifier) *harness {
	t.Helper()
	return newHarnessWith(t, pod, classify, Config{Start: harnessStart, IssuePod: false})
}

func newHarnessWith(t *testing.T, pod *fakePod, classify Classifier, cfg Config) *harness {
	t.Helper()
	cfg.Self = fakeSelf
	return newHarnessKeepingSelf(t, pod, classify, cfg)
}

func newHarnessKeepingSelf(t *testing.T, pod *fakePod, classify Classifier, cfg Config) *harness {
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
	h.g.memfdLink = pod.memfdLink()
	return h
}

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

func (h *harness) nextWait() fakeWait {
	h.t.Helper()
	select {
	case w := <-h.clock.waits:
		if !h.scansHeld {
			testwait.Returns(h.t, "the guard's scans to end after its reading", h.g.scans.Wait)
		}
		return w
	case <-h.done:
		h.t.Fatalf("Run returned before ctx ended; the log:\n%s", strings.Join(h.log.all(), "\n"))
	case <-time.After(testwait.Remaining(h.t)):
		h.t.Fatalf("the guard never waited for its next reading; the log:\n%s", strings.Join(h.log.all(), "\n"))
	}
	return fakeWait{}
}

func (h *harness) tick() { h.tickAfter(0) }

func (h *harness) tickAfter(extra time.Duration) {
	h.t.Helper()
	w := h.pending
	w.fire <- h.clock.advance(w.d + extra)
	h.pending = h.nextWait()
}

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

func protect(role string, pids ...int) Classifier {
	return func(t *Table) map[int]Class {
		out := map[int]Class{}
		for _, p := range t.Processes() {
			out[p.PID] = Class{Role: role, Protected: slices.Contains(pids, p.PID)}
		}
		return out
	}
}

func exitFreeing(pod *fakePod, freed uint64) func(int) bool {
	return func(pid int) bool {
		pod.setAnon(pod.anon - freed)
		pod.remove(pid)
		return true
	}
}

func agent(anon uint64) fakeProcess {
	return fakeProcess{pid: 100, ppid: 1, name: "omp", args: []string{"omp", "--mode", "rpc"}, anon: anon}
}

func (p *fakePod) resize(fp *fakeProcess, anon uint64) {
	p.t.Helper()
	fp.anon = anon
	p.add(*fp)
}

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

type smapsReadAt struct {
	pid, killsBefore int
	scan             bool
}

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

func TestMemoryGuardEndsTheHolderOfAnUnmappedMemfdAtItsSize(t *testing.T) {
	pod := newFakePod(t)
	pool := pod.memfd("pool", gib)
	pod.add(
		agent(gib),
		fakeProcess{pid: 1100, ppid: 100, args: []string{"python3", "memfd.py"}, anon: 20 * mib, fds: []string{pool.path}},
		fakeProcess{pid: 1101, ppid: 100, args: []string{"python3", "grow.py"}, anon: 600 * mib},
	)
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

func TestMemoryGuardCountsAMappedMemfdThroughItsMappingAlone(t *testing.T) {
	pod := newFakePod(t)
	own := pod.memfd("own", gib)
	theirs := pod.memfd("theirs", gib)
	pod.add(
		agent(2*gib),
		fakeProcess{pid: 1200, ppid: 100, args: []string{"python3", "shm.py"}, anon: 50 * mib, fds: []string{own.path}, mapped: own, mappedRss: gib},
		fakeProcess{pid: 1202, ppid: 100, args: []string{"python3", "reader.py"}, anon: 100 * mib, fds: []string{theirs.path}},
		fakeProcess{pid: 1203, ppid: 100, args: []string{"python3", "writer.py"}, anon: 10 * mib, mapped: theirs, mappedRss: 512 * mib},
	)
	pod.setAnon(3800 * mib)
	h := newHarness(t, pod, protect("tester", 100)).run()
	h.requireKilled(1200)
	if k := h.killed()[0]; k.SizeBytes != gib+50*mib {
		t.Fatalf("the killed process's size is %d, want %d (its Anonymous and its memfd once)", k.SizeBytes, gib+50*mib)
	}
	h.tickAfter(5 * time.Second)
	endable := gib + 50*mib + 100*mib + 522*mib
	want := fmt.Sprintf("launcher: memory guard: stopped for this rise reason=not fallen reading=%d endable=%d protected=%d unread=0 unheld=%d limit=%d left_out=0 unread_processes=none",
		3800*mib, endable, 2*gib, 3800*mib-endable-2*gib, podLimit)
	if got := h.log.with("stopped"); !slices.Equal(got, []string{want}) {
		t.Fatalf("the stopped lines are %q, want %q", got, want)
	}
}

func TestMemoryGuardCountsAMemfdTwoProcessesHoldOnceForTheLarger(t *testing.T) {
	pod := newFakePod(t)
	shared := pod.memfd("shared", gib)
	pod.add(
		agent(gib),
		fakeProcess{pid: 1300, ppid: 100, args: []string{"python3", "parent.py"}, anon: 300 * mib, fds: []string{shared.path, shared.path}},
		fakeProcess{pid: 1301, ppid: 1300, args: []string{"python3", "child.py"}, anon: 200 * mib, fds: []string{shared.path}},
		fakeProcess{pid: 1302, ppid: 100, args: []string{"python3", "grow.py"}, anon: 1100 * mib},
	)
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

func TestMemoryGuardEndsTheNextLargestWhenAKillFallsAndTheReadingStaysAtTheMark(t *testing.T) {
	pod := newFakePod(t)
	pod.add(
		agent(3*gib),
		fakeProcess{pid: 600, ppid: 100, args: []string{"go", "test", "./..."}, anon: 600 * mib},
		fakeProcess{pid: 601, ppid: 100, args: []string{"python3", "grow.py"}, anon: 450 * mib},
	)
	pod.setAnon(4050 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 550*mib)
	h.run()
	h.requireKilled(600)
	h.tick()
	h.requireKilled(600, 601)
}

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

func TestMemoryGuardEndsAPoolsParentAndThenTheNextForkedWorkerWhenAKillFreesLittle(t *testing.T) {
	pod := newFakePod(t)
	pod.add(
		agent(3214*mib),
		fakeProcess{pid: 700, ppid: 100, start: 5000, args: []string{"make", "-j4"}, anon: 262 * mib},
		fakeProcess{pid: 701, ppid: 700, start: 5100, args: []string{"make", "-j4"}, anon: 262 * mib},
		fakeProcess{pid: 702, ppid: 700, start: 5200, args: []string{"make", "-j4"}, anon: 262 * mib},
		fakeProcess{pid: 703, ppid: 700, start: 5300, args: []string{"make", "-j4"}, anon: 262 * mib},
	)
	pod.setAnon(3488 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 4*mib)
	h.run()
	h.requireKilled(700)
	requireChosenBy(h, 700, "new", "reading")
	h.tick()
	h.requireKilled(700, 703)
	for range 3 {
		h.tick()
	}
	h.requireKilled(700, 703)
	if lines := h.log.with("stopped"); len(lines) != 0 {
		t.Fatalf("the guard gave up on a rise its kills lowered: %q", lines)
	}
}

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

func TestMemoryGuardCountsNothingForAReadOlderThanTheWindow(t *testing.T) {
	for _, tc := range []struct {
		name       string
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

func TestMemoryGuardCountsAStepOlderThanTheWindowAtTheReadingAtTheMarkAsNoGrowth(t *testing.T) {
	for _, tc := range []struct {
		name   string
		gap    time.Duration
		want   int
		size   uint64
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

func TestMemoryGuardReadsAgainAtTheMarkOnlyTheHeldProcessesThatGrewInTheBandOrHaveOneBandRead(t *testing.T) {
	for _, tc := range []struct {
		name     string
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

func TestMemoryGuardReadsAgainAtTheMarkForHalfTheIntervalAndDecidesOnWhatItRead(t *testing.T) {
	growth := map[int]uint64{805: 10 * mib, 804: 20 * mib, 803: 30 * mib, 802: 40 * mib, 801: 50 * mib, 800: 200 * mib}
	for _, tc := range []struct {
		name          string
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

func requireChosenBy(h *harness, pid int, rule, sizes string) {
	h.t.Helper()
	requireRankedBy(h, pid, rule, sizes, 0)
}

func requireRankedBy(h *harness, pid int, rule, sizes string, lessParent uint64) {
	h.t.Helper()
	requireEndedWith(h, pid, fmt.Sprintf(" rule=%s sizes=%s less_parent=%d new_read=", rule, sizes, lessParent))
}

func requireNewRead(h *harness, pid int, newRead string) {
	h.t.Helper()
	requireEndedWith(h, pid, " new_read="+newRead+" ")
}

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

func requireSizeAsOfKill(t *testing.T, kept map[procKey]forkRead, key procKey, want forkRead, why string) {
	t.Helper()
	if got, ok := kept[key]; !ok || got != want {
		t.Errorf("pid %d's kept size is %d MiB from a read with fork=%t (kept %t), want %d MiB with fork=%t %s",
			key.pid, got.size/mib, got.fork, ok, want.size/mib, want.fork, why)
	}
}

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

func readOrderBeforeTheKill(reads []smapsReadAt) []int {
	var order []int
	for _, r := range reads {
		if r.killsBefore == 0 && !r.scan {
			order = append(order, r.pid)
		}
	}
	return order
}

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
	want := int(growthWindow/Defaults().Interval) + 1 + runs + 1
	for key, r := range h.g.sizes {
		if r.readings != want || cs[key.start].newToStay {
			t.Fatalf("pid %d has %d readings of the stay and is new %t, want %d and not new", key.pid, r.readings, cs[key.start].newToStay, want)
		}
	}
}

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

func TestMemoryGuardAssessesTheReadingAtTheMarkWhereItCannotEndTheHeldFirst(t *testing.T) {
	idle := fakeProcess{pid: 301, ppid: 100, args: []string{"python3", "idle.py"}, anon: 600 * mib}
	refused := func(pid int) error {
		if pid == 301 {
			return os.NewSyscallError("pidfd_send_signal", syscall.EPERM)
		}
		return nil
	}
	for _, tc := range []struct {
		name      string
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

func TestMemoryGuardAssessesTheReadingAtTheMarkWhereNothingIsHeld(t *testing.T) {
	for _, tc := range []struct {
		name   string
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

func TestMemoryGuardAssessesTheReadingAtTheMarkWhereTheHeldSizesAreUnderTheFloorOrNameNoProcess(t *testing.T) {
	for _, tc := range []struct {
		name  string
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

func TestMemoryGuardEndsTheMostGrownFirstAndTheLargestWhereNoneGrew(t *testing.T) {
	pod := newFakePod(t)
	slow := fakeProcess{pid: 300, ppid: 100, args: []string{"python3", "slow.py"}, anon: 200 * mib}
	fast := fakeProcess{pid: 301, ppid: 100, args: []string{"python3", "fast.py"}, anon: 300 * mib}
	pod.add(agent(2*gib), slow, fast, fakeProcess{pid: 302, ppid: 100, args: []string{"python3", "idle.py"}, anon: 900 * mib})
	pod.setAnon(3100 * mib)
	h := newHarness(t, pod, protect("tester", 100))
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

func TestMemoryGuardWaitsAfterTheKillsOfAnUrgentReadingUntilEveryKilledProcessHasExited(t *testing.T) {
	lingers := func(pod *fakePod) func(int) bool {
		exit := exitFreeing(pod, 0)
		return func(pid int) bool { return pid != 300 && exit(pid) }
	}
	for _, tc := range []struct {
		name   string
		onKill func(*fakePod) func(int) bool
		then   func(t *testing.T, pod *fakePod, h *harness, idle *fakeProcess)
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

func TestMemoryGuardEndsOneProcessNewToTheStayBelowTheUrgentShare(t *testing.T) {
	h, _ := newTierAtTheMark(t, false, 0, 3700)
	want := []endedChoice{{710, "new", "search", 0}}
	if got := endedChoices(h); !slices.Equal(got, want) {
		t.Fatalf("below the urgent share the guard ended %+v, want %+v; the log:\n%s", got, want, strings.Join(h.log.all(), "\n"))
	}
}

func TestMemoryGuardSearchesAtAnUrgentReadingAtTheMarkThoughAHeldProcessGrew(t *testing.T) {
	for _, tc := range []struct {
		name      string
		perRead   time.Duration
		want      []endedChoice
		newRead   string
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

func TestMemoryGuardEndsTheNextInTheOrderAfterAFall(t *testing.T) {
	pod := newFakePod(t)
	first := fakeProcess{pid: 300, ppid: 100, args: []string{"python3", "fast.py"}, anon: 300 * mib}
	next := fakeProcess{pid: 301, ppid: 100, args: []string{"python3", "slow.py"}, anon: 200 * mib}
	pod.add(agent(2*gib), first, next, fakeProcess{pid: 302, ppid: 100, args: []string{"python3", "idle.py"}, anon: 700 * mib})
	pod.setAnon(3100 * mib)
	h := newHarness(t, pod, protect("tester", 100))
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

func TestMemoryGuardAfterAWaitWithNoFallEndsTheNextOnlyWhileOneGrowsAndTheFloorHolds(t *testing.T) {
	for _, tc := range []struct {
		name        string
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

type protpoolReading struct {
	hundredths uint64
	after      time.Duration
}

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
	pod.resize(&grower, grower.anon+64*mib)
	pod.setAnon(reading())
	h.tick()
	if stopped := h.log.with("stopped"); len(stopped) != 0 {
		t.Fatalf("the guard gave the rise up while pid 301 ran: %q", stopped)
	}
	h.tickAfter(Defaults().Wait)
	h.requireKilled(302, 301)
}

func TestMemoryGuardEndsAGrowerAtTheSecondKillWhileARoleStartsSmallNewCommands(t *testing.T) {
	const (
		limit            = 16 * gib
		implementerAgent = 100
		architectAgent   = 200
		grower           = 58895
		firstReading     = 13001326592
		lastReading      = 14989762560
		growerEnd        = 10651459584
		growerStep       = 84427 * kib
	)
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

func TestMemoryGuardEndsAGrowerAtTheFirstKillBeforeASmallNewCommandHoweverFarApartItsReadingsCome(t *testing.T) {
	t.Parallel()
	const (
		compile      = 7088
		command      = 8485
		commandSize  = 36773888
		compileAtEnd = 2713825280
		lastReading  = 12933398528
	)
	band := []struct{ reading, compile uint64 }{
		{12539916288, 2264526848}, {12682919936, 2398826496}, {12857696256, 2638123008},
	}
	for _, tc := range []struct {
		name  string
		gap   time.Duration
		sizes string
		size  uint64
	}{
		{"within the window", Defaults().Interval, sizesBand, band[2].compile},
		{"wider apart than the window", 900 * time.Millisecond, sizesReread, compileAtEnd},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pod := newFakePod(t)
			pod.setLimit(strconv.FormatUint(16*gib, 10))
			agents := []int{1046, 817, 10842, 43627}
			for i, size := range []uint64{4213440512, 2880610304, 1615441920, 1521295360} {
				pod.add(fakeProcess{pid: agents[i], ppid: 1, name: "omp", args: []string{"omp", "--mode", "rpc"}, anon: size})
			}
			grower := fakeProcess{pid: compile, ppid: agents[1], args: []string{"compile"}, anon: band[0].compile}
			pod.add(grower,
				fakeProcess{pid: 55761, ppid: agents[0], args: []string{"python3.13"}, anon: 2303156224},
				fakeProcess{pid: 14244, ppid: agents[2], args: []string{"python3.13"}, anon: 511733760},
				fakeProcess{pid: 1924, ppid: agents[1], args: []string{"python3.13"}, anon: 439255040})
			pod.setAnon(band[0].reading)
			h := newHarnessWith(t, pod, protect("implementer", agents...), Config{Start: Defaults(), IssuePod: true})
			h.signal.onKill = exitFreeing(pod, 0)
			h.run()
			for i, r := range band[1:] {
				if i == len(band)-2 {
					pod.add(fakeProcess{pid: command, ppid: agents[0], args: []string{"legion"}, anon: commandSize})
				}
				pod.resize(&grower, r.compile)
				pod.setAnon(r.reading)
				h.tickAfter(tc.gap - Defaults().Interval)
			}
			h.requireKilled()
			pod.resize(&grower, compileAtEnd)
			pod.setAnon(lastReading)
			h.tickAfter(tc.gap - Defaults().Interval)
			h.requireKilled(compile)
			requireChosenBy(h, compile, ruleGrew, tc.sizes)
			requireEndedWith(h, compile, fmt.Sprintf(" size=%d reading=%d ", tc.size, uint64(lastReading)))
		})
	}
}

func TestMemoryGuardTakesNoGrowthAtTheMarkFromAReadOfAnEarlierStay(t *testing.T) {
	t.Parallel()
	const gap = 900 * time.Millisecond
	pod := newFakePod(t)
	flat := fakeProcess{pid: 300, ppid: 100, args: []string{"python3", "build.py"}, anon: 400 * mib}
	pod.add(agent(2*gib), flat)
	pod.setAnon(3100 * mib)
	h := newHarness(t, pod, protect("tester", 100)).run()
	pod.resize(&flat, 450*mib)
	h.tickAfter(gap)
	pod.resize(&flat, 500*mib)
	pod.setAnon(3000 * mib)
	h.tickAfter(gap)
	pod.add(fakeProcess{pid: 900, ppid: 100, args: []string{"legion"}, anon: 37 * mib})
	pod.setAnon(3300 * mib)
	h.tickAfter(gap)
	h.requireKilled()
	pod.setAnon(3500 * mib)
	h.tickAfter(gap)
	h.requireKilled(300)
	requireChosenBy(h, 300, ruleNew, sizesReread)
}

func TestMemoryGuardMeasuresEveryProcessFromTheBandsLastReadingWhereTheReadingAtTheMarkComesLate(t *testing.T) {
	t.Parallel()
	const late = 900 * time.Millisecond
	build := func(anon uint64) fakeProcess {
		return fakeProcess{pid: 300, ppid: 100, args: []string{"python3", "build.py"}, anon: anon * mib}
	}
	pool := func(pid, ppid int, anon uint64) fakeProcess {
		return fakeProcess{pid: pid, ppid: ppid, args: []string{"python3", "pool.py"}, anon: anon * mib}
	}
	command := func(pid int, anon uint64) fakeProcess {
		return fakeProcess{pid: pid, ppid: 100, args: []string{"command", strconv.Itoa(pid)}, anon: anon * mib}
	}
	builds := [][]fakeProcess{{build(600), command(303, 700)}, {build(602)}, {build(604)}}
	unread := command(303, 900)
	unread.unreadableSmaps = true
	type lateCase struct {
		name             string
		bandGap          time.Duration
		band             [][]fakeProcess
		mark             []fakeProcess
		meminfo, perRead time.Duration
		reading          uint64
		want             []int
		rule, sizes      string
		lessParent       uint64
	}
	cases := []lateCase{
		{name: "a command started since beside a build that grew 2 MiB", bandGap: late, band: builds,
			mark: []fakeProcess{build(606), command(900, 500)}, want: []int{900}, rule: ruleGrew, sizes: sizesSearch},
		{name: "a command started since beside a build that grew 2 MiB in the band's last window", bandGap: 100 * time.Millisecond, band: builds,
			mark: []fakeProcess{build(604), command(900, 500)}, want: []int{900}, rule: ruleGrew, sizes: sizesSearch},
		{name: "a fork that grew over its parent beside a build that grew 2 MiB", bandGap: late,
			band: [][]fakeProcess{{build(600), pool(700, 100, 900)}, {build(602)}, {build(604), pool(701, 700, 900)}},
			mark: []fakeProcess{build(606), pool(701, 700, 1500)}, want: []int{701}, rule: ruleGrew, sizes: sizesReread, lessParent: 900 * mib},
		{name: "a fork that has run a program of its own since beside a build that grew 2 MiB", bandGap: late,
			band: [][]fakeProcess{{build(600), pool(700, 100, 900)}, {build(602)}, {build(604), pool(701, 700, 900)}},
			mark: []fakeProcess{build(606), {pid: 701, ppid: 700, args: []string{"python3", "own.py"}, anon: 500 * mib}}, want: []int{701}, rule: ruleGrew, sizes: sizesReread},
		{name: "a fork started since whose parent shrank and is read after it beside a build that grew 300 MiB", bandGap: late,
			band: [][]fakeProcess{{build(600), pool(700, 100, 900)}, {build(602)}, {build(604)}},
			mark: []fakeProcess{build(904), pool(700, 100, 500), pool(701, 700, 1000)}, want: []int{701}, rule: ruleGrew, sizes: sizesSearch, lessParent: 500 * mib},
		{name: "a process flat in the band that grew from 100 to 700 MiB since beside a build that grew 2 MiB", bandGap: late,
			band: [][]fakeProcess{{build(600), command(303, 100)}, {build(602)}, {build(604)}},
			mark: []fakeProcess{build(606), command(303, 700)}, want: []int{303}, rule: ruleGrew, sizes: sizesReread},
		{name: "a process that grew since where the band's sizes are under the floor", bandGap: late,
			band: [][]fakeProcess{{build(100)}, nil, nil},
			mark: []fakeProcess{build(700), command(900, 37)}, want: []int{300}, rule: ruleGrew, sizes: sizesReading},
		{name: "a process the band listed and could not read is not one started since", bandGap: late,
			band: [][]fakeProcess{{build(100), unread}, nil, nil},
			mark: []fakeProcess{build(700), command(303, 900)}, want: []int{300}, rule: ruleGrew, sizes: sizesReading},
		{name: "slow reads that find 2 MiB of a rise of 400 MiB leave the order without them", bandGap: late, band: builds, perRead: 60 * time.Millisecond,
			mark: []fakeProcess{build(606), command(303, 1300)}, want: []int{303}, rule: ruleLargest, sizes: sizesReread},
		{name: "a build that grew 2 MiB while a protected process grew stays", bandGap: late,
			band: [][]fakeProcess{{build(600)}, {build(602)}, {build(604), command(303, 37)}},
			mark: []fakeProcess{build(606)}, want: []int{303}, rule: ruleNew, sizes: sizesReread},
		{name: "at the urgent share every process so grown and no flat one", bandGap: late,
			band: [][]fakeProcess{{build(600), command(303, 37)}},
			mark: []fakeProcess{build(606), command(900, 500)}, reading: 3800, want: []int{300, 900}, rule: ruleGrew, sizes: sizesSearch},
		{name: "at the urgent share a build that grew by the floor and a process flat in the band that grew more", bandGap: late, band: builds,
			mark: []fakeProcess{build(1104), command(303, 1300)}, reading: 3800, want: []int{300, 303}, rule: ruleGrew, sizes: sizesReread},
		{name: "at the urgent share every command started since where the band held protected processes alone", bandGap: late, band: [][]fakeProcess{nil, nil},
			mark: []fakeProcess{command(900, 500), command(901, 500)}, reading: 3800, want: []int{901, 900}, rule: ruleGrew, sizes: sizesReading},
	}
	for _, meminfo := range []time.Duration{0, 40 * time.Millisecond, 60 * time.Millisecond, 120 * time.Millisecond, 200 * time.Millisecond} {
		cases = append(cases, lateCase{name: fmt.Sprintf("a process flat in the band that grew since beside a build that grew 2 MiB, the read of meminfo taking %v", meminfo),
			bandGap: late, band: builds, meminfo: meminfo, mark: []fakeProcess{build(606), command(303, 1300)}, want: []int{303}, rule: ruleGrew, sizes: sizesReread})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pod := newFakePod(t)
			pod.add(agent(2 * gib))
			h := newHarness(t, pod, protect("tester", 100))
			h.signal.onKill = exitFreeing(pod, 0)
			atMark, perRead := slowMark(h)
			for i, changed := range tc.band {
				pod.add(changed...)
				pod.setAnon(3100 * mib)
				if i == 0 {
					h.run()
					continue
				}
				h.tickAfter(tc.bandGap - Defaults().Interval)
			}
			h.requireKilled()
			pod.add(tc.mark...)
			pod.setAnon(cmp.Or(tc.reading, 3500) * mib)
			atMark.Store(int64(tc.meminfo))
			perRead.Store(int64(tc.perRead))
			h.tickAfter(late - Defaults().Interval)
			h.requireKilled(tc.want...)
			requireRankedBy(h, tc.want[0], tc.rule, tc.sizes, tc.lessParent)
		})
	}
}

func TestMemoryGuardWaitsForNoSearchAtALateMarkWhereAProcessItHoldsGrewByTheFloor(t *testing.T) {
	t.Parallel()
	const search = 2 * time.Second
	floor := share(podLimit, harnessStart.FloorPercent)/kib*kib + kib
	for _, tc := range []struct {
		name  string
		grown uint64
		waits time.Duration
	}{
		{"grown by the floor", floor, 0},
		{"grown by less", floor - mib, search},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pod := newFakePod(t)
			grower := fakeProcess{pid: 300, ppid: 100, args: []string{"python3", "build.py"}, anon: 600 * mib}
			pod.add(agent(2*gib), grower)
			pod.setAnon(3100 * mib)
			h := newHarness(t, pod, protect("tester", 100)).run()
			for range 2 {
				pod.resize(&grower, grower.anon+2*mib)
				h.tickAfter(900*time.Millisecond - Defaults().Interval)
			}
			identities := slowIdentities(h, search)
			pod.resize(&grower, grower.anon+tc.grown)
			pod.add(fakeProcess{pid: 900, ppid: 100, args: []string{"legion"}, anon: 37 * mib})
			pod.setAnon(3500 * mib)
			markAt := h.clock.Now().Add(900 * time.Millisecond)
			h.tickAfter(900*time.Millisecond - Defaults().Interval)
			h.requireKilled(300)
			if waited := h.killed()[0].At.Sub(markAt); waited != tc.waits || len(identities()) != int(tc.waits/search) {
				t.Fatalf("the kill came %v after the reading at the mark and the search read %v, want %v", waited, identities(), tc.waits)
			}
		})
	}
}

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

func TestMemoryGuardEndsAGrowerReadOnceAtTheBandsLastReadingBeforeASleepingForkOfASharedBlock(t *testing.T) {
	const agentBytes = podLimit / 4
	kb := func(bytes uint64) uint64 { return bytes >> 10 << 10 }
	at := func(hundredths uint64) uint64 { return kb(podLimit / 10000 * hundredths) }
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

type replayReading struct {
	hundredths uint64
	after      time.Duration
}

var (
	latepoolArgs = []string{"/usr/bin/python3", "-c", "import os, signal, subprocess, sys, time; latepool", "pids", "held", "go", "2405181686", "0", "0", "0"}
	growArgs     = []string{"/usr/bin/python3", "-c", "import time; b=[]; [(b.append(bytearray(64<<20)), time.sleep(0.25)) for _ in iter(int, 1)]"}
)

type endedChoice struct {
	pid         int
	rule, sizes string
	lessParent  uint64
}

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

const latepoolBlock = 2412785664

type latepoolRun struct {
	name                   string
	band                   []replayReading
	forksAt                int
	mark                   replayReading
	after                  []replayReading
	limit, block, own      uint64
	stall, perRead         time.Duration
	withinInterval         bool
	slowAfterKill          bool
	preExec                uint64
	forkGrowers, lateForks bool
	grown                  []uint64
	newRead, lastNewRead   string
	atMark                 int
	want                   []endedChoice
}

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
	spent := h.clock.Now().Sub(markAt)
	if run.withinInterval {
		if kills := h.killed(); len(kills) == 0 || kills[0].At.Sub(markAt) > Defaults().Interval {
			t.Fatalf("the first kill %+v came after one interval from the reading at the mark, at %s", kills, markAt)
		}
	}
	if got, want := endedChoices(h), run.want[:max(run.atMark, 1)]; !slices.Equal(got, want) {
		t.Fatalf("at the first reading at the mark the guard ended %+v, want %+v; the log:\n%s", got, want, strings.Join(h.log.all(), "\n"))
	}
	for _, c := range run.want[:max(run.atMark, 1)] {
		requireNewRead(h, c.pid, run.newRead)
	}
	for i, r := range run.after {
		grow(i + 1)
		pod.setAnon(at(r.hundredths))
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

type guardRead struct {
	pid      int
	at       time.Time
	kills    int
	reported bool
}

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

func TestMemoryGuardEndsTheGrowerLeftAfterADipBelowTheMarkByItsGrowthSinceTheStaysFirstKill(t *testing.T) {
	const limit = 8 * gib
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

func heldBeside(t *testing.T, classify Classifier, started ...fakeProcess) *harness {
	t.Helper()
	return heldBesideRunning(t, classify, []string{"python3", "pool.py"}, started...)
}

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

func TestMemoryGuardComparesArgumentListsLongerThanTheScanReadsWhole(t *testing.T) {
	program := strings.Repeat("x", 5000)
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

func TestMemoryGuardRanksANewProcessThatRunsItsParentsExecutableWithOtherArgumentsByItsWholeSize(t *testing.T) {
	h := heldBeside(t, protect("tester", 100),
		fakeProcess{pid: 701, ppid: 700, start: 7000, exe: "/usr/bin/python3.13", args: []string{"python3", "pool.py"}, anon: gib + 2*mib},
		fakeProcess{pid: 702, ppid: 700, start: 7010, exe: "/usr/bin/python3.13", args: []string{"python3", "worker.py"}, anon: 300 * mib},
		fakeProcess{pid: 720, ppid: 100, start: 7020, args: []string{"python3", "idle.py"}, anon: 250 * mib},
	)
	requireMarkKill(h, 702, 300*mib)
	requireRankedBy(h, 702, "new", "reread", 0)
}

func TestMemoryGuardRanksANewProcessThatRunsAnotherExecutableThanItsParentByItsWholeSize(t *testing.T) {
	h := heldBeside(t, protect("tester", 100),
		fakeProcess{pid: 701, ppid: 700, start: 7000, exe: "/usr/bin/python3.13", args: []string{"python3", "pool.py"}, anon: gib + 2*mib},
		fakeProcess{pid: 702, ppid: 700, start: 7010, exe: "/usr/bin/node", args: []string{"python3", "pool.py"}, anon: 300 * mib},
		fakeProcess{pid: 720, ppid: 100, start: 7020, args: []string{"python3", "idle.py"}, anon: 250 * mib},
	)
	requireMarkKill(h, 702, 300*mib)
	requireRankedBy(h, 702, "new", "reread", 0)
}

func TestMemoryGuardRanksAForkWhoseParentItHasNotReadByItsWholeSize(t *testing.T) {
	h := heldBeside(t, protect("tester", 100, 700),
		fakeProcess{pid: 701, ppid: 700, start: 7000, exe: "/usr/bin/python3.13", args: []string{"python3", "pool.py"}, anon: gib + 2*mib},
		fakeProcess{pid: 720, ppid: 100, start: 7020, args: []string{"python3", "idle.py"}, anon: 250 * mib},
	)
	requireMarkKill(h, 701, gib+2*mib)
	requireRankedBy(h, 701, "new", "reread", 0)
}

func TestMemoryGuardEndsAForkThatHoldsMoreThanItsParentAndSaysWhatItsRankDidNotCount(t *testing.T) {
	h := heldBeside(t, protect("tester", 100),
		fakeProcess{pid: 701, ppid: 700, start: 7000, exe: "/usr/bin/python3.13", args: []string{"python3", "pool.py"}, anon: gib + 100*mib},
		fakeProcess{pid: 720, ppid: 100, start: 7020, args: []string{"python3", "idle.py"}, anon: 50 * mib},
	)
	requireMarkKill(h, 701, gib+100*mib)
	requireRankedBy(h, 701, "new", "reread", gib)
}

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

func TestMemoryGuardTakesTheBandsProcessesAsTheBandReadThemAtTheMark(t *testing.T) {
	var identities func() []int
	pod, h := heldSleeper(t, protect("tester", 100), func(h *harness) { identities = slowIdentities(h, 0) })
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

func TestMemoryGuardNeverEndsAKilledProcessAgainWhileItHasNotExited(t *testing.T) {
	for _, tc := range []struct {
		name    string
		grower  int
		idle    bool
		want    []int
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

func TestMemoryGuardEndsTheGrowerFirstAtAnIntervalAboveTheWindow(t *testing.T) {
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
	for _, reading := range []uint64{3450, 3500} {
		pod.resize(&grower, grower.anon+50*mib)
		pod.setAnon(reading * mib)
		h.tick()
	}
	h.requireKilled(300)
	requireChosenBy(h, 300, ruleGrew, sizesReread)
}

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

func TestMemoryGuardDoesNotKillOrReportAProcessThatExitedBeforeTheKill(t *testing.T) {
	pod := newFakePod(t)
	grow := fakeProcess{pid: 810, ppid: 100, start: 7000, args: []string{"python3", "grow.py"}, anon: gib}
	load := fakeProcess{pid: 811, ppid: 100, start: 7100, args: []string{"python3", "load.py"}, anon: 600 * mib}
	pod.add(agent(2600*mib), grow, load)
	pod.setAnon(3700 * mib)
	h := newHarness(t, pod, protect("tester", 100))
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
	counterReads := 0
	h.g.counterRead = func() {
		if counterReads++; counterReads == 2 {
			releaseScan()
			h.g.scans.Wait()
		}
	}
	h.start()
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

func panicTwoCallsDeep(line *int) { panicHere(line) }

func panicHere(line *int) {
	panic(callerLine(line, "a test's panic two calls deep"))
}

func callerLine(line *int, msg string) string {
	_, _, *line, _ = runtime.Caller(1)
	return msg
}

func TestMemoryGuardLetsGoOfALargeSmapsBufferOnAPanic(t *testing.T) {
	for _, tc := range []struct {
		name   string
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
			h.stop()
			if c := cap(tc.buffer(h.g)); c > maxHeldFile {
				t.Fatalf("after the panic the guard holds a smaps buffer of %d bytes, want none past %d", c, maxHeldFile)
			}
		})
	}
}

func TestMemoryGuardClosesTheHandlesOfTheWaitBeforeAnEarlyKillOnceOnAPanic(t *testing.T) {
	for _, tc := range []struct {
		name   string
		arm    func(h *harness, panicking *atomic.Bool)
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

func TestMemoryGuardClosesTheHandlesOfTheWaitBeforeAnEarlyKillOnceOnAPanicInALaterReadAgain(t *testing.T) {
	pod, h, grow, _ := urgentBand(t, func(pod *fakePod) func(int) bool { return exitFreeing(pod, 0) })
	grow()
	pod.setAnon(3600 * mib)
	h.tick()
	h.requireKilled(302)
	grow()
	h.g.smapsRead = func(int) {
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

func TestMemoryGuardWaitsLongerThanItsIntervalOnlyWhereItIsCalmFarBelowTheBand(t *testing.T) {
	t.Parallel()
	const ms = time.Millisecond
	bandAt16, bandAt4 := bandStart(16*gib, 75), bandStart(4*gib, 75)
	for _, tc := range []struct {
		name           string
		limit, reading uint64
		interval       time.Duration
		phase          phase
		off            bool
		want           time.Duration
	}{
		{name: "far below at 32 GiB", limit: 32 * gib, reading: 6 * gib, interval: 100 * ms, want: 1000 * ms},
		{name: "1 GiB of 16", limit: 16 * gib, reading: gib, interval: 100 * ms, want: 755 * ms},
		{name: "2 GiB of 16", limit: 16 * gib, reading: 2 * gib, interval: 100 * ms, want: 664 * ms},
		{name: "6 GiB of 16", limit: 16 * gib, reading: 6 * gib, interval: 100 * ms, want: 300 * ms},
		{name: "9 GiB of 16, near the band", limit: 16 * gib, reading: 9 * gib, interval: 100 * ms, want: 100 * ms},
		{name: "10 GiB of 16, near the band", limit: 16 * gib, reading: 10 * gib, interval: 100 * ms, want: 100 * ms},
		{name: "a byte below the band at 16 GiB", limit: 16 * gib, reading: bandAt16 - 1, interval: 100 * ms, want: 100 * ms},
		{name: "at the band's start at 16 GiB", limit: 16 * gib, reading: bandAt16, interval: 100 * ms, want: 100 * ms},
		{name: "in the band at 16 GiB", limit: 16 * gib, reading: 11 * gib, interval: 100 * ms, want: 100 * ms},
		{name: "above the mark at 16 GiB", limit: 16 * gib, reading: 13 * gib, interval: 100 * ms, want: 100 * ms},

		{name: "nothing in use at 4 GiB", limit: 4 * gib, interval: 100 * ms, want: 136 * ms},
		{name: "256 MiB of 4 GiB", limit: 4 * gib, reading: 256 * mib, interval: 100 * ms, want: 114 * ms},
		{name: "1 GiB of 4, near the band", limit: 4 * gib, reading: gib, interval: 100 * ms, want: 100 * ms},
		{name: "a byte below the band at 4 GiB", limit: 4 * gib, reading: bandAt4 - 1, interval: 100 * ms, want: 100 * ms},
		{name: "at the band's start at 4 GiB", limit: 4 * gib, reading: bandAt4, interval: 100 * ms, want: 100 * ms},
		{name: "in the band at 4 GiB", limit: 4 * gib, reading: 2800 * mib, interval: 100 * ms, want: 100 * ms},
		{name: "above the mark at 4 GiB", limit: 4 * gib, reading: 3200 * mib, interval: 100 * ms, want: 100 * ms},

		{name: "far below at an interval of 50 ms", limit: 16 * gib, reading: 3 * gib, interval: 50 * ms, want: 623 * ms},
		{name: "far below at an interval of 300 ms", limit: 16 * gib, reading: 3 * gib, interval: 300 * ms, want: 373 * ms},
		{name: "near the band at an interval of 300 ms", limit: 16 * gib, reading: 6 * gib, interval: 300 * ms, want: 300 * ms},
		{name: "far below at an interval of 2 s", limit: 16 * gib, reading: gib, interval: 2000 * ms, want: 2000 * ms},
		{name: "far below 4 GiB at an interval of 50 ms", limit: 4 * gib, reading: 256 * mib, interval: 50 * ms, want: 164 * ms},
		{name: "far below 4 GiB at an interval of 300 ms", limit: 4 * gib, reading: 256 * mib, interval: 300 * ms, want: 300 * ms},
		{name: "far below 4 GiB at an interval of 2 s", limit: 4 * gib, reading: 256 * mib, interval: 2000 * ms, want: 2000 * ms},
		{name: "in the band at an interval of 50 ms", limit: 16 * gib, reading: 11 * gib, interval: 50 * ms, want: 50 * ms},
		{name: "in the band at an interval of 2 s", limit: 16 * gib, reading: 11 * gib, interval: 2000 * ms, want: 2000 * ms},

		{name: "waiting on a kill", limit: 16 * gib, reading: gib, interval: 100 * ms, phase: waiting, want: 100 * ms},
		{name: "stopped for the rise", limit: 16 * gib, reading: gib, interval: 100 * ms, phase: stopped, want: 100 * ms},
		{name: "off", limit: 16 * gib, reading: gib, interval: 100 * ms, off: true, want: 100 * ms},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := New(Config{Start: Settings{ActPercent: 75, FloorPercent: 10, Wait: 5 * time.Second, Interval: tc.interval}})
			g.lastLimit, g.lastReading, g.phase, g.on = tc.limit, tc.reading, tc.phase, !tc.off
			if got := g.nextWait().Round(ms); got != tc.want {
				t.Fatalf("after a reading of %d MiB at a limit of %d MiB the guard waits %s, want %s", tc.reading/mib, tc.limit/mib, got, tc.want)
			}
		})
	}
}

func TestMemoryGuardComesToTheBandInTimeForARiseFromFarBelowIt(t *testing.T) {
	t.Parallel()
	const growers, phases = 6, 16
	settings := Defaults()
	for _, tc := range []struct {
		name              string
		limit, from, rise uint64
		readings          int
	}{
		{"1.5 GiB a second in a pod of 4 GiB", 4 * gib, 512 * mib, 1536 * mib, 2},
		{"1.5 GiB a second in a pod of 16 GiB", 16 * gib, 2 * gib, 1536 * mib, 2},
		{"6 GiB a second in a pod of 16 GiB", 16 * gib, 2 * gib, 6 * gib, 2},
		{"10.5 GiB a second in a pod of 16 GiB", 16 * gib, 2 * gib, 10752 * mib, 1},
	} {
		band, mark := bandStart(tc.limit, settings.ActPercent), share(tc.limit, settings.ActPercent)
		anInterval := tc.rise/uint64(time.Second/settings.Interval) + kib
		for phase := range uint64(phases) {
			from := tc.from + phase*min(tc.rise, band-tc.from)/phases
			t.Run(fmt.Sprintf("%s from %d MiB", tc.name, from/mib), func(t *testing.T) {
				t.Parallel()
				pod := newFakePod(t)
				pod.setLimit(strconv.FormatUint(tc.limit, 10))
				pod.add(agent(from/20), fakeProcess{pid: 200, ppid: 100, args: []string{"python3", "idle.py"}, anon: from - from/20})
				rise := make([]fakeProcess, growers)
				for i := range rise {
					rise[i] = fakeProcess{pid: 300 + i, ppid: 100, args: []string{"python3", "grow.py"}}
					pod.add(rise[i])
				}
				pod.setAnon(from)
				h := newHarnessWith(t, pod, protect("tester", 100), Config{Start: settings, IssuePod: true})
				var inTheBand []uint64
				h.g.observe = func(_ time.Time, reading, _ uint64) {
					if reading >= band && reading < mark {
						inTheBand = append(inTheBand, reading)
					}
				}
				h.run()
				for len(h.signal.kills()) == 0 && pod.anon < tc.limit {
					after := h.clock.Now().Add(h.pending.d).Sub(testStart)
					grown := uint64(after.Seconds() * float64(tc.rise))
					for i := range rise {
						pod.resize(&rise[i], grown/growers)
					}
					pod.setAnon(from + grown)
					h.tick()
				}
				if len(inTheBand) < tc.readings || inTheBand[0] > band+anInterval {
					t.Errorf("before the mark, %d MiB, the guard read %d in the band, want %d or more readings there, the first at most an interval's rise, %d MiB, above its start, %d MiB",
						mark/mib, inTheBand, tc.readings, anInterval/mib, band/mib)
				}
				h.requireKilled(300 + growers - 1)
				if k := h.killed()[0]; k.ReadingBytes < mark || k.ReadingBytes > mark+anInterval {
					t.Errorf("the guard ended the grower at a reading of %d MiB, want one at most an interval's rise, %d MiB, above the mark, %d MiB",
						k.ReadingBytes/mib, anInterval/mib, mark/mib)
				}
			})
		}
	}
}

func TestMemoryGuardReadsAQuietPodLessOftenThanEachInterval(t *testing.T) {
	t.Parallel()
	pod := newFakePod(t)
	pod.setLimit(strconv.FormatUint(16*gib, 10))
	pod.add(agent(gib))
	pod.setAnon(gib)
	h := newHarnessWith(t, pod, protect("tester", 100), Config{Start: Defaults(), IssuePod: true})
	readings := 0
	h.g.observe = func(time.Time, uint64, uint64) { readings++ }
	h.run()
	for h.clock.Now().Sub(testStart) < time.Minute {
		h.tick()
	}
	if want := 81; readings != want {
		t.Fatalf("in a quiet minute at 1 GiB of 16 GiB the guard read /proc/meminfo %d times, want %d: at the start and then each 755 ms", readings, want)
	}
}

func TestMemoryGuardTakesSettingsThatArriveInALongWaitAtTheWaitsEnd(t *testing.T) {
	t.Parallel()
	pod := newFakePod(t)
	pod.setLimit(strconv.FormatUint(16*gib, 10))
	pod.add(agent(2*gib), fakeProcess{pid: 300, ppid: 100, args: []string{"python3", "grow.py"}, anon: 6 * gib})
	pod.setAnon(8200 * mib)
	settings := Defaults()
	h := newHarnessWith(t, pod, protect("tester", 100), Config{Start: settings, IssuePod: true}).run()
	h.requireKilled()
	if h.pending.d <= settings.Interval || h.pending.d > time.Second {
		t.Fatalf("at 8200 MiB of 16 GiB the guard waits %s, want more than its interval, %s, and at most 1s", h.pending.d, settings.Interval)
	}
	h.g.Apply("tester", &shimwire.LauncherMemoryGuard{ActPercent: 50, FloorPercent: 10, WaitSeconds: 5, IntervalMilliseconds: 200}, false)
	h.tick()
	h.requireKilled(300)
	if h.pending.d != 200*time.Millisecond {
		t.Fatalf("after the kill the guard waits %s, want the new interval, 200ms", h.pending.d)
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

func TestMemoryGuardKillShowsNoArgumentWithATokenThatIsAURLWithNoAtSignAfterALabel(t *testing.T) {
	requireKillNamesAlone(t, "curl -H Bearer http://u:SECRETPASS", newFakePod(t),
		fakeProcess{args: []string{"curl", "-H", "Bearer", "http://u:SECRETPASS"}}, "curl", "SECRETPASS", "Bearer", "-H")
}

func TestMemoryGuardKillShowsNoArgumentWithASecretInsideOrPastClassifierArgsBytes(t *testing.T) {
	args := slices.Concat([]string{"curl", "--password=INSIDEPASS"}, slices.Repeat([]string{"w"}, 3000), []string{"--password=PASTPASS"})
	if at := strings.Index(strings.Join(args, "\x00"), "PASTPASS"); at < classifierArgsBytes {
		t.Fatalf("the last secret starts at byte %d of the arguments, within classifierArgsBytes (%d)", at, classifierArgsBytes)
	}
	requireKillNamesAlone(t, "a list past classifierArgsBytes", newFakePod(t), fakeProcess{args: args},
		"curl", "INSIDEPASS", "PASTPASS", "--password")
}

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
		fakeProcess{pid: omp, ppid: shim, exe: "/opt/omp/bin/omp", args: []string{"omp"}, ns: "pid:[4026532001]", anon: 2 * gib},
		fakeProcess{pid: kernel, ppid: omp, exe: "/usr/bin/python3", args: []string{"python3", "-m", "kernel"}, ns: "pid:[4026532001]", anon: 700 * mib},
		fakeProcess{pid: eval, ppid: omp, exe: "/usr/bin/bun", args: []string{"bun", "eval.js"}, ns: "pid:[4026532001]", anon: 450 * mib},
	)
	pod.addSelf(fakeProcess{ppid: 1, name: "legion", args: []string{"legion", "launcher"}, anon: 3 * gib})
	pod.setAnon(3800 * mib)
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
	h.tick()
	pod.setAnon(3800 * mib)
	h.tick()
	h.requireKilled(kernel, eval)
}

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

func TestMemoryGuardNeverEndsItsOwnProcessWhereNothingSetsItsSelf(t *testing.T) {
	self := os.Getpid()
	pod := newFakePod(t)
	pod.add(fakeProcess{pid: self, ppid: 1, args: []string{"legion", "launcher"}, anon: 3 * gib})
	pod.setAnon(3500 * mib)
	h := newHarnessKeepingSelf(t, pod, protect("tester"), Config{Start: harnessStart})
	h.run()
	h.tick()
	if tried := h.signal.attempts(); len(tried) != 0 {
		t.Fatalf("with its own process %d unprotected by the classifier and no Self set, the guard tried to kill %v, want none", self, tried)
	}
	if got := h.log.with("stopped for this rise reason=nothing to end"); len(got) != 1 {
		t.Fatalf("the guard's lines of a rise it stopped with nothing to end are %q, want one", got)
	}
}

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

func TestMemoryGuardLeavesOutAProcessThatExitsWhileItIsRead(t *testing.T) {
	for _, tc := range []struct {
		name          string
		unreadableExe bool
		listed        bool
		exits         func(pod *fakePod, h *harness)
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
	if err := h.Signal(syscall.SIGKILL); err != nil {
		t.Fatalf("pidfd_send_signal: %v", err)
	}
	testwait.Eventually(t, "the pidfd to read as exited", h.Exited)
	err = cmd.Wait()
	reaped = true
	if status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
		t.Fatalf("the process ended with %v, want SIGKILL", err)
	}
}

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

func TestMemoryGuardEndsAtAnUrgentReadingAfterAKillEachGrowerItKnowsAsItReadsItBeforeTheFullRead(t *testing.T) {
	const perRead = 25 * time.Millisecond
	at := func(hundredths uint64) uint64 { return podLimit / 10000 * hundredths >> 10 << 10 }
	pod := newFakePod(t)
	parent := fakeProcess{pid: 700, ppid: 100, start: 5000, exe: "/usr/bin/python3.13", args: latepoolArgs, anon: latepoolBlock - 40*mib}
	pod.add(agent(gib), parent)
	pod.setAnon(at(7600))
	var h *harness
	var mu sync.Mutex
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

func TestMemoryGuardReadsTheCounterOfAnUrgentReadingOnlyAfterItsLastKillAtTheMarkAndInTheWait(t *testing.T) {
	at := func(hundredths uint64) uint64 { return podLimit / 10000 * hundredths >> 10 << 10 }
	pod := newFakePod(t)
	parent := fakeProcess{pid: 700, ppid: 100, start: 5000, exe: "/usr/bin/python3.13", args: latepoolArgs, anon: latepoolBlock - 40*mib}
	pod.add(agent(podLimit/4), parent)
	pod.setAnon(at(7600))
	var mu sync.Mutex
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
			late.unreadableSmaps = true
			pod.add(late)
		} else if late.unreadableSmaps {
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

func TestMemoryGuardRanksAGrowerWhoseReadAtTheMarkFailedByItsGrowthSinceTheStaysFirstKill(t *testing.T) {
	h := heldGrowerUnreadAtTheMark(t)
	h.pod.setAnon(3550 * mib)
	h.tickAfter(150 * time.Millisecond)
	h.requireKilled(801, 802)
	requireChosenBy(h, 802, "grew-since-kill", "reading")
}

func TestMemoryGuardGoesOnAfterAKillForAGrowerWhoseReadAtTheMarkFailed(t *testing.T) {
	h := heldGrowerUnreadAtTheMark(t)
	h.pod.setAnon(3620 * mib)
	h.tick()
	h.requireKilled(801, 802)
	requireChosenBy(h, 802, "grew", "reading")
}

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
	late := fakeProcess{pid: 802, ppid: 700, start: 6002, exe: "/usr/bin/python3.13", args: latepoolArgs, anon: 2413174784}
	started := []fakeProcess{
		{pid: 803, ppid: 700, start: 6003, exe: "/usr/bin/python3.13", args: growArgs, anon: 53489664},
		{pid: 804, ppid: 700, start: 6004, exe: "/usr/bin/python3.13", args: growArgs, anon: 72220672},
		{pid: 805, ppid: 700, start: 6005, exe: "/usr/bin/python3.13", args: growArgs, anon: 71761920},
	}
	stepAfterTheKill := false
	h.signal.onKill = func(pid int) bool {
		if pid == 801 {
			late.args, late.anon = growArgs, 62021632
			pod.add(late)
			pod.add(started...)
			stepAfterTheKill = true
		}
		return exit(pid)
	}
	h.g.smapsRead = func(pid int) {
		if pid == late.pid && stepAfterTheKill {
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
	late := fakeProcess{pid: 802, ppid: 700, start: 6002, exe: "/usr/bin/python3.13", args: latepoolArgs, anon: 2413174784}
	atMark, lateReads := false, 0
	h.g.smapsRead = func(pid int) {
		if pid != late.pid || !atMark {
			return
		}
		if lateReads++; lateReads == 2 {
			pod.resize(&late, 73*mib)
		}
	}
	h.signal.onOpen = func(pid int) {
		if pid == ended.pid {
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

func TestMemoryGuardRanksAGrowerFirstReadAfterTheStaysFirstKillBeforeALargeProcessThatNeverGrew(t *testing.T) {
	pod := newFakePod(t)
	pod.setLimit(strconv.FormatUint(8*gib, 10))
	shim := fakeProcess{pid: 99, ppid: 1, exe: "/scratch/bin/launcher.test", args: []string{"/scratch/bin/launcher.test", "worker-shim"}, anon: 28446720}
	omp := agent(2174492672)
	omp.ppid = shim.pid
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
		perRead.Store(0)
		if pid == 805 {
			pod.resize(growers[0], 73019392)
			pod.resize(growers[2], 71901184)
		}
		return exit(pid)
	}
	h.run()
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
		sizes   [5]uint64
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

func endedPIDs(cs []endedChoice) []int {
	pids := make([]int, 0, len(cs))
	for _, c := range cs {
		pids = append(pids, c.pid)
	}
	slices.Sort(pids)
	return pids
}

func TestMemoryGuardEndsAtAnUrgentReadingEveryGrowerThatStartedDuringTheStayInTheBand(t *testing.T) {
	const urgentReading = 4034203648
	pod := newFakePod(t)
	shim := fakeProcess{pid: 99, ppid: 1, exe: "/scratch/bin/launcher.test", args: []string{"/scratch/bin/launcher.test", "worker-shim"}, anon: 25559040}
	omp := agent(1097945088)
	omp.ppid = shim.pid
	parent := fakeProcess{pid: 700, ppid: 100, start: 5000, exe: "/usr/bin/python3.13", args: latepoolArgs, anon: 2080919552}
	pod.add(shim, omp, parent)
	pod.setAnon(74711040)
	h := newHarness(t, pod, protect("controller", 99, 100))
	_, perRead := slowMark(h)
	exit := exitFreeing(pod, 0)
	h.signal.onKill = func(pid int) bool {
		perRead.Store(0)
		return exit(pid)
	}
	h.run()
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
	perRead.Store(int64(35 * time.Millisecond))
	markAt := h.clock.Now().Add(102 * time.Millisecond)
	h.tickAfter(2 * time.Millisecond)
	perRead.Store(0)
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

func TestMemoryGuardEndsAtAnUrgentReadingAProcessThatGrewSinceTheStaysFirstKill(t *testing.T) {
	for _, tc := range []struct {
		name string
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

func TestMemoryGuardEndsAtAnUrgentReadingAProcessThatStartedDuringTheStayWithMemoryOfItsOwn(t *testing.T) {
	for _, tc := range []struct {
		name               string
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

func TestMemoryGuardCountsNoGrowthSinceTheStaysFirstKillForAForkTheSearchReadBeforeItsParent(t *testing.T) {
	laterMark := func(urgent bool) func(*testing.T, time.Duration) (*harness, uint64) {
		return func(t *testing.T, perRead time.Duration) (*harness, uint64) {
			return forkReadBeforeItsParentAtALaterMark(t, urgent, perRead)
		}
	}
	for _, tc := range []struct {
		name    string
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

func forkAtALaterMark(t *testing.T, urgent bool, args []string, perRead time.Duration, before func(h *harness)) (*fakePod, *harness) {
	t.Helper()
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

func TestMemoryGuardEndsNoProcessForTheStayAtAnUrgentReadingOfTheWaitWhereTheOneNotNewToItHasEnded(t *testing.T) {
	for _, tc := range []struct {
		name   string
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

func TestMemoryGuardEndsAtAnUrgentReadingOfTheWaitTheSetsItReadAgainBeforeItReadsOneNotNewToTheStayBeforeTheFullRead(t *testing.T) {
	const fullRead = 200 * time.Millisecond
	for _, tc := range []struct {
		name        string
		worker      uint64
		first, then int
		why         string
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

func TestMemoryGuardCountsItsProgramsGrowthSinceTheKillForAForkTheSearchReadBeforeItsParentBeforeTheKill(t *testing.T) {
	for _, tc := range []struct {
		name      string
		perRead   time.Duration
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

func TestMemoryGuardCountsItsProgramsGrowthSinceTheKillForAForkThatRunsItsOwnProgramBeforeTheFullRead(t *testing.T) {
	for _, tc := range []struct {
		name   string
		atKill uint64
		ended  endedChoice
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

func TestMemoryGuardTakesTheSearchsReadOfAForkAsAForksReadWhereTheFullReadReadsItsParentAndNotTheFork(t *testing.T) {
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
	pod.remove(400)
	pod.add(fakeProcess{pid: 401, ppid: 1, start: 4010, args: []string{"python3", "pool.py"}, anon: 305 * mib})
	pod.setAnon(3500 * mib)
	h.tick()
	if got := h.signal.kills(); !slices.Equal(got, []int{300, 402}) {
		t.Fatalf("the guard killed %v, want [300 402]: at 3500 MiB, not fallen, pid 401 is an orphan that still runs its parent's program, a fork, at the 305 MiB of its fork's read before the kill of pid 402, so nothing has grown since that kill; it ended %+v; the log:\n%s",
			got, endedChoices(h), strings.Join(h.log.all(), "\n"))
	}
}

func TestMemoryGuardTakesNoForksReadFromAParentFirstReadAtALaterReading(t *testing.T) {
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

func TestMemoryGuardTakesNoGrowthSinceAKillFromAForkThatRunsItsOwnProgramBetweenTwoReadsOfTheKillsReading(t *testing.T) {
	for _, tc := range []struct {
		name string
		exec forkExec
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

type forkExec int

const (
	noExec forkExec = iota
	execBetweenTheReads
	execBeforeTheMark
)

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
		pod.remove(302)
		if exec == execBetweenTheReads {
			pod.add(own)
		}
	}
	h.run()
	pod.setAnon(3100 * mib)
	h.tick()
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
	pod.setAnon(3500 * mib)
	h.tick()
	return h, asOf
}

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
	pod.add(fakeProcess{pid: 401, ppid: 400, start: 4010, args: []string{"python3", "build.py"}, anon: 140 * mib})
	pod.setAnon(3800 * mib)
	h.tick()
	if got := h.signal.kills(); !slices.Equal(got, []int{300, 402}) {
		t.Fatalf("the guard killed %v, want [300 402]: at 3800 MiB, not fallen, pid 401's program has grown 140 MiB since the kill of pid 300, counted from 0, so the guard goes on and ends pid 402, the largest new to the stay; it ended %+v; the log:\n%s",
			got, endedChoices(h), strings.Join(h.log.all(), "\n"))
	}
	h.requireKilled(300, 402)
}

func TestMemoryGuardTakesNoForksFlagFromALaterReadOfItsParentsProgramForAProcessFirstReadAfterTheStaysFirstKill(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"it runs its parent's program", []string{"python3", "pool.py"}},
		{"it runs its own program again", []string{"python3", "build.py"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads func() []smapsReadAt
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

func TestMemoryGuardTakesTheSearchsForkReadAsTheSizeAsOfTheStaysFirstKillForAForkThatRunsItsOwnProgramBeforeTheFullRead(t *testing.T) {
	var reads func() []smapsReadAt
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

func TestMemoryGuardTakesNoForksFlagFromALaterReadOfItsParentsProgramForAReadBeforeAKillAtALaterMark(t *testing.T) {
	var reads func() []smapsReadAt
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
		h.signal.onKill = exitFreeing(h.pod, 0)
	})
	requireChosenBy(h, 402, "new", "search")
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
	pod.add(fakeProcess{pid: 401, ppid: 400, start: 4010, args: []string{"python3", "build.py"}, anon: 305 * mib})
	pod.setAnon(3500 * mib)
	h.tick()
	if got := h.signal.kills(); !slices.Equal(got, []int{300, 402}) {
		t.Fatalf("the guard killed %v, want [300 402]: at 3500 MiB, not fallen, nothing has grown since the kill of pid 402, pid 401 at the 305 MiB of its read before it, from no fork's read; it ended %+v; the log:\n%s",
			got, endedChoices(h), strings.Join(h.log.all(), "\n"))
	}
	h.requireKilled(300, 402)
}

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

var poolFork = fakeProcess{pid: 311, ppid: 310, start: 5110, args: []string{"python3", "pool.py"}, anon: 600 * mib}

func TestMemoryGuardKeepsAnOrphansForkReadAsItsSizeAsOfAKillUntilItsArgumentsChange(t *testing.T) {
	for _, tc := range []struct {
		name string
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

func TestMemoryGuardCountsFromNothingAForkThatRewritesItsArgumentsAfterAKillAndNotAProcessThatWasNoFork(t *testing.T) {
	worker := poolFork
	worker.args = []string{"python3", "worker.py"}
	for _, tc := range []struct {
		name  string
		child fakeProcess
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

func TestMemoryGuardTakesNoSizeOrFlagAsOfAKillFromAZombieOrFromAPidsEarlierProcess(t *testing.T) {
	started := fakeProcess{pid: 311, ppid: 310, start: 9999, args: []string{"python3", "build.py"}, anon: 150 * mib}
	for _, tc := range []struct {
		name string
		gone func(pod *fakePod)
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

func TestMemoryGuardEndsWithTheFirstKillOfAnUrgentReadingOfTheWaitAGrowerItReadAgainUnderTheFloor(t *testing.T) {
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

func TestMemoryGuardTakesNoHistoryAtAnUrgentReadingOfTheWaitFromAZombieOrAPidAnotherProcessNowHolds(t *testing.T) {
	for _, tc := range []struct {
		name string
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

func TestMemoryGuardSendsTheFirstKillOfAnUrgentReadingOfTheWaitOnceThoughItsProcessLingers(t *testing.T) {
	pod := newFakePod(t)
	first := fakeProcess{pid: 301, ppid: 100, start: 5100, args: []string{"python3", "grow.py"}, anon: 300 * mib}
	pod.add(agent(2*gib), fakeProcess{pid: 300, ppid: 100, start: 5000, args: []string{"python3", "parent.py"}, anon: 600 * mib}, first)
	pod.setAnon(3100 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	exit := exitFreeing(pod, 0)
	h.signal.onKill = func(pid int) bool {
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

func TestMemoryGuardTakesTheReadingBeforesReadWithItsSettledForkFlagAsOfAKill(t *testing.T) {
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
		kill, exit := h.signal.onKill, exitFreeing(h.pod, 0)
		h.signal.onKill = func(pid int) bool { return kill(pid) || exit(pid) }
	})
	key := procKey{pid: 401, start: 4010}
	if r := h.g.sizes[key]; hide || r.readBefore || r.beforeKill != 1 || !slices.Equal(r.atReading, []forkRead{{size: 305 * mib}}) {
		t.Fatalf("pid 401's reads at the later mark are %+v, %d of them before the kill; want the search's alone, before the kill: the case this test is about did not occur; the log:\n%s",
			r.atReading, r.beforeKill, strings.Join(h.log.all(), "\n"))
	}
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
