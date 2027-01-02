package launcher

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/memoryguard"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func useContainerInit(t *testing.T, first bool) {
	t.Helper()
	withLauncher(t, func(cfg *Config) { cfg.containerInit = func() bool { return first } })
}

func wrapMemoryGuard(t *testing.T, wrap func(built func(memoryguard.Config) *memoryguard.Guard) func(memoryguard.Config) *memoryguard.Guard) {
	t.Helper()
	withLauncher(t, func(cfg *Config) {
		previous := *cfg
		cfg.newMemoryGuard = wrap(previous.buildMemoryGuard)
	})
}

func wrapGuest(t *testing.T, wrap func(built func(memoryguard.GuestConfig) *memoryguard.Guest) func(memoryguard.GuestConfig) *memoryguard.Guest) {
	t.Helper()
	withLauncher(t, func(cfg *Config) {
		previous := *cfg
		cfg.newGuest = wrap(previous.buildGuest)
	})
}

func holdPodTrimmer(t *testing.T) {
	t.Helper()
	withLauncher(t, func(cfg *Config) { cfg.podTrimmer = func(ctx context.Context, _ *trimmer) { <-ctx.Done() } })
}

var inMicroVMStage = func(t *testing.T) bool {
	t.Skip("a microVM role's namespaces need Linux")
	return false
}

const (
	guardMiB     = uint64(1) << 20
	guardGiB     = uint64(1) << 30
	guardLimit   = 4 * guardGiB
	guardHigh    = 3600 * guardMiB
	guardLow     = guardGiB
	guardCounter = 3 * guardGiB
)

const (
	containerNamespace  = "pid:[4026531836]"
	testerNamespace     = "pid:[4026532100]"
	controllerNamespace = "pid:[4026532300]"
	reviewerNamespace   = "pid:[4026532200]"
	sandboxNamespace    = "pid:[4026532199]"
)

type guardPod struct {
	t            *testing.T
	proc, cgroup string
}

func newGuardPod(t *testing.T) *guardPod {
	t.Helper()
	root := t.TempDir()
	p := &guardPod{t: t, proc: filepath.Join(root, "proc"), cgroup: filepath.Join(root, "cgroup")}
	for _, dir := range []string{p.proc, p.cgroup} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	p.setLimit(guardLimit)
	p.setCounter(guardCounter)
	p.setAnon(guardLow)
	return p
}

func (p *guardPod) setAnon(anon uint64) {
	p.writeFile(filepath.Join(p.proc, "meminfo"), fmt.Sprintf(
		"MemTotal:       20971520 kB\nMemFree:        10485760 kB\nAnonPages:      %d kB\nMapped:          520372 kB\nShmem:              32 kB\n", anon>>10))
}

func (p *guardPod) setCounter(counter uint64) {
	p.writeFile(filepath.Join(p.cgroup, "memory.usage_in_bytes"), strconv.FormatUint(counter, 10)+"\n")
}

func (p *guardPod) setLimit(limit uint64) {
	p.writeFile(filepath.Join(p.cgroup, "memory.limit_in_bytes"), strconv.FormatUint(limit, 10)+"\n")
}

func (p *guardPod) writeFile(path, content string) {
	p.t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		p.t.Fatal(err)
	}
}

type guardProcess struct {
	pid, ppid       int
	exe             string
	args            []string
	ns              string
	cwd             string
	anon            uint64
	mapped          uint64
	resident        uint64
	unreadableExe   bool
	unreadableSmaps bool
}

const guardSelf = 1 << 22

func (p *guardPod) add(processes ...guardProcess) {
	p.t.Helper()
	for _, gp := range processes {
		p.write(gp)
	}
}

func (p *guardPod) addLauncher(exe string, anon uint64) {
	p.t.Helper()
	p.write(guardProcess{pid: guardSelf, exe: exe, args: []string{"legion", "launcher"}, anon: anon})
}

func (p *guardPod) write(gp guardProcess) {
	p.t.Helper()
	if gp.ns == "" {
		gp.ns = containerNamespace
	}
	name := filepath.Base(gp.args[0])
	dir := filepath.Join(p.proc, strconv.Itoa(gp.pid))
	if err := os.MkdirAll(filepath.Join(dir, "ns"), 0o755); err != nil {
		p.t.Fatal(err)
	}
	p.writeWhole(filepath.Join(dir, "stat"), fmt.Sprintf("%d (%s) S %d %d %d 0 -1 4194304 100 0 0 0 5 3 0 0 20 0 1 0 %d 123456789 %d "+
		"18446744073709551615 1 1 0 0 0 0 0 0 0 0 0 0 17 0 0 0 0 0 0\n", gp.pid, name, gp.ppid, gp.pid, gp.pid, gp.pid*10, gp.resident/uint64(os.Getpagesize())))
	p.writeWhole(filepath.Join(dir, "cmdline"), strings.Join(gp.args, "\x00")+"\x00")
	smaps := fmt.Sprintf(
		"01a5c000-41a5c000 rw-p 00000000 00:00 0                                  [heap]\nSize:           %d kB\nRss:            %d kB\nAnonymous:      %d kB\n",
		gp.anon>>10, gp.anon>>10, gp.anon>>10)
	if gp.mapped > 0 {
		smaps += fmt.Sprintf(
			"7f3a00000000-7f3b00000000 rw-s 00000000 08:01 1310722                    /var/lib/legion/big.db\nSize:           %d kB\nRss:            %d kB\nAnonymous:      0 kB\n",
			gp.mapped>>10, gp.mapped>>10)
	}
	if path := filepath.Join(dir, "smaps"); gp.unreadableSmaps {
		_ = os.RemoveAll(path)
		if err := os.MkdirAll(path, 0o755); err != nil {
			p.t.Fatal(err)
		}
	} else {
		if info, err := os.Lstat(path); err == nil && info.IsDir() {
			_ = os.RemoveAll(path)
		}
		p.writeWhole(path, smaps)
	}
	links := []struct{ name, target string }{{"exe", gp.exe}, {filepath.Join("ns", "pid"), gp.ns}}
	if gp.cwd != "" {
		links = append(links, struct{ name, target string }{"cwd", gp.cwd})
	}
	for _, link := range links {
		path := filepath.Join(dir, link.name)
		_ = os.Remove(path)
		if link.name == "exe" && gp.unreadableExe {
			p.writeWhole(path, "")
			continue
		}
		if err := os.Symlink(link.target, path); err != nil {
			p.t.Fatal(err)
		}
	}
}

func (p *guardPod) writeWhole(path, content string) {
	p.t.Helper()
	tmp := path + ".tmp"
	p.writeFile(tmp, content)
	if err := os.Rename(tmp, path); err != nil {
		p.t.Fatal(err)
	}
}

func (p *guardPod) setScore(pid, adj, score int) {
	p.t.Helper()
	dir := filepath.Join(p.proc, strconv.Itoa(pid))
	p.writeWhole(filepath.Join(dir, "oom_score"), fmt.Sprintf("%d\n", score))
	p.writeWhole(filepath.Join(dir, "oom_score_adj"), fmt.Sprintf("%d\n", adj))
}

func (p *guardPod) setSelfScore(adj int) {
	p.t.Helper()
	if err := os.MkdirAll(filepath.Join(p.proc, "self"), 0o755); err != nil {
		p.t.Fatal(err)
	}
	p.writeWhole(filepath.Join(p.proc, "self", "oom_score_adj"), fmt.Sprintf("%d\n", adj))
}

func (p *guardPod) score(pid int) int {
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

func (p *guardPod) setKernelKills(n, anon, shmem uint64) {
	p.writeFile(filepath.Join(p.cgroup, "memory.oom_control"), fmt.Sprintf("oom_kill_disable 0\nunder_oom 0\noom_kill %d\n", n))
	p.writeFile(filepath.Join(p.cgroup, "memory.stat"), fmt.Sprintf(
		"cache 4096\nrss 4096\ntotal_cache %d\ntotal_rss %d\ntotal_shmem %d\ntotal_inactive_file %d\n", 400*guardMiB, anon, shmem, 100*guardMiB))
}

func (p *guardPod) showKernelKill(pid int) {
	p.t.Helper()
	p.writeWhole(filepath.Join(p.proc, strconv.Itoa(pid), "status"), fmt.Sprintf(
		"State:\tR (running)\nTgid:\t%d\nPid:\t%d\nThreads:\t1\nSigQ:\t1/63451\nSigPnd:\t0000000000000100\nShdPnd:\t0000000000000100\n", pid, pid))
}

type guardClock struct {
	mu    sync.Mutex
	now   time.Time
	waits chan guardWait
}

type guardWait struct {
	d    time.Duration
	fire chan time.Time
}

func newGuardClock() *guardClock {
	return &guardClock{now: time.Date(2026, 11, 14, 3, 0, 0, 0, time.UTC), waits: make(chan guardWait, 16)}
}

func (c *guardClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *guardClock) After(d time.Duration) <-chan time.Time {
	w := guardWait{d: d, fire: make(chan time.Time, 1)}
	c.waits <- w
	return w.fire
}

func (c *guardClock) advance(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	return c.now
}

type guardSignal struct {
	proc       string
	mu         sync.Mutex
	killed     []int
	terminated []int
	afterKill  func(pid int)
}

type guardHandle struct {
	s      *guardSignal
	pid    int
	exited bool
}

func (s *guardSignal) Open(pid int) (memoryguard.Handle, error) {
	return &guardHandle{s: s, pid: pid}, nil
}

func (s *guardSignal) kills() []int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.killed)
}

func (h *guardHandle) Signal(signal syscall.Signal) error {
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	if err := os.RemoveAll(filepath.Join(h.s.proc, strconv.Itoa(h.pid))); err != nil {
		return err
	}
	switch signal {
	case syscall.SIGKILL:
		h.s.killed = append(h.s.killed, h.pid)
	case syscall.SIGTERM:
		h.s.terminated = append(h.s.terminated, h.pid)
	default:
		return fmt.Errorf("unexpected signal %v", signal)
	}
	h.exited = true
	if signal == syscall.SIGKILL && h.s.afterKill != nil {
		h.s.afterKill(h.pid)
	}
	return nil
}

func (h *guardHandle) Exited() bool {
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	return h.exited
}

func (h *guardHandle) Close() error { return nil }

type guardRig struct {
	t          *testing.T
	pod        *guardPod
	clock      *guardClock
	signal     *guardSignal
	mu         sync.Mutex
	guard      *memoryguard.Guard
	guest      *memoryguard.Guest
	lines      []string
	classified map[int]int
	pending    guardWait
}

func useGuardPod(t *testing.T, pod *guardPod, roles map[int]string) *guardRig {
	t.Helper()
	return useGuardPodKilling(t, pod, roles, &guardSignal{proc: pod.proc})
}

func useGuardPodKilling(t *testing.T, pod *guardPod, roles map[int]string, signal *guardSignal) *guardRig {
	t.Helper()
	useContainerInit(t, true)
	holdPodTrimmer(t)
	withLauncher(t, func(launcher *Config) {
		launcher.newCensus = func(cfg memoryguard.CensusConfig) *memoryguard.Census {
			cfg.Proc, cfg.Clock = pod.proc, stillClock{at: time.Now()}
			cfg.Logf = nil
			return memoryguard.NewCensus(cfg)
		}
	})
	rig := &guardRig{t: t, pod: pod, clock: newGuardClock(), signal: signal, classified: map[int]int{}}
	withLauncher(t, func(launcher *Config) {
		launcher.newMemoryGuard = func(cfg memoryguard.Config) *memoryguard.Guard {
			cfg.Proc, cfg.Cgroup, cfg.Clock = pod.proc, pod.cgroup, rig.clock
			if signal != nil {
				cfg.Signal = signal
			}
			cfg.Classify, cfg.Logf = rig.counting(withRoles(cfg.Classify, roles)), rig.keep(cfg.Logf)
			guard := memoryguard.New(cfg)
			rig.mu.Lock()
			rig.guard = guard
			rig.mu.Unlock()
			return guard
		}
	})
	return rig
}

func (r *guardRig) classifiedWith(pid int) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.classified[pid]
}

func useGuestPod(t *testing.T, pod *guardPod, roles map[int]string) *guardRig {
	t.Helper()
	useContainerInit(t, true)
	holdPodTrimmer(t)
	rig := &guardRig{t: t, pod: pod, clock: newGuardClock()}
	withLauncher(t, func(launcher *Config) {
		launcher.newGuest = func(cfg memoryguard.GuestConfig) *memoryguard.Guest {
			cfg.Proc, cfg.Cgroup, cfg.Clock = pod.proc, pod.cgroup, rig.clock
			cfg.Classify, cfg.Logf = withRoles(cfg.Classify, roles), rig.keep(cfg.Logf)
			guest := memoryguard.NewGuest(cfg)
			rig.mu.Lock()
			rig.guest = guest
			rig.mu.Unlock()
			return guest
		}
	})
	return rig
}

func withRoles(classify memoryguard.Classifier, roles map[int]string) memoryguard.Classifier {
	if len(roles) == 0 {
		return classify
	}
	return func(table *memoryguard.Table) map[int]memoryguard.Class {
		classes := classify(table)
		for pid, role := range roles {
			class := classes[pid]
			class.Role = role
			classes[pid] = class
		}
		return classes
	}
}

func (r *guardRig) counting(classify memoryguard.Classifier) memoryguard.Classifier {
	if classify == nil {
		return nil
	}
	return func(table *memoryguard.Table) map[int]memoryguard.Class {
		classes := classify(table)
		r.mu.Lock()
		defer r.mu.Unlock()
		for _, p := range table.Processes() {
			r.classified[p.PID]++
		}
		return classes
	}
}

func (r *guardRig) keep(logf func(format string, args ...any)) func(format string, args ...any) {
	if logf == nil {
		return nil
	}
	return func(format string, args ...any) {
		logf(format, args...)
		r.mu.Lock()
		defer r.mu.Unlock()
		r.lines = append(r.lines, fmt.Sprintf(format, args...))
	}
}

func (r *guardRig) id() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.guard != nil:
		return r.guard.ID()
	case r.guest != nil:
		return r.guest.ID()
	}
	r.t.Fatal("the launcher built no memory guard and no guest watch")
	return ""
}

func (r *guardRig) log() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.lines, "\n")
}

func (r *guardRig) started() {
	r.t.Helper()
	r.pending = r.nextWait()
}

func (r *guardRig) nextWait() guardWait {
	r.t.Helper()
	select {
	case w := <-r.clock.waits:
		return w
	case <-time.After(testwait.Remaining(r.t)):
		r.t.Fatalf("the guard never waited for its next reading; its log:\n%s", r.log())
	}
	return guardWait{}
}

func (r *guardRig) tick() {
	r.t.Helper()
	r.tickAfter(0)
}

func (r *guardRig) tickAfter(extra time.Duration) {
	r.t.Helper()
	w := r.pending
	w.fire <- r.clock.advance(w.d + extra)
	r.pending = r.nextWait()
}

func (r *guardRig) kill(pid int) {
	r.t.Helper()
	r.pod.setAnon(guardHigh)
	r.tick()
	if kills := r.signal.kills(); len(kills) == 0 || kills[len(kills)-1] != pid {
		r.t.Fatalf("the guard killed %v, want %d last; its log:\n%s", kills, pid, r.log())
	}
	r.pod.setAnon(guardLow)
	r.tick()
}

func launcherExe(t *testing.T) string {
	t.Helper()
	exe, err := os.Readlink("/proc/self/exe")
	if err != nil {
		t.Skipf("no /proc/self/exe to read the launcher's executable from: %v", err)
	}
	return exe
}

func scanTable(t *testing.T, pod *guardPod) *memoryguard.Table {
	t.Helper()
	tables := make(chan *memoryguard.Table, 1)
	guard := memoryguard.New(memoryguard.Config{
		Proc: pod.proc, Cgroup: pod.cgroup, Clock: newGuardClock(), Signal: &guardSignal{proc: pod.proc}, Self: guardSelf,
		Classify: func(table *memoryguard.Table) map[int]memoryguard.Class {
			select {
			case tables <- table:
			default:
			}
			return nil
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		guard.Run(ctx)
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "the guard's return after its context ended", done)
	}()
	select {
	case table := <-tables:
		return table
	case <-time.After(testwait.Remaining(t)):
		t.Fatal("the guard never scanned the fake pod")
	}
	return nil
}

const (
	treeHeldScript = 50 + iota
	treeHeldChild
	treePostmaster
	treeBackend
	treeOtherPostgres
	treeExecShell
	treeExecChild
)

const (
	treeTesterInit = 100 + iota
	treeTesterShim
	treeTesterOmp
	treeTesterRenewer
	treeTesterHelper
	treeTesterEval
	treeTesterKernel
	treeTesterCommand
	treeTesterTest
	treeTesterFakeOmp
	treeTesterFakeShim
	treeTesterOrphanShim
	treeTesterSandbox
	treeTesterSandboxChild
	treeTesterReparented
	treeTesterPostgres
)

const (
	treeReviewerInit = 200 + iota
	treeReviewerShim
	treeReviewerBridge
	treeReviewerClaude
	treeReviewerMCP
	treeReviewerCommand
	treeReviewerFakeMCP
	treeReviewerCrossed
)

func podTree(t *testing.T) (*guardPod, *podClassifier) {
	t.Helper()
	exe := launcherExe(t)
	launcher := guardSelf
	rolesDir := t.TempDir()
	data := filepath.Join(rolesDir, TestPGDirName, "data")
	const postgres = "/usr/lib/postgresql/17/bin/postgres"
	const omp = "/usr/local/bin/omp"
	pod := newGuardPod(t)
	pod.addLauncher(exe, 0)
	pod.add(
		guardProcess{pid: treeHeldScript, ppid: launcher, exe: "/usr/bin/dash", args: []string{"/bin/sh", "/usr/local/bin/legion-testpg", "ensure"}},
		guardProcess{pid: treeHeldChild, ppid: treeHeldScript, exe: "/usr/lib/postgresql/17/bin/pg_ctl", args: []string{"pg_ctl", "start"}},
		guardProcess{pid: treePostmaster, ppid: launcher, exe: postgres, args: []string{postgres, "-D", data}, cwd: data, anon: 300 * guardMiB},
		guardProcess{pid: treeBackend, ppid: treePostmaster, exe: postgres, args: []string{"postgres: legion_test legion_test 127.0.0.1(40000) idle"}, cwd: data, anon: 200 * guardMiB},
		guardProcess{pid: treeOtherPostgres, ppid: launcher, exe: postgres, args: []string{postgres, "-D", "/tmp/other"}, cwd: "/tmp/other"},
		guardProcess{pid: treeExecShell, ppid: launcher, exe: "/usr/bin/bash", args: []string{"bash"}},
		guardProcess{pid: treeExecChild, ppid: treeExecShell, exe: "/usr/bin/python3.13", args: []string{"python3", "big.py"}},

		guardProcess{pid: treeTesterInit, ppid: launcher, exe: exe, args: []string{"legion", "launcher", "role-init", "--role", "tester"}, ns: testerNamespace},
		guardProcess{pid: treeTesterShim, ppid: treeTesterInit, exe: exe, args: []string{"legion", "worker-shim", "--connect", "tcp://daemon"}, ns: testerNamespace},
		guardProcess{pid: treeTesterOmp, ppid: treeTesterShim, exe: omp, args: []string{"omp", "--mode", "rpc"}, ns: testerNamespace, anon: 2 * guardGiB},
		guardProcess{pid: treeTesterRenewer, ppid: treeTesterShim, exe: "/usr/local/bin/agent-secrets", args: []string{"agent-secrets", "renew"}, ns: testerNamespace},
		guardProcess{pid: treeTesterHelper, ppid: treeTesterOmp, exe: omp, args: []string{"omp", "__omp_worker_broker"}, ns: testerNamespace},
		guardProcess{pid: treeTesterEval, ppid: treeTesterOmp, exe: omp, args: []string{"omp", ompEvalKernel}, ns: testerNamespace},
		guardProcess{pid: treeTesterKernel, ppid: treeTesterOmp, exe: "/usr/bin/python3.13", args: []string{"python3", "-m", "ipykernel_launcher"}, ns: testerNamespace},
		guardProcess{pid: treeTesterCommand, ppid: treeTesterOmp, exe: "/usr/bin/bash", args: []string{"bash", "-c", "go test ./..."}, ns: testerNamespace},
		guardProcess{pid: treeTesterTest, ppid: treeTesterCommand, exe: "/tmp/go-build1/b001/launcher.test", args: []string{"/tmp/go-build1/b001/launcher.test", "-test.v"}, ns: testerNamespace},
		guardProcess{pid: treeTesterFakeOmp, ppid: treeTesterCommand, exe: omp, args: []string{"omp", "__omp_worker_broker"}, ns: testerNamespace},
		guardProcess{pid: treeTesterFakeShim, ppid: treeTesterCommand, exe: exe, args: []string{"legion", "worker-shim"}, ns: testerNamespace},
		guardProcess{pid: treeTesterOrphanShim, ppid: treeTesterInit, exe: exe, args: []string{"legion", "worker-shim"}, ns: testerNamespace},
		guardProcess{pid: treeTesterSandbox, ppid: treeTesterCommand, exe: "/opt/chrome/chrome", args: []string{"chrome", "--type=zygote"}, ns: sandboxNamespace},
		guardProcess{pid: treeTesterSandboxChild, ppid: treeTesterSandbox, exe: "/opt/chrome/chrome", args: []string{"chrome", "--type=renderer"}, ns: sandboxNamespace},
		guardProcess{pid: treeTesterReparented, ppid: launcher, exe: "/usr/bin/sleep", args: []string{"sleep", "600"}, ns: testerNamespace},
		guardProcess{pid: treeTesterPostgres, ppid: treeTesterCommand, exe: postgres, args: []string{postgres, "-D", data}, cwd: data, ns: testerNamespace},

		guardProcess{pid: treeReviewerInit, ppid: launcher, exe: exe, args: []string{"legion", "launcher", "role-init", "--role", "reviewer"}, ns: reviewerNamespace},
		guardProcess{pid: treeReviewerShim, ppid: treeReviewerInit, exe: exe, args: []string{"legion", "worker-shim", "--connect", "tcp://daemon"}, ns: reviewerNamespace},
		guardProcess{pid: treeReviewerBridge, ppid: treeReviewerShim, exe: exe, args: []string{"legion", "claude-bridge", "--", "/usr/local/bin/claude", "-p"}, ns: reviewerNamespace},
		guardProcess{pid: treeReviewerClaude, ppid: treeReviewerBridge, exe: "/usr/local/bin/claude", args: []string{"/usr/local/bin/claude", "-p", "--input-format", "stream-json"}, ns: reviewerNamespace, anon: guardGiB},
		guardProcess{pid: treeReviewerMCP, ppid: treeReviewerClaude, exe: "/usr/local/bin/bun", args: []string{"/usr/local/bin/bun", "/opt/legion/claude-envoy/dist/envoy-channel.js"}, ns: reviewerNamespace},
		guardProcess{pid: treeReviewerCommand, ppid: treeReviewerClaude, exe: "/usr/bin/bash", args: []string{"bash", "-c", "npm test"}, ns: reviewerNamespace},
		guardProcess{pid: treeReviewerFakeMCP, ppid: treeReviewerCommand, exe: "/usr/local/bin/bun", args: []string{"bun", "/work/claude-envoy/dist/envoy-channel.js"}, ns: reviewerNamespace},
		guardProcess{pid: treeReviewerCrossed, ppid: treeReviewerCommand, exe: "/usr/bin/sleep", args: []string{"sleep", "600"}, ns: testerNamespace},
	)
	managers := []*manager{
		{role: "tester", child: &child{pid: treeTesterInit}},
		{role: "reviewer", child: &child{pid: treeReviewerInit}},
		{role: "planner"},
	}
	return pod, newPodClassifier(rolesDir, managers, &pidGuard{pids: map[int]bool{treeHeldScript: true}}, guardSelf)
}

func TestMemoryGuardSparesTheLaunchersAndTheAgentsOwnProcessesByTheirPlaceInTheTree(t *testing.T) {
	t.Parallel()
	pod, classifier := podTree(t)
	classes := classifier.classify(scanTable(t, pod))
	for _, tc := range []struct {
		pid       int
		protected bool
		session   bool
		what      string
	}{
		{guardSelf, true, false, "the launcher"},
		{treeHeldScript, true, false, "the test database's script, which the launcher holds"},
		{treeHeldChild, true, false, "a child of the script the launcher holds"},
		{treePostmaster, true, false, "the test database's postmaster"},
		{treeBackend, true, false, "a backend of the test database"},
		{treeOtherPostgres, false, false, "a postgres of the launcher's outside the test database's directory"},
		{treeExecShell, false, false, "a shell a kubectl exec started"},
		{treeExecChild, false, false, "what that shell ran"},
		{treeTesterInit, true, true, "the Oh My Pi role's role-init"},
		{treeTesterShim, true, true, "the Oh My Pi role's shim"},
		{treeTesterOmp, true, true, "Oh My Pi, the shim's child"},
		{treeTesterRenewer, true, true, "the secrets renewer, the shim's child, which no place in the tree tells from the agent"},
		{treeTesterHelper, true, false, "an Oh My Pi helper"},
		{treeTesterEval, false, false, "Oh My Pi's JavaScript eval kernel"},
		{treeTesterKernel, false, false, "a Python kernel"},
		{treeTesterCommand, false, false, "a command Oh My Pi started"},
		{treeTesterTest, false, false, "what that command ran"},
		{treeTesterFakeOmp, false, false, "an omp helper's name under the agent's command"},
		{treeTesterFakeShim, false, false, "a worker-shim under the agent's command"},
		{treeTesterOrphanShim, false, false, "a worker-shim the role-init adopted after its shim"},
		{treeTesterSandbox, false, false, "a sandbox in a PID namespace of its own"},
		{treeTesterReparented, false, false, "a role's process reparented out of its role-init's subtree"},
		{treeTesterPostgres, false, false, "a postgres the agent started in the test database's directory"},
		{treeReviewerInit, true, true, "the Claude Code role's role-init"},
		{treeReviewerShim, true, true, "the Claude Code role's shim"},
		{treeReviewerBridge, true, true, "the Claude Code bridge, the shim's child"},
		{treeReviewerClaude, true, false, "claude, the bridge's child"},
		{treeReviewerMCP, true, false, "claude's MCP server"},
		{treeReviewerCommand, false, false, "a command claude started"},
		{treeReviewerFakeMCP, false, false, "an MCP server's arguments under claude's command"},
	} {
		if got := classes[tc.pid].Protected; got != tc.protected {
			t.Errorf("%s (pid %d): protected = %v, want %v", tc.what, tc.pid, got, tc.protected)
		}
		if got := classes[tc.pid].Session; got != tc.session {
			t.Errorf("%s (pid %d): session = %v, want %v", tc.what, tc.pid, got, tc.session)
		}
	}
}

func TestIssueGuardTerminatesTheGrowingTestPostgresClient(t *testing.T) {
	t.Parallel()
	account, err := exec.CommandContext(t.Context(), "id", "-un").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, client, protected string
	}{
		{"ordinary loopback client", "postgres: legion_test test_db 127.0.0.1(40001) SELECT", "postgres: autovacuum worker [local]"},
		{"ordinary socket client beside launcher setup", "postgres: legion_test test_db [local] SELECT", "postgres: " + strings.TrimSpace(string(account)) + " template1 [local] CREATE EXTENSION"},
		{"user name with a space", "postgres: legion_test test_db 127.0.0.1(40001) SELECT", "postgres: test user test_db [local] SELECT"},
		{"database name with a space", "postgres: legion_test test_db [local] SELECT", "postgres: legion_test test db 127.0.0.1(40001) SELECT"},
		{"database name contains a socket host", "postgres: legion_test test_db 127.0.0.1(40001) SELECT", "postgres: legion_test sales [local] 127.0.0.1(40002) SELECT"},
		{"database name contains a loopback host", "postgres: legion_test test_db 127.0.0.1(40001) SELECT", "postgres: legion_test sales 127.0.0.1(5432) 127.0.0.1(40002) SELECT"},
		{"user name with a space and host-shaped database", "postgres: legion_test test_db 127.0.0.1(40001) SELECT", "postgres: test user [local] 127.0.0.1(40002) SELECT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testGuardTerminatesGrowingTestPostgresClient(t, tc.client, tc.protected)
		})
	}
}

func testGuardTerminatesGrowingTestPostgresClient(t *testing.T, clientTitle, protectedTitle string) {
	t.Helper()
	pod := newGuardPod(t)
	pod.addLauncher(launcherExe(t), 0)
	rolesDir := t.TempDir()
	data := filepath.Join(rolesDir, TestPGDirName, "data")
	const server, grower, idle, protected, command = 811, 812, 813, 814, 815
	const postgres = "/usr/lib/postgresql/18/bin/postgres"
	growing := guardProcess{pid: grower, ppid: server, exe: postgres, args: []string{clientTitle}, anon: 300 * guardMiB}
	maintenance := guardProcess{pid: protected, ppid: server, exe: postgres, args: []string{protectedTitle}, anon: 50 * guardMiB}
	pod.add(
		guardProcess{pid: server, ppid: guardSelf, exe: postgres, cwd: data, args: []string{postgres, "-D", data}, anon: 100 * guardMiB},
		growing,
		guardProcess{pid: idle, ppid: server, exe: postgres, args: []string{"postgres: other_user test_db 127.0.0.1(40002) idle"}, anon: 600 * guardMiB},
		maintenance,
		guardProcess{pid: command, ppid: guardSelf, exe: "/bin/sleep", args: []string{"sleep", "60"}, anon: 1150 * guardMiB},
	)
	rig := &guardRig{t: t, pod: pod, clock: newGuardClock(), signal: &guardSignal{proc: pod.proc}}
	guard := memoryguard.New(memoryguard.Config{
		Proc: pod.proc, Cgroup: pod.cgroup, Clock: rig.clock, Signal: rig.signal, Self: guardSelf,
		Start: memoryguard.Defaults(), IssuePod: true,
		Classify: newPodClassifier(rolesDir, nil, &pidGuard{}, guardSelf).classify,
		Logf:     rig.keep(func(string, ...any) {}),
	})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		guard.Run(ctx)
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "guard return", done)
	}()
	rig.started()
	pod.setAnon(70 * guardLimit / 100)
	rig.tick()
	growing.anon = 700 * guardMiB
	maintenance.anon = 550 * guardMiB
	pod.add(growing, maintenance)
	pod.setAnon(73 * guardLimit / 100)
	rig.tick()
	pod.setAnon(guardLimit * 76 / 100)
	rig.tick()
	if got := rig.signal.kills(); len(got) != 0 {
		t.Errorf("the guard hard-killed PIDs %v", got)
	}
	if got := rig.signal.terminated; !slices.Equal(got, []int{grower}) {
		t.Errorf("the guard sent SIGTERM to %v, want only the growing session PID %d\n%s", got, grower, rig.log())
	}
}

func TestMemoryGuardSparesAnOhMyPiHelperThatAnotherHelperStarted(t *testing.T) {
	t.Parallel()
	exe := launcherExe(t)
	launcher := guardSelf
	const omp = "/opt/omp/bin/omp"
	const roleInit, shim, agent, broker, mux, gopls, eval, command, fakeMux = 710, 711, 712, 713, 714, 715, 716, 717, 718
	pod := newGuardPod(t)
	pod.addLauncher(exe, 0)
	pod.add(
		guardProcess{pid: roleInit, ppid: launcher, exe: exe, args: []string{"legion", "launcher", "role-init", "--role", "tester"}, ns: testerNamespace},
		guardProcess{pid: shim, ppid: roleInit, exe: exe, args: []string{"legion", "worker-shim", "--connect", "tcp://daemon"}, ns: testerNamespace},
		guardProcess{pid: agent, ppid: shim, exe: omp, args: []string{omp, "--extension", "/opt/legion/pi-envoy"}, ns: testerNamespace, anon: 2 * guardGiB},
		guardProcess{pid: broker, ppid: agent, exe: omp, args: []string{omp, "__omp_worker_daemon_broker"}, ns: testerNamespace},
		guardProcess{pid: mux, ppid: broker, exe: omp, args: []string{omp, "__omp_worker_lsp_mux"}, ns: testerNamespace},
		guardProcess{pid: gopls, ppid: mux, exe: "/usr/local/bin/gopls", args: []string{"/usr/local/bin/gopls", "serve"}, ns: testerNamespace},
		guardProcess{pid: eval, ppid: broker, exe: omp, args: []string{omp, ompEvalKernel}, ns: testerNamespace},
		guardProcess{pid: command, ppid: agent, exe: "/usr/bin/bash", args: []string{"bash", "-c", "make"}, ns: testerNamespace},
		guardProcess{pid: fakeMux, ppid: command, exe: omp, args: []string{omp, "__omp_worker_lsp_mux"}, ns: testerNamespace},
	)
	classifier := newPodClassifier(t.TempDir(), []*manager{{role: "tester", child: &child{pid: roleInit}}}, &pidGuard{}, guardSelf)
	classes := classifier.classify(scanTable(t, pod))
	for _, tc := range []struct {
		pid       int
		protected bool
		what      string
	}{
		{agent, true, "Oh My Pi, the shim's child"},
		{broker, true, "the broker helper the agent started"},
		{mux, true, "the LSP multiplexer helper the broker started"},
		{gopls, false, "the language server the multiplexer runs"},
		{eval, false, "an eval kernel a helper started"},
		{command, false, "a command the agent started"},
		{fakeMux, false, "a helper's name under the agent's command"},
	} {
		if got := classes[tc.pid].Protected; got != tc.protected {
			t.Errorf("%s (pid %d): protected = %v, want %v", tc.what, tc.pid, got, tc.protected)
		}
	}
}

func TestTheClassifiersBuiltWithNoSelfProtectTheTestProcessAsTheLauncher(t *testing.T) {
	t.Parallel()
	exe := launcherExe(t)
	launcher, command := os.Getpid(), guardSelf+1
	pod := newGuardPod(t)
	pod.add(
		guardProcess{pid: launcher, exe: exe, args: []string{"legion", "launcher"}},
		guardProcess{pid: command, ppid: launcher, exe: "/usr/bin/bash", args: []string{"bash", "-c", "make"}},
	)
	table := scanTable(t, pod)
	for _, tc := range []struct {
		name     string
		classify func(*memoryguard.Table) map[int]memoryguard.Class
	}{
		{"the pod classifier", newPodClassifier(t.TempDir(), nil, &pidGuard{}, 0).classify},
	} {
		classes := tc.classify(table)
		if !classes[launcher].Protected {
			t.Errorf("%s, built with no self: the launcher, the test process %d, is not protected", tc.name, launcher)
		}
		if classes[command].Protected {
			t.Errorf("%s, built with no self: the launcher's command %d is protected", tc.name, command)
		}
	}
}

func TestMemoryGuardMayEndTheCodeGraphWarmUp(t *testing.T) {
	t.Parallel()
	exe := launcherExe(t)
	launcher := guardSelf
	const omp = "/opt/omp/bin/omp"
	const node = "/opt/codegraph/node"
	const script = "/opt/codegraph/bin/codegraph"
	const codegraphJS = "/opt/codegraph/lib/dist/bin/codegraph.js"
	const python = "/usr/bin/python3.13"
	const lockHelper = "/opt/codegraph/libexec/codegraph-build-lock.py"
	const cli = "/opt/codegraph/libexec/codegraph"
	const (
		testerInit, testerShim, testerAgent, testerHelper, warmUp, warmUpGit  = 730, 731, 732, 733, 734, 735
		testerRenewer, warmUpGitChild, agentCodegraph, agentCodegraphNode     = 736, 737, 738, 739
		reviewerInit, reviewerShim, reviewerAgent, warmUpShell                = 740, 741, 742, 743
		copyBuild, copyBuildNode, copyBuildGit, workingCopy, startingBuild    = 744, 745, 746, 747, 748
		checkerInit, checkerShim, checkerAgent                                = 750, 751, 752
		lockedWarmUp, lockedWarmUpNode, agentLocked, shimPython, scriptPython = 753, 754, 755, 756, 757
		checkerNamespace                                                      = "pid:[4026532300]"
	)
	pod := newGuardPod(t)
	pod.addLauncher(exe, 0)
	pod.add(
		guardProcess{pid: testerInit, ppid: launcher, exe: exe, args: []string{"legion", "launcher", "role-init", "--role", "tester"}, ns: testerNamespace},
		guardProcess{pid: testerShim, ppid: testerInit, exe: exe, args: []string{"legion", "worker-shim", "--connect", "tcp://daemon"}, ns: testerNamespace},
		guardProcess{pid: testerAgent, ppid: testerShim, exe: omp, args: []string{omp, "--extension", "/opt/omp-plugins/node_modules/@bopstack/pi-codegraph"}, ns: testerNamespace, anon: 3 * guardGiB},
		guardProcess{pid: testerHelper, ppid: testerAgent, exe: omp, args: []string{omp, "__omp_worker_daemon_broker"}, ns: testerNamespace},
		guardProcess{pid: testerRenewer, ppid: testerShim, exe: "/usr/local/bin/agent-secrets", args: []string{"agent-secrets", "renew"}, ns: testerNamespace},
		guardProcess{pid: warmUp, ppid: testerShim, exe: node, args: []string{node, "--liftoff-only", "--disable-warning=ExperimentalWarning", codegraphJS, "index"}, ns: testerNamespace, anon: 523 * guardMiB},
		guardProcess{pid: warmUpGit, ppid: warmUp, exe: "/usr/bin/git", args: []string{"git", "ls-files"}, ns: testerNamespace},
		guardProcess{pid: warmUpGitChild, ppid: warmUpGit, exe: "/usr/bin/git", args: []string{"git", "submodule--helper"}, ns: testerNamespace},
		// The image's codegraph execs its lock helper for init and index, and the helper runs the CLI as its child.
		guardProcess{pid: lockedWarmUp, ppid: testerShim, exe: python, args: []string{"python3", "-I", lockHelper, cli, "init", "-i"}, ns: testerNamespace},
		guardProcess{pid: lockedWarmUpNode, ppid: lockedWarmUp, exe: node, args: []string{node, "--liftoff-only", codegraphJS, "init", "-i"}, ns: testerNamespace, anon: 400 * guardMiB},
		guardProcess{pid: agentLocked, ppid: testerAgent, exe: python, args: []string{"python3", "-I", lockHelper, cli, "index"}, ns: testerNamespace},
		// CONTROL: a python program of the shim's that names the helper only as a later argument.
		guardProcess{pid: shimPython, ppid: testerShim, exe: python, args: []string{"python3", "-I", "/opt/legion/bin/tool.py", lockHelper}, ns: testerNamespace},
		// CONTROL: a python program that names the helper right after its own script, with no -I.
		guardProcess{pid: scriptPython, ppid: testerShim, exe: python, args: []string{"python3", "/opt/legion/bin/tool.py", lockHelper}, ns: testerNamespace},
		guardProcess{pid: agentCodegraph, ppid: testerAgent, exe: "/usr/bin/dash", args: []string{"/bin/sh", script, "query", "Guard"}, ns: testerNamespace},
		guardProcess{pid: agentCodegraphNode, ppid: testerAgent, exe: node, args: []string{node, "--liftoff-only", codegraphJS, "query", "Guard"}, ns: testerNamespace, anon: 200 * guardMiB},
		guardProcess{pid: reviewerInit, ppid: launcher, exe: exe, args: []string{"legion", "launcher", "role-init", "--role", "reviewer"}, ns: reviewerNamespace},
		guardProcess{pid: reviewerShim, ppid: reviewerInit, exe: exe, args: []string{"legion", "worker-shim", "--connect", "tcp://daemon"}, ns: reviewerNamespace},
		guardProcess{pid: reviewerAgent, ppid: reviewerShim, exe: omp, args: []string{omp, "--mode", "rpc"}, ns: reviewerNamespace, anon: guardGiB},
		guardProcess{pid: warmUpShell, ppid: reviewerShim, exe: "/usr/bin/dash", args: []string{"/bin/sh", script, "init", "-i"}, ns: reviewerNamespace},
		guardProcess{pid: copyBuild, ppid: reviewerInit, exe: exe, args: []string{exe, "worker-shim", "host", "warm-codegraph-pod-run", "/legion/workspaces/acme/widgets/legion-209.d"}, ns: reviewerNamespace},
		guardProcess{pid: copyBuildNode, ppid: copyBuild, exe: node, args: []string{node, "--liftoff-only", codegraphJS, "init", "-i"}, ns: reviewerNamespace, anon: 300 * guardMiB},
		guardProcess{pid: copyBuildGit, ppid: copyBuildNode, exe: "/usr/bin/git", args: []string{"git", "ls-files"}, ns: reviewerNamespace},
		guardProcess{pid: workingCopy, ppid: testerAgent, exe: exe, args: []string{"legion", "working-copy", "--branch", "legion/LEGION-209.e"}, ns: testerNamespace},
		guardProcess{pid: startingBuild, ppid: workingCopy, exe: exe, args: []string{exe, "worker-shim", "host", "warm-codegraph-pod-run", "/legion/workspaces/acme/widgets/legion-209.e"}, ns: testerNamespace},
		guardProcess{pid: checkerInit, ppid: launcher, exe: exe, args: []string{"legion", "launcher", "role-init", "--role", "checker"}, ns: checkerNamespace},
		guardProcess{pid: checkerShim, ppid: checkerInit, exe: exe, args: []string{"legion", "worker-shim", "--connect", "tcp://daemon"}, ns: checkerNamespace},
		guardProcess{pid: checkerAgent, ppid: checkerShim, exe: omp, args: []string{omp, "--extension", "/opt/omp-plugins/envoy", "--extension", "/opt/omp-plugins/legion", "--model", "x/codegraph.js", "--mode", "rpc"}, ns: checkerNamespace, anon: guardGiB},
	)
	managers := []*manager{{role: "tester", child: &child{pid: testerInit}}, {role: "reviewer", child: &child{pid: reviewerInit}}, {role: "checker", child: &child{pid: checkerInit}}}
	classes := newPodClassifier(t.TempDir(), managers, &pidGuard{}, guardSelf).classify(scanTable(t, pod))
	for _, tc := range []struct {
		pid  int
		want memoryguard.Class
		what string
	}{
		{testerAgent, memoryguard.Class{Role: "tester", Protected: true, Session: true}, "Oh My Pi, whose arguments name the CodeGraph plugin"},
		{testerHelper, memoryguard.Class{Role: "tester", Protected: true}, "an Oh My Pi helper"},
		{testerRenewer, memoryguard.Class{Role: "tester", Protected: true, Session: true}, "the secrets renewer, the shim's child"},
		{warmUp, memoryguard.Class{Role: "tester", Session: true, WarmUp: warmUp}, "the warm-up, node on codegraph.js"},
		{warmUpGit, memoryguard.Class{Role: "tester", WarmUp: warmUp}, "a process the warm-up started"},
		{warmUpGitChild, memoryguard.Class{Role: "tester", WarmUp: warmUp}, "a grandchild of the warm-up"},
		{agentCodegraph, memoryguard.Class{Role: "tester"}, "the agent's own codegraph command"},
		{agentCodegraphNode, memoryguard.Class{Role: "tester"}, "the agent's own node command on codegraph.js"},
		{lockedWarmUp, memoryguard.Class{Role: "tester", Session: true, WarmUp: lockedWarmUp}, "the warm-up, the image's codegraph lock helper"},
		{lockedWarmUpNode, memoryguard.Class{Role: "tester", WarmUp: lockedWarmUp}, "the CLI that the warm-up's lock helper runs"},
		{agentLocked, memoryguard.Class{Role: "tester"}, "the agent's own codegraph index, through the lock helper"},
		{shimPython, memoryguard.Class{Role: "tester", Protected: true, Session: true}, "CONTROL: a python program that names the helper only after its own script"},
		{scriptPython, memoryguard.Class{Role: "tester", Protected: true, Session: true}, "CONTROL: a python program that names the helper right after its own script"},
		{reviewerAgent, memoryguard.Class{Role: "reviewer", Protected: true, Session: true}, "the reviewer's Oh My Pi"},
		{warmUpShell, memoryguard.Class{Role: "reviewer", Session: true, WarmUp: warmUpShell}, "the warm-up, the codegraph script under its shell"},
		{copyBuild, memoryguard.Class{Role: "reviewer", WarmUp: copyBuild}, "a task's working copy's build that the reviewer's role-init took over, a set of its own"},
		{copyBuildNode, memoryguard.Class{Role: "reviewer", WarmUp: copyBuild}, "that build's codegraph"},
		{copyBuildGit, memoryguard.Class{Role: "reviewer", WarmUp: copyBuild}, "a process that build's codegraph started"},
		{workingCopy, memoryguard.Class{Role: "tester"}, "the tester's legion working-copy, which started a build"},
		{startingBuild, memoryguard.Class{Role: "tester", WarmUp: startingBuild}, "a build still under the legion working-copy that started it"},
		{checkerAgent, memoryguard.Class{Role: "checker", Protected: true, Session: true}, "Oh My Pi started on the model x/codegraph.js"},
	} {
		if got := classes[tc.pid]; got != tc.want {
			t.Errorf("%s (pid %d): %+v, want %+v", tc.what, tc.pid, got, tc.want)
		}
	}
}

func TestMemoryGuardGivesEachProcessItsRoleByAncestorThenByNamespace(t *testing.T) {
	t.Parallel()
	pod, classifier := podTree(t)
	classes := classifier.classify(scanTable(t, pod))
	for _, tc := range []struct {
		pid  int
		role string
		what string
	}{
		{guardSelf, "", "the launcher"},
		{treeHeldScript, "", "the script the launcher holds"},
		{treePostmaster, "", "the test database"},
		{treeExecChild, "", "what a kubectl exec ran"},
		{treeTesterInit, "tester", "the tester's role-init"},
		{treeTesterOmp, "tester", "the tester's agent"},
		{treeTesterTest, "tester", "a command under the tester's agent"},
		{treeTesterOrphanShim, "tester", "an orphan the tester's role-init adopted"},
		{treeTesterSandbox, "tester", "a PID namespace of its own under the tester's role-init, by its ancestor"},
		{treeTesterSandboxChild, "tester", "a process in that namespace, by its ancestor"},
		{treeTesterReparented, "tester", "a process reparented out of the tester's subtree, by its namespace"},
		{treeReviewerInit, "reviewer", "the reviewer's role-init"},
		{treeReviewerMCP, "reviewer", "the reviewer's MCP server"},
		{treeReviewerFakeMCP, "reviewer", "a command under the reviewer's claude"},
		{treeReviewerCrossed, "reviewer", "a process whose ancestor and namespace disagree, by its ancestor"},
	} {
		if got := classes[tc.pid].Role; got != tc.role {
			t.Errorf("%s (pid %d): role = %q, want %q", tc.what, tc.pid, got, tc.role)
		}
	}
}

func TestMemoryGuardGivesNoRoleByAPIDNamespaceTheLauncherShares(t *testing.T) {
	t.Parallel()
	exe := launcherExe(t)
	launcher := guardSelf
	const omp = "/opt/omp/bin/omp"
	const (
		testerInit, testerShim, testerAgent, testerCommand, testerSandbox = 860, 861, 862, 863, 864
		reviewerInit, reviewerShim, reviewerAgent, reviewerCommand        = 870, 871, 872, 873
		execShell, execChild, adopted                                     = 880, 881, 882
	)
	pod := newGuardPod(t)
	pod.addLauncher(exe, 0)
	pod.add(
		guardProcess{pid: testerInit, ppid: launcher, exe: exe, args: []string{"legion", "launcher", "role-init", "--microvm", "--role", "tester"}},
		guardProcess{pid: testerShim, ppid: testerInit, exe: exe, args: []string{"legion", "worker-shim", "--connect", "tcp://daemon"}},
		guardProcess{pid: testerAgent, ppid: testerShim, exe: omp, args: []string{omp, "--mode", "rpc"}, anon: 2 * guardGiB},
		guardProcess{pid: testerCommand, ppid: testerAgent, exe: "/usr/bin/bash", args: []string{"bash", "-c", "go test ./..."}},
		guardProcess{pid: testerSandbox, ppid: testerCommand, exe: "/opt/chrome/chrome", args: []string{"chrome", "--type=zygote"}, ns: sandboxNamespace},
		guardProcess{pid: reviewerInit, ppid: launcher, exe: exe, args: []string{"legion", "launcher", "role-init", "--microvm", "--role", "reviewer"}},
		guardProcess{pid: reviewerShim, ppid: reviewerInit, exe: exe, args: []string{"legion", "worker-shim", "--connect", "tcp://daemon"}},
		guardProcess{pid: reviewerAgent, ppid: reviewerShim, exe: omp, args: []string{omp, "--mode", "rpc"}, anon: guardGiB},
		guardProcess{pid: reviewerCommand, ppid: reviewerAgent, exe: "/usr/bin/bash", args: []string{"bash", "-c", "npm test"}},
		guardProcess{pid: execShell, ppid: launcher, exe: "/usr/bin/bash", args: []string{"bash"}},
		guardProcess{pid: execChild, ppid: execShell, exe: "/usr/bin/python3.13", args: []string{"python3", "big.py"}},
		guardProcess{pid: adopted, ppid: launcher, exe: "/usr/bin/sleep", args: []string{"sleep", "600"}},
	)
	managers := []*manager{{role: "tester", child: &child{pid: testerInit}}, {role: "reviewer", child: &child{pid: reviewerInit}}}
	classes := newPodClassifier(t.TempDir(), managers, &pidGuard{}, guardSelf).classify(scanTable(t, pod))
	for _, tc := range []struct {
		pid  int
		role string
		what string
	}{
		{launcher, "", "the launcher"},
		{execShell, "", "a shell a kubectl exec started"},
		{execChild, "", "what that shell ran"},
		{adopted, "", "an orphan the launcher adopted as the container's PID 1"},
		{testerInit, "tester", "the tester's role-init"},
		{testerAgent, "tester", "the tester's agent"},
		{testerCommand, "tester", "a command under the tester's agent"},
		{testerSandbox, "tester", "a PID namespace of its own under the tester's role-init, by its ancestor"},
		{reviewerInit, "reviewer", "the reviewer's role-init"},
		{reviewerCommand, "reviewer", "a command under the reviewer's agent"},
	} {
		if got := classes[tc.pid].Role; got != tc.role {
			t.Errorf("%s (pid %d): role = %q, want %q", tc.what, tc.pid, got, tc.role)
		}
	}
}

func TestMemoryGuardSparesTheAgentAndEndsItsCommand(t *testing.T) {
	t.Parallel()
	exe := launcherExe(t)
	launcher := guardSelf
	const roleInit, shim, agent, command, test = 300, 301, 302, 303, 304
	pod := newGuardPod(t)
	pod.addLauncher(exe, 50*guardMiB)
	pod.add(
		guardProcess{pid: roleInit, ppid: launcher, exe: exe, args: []string{"legion", "launcher", "role-init"}, ns: testerNamespace},
		guardProcess{pid: shim, ppid: roleInit, exe: exe, args: []string{"legion", "worker-shim"}, ns: testerNamespace, anon: 30 * guardMiB},
		guardProcess{pid: agent, ppid: shim, exe: "/usr/local/bin/omp", args: []string{"omp", "--mode", "rpc"}, ns: testerNamespace, anon: 2 * guardGiB},
		guardProcess{pid: command, ppid: agent, exe: "/usr/bin/bash", args: []string{"bash", "-c", "go test ./..."}, ns: testerNamespace, anon: 8 * guardMiB},
		guardProcess{pid: test, ppid: command, exe: "/tmp/go-build1/b001/x.test", args: []string{"/tmp/go-build1/b001/x.test", "-test.v"}, ns: testerNamespace, anon: 600 * guardMiB},
	)
	pod.setAnon(guardHigh)
	rig := useGuardPod(t, pod, nil)
	log := &roleLog{stderr: &lockedBuffer{}}
	_, own := log.writers("tester")
	tester := &manager{role: "tester", log: log, stderr: own, child: &child{pid: roleInit}}
	ctx, cancel := context.WithCancel(context.Background())
	done := serveMemoryGuard(ctx, launcherFor(t, Config{RolesDir: t.TempDir(), selfPID: guardSelf}), []*manager{tester}, &pidGuard{})
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(cleanupBound(t)):
			t.Error("the memory guard did not return after its context ended")
		}
	})
	rig.started()
	if kills := rig.signal.kills(); !slices.Equal(kills, []int{test}) {
		t.Fatalf("the guard killed %v, want the agent's command %d alone and never the agent %d; its log:\n%s", kills, test, agent, rig.log())
	}
	tester.mu.Lock()
	waiting := slices.Clone(tester.memoryKills)
	tester.mu.Unlock()
	if len(waiting) != 1 || waiting[0].PID != test || waiting[0].Sequence != 1 || waiting[0].Guard != rig.id() {
		t.Fatalf("the tester's manager holds %+v, want the one report of pid %d by guard %s", waiting, test, rig.id())
	}
}

func memoryGuardAck(act, floor, wait, interval int) shimwire.LauncherHelloAck {
	return shimwire.LauncherHelloAck{MemoryGuard: &shimwire.LauncherMemoryGuard{
		ActPercent: act, FloorPercent: floor, WaitSeconds: wait, IntervalMilliseconds: interval,
	}}
}

func defaultsAck() shimwire.LauncherHelloAck {
	return memoryGuardAck(shimwire.MemoryGuardIssueActDefault, shimwire.MemoryGuardFloorDefault,
		shimwire.MemoryGuardWaitDefault, shimwire.MemoryGuardIntervalDefault)
}

func controllerDefaultsAck() shimwire.LauncherHelloAck {
	return memoryGuardAck(shimwire.MemoryGuardControllerActDefault, shimwire.MemoryGuardFloorDefault,
		shimwire.MemoryGuardControllerWaitDefault, shimwire.MemoryGuardIntervalDefault)
}

func guardLines(log *lockedBuffer, what string) []string {
	var lines []string
	for _, line := range strings.Split(log.String(), "\n") {
		if strings.HasPrefix(line, "launcher: memory guard: "+what) {
			lines = append(lines, line)
		}
	}
	return lines
}

func TestMemoryGuardRunsAtTheDefaultsUntilAnAcknowledgementsSettings(t *testing.T) {
	t.Parallel()
	const early, held = 400, 401
	pod := newGuardPod(t)
	pod.add(
		guardProcess{pid: early, ppid: 1, exe: "/usr/bin/python3.13", args: []string{"python3", "early.py"}, anon: 900 * guardMiB},
		guardProcess{pid: held, ppid: 1, exe: "/usr/bin/python3.13", args: []string{"python3", "held.py"}, anon: 800 * guardMiB},
	)
	rig := useGuardPod(t, pod, nil)
	asked := askedGuard(t)
	f := newFleetDialedOf(t, Config{StopGrace: 2 * time.Second, selfPID: guardSelf}, "tester", "reviewer")
	rig.started()
	if cfg := asked(); cfg.Start != memoryguard.Defaults() || !cfg.IssuePod {
		t.Fatalf("the issue pod's launcher built its guard to start at %+v, as an issue pod's %t; want the defaults %+v, as an issue pod's", cfg.Start, cfg.IssuePod, memoryguard.Defaults())
	}
	want := fmt.Sprintf("launcher: memory guard: started act_percent=75 floor_percent=10 wait=5s interval=100ms limit=%d reading=%d", guardLimit, guardLow)
	if got := guardLines(f.stderr, "started "); !slices.Equal(got, []string{want}) {
		t.Fatalf("the guard's start lines are %q, want %q", got, want)
	}
	pod.setAnon(guardLimit / 100 * 74)
	rig.tick()
	if kills := rig.signal.kills(); len(kills) != 0 {
		t.Fatalf("before any acknowledgement the guard killed %v at 74%% of the limit, want nothing below the defaults' mark; its log:\n%s", kills, rig.log())
	}
	pod.setAnon(guardLimit / 100 * 76)
	rig.tick()
	if kills := rig.signal.kills(); !slices.Equal(kills, []int{early}) {
		t.Fatalf("before any acknowledgement the guard killed %v at 76%% of the limit, want %d by the defaults; its log:\n%s", kills, early, rig.log())
	}
	pod.setAnon(guardLow)
	rig.tick()

	f.role("tester").acknowledgeWith(memoryGuardAck(90, 20, 7, 250))
	first := "launcher: memory guard: settings act_percent=90 floor_percent=20 wait=7s interval=250ms"
	if got := guardLines(f.stderr, "settings "); !slices.Equal(got, []string{first}) {
		t.Fatalf("after the tester's acknowledgement the guard's settings lines are %q, want %q", got, first)
	}
	pod.setAnon(guardLimit / 100 * 88)
	rig.tick()
	if kills := rig.signal.kills(); !slices.Equal(kills, []int{early}) {
		t.Fatalf("at an act share of 90%% the guard killed %v at 88%% of the limit, want nothing more; its log:\n%s", kills, rig.log())
	}

	f.role("reviewer").acknowledgeWith(memoryGuardAck(60, 5, 3, 500))
	second := "launcher: memory guard: settings act_percent=60 floor_percent=5 wait=3s interval=500ms"
	if got := guardLines(f.stderr, "settings "); !slices.Equal(got, []string{first, second}) {
		t.Fatalf("after the reviewer's acknowledgement the guard's settings lines are %q, want %q", got, []string{first, second})
	}
	rig.tick()
	if kills := rig.signal.kills(); !slices.Equal(kills, []int{early, held}) {
		t.Fatalf("at an act share of 60%% the guard killed %v at 88%% of the limit, want %d next; its log:\n%s", kills, held, rig.log())
	}
	if got := guardLines(f.stderr, "started "); len(got) != 1 {
		t.Fatalf("the guard logged %q, want its one start line and no other", got)
	}
}

func TestMemoryGuardRunsOnlyInTheContainersFirstProcess(t *testing.T) {
	t.Parallel()
	useContainerInit(t, false)
	noGuard(t, "a launcher that is not the container's first process built a memory guard")
	f := newFleetDialedOf(t, Config{StopGrace: 2 * time.Second}, "tester", "reviewer")
	f.role("tester").acknowledgeWith(memoryGuardAck(90, 20, 7, 250))
	f.role("reviewer").acknowledgeWith(defaultsAck())
	want := fmt.Sprintf("launcher: memory guard: off reason=the launcher is pid %d, not the container's first process, so it neither sees nor owns every process of the container",
		os.Getpid())
	if got := guardLines(f.stderr, ""); !slices.Equal(got, []string{want}) {
		t.Fatalf("the launcher's memory guard lines are %q, want %q alone", got, want)
	}

	log := &roleLog{stderr: &lockedBuffer{}}
	managers := []*manager{{role: "tester", log: log}, {role: "reviewer", log: log}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	select {
	case <-serveMemoryGuard(ctx, launcherFor(t, Config{RolesDir: t.TempDir()}), managers, &pidGuard{}):
	default:
		t.Fatal("serveMemoryGuard left something running in a launcher that runs no guard")
	}
	for _, m := range managers {
		if m.memoryGuard != nil || m.memoryWake != nil {
			t.Fatalf("the %s's manager holds the guard %v and the wake %v, want neither", m.role, m.memoryGuard, m.memoryWake)
		}
	}
}

func TestMemoryGuardAndTheGitLockSweepRunOnlyInTheContainersFirstProcess(t *testing.T) {
	t.Parallel()
	useContainerInit(t, false)
	noGuard(t, "a launcher that is not the container's first process built a memory guard")
	c := newLockClone(t)
	stale := c.lock("index.lock", "stale", time.Hour)
	useLauncherWorkDir(t, c.dir)
	f := newFleet(t, 2*time.Second, "tester", "reviewer")
	guardOff := fmt.Sprintf("launcher: memory guard: off reason=the launcher is pid %d, not the container's first process, so it neither sees nor owns every process of the container",
		os.Getpid())
	if got := guardLines(f.stderr, ""); !slices.Equal(got, []string{guardOff}) {
		t.Fatalf("the launcher's memory guard lines are %q, want %q alone", got, guardOff)
	}
	sweepOff := fmt.Sprintf("launcher: git lock sweep: off reason=the launcher is pid %d, not the container's first process, so it cannot see every process that may hold a lock",
		os.Getpid())
	var sweepLines []string
	for _, line := range strings.Split(f.stderr.String(), "\n") {
		if strings.Contains(line, "git lock") {
			sweepLines = append(sweepLines, line)
		}
	}
	if !slices.Equal(sweepLines, []string{sweepOff}) {
		t.Fatalf("the launcher's git lock sweep lines are %q, want %q alone", sweepLines, sweepOff)
	}
	if swept(stale) {
		t.Fatalf("a launcher that is not the container's first process removed %s; its log:\n%s", stale, f.stderr.String())
	}

	log := &roleLog{stderr: &lockedBuffer{}}
	cfg := launcherFor(t, Config{})
	managers := []*manager{{cfg: cfg, role: "tester", log: log}, {cfg: cfg, role: "reviewer", log: log}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	select {
	case <-serveGitLockSweep(ctx, managers):
	default:
		t.Fatal("serveGitLockSweep left something running in a launcher that runs no sweep")
	}
	for _, m := range managers {
		if m.gitLocks != nil {
			t.Fatalf("the %s's manager holds the sweep %v, want none", m.role, m.gitLocks)
		}
	}
}

func (g *roleConn) nextMemoryKill() shimwire.LauncherMemoryKill {
	g.t.Helper()
	for {
		switch frame := g.next().(type) {
		case shimwire.LauncherState:
		case shimwire.LauncherMemoryKill:
			return frame
		default:
			g.t.Fatalf("the launcher sent %#v, want a launcher_memory_kill", frame)
		}
	}
}

func (g *roleConn) noMemoryKill(what string) {
	g.t.Helper()
	g.send(shimwire.LauncherStop{ID: "no-report-" + strconv.FormatInt(time.Now().UnixNano(), 10), Generation: 1, GraceMs: 1000})
	for {
		switch frame := g.next().(type) {
		case shimwire.LauncherState:
		case shimwire.LauncherStopResult:
			return
		case shimwire.LauncherMemoryKill:
			g.t.Fatalf("%s: the launcher sent the report %+v", what, frame)
		default:
			g.t.Fatalf("%s: the launcher sent %#v, want the stop's answer", what, frame)
		}
	}
}

func TestMemoryGuardReportsAKillOnTheConnectionOfTheProcesssRoleAlone(t *testing.T) {
	t.Parallel()
	const none, testers, reviewers = 700, 701, 702
	pod := newGuardPod(t)
	pod.add(
		guardProcess{pid: none, ppid: 1, exe: "/usr/bin/python3.13", args: []string{"python3", "outside.py"}, anon: 900 * guardMiB},
		guardProcess{pid: testers, ppid: 1, exe: "/usr/bin/python3.13", args: []string{"python3", "grow.py", "--tester"}, anon: 800 * guardMiB},
		guardProcess{pid: reviewers, ppid: 1, exe: "/usr/bin/python3.13", args: []string{"python3", "grow.py", "--reviewer"}, anon: 700 * guardMiB},
	)
	rig := useGuardPod(t, pod, map[int]string{testers: "tester", reviewers: "reviewer"})
	f := newFleetDialedOf(t, Config{StopGrace: 2 * time.Second, selfPID: guardSelf}, "tester", "reviewer")
	rig.started()
	for _, role := range []string{"tester", "reviewer"} {
		f.role(role).acknowledgeWith(defaultsAck())
	}
	rig.kill(none)
	rig.kill(testers)
	rig.kill(reviewers)

	at := rig.clock.Now()
	report := f.role("tester").nextMemoryKill()
	want := shimwire.LauncherMemoryKill{
		Guard: rig.id(), Sequence: 2, PID: testers, Executable: "python3.13", SizeBytes: 800 * guardMiB,
		ReadingBytes: guardHigh, CounterBytes: guardCounter, LimitBytes: guardLimit,
	}
	if report.At.IsZero() || report.At.After(at) {
		t.Fatalf("the tester's report is at %s, want the guard's clock at its kill, no later than %s", report.At, at)
	}
	report.At = time.Time{}
	if report != want {
		t.Fatalf("the tester's report is %+v, want %+v", report, want)
	}
	if err := report.Validate(); err != nil {
		t.Fatal(err)
	}
	if report := f.role("reviewer").nextMemoryKill(); report.PID != reviewers || report.Sequence != 3 || report.Guard != rig.id() {
		t.Fatalf("the reviewer's report is %+v, want its own process %d, the guard's third kill", report, reviewers)
	}
	for _, role := range []string{"tester", "reviewer"} {
		f.role(role).noMemoryKill("after its own report the " + role + "'s connection")
	}
}

func (f *fleet) dropConnection(role string) {
	f.t.Helper()
	ended := func() int { return strings.Count(f.stderr.String(), role+": launcher: daemon connection: ") }
	before := ended()
	_ = f.role(role).conn.Close()
	if !testwait.Holds(testwait.Remaining(f.t), testwait.Poll, func() bool { return ended() > before }) {
		f.t.Fatalf("the launcher never saw the %s's connection end; its log: %s", role, f.stderr.String())
	}
}

func TestMemoryGuardHoldsAReportWhileTheConnectionIsDown(t *testing.T) {
	t.Parallel()
	const sent, dropped = 800, 801
	pod := newGuardPod(t)
	pod.add(
		guardProcess{pid: sent, ppid: 1, exe: "/usr/bin/python3.13", args: []string{"python3", "sent.py"}, anon: 900 * guardMiB},
		guardProcess{pid: dropped, ppid: 1, exe: "/usr/bin/python3.13", args: []string{"python3", "dropped.py"}, anon: 800 * guardMiB},
	)
	rig := useGuardPod(t, pod, map[int]string{sent: "tester", dropped: "tester"})
	f := newFleetDialedOf(t, Config{StopGrace: 2 * time.Second, selfPID: guardSelf}, "tester")
	rig.started()
	f.role("tester").acknowledgeWith(defaultsAck())

	f.dropConnection("tester")
	rig.kill(sent)
	again := acceptRole(t, f.listener)
	f.conns["tester"] = again
	again.acknowledgeWith(defaultsAck())
	if report := again.nextMemoryKill(); report.PID != sent || report.Sequence != 1 || report.Guard != rig.id() {
		t.Fatalf("the next connection's report is %+v, want the one made while it was down, pid %d", report, sent)
	}
	again.noMemoryKill("after the report that waited for it, the next connection")

	f.dropConnection("tester")
	rig.kill(dropped)
	older := acceptRole(t, f.listener)
	f.conns["tester"] = older
	older.acknowledgeWith(shimwire.LauncherHelloAck{})
	older.noMemoryKill("a connection whose acknowledgement carries no settings")
	line := fmt.Sprintf("tester: launcher: memory guard: report dropped sequence=2 pid=%d reason=this connection's acknowledgement carries no memory guard settings", dropped)
	if !strings.Contains(f.stderr.String(), line) {
		t.Fatalf("the launcher logged %s, want the line %q", f.stderr.String(), line)
	}
}

func TestMemoryGuardKeepsThirtyTwoWaitingReportsAndDropsTheOldest(t *testing.T) {
	t.Parallel()
	const first = 900
	kills := maxWaitingMemoryKills + 1
	roles := map[int]string{}
	for i := range kills {
		roles[first+i] = "tester"
	}
	pod := newGuardPod(t)
	rig := useGuardPod(t, pod, roles)
	f := newFleetDialedOf(t, Config{StopGrace: 2 * time.Second, selfPID: guardSelf}, "tester")
	rig.started()
	f.role("tester").acknowledgeWith(defaultsAck())

	f.dropConnection("tester")
	for i := range kills {
		pid := first + i
		pod.add(guardProcess{pid: pid, ppid: 1, exe: "/usr/bin/python3.13", args: []string{"python3", "grow.py", strconv.Itoa(i)}, anon: 600 * guardMiB})
		rig.kill(pid)
	}
	line := fmt.Sprintf("tester: launcher: memory guard: report dropped sequence=1 pid=%d reason=%d reports already wait for a connection", first, maxWaitingMemoryKills)
	if !strings.Contains(f.stderr.String(), line) {
		t.Fatalf("the launcher logged %s, want the line %q", f.stderr.String(), line)
	}
	again := acceptRole(t, f.listener)
	f.conns["tester"] = again
	again.acknowledgeWith(defaultsAck())
	for sequence := uint64(2); sequence <= uint64(kills); sequence++ {
		if report := again.nextMemoryKill(); report.Sequence != sequence || report.PID != first+int(sequence)-1 {
			t.Fatalf("the next connection's report is %+v, want sequence %d of pid %d", report, sequence, first+int(sequence)-1)
		}
	}
	again.noMemoryKill("after the 32 reports that waited for it, the next connection")
}

type heldConn struct {
	writing, release chan struct{}
	first            sync.Once
	out              lockedBuffer
}

func (c *heldConn) Write(p []byte) (int, error) {
	c.first.Do(func() {
		close(c.writing)
		<-c.release
	})
	return c.out.Write(p)
}

func TestMemoryGuardDropsTheNextOldestWhileTheOldestIsBeingWritten(t *testing.T) {
	t.Parallel()
	const first = 900
	report := func(sequence int) shimwire.LauncherMemoryKill {
		return shimwire.LauncherMemoryKill{Guard: "0123456789abcdef", Sequence: uint64(sequence), PID: first + sequence - 1,
			Executable: "python3", SizeBytes: 600 * guardMiB, ReadingBytes: 3500 * guardMiB, LimitBytes: 4096 * guardMiB, At: time.Now()}
	}
	stderr := &lockedBuffer{}
	m := &manager{role: "tester", stderr: stderr}
	for sequence := 1; sequence <= maxWaitingMemoryKills; sequence++ {
		m.queueMemoryKill(report(sequence))
	}
	conn := &heldConn{writing: make(chan struct{}), release: make(chan struct{})}
	sent := make(chan struct{})
	go func() {
		defer close(sent)
		m.openMemoryReports(shimwire.NewWriter(conn), true, false)
	}()
	release := sync.OnceFunc(func() { close(conn.release) })
	t.Cleanup(func() {
		release()
		select {
		case <-sent:
		case <-time.After(cleanupBound(t)):
			t.Error("the role's sender did not return after the case let its held write go, by the teardown's bound")
		}
	})
	select {
	case <-conn.writing:
	case <-time.After(testwait.Remaining(t)):
		t.Fatal("the role's sender never began to write the oldest report")
	}
	m.queueMemoryKill(report(maxWaitingMemoryKills + 1))
	release()
	select {
	case <-sent:
	case <-time.After(testwait.Remaining(t)):
		t.Fatal("the role's sender never finished writing the waiting reports")
	}

	want := fmt.Sprintf("launcher: memory guard: report dropped sequence=2 pid=%d reason=%d reports already wait for a connection, the most a role keeps",
		first+1, maxWaitingMemoryKills)
	if got := guardLines(stderr, "report dropped"); !slices.Equal(got, []string{want}) {
		t.Fatalf("the dropped lines are %q, want %q alone", got, want)
	}
	wantSequences := []uint64{1}
	for sequence := uint64(3); sequence <= maxWaitingMemoryKills+1; sequence++ {
		wantSequences = append(wantSequences, sequence)
	}
	var sequences []uint64
	for _, line := range strings.Split(strings.TrimSuffix(conn.out.String(), "\n"), "\n") {
		frame, err := shimwire.Decode([]byte(line))
		if err != nil {
			t.Fatalf("the connection carries %q: %v", line, err)
		}
		kill, ok := frame.(shimwire.LauncherMemoryKill)
		if !ok {
			t.Fatalf("the connection carries %#v, want only reports", frame)
		}
		sequences = append(sequences, kill.Sequence)
	}
	if !slices.Equal(sequences, wantSequences) {
		t.Fatalf("the connection carries the reports %v, want %v", sequences, wantSequences)
	}
	m.mu.Lock()
	left := len(m.memoryKills)
	m.mu.Unlock()
	if left != 0 {
		t.Fatalf("%d reports still wait after every write succeeded", left)
	}
}

const (
	ctlHeld = 1500 + iota
	ctlHeldChild
	ctlShim
	ctlOmp
	ctlRenewer
	ctlKeygen
	ctlBroker
	ctlMux
	ctlEval
	ctlKernel
	ctlCommand
	ctlCommandHelper
	ctlOrphan
	ctlExec
	ctlOmpCopy
	ctlStrayShim
	ctlFakeHelper
	ctlRoleInit
)

const controllerOmp = "/opt/omp/bin/omp"

const controllerSecrets = "/usr/local/bin/agent-secrets"

var controllerEndable = []int{ctlEval, ctlKernel, ctlCommand, ctlCommandHelper, ctlOrphan, ctlExec, ctlOmpCopy, ctlStrayShim, ctlFakeHelper}

var ctlOutsideTheRole = []int{guardSelf, ctlHeld, ctlHeldChild, ctlExec, ctlStrayShim}

func controllerTree(t *testing.T, sizes map[int]uint64) *guardPod {
	t.Helper()
	exe := launcherExe(t)
	launcher := guardSelf
	pod := newGuardPod(t)
	pod.addLauncher(exe, sizes[launcher])
	for _, gp := range []guardProcess{
		{pid: ctlHeld, ppid: launcher, exe: "/usr/local/bin/jj", args: []string{"jj", "workspace", "update-stale"}},
		{pid: ctlHeldChild, ppid: ctlHeld, exe: "/usr/bin/git", args: []string{"git", "gc", "--auto"}},
		{pid: ctlRoleInit, ppid: launcher, exe: exe, args: []string{exe, "launcher", RoleInitSubcommand, "--role", "controller"}},
		{pid: ctlShim, ppid: ctlRoleInit, exe: exe, args: []string{"legion", shimArgument, "--connect", "tcp://daemon", "--" + shimwire.AgentSecretsBinFlag, controllerSecrets, "--", controllerOmp}},
		{pid: ctlOmp, ppid: ctlShim, exe: controllerOmp, args: []string{controllerOmp, "--mode", "rpc"}},
		{pid: ctlRenewer, ppid: ctlShim, exe: controllerSecrets, args: []string{"agent-secrets", shimwire.AgentSecretsRenew}},
		{pid: ctlKeygen, ppid: ctlShim, exe: controllerSecrets, args: []string{"agent-secrets", shimwire.AgentSecretsKeygen}},
		{pid: ctlBroker, ppid: ctlOmp, exe: controllerOmp, args: []string{controllerOmp, "__omp_worker_daemon_broker"}},
		{pid: ctlMux, ppid: ctlBroker, exe: controllerOmp, args: []string{controllerOmp, "__omp_worker_lsp_mux"}},
		{pid: ctlEval, ppid: ctlOmp, exe: controllerOmp, args: []string{controllerOmp, ompEvalKernel}},
		{pid: ctlKernel, ppid: ctlOmp, exe: "/usr/bin/python3.13", args: []string{"python3", "-u", "/tmp/omp-python-kernel.py"}},
		{pid: ctlCommand, ppid: ctlOmp, exe: "/usr/bin/bash", args: []string{"bash", "-c", "make -j8"}},
		{pid: ctlCommandHelper, ppid: ctlCommand, exe: controllerOmp, args: []string{controllerOmp, "__omp_worker_lsp_mux"}},
		{pid: ctlOrphan, ppid: ctlRoleInit, exe: "/usr/bin/node", args: []string{"node", "dev-server.js"}},
		{pid: ctlExec, ppid: 0, exe: "/usr/bin/bash", args: []string{"bash"}},
		{pid: ctlOmpCopy, ppid: ctlOmp, exe: "/home/legion/.cache/omp", args: []string{"omp", "__omp_worker_daemon_broker"}},
		{pid: ctlStrayShim, ppid: launcher, exe: exe, args: []string{"legion", shimArgument, "--connect", "tcp://daemon"}},
		{pid: ctlFakeHelper, ppid: ctlOmp, exe: "/usr/local/bin/bun", args: []string{"bun", "__omp_worker_daemon_broker"}},
	} {
		gp.anon = sizes[gp.pid]
		if !slices.Contains(ctlOutsideTheRole, gp.pid) {
			gp.ns = controllerNamespace
		}
		pod.add(gp)
	}
	return pod
}

func controllerManager() (*manager, *lockedBuffer) {
	log := &lockedBuffer{}
	return &manager{role: "controller", stderr: log, log: &roleLog{stdout: log, stderr: log}, child: &child{pid: ctlRoleInit}}, log
}

func serveControllerGuard(t *testing.T, m *manager, pids *pidGuard) {
	t.Helper()
	serveControllerGuardOf(t, Config{Roles: []string{"controller"}, RolesDir: t.TempDir(), selfPID: guardSelf}, m, pids)
}

func serveControllerGuardOf(t *testing.T, cfg Config, m *manager, pids *pidGuard) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := serveMemoryGuard(ctx, launcherFor(t, cfg), []*manager{m}, pids)
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the memory guard's return after its context ended", done)
	})
}

func waitingReports(m *manager) []shimwire.LauncherMemoryKill {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.memoryKills)
}

func guestControllerTree(t *testing.T) *guardPod {
	t.Helper()
	pod := controllerTree(t, nil)
	pod.setSelfScore(0)
	pod.setScore(guardSelf, 0, 0)
	for pid := ctlHeld; pid <= ctlRoleInit; pid++ {
		pod.setScore(pid, 0, 0)
	}
	return pod
}

func askedGuest(t *testing.T) func() memoryguard.GuestConfig {
	t.Helper()
	asked := make(chan memoryguard.GuestConfig, 1)
	wrapGuest(t, func(built func(memoryguard.GuestConfig) *memoryguard.Guest) func(memoryguard.GuestConfig) *memoryguard.Guest {
		return func(cfg memoryguard.GuestConfig) *memoryguard.Guest {
			select {
			case asked <- cfg:
			default:
				t.Error("the launcher built a second guest watch")
			}
			return built(cfg)
		}
	})
	return func() memoryguard.GuestConfig {
		t.Helper()
		select {
		case cfg := <-asked:
			return cfg
		default:
			t.Fatal("the launcher built no guest watch")
			return memoryguard.GuestConfig{}
		}
	}
}

func askedGuard(t *testing.T) func() memoryguard.Config {
	t.Helper()
	asked := make(chan memoryguard.Config, 1)
	wrapMemoryGuard(t, func(built func(memoryguard.Config) *memoryguard.Guard) func(memoryguard.Config) *memoryguard.Guard {
		return func(cfg memoryguard.Config) *memoryguard.Guard {
			select {
			case asked <- cfg:
			default:
				t.Error("the launcher built a second memory guard")
			}
			return built(cfg)
		}
	})
	return func() memoryguard.Config {
		t.Helper()
		select {
		case cfg := <-asked:
			return cfg
		default:
			t.Fatal("the launcher built no memory guard")
			return memoryguard.Config{}
		}
	}
}

// oneRole returns cfg as a launcher of one role on a host that has no pod's directories: a script takes
// the place of role-init, covers nothing, passes a stop on, and reports the status of the role's program.
func oneRole(t *testing.T, cfg Config, role, token string) Config {
	t.Helper()
	dir := shortTempDir(t)
	slot := filepath.Join(dir, role)
	for _, name := range []string{
		filepath.Join(slot, RoleLauncherDir), filepath.Join(slot, RoleGHDir), filepath.Join(slot, RolePrivateDir),
		filepath.Join(slot, RoleStateDir), filepath.Join(dir, RoleHomesDir),
	} {
		if err := os.MkdirAll(name, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(slot, RoleLauncherDir, LauncherTokenFile), []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.RolesDir, cfg.Roles, cfg.roleFixedRoot = dir, []string{role}, slot
	cfg.roleInitLaunch = func(init RoleInitConfig) ([]string, []string, error) {
		return append([]string{"/bin/sh", "-c", roleInitWithoutMounts, RoleInitSubcommand}, init.Argv...), nil, nil
	}
	return cfg
}

const roleInitWithoutMounts = `exec 4>&3 3>&-
trap 'kill -TERM -- "-$first" 2>/dev/null || kill -TERM "$first"' TERM INT
/usr/bin/setsid "$@" 4>&- &
first=$!
wait "$first"
code=$?
while kill -0 "$first" 2>/dev/null; do
	wait "$first"
	code=$?
done
if [ "$code" -gt 128 ]; then code=$((code - 128)); else code=$((code * 256)); fi
echo "$code" >&4
exit 0`

func runControllerLauncher(t *testing.T) *rig {
	t.Helper()
	return runControllerLauncherOf(t, Config{StopGrace: 2 * time.Second})
}

func runControllerLauncherOf(t *testing.T, cfg Config) *rig {
	t.Helper()
	token := ownToken("launcher-token")
	listener := listenForLauncher(t, token)
	cfg = oneRole(t, launcherFor(t, cfg), "controller", token)
	ctx, cancel := context.WithCancel(context.Background())
	g := &rig{t: t, listener: listener, private: filepath.Join(cfg.RolesDir, "controller", RolePrivateDir), cancel: cancel, result: make(chan error, 1), stderr: &lockedBuffer{}}
	cfg.Connect, cfg.Sandbox, cfg.PodUID = "tcp://"+listener.Addr().String(), "legion-legion-controller", "pod-1"
	cfg.Stderr = g.stderr
	go func() {
		err := Run(ctx, cfg)
		listener.codeReturned(err)
		g.result <- err
	}()
	t.Cleanup(func() {
		cancel()
		if err := testwait.Receive(t, "the controller's launcher returning after its context ended", g.result); !errors.Is(err, context.Canceled) {
			t.Errorf("the controller's launcher returned %v, want its context's end", err)
		}
	})
	return g
}

func (g *rig) acceptController(ack shimwire.LauncherHelloAck) *roleConn {
	g.t.Helper()
	conn := acceptRole(g.t, g.listener)
	if conn.hello.Role != "controller" {
		g.t.Fatalf("hello = %#v, want the controller's", conn.hello)
	}
	g.roleConn = conn
	conn.acknowledgeWith(ack)
	return conn
}

func (g *rig) dropConnection() {
	g.t.Helper()
	ended := func() int { return strings.Count(g.stderr.String(), "launcher: daemon connection: ") }
	before := ended()
	_ = g.roleConn.conn.Close()
	if !testwait.Holds(waitBound(g.t), testwait.Poll, func() bool { return ended() > before }) {
		g.t.Fatalf("the launcher never saw its connection end; its log: %s", g.stderr.String())
	}
}

func TestControllerPodMemoryGuardSparesItsOwnProcessesByTheirPlaceInTheTree(t *testing.T) {
	t.Parallel()
	pod := controllerTree(t, nil)
	pids := &pidGuard{pids: map[int]bool{ctlHeld: true}}
	m, _ := controllerManager()
	table := scanTable(t, pod)
	classes := newPodClassifier("", []*manager{m}, pids, guardSelf).classify(table)
	for _, tc := range []struct {
		pid       int
		protected bool
		session   bool
		what      string
	}{
		{guardSelf, true, false, "the launcher"},
		{ctlHeld, true, false, "the jj the launcher's pid guard holds"},
		{ctlHeldChild, true, false, "the git under that jj"},
		{ctlShim, true, true, "the shim, the manager's generation"},
		{ctlOmp, true, true, "Oh My Pi, the shim's child"},
		{ctlRenewer, true, true, "the secrets renewer, the shim's child"},
		{ctlKeygen, true, true, "the secrets keygen, the shim's child"},
		{ctlBroker, true, false, "the daemon broker, a helper Oh My Pi started"},
		{ctlMux, true, false, "the LSP multiplexer, a helper the broker started"},
		{ctlEval, false, false, "Oh My Pi's JavaScript eval kernel"},
		{ctlKernel, false, false, "a Python kernel"},
		{ctlCommand, false, false, "a shell command Oh My Pi started"},
		{ctlCommandHelper, false, false, "Oh My Pi's executable with a helper's argument under the shell command"},
		{ctlOrphan, false, false, "an orphan under PID 1"},
		{ctlExec, false, false, "a kubectl exec shell"},
		{ctlOmpCopy, false, false, "a copy of omp with a helper's argument under Oh My Pi"},
		{ctlStrayShim, false, false, "a worker-shim under PID 1 that is not the manager's generation"},
		{ctlFakeHelper, false, false, "a helper's argument under another executable"},
	} {
		want := memoryguard.Class{Role: "controller", Protected: tc.protected, Session: tc.session}
		if slices.Contains(ctlOutsideTheRole, tc.pid) {
			want.Role = ""
		}
		if got := classes[tc.pid]; got != want {
			t.Errorf("%s (pid %d): %+v, want %+v", tc.what, tc.pid, got, want)
		}
	}

	launcherAndHeld := []int{guardSelf, ctlHeld, ctlHeldChild}
	slices.Sort(launcherAndHeld)
	var spared []int
	for pid, class := range newPodClassifier("", []*manager{{role: "controller"}}, pids, guardSelf).classify(table) {
		if class.Protected {
			spared = append(spared, pid)
		}
	}
	slices.Sort(spared)
	if !slices.Equal(spared, launcherAndHeld) {
		t.Errorf("with no generation the classifier spares %v, want the launcher and what its pid guard holds, %v", spared, launcherAndHeld)
	}
}

func TestControllerPodMemoryGuardNeverEndsItsOwnProcessesEvenWhereOneIsTheLargest(t *testing.T) {
	t.Parallel()
	sizes := map[int]uint64{
		guardSelf: 2000 * guardMiB, ctlShim: 1950 * guardMiB, ctlOmp: 1900 * guardMiB, ctlRenewer: 1850 * guardMiB,
		ctlKeygen: 1800 * guardMiB, ctlBroker: 1750 * guardMiB, ctlMux: 1700 * guardMiB, ctlHeld: 1650 * guardMiB,
		ctlHeldChild: 1600 * guardMiB,
	}
	for i, pid := range controllerEndable {
		sizes[pid] = uint64(900-50*i) * guardMiB
	}
	pod := controllerTree(t, sizes)
	rig := useGuardPod(t, pod, nil)
	m, log := controllerManager()
	serveControllerGuard(t, m, &pidGuard{pids: map[int]bool{ctlHeld: true}})
	rig.started()
	for _, pid := range controllerEndable {
		rig.kill(pid)
	}
	pod.setAnon(guardHigh)
	rig.tick()
	if kills := rig.signal.kills(); !slices.Equal(kills, controllerEndable) {
		t.Fatalf("the guard killed %v, want %v and none of the controller's own; its log:\n%s", kills, controllerEndable, rig.log())
	}
	if stopped := guardLines(log, "stopped for this rise reason=nothing to end "); len(stopped) != 1 || !strings.Contains(stopped[0], " endable=0 ") {
		t.Fatalf("the stopped lines are %q, want one with nothing it may end; its log:\n%s", stopped, rig.log())
	}
	reports, ended := waitingReports(m), guardLines(log, "ended ")
	if len(ended) != len(controllerEndable) {
		t.Fatalf("the launcher's log holds %d ended lines, want %d:\n%s", len(ended), len(controllerEndable), log.String())
	}
	for i, pid := range controllerEndable {
		role := "controller"
		if slices.Contains(ctlOutsideTheRole, pid) {
			role = "none"
		} else if len(reports) == 0 || reports[0].PID != pid || reports[0].Sequence != uint64(i+1) || reports[0].Guard != rig.id() {
			t.Fatalf("the controller's manager holds the reports %+v, want one of pid %d next, sequence %d of guard %s", reports, pid, i+1, rig.id())
		} else {
			reports = reports[1:]
		}
		if want := fmt.Sprintf("launcher: memory guard: ended pid=%d role=%s ", pid, role); !strings.HasPrefix(ended[i], want) {
			t.Errorf("ended line %d is %q, want it to start %q", i, ended[i], want)
		}
	}
	if len(reports) != 0 {
		t.Errorf("the controller's manager also holds the reports %+v, want none of a process outside the role", reports)
	}
}

func TestControllerPodMemoryGuardReadsAnonPagesAndNotAMappedFile(t *testing.T) {
	t.Parallel()
	const reader = 1550
	pod := controllerTree(t, map[int]uint64{ctlOmp: guardGiB, ctlKernel: 600 * guardMiB})
	pod.add(guardProcess{pid: reader, ppid: ctlCommand, exe: "/usr/bin/sqlite3", args: []string{"sqlite3", "/var/lib/legion/big.db"},
		anon: 10 * guardMiB, mapped: 3 * guardGiB})
	counter := 3900 * guardMiB
	pod.setCounter(counter)
	rig := useGuardPod(t, pod, nil)
	m, log := controllerManager()
	serveControllerGuard(t, m, &pidGuard{})
	rig.started()
	rig.tick()
	if kills := rig.signal.kills(); len(kills) != 0 {
		t.Fatalf("with the counter at %d and AnonPages at %d of a limit of %d the guard killed %v, want nothing; its log:\n%s",
			counter, guardLow, guardLimit, kills, rig.log())
	}
	pod.setAnon(guardHigh)
	rig.tick()
	if kills := rig.signal.kills(); !slices.Equal(kills, []int{ctlKernel}) {
		t.Fatalf("at the mark the guard killed %v, want the Python kernel %d and not the reader %d of a mapped file; its log:\n%s",
			kills, ctlKernel, reader, rig.log())
	}
	if reports := waitingReports(m); len(reports) != 1 || reports[0].ReadingBytes != guardHigh || reports[0].CounterBytes != counter {
		t.Fatalf("the controller's reports are %+v, want one at the reading %d with the counter %d", reports, guardHigh, counter)
	}
	pod.setAnon(guardLow)
	rig.tick()
	pod.setAnon(guardHigh)
	rig.tick()
	if kills := rig.signal.kills(); !slices.Equal(kills, []int{ctlKernel}) {
		t.Fatalf("at the next rise the guard killed %v, want nothing more than %d; its log:\n%s", kills, ctlKernel, rig.log())
	}
	want := fmt.Sprintf("launcher: memory guard: stopped for this rise reason=nothing to end reading=%d endable=%d ", guardHigh, 10*guardMiB)
	if stopped := guardLines(log, "stopped "); len(stopped) != 1 || !strings.HasPrefix(stopped[0], want) {
		t.Fatalf("the stopped lines are %q, want one starting %q", stopped, want)
	}
}

func TestControllerPodMemoryGuardEndsTheLargestAtTheMarkAndTheNextAfterAFall(t *testing.T) {
	t.Parallel()
	pod := controllerTree(t, map[int]uint64{ctlOmp: 2 * guardGiB, ctlEval: 900 * guardMiB, ctlKernel: 700 * guardMiB, ctlCommand: 500 * guardMiB})
	rig := useGuardPod(t, pod, nil)
	m, log := controllerManager()
	serveControllerGuard(t, m, &pidGuard{})
	rig.started()
	step := func(what string, reading uint64, extra time.Duration, want ...int) {
		t.Helper()
		pod.setAnon(reading)
		rig.tickAfter(extra)
		if kills := rig.signal.kills(); !slices.Equal(kills, want) {
			t.Fatalf("%s (reading %d MiB): the guard killed %v, want %v; its log:\n%s", what, reading>>20, kills, want, rig.log())
		}
	}
	step("below the mark", 3400*guardMiB, 0)
	step("at the mark", guardHigh, 0, ctlEval)
	step("after a fall that stays at the mark", 3550*guardMiB, 0, ctlEval, ctlKernel)
	reports, ended := waitingReports(m), guardLines(log, "ended ")
	if len(reports) != 2 || len(ended) != 2 {
		t.Fatalf("the controller queued %d reports and wrote %d ended lines, want two of each: %s", len(reports), len(ended), log.String())
	}
	for i, want := range []struct {
		pid     int
		reading uint64
		rule    string
		sizes   string
	}{
		{ctlEval, guardHigh, "new", "reread"},
		{ctlKernel, 3550 * guardMiB, "largest", "reading"},
	} {
		report := reports[i]
		if report.PID != want.pid || report.ReadingBytes != want.reading {
			t.Errorf("report %d has pid=%d reading=%d, want pid=%d reading=%d", i+1, report.PID, report.ReadingBytes, want.pid, want.reading)
		}
		fields, _, hasExecutable := strings.Cut(ended[i], ` executable="`)
		if !hasExecutable {
			t.Errorf("the guard's ended line %q is missing the quoted executable field", ended[i])
		}
		logFields := strings.Fields(fields)
		for _, field := range []string{fmt.Sprintf("pid=%d", report.PID), fmt.Sprintf("reading=%d", report.ReadingBytes),
			"rule=" + want.rule, "sizes=" + want.sizes, "warm_up=none", "first=yes"} {
			if !slices.Contains(logFields, field) {
				t.Errorf("the guard's ended line %q is missing %q", ended[i], field)
			}
		}
	}
	if started, off := guardLines(log, "started "), guardLines(log, "off "); len(started) != 1 || len(off) != 0 {
		t.Errorf("the controller logged %q and %q, want one started line and no off line", started, off)
	}
	step("while the wait lasts with no fall", 3550*guardMiB, 0, ctlEval, ctlKernel)
	step("once the wait has passed with no fall", 3550*guardMiB, memoryguard.ControllerStart().Wait, ctlEval, ctlKernel)
	if stopped := guardLines(log, "stopped for this rise reason=not fallen "); len(stopped) != 1 {
		t.Fatalf("the stopped lines for a reading that has not fallen are %q, want one; its log:\n%s", stopped, rig.log())
	}
	step("at a new high before the reading has been below the mark", 3800*guardMiB, 0, ctlEval, ctlKernel)
	step("at the mark before the reading has been below it", guardHigh, 0, ctlEval, ctlKernel)
	step("below the mark", guardLow, 0, ctlEval, ctlKernel)
	step("at the mark after the reading has been below it", guardHigh, 0, ctlEval, ctlKernel, ctlCommand)
}

func TestControllerPodMemoryGuardEndsTheLargestWhenTheReadingJumpsAboveTheMark(t *testing.T) {
	t.Parallel()
	pod := controllerTree(t, map[int]uint64{ctlOmp: 2 * guardGiB, ctlEval: 900 * guardMiB, ctlKernel: 700 * guardMiB, ctlCommand: 500 * guardMiB})
	rig := useGuardPod(t, pod, nil)
	m, log := controllerManager()
	serveControllerGuard(t, m, &pidGuard{})
	rig.started()
	const reading = 3700 * guardMiB
	pod.setAnon(reading)
	rig.tick()
	if kills := rig.signal.kills(); !slices.Equal(kills, []int{ctlEval}) {
		t.Fatalf("the guard killed %v, want [%d]; its log:\n%s", kills, ctlEval, rig.log())
	}
	ended := guardLines(log, "ended ")
	if len(ended) != 1 || !strings.Contains(ended[0], fmt.Sprintf("ended pid=%d ", ctlEval)) ||
		!strings.Contains(ended[0], fmt.Sprintf(" reading=%d ", reading)) {
		t.Errorf("the guard wrote %q, want one ended line for pid %d at %d bytes", ended, ctlEval, reading)
	}
}

func TestTheControllersLauncherInAMicroVMRunsTheGuestWatch(t *testing.T) {
	t.Parallel()
	const off = "launcher: memory guard: off reason=the pod runs in a microVM, whose own kernel stops one process"
	t.Run("in a microVM", func(t *testing.T) {
		pod := guestControllerTree(t)
		noGuard(t, "a microVM controller pod's launcher built a memory guard")
		rig := useGuestPod(t, pod, nil)
		asked := askedGuest(t)
		m, log := controllerManager()
		pids := &pidGuard{pids: map[int]bool{ctlHeld: true}}
		serveControllerGuardOf(t, Config{Roles: []string{"controller"}, RolesDir: t.TempDir(), MicroVM: true, StopGrace: 5 * time.Second, selfPID: guardSelf}, m, pids)
		rig.started()
		if got := guardLines(log, ""); !slices.Equal(got, []string{off}) {
			t.Fatalf("the controller's memory guard lines are %q, want %q alone", got, off)
		}
		if !strings.Contains(log.String(), "\nlauncher: guest memory: start ") {
			t.Fatalf("the controller's log holds no start line of the guest watch, behind no prefix: %s", log.String())
		}
		if m.memoryGuard != nil {
			t.Fatalf("the controller's manager holds the guard %v in a microVM pod's launcher, want none", m.memoryGuard)
		}
		cfg := asked()
		if cfg.SessionDrain != guestSessionDrain {
			t.Errorf("the guest watch's SessionDrain is %s, want that of role-init's drain, %s", cfg.SessionDrain, guestSessionDrain)
		}
		table := scanTable(t, pod)
		if got, want := cfg.Classify(table), newPodClassifier("", []*manager{m}, pids, guardSelf).classify(table); !maps.Equal(got, want) {
			t.Errorf("the guest watch classifies the controller's tree as %v, want the controller's classifier's %v", got, want)
		}
		for _, pid := range []int{guardSelf, ctlHeld, ctlHeldChild, ctlShim, ctlOmp, ctlRenewer, ctlKeygen, ctlBroker, ctlMux} {
			if got := pod.score(pid); got != 0 {
				t.Errorf("pid %d, which the controller's classifier spares, reads oom_score_adj %d after one scan, want the starting 0; the watch's log:\n%s", pid, got, rig.log())
			}
		}
		for _, pid := range controllerEndable {
			if slices.Contains(ctlOutsideTheRole, pid) {
				continue
			}
			if got := pod.score(pid); got != 1000 {
				t.Errorf("pid %d, which the guard may end, reads oom_score_adj %d after one scan, want 1000; the watch's log:\n%s", pid, got, rig.log())
			}
		}
	})
	t.Run("through Run", func(t *testing.T) {
		pod := guestControllerTree(t)
		noGuard(t, "a microVM controller pod's launcher built a memory guard")
		rig := useGuestPod(t, pod, nil)
		asked := askedGuest(t)
		g := runControllerLauncherOf(t, Config{MicroVM: true, selfPID: guardSelf})
		rig.started()
		if cfg := asked(); cfg.SessionDrain != guestSessionDrain {
			t.Errorf("the guest watch's SessionDrain is %s, want that of role-init's drain, %s", cfg.SessionDrain, guestSessionDrain)
		}
		ack := controllerDefaultsAck()
		ack.KernelKills = true
		g.acceptController(ack)
		if got := guardLines(g.stderr, ""); !slices.Equal(got, []string{off}) {
			t.Fatalf("the launcher's memory guard lines are %q, want %q alone", got, off)
		}
	})
	t.Run("under gVisor", func(t *testing.T) {
		pod := controllerTree(t, map[int]uint64{ctlOmp: 2 * guardGiB, ctlEval: 900 * guardMiB, ctlKernel: 700 * guardMiB})
		rig := useGuardPod(t, pod, nil)
		withLauncher(t, func(cfg *Config) {
			cfg.newGuest = func(memoryguard.GuestConfig) *memoryguard.Guest {
				panic("a gVisor controller pod's launcher built the guest watch")
			}
		})
		m, _ := controllerManager()
		serveControllerGuard(t, m, &pidGuard{})
		rig.started()
		pod.setAnon(3400 * guardMiB)
		rig.tick()
		pod.setAnon(guardHigh)
		rig.tick()
		if kills := rig.signal.kills(); !slices.Equal(kills, []int{ctlEval}) {
			t.Fatalf("the guard killed %v at the mark, want %d alone; its log:\n%s", kills, ctlEval, rig.log())
		}
		if m.memoryGuard == nil {
			t.Fatal("the controller's manager holds no guard under gVisor, want the guard the launcher built")
		}
		if reports := waitingReports(m); len(reports) != 1 || reports[0].PID != ctlEval || reports[0].Cause != shimwire.MemoryKillCauseGuard {
			t.Fatalf("the controller's manager holds the reports %+v, want the guard's one report of pid %d", reports, ctlEval)
		}
	})
	t.Run("its reports", func(t *testing.T) {
		const noKernelKills = "reason=this connection's acknowledgement carries no kernelKills, so the daemon behind it may not know the report"
		const noSettings = "reason=this connection's acknowledgement carries no memory guard settings, so the daemon behind it may not know the report"
		both := controllerDefaultsAck()
		both.KernelKills = true
		for _, tc := range []struct {
			name    string
			microVM bool
			ack     shimwire.LauncherHelloAck
			dropped string
		}{
			{"a microVM controller on kernelKills and guard settings", true, both, ""},
			{"a microVM controller on kernelKills and no guard settings", true, shimwire.LauncherHelloAck{KernelKills: true}, ""},
			{"a microVM controller on guard settings and no kernelKills", true, controllerDefaultsAck(), noKernelKills},
			{"a microVM controller on an older daemon's acknowledgement", true, shimwire.LauncherHelloAck{}, noKernelKills},
			{"a gVisor controller on kernelKills and guard settings", false, both, ""},
			{"a gVisor controller on kernelKills and no guard settings", false, shimwire.LauncherHelloAck{KernelKills: true}, noSettings},
		} {
			t.Run(tc.name, func(t *testing.T) {
				report := shimwire.LauncherMemoryKill{Guard: "0123456789abcdef", Sequence: 1, PID: 900, Executable: "python3",
					SizeBytes: 600 * guardMiB, ReadingBytes: 3500 * guardMiB, CounterBytes: 3900 * guardMiB, LimitBytes: 4096 * guardMiB,
					At: time.Date(2026, 11, 19, 6, 0, 0, 0, time.UTC)}
				if tc.microVM {
					report.Cause = shimwire.MemoryKillCauseKernel
				}
				conn, stderr := waitingControllerKillReport(t, tc.microVM, report)
				conn.acknowledgeWith(tc.ack)
				if tc.dropped == "" {
					if got := conn.nextMemoryKill(); got != report {
						t.Fatalf("the connection carries the report %+v, want the one that waited for it, %+v", got, report)
					}
					conn.noMemoryKill("after the report that waited for it, the connection")
					if strings.Contains(stderr.String(), "report dropped") {
						t.Fatalf("the launcher logged %s, want no report dropped", stderr.String())
					}
					return
				}
				conn.noMemoryKill("a connection whose acknowledgement does not say the daemon knows the report")
				line := "controller: launcher: memory guard: report dropped sequence=1 pid=900 " + tc.dropped
				if !slices.Contains(strings.Split(stderr.String(), "\n"), line) {
					t.Fatalf("the launcher logged %s, want the line %q", stderr.String(), line)
				}
			})
		}
	})
}

func TestControllerPodMemoryGuardNamesInItsStoppedLineEachProcessItCouldNotReadAndEndsNone(t *testing.T) {
	t.Parallel()
	const private, threads = 1760, 1761
	pod := controllerTree(t, map[int]uint64{ctlOmp: 3 * guardGiB, ctlEval: 100 * guardMiB, ctlKernel: 100 * guardMiB})
	pod.add(
		guardProcess{pid: private, ppid: ctlCommand, exe: "/usr/bin/python3.13", args: []string{"python3", "private.py"}, anon: guardGiB,
			unreadableExe: true, unreadableSmaps: true},
		guardProcess{pid: threads, ppid: ctlCommand, exe: "/usr/bin/python3.13", args: []string{"python3", "threads.py"}, anon: 500 * guardMiB,
			unreadableExe: true},
	)
	rig := useGuardPod(t, pod, nil)
	m, log := controllerManager()
	serveControllerGuard(t, m, &pidGuard{})
	rig.started()
	pod.setAnon(guardHigh)
	rig.tick()
	if kills := rig.signal.kills(); len(kills) != 0 {
		t.Fatalf("the guard killed %v, want none; its log:\n%s", kills, rig.log())
	}
	stopped := guardLines(log, "stopped for this rise reason=nothing to end ")
	want := fmt.Sprintf(" unread=%d ", 500*guardMiB)
	named := fmt.Sprintf(" left_out=0 unread_processes=%d,%d:%d", private, threads, 500*guardMiB)
	if len(stopped) != 1 || !strings.Contains(stopped[0], want) || !strings.HasSuffix(stopped[0], named) {
		t.Fatalf("the stopped lines are %q, want one with%sending%q; its log:\n%s", stopped, want, named, rig.log())
	}
	if reports := waitingReports(m); len(reports) != 0 {
		t.Fatalf("the controller's manager holds the reports %+v, want none", reports)
	}
}

func TestControllerPodMemoryGuardStopsWhereNothingFallsOrNothingMayBeEnded(t *testing.T) {
	t.Parallel()
	pod := controllerTree(t, map[int]uint64{ctlOmp: 2 * guardGiB, ctlEval: 900 * guardMiB, ctlKernel: 300 * guardMiB, ctlCommand: 100 * guardMiB})
	rig := useGuardPod(t, pod, nil)
	m, log := controllerManager()
	serveControllerGuard(t, m, &pidGuard{})
	rig.started()

	pod.setAnon(guardHigh)
	rig.tick()
	rig.tick()
	rig.tickAfter(memoryguard.ControllerStart().Wait)
	pod.setAnon(guardLow)
	rig.tick()

	pod.setAnon(guardHigh)
	rig.tickAfter(time.Minute)
	pod.setAnon(guardLow)
	rig.tick()

	for _, pid := range controllerEndable {
		if err := os.RemoveAll(filepath.Join(pod.proc, strconv.Itoa(pid))); err != nil {
			t.Fatal(err)
		}
	}
	pod.setAnon(guardHigh)
	rig.tickAfter(time.Minute)

	if kills := rig.signal.kills(); !slices.Equal(kills, []int{ctlEval}) {
		t.Fatalf("the guard killed %v, want the eval kernel %d alone; its log:\n%s", kills, ctlEval, rig.log())
	}
	want := []string{
		"launcher: memory guard: stopped for this rise reason=not fallen ",
		fmt.Sprintf("launcher: memory guard: stopped for this rise reason=nothing to end reading=%d endable=%d ", guardHigh, 400*guardMiB),
		fmt.Sprintf("launcher: memory guard: stopped for this rise reason=nothing to end reading=%d endable=0 ", guardHigh),
	}
	stopped := guardLines(log, "stopped ")
	if len(stopped) != len(want) {
		t.Fatalf("the stopped lines are %q, want %d starting %q", stopped, len(want), want)
	}
	for i := range want {
		if !strings.HasPrefix(stopped[i], want[i]) {
			t.Errorf("stopped line %d is %q, want it to start %q", i, stopped[i], want[i])
		}
	}
}

func TestControllerPodMemoryGuardEndsTenProgramsUnderTheFloorOneAtATime(t *testing.T) {
	t.Parallel()
	const firstProgram, programs = 1600, 10
	const program = 395 * guardMiB
	if floor := guardLimit / 100 * uint64(memoryguard.ControllerStart().FloorPercent); program >= floor {
		t.Fatalf("a program of %d bytes is not under the floor of %d", program, floor)
	}
	pod := controllerTree(t, map[int]uint64{ctlOmp: 300 * guardMiB, ctlCommand: 20 * guardMiB})
	for i := range programs {
		pod.add(guardProcess{pid: firstProgram + i, ppid: ctlCommand, exe: "/usr/libexec/gcc/x86_64-linux-gnu/14/cc1plus",
			args: []string{"cc1plus", "-quiet", fmt.Sprintf("unit%d.cc", i)}, anon: program})
	}
	rig := useGuardPod(t, pod, nil)
	m, log := controllerManager()
	serveControllerGuard(t, m, &pidGuard{})
	rig.started()
	var want []int
	reading := 4000 * guardMiB
	for i := range programs {
		pod.setAnon(reading)
		rig.tick()
		want = append(want, firstProgram+programs-1-i)
		if kills := rig.signal.kills(); !slices.Equal(kills, want) {
			t.Fatalf("at the reading %d MiB the guard has killed %v, want %v, one program at each reading; its log:\n%s",
				reading>>20, kills, want, rig.log())
		}
		reading -= 10 * guardMiB
	}
	pod.setAnon(reading)
	rig.tick()
	if kills := rig.signal.kills(); !slices.Equal(kills, want) {
		t.Fatalf("with the make alone left the guard has killed %v, want %v; its log:\n%s", kills, want, rig.log())
	}
	stopped := fmt.Sprintf("launcher: memory guard: stopped for this rise reason=nothing to end reading=%d endable=%d ", reading, 20*guardMiB)
	if got := guardLines(log, "stopped "); len(got) != 1 || !strings.HasPrefix(got[0], stopped) {
		t.Fatalf("the stopped lines are %q, want one starting %q", got, stopped)
	}
}

func TestControllerPodMemoryGuardEndsNothingForARiseThatIsOhMyPisOwn(t *testing.T) {
	t.Parallel()
	pod := controllerTree(t, map[int]uint64{ctlOmp: guardGiB, ctlEval: 120 * guardMiB, ctlKernel: 100 * guardMiB, ctlCommand: 80 * guardMiB})
	rig := useGuardPod(t, pod, nil)
	m, log := controllerManager()
	serveControllerGuard(t, m, &pidGuard{})
	rig.started()
	grown := guardProcess{pid: ctlOmp, ppid: ctlShim, exe: controllerOmp, args: []string{controllerOmp, "--mode", "rpc"}, anon: 3300 * guardMiB}
	pod.add(grown)
	for _, reading := range []uint64{3500 * guardMiB, 3700 * guardMiB, 3900 * guardMiB} {
		pod.setAnon(reading)
		rig.tick()
		if kills := rig.signal.kills(); len(kills) != 0 {
			t.Fatalf("at the reading %d MiB of Oh My Pi's own rise the guard killed %v, want nothing; its log:\n%s", reading>>20, kills, rig.log())
		}
	}
	want := fmt.Sprintf("launcher: memory guard: stopped for this rise reason=nothing to end reading=%d endable=%d ", 3500*guardMiB, 300*guardMiB)
	stopped := guardLines(log, "stopped ")
	if len(stopped) != 1 || !strings.HasPrefix(stopped[0], want) {
		t.Fatalf("the stopped lines are %q, want one starting %q", stopped, want)
	}
	_, rest, _ := strings.Cut(stopped[0], " protected=")
	value, _, _ := strings.Cut(rest, " ")
	if protected, err := strconv.ParseUint(value, 10, 64); err != nil || protected < grown.anon {
		t.Fatalf("the stopped line %q counts %q protected, want at least Oh My Pi's %d", stopped[0], value, grown.anon)
	}
}

func TestControllerPodMemoryGuardEndsTheGrowerBeforeForksThatReportTheirParentsSharedBlock(t *testing.T) {
	t.Parallel()
	const pool, block = 1700, 800 * guardMiB
	pod := controllerTree(t, map[int]uint64{ctlOmp: 2 * guardGiB})
	for i := range 4 {
		parent := ctlCommand
		if i > 0 {
			parent = pool
		}
		pod.add(guardProcess{pid: pool + i, ppid: parent, exe: "/usr/bin/python3.13", args: []string{"python3", "pool.py"}, anon: block})
	}
	rig := useGuardPod(t, pod, nil)
	m, log := controllerManager()
	serveControllerGuard(t, m, &pidGuard{})
	rig.started()
	kernel := guardProcess{pid: ctlKernel, ppid: ctlOmp, exe: "/usr/bin/python3.13", args: []string{"python3", "-u", "/tmp/omp-python-kernel.py"}}
	for _, size := range []uint64{300, 400, 500, 640} {
		kernel.anon = size * guardMiB
		pod.add(kernel)
		pod.setAnon(2*guardGiB + block + kernel.anon)
		rig.tick()
	}
	if kills := rig.signal.kills(); !slices.Equal(kills, []int{ctlKernel}) {
		t.Fatalf("the guard killed %v, want the growing Python kernel %d before the pool's workers; its log:\n%s", kills, ctlKernel, rig.log())
	}
	ended := fmt.Sprintf("launcher: memory guard: ended pid=%d role=controller size=%d reading=%d ", ctlKernel, 500*guardMiB, 3488*guardMiB)
	if got := guardLines(log, "ended "); len(got) != 1 || !strings.HasPrefix(got[0], ended) {
		t.Fatalf("the ended lines are %q, want one starting %q", got, ended)
	}
}

func TestControllerPodMemoryGuardEndsAtTheMarkTheProcessTheBandsReadsNameThoughAReadThereWouldNameAnother(t *testing.T) {
	t.Parallel()
	pod := controllerTree(t, map[int]uint64{ctlOmp: 2 * guardGiB, ctlCommand: 400 * guardMiB})
	rig := useGuardPod(t, pod, nil)
	m, log := controllerManager()
	serveControllerGuard(t, m, &pidGuard{})
	rig.started()
	kernel := guardProcess{pid: ctlKernel, ppid: ctlOmp, exe: "/usr/bin/python3.13", args: []string{"python3", "-u", "/tmp/omp-python-kernel.py"}}
	for i, reading := range []uint64{3100, 3200, 3300} {
		kernel.anon = (300 + 100*uint64(i)) * guardMiB
		pod.add(kernel)
		pod.setAnon(reading * guardMiB)
		rig.tick()
	}
	if kills := rig.signal.kills(); len(kills) != 0 {
		t.Fatalf("in the band the guard killed %v, want nothing; its log:\n%s", kills, rig.log())
	}

	kernel.anon = 300 * guardMiB
	pod.add(kernel, guardProcess{pid: ctlCommand, ppid: ctlOmp, exe: "/usr/bin/bash", args: []string{"bash", "-c", "make -j8"}, anon: 1300 * guardMiB})
	pod.setAnon(guardHigh)
	rig.tick()
	if kills := rig.signal.kills(); !slices.Equal(kills, []int{ctlKernel}) {
		t.Fatalf("at the mark the guard killed %v, want the Python kernel %d the band's reads name, and not the command %d a read at the mark names; its log:\n%s",
			kills, ctlKernel, ctlCommand, rig.log())
	}
	ended := fmt.Sprintf("launcher: memory guard: ended pid=%d role=controller size=%d reading=%d ", ctlKernel, 500*guardMiB, guardHigh)
	if got := guardLines(log, "ended "); len(got) != 1 || !strings.HasPrefix(got[0], ended) {
		t.Fatalf("the ended lines are %q, want one starting %q", got, ended)
	}
	if reports := waitingReports(m); len(reports) != 1 || reports[0].PID != ctlKernel || reports[0].SizeBytes != 500*guardMiB || reports[0].ReadingBytes != guardHigh {
		t.Fatalf("the controller's manager holds the reports %+v, want the kernel's alone, at 500 MiB and the reading at the mark", reports)
	}

	rig.tick()
	if kills := rig.signal.kills(); !slices.Equal(kills, []int{ctlKernel, ctlCommand}) {
		t.Fatalf("at the reading after the kill, not fallen and with the command 900 MiB above the size the decision held, the guard killed %v, want the kernel and then the command %d; its log:\n%s",
			kills, ctlCommand, rig.log())
	}
	ended = fmt.Sprintf("launcher: memory guard: ended pid=%d role=controller size=%d reading=%d ", ctlCommand, 1300*guardMiB, guardHigh)
	if got := guardLines(log, "ended "); len(got) != 2 || !strings.HasPrefix(got[1], ended) {
		t.Fatalf("the ended lines are %q, want the second starting %q", got, ended)
	}
}

func TestControllerPodMemoryGuardReadsAgainAtTheMarkTheGrowersTheBandSawAndNotTheSleepingWorkers(t *testing.T) {
	t.Parallel()
	const pool, block, grower = 1700, 1536 * guardMiB, 1710
	for _, tc := range []struct {
		name string
		band []uint64
		mark uint64
	}{
		{"a grower whose crossing step comes after the band's last reading", []uint64{736, 800, 800, 800, 800}, 864},
		{"a grower with one band read", []uint64{0, 0, 0, 700}, 764},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := controllerTree(t, map[int]uint64{ctlOmp: guardGiB})
			worker := func(i int, anon uint64) guardProcess {
				parent := ctlCommand
				if i > 0 {
					parent = pool
				}
				return guardProcess{pid: pool + i, ppid: parent, exe: "/usr/bin/python3.13", args: []string{"python3", "pool.py"}, anon: anon}
			}
			for i := range 4 {
				pod.add(worker(i, block))
			}
			rig := useGuardPod(t, pod, nil)
			m, log := controllerManager()
			serveControllerGuard(t, m, &pidGuard{})
			rig.started()
			command := guardProcess{pid: grower, ppid: ctlCommand, exe: "/usr/bin/python3.13", args: []string{"python3", "grow.py"}}
			for i, size := range tc.band {
				if size > 0 {
					command.anon = size * guardMiB
					pod.add(command)
				}
				pod.setAnon((3300 + 20*uint64(i)) * guardMiB)
				rig.tick()
			}
			if kills := rig.signal.kills(); len(kills) != 0 {
				t.Fatalf("in the band the guard killed %v, want nothing; its log:\n%s", kills, rig.log())
			}

			command.anon = tc.mark * guardMiB
			pod.add(command, worker(3, block+200*guardMiB))
			pod.setAnon(guardHigh)
			rig.tick()
			if kills := rig.signal.kills(); !slices.Equal(kills, []int{grower}) {
				t.Fatalf("at the mark the guard killed %v, want the grower %d and not the worker %d it does not read again; its log:\n%s",
					kills, grower, pool+3, rig.log())
			}
			ended := fmt.Sprintf("launcher: memory guard: ended pid=%d role=controller size=%d reading=%d ", grower, tc.mark*guardMiB, guardHigh)
			if got := guardLines(log, "ended "); len(got) != 1 || !strings.HasPrefix(got[0], ended) {
				t.Fatalf("the ended lines are %q, want one starting %q", got, ended)
			}
		})
	}
}

func TestControllerPodMemoryGuardOrdersByTheBandsLastWindowWhereItsReadingsCome200MillisecondsApart(t *testing.T) {
	t.Parallel()
	const pool, block, grower = 1700, 1536 * guardMiB, 1710
	pod := controllerTree(t, map[int]uint64{ctlOmp: guardGiB})
	worker := func(i int, anon uint64) guardProcess {
		parent := ctlCommand
		if i > 0 {
			parent = pool
		}
		return guardProcess{pid: pool + i, ppid: parent, exe: "/usr/bin/python3.13", args: []string{"python3", "pool.py"}, anon: anon}
	}
	for i := range 4 {
		pod.add(worker(i, block))
	}
	command := guardProcess{pid: grower, ppid: ctlCommand, exe: "/usr/bin/python3.13", args: []string{"python3", "grow.py"}, anon: 700 * guardMiB}
	pod.add(command)
	rig := useGuardPod(t, pod, nil)
	m, log := controllerManager()
	serveControllerGuard(t, m, &pidGuard{})
	rig.started()
	pod.setAnon(3300 * guardMiB)
	rig.tick()
	command.anon = 764 * guardMiB
	pod.add(command)
	pod.setAnon(3400 * guardMiB)
	interval := memoryguard.ControllerStart().Interval
	rig.tickAfter(200*time.Millisecond - interval)
	if kills := rig.signal.kills(); len(kills) != 0 {
		t.Fatalf("in the band the guard killed %v, want nothing; its log:\n%s", kills, rig.log())
	}

	command.anon = 740 * guardMiB
	pod.add(command, worker(3, block+200*guardMiB))
	pod.setAnon(guardHigh)
	rig.tickAfter(200*time.Millisecond - interval)
	if kills := rig.signal.kills(); !slices.Equal(kills, []int{grower}) {
		t.Fatalf("at the mark the guard killed %v, want the grower %d the band's last window names; its log:\n%s", kills, grower, rig.log())
	}
	ended := fmt.Sprintf("launcher: memory guard: ended pid=%d role=controller size=%d reading=%d ", grower, 764*guardMiB, guardHigh)
	if got := guardLines(log, "ended "); len(got) != 1 || !strings.HasPrefix(got[0], ended) {
		t.Fatalf("the ended lines are %q, want one starting %q", got, ended)
	}
}

func TestControllerPodMemoryGuardEndsAGrowerStartedSinceTheBandsLastReadingBeforeTheSleepingWorkers(t *testing.T) {
	t.Parallel()
	const pool, block, grower = 1700, 1536 * guardMiB, 1710
	pod := controllerTree(t, map[int]uint64{ctlOmp: guardGiB})
	for i := range 4 {
		parent := ctlCommand
		if i > 0 {
			parent = pool
		}
		pod.add(guardProcess{pid: pool + i, ppid: parent, exe: "/usr/bin/python3.13", args: []string{"python3", "pool.py"}, anon: block})
	}
	rig := useGuardPod(t, pod, nil)
	m, log := controllerManager()
	serveControllerGuard(t, m, &pidGuard{})
	rig.started()
	for _, reading := range []uint64{3300, 3320, 3340} {
		pod.setAnon(reading * guardMiB)
		rig.tick()
	}
	if kills := rig.signal.kills(); len(kills) != 0 {
		t.Fatalf("in the band the guard killed %v, want nothing; its log:\n%s", kills, rig.log())
	}

	pod.add(guardProcess{pid: grower, ppid: ctlCommand, exe: "/usr/bin/python3.13", args: []string{"python3", "grow.py"}, anon: 64 * guardMiB})
	pod.setAnon(guardHigh)
	rig.tick()
	if kills := rig.signal.kills(); !slices.Equal(kills, []int{grower}) {
		t.Fatalf("at the mark the guard killed %v, want the grower %d started since the band's last reading and no worker; its log:\n%s",
			kills, grower, rig.log())
	}
	ended := fmt.Sprintf("launcher: memory guard: ended pid=%d role=controller size=%d reading=%d ", grower, 64*guardMiB, guardHigh)
	if got := guardLines(log, "ended "); len(got) != 1 || !strings.HasPrefix(got[0], ended) {
		t.Fatalf("the ended lines are %q, want one starting %q", got, ended)
	}
}

type guardEnded struct {
	pid         int
	rule, sizes string
	lessParent  uint64
}

func guardEndedLines(log *lockedBuffer) []guardEnded {
	var out []guardEnded
	for _, line := range guardLines(log, "ended ") {
		var e guardEnded
		for _, field := range guardEndedFields(line) {
			key, value, _ := strings.Cut(field, "=")
			switch key {
			case "pid":
				e.pid, _ = strconv.Atoi(value)
			case "rule":
				e.rule = value
			case "sizes":
				e.sizes = value
			case "less_parent":
				e.lessParent, _ = strconv.ParseUint(value, 10, 64)
			}
		}
		out = append(out, e)
	}
	return out
}

type guardReplayReading struct {
	hundredths uint64
	after      time.Duration
}

var (
	guardLatepoolArgs = []string{"/usr/bin/python3", "-c", "import os, signal, subprocess, sys, time; latepool", "pids", "held", "go", "2405181686", "0", "0", "0"}
	guardGrowArgs     = []string{"/usr/bin/python3", "-c", "import time; b=[]; [(b.append(bytearray(64<<20)), time.sleep(0.25)) for _ in iter(int, 1)]"}
)

func TestControllerPodMemoryGuardEndsAGrowerBeforeTheSleepingForksOfAParentThatRunItsProgram(t *testing.T) {
	t.Parallel()
	const parent = 1700
	for _, run := range []guardLatepoolRun{
		{
			name: "the forks started between the band's last two readings, read once by the band (v5s8l)",
			band: []guardReplayReading{{7601, 0}, {7727, 105 * time.Millisecond}, {7855, 105 * time.Millisecond},
				{7979, 104 * time.Millisecond}, {8114, 103 * time.Millisecond}, {8260, 104 * time.Millisecond},
				{8381, 113 * time.Millisecond}, {8381, 103 * time.Millisecond}, {8381, 102 * time.Millisecond},
				{8381, 102 * time.Millisecond}, {8381, 106 * time.Millisecond}, {8381, 103 * time.Millisecond},
				{8381, 103 * time.Millisecond}, {8381, 103 * time.Millisecond}, {8424, 151 * time.Millisecond}},
			forksAt: 14,
			mark:    guardReplayReading{8520, 123 * time.Millisecond},
			after: []guardReplayReading{{9024, 315 * time.Millisecond}, {9227, 317 * time.Millisecond}, {9063, 110 * time.Millisecond},
				{9476, 107 * time.Millisecond}, {9360, 117 * time.Millisecond}, {9197, 108 * time.Millisecond},
				{8765, 110 * time.Millisecond}},
			own:     guardMiB,
			grown:   []uint64{4, 50, 72, 72, 136, 136, 200, 200},
			newRead: "9:9",
			want: []guardEnded{
				{1715, "new", "search", 0}, {1714, "new", "reading", 0}, {1713, "grew-since-kill", "reading", 0},
				{1712, "grew-since-kill", "reading", 0}, {1711, "grew", "reading", 0}, {1710, "urgent", "reading", 0},
				{parent, "largest", "reading", 0}, {1703, "largest", "reading", 0}, {1702, "largest", "reading", 0},
			},
		},
		{
			name: "the forks started after the band's last reading, found by the search (6gd5t)",
			band: []guardReplayReading{{7661, 0}, {7891, 103 * time.Millisecond}, {8108, 103 * time.Millisecond},
				{8329, 102 * time.Millisecond}, {8385, 102 * time.Millisecond}, {8385, 101 * time.Millisecond},
				{8385, 101 * time.Millisecond}, {8385, 101 * time.Millisecond}, {8385, 101 * time.Millisecond},
				{8385, 101 * time.Millisecond}},
			forksAt: 10,
			mark:    guardReplayReading{8533, 156 * time.Millisecond},
			after: []guardReplayReading{{9024, 242 * time.Millisecond}, {9232, 202 * time.Millisecond}, {9073, 106 * time.Millisecond},
				{9370, 105 * time.Millisecond}, {9365, 105 * time.Millisecond}, {9201, 104 * time.Millisecond},
				{8882, 105 * time.Millisecond}},
			own:     guardMiB,
			grown:   []uint64{4, 50, 72, 72, 136, 136, 200, 200},
			newRead: "9:9",
			want: []guardEnded{
				{1715, "new", "search", 0}, {1714, "grew", "reading", 0}, {1713, "grew", "reading", 0},
				{1712, "grew-since-kill", "reading", 0}, {1711, "grew", "reading", 0}, {1710, "urgent", "reading", 0},
				{parent, "largest", "reading", 0}, {1703, "largest", "reading", 0}, {1702, "largest", "reading", 0},
			},
		},
		{
			name: "the forks ranking at nothing and the reading at the mark stalled 58.9 ms (54nzl)",
			band: []guardReplayReading{{7590, 0}, {7751, 103 * time.Millisecond}, {7929, 104 * time.Millisecond},
				{8100, 106 * time.Millisecond}, {8260, 104 * time.Millisecond}, {8366, 104 * time.Millisecond},
				{8366, 111 * time.Millisecond}, {8366, 103 * time.Millisecond}, {8366, 102 * time.Millisecond},
				{8366, 101 * time.Millisecond}, {8366, 101 * time.Millisecond}, {8366, 102 * time.Millisecond},
				{8366, 102 * time.Millisecond}, {8366, 101 * time.Millisecond}, {8407, 154 * time.Millisecond}},
			forksAt: 14,
			mark:    guardReplayReading{8590, 108 * time.Millisecond},
			after: []guardReplayReading{{8904, 193 * time.Millisecond}, {9211, 267 * time.Millisecond}, {9048, 108 * time.Millisecond},
				{9282, 106 * time.Millisecond}, {9039, 111 * time.Millisecond}, {8719, 105 * time.Millisecond}},
			stall:   58900 * time.Microsecond,
			grown:   []uint64{4, 56, 70, 128, 133, 134, 134},
			newRead: "1:1",
			want: []guardEnded{
				{1715, "new", "search", 0}, {1714, "grew", "reading", 0}, {1713, "grew", "reading", 0},
				{1712, "grew", "reading", 0}, {1711, "grew", "reading", 0}, {1710, "urgent", "reading", 0},
				{parent, "largest", "reading", 0}, {1703, "largest", "reading", 0},
			},
		},
		{
			name: "the forks read twice by the band and the growers stepping in step after a fall (kxv5k)",
			band: []guardReplayReading{{7693, 0}, {7932, 102 * time.Millisecond}, {8138, 104 * time.Millisecond},
				{8364, 103 * time.Millisecond}, {8371, 103 * time.Millisecond}, {8371, 101 * time.Millisecond},
				{8371, 101 * time.Millisecond}, {8371, 102 * time.Millisecond}, {8371, 101 * time.Millisecond},
				{8401, 102 * time.Millisecond}, {8412, 105 * time.Millisecond}},
			forksAt: 9,
			mark:    guardReplayReading{8707, 141 * time.Millisecond},
			after: []guardReplayReading{{9222, 231 * time.Millisecond}, {9070, 105 * time.Millisecond}, {9057, 104 * time.Millisecond},
				{9594, 104 * time.Millisecond}, {9349, 214 * time.Millisecond}, {9249, 106 * time.Millisecond},
				{8866, 106 * time.Millisecond}},
			grown:   []uint64{45, 70, 70, 70, 134, 134, 197, 197},
			newRead: "6:6",
			want: []guardEnded{
				{1715, "new", "search", 0}, {1714, "grew", "reading", 0}, {1713, "grew-since-kill", "reading", 0},
				{1712, "grew-since-kill", "reading", 0}, {1711, "grew", "reading", 0}, {1710, "urgent", "reading", 0},
				{parent, "largest", "reading", 0}, {1703, "largest", "reading", 0}, {1702, "largest", "reading", 0},
			},
		},
		{
			name: "the reading at the mark stalled 84.8 ms and the growers stepping in step after a fall (zxhnw)",
			band: []guardReplayReading{{7606, 0}, {7799, 102 * time.Millisecond}, {7990, 102 * time.Millisecond},
				{8185, 103 * time.Millisecond}, {8342, 102 * time.Millisecond}, {8371, 106 * time.Millisecond},
				{8371, 101 * time.Millisecond}, {8371, 102 * time.Millisecond}, {8371, 102 * time.Millisecond},
				{8371, 101 * time.Millisecond}, {8371, 101 * time.Millisecond}, {8371, 103 * time.Millisecond},
				{8371, 102 * time.Millisecond}, {8414, 173 * time.Millisecond}},
			forksAt: 13,
			mark:    guardReplayReading{8563, 103 * time.Millisecond},
			after: []guardReplayReading{{8974, 206 * time.Millisecond}, {9209, 201 * time.Millisecond}, {9053, 108 * time.Millisecond},
				{9040, 106 * time.Millisecond}, {9548, 104 * time.Millisecond}, {9331, 182 * time.Millisecond},
				{9168, 103 * time.Millisecond}, {8848, 103 * time.Millisecond}},
			stall:   84800 * time.Microsecond,
			grown:   []uint64{4, 53, 68, 68, 68, 133, 133, 197, 197},
			newRead: "1:1",
			want: []guardEnded{
				{1715, "new", "search", 0}, {1714, "grew", "reading", 0}, {1713, "grew", "reading", 0},
				{1712, "grew-since-kill", "reading", 0}, {1711, "grew-since-kill", "reading", 0}, {1710, "grew", "reading", 0},
				{parent, "largest", "reading", 0}, {1703, "largest", "reading", 0}, {1702, "largest", "reading", 0},
			},
		},
		{
			name: "the growers read by the band's last reading before their exec at a few MiB (djcvt)",
			band: []guardReplayReading{{7531, 0}, {7695, 102 * time.Millisecond}, {7891, 105 * time.Millisecond},
				{8080, 102 * time.Millisecond}, {8271, 104 * time.Millisecond}, {8371, 101 * time.Millisecond},
				{8371, 102 * time.Millisecond}, {8371, 102 * time.Millisecond}, {8371, 101 * time.Millisecond},
				{8371, 101 * time.Millisecond}, {8371, 102 * time.Millisecond}, {8371, 101 * time.Millisecond},
				{8414, 101 * time.Millisecond}, {8428, 111 * time.Millisecond}},
			forksAt: 12,
			mark:    guardReplayReading{8648, 137 * time.Millisecond},
			after: []guardReplayReading{{8909, 192 * time.Millisecond}, {9067, 194 * time.Millisecond}, {9060, 109 * time.Millisecond},
				{9053, 109 * time.Millisecond}, {8734, 109 * time.Millisecond}},
			stall:   72400 * time.Microsecond,
			preExec: 2 * guardMiB,
			grown:   []uint64{30, 52, 68, 134, 134, 134},
			newRead: "1:1",
			want: []guardEnded{
				{1715, "grew", "reread", 0}, {1714, "grew", "reading", 0}, {1713, "grew", "reading", 0},
				{1712, "grew", "reading", 0}, {1711, "grew", "reading", 0}, {1710, "grew-since-kill", "reading", 0},
			},
		},
		{
			name: "the growers read by the band's last reading before their exec at the parent's size and the reading at the mark stalled 115.1 ms (rjm8m)",
			band: []guardReplayReading{{7565, 0}, {7736, 105 * time.Millisecond}, {7893, 103 * time.Millisecond},
				{8053, 104 * time.Millisecond}, {8232, 103 * time.Millisecond}, {8371, 102 * time.Millisecond},
				{8371, 102 * time.Millisecond}, {8371, 102 * time.Millisecond}, {8376, 106 * time.Millisecond},
				{8376, 102 * time.Millisecond}, {8376, 102 * time.Millisecond}, {8376, 102 * time.Millisecond},
				{8376, 102 * time.Millisecond}, {8419, 155 * time.Millisecond}},
			forksAt: 13,
			mark:    guardReplayReading{8664, 137 * time.Millisecond},
			after: []guardReplayReading{{9099, 306 * time.Millisecond}, {9222, 195 * time.Millisecond}, {9058, 111 * time.Millisecond},
				{9364, 104 * time.Millisecond}, {9044, 105 * time.Millisecond}, {8877, 106 * time.Millisecond}},
			stall:   115100 * time.Microsecond,
			preExec: guardLatepoolBlock,
			grown:   []uint64{30, 60, 70, 70, 134, 134, 197},
			newRead: "1:1",
			want: []guardEnded{
				{1715, "new", "reread", 0}, {1714, "grew-since-kill", "reading", 0}, {1713, "grew", "reading", 0},
				{1712, "grew-since-kill", "reading", 0}, {1711, "grew", "reading", 0}, {1710, "urgent", "reading", 0},
				{parent, "largest", "reading", 0}, {1703, "largest", "reading", 0},
			},
		},
		{
			name: "the forks ranking at nothing at their band read and the reads at the mark taking the interval (rnr56)",
			band: []guardReplayReading{{7754, 0}, {8129, 102 * time.Millisecond}, {8368, 103 * time.Millisecond},
				{8368, 101 * time.Millisecond}, {8368, 102 * time.Millisecond}, {8368, 104 * time.Millisecond},
				{8411, 102 * time.Millisecond}},
			forksAt: 6,
			mark:    guardReplayReading{8643, 121 * time.Millisecond},
			after: []guardReplayReading{{9378, 266 * time.Millisecond}, {9219, 108 * time.Millisecond}, {9456, 104 * time.Millisecond},
				{9361, 106 * time.Millisecond}, {9198, 103 * time.Millisecond}, {8878, 104 * time.Millisecond}},
			block:   2412277760,
			stall:   memoryguard.ControllerStart().Interval,
			grown:   []uint64{4, 70, 70, 134, 134, 198, 198},
			newRead: "1:1",
			want: []guardEnded{
				{1715, "new", "search", 0}, {1714, "grew", "reading", 0}, {1713, "urgent", "reading", 0},
				{1712, "urgent", "reading", 0}, {1711, "urgent", "reading", 0}, {1710, "urgent", "reading", 0},
				{parent, "largest", "reading", 0}, {1703, "largest", "reading", 0}, {1702, "largest", "reading", 0},
			},
		},
		{
			name: "six growers' first steps in one late gap and the first reading at the mark at 93.88% (4g-t4latepool-r2)",
			band: []guardReplayReading{{7887, 0}, {8174, 102 * time.Millisecond}, {8368, 111 * time.Millisecond},
				{8368, 103 * time.Millisecond}, {8368, 103 * time.Millisecond}, {8368, 101 * time.Millisecond},
				{8408, 135 * time.Millisecond}, {8408, 102 * time.Millisecond}, {8408, 102 * time.Millisecond},
				{8408, 101 * time.Millisecond}, {8408, 103 * time.Millisecond}, {8408, 101 * time.Millisecond},
				{8408, 102 * time.Millisecond}, {8408, 101 * time.Millisecond}, {8408, 103 * time.Millisecond},
				{8408, 101 * time.Millisecond}, {8408, 102 * time.Millisecond}, {8408, 101 * time.Millisecond},
				{8408, 103 * time.Millisecond}, {8408, 101 * time.Millisecond}, {8408, 102 * time.Millisecond},
				{8408, 102 * time.Millisecond}, {8408, 101 * time.Millisecond}, {8408, 101 * time.Millisecond},
				{8408, 102 * time.Millisecond}, {8408, 102 * time.Millisecond}, {8429, 142 * time.Millisecond}},
			forksAt: 7,
			mark:    guardReplayReading{9388, 148 * time.Millisecond},
			preExec: 3 * guardMiB / 2,
			grown:   []uint64{64},
			newRead: "6:6",
			atMark:  6,
			want: []guardEnded{
				{1715, "grew", "reread", 0}, {1714, "urgent", "reread", 0}, {1713, "urgent", "reread", 0},
				{1712, "urgent", "reread", 0}, {1711, "urgent", "reread", 0}, {1710, "urgent", "reread", 0},
			},
		},
	} {
		t.Run(run.name, func(t *testing.T) { replayGuardLatepool(t, run) })
	}
}

const guardLatepoolBlock = 2412785664

type guardLatepoolRun struct {
	name                   string
	band                   []guardReplayReading
	forksAt                int
	mark                   guardReplayReading
	after                  []guardReplayReading
	limit, block, own      uint64
	stall                  time.Duration
	preExec                uint64
	forkGrowers, lateForks bool
	grown                  []uint64
	newRead, lastNewRead   string
	atMark                 int
	want                   []guardEnded
}

func replayGuardLatepool(t *testing.T, run guardLatepoolRun) {
	t.Helper()
	const parent = 1700
	limit, block := run.limit, run.block
	if limit == 0 {
		limit = guardLimit
	}
	if block == 0 {
		block = guardLatepoolBlock
	}
	at := func(hundredths uint64) uint64 { return limit / 10000 * hundredths >> 10 << 10 }
	interval := memoryguard.ControllerStart().Interval
	plateau := run.band[len(run.band)-1].hundredths
	if run.forksAt < len(run.band) {
		plateau = run.band[run.forksAt-1].hundredths
	}
	probe := func(hundredths uint64) guardProcess {
		anon := block - run.own - (at(plateau) - min(at(hundredths), at(plateau)))
		return guardProcess{pid: parent, ppid: ctlCommand, exe: "/usr/bin/python3.13", args: guardLatepoolArgs, anon: anon}
	}
	pod := controllerTree(t, map[int]uint64{ctlOmp: limit / 4})
	pod.setLimit(limit)
	pod.add(probe(run.band[0].hundredths))
	pod.setAnon(at(run.band[0].hundredths))
	rig := useGuardPod(t, pod, nil)
	var stall atomic.Int64
	wrapMemoryGuard(t, func(built func(memoryguard.Config) *memoryguard.Guard) func(memoryguard.Config) *memoryguard.Guard {
		return func(cfg memoryguard.Config) *memoryguard.Guard {
			cfg.Observe = func(time.Time, uint64, uint64) { rig.clock.advance(time.Duration(stall.Load())) }
			return built(cfg)
		}
	})
	m, log := controllerManager()
	serveControllerGuard(t, m, &pidGuard{})
	rig.started()
	fork := func(first int) {
		for i := range 3 {
			pod.add(guardProcess{pid: first + i, ppid: parent, exe: "/usr/bin/python3.13", args: guardLatepoolArgs, anon: block})
		}
	}
	growArgs := guardGrowArgs
	if run.forkGrowers {
		growArgs = guardLatepoolArgs
	}
	for i, r := range run.band[1:] {
		if i+1 == run.forksAt {
			fork(parent + 1)
		}
		if run.preExec > 0 && i+2 == len(run.band) {
			for j := range 6 {
				pod.add(guardProcess{pid: parent + 10 + j, ppid: parent, exe: "/usr/bin/python3.13", args: guardLatepoolArgs, anon: run.preExec})
			}
		}
		pod.add(probe(r.hundredths))
		pod.setAnon(at(r.hundredths))
		rig.tickAfter(r.after - interval)
	}
	if run.forksAt == len(run.band) {
		fork(parent + 1)
	}
	if run.lateForks {
		fork(parent + 4)
	}
	grow := func(i int) {
		killed := rig.signal.kills()
		for j := range 6 {
			if pid := parent + 10 + j; !slices.Contains(killed, pid) {
				size := (run.grown[i] + uint64(j)) * guardMiB
				if run.forkGrowers {
					size += block
				}
				pod.add(guardProcess{pid: pid, ppid: parent, exe: "/usr/bin/python3.13", args: growArgs, anon: size})
			}
		}
	}
	grow(0)
	pod.setAnon(at(run.mark.hundredths))
	stall.Store(int64(run.stall))
	rig.tickAfter(run.mark.after - interval)
	stall.Store(0)
	if got, want := guardEndedLines(log), run.want[:max(run.atMark, 1)]; !slices.Equal(got, want) {
		t.Fatalf("at the first reading at the mark the guard ended %+v, want %+v; its log:\n%s", got, want, rig.log())
	}
	for _, e := range run.want[:max(run.atMark, 1)] {
		if got := guardNewRead(log, e.pid); got != run.newRead {
			t.Fatalf("the line of pid %d, killed at the reading at the mark, says new_read=%s, want %s", e.pid, got, run.newRead)
		}
	}
	for i, r := range run.after {
		grow(i + 1)
		pod.setAnon(at(r.hundredths))
		extra := r.after - interval
		if i == 0 {
			extra -= run.stall
		}
		rig.tickAfter(extra)
	}
	if got := guardEndedLines(log); !slices.Equal(got, run.want) {
		t.Fatalf("the guard ended %+v, want %+v; its log:\n%s", got, run.want, rig.log())
	}
	if last := run.want[len(run.want)-1].pid; run.lastNewRead != "" {
		if got := guardNewRead(log, last); got != run.lastNewRead {
			t.Fatalf("the last kill's line, of pid %d, says new_read=%s, want %s", last, got, run.lastNewRead)
		}
	}
	if stopped := guardLines(log, "stopped "); len(stopped) != 0 {
		t.Fatalf("the guard gave the rise up: %q", stopped)
	}
}

func TestControllerPodMemoryGuardEndsTheGrowerLeftAfterADipBelowTheMarkByItsGrowthSinceTheStaysFirstKill(t *testing.T) {
	t.Parallel()
	const limit = 8 * guardGiB
	latepool := []guardEnded{
		{1715, "new", "search", 0}, {1714, "grew", "reading", 0}, {1713, "grew", "reading", 0},
		{1712, "grew", "reading", 0}, {1711, "grew", "reading", 0}, {1710, "grew-since-kill", "reread", 0},
	}
	for _, run := range []guardLatepoolRun{
		{
			name: "three readings 2.6 MB below the mark (8g-latepool-r2)",
			band: []guardReplayReading{{7562, 0}, {7738, 101 * time.Millisecond}, {7945, 101 * time.Millisecond},
				{8137, 102 * time.Millisecond}, {8235, 101 * time.Millisecond}, {8235, 101 * time.Millisecond},
				{8257, 102 * time.Millisecond}},
			forksAt: 6,
			mark:    guardReplayReading{8571, 156 * time.Millisecond},
			after: []guardReplayReading{{8665, 129 * time.Millisecond}, {8584, 103 * time.Millisecond}, {8739, 105 * time.Millisecond},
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
			name: "the forks read twice by the band, three readings 1.7 MB below the mark (8g-latepool-r3)",
			band: []guardReplayReading{{7521, 0}, {7693, 102 * time.Millisecond}, {7873, 101 * time.Millisecond},
				{8059, 102 * time.Millisecond}, {8238, 102 * time.Millisecond}, {8238, 101 * time.Millisecond},
				{8248, 103 * time.Millisecond}, {8259, 106 * time.Millisecond}},
			forksAt: 6,
			mark:    guardReplayReading{8648, 179 * time.Millisecond},
			after: []guardReplayReading{{8668, 119 * time.Millisecond}, {8586, 106 * time.Millisecond}, {8739, 104 * time.Millisecond},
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
			name: "the growers forks of the parent, one reading 52 MB below the mark (8g-latefork2-r1)",
			band: []guardReplayReading{{7568, 0}, {7842, 101 * time.Millisecond}, {8109, 102 * time.Millisecond},
				{8237, 101 * time.Millisecond}, {8237, 101 * time.Millisecond}, {8256, 101 * time.Millisecond},
				{8256, 102 * time.Millisecond}, {8256, 102 * time.Millisecond}, {8256, 101 * time.Millisecond},
				{8256, 102 * time.Millisecond}, {8256, 102 * time.Millisecond}, {8256, 102 * time.Millisecond},
				{8256, 102 * time.Millisecond}, {8256, 102 * time.Millisecond}, {8256, 102 * time.Millisecond},
				{8256, 101 * time.Millisecond}, {8256, 102 * time.Millisecond}, {8256, 102 * time.Millisecond},
				{8256, 102 * time.Millisecond}, {8256, 102 * time.Millisecond}, {8256, 102 * time.Millisecond},
				{8256, 101 * time.Millisecond}, {8256, 102 * time.Millisecond}, {8256, 102 * time.Millisecond},
				{8256, 101 * time.Millisecond}},
			forksAt: 5,
			mark:    guardReplayReading{8551, 102 * time.Millisecond},
			after: []guardReplayReading{{8697, 117 * time.Millisecond}, {8613, 106 * time.Millisecond}, {8687, 105 * time.Millisecond},
				{8602, 103 * time.Millisecond}, {8440, 104 * time.Millisecond}, {8518, 102 * time.Millisecond}},
			limit:       limit,
			block:       4817117184,
			forkGrowers: true,
			lateForks:   true,
			grown:       []uint64{30, 64, 64, 128, 128, 128, 192},
			newRead:     "9:6",
			want: []guardEnded{
				{1715, "new", "search", 4817117184}, {1714, "grew", "reading", 4817117184}, {1713, "grew", "reading", 4817117184},
				{1712, "grew", "reading", 4817117184}, {1711, "grew", "reading", 4817117184},
				{1710, "grew-since-kill", "reread", 4817117184},
			},
			lastNewRead: "0:0",
		},
	} {
		t.Run(run.name, func(t *testing.T) { replayGuardLatepool(t, run) })
	}
}

func guardHeldBeside(t *testing.T, started ...guardProcess) (*guardRig, *lockedBuffer) {
	t.Helper()
	pod := controllerTree(t, map[int]uint64{ctlOmp: 2 * guardGiB})
	pod.add(guardProcess{pid: 1700, ppid: ctlCommand, exe: "/usr/bin/python3.13", args: []string{"python3", "pool.py"}, anon: guardGiB})
	rig := useGuardPod(t, pod, nil)
	m, log := controllerManager()
	serveControllerGuard(t, m, &pidGuard{})
	rig.started()
	for _, reading := range []uint64{3300, 3350} {
		pod.setAnon(reading * guardMiB)
		rig.tick()
	}
	pod.add(started...)
	pod.setAnon(3400 * guardMiB)
	rig.tick()
	pod.setAnon(3500 * guardMiB)
	rig.tick()
	return rig, log
}

func TestControllerPodMemoryGuardReadsAtTheMarkTheNewWithMemoryOfTheirOwnThenTheStartedSinceThenTheForks(t *testing.T) {
	t.Parallel()
	withOwn := guardProcess{pid: 1710, ppid: ctlCommand, exe: "/usr/bin/python3.13", args: []string{"python3", "worker.py"}, anon: 100 * guardMiB}
	fork := guardProcess{pid: 1701, ppid: 1700, exe: "/usr/bin/python3.13", args: []string{"python3", "pool.py"}, anon: guardGiB}
	started := guardProcess{pid: 1730, ppid: ctlCommand, exe: "/usr/bin/python3.13", args: []string{"python3", "grow.py"}, anon: 50 * guardMiB}
	interval := memoryguard.ControllerStart().Interval
	for _, tc := range []struct {
		name    string
		held    []guardProcess
		started []guardProcess
		stall   time.Duration
		want    guardEnded
		newRead string
	}{
		{"each group, the reads taking no time", []guardProcess{withOwn, fork}, []guardProcess{started}, 0,
			guardEnded{1710, "new", "search", 0}, "3:2"},
		{"each group, the reading at the mark one interval", []guardProcess{withOwn, fork}, []guardProcess{started}, interval,
			guardEnded{1710, "new", "reread", 0}, "1:1"},
		{"no held process with memory of its own, the reading at the mark one interval", []guardProcess{fork}, []guardProcess{started}, interval,
			guardEnded{1730, "new", "search", 0}, "1:1"},
		{"a fork alone, the reading at the mark one interval", []guardProcess{fork}, nil, interval,
			guardEnded{1700, "largest", "reread", 0}, "1:0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := controllerTree(t, map[int]uint64{ctlOmp: 2 * guardGiB})
			pod.add(guardProcess{pid: 1700, ppid: ctlCommand, exe: "/usr/bin/python3.13", args: []string{"python3", "pool.py"}, anon: guardGiB})
			rig := useGuardPod(t, pod, nil)
			var stall atomic.Int64
			wrapMemoryGuard(t, func(built func(memoryguard.Config) *memoryguard.Guard) func(memoryguard.Config) *memoryguard.Guard {
				return func(cfg memoryguard.Config) *memoryguard.Guard {
					cfg.Observe = func(time.Time, uint64, uint64) { rig.clock.advance(time.Duration(stall.Load())) }
					return built(cfg)
				}
			})
			m, log := controllerManager()
			serveControllerGuard(t, m, &pidGuard{})
			rig.started()
			for _, reading := range []uint64{3300, 3350} {
				pod.setAnon(reading * guardMiB)
				rig.tick()
			}
			pod.add(tc.held...)
			pod.setAnon(3400 * guardMiB)
			rig.tick()
			pod.add(tc.started...)
			pod.setAnon(3500 * guardMiB)
			stall.Store(int64(tc.stall))
			rig.tick()
			if got := guardEndedLines(log); !slices.Equal(got, []guardEnded{tc.want}) {
				t.Fatalf("at the mark the guard ended %+v, want %+v; its log:\n%s", got, tc.want, rig.log())
			}
			if got := guardNewRead(log, tc.want.pid); got != tc.newRead {
				t.Fatalf("the ended line of pid %d says new_read=%s, want %s", tc.want.pid, got, tc.newRead)
			}
		})
	}
}

func TestControllerPodMemoryGuardRanksANewProcessThatRunsAProgramOfItsOwnByItsWholeSize(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		exe  string
		args []string
	}{
		{"its parent's executable with other arguments", "/usr/bin/python3.13", []string{"python3", "worker.py"}},
		{"another executable with its parent's arguments", "/usr/bin/node", []string{"python3", "pool.py"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig, log := guardHeldBeside(t,
				guardProcess{pid: 1701, ppid: 1700, exe: "/usr/bin/python3.13", args: []string{"python3", "pool.py"}, anon: guardGiB + 2*guardMiB},
				guardProcess{pid: 1702, ppid: 1700, exe: tc.exe, args: tc.args, anon: 300 * guardMiB},
				guardProcess{pid: 1720, ppid: ctlCommand, exe: "/usr/bin/python3.13", args: []string{"python3", "idle.py"}, anon: 250 * guardMiB},
			)
			if kills := rig.signal.kills(); !slices.Equal(kills, []int{1702}) {
				t.Fatalf("at the mark the guard killed %v, want pid 1702 at its whole size; its log:\n%s", kills, rig.log())
			}
			if got, want := guardEndedLines(log), []guardEnded{{1702, "new", "reread", 0}}; !slices.Equal(got, want) {
				t.Fatalf("the guard ended %+v, want %+v", got, want)
			}
		})
	}
}

func guardNewRead(log *lockedBuffer, pid int) string {
	for _, line := range guardLines(log, fmt.Sprintf("ended pid=%d ", pid)) {
		for _, field := range guardEndedFields(line) {
			if value, ok := strings.CutPrefix(field, "new_read="); ok {
				return value
			}
		}
	}
	return ""
}

func guardEndedFields(line string) []string {
	before, _, _ := strings.Cut(strings.TrimPrefix(line, "launcher: memory guard: ended "), ` executable="`)
	return strings.Fields(before)
}

func TestControllerPodMemoryGuardRanksAHeldProcessThatHasRunAnotherProgramSinceTheBandReadItByItsWholeSize(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		args    []string
		anon    uint64
		want    guardEnded
		newRead string
	}{
		{"one that runs grow.py since", []string{"python3", "grow.py"}, 300 * guardMiB, guardEnded{1701, "new", "reread", 0}, "1:1"},
		{"a fork that still runs pool.py", []string{"python3", "pool.py"}, guardGiB, guardEnded{1700, "largest", "reread", 0}, "1:0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := controllerTree(t, map[int]uint64{ctlOmp: 2 * guardGiB})
			pod.add(guardProcess{pid: 1700, ppid: ctlCommand, exe: "/usr/bin/python3.13", args: []string{"python3", "pool.py"}, anon: guardGiB})
			rig := useGuardPod(t, pod, nil)
			m, log := controllerManager()
			serveControllerGuard(t, m, &pidGuard{})
			rig.started()
			for _, reading := range []uint64{3300, 3350} {
				pod.setAnon(reading * guardMiB)
				rig.tick()
			}
			pod.add(guardProcess{pid: 1701, ppid: 1700, exe: "/usr/bin/python3.13", args: []string{"python3", "pool.py"}, anon: guardGiB})
			pod.setAnon(3400 * guardMiB)
			rig.tick()
			if kills := rig.signal.kills(); len(kills) != 0 {
				t.Fatalf("in the band the guard killed %v, want nothing; its log:\n%s", kills, rig.log())
			}

			pod.add(guardProcess{pid: 1701, ppid: 1700, exe: "/usr/bin/python3.13", args: tc.args, anon: tc.anon})
			pod.setAnon(3500 * guardMiB)
			rig.tick()
			if got := guardEndedLines(log); !slices.Equal(got, []guardEnded{tc.want}) {
				t.Fatalf("at the mark the guard ended %+v, want %+v; its log:\n%s", got, tc.want, rig.log())
			}
			if got := guardNewRead(log, tc.want.pid); got != tc.newRead {
				t.Fatalf("the ended line of pid %d says new_read=%s, want %s", tc.want.pid, got, tc.newRead)
			}
		})
	}
}

func TestControllerPodMemoryGuardEndsAGrowerReadOnceAtTheBandsLastReadingBeforeAnOlderLargerSleeper(t *testing.T) {
	t.Parallel()
	const parent, block = 1700, 1536 * guardMiB
	pod := controllerTree(t, map[int]uint64{ctlOmp: guardGiB})
	pod.add(guardProcess{pid: parent, ppid: ctlCommand, exe: "/usr/bin/python3.13", args: guardLatepoolArgs, anon: block})
	for i := range 3 {
		pod.add(guardProcess{pid: parent + 1 + i, ppid: parent, exe: "/usr/bin/python3.13", args: guardLatepoolArgs, anon: block + guardMiB})
	}
	rig := useGuardPod(t, pod, nil)
	m, log := controllerManager()
	serveControllerGuard(t, m, &pidGuard{})
	rig.started()
	for _, reading := range []uint64{3300, 3350} {
		pod.setAnon(reading * guardMiB)
		rig.tick()
	}
	for j := range 6 {
		pod.add(guardProcess{pid: parent + 10 + j, ppid: parent, exe: "/usr/bin/python3.13", args: guardGrowArgs, anon: uint64(4+j) * guardMiB})
	}
	pod.setAnon(3400 * guardMiB)
	rig.tick()
	if kills := rig.signal.kills(); len(kills) != 0 {
		t.Fatalf("in the band the guard killed %v, want nothing; its log:\n%s", kills, rig.log())
	}
	pod.setAnon(guardHigh)
	rig.tick()
	if got, want := guardEndedLines(log), []guardEnded{{parent + 15, "new", "reread", 0}}; !slices.Equal(got, want) {
		t.Fatalf("at the mark the guard ended %+v, want the largest grower %+v and no sleeper; its log:\n%s", got, want, rig.log())
	}
}

func TestControllerPodMemoryGuardReadsTheNewestStartedSinceTheBandWithinHalfAnIntervalAndEndsTheLargestItRead(t *testing.T) {
	t.Parallel()
	const pool, block, older, newer = 1700, 1536 * guardMiB, 1710, 1711
	for _, tc := range []struct {
		name string
		mark time.Duration
		want int
		size uint64
	}{
		{"the reading at the mark past the budget", 80 * time.Millisecond, newer, 100 * guardMiB},
		{"no time at the reading at the mark", 0, older, 300 * guardMiB},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := controllerTree(t, map[int]uint64{ctlOmp: guardGiB})
			for i := range 4 {
				parent := ctlCommand
				if i > 0 {
					parent = pool
				}
				pod.add(guardProcess{pid: pool + i, ppid: parent, exe: "/usr/bin/python3.13", args: []string{"python3", "pool.py"}, anon: block})
			}
			rig := useGuardPod(t, pod, nil)
			var atMark atomic.Int64
			wrapMemoryGuard(t, func(built func(memoryguard.Config) *memoryguard.Guard) func(memoryguard.Config) *memoryguard.Guard {
				return func(cfg memoryguard.Config) *memoryguard.Guard {
					cfg.Observe = func(time.Time, uint64, uint64) { rig.clock.advance(time.Duration(atMark.Load())) }
					return built(cfg)
				}
			})
			m, log := controllerManager()
			serveControllerGuard(t, m, &pidGuard{})
			rig.started()
			for _, reading := range []uint64{3300, 3320} {
				pod.setAnon(reading * guardMiB)
				rig.tick()
			}

			command := func(pid int, anon uint64) guardProcess {
				return guardProcess{pid: pid, ppid: ctlCommand, exe: "/usr/bin/python3.13", args: []string{"python3", "grow.py"}, anon: anon}
			}
			pod.add(command(older, 300*guardMiB), command(newer, 100*guardMiB))
			pod.setAnon(guardHigh)
			atMark.Store(int64(tc.mark))
			rig.tick()
			if kills := rig.signal.kills(); !slices.Equal(kills, []int{tc.want}) {
				t.Fatalf("at the mark the guard killed %v, want %d; its log:\n%s", kills, tc.want, rig.log())
			}
			ended := fmt.Sprintf("launcher: memory guard: ended pid=%d role=controller size=%d reading=%d ", tc.want, tc.size, guardHigh)
			if got := guardLines(log, "ended "); len(got) != 1 || !strings.HasPrefix(got[0], ended) {
				t.Fatalf("the ended lines are %q, want one starting %q", got, ended)
			}
		})
	}
}

func TestControllerPodMemoryGuardEndsTheGrowerNextAfterAKillWhereReadingsComeWiderApartThanTheWindow(t *testing.T) {
	t.Parallel()
	const pool, block = 1700, 1536 * guardMiB
	pod := controllerTree(t, map[int]uint64{ctlOmp: guardGiB})
	for i := range 4 {
		parent := ctlCommand
		if i > 0 {
			parent = pool
		}
		pod.add(guardProcess{pid: pool + i, ppid: parent, exe: "/usr/bin/python3.13", args: []string{"python3", "pool.py"}, anon: block})
	}
	grower := guardProcess{pid: pool + 10, ppid: ctlCommand, exe: "/usr/bin/python3.13", args: []string{"python3", "grow.py"}, anon: 1000 * guardMiB}
	pod.add(grower)
	rig := useGuardPod(t, pod, nil)
	m, log := controllerManager()
	serveControllerGuard(t, m, &pidGuard{})
	rig.started()
	for _, inTheBand := range []uint64{3300, 3400} {
		pod.setAnon(inTheBand * guardMiB)
		rig.tick()
	}
	reading := func() uint64 { return guardGiB + block + grower.anon }
	pod.setAnon(reading())
	rig.tick()
	if kills := rig.signal.kills(); !slices.Equal(kills, []int{pool}) {
		t.Fatalf("at the mark the guard killed %v, want the pool's parent %d, the largest where nothing grew; its log:\n%s", kills, pool, rig.log())
	}

	grower.anon += 64 * guardMiB
	pod.add(grower)
	pod.setAnon(reading())
	rig.tickAfter(300 * time.Millisecond)
	if kills := rig.signal.kills(); !slices.Equal(kills, []int{pool, grower.pid}) {
		t.Fatalf("400 ms after the kill the guard killed %v, want the grower %d next and not another worker; its log:\n%s",
			kills, grower.pid, rig.log())
	}
	ended := fmt.Sprintf("launcher: memory guard: ended pid=%d role=controller size=%d reading=%d ", grower.pid, 1064*guardMiB, reading())
	if got := guardLines(log, "ended "); len(got) != 2 || !strings.HasPrefix(got[1], ended) {
		t.Fatalf("the ended lines are %q, want the second starting %q", got, ended)
	}
	if stopped := guardLines(log, "stopped "); len(stopped) != 0 {
		t.Fatalf("the guard gave the rise up while the grower grew: %q", stopped)
	}
	if reports := waitingReports(m); len(reports) != 2 || reports[1].PID != grower.pid {
		t.Fatalf("the controller's manager holds the reports %+v, want the parent's and then the grower's", reports)
	}
}

func TestControllerPodMemoryGuardMeasuresGrowthSinceAKillOnHeldSizesFromTheSizesTheDecisionRead(t *testing.T) {
	t.Parallel()
	pod := controllerTree(t, map[int]uint64{ctlOmp: 2 * guardGiB})
	sizes := map[int]uint64{1710: 200 * guardMiB, 1711: 210 * guardMiB, 1712: 220 * guardMiB}
	put := func() {
		for pid, size := range sizes {
			pod.add(guardProcess{pid: pid, ppid: ctlCommand, exe: "/usr/bin/python3.13", args: []string{"python3", "grow.py"}, anon: size})
		}
	}
	step := func() {
		for pid := range sizes {
			sizes[pid] += 64 * guardMiB
		}
		put()
	}
	put()
	pod.setAnon(3200 * guardMiB)
	rig := useGuardPod(t, pod, nil)
	rig.signal.afterKill = func(pid int) {
		delete(sizes, pid)
		if pid == 1712 {
			step()
		}
	}
	m, log := controllerManager()
	serveControllerGuard(t, m, &pidGuard{})
	rig.started()
	for _, inTheBand := range []uint64{3300, 3400} {
		step()
		pod.setAnon(inTheBand * guardMiB)
		rig.tick()
	}
	if kills := rig.signal.kills(); len(kills) != 0 {
		t.Fatalf("in the band the guard killed %v, want nothing; its log:\n%s", kills, rig.log())
	}

	pod.setAnon(3500 * guardMiB)
	rig.tick()
	if got, want := guardEndedLines(log), []guardEnded{{1712, "grew", "band", 0}}; !slices.Equal(got, want) {
		t.Fatalf("at the first reading at the mark the guard ended %+v, want %+v; its log:\n%s", got, want, rig.log())
	}

	pod.setAnon(3528 * guardMiB)
	rig.tick()
	if kills := rig.signal.kills(); !slices.Equal(kills, []int{1712, 1711}) {
		t.Fatalf("at the first reading after the exit the guard killed %v, want [1712 1711]; its log:\n%s", kills, rig.log())
	}
	ended := fmt.Sprintf("launcher: memory guard: ended pid=1711 role=controller size=%d reading=%d ", 402*guardMiB, 3528*guardMiB)
	if got := guardLines(log, "ended "); len(got) != 2 || !strings.HasPrefix(got[1], ended) {
		t.Fatalf("the ended lines are %q, want the second starting %q", got, ended)
	}
	if stopped := guardLines(log, "stopped "); len(stopped) != 0 {
		t.Fatalf("the guard gave the rise up: %q", stopped)
	}
}

func TestControllerPodMemoryGuardGoesOnForAGrowerItCouldNotReadAtAReadingAfterTheKill(t *testing.T) {
	t.Parallel()
	pod := controllerTree(t, map[int]uint64{ctlOmp: 2 * guardGiB})
	command := func(pid int, program string, anon uint64) guardProcess {
		return guardProcess{pid: pid, ppid: ctlCommand, exe: "/usr/bin/python3.13", args: []string{"python3", program}, anon: anon}
	}
	grower := command(1701, "grow.py", 300*guardMiB)
	pod.add(command(1700, "big.py", 900*guardMiB), grower, command(1702, "idle.py", 600*guardMiB))
	pod.setAnon(guardHigh)
	rig := useGuardPod(t, pod, nil)
	m, log := controllerManager()
	serveControllerGuard(t, m, &pidGuard{})
	rig.started()
	if kills := rig.signal.kills(); !slices.Equal(kills, []int{1700}) {
		t.Fatalf("at the first reading, at the mark, the guard killed %v, want the largest, 1700; its log:\n%s", kills, rig.log())
	}

	grower.anon, grower.unreadableSmaps = 364*guardMiB, true
	pod.add(grower)
	rig.tickAfter(300 * time.Millisecond)
	if kills := rig.signal.kills(); !slices.Equal(kills, []int{1700}) {
		t.Fatalf("at the reading that could not read pid 1701 the guard killed %v, want nothing more; its log:\n%s", kills, rig.log())
	}
	grower.unreadableSmaps = false
	pod.add(grower)
	rig.tickAfter(300 * time.Millisecond)
	if kills := rig.signal.kills(); !slices.Equal(kills, []int{1700, 1701}) {
		t.Fatalf("at the reading after, the guard killed %v, want pid 1701, grown since the kill, next; its log:\n%s", kills, rig.log())
	}
	if stopped := guardLines(log, "stopped "); len(stopped) != 0 {
		t.Fatalf("the guard gave the rise up while pid 1701 grew: %q", stopped)
	}
}

func TestControllerPodMemoryGuardEndsTheLargestNewProcessAfterAKillBeforeALargerIdleOneOrAGrowerAndTheLargestWhereNoneApplies(t *testing.T) {
	t.Parallel()
	const first, idle, grower, newer, newest = 1700, 1701, 1710, 1720, 1721
	pod := controllerTree(t, map[int]uint64{ctlOmp: 2 * guardGiB})
	command := func(pid int, anon uint64) guardProcess {
		return guardProcess{pid: pid, ppid: ctlCommand, exe: "/usr/bin/python3.13", args: []string{"python3", "work.py"}, anon: anon}
	}
	pod.add(command(first, 1000*guardMiB), command(idle, 900*guardMiB), command(grower, 300*guardMiB))
	rig := useGuardPod(t, pod, nil)
	m, log := controllerManager()
	serveControllerGuard(t, m, &pidGuard{})
	rig.started()
	step := func(what string, reading uint64, extra time.Duration, want ...int) {
		t.Helper()
		pod.setAnon(reading)
		rig.tickAfter(extra)
		if kills := rig.signal.kills(); !slices.Equal(kills, want) {
			t.Fatalf("%s: the guard killed %v, want %v; its log:\n%s", what, kills, want, rig.log())
		}
	}
	step("at the band's first reading", 3300*guardMiB, 0)
	step("at the band's second reading", 3400*guardMiB, 0)
	step("at the first reading at the mark", guardHigh, 0, first)

	pod.add(command(grower, 364*guardMiB), command(newer, 200*guardMiB), command(newest, 100*guardMiB))
	step("400 ms after the kill", guardHigh, 300*time.Millisecond, first, newer)
	step("at the next reading, fallen, with one read of the newest before it", 3550*guardMiB, 0, first, newer, newest)
	step("at the reading after, fallen, with pid 1710 grown since the stay's first kill", 3540*guardMiB, 0, first, newer, newest, grower)
	step("at the reading after, fallen and with nothing grown or new", 3530*guardMiB, 0, first, newer, newest, grower, idle)
	if stopped := guardLines(log, "stopped "); len(stopped) != 0 {
		t.Fatalf("the guard gave the rise up: %q", stopped)
	}
	ended := guardLines(log, "ended ")
	rules := []string{" rule=largest sizes=band ", " rule=new sizes=reading ", " rule=new sizes=reading ", " rule=grew-since-kill sizes=reading ",
		" rule=largest sizes=reading "}
	if len(ended) != len(rules) {
		t.Fatalf("the ended lines are %q, want %d", ended, len(rules))
	}
	for i, rule := range rules {
		if !strings.Contains(ended[i], rule) {
			t.Errorf("ended line %d is %q, want it to hold %q", i, ended[i], rule)
		}
	}
}

func TestControllerPodMemoryGuardEndsOneKernelForARiseThatIsOhMyPisOwn(t *testing.T) {
	t.Parallel()
	pod := controllerTree(t, map[int]uint64{ctlOmp: 2000 * guardMiB, ctlEval: 600 * guardMiB, ctlKernel: 500 * guardMiB})
	rig := useGuardPod(t, pod, nil)
	m, log := controllerManager()
	serveControllerGuard(t, m, &pidGuard{})
	rig.started()
	omp := guardProcess{pid: ctlOmp, ppid: ctlShim, exe: controllerOmp, args: []string{controllerOmp, "--mode", "rpc"}, anon: 2000 * guardMiB}
	grow := func(reading uint64) {
		omp.anon += 100 * guardMiB
		pod.add(omp)
		pod.setAnon(reading * guardMiB)
	}
	for _, reading := range []uint64{3200, 3300, 3400, 3500} {
		grow(reading)
		rig.tick()
	}
	if kills := rig.signal.kills(); !slices.Equal(kills, []int{ctlEval}) {
		t.Fatalf("at the mark the guard killed %v, want the larger idle kernel %d; its log:\n%s", kills, ctlEval, rig.log())
	}
	settings := memoryguard.ControllerStart()
	grow(3600)
	rig.tickAfter(settings.Wait - 2*settings.Interval)
	grow(3700)
	rig.tick()
	for _, reading := range []uint64{3800, 3900, 4000} {
		grow(reading)
		rig.tick()
	}
	if kills := rig.signal.kills(); !slices.Equal(kills, []int{ctlEval}) {
		t.Fatalf("the guard killed %v, want the JavaScript kernel %d alone and not the Python kernel %d; its log:\n%s",
			kills, ctlEval, ctlKernel, rig.log())
	}
	want := fmt.Sprintf("launcher: memory guard: stopped for this rise reason=not fallen reading=%d endable=%d ", 3700*guardMiB, 500*guardMiB)
	if stopped := guardLines(log, "stopped "); len(stopped) != 1 || !strings.HasPrefix(stopped[0], want) {
		t.Fatalf("the stopped lines are %q, want one starting %q", stopped, want)
	}
	if reports := waitingReports(m); len(reports) != 1 || reports[0].PID != ctlEval {
		t.Fatalf("the controller's manager holds the reports %+v, want the JavaScript kernel's alone", reports)
	}
}

func TestControllerPodMemoryGuardTurnsOffWhereItCannotReadThePod(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		spoil  func(pod *guardPod) error
		reason string
	}{
		{"no meminfo", func(pod *guardPod) error { return os.Remove(filepath.Join(pod.proc, "meminfo")) },
			"off reason=no readable AnonPages in "},
		{"a meminfo with no AnonPages", func(pod *guardPod) error {
			return os.WriteFile(filepath.Join(pod.proc, "meminfo"), []byte("MemTotal:       20971520 kB\nShmem:              32 kB\n"), 0o644)
		}, "off reason=no AnonPages line in "},
		{"no limit", func(pod *guardPod) error { return os.Remove(filepath.Join(pod.cgroup, "memory.limit_in_bytes")) },
			"off reason=no readable limit in "},
		{"a limit that reads as no limit", func(pod *guardPod) error { pod.setLimit(9223372036854771712); return nil },
			"off reason=the limit 9223372036854771712 in "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := controllerTree(t, map[int]uint64{ctlOmp: 2 * guardGiB, ctlKernel: 900 * guardMiB})
			pod.setAnon(guardHigh)
			if err := tc.spoil(pod); err != nil {
				t.Fatal(err)
			}
			rig := useGuardPod(t, pod, nil)
			m, log := controllerManager()
			serveControllerGuard(t, m, &pidGuard{})
			if !testwait.Holds(waitBound(t), testwait.Poll, func() bool { return len(guardLines(log, "off ")) > 0 }) {
				t.Fatalf("the guard wrote no off line; its log:\n%s", log.String())
			}
			if lines := guardLines(log, ""); len(lines) != 1 || !strings.HasPrefix(lines[0], "launcher: memory guard: "+tc.reason) {
				t.Fatalf("the guard's lines are %q, want one off line starting %q", lines, tc.reason)
			}
			if kills, reports := rig.signal.kills(), waitingReports(m); len(kills) != 0 || len(reports) != 0 {
				t.Fatalf("a guard that is off killed %v and reported %+v, want nothing", kills, reports)
			}
		})
	}
}

func TestControllerPodMemoryGuardRunsOnlyInTheContainersFirstProcess(t *testing.T) {
	t.Parallel()
	useContainerInit(t, false)
	noGuard(t, "a launcher that is not the container's first process built a memory guard")
	g := runControllerLauncher(t)
	g.acceptController(memoryGuardAck(70, 10, 5, 100))
	g.stop(1)
	want := fmt.Sprintf("launcher: memory guard: off reason=the launcher is pid %d, not the container's first process, so it neither sees nor owns every process of the container",
		os.Getpid())
	if got := guardLines(g.stderr, ""); !slices.Equal(got, []string{want}) {
		t.Fatalf("the launcher's memory guard lines are %q, want %q alone", got, want)
	}

	m, log := controllerManager()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	select {
	case <-serveMemoryGuard(ctx, launcherFor(t, Config{Roles: []string{"controller"}, RolesDir: t.TempDir()}), []*manager{m}, &pidGuard{}):
	default:
		t.Fatal("serveMemoryGuard left something running in a launcher that runs no guard")
	}
	if m.memoryGuard != nil || m.memoryWake != nil {
		t.Fatalf("the controller's manager holds the guard %v and the wake %v, want neither", m.memoryGuard, m.memoryWake)
	}
	if got := guardLines(log, ""); !slices.Equal(got, []string{want}) {
		t.Fatalf("the controller's memory guard lines are %q, want %q alone", got, want)
	}
}

func TestControllerPodMemoryGuardRunsAtTheDefaultsUntilAnAcknowledgementsSettings(t *testing.T) {
	t.Parallel()
	const first, second, third = 1650, 1651, 1652
	pod := newGuardPod(t)
	pod.add(
		guardProcess{pid: first, ppid: guardSelf, exe: "/usr/bin/python3.13", args: []string{"python3", "first.py"}, anon: 900 * guardMiB},
	)
	rig := useGuardPod(t, pod, nil)
	g := runControllerLauncherOf(t, Config{StopGrace: 2 * time.Second, selfPID: guardSelf})
	rig.started()
	started := fmt.Sprintf("launcher: memory guard: started act_percent=85 floor_percent=10 wait=1s interval=100ms limit=%d reading=%d", guardLimit, guardLow)
	if got := guardLines(g.stderr, "started "); !slices.Equal(got, []string{started}) {
		t.Fatalf("the guard's start lines are %q, want %q", got, started)
	}
	controller := memoryguard.Defaults()
	controller.ActPercent, controller.Wait = 85, time.Second
	if got := memoryguard.ControllerStart(); got != controller {
		t.Fatalf("the controller pod's defaults are %+v, want an issue pod's with an act share of 85 and a wait of 1s, %+v", got, controller)
	}
	kill := func(what string, reading uint64, want ...int) {
		t.Helper()
		pod.setAnon(reading)
		rig.tick()
		if kills := rig.signal.kills(); !slices.Equal(kills, want) {
			t.Fatalf("%s the guard killed %v at %d%% of the limit, want %v; its log:\n%s", what, kills, reading*100/guardLimit, want, rig.log())
		}
		pod.setAnon(guardLow)
		rig.tick()
	}
	report := func(conn *roleConn, pid int, sequence uint64) {
		t.Helper()
		if r := conn.nextMemoryKill(); r.PID != pid || r.Sequence != sequence || r.Guard != rig.id() {
			t.Fatalf("the controller's connection carries %+v, want the report of pid %d, sequence %d of guard %s", r, pid, sequence, rig.id())
		}
	}
	kill("before any acknowledgement, at the default act share of 85%,", guardLimit/100*86, first)

	conn := g.acceptController(memoryGuardAck(70, shimwire.MemoryGuardFloorDefault, shimwire.MemoryGuardControllerWaitDefault, shimwire.MemoryGuardIntervalDefault))
	at70 := "launcher: memory guard: settings act_percent=70 floor_percent=10 wait=1s interval=100ms"
	if got := guardLines(g.stderr, "settings "); !slices.Equal(got, []string{at70}) {
		t.Fatalf("after the acknowledgement the guard's settings lines are %q, want %q", got, at70)
	}
	if result := conn.start(shimwire.LauncherStart{ID: "start-1", Generation: 1, Argv: []string{"/bin/sleep", "600"}}); !result.OK {
		t.Fatalf("the start is answered %+v, want the controller's process running", result)
	}
	roleInit := conn.latest.Child.PID
	pod.add(
		guardProcess{pid: roleInit, ppid: guardSelf, exe: "/bin/sleep", args: []string{"sleep", "600"}, ns: controllerNamespace},
		guardProcess{pid: second, ppid: roleInit, exe: "/usr/bin/python3.13", args: []string{"python3", "second.py"}, ns: controllerNamespace, anon: 800 * guardMiB},
		guardProcess{pid: third, ppid: roleInit, exe: "/usr/bin/python3.13", args: []string{"python3", "third.py"}, ns: controllerNamespace, anon: 700 * guardMiB},
	)
	kill("at an act share of 70%", guardLimit/100*75, first, second)
	report(conn, second, 2)

	g.dropConnection()
	again := g.acceptController(memoryGuardAck(60, 5, 3, 500))
	at60 := "launcher: memory guard: settings act_percent=60 floor_percent=5 wait=3s interval=500ms"
	if got := guardLines(g.stderr, "settings "); !slices.Equal(got, []string{at70, at60}) {
		t.Fatalf("after the next connection's acknowledgement the guard's settings lines are %q, want %q", got, []string{at70, at60})
	}
	kill("at an act share of 60%", guardLimit/100*65, first, second, third)
	report(again, third, 3)
	if got := guardLines(g.stderr, "started "); !slices.Equal(got, []string{started}) {
		t.Fatalf("the guard's start lines are %q, want its one start line %q", got, started)
	}

	rig.tickAfter(time.Hour)
	hours := guardLines(g.stderr, "hour ")
	if len(hours) != 1 || !strings.HasPrefix(hours[0], "launcher: memory guard: hour start=2026-11-14T03:00:00Z end=2026-11-14T04:00:00Z ") {
		t.Fatalf("the hourly lines are %q, want one for the hour from the guard's first reading", hours)
	}
}

func TestControllerPodMemoryGuardTurnsOffOnAnAcknowledgementWithNoSettings(t *testing.T) {
	t.Parallel()
	const grower = 1660
	pod := newGuardPod(t)
	pod.add(guardProcess{pid: grower, ppid: guardSelf, exe: "/usr/bin/python3.13", args: []string{"python3", "grow.py"}, anon: 900 * guardMiB})
	rig := useGuardPod(t, pod, nil)
	g := runControllerLauncherOf(t, Config{StopGrace: 2 * time.Second, selfPID: guardSelf})
	rig.started()
	g.acceptController(shimwire.LauncherHelloAck{})
	want := "launcher: memory guard: off: the daemon's acknowledgement carries no settings"
	if got := guardLines(g.stderr, "off"); !slices.Equal(got, []string{want}) {
		t.Fatalf("the guard's off lines are %q, want %q", got, want)
	}
	pod.setAnon(guardHigh)
	rig.tick()
	rig.tick()
	if kills := rig.signal.kills(); len(kills) != 0 {
		t.Fatalf("a guard the acknowledgement turned off killed %v at the mark, want nothing; its log:\n%s", kills, rig.log())
	}
}

const (
	rolesDirCtlInit = 1680 + iota
	rolesDirCtlShim
	rolesDirCtlOmp
	rolesDirCtlKernel
	rolesDirCtlCommand
)

func rolesDirControllerTree(t *testing.T) *guardPod {
	t.Helper()
	exe := launcherExe(t)
	launcher := guardSelf
	pod := newGuardPod(t)
	pod.addLauncher(exe, 0)
	pod.add(
		guardProcess{pid: rolesDirCtlInit, ppid: launcher, exe: exe, args: []string{"legion", "launcher", "role-init", "--role", "controller"}, anon: 1900 * guardMiB},
		guardProcess{pid: rolesDirCtlShim, ppid: rolesDirCtlInit, exe: exe, args: []string{"legion", shimArgument, "--connect", "tcp://daemon", "--", controllerOmp}, anon: 1800 * guardMiB},
		guardProcess{pid: rolesDirCtlOmp, ppid: rolesDirCtlShim, exe: controllerOmp, args: []string{controllerOmp, "--mode", "rpc"}, anon: 1700 * guardMiB},
		guardProcess{pid: rolesDirCtlKernel, ppid: rolesDirCtlOmp, exe: "/usr/bin/python3.13", args: []string{"python3", "-u", "/tmp/omp-python-kernel.py"}, anon: 900 * guardMiB},
		guardProcess{pid: rolesDirCtlCommand, ppid: rolesDirCtlOmp, exe: "/usr/bin/bash", args: []string{"bash", "-c", "make -j8"}, anon: 800 * guardMiB},
	)
	return pod
}

func rolesDirController(t *testing.T, token, connect string) (Config, []*manager, *pidGuard, *lockedBuffer) {
	t.Helper()
	rolesDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(rolesDir, "controller", RoleLauncherDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rolesDir, "controller", RoleLauncherDir, LauncherTokenFile), []byte(token+"\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	stderr := &lockedBuffer{}
	cfg := launcherFor(t, Config{
		Connect: connect, Sandbox: "legion-legion-controller", PodUID: "pod-1",
		RolesDir: rolesDir, Roles: []string{"controller"}, Stdout: stderr, Stderr: stderr, StopGrace: 2 * time.Second, selfPID: guardSelf,
	})
	pids := &pidGuard{}
	managers, err := newManagers(cfg, pids)
	if err != nil {
		t.Fatal(err)
	}
	m := managers[0]
	m.mu.Lock()
	m.child = &child{generation: 1, pid: rolesDirCtlInit}
	m.mu.Unlock()
	return cfg, managers, pids, stderr
}

func TestControllerPodGuardStartsAtItsPresentSettings(t *testing.T) {
	t.Parallel()
	pod := rolesDirControllerTree(t)
	rig := useGuardPod(t, pod, nil)
	asked := askedGuard(t)
	launch, managers, pids, log := rolesDirController(t, ownToken("launcher-token-controller"), "tcp://127.0.0.1:1")
	ctx, cancel := context.WithCancel(context.Background())
	guarded := serveMemoryGuard(ctx, launch, managers, pids)
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the memory guard's return after its context ended", guarded)
	})
	rig.started()
	start := memoryguard.Settings{ActPercent: 85, FloorPercent: 10, Wait: time.Second, Interval: 100 * time.Millisecond}
	if cfg := asked(); cfg.Start != start || cfg.IssuePod {
		t.Fatalf("the controller's launcher built its guard to start at %+v, as an issue pod's %t; want %+v, as no issue pod's", cfg.Start, cfg.IssuePod, start)
	}
	started := fmt.Sprintf("launcher: memory guard: started act_percent=85 floor_percent=10 wait=1s interval=100ms limit=%d reading=%d", guardLimit, guardLow)
	if got := guardLines(log, "started "); !slices.Equal(got, []string{started}) {
		t.Fatalf("the guard's start lines are %q, want %q", got, started)
	}
	pod.setAnon(guardLimit / 100 * 80)
	rig.tick()
	if kills := rig.signal.kills(); len(kills) != 0 {
		t.Fatalf("before any hello the guard killed %v at 80%% of the limit, want nothing below the controller's mark of 85%%; its log:\n%s", kills, rig.log())
	}
	pod.setAnon(guardLimit / 100 * 86)
	rig.tick()
	if kills := rig.signal.kills(); !slices.Equal(kills, []int{rolesDirCtlKernel}) {
		t.Fatalf("before any hello the guard killed %v at 86%% of the limit, want the Python kernel %d; its log:\n%s", kills, rolesDirCtlKernel, rig.log())
	}
}

func TestControllerPodMemoryGuardRunsInTheRolesDirFormAtTheControllerPodsSettings(t *testing.T) {
	t.Parallel()
	pod := rolesDirControllerTree(t)
	rig := useGuardPod(t, pod, nil)
	token := ownToken("launcher-token-controller")
	listener := listenForLauncher(t, token)
	cfg, managers, pids, stderr := rolesDirController(t, token, "tcp://"+listener.Addr().String())
	m := managers[0]
	ctx, cancel := context.WithCancel(context.Background())
	guarded := serveMemoryGuard(ctx, cfg, managers, pids)
	served := make(chan struct{})
	go func() {
		defer close(served)
		_, err := m.serve(ctx, listener.Addr().String(), testDialTCP)
		listener.codeReturned(err)
	}()
	t.Cleanup(func() {
		cancel()
		for what, done := range map[string]<-chan struct{}{"the controller's connection": served, "the memory guard": guarded} {
			select {
			case <-done:
			case <-time.After(cleanupBound(t)):
				t.Errorf("%s did not return after its context ended; the launcher's log: %s", what, stderr.String())
			}
		}
	})
	rig.started()
	conn := acceptRole(t, listener)
	if conn.hello.Role != "controller" || conn.hello.Token != token {
		t.Fatalf("hello = %#v, want the controller's from its roles directory", conn.hello)
	}
	conn.acknowledgeWith(memoryGuardAck(70, shimwire.MemoryGuardFloorDefault, shimwire.MemoryGuardControllerWaitDefault, shimwire.MemoryGuardIntervalDefault))
	at70 := "launcher: memory guard: settings act_percent=70 floor_percent=10 wait=1s interval=100ms"
	if got := guardLines(stderr, "settings "); !slices.Equal(got, []string{at70}) {
		t.Fatalf("after the controller's first acknowledgement the guard's settings lines are %q, want %q; the launcher's log:\n%s", got, at70, stderr.String())
	}

	rise := func(want ...int) {
		t.Helper()
		pod.setAnon(guardLimit / 100 * 75)
		rig.tick()
		if kills := rig.signal.kills(); !slices.Equal(kills, want) {
			t.Fatalf("at 75%% of the limit the guard killed %v, want %v and never the role-init, the shim or Oh My Pi; its log:\n%s", kills, want, rig.log())
		}
		pod.setAnon(guardLow)
		rig.tick()
	}
	rise(rolesDirCtlKernel)
	rise(rolesDirCtlKernel, rolesDirCtlCommand)
	rise(rolesDirCtlKernel, rolesDirCtlCommand)
	if stopped := guardLines(stderr, "stopped for this rise reason=nothing to end "); len(stopped) != 1 || !strings.Contains(stopped[0], " endable=0 ") {
		t.Fatalf("the stopped lines are %q, want one with nothing it may end; its log:\n%s", stopped, rig.log())
	}
	ended := guardLines(stderr, "ended ")
	for i, pid := range []int{rolesDirCtlKernel, rolesDirCtlCommand} {
		if r := conn.nextMemoryKill(); r.PID != pid || r.Sequence != uint64(i+1) || r.Guard != rig.id() {
			t.Errorf("the controller's connection carries %+v as its report %d, want pid %d, sequence %d of guard %s", r, i+1, pid, i+1, rig.id())
		}
		if want := fmt.Sprintf("launcher: memory guard: ended pid=%d role=controller ", pid); i >= len(ended) || !strings.HasPrefix(ended[i], want) {
			t.Errorf("the guard's ended lines are %q, want line %d to start %q", ended, i, want)
		}
	}
}

func TestControllerPodMemoryGuardTurnsOffOnAPanicInItsLoopAndTheLauncherServesOn(t *testing.T) {
	t.Parallel()
	const grower = 1670
	pod := newGuardPod(t)
	pod.add(guardProcess{pid: grower, ppid: guardSelf, exe: "/usr/bin/python3.13", args: []string{"python3", "grow.py"}, anon: 900 * guardMiB})
	rig := useGuardPod(t, pod, nil)
	var panicking atomic.Bool
	wrapMemoryGuard(t, func(built func(memoryguard.Config) *memoryguard.Guard) func(memoryguard.Config) *memoryguard.Guard {
		return func(cfg memoryguard.Config) *memoryguard.Guard {
			cfg.Observe = func(time.Time, uint64, uint64) {
				if panicking.Load() {
					panic("a test's Observe panics")
				}
			}
			return built(cfg)
		}
	})
	g := runControllerLauncherOf(t, Config{StopGrace: 2 * time.Second, selfPID: guardSelf})
	rig.started()
	g.acceptController(controllerDefaultsAck())
	panicking.Store(true)
	pod.setAnon(guardHigh)
	w := rig.pending
	w.fire <- rig.clock.advance(w.d)
	if !testwait.Holds(waitBound(t), testwait.Poll, func() bool { return len(guardLines(g.stderr, "off ")) > 0 }) {
		t.Fatalf("the guard wrote no off line after its Observe panicked; the launcher's log:\n%s", g.stderr.String())
	}
	want := "launcher: memory guard: off reason=panic: a test's Observe panics at "
	if off := guardLines(g.stderr, "off "); len(off) != 1 || !strings.HasPrefix(off[0], want) || !strings.Contains(off[0], "memoryguard_test.go:") {
		t.Fatalf("the guard's off lines are %q, want one starting %q that names this test's file", off, want)
	}
	if kills := rig.signal.kills(); len(kills) != 0 {
		t.Fatalf("a guard whose loop panicked killed %v at the mark, want nothing; its log:\n%s", kills, rig.log())
	}
	before := guardLines(g.stderr, "settings ")
	g.dropConnection()
	g.acceptController(memoryGuardAck(70, 10, 1, 100))
	if got := guardLines(g.stderr, "settings "); !slices.Equal(got, before) {
		t.Fatalf("after the panic the settings lines are %q, want those from before, %q: the guard is off for good", got, before)
	}
	select {
	case next := <-rig.clock.waits:
		t.Fatalf("the guard asked for its next reading in %s after its loop panicked, want none", next.d)
	default:
	}
}

func waitingKillReport(t *testing.T, microVM bool, report shimwire.LauncherMemoryKill) (*roleConn, *lockedBuffer) {
	t.Helper()
	cfg, tokens := issueRolesConfig(t, microVM, "tester")
	return servedKillReport(t, tokens[0], cfg, report)
}

func issueRolesConfig(t *testing.T, microVM bool, roles ...string) (Config, []string) {
	t.Helper()
	rolesDir := t.TempDir()
	tokens := make([]string, len(roles))
	for i, role := range roles {
		if err := os.MkdirAll(filepath.Join(rolesDir, role, RoleLauncherDir), 0o755); err != nil {
			t.Fatal(err)
		}
		tokens[i] = ownToken("launcher-token-" + role)
		if err := os.WriteFile(filepath.Join(rolesDir, role, RoleLauncherDir, LauncherTokenFile), []byte(tokens[i]+"\n"), 0o400); err != nil {
			t.Fatal(err)
		}
	}
	return Config{Sandbox: "legion-legion-legion-208", RolesDir: rolesDir, Roles: roles, MicroVM: microVM}, tokens
}

func waitingControllerKillReport(t *testing.T, microVM bool, report shimwire.LauncherMemoryKill) (*roleConn, *lockedBuffer) {
	t.Helper()
	token := ownToken("launcher-token")
	return servedKillReport(t, token, oneRole(t, Config{Sandbox: "legion-legion-controller", MicroVM: microVM}, "controller", token), report)
}

func servedKillReport(t *testing.T, token string, cfg Config, report shimwire.LauncherMemoryKill) (*roleConn, *lockedBuffer) {
	t.Helper()
	_, listener, stderr := servedManager(t, token, cfg, report)
	return acceptRole(t, listener), stderr
}

func servedManager(t *testing.T, token string, cfg Config, reports ...shimwire.LauncherMemoryKill) (*manager, *daemonEnd, *lockedBuffer) {
	t.Helper()
	listener := listenForLauncher(t, token)
	stderr := &lockedBuffer{}
	cfg.Connect, cfg.PodUID, cfg.Stdout, cfg.Stderr, cfg.StopGrace = "tcp://"+listener.Addr().String(), "pod-1", stderr, stderr, 2*time.Second
	managers, err := newManagers(launcherFor(t, cfg), &pidGuard{})
	if err != nil {
		t.Fatal(err)
	}
	m := managers[0]
	for _, report := range reports {
		m.queueMemoryKill(report)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		listener.codeReturned(m.serveUntil(ctx, listener.Addr().String(), testDialTCP))
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-served:
		case <-time.After(cleanupBound(t)):
			t.Errorf("the %s's manager did not return after its context ended; its log: %s", m.role, stderr.String())
		}
	})
	return m, listener, stderr
}

func TestAMicroVMLauncherSendsItsKillReportsOnKernelKillsAndAGVisorLauncherOnGuardSettings(t *testing.T) {
	t.Parallel()
	const noKernelKills = "reason=this connection's acknowledgement carries no kernelKills, so the daemon behind it may not know the report"
	const noSettings = "reason=this connection's acknowledgement carries no memory guard settings, so the daemon behind it may not know the report"
	both := defaultsAck()
	both.KernelKills = true
	for _, tc := range []struct {
		name    string
		microVM bool
		ack     shimwire.LauncherHelloAck
		dropped string
	}{
		{"a microVM launcher on kernelKills and no guard settings", true, shimwire.LauncherHelloAck{KernelKills: true}, ""},
		{"a microVM launcher on kernelKills and guard settings", true, both, ""},
		{"a microVM launcher on guard settings and no kernelKills", true, defaultsAck(), noKernelKills},
		{"a microVM launcher on an older daemon's acknowledgement", true, shimwire.LauncherHelloAck{}, noKernelKills},
		{"a gVisor launcher on kernelKills and no guard settings", false, shimwire.LauncherHelloAck{KernelKills: true}, noSettings},
		{"a gVisor launcher on kernelKills and guard settings", false, both, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report := shimwire.LauncherMemoryKill{Guard: "0123456789abcdef", Sequence: 1, PID: 900, Executable: "python3",
				SizeBytes: 600 * guardMiB, ReadingBytes: 3500 * guardMiB, CounterBytes: 3900 * guardMiB, LimitBytes: 4096 * guardMiB,
				At: time.Date(2026, 11, 15, 6, 0, 0, 0, time.UTC)}
			if tc.microVM {
				report.Cause = shimwire.MemoryKillCauseKernel
			}
			conn, stderr := waitingKillReport(t, tc.microVM, report)
			conn.acknowledgeWith(tc.ack)
			if tc.dropped == "" {
				if got := conn.nextMemoryKill(); got != report {
					t.Fatalf("the connection carries the report %+v, want the one that waited for it, %+v", got, report)
				}
				conn.noMemoryKill("after the report that waited for it, the connection")
				if strings.Contains(stderr.String(), "report dropped") {
					t.Fatalf("the launcher logged %s, want no report dropped", stderr.String())
				}
				return
			}
			conn.noMemoryKill("a connection whose acknowledgement does not say the daemon knows the report")
			line := "tester: launcher: memory guard: report dropped sequence=1 pid=900 " + tc.dropped
			if !strings.Contains(stderr.String(), line) {
				t.Fatalf("the launcher logged %s, want the line %q", stderr.String(), line)
			}
		})
	}
}

func noGuard(t *testing.T, why string) {
	t.Helper()
	withLauncher(t, func(cfg *Config) {
		cfg.newMemoryGuard = func(memoryguard.Config) *memoryguard.Guard { panic(why) }
	})
}

func TestAMicroVMLauncherRaisesTheAgentsWorkAndKeepsItsOwnProcessesAtTheStartingScore(t *testing.T) {
	t.Parallel()
	exe := launcherExe(t)
	launcher := guardSelf
	const omp = "/opt/omp/bin/omp"
	const start = 200
	const roleInit, shim, agent, broker, mux, gopls, eval, command, fakeMux = 730, 731, 732, 733, 734, 735, 736, 737, 738
	pod := newGuardPod(t)
	pod.addLauncher(exe, 0)
	pod.add(
		guardProcess{pid: roleInit, ppid: launcher, exe: exe, args: []string{"legion", "launcher", "role-init", "--role", "tester"}, ns: testerNamespace},
		guardProcess{pid: shim, ppid: roleInit, exe: exe, args: []string{"legion", "worker-shim", "--connect", "tcp://daemon"}, ns: testerNamespace},
		guardProcess{pid: agent, ppid: shim, exe: omp, args: []string{omp, "--extension", "/opt/legion/pi-envoy"}, ns: testerNamespace, anon: 2 * guardGiB},
		guardProcess{pid: broker, ppid: agent, exe: omp, args: []string{omp, "__omp_worker_daemon_broker"}, ns: testerNamespace},
		guardProcess{pid: mux, ppid: broker, exe: omp, args: []string{omp, "__omp_worker_lsp_mux"}, ns: testerNamespace},
		guardProcess{pid: gopls, ppid: mux, exe: "/usr/local/bin/gopls", args: []string{"/usr/local/bin/gopls", "serve"}, ns: testerNamespace},
		guardProcess{pid: eval, ppid: broker, exe: omp, args: []string{omp, ompEvalKernel}, ns: testerNamespace},
		guardProcess{pid: command, ppid: agent, exe: "/usr/bin/bash", args: []string{"bash", "-c", "make"}, ns: testerNamespace},
		guardProcess{pid: fakeMux, ppid: command, exe: omp, args: []string{omp, "__omp_worker_lsp_mux"}, ns: testerNamespace},
	)
	pod.setSelfScore(start)
	for _, pid := range []int{launcher, roleInit, shim, agent, broker, mux, gopls, eval, command, fakeMux} {
		pod.setScore(pid, start, 0)
	}
	noGuard(t, "a microVM pod's launcher built a memory guard")
	rig := useGuestPod(t, pod, nil)
	log := &roleLog{stderr: &lockedBuffer{}}
	_, own := log.writers("tester")
	tester := &manager{role: "tester", log: log, stderr: own, child: &child{pid: roleInit}}
	ctx, cancel := context.WithCancel(context.Background())
	done := serveMemoryGuard(ctx, launcherFor(t, Config{RolesDir: t.TempDir(), MicroVM: true, selfPID: guardSelf}), []*manager{tester}, &pidGuard{})
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(cleanupBound(t)):
			t.Error("the guest watch did not return after its context ended")
		}
	})
	rig.started()
	for _, tc := range []struct {
		pid, want int
		what      string
	}{
		{gopls, 1000, "the language server the multiplexer runs"},
		{eval, 1000, "an eval kernel a helper started"},
		{command, 1000, "a command the agent started"},
		{fakeMux, 1000, "a helper's name under the agent's command"},
		{launcher, start, "the launcher"},
		{roleInit, start, "the role-init"},
		{shim, start, "the shim"},
		{agent, start, "Oh My Pi, the shim's child"},
		{broker, start, "the broker helper the agent started"},
		{mux, start, "the LSP multiplexer helper the broker started"},
	} {
		if got := pod.score(tc.pid); got != tc.want {
			t.Errorf("%s (pid %d) reads oom_score_adj %d after one scan, want %d; the watch's log:\n%s", tc.what, tc.pid, got, tc.want, rig.log())
		}
	}
	if tester.memoryGuard != nil {
		t.Fatalf("the tester's manager holds the guard %v in a microVM pod's launcher, want none", tester.memoryGuard)
	}
}

func TestAMicroVMLauncherRunsNoGuardAndTellsTheKilledProcesssRoleAlone(t *testing.T) {
	t.Parallel()
	const testers, reviewers, outside = 750, 751, 752
	pod := newGuardPod(t)
	pod.add(
		guardProcess{pid: testers, ppid: 1, exe: "/usr/bin/python3.13", args: []string{"python3", "grow.py"}, resident: 900 * guardMiB},
		guardProcess{pid: reviewers, ppid: 1, exe: "/usr/bin/python3.13", args: []string{"python3", "lint.py"}, resident: 300 * guardMiB},
		guardProcess{pid: outside, ppid: 1, exe: "/usr/bin/python3.13", args: []string{"python3", "outside.py"}, resident: 200 * guardMiB},
	)
	pod.setSelfScore(0)
	pod.setScore(testers, 0, 1400)
	pod.setScore(reviewers, 0, 1100)
	pod.setScore(outside, 0, 1000)
	pod.setKernelKills(0, guardGiB, 32*guardMiB)
	noGuard(t, "a microVM pod's launcher built a memory guard")
	rig := useGuestPod(t, pod, map[int]string{testers: "tester", reviewers: "reviewer"})
	f := newFleetDialedOf(t, Config{StopGrace: 2 * time.Second, MicroVM: true, selfPID: guardSelf}, "tester", "reviewer")
	rig.started()
	kernelKills := func(ack shimwire.LauncherHelloAck) shimwire.LauncherHelloAck {
		ack.KernelKills = true
		return ack
	}
	f.role("tester").acknowledgeWith(kernelKills(memoryGuardAck(90, 20, 7, 250)))
	f.role("reviewer").acknowledgeWith(kernelKills(defaultsAck()))
	off := "launcher: memory guard: off reason=the pod runs in a microVM, whose own kernel stops one process"
	if got := guardLines(f.stderr, ""); !slices.Equal(got, []string{off}) {
		t.Fatalf("the launcher's memory guard lines are %q, want %q alone", got, off)
	}
	if !strings.Contains(f.stderr.String(), "\nlauncher: guest memory: start cgroup=v1 dir="+pod.cgroup+" ") {
		t.Fatalf("the launcher logged %s, want the guest watch's start line", f.stderr.String())
	}

	pod.showKernelKill(testers)
	pod.showKernelKill(outside)
	pod.setKernelKills(2, 3500*guardMiB, 64*guardMiB)
	rig.tick()
	at := rig.clock.Now()
	report := f.role("tester").nextMemoryKill()
	want := shimwire.LauncherMemoryKill{
		Guard: rig.id(), Sequence: 1, PID: testers, Executable: "python3.13", SizeBytes: 900 * guardMiB,
		ReadingBytes: 3500 * guardMiB, CounterBytes: guardCounter, LimitBytes: guardLimit, Cause: shimwire.MemoryKillCauseKernel,
	}
	if !report.At.Equal(at) {
		t.Fatalf("the tester's report is at %s, want the scan that saw the kill, at %s", report.At, at)
	}
	report.At = time.Time{}
	if report != want {
		t.Fatalf("the tester's report is %+v, want %+v", report, want)
	}
	if err := report.Validate(); err != nil {
		t.Fatal(err)
	}
	f.role("reviewer").noMemoryKill("after the kernel killed the tester's process and one of no role, the reviewer's connection")
	f.role("tester").noMemoryKill("after its one report, the tester's connection")
	ended := []string{off,
		fmt.Sprintf(`launcher: memory guard: ended pid=%d role=tester size=%d reading=%d counter=%d shmem=%d limit=%d rule=kernel sizes=kernel less_parent=0 new_read=- warm_up=- first=- executable="python3.13"`,
			testers, 900*guardMiB, 3500*guardMiB, guardCounter, 64*guardMiB, guardLimit),
		fmt.Sprintf(`launcher: memory guard: ended pid=%d role=none size=%d reading=%d counter=%d shmem=%d limit=%d rule=kernel sizes=kernel less_parent=0 new_read=- warm_up=- first=- executable="python3.13"`,
			outside, 200*guardMiB, 3500*guardMiB, guardCounter, 64*guardMiB, guardLimit),
	}
	if got := guardLines(f.stderr, ""); !slices.Equal(got, ended) {
		t.Fatalf("the launcher's memory guard lines are %q, want %q", got, ended)
	}
}

func TestPodClassifierSparesEnvoyServersOfManagedHosts(t *testing.T) {
	const (
		initPID = 3500 + iota
		shimPID
		agentPID
		hostPID
		shellPID
	)
	const agentHost = "/opt/legion/bin/agent-host"
	const envoy = "/opt/legion/bin/envoy"
	exe := launcherExe(t)
	for _, host := range []string{"claude", "codex", "omp"} {
		t.Run(host, func(t *testing.T) {
			pod := newGuardPod(t)
			pod.addLauncher(exe, 0)
			pod.add(
				guardProcess{pid: initPID, ppid: guardSelf, exe: exe, args: []string{exe, "launcher", "role-init"}},
				guardProcess{pid: shimPID, ppid: initPID, exe: exe, args: []string{exe, "worker-shim"}},
			)
			hostExe := "/opt/legion/bin/" + host
			parent := hostPID
			switch host {
			case "claude":
				pod.add(
					guardProcess{pid: agentPID, ppid: shimPID, exe: exe, args: []string{exe, "claude-bridge", "--", hostExe}},
					guardProcess{pid: hostPID, ppid: agentPID, exe: hostExe, args: []string{hostExe, "-p"}},
				)
			case "codex":
				pod.add(
					guardProcess{pid: agentPID, ppid: shimPID, exe: exe, args: []string{exe, "codex-bridge", "--", hostExe, "app-server"}},
					guardProcess{pid: hostPID, ppid: agentPID, exe: hostExe, args: []string{hostExe, "app-server"}},
				)
			case "omp":
				pod.add(guardProcess{pid: agentPID, ppid: shimPID, exe: hostExe, args: []string{hostExe, "--mode", "rpc"}})
				parent = agentPID
			}
			pod.add(guardProcess{pid: shellPID, ppid: parent, exe: "/bin/sh", args: []string{"/bin/sh", "-c", "make"}})
			cases := []struct {
				name   string
				parent int
				exe    string
				args   []string
				spared bool
			}{
				{"agent-host serve", parent, agentHost, []string{agentHost, "serve", "--host", host}, true},
				{"envoy mcp serve", parent, envoy, []string{envoy, "mcp", "serve"}, true},
				{"agent-host version", parent, agentHost, []string{agentHost, "version"}, false},
				{"envoy session list", parent, envoy, []string{envoy, "session", "list"}, false},
				{"agent-host under a shell", shellPID, agentHost, []string{agentHost, "serve"}, false},
				{"envoy under a shell", shellPID, envoy, []string{envoy, "mcp", "serve"}, false},
				{"envoy-shaped argv", parent, "/bin/sh", []string{envoy, "mcp", "serve"}, false},
			}
			for i, tc := range cases {
				pod.add(guardProcess{pid: shellPID + 1 + i, ppid: tc.parent, exe: tc.exe, args: tc.args})
			}
			managers := []*manager{{role: "tester", child: &child{pid: initPID}}}
			classes := newPodClassifier(t.TempDir(), managers, &pidGuard{}, guardSelf).classify(scanTable(t, pod))
			for i, tc := range cases {
				want := memoryguard.Class{Role: "tester", Protected: tc.spared}
				if got := classes[shellPID+1+i]; got != want {
					t.Errorf("%s: class %+v, want %+v", tc.name, got, want)
				}
			}
		})
	}
}
