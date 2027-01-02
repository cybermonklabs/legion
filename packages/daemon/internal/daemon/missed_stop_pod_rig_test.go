//go:build e2e

package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	missedStopPodAgentScript = `#!/bin/bash
set -u
dir=$1 gate=$2 writes=$3
trace=$dir/agent.trace
writer=
printf '%s\n' "$$" >"$dir/agent.pid.next" && mv "$dir/agent.pid.next" "$dir/agent.pid"
trap 'if [ -n "$writer" ]; then kill -TERM "$writer" 2>/dev/null; fi; printf "%s term\n" "$EPOCHREALTIME" >>"$trace"; n=0; while [ ! -e "$gate" ] && [ $n -lt 2400 ]; do sleep 0.05; n=$((n+1)); done; printf "%s exit\n" "$EPOCHREALTIME" >>"$trace"; exit 0' TERM
printf "%s start\n" "$EPOCHREALTIME" >>"$trace"
n=0
while [ $n -lt 1200 ]; do
	if [ -z "$writer" ] && [ -e "$dir/writer.go" ]; then
		"$writes" "$dir/writer.trace" "$dir/writer.exit" &
		writer=$!
		printf '%s\n' "$writer" >"$dir/writer.pid.next" && mv "$dir/writer.pid.next" "$dir/writer.pid"
	fi
	sleep 0.1
	n=$((n+1))
done
printf "%s expired\n" "$EPOCHREALTIME" >>"$trace"
`
	missedStopPodWriterScript = `#!/bin/bash
set -u
trace=$1 gate=$2
stop=
trap 'stop=1; printf "%s term\n" "$EPOCHREALTIME" >>"$trace"' TERM
n=0
while [ -z "$stop" ] && [ $n -lt 120 ]; do
	begun=${EPOCHREALTIME/./}
	[ -n "$stop" ] && break
	printf "%s start %d\n" "$EPOCHREALTIME" "$n" >>"$trace"
	( trap '' TERM; for i in 1 2 3 4 5 6; do printf "%d.%d\n" "$n" "$i" >>"$trace.data"; sleep 0.1; done )
	printf "%s end %d\n" "$EPOCHREALTIME" "$n" >>"$trace"
	n=$((n+1))
	left=$((begun + 1000000 - ${EPOCHREALTIME/./}))
	if [ -z "$stop" ] && [ $left -gt 0 ]; then
		sleep "$((left / 1000000)).$(printf %06d $((left % 1000000)))"
	fi
done
printf "%s idle\n" "$EPOCHREALTIME" >>"$trace"
k=0
while [ ! -e "$gate" ] && [ $k -lt 2400 ]; do sleep 0.05; k=$((k+1)); done
printf "%s exit\n" "$EPOCHREALTIME" >>"$trace"
`
	missedStopPodStopGrace = 30 * time.Second
	missedStopPodStopBound = 10*time.Second + missedStopPodStopGrace
)

type missedStopPodRig struct {
	*missedStopWriterRig
	pod *missedStopPod
}

func newMissedStopPodRig(t *testing.T, role claim.Role) *missedStopPodRig {
	t.Helper()
	pod := newMissedStopPod(t, role)
	m := newMissedStopWriterRig(t, role, pod.install)
	t.Cleanup(pod.close)
	return &missedStopPodRig{missedStopWriterRig: m, pod: pod}
}

func (m *missedStopPodRig) explain(t *testing.T, from time.Time) {
	m.pod.explain(t, from)
	m.missedStopWriterRig.explain(t, from)
}

type missedStopPod struct {
	t         *testing.T
	role      claim.Role
	dir       string
	binary    string
	ctx       context.Context
	cancel    context.CancelFunc
	connLog   *os.File
	launchers *launcherconn.Launchers
	proxy     *missedStopProxy

	mu       sync.Mutex
	procs    *missedStopRuntime
	issues   map[claim.Token]string
	pods     map[claim.Token]string
	launcher *missedStopPodLauncher
	started  int
	runs     []*missedStopPodRun
	calls    []missedStopPodCall
	events   []missedStopPodEvent
	tied     map[claim.Token]*stepClaimant
	blinded  *unix.Rlimit
	scopes   map[string]bool
}

type missedStopPodLauncher struct {
	cmd  *exec.Cmd
	log  string
	done chan struct{}
}

type missedStopPodRun struct {
	*missedStopRun
	agentEnd  *missedStopPodEnd
	writerEnd *missedStopPodEnd
}

type missedStopPodEnd struct {
	process *missedStopProcess
	file    string
	mu      sync.Mutex
	pid     int
	fd      int
	at      time.Time
}

type missedStopPodCall struct {
	at          time.Time
	method      string
	claim       claim.Token
	incarnation string
	phase       string
	err         error
}

type missedStopPodEvent struct {
	at   time.Time
	what string
}

func newMissedStopPod(t *testing.T, role claim.Role) *missedStopPod {
	t.Helper()
	dir := t.TempDir()
	for name, script := range map[string]string{"pod-agent.sh": missedStopPodAgentScript, "pod-writer.sh": missedStopPodWriterScript} {
		if err := execfile.Write(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	connLog, err := os.Create(filepath.Join(dir, "launcherconn.log"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	p := &missedStopPod{t: t, role: role, dir: dir, binary: buildLegion(t), ctx: ctx, cancel: cancel, connLog: connLog,
		issues: map[claim.Token]string{}, pods: map[claim.Token]string{}, tied: map[claim.Token]*stepClaimant{}, scopes: map[string]bool{}}
	p.launchers = launcherconn.New(nil, func(*launcherconn.Session, shimwire.Frame) {}, slog.New(slog.NewTextHandler(connLog, nil)))
	p.proxy = newMissedStopProxy(t, p.note)
	t.Cleanup(func() {
		p.proxy.close()
		cancel()
		_ = connLog.Close()
	})
	return p
}

func (p *missedStopPod) install(o *overrides) {
	build := o.runtime
	o.runtime = func(ctx context.Context, listener *stream.Listener, address string, apps appauth.Source, roleApps appauth.RoleApps,
		repository func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, cached func() []ghrepo.Repository,
		held func() bool) (runtime.Runtime, error) {
		rt, err := build(ctx, listener, address, apps, roleApps, repository, st, cached, held)
		if err != nil {
			return rt, err
		}
		procs, ok := rt.(*missedStopRuntime)
		if !ok {
			return nil, fmt.Errorf("the pod rig wraps a %T, want the missed-stop runtime", rt)
		}
		p.mu.Lock()
		p.procs = procs
		p.mu.Unlock()
		p.proxy.aim(listener.Addr())
		listener.SetLauncherResolver(p.resolve)
		return &missedStopPodRuntime{missedStopRuntime: procs, pod: p}, nil
	}
}

func (p *missedStopPod) resolve(hello shimwire.LauncherHello) (stream.LauncherHandler, shimwire.LauncherHelloAck, string) {
	token := claim.Token(hello.Token)
	p.mu.Lock()
	issue, known := p.issues[token]
	pod := p.pods[token]
	p.mu.Unlock()
	if !known || hello.PodUID != pod {
		p.note("hello refused: launcher %s of pod %s", hello.LauncherID, hello.PodUID)
		return nil, shimwire.LauncherHelloAck{}, "the launcher's token or pod is not one the pod rig started"
	}
	p.note("hello accepted: launcher %s of pod %s", hello.LauncherID, hello.PodUID)
	return p.launchers.Accept(token, issue, time.Time{}, hello), shimwire.LauncherHelloAck{KernelKills: true}, ""
}

func (p *missedStopPod) note(format string, args ...any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events = append(p.events, missedStopPodEvent{at: time.Now(), what: fmt.Sprintf(format, args...)})
}

func (p *missedStopPod) call(method string, loc runtime.Locator, phase string, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, missedStopPodCall{at: time.Now(), method: method, claim: loc.Claim, incarnation: loc.Incarnation, phase: phase, err: err})
}

func (p *missedStopPod) runsClaim(token claim.Token) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, known := p.pods[token]
	return known
}

func (p *missedStopPod) ensureLauncher(loc runtime.Locator) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.launcher != nil {
		select {
		case <-p.launcher.done:
			return fmt.Errorf("the launcher of pod %s has exited", loc.Sandbox.PodUID)
		default:
			return nil
		}
	}
	dir := filepath.Join(p.dir, "launcher")
	private := filepath.Join(dir, "private")
	if err := os.MkdirAll(private, 0o700); err != nil {
		return err
	}
	token := filepath.Join(dir, "token")
	if err := os.WriteFile(token, []byte(loc.Claim), 0o600); err != nil {
		return err
	}
	logPath := filepath.Join(dir, "launcher.log")
	log, err := os.Create(logPath)
	if err != nil {
		return err
	}
	cmd := exec.Command(p.binary, "launcher", "--connect", "tcp://"+p.proxy.addr(), "--token-file", token,
		"--sandbox", loc.Sandbox.Name, "--role", string(p.role), "--pod-uid", loc.Sandbox.PodUID, "--"+shimwire.ReapOrphansFlag,
		"--private-dir", private, "--stop-grace", missedStopPodStopGrace.String())
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "TMPDIR=" + dir}
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		_ = log.Close()
		return fmt.Errorf("start the launcher of pod %s: %w", loc.Sandbox.PodUID, err)
	}
	launcher := &missedStopPodLauncher{cmd: cmd, log: logPath, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		_ = log.Close()
		close(launcher.done)
	}()
	p.launcher = launcher
	p.events = append(p.events, missedStopPodEvent{at: time.Now(), what: fmt.Sprintf("launcher started as pid %d", cmd.Process.Pid)})
	return nil
}

func (p *missedStopPod) start(ctx context.Context, method string, spec runtime.SpawnSpec, loc runtime.Locator) error {
	p.procs.record(missedStopCall{method: method, claim: spec.Claim, incarnation: loc.Incarnation})
	generation := loc.Sandbox.Generation
	at := time.Now()
	p.mu.Lock()
	p.issues[spec.Claim], p.pods[spec.Claim] = spec.Issue, loc.Sandbox.PodUID
	p.started++
	dir := filepath.Join(p.dir, fmt.Sprintf("run-%d", p.started))
	p.mu.Unlock()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	run := &missedStopPodRun{missedStopRun: &missedStopRun{method: method, at: at, spec: spec, loc: loc, dir: dir,
		agent:  &missedStopProcess{name: "agent", trace: filepath.Join(dir, "agent.trace"), gate: filepath.Join(dir, "agent.exit"), done: make(chan struct{})},
		writer: &missedStopProcess{name: "writer", trace: filepath.Join(dir, "writer.trace"), gate: filepath.Join(dir, "writer.exit"), done: make(chan struct{})}}}
	run.agentEnd = &missedStopPodEnd{process: run.agent, file: filepath.Join(dir, "agent.pid"), fd: -1}
	run.writerEnd = &missedStopPodEnd{process: run.writer, file: filepath.Join(dir, "writer.pid"), fd: -1}
	p.mu.Lock()
	p.runs = append(p.runs, run)
	p.mu.Unlock()
	go p.watch(run.agentEnd, func() { p.closeTied(spec.Claim) })
	go p.watch(run.writerEnd, nil)
	if err := p.ensureLauncher(loc); err != nil {
		p.call(method, loc, "launcher", err)
		return err
	}
	awaiting, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	session, err := p.launchers.Await(awaiting, loc.Claim, loc.Sandbox.PodUID)
	if err != nil {
		p.call(method, loc, "await", err)
		return fmt.Errorf("the launcher of pod %s did not connect: %w", loc.Sandbox.PodUID, err)
	}
	err = p.launchers.Start(ctx, loc.Claim, session, shimwire.LauncherStart{ID: "start-" + strconv.FormatUint(generation, 10), Generation: generation,
		Claim: string(loc.Claim), TaskScope: true,
		Argv: []string{filepath.Join(p.dir, "pod-agent.sh"), run.dir, run.agent.gate, filepath.Join(p.dir, "pod-writer.sh")}})
	p.call(method, loc, "started", err)
	return err
}

func (p *missedStopPod) watch(end *missedStopPodEnd, died func()) {
	var pid int
	for pid == 0 {
		if data, err := os.ReadFile(end.file); err == nil {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		}
		if pid != 0 {
			break
		}
		select {
		case <-p.ctx.Done():
			return
		case <-time.After(10 * time.Millisecond):
		}
	}
	fd, err := unix.PidfdOpen(pid, 0)
	if err == nil {
		end.mu.Lock()
		end.pid, end.fd = pid, fd
		end.mu.Unlock()
		for {
			n, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, 100)
			if n > 0 || err != nil && !errors.Is(err, unix.EINTR) || p.ctx.Err() != nil {
				break
			}
		}
	}
	end.mu.Lock()
	end.pid, end.at = pid, time.Now()
	if end.fd >= 0 {
		_ = unix.Close(end.fd)
		end.fd = -1
	}
	end.mu.Unlock()
	close(end.process.done)
	p.note("%s pid %d ended", end.process.name, pid)
	if died != nil {
		died()
	}
}

func (end *missedStopPodEnd) ended() (time.Time, bool) {
	end.mu.Lock()
	defer end.mu.Unlock()
	return end.at, !end.at.IsZero()
}

func (end *missedStopPodEnd) pidOf() int {
	end.mu.Lock()
	defer end.mu.Unlock()
	return end.pid
}

func (end *missedStopPodEnd) kill() {
	end.mu.Lock()
	defer end.mu.Unlock()
	if end.fd >= 0 {
		_ = unix.PidfdSendSignal(end.fd, unix.SIGKILL, nil, 0)
	}
}

func (end *missedStopPodEnd) await(t *testing.T) time.Time {
	t.Helper()
	var at time.Time
	testwait.Eventually(t, "the end of the "+end.process.name+" seen through its pidfd", func() bool {
		var ended bool
		at, ended = end.ended()
		return ended
	})
	return at
}

func (p *missedStopPod) tie(claims map[claim.Token]*stepClaimant) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for token, claimant := range claims {
		p.tied[token] = claimant
	}
}

func (p *missedStopPod) closeTied(token claim.Token) {
	p.mu.Lock()
	claimant := p.tied[token]
	delete(p.tied, token)
	p.mu.Unlock()
	if claimant != nil {
		p.note("the stream of claim %s closed with its process", token)
		claimant.closeConn()
	}
}

func (p *missedStopPod) startWriter(t *testing.T, run *missedStopPodRun) *missedStopProcess {
	t.Helper()
	if err := os.WriteFile(filepath.Join(run.dir, "writer.go"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the agent of "+string(run.spec.Claim)+" to start its writer", func() bool { return run.writerEnd.pidOf() != 0 })
	return run.writer
}

func (p *missedStopPod) runsOf(token claim.Token) []*missedStopPodRun {
	p.mu.Lock()
	defer p.mu.Unlock()
	var runs []*missedStopPodRun
	for _, run := range p.runs {
		if run.spec.Claim == token {
			runs = append(runs, run)
		}
	}
	return runs
}

func (p *missedStopPod) runTimes(token claim.Token) []string {
	var times []string
	for _, run := range p.runsOf(token) {
		times = append(times, run.method+"@"+run.at.Format(time.RFC3339Nano))
	}
	return times
}

func (p *missedStopPod) launchesOf(token claim.Token, after time.Time) []missedStopCall {
	var found []missedStopCall
	for _, call := range p.procs.launchesSince(after) {
		if call.claim == token {
			found = append(found, call)
		}
	}
	return found
}

func (p *missedStopPod) stopsAsked(loc runtime.Locator, after time.Time) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, call := range p.calls {
		if (call.method == "Stop" || call.method == "Release") && call.phase == "asked" && call.claim == loc.Claim &&
			call.incarnation == loc.Incarnation && call.at.After(after) {
			n++
		}
	}
	return n
}

func (p *missedStopPod) cut() time.Time {
	at := p.proxy.cut()
	p.note("launcher link cut")
	return at
}

func (p *missedStopPod) restore() time.Time {
	at := p.proxy.restore()
	p.note("launcher link restored")
	return at
}

func (p *missedStopPod) blind(t *testing.T) (sees func()) {
	t.Helper()
	p.mu.Lock()
	launcher := p.launcher
	p.mu.Unlock()
	if launcher == nil {
		t.Fatal("the pod has no launcher to blind")
	}
	pid := launcher.cmd.Process.Pid
	var open unix.Rlimit
	if err := unix.Prlimit(pid, unix.RLIMIT_NOFILE, nil, &open); err != nil {
		t.Fatal(err)
	}
	if err := unix.Prlimit(pid, unix.RLIMIT_NOFILE, &unix.Rlimit{Cur: 0, Max: open.Max}, nil); err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	p.blinded = &open
	p.mu.Unlock()
	p.note("launcher pid %d blinded", pid)
	return func() {
		t.Helper()
		if err := p.unblind(); err != nil {
			t.Fatal(err)
		}
	}
}

func (p *missedStopPod) unblind() error {
	p.mu.Lock()
	open, launcher := p.blinded, p.launcher
	p.blinded = nil
	p.mu.Unlock()
	if open == nil || launcher == nil {
		return nil
	}
	if err := unix.Prlimit(launcher.cmd.Process.Pid, unix.RLIMIT_NOFILE, open, nil); err != nil {
		return fmt.Errorf("give the launcher its descriptors back: %w", err)
	}
	p.note("launcher pid %d sees again", launcher.cmd.Process.Pid)
	return nil
}

func (p *missedStopPod) stop(ctx context.Context, method string, loc runtime.Locator) error {
	p.call(method, loc, "asked", nil)
	generation := loc.Sandbox.Generation
	state, connected := p.launchers.State(loc.Claim, loc.Sandbox.PodUID)
	if connected && (state.Child == nil || state.Child.Generation != generation) {
		p.call(method, loc, "no child", nil)
		return p.procs.tasksPod.Stop(ctx, loc)
	}
	stopping, cancel := context.WithTimeout(ctx, missedStopPodStopBound)
	defer cancel()
	defer context.AfterFunc(p.ctx, cancel)()
	err := p.launchers.Stop(stopping, loc.Claim, loc.Sandbox.PodUID, shimwire.LauncherStop{ID: "stop-" + strconv.FormatUint(generation, 10),
		Generation: generation, GraceMs: int(missedStopPodStopGrace / time.Millisecond)})
	p.call(method, loc, "answered", err)
	if err != nil {
		return fmt.Errorf("suspend %s: %w", loc.Claim, err)
	}
	return p.procs.tasksPod.Stop(ctx, loc)
}

func (p *missedStopPod) observe(loc runtime.Locator, observed runtime.Observation) runtime.Observation {
	generation := loc.Sandbox.Generation
	state, connected := p.launchers.State(loc.Claim, loc.Sandbox.PodUID)
	exited := state.LastExit != nil && state.LastExit.Generation == generation
	switch {
	case connected && !exited && state.Child != nil && state.Child.Generation == generation:
		observed.Kind, observed.Detail = runtime.Alive, fmt.Sprintf("the launcher runs generation %d", generation)
	case !connected:
		observed.Kind, observed.Detail = runtime.Uncertain, "the launcher of the pod is disconnected"
	case state.Child != nil && state.Child.Generation != generation:
		observed.Kind, observed.Detail = runtime.NotRecordedProcess, fmt.Sprintf("the launcher runs generation %d, not %d", state.Child.Generation, generation)
	case exited:
		observed.Kind, observed.Detail = runtime.Gone, fmt.Sprintf("the launcher reports generation %d exited", generation)
	case state.LastExit != nil:
		observed.Kind, observed.Detail = runtime.NotRecordedProcess, fmt.Sprintf("the launcher last exited generation %d, not %d", state.LastExit.Generation, generation)
	default:
		observed.Kind, observed.Detail = runtime.Gone, "the launcher reports no child"
	}
	return observed
}

func (p *missedStopPod) scopeRead(loc runtime.Locator, ended bool) {
	p.mu.Lock()
	before, read := p.scopes[loc.Incarnation]
	p.scopes[loc.Incarnation] = ended
	p.mu.Unlock()
	if !read || before != ended {
		p.call("NativeTaskScopeEnd", loc, "ended="+strconv.FormatBool(ended), nil)
	}
}

func (p *missedStopPod) explain(t *testing.T, from time.Time) {
	p.mu.Lock()
	events, calls, runs := slices.Clone(p.events), slices.Clone(p.calls), slices.Clone(p.runs)
	launcher := p.launcher
	p.mu.Unlock()
	for _, e := range events {
		if !e.at.Before(from) {
			t.Logf("pod %s %s", e.at.Format("15:04:05.000000"), e.what)
		}
	}
	for _, call := range calls {
		if !call.at.Before(from) {
			t.Logf("pod %s %s %s %s %s err=%v", call.at.Format("15:04:05.000000"), call.method, call.claim, call.incarnation, call.phase, call.err)
		}
	}
	for _, run := range runs {
		t.Logf("pod run %s %s@%s agent pid %d writer pid %d", run.loc.Claim, run.method, run.at.Format("15:04:05.000000"), run.agentEnd.pidOf(), run.writerEnd.pidOf())
		for _, process := range []*missedStopProcess{run.agent, run.writer} {
			for _, line := range process.lines() {
				t.Logf("%s %s %s %s %d", run.loc.Claim, process.name, line.at.Format("15:04:05.000000"), line.word, line.n)
			}
		}
	}
	for _, file := range []string{filepath.Join(p.dir, "launcherconn.log"), launcherLog(launcher)} {
		if data, err := os.ReadFile(file); err == nil {
			for line := range strings.Lines(string(data)) {
				t.Logf("%s: %.600s", filepath.Base(file), strings.TrimSpace(line))
			}
		}
	}
}

func (p *missedStopPod) launcherPid() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.launcher == nil {
		return 0
	}
	return p.launcher.cmd.Process.Pid
}

func launcherLog(launcher *missedStopPodLauncher) string {
	if launcher == nil {
		return ""
	}
	return launcher.log
}

func (p *missedStopPod) close() {
	p.mu.Lock()
	runs, launcher := slices.Clone(p.runs), p.launcher
	p.mu.Unlock()
	for _, run := range runs {
		for _, end := range []*missedStopPodEnd{run.agentEnd, run.writerEnd} {
			end.kill()
		}
	}
	for _, run := range runs {
		for _, end := range []*missedStopPodEnd{run.agentEnd, run.writerEnd} {
			if end.pidOf() == 0 {
				continue
			}
			select {
			case <-end.process.done:
			case <-time.After(10 * time.Second):
				p.t.Errorf("the %s of %s (pid %d) did not end after its kill", end.process.name, run.spec.Claim, end.pidOf())
			}
		}
	}
	if err := p.unblind(); err != nil {
		p.t.Error(err)
	}
	if launcher != nil {
		_ = launcher.cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-launcher.done:
		case <-time.After(10 * time.Second):
			_ = launcher.cmd.Process.Kill()
			<-launcher.done
		}
	}
	p.cancel()
}

type missedStopPodRuntime struct {
	*missedStopRuntime
	pod *missedStopPod
}

func (r *missedStopPodRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if spec.Role != r.role {
		return r.missedStopRuntime.Spawn(ctx, spec)
	}
	loc, err := r.tasksPod.Spawn(ctx, spec)
	if err != nil {
		return loc, err
	}
	return loc, r.pod.start(ctx, "Spawn", spec, loc)
}

func (r *missedStopPodRuntime) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if spec.Role != r.role {
		return r.missedStopRuntime.Resume(ctx, prev, spec)
	}
	loc, err := r.tasksPod.Resume(ctx, prev, spec)
	if err != nil {
		return loc, err
	}
	return loc, r.pod.start(ctx, "Resume", spec, loc)
}

func (r *missedStopPodRuntime) Stop(ctx context.Context, loc runtime.Locator) error {
	if !r.pod.runsClaim(loc.Claim) {
		return r.missedStopRuntime.Stop(ctx, loc)
	}
	return r.pod.stop(ctx, "Stop", loc)
}

func (r *missedStopPodRuntime) Release(ctx context.Context, k runtime.Known) error {
	if k.Locator == nil || !r.pod.runsClaim(k.Claim) {
		err := r.missedStopRuntime.Release(ctx, k)
		r.pod.closeTied(k.Claim)
		return err
	}
	loc := *k.Locator
	if err := r.pod.stop(ctx, "Release", loc); err != nil {
		state, connected := r.pod.launchers.State(loc.Claim, loc.Sandbox.PodUID)
		if !connected || state.LastExit == nil || state.LastExit.Generation != loc.Sandbox.Generation {
			return err
		}
	}
	return r.tasksPod.Runtime.Release(ctx, k)
}

func (r *missedStopPodRuntime) Probe(ctx context.Context, loc runtime.Locator) (runtime.Observation, error) {
	if !r.pod.runsClaim(loc.Claim) {
		return r.missedStopRuntime.Probe(ctx, loc)
	}
	observed, err := r.tasksPod.Runtime.Probe(ctx, loc)
	if err != nil {
		return observed, err
	}
	observed = r.pod.observe(loc, observed)
	r.pod.call("Probe", loc, string(observed.Kind), nil)
	r.record(missedStopCall{method: "Probe", claim: loc.Claim, incarnation: loc.Incarnation, kind: observed.Kind})
	return observed, nil
}

func (r *missedStopPodRuntime) NativeIssuePod(_ context.Context, issue string) (string, error) {
	pod, _ := r.tasksPod.IssuePod(issue)
	return pod, nil
}

func (r *missedStopPodRuntime) NativeTaskScopeEnd(_ context.Context, loc runtime.Locator, generation uint64, _ *time.Time) (bool, error) {
	if loc.Sandbox == nil || loc.Sandbox.Generation != generation || loc.Sandbox.Container != runtime.IssuePodContainer {
		return false, fmt.Errorf("native task %s: the locator does not name generation %d of the issue pod", loc.Claim, generation)
	}
	if !r.pod.runsClaim(loc.Claim) {
		return true, nil
	}
	running, _, _ := r.pod.launchers.PreparedTaskStart(loc.Claim, loc.Sandbox.PodUID, generation, nil)
	ended := !running && r.pod.launchers.NativeScopeEnded(loc.Claim, loc.Sandbox.PodUID, generation, false)
	r.pod.scopeRead(loc, ended)
	return ended, nil
}

type missedStopProxy struct {
	ln    net.Listener
	note  func(string, ...any)
	mu    sync.Mutex
	dial  [2]string
	down  bool
	pairs map[net.Conn]net.Conn
	held  []net.Conn
}

func newMissedStopProxy(t *testing.T, note func(string, ...any)) *missedStopProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	x := &missedStopProxy{ln: ln, note: note, pairs: map[net.Conn]net.Conn{}}
	go x.accept()
	return x
}

func (x *missedStopProxy) addr() string { return x.ln.Addr().String() }

func (x *missedStopProxy) aim(address string) {
	network, target, found := strings.Cut(address, "://")
	if !found {
		network, target = "tcp", address
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	x.dial = [2]string{network, target}
}

func (x *missedStopProxy) accept() {
	for {
		c, err := x.ln.Accept()
		if err != nil {
			return
		}
		x.mu.Lock()
		if x.down || x.dial[1] == "" {
			x.held = append(x.held, c)
			x.mu.Unlock()
			x.note("launcher link: a connection is held while the link is down")
			continue
		}
		x.mu.Unlock()
		x.connect(c)
	}
}

func (x *missedStopProxy) connect(c net.Conn) {
	x.mu.Lock()
	dial := x.dial
	x.mu.Unlock()
	d, err := net.Dial(dial[0], dial[1])
	if err != nil {
		x.note("launcher link: dial the daemon at %s: %v", dial[1], err)
		_ = c.Close()
		return
	}
	x.mu.Lock()
	if x.down {
		x.held = append(x.held, c)
		x.mu.Unlock()
		_ = d.Close()
		return
	}
	x.pairs[c] = d
	x.mu.Unlock()
	pipe := func(to, from net.Conn) {
		_, _ = io.Copy(to, from)
		_ = to.Close()
		_ = from.Close()
		x.mu.Lock()
		delete(x.pairs, c)
		x.mu.Unlock()
	}
	go pipe(d, c)
	go pipe(c, d)
}

func (x *missedStopProxy) cut() time.Time {
	x.mu.Lock()
	x.down = true
	pairs := x.pairs
	x.pairs = map[net.Conn]net.Conn{}
	x.mu.Unlock()
	at := time.Now()
	for c, d := range pairs {
		_ = c.Close()
		_ = d.Close()
	}
	return at
}

func (x *missedStopProxy) restore() time.Time {
	x.mu.Lock()
	x.down = false
	held := x.held
	x.held = nil
	x.mu.Unlock()
	at := time.Now()
	for _, c := range held {
		x.connect(c)
	}
	return at
}

func (x *missedStopProxy) close() {
	_ = x.ln.Close()
	x.mu.Lock()
	pairs, held := x.pairs, x.held
	x.pairs, x.held = map[net.Conn]net.Conn{}, nil
	x.mu.Unlock()
	for c, d := range pairs {
		_ = c.Close()
		_ = d.Close()
	}
	for _, c := range held {
		_ = c.Close()
	}
}
