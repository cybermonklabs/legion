package memoryguard

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type fakeCgroup struct {
	t       *testing.T
	version string
	dir     string
}

type fakeStat struct {
	anon, file, inactiveFile, shmem uint64
	noShmem                         bool
}

func newFakeCgroup(t *testing.T, version string) *fakeCgroup {
	t.Helper()
	return newFakeCgroupIn(t, version, t.TempDir())
}

func newFakeCgroupIn(t *testing.T, version, dir string) *fakeCgroup {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	c := &fakeCgroup{t: t, version: version, dir: dir}
	c.setKills(0)
	c.setUsage(gib)
	c.setLimit(strconv.FormatUint(podLimit, 10))
	c.setStat(fakeStat{anon: 700 * mib, file: 300 * mib, inactiveFile: 100 * mib, shmem: 16 * mib})
	if version == cgroupV2 {
		c.write("memory.oom.group", "0\n")
	}
	return c
}

func (c *fakeCgroup) write(name, content string) {
	c.t.Helper()
	if err := os.WriteFile(filepath.Join(c.dir, name), []byte(content), 0o644); err != nil {
		c.t.Fatal(err)
	}
}

func (c *fakeCgroup) path(name string) string { return filepath.Join(c.dir, name) }

func (c *fakeCgroup) setKills(n uint64) {
	if c.version == cgroupV2 {
		c.setEvents(41, n)
		return
	}
	c.write("memory.oom_control", fmt.Sprintf("oom_kill_disable 0\nunder_oom 0\noom_kill %d\n", n))
}

func (c *fakeCgroup) setEvents(atMax, kills uint64) {
	c.write("memory.events", fmt.Sprintf("low 0\nhigh 0\nmax %d\noom 3\noom_kill %d\noom_group_kill 0\n", atMax, kills))
}

func (c *fakeCgroup) setUsage(n uint64) {
	name := "memory.usage_in_bytes"
	if c.version == cgroupV2 {
		name = "memory.current"
	}
	c.write(name, strconv.FormatUint(n, 10)+"\n")
}

func (c *fakeCgroup) setLimit(text string) {
	name := "memory.limit_in_bytes"
	if c.version == cgroupV2 {
		name = "memory.max"
	}
	c.write(name, text+"\n")
}

func (c *fakeCgroup) setStat(s fakeStat) {
	var b strings.Builder
	if c.version == cgroupV2 {
		fmt.Fprintf(&b, "anon %d\nfile %d\nkernel 8388608\nkernel_stack 1048576\nsock 0\n", s.anon, s.file)
		if !s.noShmem {
			fmt.Fprintf(&b, "shmem %d\n", s.shmem)
		}
		fmt.Fprintf(&b, "file_mapped 1048576\nanon_thp 0\ninactive_anon 0\nactive_anon %d\ninactive_file %d\nactive_file %d\n",
			s.anon, s.inactiveFile, s.file-s.inactiveFile)
	} else {
		fmt.Fprintf(&b, "cache 4096\nrss 4096\nrss_huge 0\nshmem 4096\nmapped_file 0\ninactive_file 4096\nhierarchical_memory_limit %d\n", podLimit)
		fmt.Fprintf(&b, "total_cache %d\ntotal_rss %d\n", s.file, s.anon)
		if !s.noShmem {
			fmt.Fprintf(&b, "total_shmem %d\n", s.shmem)
		}
		fmt.Fprintf(&b, "total_inactive_anon 0\ntotal_active_anon %d\ntotal_inactive_file %d\ntotal_active_file %d\n",
			s.anon, s.inactiveFile, s.file-s.inactiveFile)
	}
	c.write("memory.stat", b.String())
}

type guestProcess struct {
	fakeProcess
	adj   int
	score int
}

func (p *fakePod) addGuest(gps ...guestProcess) {
	p.t.Helper()
	for _, gp := range gps {
		p.add(gp.fakeProcess)
		p.setOOMScore(gp.pid, gp.score)
		p.setScore(gp.pid, gp.adj)
		if gp.threads == 0 {
			p.writeWhole(filepath.Join(p.proc, strconv.Itoa(gp.pid), "status"), fmt.Sprintf(
				"Name:\t%s\nState:\tS (sleeping)\nTgid:\t%d\nPid:\t%d\nThreads:\t1\nSigQ:\t1/63451\nSigPnd:\t0000000000000000\nShdPnd:\t0000000000004000\nSigBlk:\t0000000000000100\n",
				gp.name, gp.pid, gp.pid))
		}
	}
}

func (p *fakePod) setScore(pid, adj int) {
	p.t.Helper()
	p.writeWhole(filepath.Join(p.proc, strconv.Itoa(pid), "oom_score_adj"), fmt.Sprintf("%d\n", adj))
}

func (p *fakePod) setOOMScore(pid, score int) {
	p.t.Helper()
	p.writeWhole(filepath.Join(p.proc, strconv.Itoa(pid), "oom_score"), fmt.Sprintf("%d\n", score))
}

func (p *fakePod) setSelfScore(adj int) {
	p.t.Helper()
	if err := os.MkdirAll(filepath.Join(p.proc, "self"), 0o755); err != nil {
		p.t.Fatal(err)
	}
	p.writeWhole(filepath.Join(p.proc, "self", "oom_score_adj"), fmt.Sprintf("%d\n", adj))
}

func (p *fakePod) score(pid int) int {
	p.t.Helper()
	data, err := os.ReadFile(filepath.Join(p.proc, strconv.Itoa(pid), "oom_score_adj"))
	if err != nil {
		p.t.Fatal(err)
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		p.t.Fatal(err)
	}
	return n
}

const (
	guestInit = 100 + iota
	guestShim
	guestAgent
	guestBroker
	guestMux
	guestGopls
	guestEval
	guestBash
	guestOutsider
	guestTestDB
)

func guestTree(pod *fakePod, start int) map[int]Class {
	const omp = "/opt/omp/bin/omp"
	const legion = "/usr/local/bin/legion"
	at := func(pid, ppid int, exe string, args []string, score int, resident uint64) guestProcess {
		return guestProcess{fakeProcess: fakeProcess{pid: pid, ppid: ppid, exe: exe, args: args, resident: resident}, adj: start, score: score}
	}
	pod.addGuest(
		at(guestInit, 1, legion, []string{"legion", "launcher", "role-init", "--role", "tester"}, 2, 8*mib),
		at(guestShim, guestInit, legion, []string{"legion", "worker-shim"}, 3, 30*mib),
		at(guestAgent, guestShim, omp, []string{omp, "--mode", "rpc"}, 260, 2*gib),
		at(guestBroker, guestAgent, omp, []string{omp, "__omp_worker_daemon_broker"}, 40, 200*mib),
		at(guestMux, guestBroker, omp, []string{omp, "__omp_worker_lsp_mux"}, 10, 60*mib),
		at(guestGopls, guestMux, "/usr/local/bin/gopls", []string{"/usr/local/bin/gopls", "serve"}, 1150, 600*mib),
		at(guestEval, guestBroker, omp, []string{omp, "__omp_worker_js_eval_process"}, 1050, 100*mib),
		at(guestBash, guestAgent, "/usr/bin/bash", []string{"bash", "-c", "make"}, 1001, 4*mib),
		at(guestOutsider, 1, "/usr/bin/bash", []string{"bash"}, 5, 4*mib),
		at(guestTestDB, 1, "/usr/lib/postgresql/17/bin/postgres", []string{"postgres", "-D", "/roles/test-pg/data"}, 90, 300*mib),
	)
	tester := func(protected bool) Class { return Class{Role: "tester", Protected: protected} }
	session := Class{Role: "tester", Protected: true, Session: true}
	return map[int]Class{
		guestInit: session, guestShim: session, guestAgent: session, guestBroker: tester(true), guestMux: tester(true),
		guestGopls: tester(false), guestEval: tester(false), guestBash: tester(false),
		guestTestDB: {Protected: true},
	}
}

func command(pid int, start uint64, name string, score int, resident uint64) guestProcess {
	return guestProcess{fakeProcess: fakeProcess{pid: pid, ppid: guestBash, start: start, args: []string{name}, resident: resident}, score: score}
}

func showKill(pod *fakePod, pid int, name string, zombie bool) {
	pod.t.Helper()
	pod.writeWhole(filepath.Join(pod.proc, strconv.Itoa(pid), "status"), killedStatus(pid, name, zombie))
}

func killedStatus(pid int, name string, zombie bool) string {
	state, thread := "R (running)", "0000000000000100"
	if zombie {
		state, thread = "Z (zombie)", "0000000000000000"
	}
	return fmt.Sprintf("Name:\t%s\nState:\t%s\nTgid:\t%d\nPid:\t%d\nThreads:\t1\nSigQ:\t1/63451\nSigPnd:\t%s\nShdPnd:\t0000000000000100\n",
		name, state, pid, pid, thread)
}

func unnamedLine(count, total, anon, usage, shmem uint64) string {
	return fmt.Sprintf("launcher: guest memory: killed unnamed count=%d oom_kill=%d reading=%d counter=%d shmem=%d limit=%d",
		count, total, anon, usage, shmem, podLimit)
}

type guestHarness struct {
	t       *testing.T
	clock   *fakeClock
	log     *lineLog
	g       *Guest
	mu      sync.Mutex
	kills   []Kill
	pending fakeWait
	cancel  context.CancelFunc
	done    chan struct{}
	stopped sync.Once
}

func newGuestHarness(t *testing.T, proc, cgroupDir string, classes map[int]Class) *guestHarness {
	t.Helper()
	h := &guestHarness{t: t, clock: newFakeClock(), log: &lineLog{}}
	h.g = NewGuest(GuestConfig{
		Proc: proc, Cgroup: cgroupDir, Logf: h.log.logf, Clock: h.clock,
		Classify: func(*Table) map[int]Class { return classes },
		Sink: func(k Kill) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.kills = append(h.kills, k)
		},
	})
	h.g.watchModified = neverModified
	return h
}

func neverModified(string) (*fileWatch, error) {
	return &fileWatch{modified: make(chan struct{}), stop: func() {}}, nil
}

func (h *guestHarness) awaitKills(n int) []Kill {
	h.t.Helper()
	if !testwait.Holds(testwait.Bounded(h.t, 5*time.Second, time.Second), time.Millisecond, func() bool { return len(h.reported()) >= n }) {
		h.t.Fatalf("the sink took %+v in 5 seconds, want %d kills; the log:\n%s", h.reported(), n, h.logged())
	}
	return h.reported()
}

func (h *guestHarness) start() {
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel, h.done = cancel, make(chan struct{})
	go func() {
		defer close(h.done)
		h.g.Run(ctx)
	}()
	h.t.Cleanup(h.stop)
}

func (h *guestHarness) run() *guestHarness {
	h.start()
	h.pending = h.nextWait()
	return h
}

func (h *guestHarness) nextWait() fakeWait {
	h.t.Helper()
	select {
	case w := <-h.clock.waits:
		return w
	case <-h.done:
		h.t.Fatalf("Run returned before ctx ended; the log:\n%s", strings.Join(h.log.all(), "\n"))
	case <-time.After(testwait.Remaining(h.t)):
		h.t.Fatalf("the watch never waited for its next scan; the log:\n%s", strings.Join(h.log.all(), "\n"))
	}
	return fakeWait{}
}

func (h *guestHarness) tick() { h.tickAfter(0) }

func (h *guestHarness) tickAfter(extra time.Duration) {
	h.t.Helper()
	w := h.pending
	w.fire <- h.clock.advance(w.d + extra)
	h.pending = h.nextWait()
}

func (h *guestHarness) tickReadingStatus(pod *fakePod, pid int, status string, between func()) {
	h.t.Helper()
	path := filepath.Join(pod.proc, strconv.Itoa(pid), "status")
	open := pod.namedPipe(path, nil)
	w := h.pending
	w.fire <- h.clock.advance(w.d)
	var o openedPipe
	select {
	case o = <-open:
	case <-time.After(testwait.Remaining(h.t)):
		h.t.Fatalf("no evidence pass read pid %d's status; the log:\n%s", pid, h.logged())
	}
	if o.err != nil {
		h.t.Fatal(o.err)
	}
	h.t.Cleanup(func() { _ = o.writer.Close() })
	between()
	pod.writeWhole(path, status)
	_, err := o.writer.WriteString(status)
	if err := errors.Join(err, o.writer.Close()); err != nil {
		h.t.Fatal(err)
	}
	h.pending = h.nextWait()
}

func (h *guestHarness) stop() {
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

func (h *guestHarness) reported() []Kill {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.kills)
}

func (h *guestHarness) lines(what string) []string {
	var out []string
	for _, line := range h.log.all() {
		if strings.HasPrefix(line, guestPrefix+what) {
			out = append(out, line)
		}
	}
	return out
}

func (h *guestHarness) logged() string { return strings.Join(h.log.all(), "\n") }

func TestGuestRaisesARolesCommandsAndKeepsItsOwnProcessesAtTheStartingScore(t *testing.T) {
	const start = 300
	pod := newFakePod(t)
	pod.setSelfScore(start)
	classes := guestTree(pod, start)
	pod.setScore(guestAgent, raisedScore)
	pod.setScore(guestTestDB, raisedScore)
	pod.setScore(guestOutsider, 0)
	h := newGuestHarness(t, pod.proc, newFakeCgroup(t, cgroupV2).dir, classes).run()
	for _, tc := range []struct {
		pid, want int
		what      string
	}{
		{guestBash, raisedScore, "a shell command, the agent's child"},
		{guestGopls, raisedScore, "gopls under the multiplexer the broker helper started"},
		{guestEval, raisedScore, "the eval kernel"},
		{guestInit, start, "the role-init"},
		{guestShim, start, "the shim"},
		{guestAgent, start, "the agent, which had raised its own score"},
		{guestBroker, start, "the broker helper"},
		{guestMux, start, "the multiplexer helper"},
		{guestTestDB, start, "a protected process of no role that read raised"},
		{guestOutsider, 0, "a process of no role the classifier does not protect"},
	} {
		if got := pod.score(tc.pid); got != tc.want {
			t.Errorf("%s (pid %d) reads oom_score_adj %d after one scan, want %d", tc.what, tc.pid, got, tc.want)
		}
	}
	h.tick()
	h.tick()
	h.tickAfter(time.Hour)
	hours := h.lines("hour ")
	if len(hours) != 1 || !strings.HasSuffix(hours[0], " raised=5 unraised=0") {
		t.Fatalf("the hourly lines are %q, want one counting 5 score writes and no failed one; the log:\n%s", hours, h.logged())
	}
	if failed := h.lines("score failed"); len(failed) != 0 {
		t.Fatalf("the watch logged %q, want no failed score write", failed)
	}
}

func TestGuestTurnsOffOnAPanicInAScanAndRunsOnUntilItsContextEnds(t *testing.T) {
	const start = 300
	pod := newFakePod(t)
	pod.setSelfScore(start)
	classes := guestTree(pod, start)
	h := newGuestHarness(t, pod.proc, newFakeCgroup(t, cgroupV2).dir, classes)
	var panicking atomic.Bool
	h.g.classify = func(*Table) map[int]Class {
		if panicking.Load() {
			panic("a test's classifier panics")
		}
		return classes
	}
	h.run()
	panicking.Store(true)
	w := h.pending
	w.fire <- h.clock.advance(w.d)
	if !testwait.Holds(testwait.Bounded(t, time.Minute, time.Second), time.Millisecond, func() bool { return len(h.lines("off ")) > 0 }) {
		t.Fatalf("the watch wrote no off line after its classifier panicked; the log:\n%s", h.logged())
	}
	want := "launcher: guest memory: off reason=panic: a test's classifier panics at "
	if off := h.lines("off "); len(off) != 1 || !strings.HasPrefix(off[0], want) || !strings.Contains(off[0], "guest_test.go:") {
		t.Fatalf("the watch's off lines are %q, want one starting %q that names this test's file", off, want)
	}
	h.stop()
	if len(h.clock.waits) != 0 {
		t.Fatalf("the watch waited for another scan after its classifier panicked")
	}
}

func TestGuestStopsItsWakeAtOnceOnAPanicInItsFirstScan(t *testing.T) {
	const start = 300
	pod := newFakePod(t)
	pod.setSelfScore(start)
	classes := guestTree(pod, start)
	h := newGuestHarness(t, pod.proc, newFakeCgroup(t, cgroupV2).dir, classes)
	h.g.classify = func(*Table) map[int]Class { panic("a test's classifier panics") }
	var stops atomic.Int32
	h.g.watchModified = func(string) (*fileWatch, error) {
		return &fileWatch{modified: make(chan struct{}), stop: func() { stops.Add(1) }}, nil
	}
	h.start()
	if !testwait.Holds(testwait.Bounded(t, time.Minute, time.Second), time.Millisecond, func() bool { return len(h.lines("off ")) > 0 }) {
		t.Fatalf("the watch wrote no off line after its first scan panicked; the log:\n%s", h.logged())
	}
	want := "launcher: guest memory: off reason=panic: a test's classifier panics at "
	if off := h.lines("off "); len(off) != 1 || !strings.HasPrefix(off[0], want) {
		t.Fatalf("the watch's off lines are %q, want one starting %q", off, want)
	}
	if off := h.lines("wake off"); len(off) != 0 {
		t.Fatalf("the watch logged %q, want its wake started before its first scan", off)
	}
	if !testwait.Holds(testwait.Bounded(t, 5*time.Second, time.Second), time.Millisecond, func() bool { return stops.Load() > 0 }) {
		t.Fatalf("the watch's wake still ran 5 seconds after its first scan panicked, want it stopped at once; the log:\n%s", h.logged())
	}
	h.stop()
	if n := stops.Load(); n != 1 {
		t.Fatalf("the watch stopped its wake %d times, want once", n)
	}
	if len(h.clock.waits) != 0 {
		t.Fatalf("the watch waited for a scan after its first scan panicked")
	}
}

func TestGuestNamesTheProcessTheKernelKilledAndTellsItsRole(t *testing.T) {
	const load = 800
	for _, version := range []string{cgroupV1, cgroupV2} {
		t.Run(version, func(t *testing.T) {
			pod := newFakePod(t)
			pod.setSelfScore(0)
			classes := guestTree(pod, 0)
			pod.addGuest(command(load, 8000, "python3", 1400, 1500*mib))
			classes[load] = Class{Role: "tester"}
			cgroup := newFakeCgroup(t, version)
			h := newGuestHarness(t, pod.proc, cgroup.dir, classes).run()

			cgroup.setUsage(3900 * mib)
			cgroup.setStat(fakeStat{anon: 3500 * mib, file: 400 * mib, inactiveFile: 120 * mib, shmem: 32 * mib})
			reaped(pod, load, 8000, "python3")
			cgroup.setKills(1)
			h.tick()
			at := h.clock.Now()

			want := fmt.Sprintf(`launcher: memory guard: ended pid=%d role=tester size=%d reading=%d counter=%d shmem=%d limit=%d rule=kernel sizes=kernel less_parent=0 new_read=- warm_up=- first=- executable="python3"`,
				load, 1500*mib, 3500*mib, 3900*mib, 32*mib, podLimit)
			if got := h.log.with("ended "); !slices.Equal(got, []string{want}) {
				t.Fatalf("the kill lines are %q, want %q; the log:\n%s", got, want, h.logged())
			}
			wantKill := Kill{
				LauncherMemoryKill: shimwire.LauncherMemoryKill{
					Guard: h.g.ID(), Sequence: 1, PID: load, Executable: "python3", SizeBytes: 1500 * mib,
					ReadingBytes: 3500 * mib, CounterBytes: 3900 * mib, LimitBytes: podLimit, At: at, Cause: shimwire.MemoryKillCauseKernel,
				},
				Role: "tester", Rule: "kernel", Sizes: "kernel",
			}
			kills := h.reported()
			if len(kills) != 1 || kills[0] != wantKill {
				t.Fatalf("the sink took %+v, want the one kill %+v", kills, wantKill)
			}
			if err := kills[0].Validate(); err != nil {
				t.Fatal(err)
			}
			if unnamed := h.lines("killed unnamed"); len(unnamed) != 0 {
				t.Fatalf("the watch logged %q, want no unnamed kill", unnamed)
			}
		})
	}
}

func TestGuestNamesEachProcessThatShowsTheKillInPidOrderAndNoneThatExitedByItself(t *testing.T) {
	const cc1, ld, as = 810, 811, 812
	pod := newFakePod(t)
	pod.setSelfScore(0)
	classes := guestTree(pod, 0)
	pod.addGuest(
		command(cc1, 8100, "cc1", 1200, 300*mib),
		command(ld, 8110, "ld", 1200, 900*mib),
		command(as, 8120, "as", 1500, 2*gib),
	)
	for _, pid := range []int{cc1, ld, as} {
		classes[pid] = Class{Role: "tester"}
	}
	cgroup := newFakeCgroup(t, cgroupV2)
	h := newGuestHarness(t, pod.proc, cgroup.dir, classes).run()

	reaped(pod, ld, 8110, "ld")
	reaped(pod, cc1, 8100, "cc1")
	pod.remove(as)
	cgroup.setKills(2)
	h.tick()
	kills := h.reported()
	if len(kills) != 2 || kills[0].PID != cc1 || kills[0].Sequence != 1 || kills[0].SizeBytes != 300*mib ||
		kills[1].PID != ld || kills[1].Sequence != 2 || kills[1].SizeBytes != 900*mib {
		t.Fatalf("the sink took %+v, want cc1 (%d) then ld (%d), each at its size before the rise; the log:\n%s", kills, cc1, ld, h.logged())
	}
	ended := h.log.with("ended ")
	if len(ended) != 2 || !strings.HasSuffix(ended[0], `executable="cc1"`) || !strings.HasSuffix(ended[1], `executable="ld"`) {
		t.Fatalf("the kill lines are %q, want cc1's then ld's", ended)
	}
	if unnamed := h.lines("killed unnamed"); len(unnamed) != 0 {
		t.Fatalf("the watch logged %q, want no unnamed kill", unnamed)
	}
}

func TestGuestNamesNoProcessByTheStatusOfAProcessThatTookItsPid(t *testing.T) {
	const load = 820
	pod := newFakePod(t)
	pod.setSelfScore(0)
	classes := guestTree(pod, 0)
	pod.addGuest(command(load, 8200, "python3", 1400, 1500*mib))
	classes[load] = Class{Role: "tester"}
	cgroup := newFakeCgroup(t, cgroupV2)
	h := newGuestHarness(t, pod.proc, cgroup.dir, classes).run()

	pod.remove(load)
	pod.addGuest(command(load, 9100, "sleep", 1001, mib))
	showKill(pod, load, "sleep", false)
	cgroup.setKills(1)
	h.tick()
	if ended, kills := h.log.with("ended "), h.reported(); len(ended) != 0 || len(kills) != 0 {
		t.Fatalf("the watch wrote %q and reported %+v, want neither: the status under pid %d is the sleep's; the log:\n%s", ended, kills, load, h.logged())
	}
	pod.remove(load)
	h.tickAfter(guestKillWait)
	if got, want := h.lines("killed unnamed"), unnamedLine(1, 1, 700*mib, gib, 16*mib); !slices.Equal(got, []string{want}) {
		t.Fatalf("the unnamed lines are %q, want %q alone; the log:\n%s", got, want, h.logged())
	}
	if ended, kills := h.log.with("ended "), h.reported(); len(ended) != 0 || len(kills) != 0 {
		t.Fatalf("the watch wrote %q and reported %+v, want neither", ended, kills)
	}
}

func TestGuestWritesOneUnnamedLineWithTheRisesMemoryWhenNoProcessShowsTheKill(t *testing.T) {
	const load = 825
	pod := newFakePod(t)
	pod.setSelfScore(0)
	classes := guestTree(pod, 0)
	pod.addGuest(command(load, 8250, "python3", 1400, 1500*mib))
	classes[load] = Class{Role: "tester"}
	cgroup := newFakeCgroup(t, cgroupV2)
	h := newGuestHarness(t, pod.proc, cgroup.dir, classes).run()

	cgroup.setUsage(3900 * mib)
	cgroup.setStat(fakeStat{anon: 3500 * mib, file: 400 * mib, inactiveFile: 120 * mib, shmem: 32 * mib})
	pod.remove(load)
	cgroup.setKills(1)
	h.tick()
	if unnamed := h.lines("killed unnamed"); len(unnamed) != 0 {
		t.Fatalf("the watch logged %q at the rise, want it to read for the kill until the wait ends", unnamed)
	}
	cgroup.setUsage(gib)
	cgroup.setStat(fakeStat{anon: 700 * mib, file: 300 * mib, inactiveFile: 100 * mib, shmem: 16 * mib})
	h.tickAfter(guestKillWait)
	h.tick()
	if got, want := h.lines("killed unnamed"), unnamedLine(1, 1, 3500*mib, 3900*mib, 32*mib); !slices.Equal(got, []string{want}) {
		t.Fatalf("the unnamed lines are %q, want %q alone; the log:\n%s", got, want, h.logged())
	}
	if ended, kills := h.log.with("ended "), h.reported(); len(ended) != 0 || len(kills) != 0 {
		t.Fatalf("the watch wrote %q and reported %+v, want neither", ended, kills)
	}
}

func TestGuestNamesNoRunningProcessWithoutTheKillThoughItIsTheOnlyCandidate(t *testing.T) {
	const load = 826
	pod := newFakePod(t)
	pod.setSelfScore(0)
	pod.addGuest(command(load, 8260, "python3", 1400, 1500*mib))
	classes := map[int]Class{load: {Role: "tester"}}
	cgroup := newFakeCgroup(t, cgroupV2)
	cgroup.setUsage(3900 * mib)
	cgroup.setStat(fakeStat{anon: 3500 * mib, file: 400 * mib, inactiveFile: 120 * mib, shmem: 32 * mib})
	h := newGuestHarness(t, pod.proc, cgroup.dir, classes).run()

	cgroup.setKills(1)
	h.tick()
	h.tickAfter(guestKillWait)
	h.tick()
	if ended, kills := h.log.with("ended "), h.reported(); len(ended) != 0 || len(kills) != 0 {
		t.Fatalf("the watch wrote %q and reported %+v, want neither for a command that runs on; the log:\n%s", ended, kills, h.logged())
	}
	if got, want := h.lines("killed unnamed"), unnamedLine(1, 1, 3500*mib, 3900*mib, 32*mib); !slices.Equal(got, []string{want}) {
		t.Fatalf("the unnamed lines are %q, want %q alone; the log:\n%s", got, want, h.logged())
	}
}

func TestGuestNamesNoneOfMoreProcessesShowingTheKillThanKillsPending(t *testing.T) {
	const cc1, ld = 815, 816
	pod := newFakePod(t)
	pod.setSelfScore(0)
	classes := guestTree(pod, 0)
	pod.addGuest(command(cc1, 8150, "cc1", 1300, 300*mib), command(ld, 8160, "ld", 1200, 900*mib))
	classes[cc1], classes[ld] = Class{Role: "tester"}, Class{Role: "tester"}
	cgroup := newFakeCgroup(t, cgroupV2)
	h := newGuestHarness(t, pod.proc, cgroup.dir, classes).run()

	reaped(pod, cc1, 8150, "cc1")
	reaped(pod, ld, 8160, "ld")
	cgroup.setKills(1)
	h.tick()
	h.tick()
	h.tickAfter(guestKillWait)
	if got, want := h.lines("killed unnamed"), unnamedLine(1, 1, 700*mib, gib, 16*mib); !slices.Equal(got, []string{want}) {
		t.Fatalf("the unnamed lines are %q, want %q alone; the log:\n%s", got, want, h.logged())
	}
	if ended, kills := h.log.with("ended "), h.reported(); len(ended) != 0 || len(kills) != 0 {
		t.Fatalf("the watch wrote %q and reported %+v, want neither: two processes showed one kill; the log:\n%s", ended, kills, h.logged())
	}
}

func TestGuestCountsWhatAPassSetAsideAgainstAnotherSendersSIGKILLInTheWait(t *testing.T) {
	const cc1, ld, sleep = 817, 819, 820
	pod := newFakePod(t)
	pod.setSelfScore(0)
	classes := guestTree(pod, 0)
	pod.addGuest(command(cc1, 8170, "cc1", 1300, 300*mib), command(ld, 8190, "ld", 1200, 900*mib),
		command(sleep, 8200, "sleep", 1000, 4*mib))
	classes[cc1], classes[ld], classes[sleep] = Class{Role: "tester"}, Class{Role: "tester"}, Class{Role: "tester"}
	cgroup := newFakeCgroup(t, cgroupV2)
	h := newGuestHarness(t, pod.proc, cgroup.dir, classes).run()

	reaped(pod, cc1, 8170, "cc1")
	reaped(pod, ld, 8190, "ld")
	cgroup.setKills(1)
	h.tick()
	showKill(pod, sleep, "sleep", false)
	h.tick()
	if ended, kills := h.log.with("ended "), h.reported(); len(ended) != 0 || len(kills) != 0 {
		t.Fatalf("the watch wrote %q and reported %+v, want neither: sleep (%d) showed another sender's SIGKILL beside two set-aside processes; the log:\n%s",
			ended, kills, sleep, h.logged())
	}
	h.tickAfter(guestKillWait)
	if got, want := h.lines("killed unnamed"), unnamedLine(1, 1, 700*mib, gib, 16*mib); !slices.Equal(got, []string{want}) {
		t.Fatalf("the unnamed lines are %q, want %q alone; the log:\n%s", got, want, h.logged())
	}
	if ended, kills := h.log.with("ended "), h.reported(); len(ended) != 0 || len(kills) != 0 {
		t.Fatalf("the watch wrote %q and reported %+v after the wait, want neither; the log:\n%s", ended, kills, h.logged())
	}
}

func TestGuestNamesAKilledProcessOnceThoughItStillShowsTheKillAtTheNextRise(t *testing.T) {
	const python = 818
	pod := newFakePod(t)
	pod.setSelfScore(0)
	classes := guestTree(pod, 0)
	pod.addGuest(command(python, 8180, "python3", 1400, 1500*mib))
	classes[python] = Class{Role: "tester"}
	cgroup := newFakeCgroup(t, cgroupV2)
	h := newGuestHarness(t, pod.proc, cgroup.dir, classes).run()

	reaped(pod, python, 8180, "python3")
	cgroup.setKills(1)
	h.tick()
	if kills := h.reported(); len(kills) != 1 || kills[0].PID != python || kills[0].Sequence != 1 {
		t.Fatalf("the sink took %+v, want the one kill of python3 (%d); the log:\n%s", kills, python, h.logged())
	}
	h.tickAfter(guestKillWait)

	cgroup.setUsage(3900 * mib)
	cgroup.setStat(fakeStat{anon: 3500 * mib, file: 400 * mib, inactiveFile: 120 * mib, shmem: 32 * mib})
	cgroup.setKills(2)
	h.tick()
	h.tickAfter(guestKillWait)
	if kills := h.reported(); len(kills) != 1 {
		t.Fatalf("the sink took %+v, want python3's one kill alone; the log:\n%s", kills, h.logged())
	}
	if ended := h.log.with("ended "); len(ended) != 1 {
		t.Fatalf("the kill lines are %q, want python3's alone", ended)
	}
	if got, want := h.lines("killed unnamed"), unnamedLine(1, 2, 3500*mib, 3900*mib, 32*mib); !slices.Equal(got, []string{want}) {
		t.Fatalf("the unnamed lines are %q, want %q alone; the log:\n%s", got, want, h.logged())
	}
}

func TestGuestNamesAZombieThatShowsTheKillThoughTheScanLeavesItOut(t *testing.T) {
	const load = 830
	pod := newFakePod(t)
	pod.setSelfScore(0)
	classes := guestTree(pod, 0)
	killed := command(load, 8300, "python3", 1400, 1500*mib)
	pod.addGuest(killed)
	classes[load] = Class{Role: "tester"}
	cgroup := newFakeCgroup(t, cgroupV2)
	h := newGuestHarness(t, pod.proc, cgroup.dir, classes).run()

	killed.zombie, killed.resident = true, 0
	pod.add(killed.fakeProcess)
	showKill(pod, load, "python3", true)
	if table, err := Scan(pod.proc); err != nil || table.byPID[load] != nil {
		t.Fatalf("the scan reads the zombie %d (%v), want it left out", load, err)
	}
	cgroup.setKills(1)
	h.tick()
	if kills := h.reported(); len(kills) != 1 || kills[0].PID != load || kills[0].Role != "tester" ||
		kills[0].Cause != shimwire.MemoryKillCauseKernel || kills[0].SizeBytes != 1500*mib {
		t.Fatalf("the sink took %+v, want the zombie %d of the tester's at its %d bytes before the kill; the log:\n%s", kills, load, 1500*mib, h.logged())
	}
}

func TestGuestReadsTheKillInTheThreadGroupsPendingMaskAlone(t *testing.T) {
	const head = "Name:\tpython3\nState:\tR (running)\nTgid:\t850\nPid:\t850\nPPid:\t108\nThreads:\t1\nSigQ:\t1/63451\n"
	const tail = "SigBlk:\t0000000000000000\nSigIgn:\t0000000001001000\nSigCgt:\t0000000180000002\n"
	for _, tc := range []struct {
		name, status string
		want         bool
	}{
		{"SIGKILL pending for the thread group alone, as a zombie's", head + "SigPnd:\t0000000000000000\nShdPnd:\t0000000000000100\n" + tail, true},
		{"SIGKILL pending for the thread group and the thread, as a group's SIGKILL leaves a running process",
			head + "SigPnd:\t0000000000000100\nShdPnd:\t0000000000000100\n" + tail, true},
		{"SIGKILL pending for the thread alone, as a fatal SIGTERM leaves it", head + "SigPnd:\t0000000000000100\nShdPnd:\t0000000000004000\n" + tail, false},
		{"SIGKILL pending for the thread alone, nothing for the group", head + "SigPnd:\t0000000000000100\nShdPnd:\t0000000000000000\n" + tail, false},
		{"SIGKILL among other signals pending", head + "SigPnd:\t0000000000000000\nShdPnd:\t0000000000004102\n" + tail, true},
		{"SIGTERM and SIGINT pending, not SIGKILL", head + "SigPnd:\t0000000000004002\nShdPnd:\t0000000000004000\n" + tail, false},
		{"SIGKILL's bit in the masks of signals blocked, ignored and caught alone",
			head + "SigPnd:\t0000000000000000\nShdPnd:\t0000000000000000\nSigBlk:\t0000000000000100\nSigIgn:\t0000000000000100\nSigCgt:\t0000000000000100\n", false},
		{"pending masks that do not parse", head + "SigPnd:\t00000000000001zz\nShdPnd:\t-\n" + tail, false},
		{"no pending mask", head + tail, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := sigkillPending([]byte(tc.status)); got != tc.want {
				t.Fatalf("sigkillPending of\n%sis %v, want %v", tc.status, got, tc.want)
			}
		})
	}
}

func TestGuestHandsTheSinkAKillOfAProcessOfNoRoleWithAnEmptyRole(t *testing.T) {
	const outside, load = 840, 841
	pod := newFakePod(t)
	pod.setSelfScore(0)
	classes := guestTree(pod, 0)
	pod.addGuest(
		guestProcess{fakeProcess: fakeProcess{pid: outside, ppid: guestOutsider, args: []string{"python3", "big.py"}, resident: 700 * mib}, score: 1500},
		command(load, 8410, "python3", 1400, 1500*mib),
	)
	classes[load] = Class{Role: "tester"}
	cgroup := newFakeCgroup(t, cgroupV2)
	h := newGuestHarness(t, pod.proc, cgroup.dir, classes).run()

	showKill(pod, outside, "python3", false)
	cgroup.setKills(1)
	h.tick()
	if ended := h.log.with("ended "); len(ended) != 1 || !strings.HasPrefix(ended[0], fmt.Sprintf("launcher: memory guard: ended pid=%d role=none ", outside)) {
		t.Fatalf("the kill lines are %q, want the one of pid %d in role none; the log:\n%s", ended, outside, h.logged())
	}
	if kills := h.reported(); len(kills) != 1 || kills[0].PID != outside || kills[0].Role != "" || kills[0].Sequence != 1 ||
		kills[0].Cause != shimwire.MemoryKillCauseKernel || kills[0].SizeBytes != 700*mib {
		t.Fatalf("the sink took %+v, want the one kill of pid %d with no role, the first", kills, outside)
	}

	reaped(pod, load, 8410, "python3")
	cgroup.setKills(2)
	h.tick()
	if kills := h.reported(); len(kills) != 2 || kills[1].PID != load || kills[1].Sequence != 2 || kills[1].Role != "tester" {
		t.Fatalf("the sink took %+v, want the tester's %d as the second kill", kills, load)
	}
}

func TestGuestNamesAProcessThatShowsTheKillAfterTheRiseAtItsSizeBefore(t *testing.T) {
	const python, rg = 850, 851
	pod := newFakePod(t)
	pod.setSelfScore(0)
	classes := guestTree(pod, 0)
	pod.addGuest(command(python, 8500, "python3", 1400, 1500*mib), command(rg, 8510, "rg", 1340, 50*mib))
	classes[python], classes[rg] = Class{Role: "tester"}, Class{Role: "tester"}
	cgroup := newFakeCgroup(t, cgroupV2)
	h := newGuestHarness(t, pod.proc, cgroup.dir, classes).run()

	cgroup.setKills(1)
	h.tick()
	if ended, kills := h.log.with("ended "), h.reported(); len(ended) != 0 || len(kills) != 0 {
		t.Fatalf("the watch wrote %q and reported %+v before any process showed the kill, want neither; the log:\n%s", ended, kills, h.logged())
	}
	reaped(pod, python, 8500, "python3")
	pod.remove(rg)
	h.tick()
	kills := h.reported()
	if len(kills) != 1 || kills[0].PID != python || kills[0].Executable != "python3" || kills[0].SizeBytes != 1500*mib {
		t.Fatalf("the sink took %+v, want the one kill of python3 (%d) at its %d bytes before the kill; the log:\n%s", kills, python, 1500*mib, h.logged())
	}
	if ended := h.log.with("ended "); len(ended) != 1 || !strings.HasSuffix(ended[0], `executable="python3"`) {
		t.Fatalf("the kill lines are %q, want the one of python3", ended)
	}
	h.tickAfter(guestKillWait)
	if unnamed := h.lines("killed unnamed"); len(unnamed) != 0 {
		t.Fatalf("the watch logged %q, want no unnamed kill", unnamed)
	}
}

func TestGuestNamesAVictimAtItsSizeAtTheLastScanWhoseSnapshotCameBeforeThePassThatShowedItsKill(t *testing.T) {
	const cc1, python, node = 990, 991, 992
	pod := newFakePod(t)
	pod.setSelfScore(0)
	classes := guestTree(pod, 0)
	pod.addGuest(command(cc1, 9900, "cc1", 1400, 300*mib), command(python, 9910, "python3", 1300, 40*mib),
		command(node, 9920, "node", 1200, 100*mib))
	classes[cc1], classes[python], classes[node] = Class{Role: "tester"}, Class{Role: "tester"}, Class{Role: "tester"}
	cgroup := newFakeCgroup(t, cgroupV2)
	h := newGuestHarness(t, pod.proc, cgroup.dir, classes).run()

	pod.remove(cc1)
	cgroup.setKills(1)
	h.tick()
	for _, size := range []struct{ python, node uint64 }{{300, 260}, {600, 420}, {900, 580}, {1200, 740}, {1500, 900}} {
		grownPython := command(python, 9910, "python3", 1300+int(size.python/4), size.python*mib)
		grownNode := command(node, 9920, "node", 1200+int(size.node/4), size.node*mib)
		grownPython.adj, grownNode.adj = raisedScore, raisedScore
		pod.addGuest(grownPython, grownNode)
		h.tick()
	}
	reaped(pod, python, 9910, "python3")
	cgroup.setKills(2)
	h.tick()
	reaped(pod, node, 9920, "node")
	cgroup.setKills(3)
	h.tick()
	h.tickAfter(guestKillWait)
	kills := h.reported()
	if len(kills) != 2 || kills[0].PID != python || kills[0].Role != "tester" || kills[0].Sequence != 1 || kills[0].SizeBytes != 1500*mib ||
		kills[1].PID != node || kills[1].Role != "tester" || kills[1].Sequence != 2 || kills[1].SizeBytes != 900*mib {
		t.Fatalf("the sink took %+v, want python3 (%d) at %d bytes, then node (%d) at %d bytes, each at its size at the last scan whose snapshot came before the pass that showed its kill; the log:\n%s",
			kills, python, 1500*mib, node, 900*mib, h.logged())
	}
	ended := h.log.with("ended ")
	if len(ended) != 2 || !strings.Contains(ended[0], fmt.Sprintf("ended pid=%d role=tester size=%d ", python, 1500*mib)) ||
		!strings.Contains(ended[1], fmt.Sprintf("ended pid=%d role=tester size=%d ", node, 900*mib)) {
		t.Fatalf("the kill lines are %q, want python3's at %d bytes, then node's at %d; the log:\n%s", ended, 1500*mib, 900*mib, h.logged())
	}
	if got, want := h.lines("killed unnamed"), unnamedLine(1, 3, 700*mib, gib, 16*mib); !slices.Equal(got, []string{want}) {
		t.Fatalf("the unnamed lines are %q, want %q alone; the log:\n%s", got, want, h.logged())
	}
}

func TestGuestNamesNoProcessFirstReadAfterItsKill(t *testing.T) {
	const cc1 = 950
	pod := newFakePod(t)
	pod.setSelfScore(0)
	classes := guestTree(pod, 0)
	classes[cc1] = Class{Role: "tester"}
	cgroup := newFakeCgroup(t, cgroupV2)
	h := newGuestHarness(t, pod.proc, cgroup.dir, classes).run()

	pod.addGuest(command(cc1, 9500, "cc1", 0, 300*mib))
	showKill(pod, cc1, "cc1", false)
	cgroup.setKills(1)
	h.tick()
	h.tick()
	if ended, kills := h.log.with("ended "), h.reported(); len(ended) != 0 || len(kills) != 0 {
		t.Fatalf("the watch wrote %q and reported %+v, want neither: cc1 (%d) was first read after its kill, with %d of its %d bytes left; the log:\n%s",
			ended, kills, cc1, 300*mib, 1200*mib, h.logged())
	}
	h.tickAfter(guestKillWait)
	if ended, kills := h.log.with("ended "), h.reported(); len(ended) != 0 || len(kills) != 0 {
		t.Fatalf("the watch wrote %q and reported %+v after the wait, want neither; the log:\n%s", ended, kills, h.logged())
	}
	if got, want := h.lines("killed unnamed"), unnamedLine(1, 1, 700*mib, gib, 16*mib); !slices.Equal(got, []string{want}) {
		t.Fatalf("the unnamed lines are %q, want %q alone; the log:\n%s", got, want, h.logged())
	}
}

func TestGuestCountsAProcessFirstReadAfterItsKillAgainstAnotherSendersSIGKILLInTheWait(t *testing.T) {
	const cc1, sleep = 953, 954
	pod := newFakePod(t)
	pod.setSelfScore(0)
	classes := guestTree(pod, 0)
	pod.addGuest(command(sleep, 9540, "sleep", 1001, mib))
	classes[cc1], classes[sleep] = Class{Role: "tester"}, Class{Role: "tester"}
	cgroup := newFakeCgroup(t, cgroupV2)
	h := newGuestHarness(t, pod.proc, cgroup.dir, classes).run()

	pod.addGuest(command(cc1, 9530, "cc1", 0, 300*mib))
	showKill(pod, cc1, "cc1", false)
	cgroup.setKills(1)
	h.tick()
	showKill(pod, sleep, "sleep", false)
	h.tick()
	if ended, kills := h.log.with("ended "), h.reported(); len(ended) != 0 || len(kills) != 0 {
		t.Fatalf("the watch wrote %q and reported %+v, want neither: cc1 (%d), first read with SIGKILL pending, and sleep (%d) show one kill; the log:\n%s",
			ended, kills, cc1, sleep, h.logged())
	}
	h.tickAfter(guestKillWait)
	if ended, kills := h.log.with("ended "), h.reported(); len(ended) != 0 || len(kills) != 0 {
		t.Fatalf("the watch wrote %q and reported %+v after the wait, want neither; the log:\n%s", ended, kills, h.logged())
	}
	if got, want := h.lines("killed unnamed"), unnamedLine(1, 1, 700*mib, gib, 16*mib); !slices.Equal(got, []string{want}) {
		t.Fatalf("the unnamed lines are %q, want %q alone; the log:\n%s", got, want, h.logged())
	}
}

func TestGuestNamesALaterRisesVictimBesideAProcessFirstReadWithSIGKILLWhileNoKillWasPending(t *testing.T) {
	const cc1, python = 951, 952
	pod := newFakePod(t)
	pod.setSelfScore(0)
	classes := guestTree(pod, 0)
	pod.addGuest(command(python, 9520, "python3", 1300, 900*mib))
	classes[cc1], classes[python] = Class{Role: "tester"}, Class{Role: "tester"}
	cgroup := newFakeCgroup(t, cgroupV2)
	h := newGuestHarness(t, pod.proc, cgroup.dir, classes).run()

	cc1Process := command(cc1, 9510, "cc1", 0, 300*mib)
	pod.addGuest(cc1Process)
	showKill(pod, cc1, "cc1", false)
	h.tick()
	reaped(pod, python, 9520, "python3")
	cgroup.setKills(1)
	h.tick()
	kills := h.reported()
	if len(kills) != 1 || kills[0].PID != python || kills[0].Role != "tester" || kills[0].SizeBytes != 900*mib || kills[0].Sequence != 1 {
		t.Fatalf("the sink took %+v, want python3 (%d) alone, the tester's, at %d bytes: cc1 (%d), first read with SIGKILL pending while no kill was pending, counts for no burst; the log:\n%s",
			kills, python, 900*mib, cc1, h.logged())
	}
	h.tickAfter(guestKillWait)
	if unnamed := h.lines("killed unnamed"); len(unnamed) != 0 {
		t.Fatalf("the watch logged %q after the first wait, want no unnamed kill: python3 was named for it; the log:\n%s", unnamed, h.logged())
	}

	pod.remove(python)
	cc1Process.zombie, cc1Process.resident = true, 0
	pod.add(cc1Process.fakeProcess)
	showKill(pod, cc1, "cc1", true)
	cgroup.setKills(2)
	h.tick()
	h.tickAfter(guestKillWait)
	if ended, kills := h.log.with("ended "), h.reported(); len(ended) != 1 || len(kills) != 1 {
		t.Fatalf("the watch wrote %q and reported %+v, want python3's one kill alone: cc1 (%d) is never named; the log:\n%s", ended, kills, cc1, h.logged())
	}
	if got, want := h.lines("killed unnamed"), unnamedLine(1, 2, 700*mib, gib, 16*mib); !slices.Equal(got, []string{want}) {
		t.Fatalf("the unnamed lines after the second wait are %q, want %q alone; the log:\n%s", got, want, h.logged())
	}
}

func TestGuestNamesALaterBurstsVictimBesideAZombieAnEarlierPassSetAside(t *testing.T) {
	const cc1, ld, python = 958, 959, 960
	pod := newFakePod(t)
	pod.setSelfScore(0)
	classes := guestTree(pod, 0)
	ldProcess := command(ld, 9590, "ld", 1200, 900*mib)
	pod.addGuest(command(cc1, 9580, "cc1", 1300, 300*mib), ldProcess, command(python, 9600, "python3", 1100, 800*mib))
	classes[cc1], classes[ld], classes[python] = Class{Role: "tester"}, Class{Role: "tester"}, Class{Role: "tester"}
	cgroup := newFakeCgroup(t, cgroupV2)
	h := newGuestHarness(t, pod.proc, cgroup.dir, classes).run()

	reaped(pod, cc1, 9580, "cc1")
	reaped(pod, ld, 9590, "ld")
	cgroup.setKills(1)
	h.tick()
	pod.remove(cc1)
	ldProcess.zombie, ldProcess.resident = true, 0
	pod.add(ldProcess.fakeProcess)
	showKill(pod, ld, "ld", true)
	h.tick()
	h.tickAfter(guestKillWait)
	if ended, kills := h.log.with("ended "), h.reported(); len(ended) != 0 || len(kills) != 0 {
		t.Fatalf("the watch wrote %q and reported %+v in the first wait, want neither: cc1 and ld showed one kill; the log:\n%s", ended, kills, h.logged())
	}

	reaped(pod, python, 9600, "python3")
	cgroup.setKills(2)
	h.tick()
	kills := h.reported()
	if len(kills) != 1 || kills[0].PID != python || kills[0].Role != "tester" || kills[0].SizeBytes != 800*mib {
		t.Fatalf("the sink took %+v, want python3 (%d) alone, the tester's, at %d bytes: ld (%d), set aside in an earlier wait, counts for none of this one; the log:\n%s",
			kills, python, 800*mib, ld, h.logged())
	}
}

func TestGuestNamesALaterBurstsVictimBesideAZombieFirstReadWithSIGKILLPending(t *testing.T) {
	const cc1, python = 961, 962
	pod := newFakePod(t)
	pod.setSelfScore(0)
	classes := guestTree(pod, 0)
	pod.addGuest(command(python, 9620, "python3", 1100, 800*mib))
	classes[cc1], classes[python] = Class{Role: "tester"}, Class{Role: "tester"}
	cgroup := newFakeCgroup(t, cgroupV2)
	h := newGuestHarness(t, pod.proc, cgroup.dir, classes).run()

	cc1Process := command(cc1, 9610, "cc1", 0, 300*mib)
	pod.addGuest(cc1Process)
	showKill(pod, cc1, "cc1", false)
	cgroup.setKills(1)
	h.tick()
	cc1Process.zombie, cc1Process.resident = true, 0
	pod.add(cc1Process.fakeProcess)
	showKill(pod, cc1, "cc1", true)
	h.tick()
	h.tickAfter(guestKillWait)
	if ended, kills := h.log.with("ended "), h.reported(); len(ended) != 0 || len(kills) != 0 {
		t.Fatalf("the watch wrote %q and reported %+v in the first wait, want neither: cc1 was first read with SIGKILL pending; the log:\n%s", ended, kills, h.logged())
	}

	reaped(pod, python, 9620, "python3")
	cgroup.setKills(2)
	h.tick()
	kills := h.reported()
	if len(kills) != 1 || kills[0].PID != python || kills[0].Role != "tester" || kills[0].SizeBytes != 800*mib {
		t.Fatalf("the sink took %+v, want python3 (%d) alone, the tester's, at %d bytes: cc1 (%d), first read with SIGKILL pending in an earlier wait, counts for none of this one; the log:\n%s",
			kills, python, 800*mib, cc1, h.logged())
	}
}

func TestGuestNamesNoProcessThatStartedAfterTheRise(t *testing.T) {
	const killed, rg = 860, 861
	for _, tc := range []struct {
		name  string
		shows bool
	}{
		{"the killed process shows the kill after the late one exits", true},
		{"no process shows the kill", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			pod.setSelfScore(0)
			classes := guestTree(pod, 0)
			pod.addGuest(command(killed, 8600, "node", 1400, 2*gib))
			classes[killed], classes[rg] = Class{Role: "tester"}, Class{Role: "reviewer"}
			cgroup := newFakeCgroup(t, cgroupV2)
			h := newGuestHarness(t, pod.proc, cgroup.dir, classes).run()

			cgroup.setKills(1)
			h.tick()
			pod.addGuest(guestProcess{fakeProcess: fakeProcess{pid: rg, ppid: 1, start: 8610, args: []string{"rg"}, resident: 50 * mib}, score: 1500})
			h.tick()
			pod.remove(rg)
			if !tc.shows {
				pod.remove(killed)
				h.tickAfter(guestKillWait)
				if got, want := h.lines("killed unnamed"), unnamedLine(1, 1, 700*mib, gib, 16*mib); !slices.Equal(got, []string{want}) {
					t.Fatalf("the unnamed lines are %q, want %q alone; the log:\n%s", got, want, h.logged())
				}
				if ended, kills := h.log.with("ended "), h.reported(); len(ended) != 0 || len(kills) != 0 {
					t.Fatalf("the watch wrote %q and reported %+v, want neither: rg exited by itself; the log:\n%s", ended, kills, h.logged())
				}
				return
			}
			h.tick()
			if ended, kills := h.log.with("ended "), h.reported(); len(ended) != 0 || len(kills) != 0 {
				t.Fatalf("the watch wrote %q and reported %+v once rg exited, want neither while no process shows the kill; the log:\n%s", ended, kills, h.logged())
			}
			reaped(pod, killed, 8600, "node")
			h.tick()
			kills := h.reported()
			if len(kills) != 1 || kills[0].PID != killed || kills[0].Executable != "node" || kills[0].Role != "tester" ||
				kills[0].SizeBytes != 2*gib || kills[0].Cause != shimwire.MemoryKillCauseKernel || kills[0].Sequence != 1 {
				t.Fatalf("the sink took %+v, want the one kill of the tester's node (%d); the log:\n%s", kills, killed, h.logged())
			}
			ended := h.log.with("ended ")
			if len(ended) != 1 || !strings.HasPrefix(ended[0], fmt.Sprintf("launcher: memory guard: ended pid=%d role=tester ", killed)) ||
				!strings.HasSuffix(ended[0], `executable="node"`) {
				t.Fatalf("the kill lines are %q, want the one of node; the log:\n%s", ended, h.logged())
			}
			h.tickAfter(guestKillWait)
			if unnamed := h.lines("killed unnamed"); len(unnamed) != 0 {
				t.Fatalf("the watch logged %q, want no unnamed kill", unnamed)
			}
		})
	}
}

func TestGuestNamesNoProcessThatStartedAfterTheFirstOfTwoRises(t *testing.T) {
	const node, python, rg = 870, 871, 872
	pod := newFakePod(t)
	pod.setSelfScore(0)
	classes := guestTree(pod, 0)
	pod.addGuest(command(node, 8700, "node", 1400, 2*gib), command(python, 8710, "python3", 1340, 100*mib))
	classes[node], classes[python], classes[rg] = Class{Role: "tester"}, Class{Role: "tester"}, Class{Role: "reviewer"}
	cgroup := newFakeCgroup(t, cgroupV2)
	h := newGuestHarness(t, pod.proc, cgroup.dir, classes).run()

	reaped(pod, node, 8700, "node")
	cgroup.setKills(1)
	h.tick()
	pod.addGuest(guestProcess{fakeProcess: fakeProcess{pid: rg, ppid: 1, start: 8720, args: []string{"rg"}, resident: 200 * mib}, score: 1360})
	grown := command(python, 8710, "python3", 1700, 3*gib)
	grown.adj = raisedScore
	pod.addGuest(grown)
	h.tick()
	reaped(pod, python, 8710, "python3")
	cgroup.setKills(2)
	h.tick()
	pod.remove(node)
	pod.remove(rg)
	h.tick()
	for _, kill := range h.reported() {
		if kill.PID == rg {
			t.Fatalf("the sink took %+v: the watch named rg (%d), which started after the first rise and held less than python3 at the second, and told the reviewer; the log:\n%s",
				kill, rg, h.logged())
		}
	}
	pod.remove(python)
	h.tick()
	h.tickAfter(guestKillWait)
	kills := h.reported()
	if len(kills) != 2 || kills[0].PID != node || kills[0].Role != "tester" || kills[1].PID != python || kills[1].Role != "tester" {
		t.Fatalf("the sink took %+v, want node (%d) then python3 (%d), each the tester's; the log:\n%s", kills, node, python, h.logged())
	}
	if unnamed := h.lines("killed unnamed"); len(unnamed) != 0 {
		t.Fatalf("the watch logged %q, want no unnamed kill", unnamed)
	}
}

func TestGuestNamesNoProcessThatStartedAfterTheFirstOfThreeRises(t *testing.T) {
	const node, python, cc1, rg, mk = 880, 881, 882, 883, 884
	pod := newFakePod(t)
	pod.setSelfScore(0)
	classes := guestTree(pod, 0)
	pod.addGuest(command(node, 8800, "node", 1400, 2*gib), command(python, 8810, "python3", 1340, 100*mib), command(cc1, 8820, "cc1", 1330, 80*mib))
	classes[node], classes[python], classes[cc1] = Class{Role: "tester"}, Class{Role: "tester"}, Class{Role: "tester"}
	classes[rg], classes[mk] = Class{Role: "reviewer"}, Class{Role: "architect"}
	cgroup := newFakeCgroup(t, cgroupV2)
	h := newGuestHarness(t, pod.proc, cgroup.dir, classes).run()

	reaped(pod, node, 8800, "node")
	cgroup.setKills(1)
	h.tick()
	pod.addGuest(guestProcess{fakeProcess: fakeProcess{pid: rg, ppid: 1, start: 8830, args: []string{"rg"}, resident: 200 * mib}, score: 1360})
	grownPython := command(python, 8810, "python3", 1700, 3*gib)
	grownPython.adj = raisedScore
	pod.addGuest(grownPython)
	h.tick()
	reaped(pod, python, 8810, "python3")
	cgroup.setKills(2)
	h.tick()
	pod.addGuest(guestProcess{fakeProcess: fakeProcess{pid: mk, ppid: 1, start: 8840, args: []string{"make"}, resident: 150 * mib}, score: 1350})
	grownCC1 := command(cc1, 8820, "cc1", 1700, 3*gib)
	grownCC1.adj = raisedScore
	pod.addGuest(grownCC1)
	h.tick()
	reaped(pod, cc1, 8820, "cc1")
	cgroup.setKills(3)
	h.tick()
	pod.remove(node)
	pod.remove(rg)
	pod.remove(mk)
	h.tick()
	for _, kill := range h.reported() {
		if kill.PID == rg || kill.PID == mk {
			t.Fatalf("the sink took %+v: the watch named %s (%d), which started after the first rise and held less than the process the kernel killed at its own, and told the %s; the log:\n%s",
				kill, kill.Executable, kill.PID, kill.Role, h.logged())
		}
	}
	pod.remove(python)
	pod.remove(cc1)
	h.tick()
	h.tickAfter(guestKillWait)
	kills := h.reported()
	if len(kills) != 3 || kills[0].PID != node || kills[0].Role != "tester" || kills[1].PID != python || kills[1].Role != "tester" ||
		kills[2].PID != cc1 || kills[2].Role != "tester" {
		t.Fatalf("the sink took %+v, want node (%d), python3 (%d) then cc1 (%d), each the tester's; the log:\n%s", kills, node, python, cc1, h.logged())
	}
	if unnamed := h.lines("killed unnamed"); len(unnamed) != 0 {
		t.Fatalf("the watch logged %q, want no unnamed kill", unnamed)
	}
}

func reaped(pod *fakePod, pid int, start uint64, name string) {
	pod.t.Helper()
	process := command(pid, start, name, 0, 0)
	process.adj = raisedScore
	pod.addGuest(process)
	pod.writeWhole(filepath.Join(pod.proc, strconv.Itoa(pid), "status"), fmt.Sprintf(
		"Name:\t%s\nState:\tR (running)\nTgid:\t%d\nPid:\t%d\nPPid:\t%d\nThreads:\t1\nSigQ:\t1/63451\nSigPnd:\t0000000000000100\nShdPnd:\t0000000000000100\n",
		name, pid, pid, guestBash))
}

func TestGuestNamesNoProcessThatExitsByItselfWhileTheKilledOneIsReaped(t *testing.T) {
	const cargo, python = 910, 911
	pod := newFakePod(t)
	pod.setSelfScore(0)
	classes := guestTree(pod, 0)
	pod.addGuest(command(cargo, 9100, "cargo", 1380, 400*mib), command(python, 9110, "python3", 1340, 100*mib))
	classes[cargo], classes[python] = Class{Role: "reviewer"}, Class{Role: "tester"}
	cgroup := newFakeCgroup(t, cgroupV2)
	h := newGuestHarness(t, pod.proc, cgroup.dir, classes).run()

	reaped(pod, python, 9110, "python3")
	cgroup.setKills(1)
	h.tick()
	pod.remove(cargo)
	h.tick()
	for _, kill := range h.reported() {
		if kill.PID == cargo {
			t.Fatalf("the sink took %+v: the watch named cargo (%d), which exited by itself, and told the reviewer; the log:\n%s", kill, cargo, h.logged())
		}
	}
	pod.remove(python)
	h.tick()
	h.tickAfter(guestKillWait)
	kills := h.reported()
	if len(kills) != 1 || kills[0].PID != python || kills[0].Role != "tester" {
		t.Fatalf("the sink took %+v, want the one kill of python3 (%d), the tester's; the log:\n%s", kills, python, h.logged())
	}
	if unnamed := h.lines("killed unnamed"); len(unnamed) != 0 {
		t.Fatalf("the watch logged %q, want no unnamed kill", unnamed)
	}
}

func TestGuestNamesNoProcessThatExitsByItselfDuringABurst(t *testing.T) {
	const node, cargo, python = 900, 901, 902
	pod := newFakePod(t)
	pod.setSelfScore(0)
	classes := guestTree(pod, 0)
	pod.addGuest(command(node, 9000, "node", 1400, 2*gib), command(cargo, 9010, "cargo", 1380, 400*mib), command(python, 9020, "python3", 1340, 100*mib))
	classes[node], classes[cargo], classes[python] = Class{Role: "tester"}, Class{Role: "reviewer"}, Class{Role: "tester"}
	cgroup := newFakeCgroup(t, cgroupV2)
	h := newGuestHarness(t, pod.proc, cgroup.dir, classes).run()

	reaped(pod, node, 9000, "node")
	cgroup.setKills(1)
	h.tick()
	grown := command(python, 9020, "python3", 1700, 3*gib)
	grown.adj = raisedScore
	pod.addGuest(grown)
	h.tick()
	reaped(pod, python, 9020, "python3")
	cgroup.setKills(2)
	h.tick()
	pod.remove(node)
	pod.remove(cargo)
	h.tick()
	for _, kill := range h.reported() {
		if kill.PID == cargo {
			t.Fatalf("the sink took %+v: the watch named cargo (%d), which exited by itself, and told the reviewer; the log:\n%s", kill, cargo, h.logged())
		}
	}
	pod.remove(python)
	h.tick()
	h.tickAfter(guestKillWait)
	kills := h.reported()
	if len(kills) != 2 || kills[0].PID != node || kills[0].Role != "tester" || kills[1].PID != python || kills[1].Role != "tester" {
		t.Fatalf("the sink took %+v, want node (%d) then python3 (%d), each the tester's; the log:\n%s", kills, node, python, h.logged())
	}
	if unnamed := h.lines("killed unnamed"); len(unnamed) != 0 {
		t.Fatalf("the watch logged %q, want no unnamed kill", unnamed)
	}
}

func TestGuestReportsAKillOfARolesProtectedProcessWithTheProtectedCause(t *testing.T) {
	pod := newFakePod(t)
	pod.setSelfScore(0)
	classes := guestTree(pod, 0)
	cgroup := newFakeCgroup(t, cgroupV2)
	h := newGuestHarness(t, pod.proc, cgroup.dir, classes).run()

	cgroup.setUsage(3900 * mib)
	cgroup.setStat(fakeStat{anon: 3500 * mib, file: 400 * mib, inactiveFile: 120 * mib, shmem: 32 * mib})
	showKill(pod, guestAgent, "omp", false)
	cgroup.setKills(1)
	h.tick()
	at := h.clock.Now()

	want := fmt.Sprintf(`launcher: memory guard: ended pid=%d role=tester size=%d reading=%d counter=%d shmem=%d limit=%d rule=kernel sizes=kernel less_parent=0 new_read=- warm_up=- first=- executable="omp"`,
		guestAgent, 2*gib, 3500*mib, 3900*mib, 32*mib, podLimit)
	if got := h.log.with("ended "); !slices.Equal(got, []string{want}) {
		t.Fatalf("the kill lines are %q, want %q; the log:\n%s", got, want, h.logged())
	}
	wantKill := Kill{
		LauncherMemoryKill: shimwire.LauncherMemoryKill{
			Guard: h.g.ID(), Sequence: 1, PID: guestAgent, Executable: "omp", SizeBytes: 2 * gib,
			ReadingBytes: 3500 * mib, CounterBytes: 3900 * mib, LimitBytes: podLimit, At: at, Cause: shimwire.MemoryKillCauseKernelProtected,
		},
		Role: "tester", Rule: "kernel", Sizes: "kernel",
	}
	kills := h.reported()
	if len(kills) != 1 || kills[0] != wantKill {
		t.Fatalf("the sink took %+v, want the one kill %+v", kills, wantKill)
	}
	if err := kills[0].Validate(); err != nil {
		t.Fatal(err)
	}

	showKill(pod, guestTestDB, "postgres", false)
	cgroup.setKills(2)
	h.tick()
	ended := h.log.with("ended ")
	if len(ended) != 2 || !strings.HasPrefix(ended[1], fmt.Sprintf("launcher: memory guard: ended pid=%d role=none ", guestTestDB)) ||
		!strings.HasSuffix(ended[1], `executable="postgres"`) {
		t.Fatalf("the kill lines are %q, want the agent's, then the test database's in role none; the log:\n%s", ended, h.logged())
	}
	if kills := h.reported(); len(kills) != 2 || kills[1].PID != guestTestDB || kills[1].Role != "" || kills[1].Sequence != 2 ||
		kills[1].Cause != shimwire.MemoryKillCauseKernelProtected {
		t.Fatalf("the sink took %+v, want the test database's kill with no role as the second", kills)
	}
}

func TestGuestNamesNoProcessOfARoleWhoseSessionEndedDuringTheWait(t *testing.T) {
	const python, rg = 930, 931
	pod := newFakePod(t)
	pod.setSelfScore(0)
	classes := guestTree(pod, 0)
	pod.addGuest(command(python, 9300, "python3", 1400, 1500*mib), command(rg, 9310, "rg", 1340, 50*mib))
	classes[python], classes[rg] = Class{Role: "tester"}, Class{Role: "tester"}
	cgroup := newFakeCgroup(t, cgroupV2)
	h := newGuestHarness(t, pod.proc, cgroup.dir, classes).run()

	pod.remove(python)
	cgroup.setKills(1)
	h.tick()
	pod.remove(guestAgent)
	showKill(pod, rg, "rg", false)
	h.tick()
	h.tickAfter(guestKillWait)
	if ended, kills := h.log.with("ended "), h.reported(); len(ended) != 0 || len(kills) != 0 {
		t.Fatalf("the watch wrote %q and reported %+v, want neither: rg shows the SIGKILL of the tester's role-init; the log:\n%s", ended, kills, h.logged())
	}
	if got, want := h.lines("killed unnamed"), unnamedLine(1, 1, 700*mib, gib, 16*mib); !slices.Equal(got, []string{want}) {
		t.Fatalf("the unnamed lines are %q, want %q alone; the log:\n%s", got, want, h.logged())
	}
}

func TestGuestNamesAnotherRolesKillInABurstWhereARolesSessionEnded(t *testing.T) {
	const python, rg, cargo = 932, 933, 934
	pod := newFakePod(t)
	pod.setSelfScore(0)
	classes := guestTree(pod, 0)
	pod.addGuest(command(python, 9320, "python3", 1400, 1500*mib), command(rg, 9330, "rg", 1340, 50*mib),
		guestProcess{fakeProcess: fakeProcess{pid: cargo, ppid: 1, start: 9340, args: []string{"cargo"}, resident: 900 * mib}, score: 1380})
	classes[python], classes[rg], classes[cargo] = Class{Role: "tester"}, Class{Role: "tester"}, Class{Role: "reviewer"}
	cgroup := newFakeCgroup(t, cgroupV2)
	h := newGuestHarness(t, pod.proc, cgroup.dir, classes).run()

	pod.remove(python)
	cgroup.setKills(1)
	h.tick()
	pod.remove(guestAgent)
	showKill(pod, rg, "rg", false)
	h.tick()
	showKill(pod, cargo, "cargo", false)
	cgroup.setKills(2)
	h.tick()
	h.tickAfter(guestKillWait)
	kills := h.reported()
	if len(kills) != 1 || kills[0].PID != cargo || kills[0].Role != "reviewer" || kills[0].Sequence != 1 || kills[0].SizeBytes != 900*mib {
		t.Fatalf("the sink took %+v, want the one kill of the reviewer's cargo (%d); the log:\n%s", kills, cargo, h.logged())
	}
	if ended := h.log.with("ended "); len(ended) != 1 || !strings.HasSuffix(ended[0], `executable="cargo"`) {
		t.Fatalf("the kill lines are %q, want cargo's alone; the log:\n%s", ended, h.logged())
	}
	if got, want := h.lines("killed unnamed"), unnamedLine(1, 2, 700*mib, gib, 16*mib); !slices.Equal(got, []string{want}) {
		t.Fatalf("the unnamed lines are %q, want %q alone; the log:\n%s", got, want, h.logged())
	}
}

func TestGuestNamesARolesZombieAgentAndTakesTheZombieForNoDepartureUntilItsShimReapsIt(t *testing.T) {
	const omp = "/opt/omp/bin/omp"
	const python = 938
	pod := newFakePod(t)
	pod.setSelfScore(0)
	classes := guestTree(pod, 0)
	pod.addGuest(command(python, 9380, "python3", 1400, 1500*mib))
	classes[python] = Class{Role: "tester"}
	cgroup := newFakeCgroup(t, cgroupV2)
	h := newGuestHarness(t, pod.proc, cgroup.dir, classes).run()

	pod.add(fakeProcess{pid: guestAgent, ppid: guestShim, exe: omp, args: []string{omp, "--mode", "rpc"}, zombie: true})
	showKill(pod, guestAgent, "omp", true)
	cgroup.setKills(3)
	h.tick()
	kills := h.reported()
	if len(kills) != 1 || kills[0].PID != guestAgent || kills[0].Role != "tester" || kills[0].Sequence != 1 ||
		kills[0].Cause != shimwire.MemoryKillCauseKernelProtected || kills[0].SizeBytes != 2*gib {
		t.Fatalf("the sink took %+v, want the tester's agent (%d) with the protected cause at its %d bytes before the kill; the log:\n%s",
			kills, guestAgent, 2*gib, h.logged())
	}
	reaped(pod, python, 9380, "python3")
	h.tick()
	kills = h.reported()
	if len(kills) != 2 || kills[1].PID != python || kills[1].Role != "tester" || kills[1].Sequence != 2 ||
		kills[1].Cause != shimwire.MemoryKillCauseKernel || kills[1].SizeBytes != 1500*mib {
		t.Fatalf("the sink took %+v, want the tester's python3 (%d) second, at its %d bytes before the kill: a zombie agent has not left; the log:\n%s",
			kills, python, 1500*mib, h.logged())
	}
	pod.remove(guestAgent)
	showKill(pod, guestBash, "bash", false)
	h.tick()
	h.tickAfter(guestKillWait)
	if kills := h.reported(); len(kills) != 2 {
		t.Fatalf("the sink took %+v, want the agent's and python3's kills alone: bash shows the SIGKILL of the tester's role-init; the log:\n%s", kills, h.logged())
	}
	if got, want := h.lines("killed unnamed"), unnamedLine(1, 3, 700*mib, gib, 16*mib); !slices.Equal(got, []string{want}) {
		t.Fatalf("the unnamed lines are %q, want %q alone; the log:\n%s", got, want, h.logged())
	}
}

func TestGuestNamesNoProcessOfARoleWhoseSessionLeavesWhileThePassReadsStatuses(t *testing.T) {
	const python, rg = 936, 937
	for _, tc := range []struct {
		name   string
		during bool
	}{
		{"the session ends while the pass reads rg's status", true},
		{"the session ends before the scan", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			pod.setSelfScore(0)
			classes := guestTree(pod, 0)
			pod.addGuest(command(python, 9360, "python3", 1400, 1500*mib), command(rg, 9370, "rg", 1340, 50*mib))
			classes[python], classes[rg] = Class{Role: "tester"}, Class{Role: "tester"}
			cgroup := newFakeCgroup(t, cgroupV2)
			h := newGuestHarness(t, pod.proc, cgroup.dir, classes).run()

			pod.remove(python)
			cgroup.setKills(1)
			end := func() {
				pod.remove(guestAgent)
				pod.remove(guestShim)
			}
			if tc.during {
				h.tickReadingStatus(pod, rg, killedStatus(rg, "rg", false), end)
			} else {
				end()
				showKill(pod, rg, "rg", false)
				h.tick()
			}
			if ended, kills := h.log.with("ended "), h.reported(); len(ended) != 0 || len(kills) != 0 {
				t.Fatalf("the watch wrote %q and reported %+v at that scan, want neither: rg's SIGKILL can be the tester's role-init's; the log:\n%s", ended, kills, h.logged())
			}
			h.tick()
			h.tickAfter(guestKillWait)
			if ended, kills := h.log.with("ended "), h.reported(); len(ended) != 0 || len(kills) != 0 {
				t.Fatalf("the watch wrote %q and reported %+v, want neither: rg's SIGKILL can be the tester's role-init's; the log:\n%s", ended, kills, h.logged())
			}
			if got, want := h.lines("killed unnamed"), unnamedLine(1, 1, 700*mib, gib, 16*mib); !slices.Equal(got, []string{want}) {
				t.Fatalf("the unnamed lines are %q, want %q alone; the log:\n%s", got, want, h.logged())
			}
		})
	}
}

func TestGuestNamesAnotherRolesKillAtAPassThatSeesASessionLeaveAfterItsStatusReads(t *testing.T) {
	const legion = "/usr/local/bin/legion"
	const reviewerShim, cargo = 960, 961
	pod := newFakePod(t)
	pod.setSelfScore(0)
	classes := guestTree(pod, 0)
	pod.addGuest(
		guestProcess{fakeProcess: fakeProcess{pid: reviewerShim, ppid: 1, start: 9600, exe: legion, args: []string{"legion", "worker-shim"}, resident: 30 * mib}, score: 3},
		guestProcess{fakeProcess: fakeProcess{pid: cargo, ppid: reviewerShim, start: 9610, args: []string{"cargo"}, resident: 900 * mib}, score: 1380},
	)
	classes[reviewerShim], classes[cargo] = Class{Role: "reviewer", Protected: true, Session: true}, Class{Role: "reviewer"}
	cgroup := newFakeCgroup(t, cgroupV2)
	h := newGuestHarness(t, pod.proc, cgroup.dir, classes).run()

	showKill(pod, guestAgent, "omp", false)
	cgroup.setKills(1)
	h.tickReadingStatus(pod, cargo, killedStatus(cargo, "cargo", false), func() { pod.remove(reviewerShim) })
	cargoAtThatPass := unshown
	if w := h.g.known[procKey{pid: cargo, start: 9610}]; w != nil {
		cargoAtThatPass = w.evidence
	}
	pod.remove(guestAgent)
	h.tick()
	h.tickAfter(guestKillWait)
	kills := h.reported()
	if len(kills) != 1 || kills[0].PID != guestAgent || kills[0].Role != "tester" || kills[0].Sequence != 1 ||
		kills[0].Cause != shimwire.MemoryKillCauseKernelProtected || kills[0].SizeBytes != 2*gib {
		t.Fatalf("the sink took %+v, want the one kill of the tester's agent (%d) with the protected cause at its %d bytes before the kill: the reviewer's departure ends the reviewer's session alone; the log:\n%s",
			kills, guestAgent, 2*gib, h.logged())
	}
	if ended := h.log.with("ended "); len(ended) != 1 || !strings.HasSuffix(ended[0], `executable="omp"`) {
		t.Fatalf("the kill lines are %q, want the agent's alone; the log:\n%s", ended, h.logged())
	}
	if unnamed := h.lines("killed unnamed"); len(unnamed) != 0 {
		t.Fatalf("the watch logged %q, want no unnamed kill", unnamed)
	}
	if cargoAtThatPass != settled {
		t.Fatalf("cargo (%d) was %d after the pass that saw the reviewer's shim leave, want set aside at that pass (%d): its SIGKILL can be the reviewer's role-init's",
			cargo, cargoAtThatPass, settled)
	}
}

func TestGuestNamesNoProcessOfARoleWhoseShimLeftWithinTheSessionDrainBeforeTheRise(t *testing.T) {
	const rg = 935
	const drain = 3 * time.Second
	for _, tc := range []struct {
		name         string
		sessionDrain time.Duration
		after        time.Duration
		named        bool
	}{
		{"the rise comes within the bound", drain, time.Second, false},
		{"the rise comes after the bound", drain, drain, true},
		{"the bound is zero", 0, time.Second, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			pod.setSelfScore(0)
			classes := guestTree(pod, 0)
			pod.addGuest(command(rg, 9350, "rg", 1340, 50*mib))
			classes[rg] = Class{Role: "tester"}
			cgroup := newFakeCgroup(t, cgroupV2)
			h := newGuestHarness(t, pod.proc, cgroup.dir, classes)
			h.g.sessionDrain = tc.sessionDrain
			h.run()

			pod.remove(guestAgent)
			pod.remove(guestShim)
			h.tick()
			showKill(pod, rg, "rg", false)
			cgroup.setKills(1)
			h.tickAfter(tc.after)
			h.tickAfter(guestKillWait)
			kills := h.reported()
			if !tc.named {
				if ended := h.log.with("ended "); len(ended) != 0 || len(kills) != 0 {
					t.Fatalf("the watch wrote %q and reported %+v, want neither: rg shows the SIGKILL of the tester's role-init; the log:\n%s", ended, kills, h.logged())
				}
				if got, want := h.lines("killed unnamed"), unnamedLine(1, 1, 700*mib, gib, 16*mib); !slices.Equal(got, []string{want}) {
					t.Fatalf("the unnamed lines are %q, want %q alone; the log:\n%s", got, want, h.logged())
				}
				return
			}
			if len(kills) != 1 || kills[0].PID != rg || kills[0].Role != "tester" {
				t.Fatalf("the sink took %+v, want the one kill of the tester's rg (%d); the log:\n%s", kills, rg, h.logged())
			}
			if unnamed := h.lines("killed unnamed"); len(unnamed) != 0 {
				t.Fatalf("the watch logged %q, want no unnamed kill", unnamed)
			}
		})
	}
}

func requireInotify(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("the file-modified event the wake waits on is Linux's inotify")
	}
}

func TestGuestWakesAtTheFileModifiedEventOfMemoryEventsAndNamesTheKillWithNoScan(t *testing.T) {
	requireInotify(t)
	const python = 920
	pod := newFakePod(t)
	pod.setSelfScore(0)
	classes := guestTree(pod, 0)
	pod.addGuest(command(python, 9200, "python3", 1400, 1500*mib))
	classes[python] = Class{Role: "tester"}
	cgroup := newFakeCgroup(t, cgroupV2)
	h := newGuestHarness(t, pod.proc, cgroup.dir, classes)
	reads := recordProcessesReads(h)
	h.g.watchModified = watchModified
	h.run()
	if off := h.lines("wake off"); len(off) != 0 {
		t.Fatalf("the watch logged %q, want it to wake on memory.events", off)
	}

	cgroup.setUsage(3900 * mib)
	cgroup.setStat(fakeStat{anon: 3500 * mib, file: 400 * mib, inactiveFile: 120 * mib, shmem: 32 * mib})
	reaped(pod, python, 9200, "python3")
	cgroup.setKills(1)
	kills := h.awaitKills(1)
	wantKill := Kill{
		LauncherMemoryKill: shimwire.LauncherMemoryKill{
			Guard: h.g.ID(), Sequence: 1, PID: python, Executable: "python3", SizeBytes: 1500 * mib,
			ReadingBytes: 3500 * mib, CounterBytes: 3900 * mib, LimitBytes: podLimit, At: h.clock.Now(), Cause: shimwire.MemoryKillCauseKernel,
		},
		Role: "tester", Rule: "kernel", Sizes: "kernel",
	}
	if len(kills) != 1 || kills[0] != wantKill {
		t.Fatalf("the sink took %+v, want the one kill %+v; the log:\n%s", kills, wantKill, h.logged())
	}
	want := fmt.Sprintf(`launcher: memory guard: ended pid=%d role=tester size=%d reading=%d counter=%d shmem=%d limit=%d rule=kernel sizes=kernel less_parent=0 new_read=- warm_up=- first=- executable="python3"`,
		python, 1500*mib, 3500*mib, 3900*mib, 32*mib, podLimit)
	if got := h.log.with("ended "); !slices.Equal(got, []string{want}) {
		t.Fatalf("the kill lines are %q, want %q; the log:\n%s", got, want, h.logged())
	}
	if got := h.lines("processes "); len(got) != 0 {
		t.Fatalf("the watch wrote %q by the wake, want the kill's processes line at the next scan", got)
	}

	h.tickAfter(time.Minute)
	lines := guestProcessesLines(t, h)
	if len(lines) != 1 || lines[0].trigger != triggerKill || lines[0].window != stamp(testStart) || lines[0].at != stamp(h.clock.Now()) ||
		lines[0].reading != 3900*mib || lines[0].limit != podLimit || lines[0].leftOut != 0 {
		t.Fatalf("the processes lines are %q, want one of trigger kill for the hour from %s, read at the scan after the wake, %s, with the usage %d and the limit %d; the log:\n%s",
			h.lines("processes "), stamp(testStart), stamp(h.clock.Now()), 3900*mib, podLimit, h.logged())
	}
	if ended, processes := guestLineIndexes(h, linePrefix+"ended "), guestLineIndexes(h, guestPrefix+"processes "); ended[0] >= processes[0] {
		t.Fatalf("the ended line is at %d and the processes line at %d, want the processes line after it; the log:\n%s", ended[0], processes[0], h.logged())
	}
	pids := []int{guestInit, guestShim, guestAgent, guestBroker, guestMux, guestGopls, guestEval, guestBash, guestOutsider, guestTestDB, python}
	if got := slices.Sorted(slices.Values(reads())); !slices.Equal(got, pids) {
		t.Fatalf("the reads for processes lines read the statuses of %v, want %v: the scan's one read, of each process once, and none by the wake", got, pids)
	}
}

func firedWatch(h *guestHarness) chan<- struct{} {
	modified := make(chan struct{})
	h.g.watchModified = func(string) (*fileWatch, error) { return &fileWatch{modified: modified, stop: func() {}}, nil }
	return modified
}

func TestGuestWakeReadsAgainAfterShortPausesForAKillTheKernelHasNotSentYet(t *testing.T) {
	for _, tc := range []struct {
		name  string
		shows bool
	}{
		{"python3 shows the kill from the second read again on", true},
		{"no process shows the kill", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const python = 921
			pod := newFakePod(t)
			pod.setSelfScore(0)
			classes := guestTree(pod, 0)
			pod.addGuest(command(python, 9210, "python3", 1400, 1500*mib))
			classes[python] = Class{Role: "tester"}
			cgroup := newFakeCgroup(t, cgroupV2)
			h := newGuestHarness(t, pod.proc, cgroup.dir, classes)
			modified := firedWatch(h)
			status := filepath.Join(pod.proc, strconv.Itoa(python), "status")
			killed := status + ".killed"
			pod.writeWhole(killed, killedStatus(python, "python3", false))
			var mu sync.Mutex
			var pauses []time.Duration
			var sent error
			h.g.pause = func(d time.Duration) {
				mu.Lock()
				defer mu.Unlock()
				pauses = append(pauses, d)
				if tc.shows && len(pauses) == 2 {
					sent = os.Rename(killed, status)
				}
			}
			paused := func() []time.Duration {
				mu.Lock()
				defer mu.Unlock()
				return slices.Clone(pauses)
			}
			h.run()

			at := h.clock.Now()
			cgroup.setKills(1)
			modified <- struct{}{}
			modified <- struct{}{}
			if tc.shows {
				kills := h.reported()
				if len(kills) != 1 || kills[0].PID != python || kills[0].Role != "tester" || kills[0].SizeBytes != 1500*mib ||
					!kills[0].At.Equal(at) {
					t.Fatalf("the sink took %+v, want the one kill of the tester's python3 (%d) at the wake; the log:\n%s", kills, python, h.logged())
				}
				mu.Lock()
				err := sent
				mu.Unlock()
				if err != nil {
					t.Fatal(err)
				}
				if got, want := paused(), []time.Duration{time.Millisecond, 2 * time.Millisecond}; !slices.Equal(got, want) {
					t.Fatalf("the wake paused %v, want %v: it names python3 at the read after the second pause", got, want)
				}
				return
			}
			schedule := []time.Duration{time.Millisecond, 2 * time.Millisecond, 4 * time.Millisecond, 8 * time.Millisecond, 16 * time.Millisecond}
			if got := paused(); !slices.Equal(got, schedule) {
				t.Fatalf("the wake paused %v, want %v; the log:\n%s", got, schedule, h.logged())
			}
			h.tick()
			if unnamed := h.lines("killed unnamed"); len(unnamed) != 0 {
				t.Fatalf("the watch logged %q before the wait passed, want no unnamed line yet", unnamed)
			}
			h.tickAfter(guestKillWait)
			if got, want := h.lines("killed unnamed"), unnamedLine(1, 1, 700*mib, gib, 16*mib); !slices.Equal(got, []string{want}) {
				t.Fatalf("the unnamed lines are %q, want %q alone; the log:\n%s", got, want, h.logged())
			}
			if ended, kills := h.log.with("ended "), h.reported(); len(ended) != 0 || len(kills) != 0 {
				t.Fatalf("the watch wrote %q and reported %+v, want neither", ended, kills)
			}
		})
	}
}

func TestGuestWakeWithNoRiseReadsTheCounterAlone(t *testing.T) {
	const python, rg = 922, 923
	pod := newFakePod(t)
	pod.setSelfScore(0)
	classes := guestTree(pod, 0)
	pod.addGuest(command(python, 9220, "python3", 1400, 1500*mib))
	classes[python], classes[rg] = Class{Role: "tester"}, Class{Role: "reviewer"}
	cgroup := newFakeCgroup(t, cgroupV2)
	h := newGuestHarness(t, pod.proc, cgroup.dir, classes)
	modified := firedWatch(h)
	var mu sync.Mutex
	var pauses []time.Duration
	h.g.pause = func(d time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		pauses = append(pauses, d)
	}
	h.run()

	pod.addGuest(guestProcess{fakeProcess: fakeProcess{pid: rg, ppid: 1, start: 9230, args: []string{"rg"}, resident: 50 * mib}, score: 1300})
	showKill(pod, python, "python3", false)
	cgroup.setEvents(42, 0)
	modified <- struct{}{}
	modified <- struct{}{}
	if got := pod.score(rg); got != 0 {
		t.Fatalf("rg (pid %d) reads oom_score_adj %d after the wake, want 0: a wake scans no process", rg, got)
	}
	mu.Lock()
	paused := slices.Clone(pauses)
	mu.Unlock()
	if len(paused) != 0 {
		t.Fatalf("the wake paused %v with no kill pending, want no pause", paused)
	}
	if ended, kills := h.log.with("ended "), h.reported(); len(ended) != 0 || len(kills) != 0 {
		t.Fatalf("the watch wrote %q and reported %+v with no rise, want neither; the log:\n%s", ended, kills, h.logged())
	}

	h.tick()
	if got := pod.score(rg); got != raisedScore {
		t.Fatalf("rg (pid %d) reads oom_score_adj %d after the next scan, want %d", rg, got, raisedScore)
	}
	if w := h.g.known[procKey{pid: python, start: 9220}]; w == nil || w.evidence != unshown {
		t.Fatalf("the watch holds python3 as %+v, want it held and not marked: no pass read its status", w)
	}
	if ended, unnamed := h.log.with("ended "), h.lines("killed unnamed"); len(ended) != 0 || len(unnamed) != 0 {
		t.Fatalf("the watch wrote %q and %q with no rise, want neither", ended, unnamed)
	}
}

func TestGuestReadsTheCounterAgainWhereMoreProcessesShowTheKillThanArePending(t *testing.T) {
	const cc1, ld = 940, 941
	pod := newFakePod(t)
	pod.setSelfScore(0)
	classes := guestTree(pod, 0)
	pod.addGuest(command(cc1, 9400, "cc1", 1300, 300*mib), command(ld, 9410, "ld", 1200, 900*mib))
	classes[cc1], classes[ld] = Class{Role: "tester"}, Class{Role: "tester"}
	cgroup := newFakeCgroup(t, cgroupV2)
	h := newGuestHarness(t, pod.proc, cgroup.dir, classes)
	modified := firedWatch(h)
	var mu sync.Mutex
	var pauses []time.Duration
	var failed []error
	var shownAtSecond, settledAtSecond []int
	reportedAtSecond := -1
	h.g.pause = func(d time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		pauses = append(pauses, d)
		switch len(pauses) {
		case 1:
			for _, p := range []struct {
				pid  int
				name string
			}{{cc1, "cc1"}, {ld, "ld"}} {
				failed = append(failed, os.WriteFile(filepath.Join(pod.proc, strconv.Itoa(p.pid), "status"), []byte(killedStatus(p.pid, p.name, false)), 0o644))
			}
			failed = append(failed, os.WriteFile(cgroup.path("memory.events"),
				[]byte("low 0\nhigh 0\nmax 41\noom 3\noom_kill 2\noom_group_kill 0\n"), 0o644))
		case 2:
			for _, w := range h.g.known {
				switch w.evidence {
				case shown:
					shownAtSecond = append(shownAtSecond, w.key.pid)
				case settled:
					settledAtSecond = append(settledAtSecond, w.key.pid)
				}
			}
			reportedAtSecond = len(h.reported())
		}
	}
	h.run()

	cgroup.setKills(1)
	modified <- struct{}{}
	h.tick()
	mu.Lock()
	defer mu.Unlock()
	if err := errors.Join(failed...); err != nil {
		t.Fatal(err)
	}
	slices.Sort(shownAtSecond)
	if !slices.Equal(shownAtSecond, []int{cc1, ld}) || len(settledAtSecond) != 0 || reportedAtSecond != 0 {
		t.Fatalf("at the second pause the watch held %v shown, %v settled and had reported %d kills, want cc1 (%d) and ld (%d) shown and nothing settled or reported: the pass after the first pause read the counter again; the log:\n%s",
			shownAtSecond, settledAtSecond, reportedAtSecond, cc1, ld, h.logged())
	}
	if want := []time.Duration{time.Millisecond, 2 * time.Millisecond}; !slices.Equal(pauses, want) {
		t.Fatalf("the wake paused %v, want %v: it names both at the pass after the second pause", pauses, want)
	}
	kills := h.reported()
	if len(kills) != 2 || kills[0].PID != cc1 || kills[0].Sequence != 1 || kills[0].SizeBytes != 300*mib ||
		kills[1].PID != ld || kills[1].Sequence != 2 || kills[1].SizeBytes != 900*mib {
		t.Fatalf("the sink took %+v, want cc1 (%d) then ld (%d), each at its size before the kill; the log:\n%s", kills, cc1, ld, h.logged())
	}
	h.tickAfter(guestKillWait)
	if unnamed := h.lines("killed unnamed"); len(unnamed) != 0 {
		t.Fatalf("the watch logged %q, want no unnamed kill", unnamed)
	}
}

func TestGuestKeepsWhatAPassLeftAtARiseThroughTheScansSnapshot(t *testing.T) {
	const cc1, ld = 944, 945
	pod := newFakePod(t)
	pod.setSelfScore(0)
	classes := guestTree(pod, 0)
	pod.addGuest(command(cc1, 9440, "cc1", 1300, 300*mib), command(ld, 9450, "ld", 1200, 900*mib))
	classes[cc1], classes[ld] = Class{Role: "tester"}, Class{Role: "tester"}
	cgroup := newFakeCgroup(t, cgroupV2)
	h := newGuestHarness(t, pod.proc, cgroup.dir, classes).run()

	zombie := command(cc1, 9440, "cc1", 0, 0)
	zombie.zombie = true
	pod.addGuest(zombie)
	showKill(pod, cc1, "cc1", true)
	if table, err := Scan(pod.proc); err != nil || table.byPID[cc1] != nil {
		t.Fatalf("the scan reads the zombie %d (%v), want it left out", cc1, err)
	}
	pod.addGuest(command(ld, 9450, "ld", 0, 0))
	cgroup.setKills(1)
	h.tickReadingStatus(pod, ld, killedStatus(ld, "ld", false), func() { cgroup.setKills(2) })
	if ended, kills := h.log.with("ended "), h.reported(); len(ended) != 0 || len(kills) != 0 {
		t.Fatalf("the watch wrote %q and reported %+v at the pass whose second read of the counter rose, want neither; the log:\n%s", ended, kills, h.logged())
	}
	h.tick()
	kills := h.reported()
	if len(kills) != 2 || kills[0].PID != cc1 || kills[0].Sequence != 1 || kills[0].SizeBytes != 300*mib ||
		kills[1].PID != ld || kills[1].Sequence != 2 || kills[1].SizeBytes != 900*mib {
		t.Fatalf("the sink took %+v, want cc1 (%d) then ld (%d), each at its size before the kill; the log:\n%s", kills, cc1, ld, h.logged())
	}
	h.tickAfter(guestKillWait)
	if unnamed := h.lines("killed unnamed"); len(unnamed) != 0 {
		t.Fatalf("the watch logged %q, want no unnamed kill", unnamed)
	}
}

func TestGuestWakeRunsItsRereadsOnceForEachRiseOfTheCounter(t *testing.T) {
	pod := newFakePod(t)
	pod.setSelfScore(0)
	classes := guestTree(pod, 0)
	cgroup := newFakeCgroup(t, cgroupV2)
	h := newGuestHarness(t, pod.proc, cgroup.dir, classes)
	modified := firedWatch(h)
	var mu sync.Mutex
	var pauses []time.Duration
	h.g.pause = func(d time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		pauses = append(pauses, d)
	}
	paused := func() []time.Duration {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(pauses)
	}
	h.run()

	cgroup.setKills(1)
	h.tick()
	for i := uint64(0); i < 10; i++ {
		cgroup.setEvents(42+i, 1)
		modified <- struct{}{}
	}
	h.tick()
	schedule := []time.Duration{time.Millisecond, 2 * time.Millisecond, 4 * time.Millisecond, 8 * time.Millisecond, 16 * time.Millisecond}
	if got := paused(); !slices.Equal(got, schedule) {
		t.Fatalf("a rise a scan read and ten events with no rise paused %v, want the schedule %v once; the log:\n%s", got, schedule, h.logged())
	}
	cgroup.setKills(2)
	modified <- struct{}{}
	h.tick()
	if got, want := paused(), slices.Concat(schedule, schedule); !slices.Equal(got, want) {
		t.Fatalf("after a second rise read at a wake the wakes paused %v, want %v; the log:\n%s", got, want, h.logged())
	}
	h.tickAfter(guestKillWait)
	if got, want := h.lines("killed unnamed"), unnamedLine(2, 2, 700*mib, gib, 16*mib); !slices.Equal(got, []string{want}) {
		t.Fatalf("the unnamed lines are %q, want %q alone; the log:\n%s", got, want, h.logged())
	}
	if ended, kills := h.log.with("ended "), h.reported(); len(ended) != 0 || len(kills) != 0 {
		t.Fatalf("the watch wrote %q and reported %+v, want neither", ended, kills)
	}
}

func TestGuestOnCgroupV1LogsItsWakeOffOnceAndNamesTheKillAtTheNextScan(t *testing.T) {
	const python = 924
	pod := newFakePod(t)
	pod.setSelfScore(0)
	classes := guestTree(pod, 0)
	pod.addGuest(command(python, 9240, "python3", 1400, 1500*mib))
	classes[python] = Class{Role: "tester"}
	cgroup := newFakeCgroup(t, cgroupV1)
	h := newGuestHarness(t, pod.proc, cgroup.dir, classes)
	var mu sync.Mutex
	var watched []string
	h.g.watchModified = func(path string) (*fileWatch, error) {
		mu.Lock()
		watched = append(watched, path)
		mu.Unlock()
		return watchModified(path)
	}
	h.run()

	reaped(pod, python, 9240, "python3")
	cgroup.setKills(1)
	h.tick()
	at := h.clock.Now()
	if kills := h.reported(); len(kills) != 1 || kills[0].PID != python || kills[0].Role != "tester" || !kills[0].At.Equal(at) {
		t.Fatalf("the sink took %+v, want the one kill of the tester's python3 (%d) at the scan; the log:\n%s", kills, python, h.logged())
	}
	h.tick()
	h.tickAfter(guestKillWait)
	want := "launcher: guest memory: wake off reason=cgroup v1's memory.oom_control raises no file-modified event"
	if got := h.lines("wake off"); !slices.Equal(got, []string{want}) {
		t.Fatalf("the watch logged %q, want %q once; the log:\n%s", got, want, h.logged())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(watched) != 0 {
		t.Fatalf("the watch watched %q on cgroup v1, want no watch", watched)
	}
}

func TestGuestWhoseWakeCannotStartOrEndsLogsWhyOnceAndNamesTheKillAtTheNextScan(t *testing.T) {
	for _, tc := range []struct {
		name   string
		start  error
		end    error
		reason func(c *fakeCgroup) string
	}{
		{"the watch cannot start", &os.SyscallError{Syscall: "inotify_init1", Err: syscall.EMFILE}, nil,
			func(*fakeCgroup) string { return "inotify_init1: too many open files" }},
		{"the watch ends", nil, &os.SyscallError{Syscall: "read", Err: syscall.EINVAL},
			func(c *fakeCgroup) string {
				return "the watch of " + c.path("memory.events") + " ended: read: invalid argument"
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const python = 925
			pod := newFakePod(t)
			pod.setSelfScore(0)
			classes := guestTree(pod, 0)
			pod.addGuest(command(python, 9250, "python3", 1400, 1500*mib))
			classes[python] = Class{Role: "tester"}
			cgroup := newFakeCgroup(t, cgroupV2)
			h := newGuestHarness(t, pod.proc, cgroup.dir, classes)
			modified := make(chan struct{})
			wakes := &fileWatch{modified: modified, stop: func() {}}
			h.g.watchModified = func(string) (*fileWatch, error) {
				if tc.start != nil {
					return nil, tc.start
				}
				return wakes, nil
			}
			h.run()
			if tc.start == nil {
				if off := h.lines("wake off"); len(off) != 0 {
					t.Fatalf("the watch logged %q while its watch ran", off)
				}
				wakes.err = tc.end
				close(modified)
				if !testwait.Holds(testwait.Bounded(t, 5*time.Second, time.Second), time.Millisecond, func() bool { return len(h.lines("wake off")) > 0 }) {
					t.Fatalf("the watch logged no wake off line in 5 seconds after its watch ended; the log:\n%s", h.logged())
				}
			}

			reaped(pod, python, 9250, "python3")
			cgroup.setKills(1)
			h.tick()
			if kills := h.reported(); len(kills) != 1 || kills[0].PID != python || kills[0].Role != "tester" {
				t.Fatalf("the sink took %+v, want the one kill of the tester's python3 (%d); the log:\n%s", kills, python, h.logged())
			}
			h.tick()
			h.tickAfter(guestKillWait)
			want := "launcher: guest memory: wake off reason=" + tc.reason(cgroup)
			if got := h.lines("wake off"); !slices.Equal(got, []string{want}) {
				t.Fatalf("the watch logged %q, want %q once; the log:\n%s", got, want, h.logged())
			}
		})
	}
}

func TestWatchModifiedTakesAWriteInPlaceAndEndsWhenTheFileGoesOrItIsStopped(t *testing.T) {
	requireInotify(t)
	bound := testwait.Bounded(t, 5*time.Second, time.Second)
	closed := func(w *fileWatch, after string, why error) {
		t.Helper()
		deadline := time.After(bound)
		for {
			select {
			case _, open := <-w.modified:
				if !open {
					if !errors.Is(w.err, why) {
						t.Fatalf("the watch ended after %s with %v, want %v", after, w.err, why)
					}
					return
				}
			case <-deadline:
				t.Fatalf("the watch's channel is open 5 seconds after %s", after)
			}
		}
	}
	dir := t.TempDir()
	events := filepath.Join(dir, "memory.events")
	if err := os.WriteFile(events, []byte("oom_kill 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	w, err := watchModified(events)
	if err != nil {
		t.Fatal(err)
	}
	defer w.stop()
	if err := os.WriteFile(events, []byte("oom_kill 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case _, open := <-w.modified:
		if !open {
			t.Fatal("the watch ended at a write of its file")
		}
	case <-time.After(bound):
		t.Fatal("the watch took no value in 5 seconds after a write of its file")
	}
	if err := os.Remove(events); err != nil {
		t.Fatal(err)
	}
	closed(w, "its file went away", errWatchIgnored)

	other := filepath.Join(dir, "memory.oom.group")
	if err := os.WriteFile(other, []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stopped, err := watchModified(other)
	if err != nil {
		t.Fatal(err)
	}
	stopped.stop()
	closed(stopped, "it was stopped", os.ErrClosed)

	missing := filepath.Join(dir, "missing")
	if _, err := watchModified(missing); err == nil || err.Error() != "inotify_add_watch "+missing+": no such file or directory" {
		t.Fatalf("the watch of %s answers %v, want inotify_add_watch's no such file or directory", missing, err)
	}
}

func TestGuestHourlyLine(t *testing.T) {
	for _, version := range []string{cgroupV1, cgroupV2} {
		t.Run(version, func(t *testing.T) {
			pod := newFakePod(t)
			pod.setSelfScore(0)
			classes := guestTree(pod, 0)
			cgroup := newFakeCgroup(t, version)
			cgroup.setStat(fakeStat{anon: 700 * mib, file: 300 * mib, inactiveFile: 100 * mib, noShmem: true})
			h := newGuestHarness(t, pod.proc, cgroup.dir, classes).run()

			cgroup.setUsage(3 * gib)
			cgroup.setStat(fakeStat{anon: 1400 * mib, file: 1600 * mib, inactiveFile: 1536 * mib, noShmem: true})
			h.tickAfter(10 * time.Minute)
			currentHighAt := h.clock.Now()
			cgroup.setKills(1)
			h.tick()
			h.tickAfter(guestKillWait)

			cgroup.setUsage(2560 * mib)
			cgroup.setStat(fakeStat{anon: 2300 * mib, file: 200 * mib, inactiveFile: 100 * mib, noShmem: true})
			h.tickAfter(10 * time.Minute)
			workingSetHighAt := h.clock.Now()

			cgroup.setUsage(1200 * mib)
			cgroup.setStat(fakeStat{anon: 1000 * mib, file: 150 * mib, inactiveFile: 90 * mib, noShmem: true})
			h.tickAfter(10 * time.Minute)
			if hours := h.lines("hour "); len(hours) != 0 {
				t.Fatalf("the watch wrote %q before its first hour passed", hours)
			}

			cgroup.setUsage(4 * gib)
			h.tickAfter(45 * time.Minute)
			want := fmt.Sprintf("launcher: guest memory: hour start=2026-11-14T03:00:00Z end=2026-11-14T04:00:00Z "+
				"current=%d current_high=%d current_high_at=%s working_set=%d working_set_high=%d working_set_high_at=%s "+
				"anon=%d file=%d inactive_file=%d shmem=- limit=%d oom_kills=1 unnamed=1 raised=3 unraised=0",
				1200*mib, 3*gib, currentHighAt.Format(time.RFC3339), 1110*mib, 2460*mib, workingSetHighAt.Format(time.RFC3339),
				1000*mib, 150*mib, 90*mib, podLimit)
			if got := h.lines("hour "); !slices.Equal(got, []string{want}) {
				t.Fatalf("the hourly lines are\n%s\nwant\n%s", strings.Join(got, "\n"), want)
			}
		})
	}
}

func TestGuestWithNoReadableKillCounterStillRaisesScoresAndWritesTheHour(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version string
		spoil   func(c *fakeCgroup)
		reason  func(c *fakeCgroup) string
	}{
		{"a v1 kernel whose oom_control has no oom_kill", cgroupV1,
			func(c *fakeCgroup) { c.write("memory.oom_control", "oom_kill_disable 0\nunder_oom 0\n") },
			func(c *fakeCgroup) string { return c.path("memory.oom_control") + " has no oom_kill line" }},
		{"a v2 cgroup with no memory.events", cgroupV2,
			func(c *fakeCgroup) {
				if err := os.Remove(c.path("memory.events")); err != nil {
					c.t.Fatal(err)
				}
			},
			func(c *fakeCgroup) string { return "open " + c.path("memory.events") + ": no such file or directory" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			pod.setSelfScore(0)
			classes := guestTree(pod, 0)
			cgroup := newFakeCgroup(t, tc.version)
			tc.spoil(cgroup)
			h := newGuestHarness(t, pod.proc, cgroup.dir, classes).run()
			pod.remove(guestBash)
			h.tick()
			h.tickAfter(time.Hour)
			want := "launcher: guest memory: kills unnamed reason=" + tc.reason(cgroup)
			if got := h.lines("kills unnamed"); !slices.Equal(got, []string{want}) {
				t.Fatalf("the watch logged %q, want %q once", got, want)
			}
			for _, pid := range []int{guestGopls, guestEval} {
				if got := pod.score(pid); got != raisedScore {
					t.Errorf("pid %d reads oom_score_adj %d, want %d", pid, got, raisedScore)
				}
			}
			hours := h.lines("hour ")
			if len(hours) != 1 || !strings.HasSuffix(hours[0], " oom_kills=- unnamed=- raised=3 unraised=0") ||
				!strings.Contains(hours[0], fmt.Sprintf(" current=%d ", gib)) {
				t.Fatalf("the hourly lines are %q, want one with the usage and no kill counts", hours)
			}
			if ended := h.log.with("ended "); len(ended) != 0 {
				t.Fatalf("the watch named %q with no kill counter", ended)
			}
		})
	}
}

func TestGuestLogsAFailedScoreWriteOnceAndCountsIt(t *testing.T) {
	pod := newFakePod(t)
	pod.setSelfScore(0)
	classes := guestTree(pod, 0)
	h := newGuestHarness(t, pod.proc, newFakeCgroup(t, cgroupV2).dir, classes)
	var mu sync.Mutex
	tries := map[int]int{}
	write := h.g.writeScore
	h.g.writeScore = func(path string, value []byte) error {
		pid, _ := strconv.Atoi(filepath.Base(filepath.Dir(path)))
		mu.Lock()
		tries[pid]++
		mu.Unlock()
		if pid == guestEval {
			return &fs.PathError{Op: "open", Path: path, Err: syscall.EACCES}
		}
		return write(path, value)
	}
	h.run()
	h.tick()
	h.tick()
	h.tickAfter(time.Hour)

	want := fmt.Sprintf("launcher: guest memory: score failed pid=%d start_time=%d score=1000 reason=open %s: permission denied",
		guestEval, guestEval*10, filepath.Join(pod.proc, strconv.Itoa(guestEval), "oom_score_adj"))
	if got := h.lines("score failed"); !slices.Equal(got, []string{want}) {
		t.Fatalf("the failed score lines are %q, want %q once", got, want)
	}
	mu.Lock()
	evalTries := tries[guestEval]
	mu.Unlock()
	if evalTries != 1 {
		t.Fatalf("the watch tried the eval kernel's score %d times, want once", evalTries)
	}
	for _, pid := range []int{guestBash, guestGopls} {
		if got := pod.score(pid); got != raisedScore {
			t.Errorf("pid %d reads oom_score_adj %d, want %d", pid, got, raisedScore)
		}
	}
	if hours := h.lines("hour "); len(hours) != 1 || !strings.HasSuffix(hours[0], " raised=2 unraised=1") {
		t.Fatalf("the hourly lines are %q, want one counting 2 writes and 1 failed one", hours)
	}
}

func TestGuestFindsItsCgroupByItsOwnCgroupFileAndMountTable(t *testing.T) {
	for _, tc := range []struct {
		name     string
		version  string
		layout   func(root string) (membership, mounts, dir string)
		oomGroup string
	}{
		{"v2 at the path under the mount's root", cgroupV2, func(root string) (string, string, string) {
			point := filepath.Join(root, "sys", "fs", "cgroup")
			return "0::/kubepods/burstable/pod1/c1\n",
				"22 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw\n" +
					"30 22 0:26 / " + point + " rw,nosuid,nodev,noexec,relatime shared:4 - cgroup2 cgroup2 rw,nsdelegate,memory_recursiveprot\n",
				filepath.Join(point, "kubepods", "burstable", "pod1", "c1")
		}, "1"},
		{"v2 in a cgroup namespace, at a mount point with a space", cgroupV2, func(root string) (string, string, string) {
			point := filepath.Join(root, "cgroup mount")
			return "0::/\n",
				"22 1 8:1 / / rw,relatime - ext4 /dev/sda1 rw\n" +
					"31 22 0:26 / " + strings.ReplaceAll(point, " ", `\040`) + " ro,nosuid,nodev,noexec,relatime - cgroup2 cgroup rw\n",
				point
		}, "1"},
		{"v1 beside an empty v2 on a hybrid host", cgroupV1, func(root string) (string, string, string) {
			point := filepath.Join(root, "sys", "fs", "cgroup", "memory")
			return "12:memory:/kubepods/pod1/c1\n11:cpu,cpuacct:/kubepods/pod1/c1\n0::/kubepods/pod1/c1\n",
				"22 1 8:1 / / rw,relatime - ext4 /dev/sda1 rw\n" +
					"33 22 0:28 / " + filepath.Join(root, "sys", "fs", "cgroup", "unified") + " rw,nosuid - cgroup2 cgroup2 rw\n" +
					"35 22 0:30 /kubepods/pod1/c1 " + point + " rw,nosuid,nodev,noexec,relatime shared:9 - cgroup cgroup rw,memory\n",
				point
		}, "-"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			pod.setSelfScore(0)
			membership, mounts, dir := tc.layout(t.TempDir())
			pod.writeWhole(filepath.Join(pod.proc, "self", "cgroup"), membership)
			pod.writeWhole(filepath.Join(pod.proc, "self", "mountinfo"), mounts)
			cgroup := newFakeCgroupIn(t, tc.version, dir)
			if tc.version == cgroupV2 {
				cgroup.write("memory.oom.group", "1\n")
			}
			h := newGuestHarness(t, pod.proc, "", nil).run()
			want := []string{fmt.Sprintf("launcher: guest memory: start cgroup=%s dir=%s oom_group=%s score=0", tc.version, dir, tc.oomGroup)}
			if tc.version == cgroupV1 {
				want = append(want, "launcher: guest memory: wake off reason=cgroup v1's memory.oom_control raises no file-modified event")
			}
			if got := h.log.all(); !slices.Equal(got, want) {
				t.Fatalf("the watch logged %q, want %q", got, want)
			}
		})
	}
}

func TestProcessMemoryHeadroomUsesTheTightestVisibleCgroup(t *testing.T) {
	t.Parallel()
	for _, version := range []string{cgroupV1, cgroupV2} {
		t.Run(version, func(t *testing.T) {
			pod := newFakePod(t)
			pod.setSelfScore(0)
			point := filepath.Join(t.TempDir(), "memory")
			leaf := newFakeCgroupIn(t, version, filepath.Join(point, "container"))
			parent := newFakeCgroupIn(t, version, point)
			membership, filesystem := "0::/pod/container\n", "cgroup2 cgroup rw"
			if version == cgroupV1 {
				membership, filesystem = "12:memory:/pod/container\n", "cgroup cgroup rw,memory"
			}
			pod.writeWhole(filepath.Join(pod.proc, "self", "cgroup"), membership)
			pod.writeWhole(filepath.Join(pod.proc, "self", "mountinfo"), "30 22 0:26 /pod "+point+" rw - "+filesystem+"\n")

			leaf.setLimit("8589934592")
			leaf.setUsage(1073741824)
			parent.setLimit("8589934592")
			parent.setUsage(8321499136)
			if got, ok := processMemoryHeadroom(pod.proc); !ok || got != 268435456 {
				t.Errorf("parent-limited headroom = %d, available %t; want 256 MiB", got, ok)
			}

			parent.setUsage(8589934593)
			if got, ok := processMemoryHeadroom(pod.proc); !ok || got != 0 {
				t.Errorf("over-limit headroom = %d, available %t; want zero available bytes", got, ok)
			}

			parent.setLimit("unreadable")
			if got, ok := processMemoryHeadroom(pod.proc); ok {
				t.Errorf("unreadable parent limit yielded %d bytes of headroom", got)
			}

			parent.setLimit("8589934592")
			parent.setUsage(2147483648)
			if got, ok := processMemoryHeadroom(pod.proc); !ok || got != 6442450944 {
				t.Errorf("headroom after release = %d, available %t; want 6 GiB", got, ok)
			}
		})
	}
}

func TestGuestIsOffWithoutAReadableProcAndStillWritesTheHour(t *testing.T) {
	cgroup := newFakeCgroup(t, cgroupV2)
	proc := filepath.Join(t.TempDir(), "no-proc")
	h := newGuestHarness(t, proc, cgroup.dir, nil).run()
	scorePath := filepath.Join(proc, "self", "oom_score_adj")
	want := []string{
		fmt.Sprintf("launcher: guest memory: start cgroup=v2 dir=%s oom_group=0 score=-", cgroup.dir),
		fmt.Sprintf("launcher: guest memory: off reason=no readable starting score in %s: open %s: no such file or directory", scorePath, scorePath),
	}
	if got := h.log.all(); !slices.Equal(got, want) {
		t.Fatalf("the watch logged %q, want %q", got, want)
	}
	cgroup.setKills(1)
	h.tick()
	if got, want := h.lines("killed unnamed"), unnamedLine(1, 1, 700*mib, gib, 16*mib); !slices.Equal(got, []string{want}) {
		t.Fatalf("the unnamed lines are %q, want %q at once, with the rise's memory", got, want)
	}
	h.tickAfter(time.Hour)
	hour := fmt.Sprintf("launcher: guest memory: hour start=2026-11-14T03:00:00Z end=2026-11-14T04:00:00Z "+
		"current=%d current_high=%d current_high_at=2026-11-14T03:00:00Z working_set=%d working_set_high=%d working_set_high_at=2026-11-14T03:00:00Z "+
		"anon=%d file=%d inactive_file=%d shmem=%d limit=%d oom_kills=1 unnamed=1 raised=- unraised=-",
		gib, gib, 924*mib, 924*mib, 700*mib, 300*mib, 100*mib, 16*mib, podLimit)
	if got := h.lines("hour "); !slices.Equal(got, []string{hour}) {
		t.Fatalf("the hourly lines are\n%s\nwant\n%s", strings.Join(got, "\n"), hour)
	}
	if ended, kills := h.log.with("ended "), h.reported(); len(ended) != 0 || len(kills) != 0 {
		t.Fatalf("the watch wrote %q and reported %+v, want neither", ended, kills)
	}
}
