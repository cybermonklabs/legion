package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/going/agentwire"
	dispatchapp "github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/memorybudget"
	dispatchroles "github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
)

var agentDefaultBounds = agentBoundsFor(memorybudget.SplitOf(0))

func init() {
	if startedAsAgent() && !startedByMemoryServer() {
		os.Exit(standInAgent())
	}
}

func startedAsAgent() bool {
	return len(os.Args) == 2 && os.Args[1] == agentwire.Subcommand && os.Getenv(agentwire.SocketSetting) != ""
}

func startedByMemoryServer() bool {
	return parentSetting(memoryTestServeEnv) == "1"
}

func parentSetting(name string) string {
	parent, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", os.Getppid()))
	if err != nil {
		return ""
	}
	for _, setting := range strings.Split(string(parent), "\x00") {
		if value, found := strings.CutPrefix(setting, name+"="); found {
			return value
		}
	}
	return ""
}

const (
	standInExits     = "exit"
	standInServes    = "serve"
	standInAllocates = "allocate"
	standInHolds     = "hold"
)

func standInAgent() int {
	input := bufio.NewReader(os.Stdin)
	line, err := input.ReadString('\n')
	if err != nil {
		return 10
	}
	secret, err := agentwire.ReadStartLine(line)
	if err != nil {
		return 11
	}
	conn, err := net.Dial("unix", os.Getenv(agentwire.SocketSetting))
	if err != nil {
		return 12
	}
	if _, err := fmt.Fprintf(conn, "%d %x\n", os.Getpid(), secret); err != nil {
		return 13
	}
	behaviour, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return 14
	}
	behaviour = strings.TrimSpace(behaviour)
	switch behaviour {
	case standInExits:
		return 3
	case standInAllocates:
		go allocateUntilKilled()
	}
	go func() {
		for {
			if _, err := io.WriteString(conn, "renew\n"); err != nil {
				os.Exit(15)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	if behaviour == standInHolds {
		select {}
	}
	_, _ = io.Copy(io.Discard, input)
	return 0
}

var standInHeld [][]byte

func allocateUntilKilled() {
	for len(standInHeld) < 128 {
		chunk := make([]byte, 8<<20)
		for at := 0; at < len(chunk); at += 4096 {
			chunk[at] = 1
		}
		standInHeld = append(standInHeld, chunk)
		time.Sleep(2 * time.Millisecond)
	}
}

type standInHello struct {
	pid    int
	secret string
}

type standInListener struct {
	path   string
	secret []byte
	ln     net.Listener
	hellos chan standInHello

	mu         sync.Mutex
	alone      bool
	behaviours []string
	pids       []int
	closeIn    func()
	stopped    bool
	closedBy   time.Time
	slots      []int
	exits      []bool
	started    []time.Time
	exited     []time.Time
	renewed    time.Time
	health     *agentwire.Health
}

func newStandInListener(t *testing.T, behaviours ...string) *standInListener {
	t.Helper()
	dir, err := os.MkdirTemp("", "agent")
	if err != nil {
		t.Fatal(err)
	}
	if len(dir) > 90 {
		_ = os.Remove(dir)
		if dir, err = os.MkdirTemp("/tmp", "agent"); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	ln, err := net.Listen("unix", filepath.Join(dir, "agent.sock"))
	if err != nil {
		t.Fatal(err)
	}
	l := &standInListener{path: ln.Addr().String(), secret: bytes.Repeat([]byte{0x5a}, agentwire.SecretSize), ln: ln,
		hellos: make(chan standInHello, 64), behaviours: behaviours}
	t.Cleanup(func() {
		_ = ln.Close()
		l.mu.Lock()
		defer l.mu.Unlock()
		for _, pid := range l.pids {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	go l.accept()
	return l
}

func (l *standInListener) accept() {
	for {
		conn, err := l.ln.Accept()
		if err != nil {
			return
		}
		go l.serve(conn)
	}
}

func (l *standInListener) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	lines := bufio.NewReader(conn)
	line, err := lines.ReadString('\n')
	if err != nil {
		return
	}
	var hello standInHello
	if _, err := fmt.Sscanf(line, "%d %s", &hello.pid, &hello.secret); err != nil {
		return
	}
	l.mu.Lock()
	l.pids = append(l.pids, hello.pid)
	behaviour := l.behaviours[0]
	if len(l.behaviours) > 1 {
		l.behaviours = l.behaviours[1:]
	}
	l.mu.Unlock()
	if _, err := io.WriteString(conn, behaviour+"\n"); err != nil {
		return
	}
	l.hellos <- hello
	for {
		if _, err := lines.ReadString('\n'); err != nil {
			return
		}
		l.mu.Lock()
		l.renewed = time.Now()
		l.mu.Unlock()
	}
}

func (l *standInListener) Path() string   { return l.path }
func (l *standInListener) Secret() []byte { return l.secret }

func (l *standInListener) SetCloseStandardInput(closeIn func()) {
	l.mu.Lock()
	l.started = append(l.started, time.Now())
	if l.stopped {
		l.mu.Unlock()
		closeIn()
		return
	}
	l.closeIn = closeIn
	l.mu.Unlock()
}

func (l *standInListener) Stop() {
	l.mu.Lock()
	l.stopped = true
	closeIn := l.closeIn
	l.closeIn = nil
	l.mu.Unlock()
	if closeIn != nil {
		closeIn()
	}
}

func (l *standInListener) Close(_ clock.Clock, by time.Time) {
	l.Stop()
	l.mu.Lock()
	l.closedBy = by
	l.mu.Unlock()
	_ = l.ln.Close()
}

func (l *standInListener) SetRunSlots(slots int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.slots = append(l.slots, slots)
}

func (l *standInListener) LastRenewal() time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.renewed
}

func (l *standInListener) Health() (agentwire.Health, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.health == nil {
		return agentwire.Health{}, false
	}
	return *l.health, true
}

func (l *standInListener) AgentExited(_ context.Context, stopping bool) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.exits = append(l.exits, stopping)
	l.exited = append(l.exited, time.Now())
	l.renewed = time.Time{}
	return l.alone, nil
}

func (l *standInListener) read() (slots []int, exits []bool, closedBy time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.slots), slices.Clone(l.exits), l.closedBy
}

func (l *standInListener) restarts() (started, exited []time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.started), slices.Clone(l.exited)
}

func (l *standInListener) awaitHello(t *testing.T) standInHello {
	t.Helper()
	select {
	case hello := <-l.hellos:
		return hello
	case <-time.After(30 * time.Second):
		t.Fatal("no stand-in agent said hello within 30 s")
		return standInHello{}
	}
}

type lockedBuffer struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.String()
}

func standInBounds() agentBounds {
	return agentBounds{
		slots:          agentRunSlots,
		parallelism:    2,
		memoryLimit:    64 << 20,
		ceiling:        1 << 30,
		readPeriod:     10 * time.Millisecond,
		firstRestart:   20 * time.Millisecond,
		longestRestart: 160 * time.Millisecond,
		healthyLife:    time.Minute,
		renewalLimit:   20 * time.Second,
		exitGrace:      2 * time.Second,
		stopGrace:      3 * time.Second,
		killWindow:     time.Hour,
	}
}

type standInRun struct {
	supervisor *agentSupervisor
	logs       *lockedBuffer
	met        *metrics.Registry
	stop       context.CancelFunc
}

func superviseStandIn(t *testing.T, listener *standInListener, models []string, bounds agentBounds, c clock.Clock) standInRun {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	logs := &lockedBuffer{}
	supervisor := newAgentSupervisor(listener, executable, models, bounds, c, slog.New(slog.NewTextHandler(logs, nil)))
	met := metrics.New()
	registerAgentMetrics(met, supervisor)
	ctx, stop := context.WithCancel(context.Background())
	go supervisor.run(ctx)
	t.Cleanup(func() {
		stop()
		select {
		case <-supervisor.done:
		case <-time.After(bounds.stopGrace + 10*time.Second):
			t.Errorf("the supervisor did not stop within its grace of %v", bounds.stopGrace)
		}
		if t.Failed() {
			t.Logf("the supervisor wrote:\n%s", logs)
		}
	})
	return standInRun{supervisor: supervisor, logs: logs, met: met, stop: stop}
}

func awaitCondition(t *testing.T, what string, within time.Duration, holds func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !holds() {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not happen within %v", what, within)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func processGone(pid int) bool {
	return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

func TestAnAgentThatExitsAtOnceStartsAgainWithAGrowingWait(t *testing.T) {
	t.Parallel()
	listener := newStandInListener(t, standInExits)
	bounds := standInBounds()
	bounds.firstRestart, bounds.longestRestart = 100*time.Millisecond, 800*time.Millisecond
	run := superviseStandIn(t, listener, nil, bounds, clock.Real())
	waits := []time.Duration{100 * time.Millisecond, 200 * time.Millisecond, 400 * time.Millisecond, 800 * time.Millisecond,
		800 * time.Millisecond, 800 * time.Millisecond, 800 * time.Millisecond}
	for range len(waits) + 1 {
		listener.awaitHello(t)
	}
	started, exited := listener.restarts()
	if len(started) <= len(waits) || len(exited) < len(waits) {
		t.Fatalf("the listener saw %d starts and %d exits, want %d and %d", len(started), len(exited), len(waits)+1, len(waits))
	}
	for at, wait := range waits {
		gap := started[at+1].Sub(exited[at])
		if gap < wait {
			t.Errorf("start %d came %v after the agent before it exited, want at least the wait %v", at+2, gap, wait)
		}
		if gap > wait+4*time.Second {
			t.Errorf("start %d came %v after the agent before it exited, want the wait %v", at+2, gap, wait)
		}
	}
	select {
	case <-run.supervisor.done:
		t.Fatal("the supervisor stopped after its agent exited")
	default:
	}
	if _, exits, _ := listener.read(); len(exits) < len(waits) || slices.Contains(exits, true) {
		t.Fatalf("AgentExited was told %v, want %d or more exits, none of them a stop", exits, len(waits))
	}
}

func TestAStoppedAgentIsKilledAndStartedAgain(t *testing.T) {
	t.Parallel()
	listener := newStandInListener(t, standInServes)
	bounds := standInBounds()
	bounds.renewalLimit = 3 * time.Second
	run := superviseStandIn(t, listener, nil, bounds, clock.Real())
	first := listener.awaitHello(t)
	awaitCondition(t, "the first renewal", 10*time.Second, func() bool { return !listener.LastRenewal().IsZero() })
	if err := syscall.Kill(first.pid, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	renewed := listener.LastRenewal()
	awaitCondition(t, "the stopped agent's end", bounds.renewalLimit+10*time.Second, func() bool { return processGone(first.pid) })
	after := time.Since(renewed)
	if after < bounds.renewalLimit {
		t.Fatalf("the stopped agent ended %v after its last renewal, before the renewal limit %v", after, bounds.renewalLimit)
	}
	if after > bounds.renewalLimit+4*time.Second {
		t.Fatalf("the stopped agent ended %v after its last renewal, want the renewal limit %v", after, bounds.renewalLimit)
	}
	if second := listener.awaitHello(t); second.pid == first.pid {
		t.Fatalf("the killed agent %d said hello again", first.pid)
	}
	if !strings.Contains(run.logs.String(), "agent killed for missing its renewals") {
		t.Fatalf("no log line says why the agent was killed:\n%s", run.logs)
	}
}

var killedForMemoryLine = regexp.MustCompile(`msg="dispatch: agent killed for memory" memory_bytes=(\d+) ceiling_bytes=(\d+) pid=(\d+)`)

func TestAnAgentPastItsMemoryCeilingIsKilledAndCounted(t *testing.T) {
	t.Parallel()
	listener := newStandInListener(t, standInAllocates, standInServes)
	bounds := standInBounds()
	bounds.ceiling = 256 << 20
	run := superviseStandIn(t, listener, nil, bounds, clock.Real())
	first := listener.awaitHello(t)
	listener.awaitHello(t)
	found := killedForMemoryLine.FindStringSubmatch(run.logs.String())
	if found == nil {
		t.Fatalf("no line says the agent was killed for memory:\n%s", run.logs)
	}
	if memory, _ := strconv.ParseInt(found[1], 10, 64); memory <= bounds.ceiling || found[3] != strconv.Itoa(first.pid) {
		t.Fatalf("the kill line names %s bytes of agent %s, want more than the ceiling %d, of agent %d", found[1], found[3], bounds.ceiling, first.pid)
	}
	if !strings.Contains(run.logs.String(), fmt.Sprintf(`pid=%d state="signal: killed"`, first.pid)) {
		t.Fatalf("agent %d did not end by SIGKILL:\n%s", first.pid, run.logs)
	}
	if text := string(run.met.Text("envoy_dispatch_agent_memory_kills_total")); !strings.Contains(text, "\nenvoy_dispatch_agent_memory_kills_total 1\n") {
		t.Fatalf("the kill count reads:\n%s", text)
	}
}

func TestTwoKillsForMemoryInAnHourHalveTheSlotsForAnHour(t *testing.T) {
	t.Parallel()
	listener := newStandInListener(t, standInAllocates, standInAllocates, standInServes)
	bounds := standInBounds()
	bounds.ceiling = 192 << 20
	hours := clocktest.New(time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC))
	run := superviseStandIn(t, listener, nil, bounds, hours)
	for range 3 {
		listener.awaitHello(t)
	}
	if slots, _, _ := listener.read(); !slices.Equal(slots, []int{agentRunSlots, agentRunSlots / 2}) {
		t.Fatalf("the run slots went %v after two kills for memory in an hour, want %v", slots, []int{agentRunSlots, agentRunSlots / 2})
	}
	if text := string(run.met.Text("envoy_dispatch_agent_run_slots")); !strings.Contains(text, "\nenvoy_dispatch_agent_run_slots 2\n") {
		t.Fatalf("the slots gauge reads:\n%s", text)
	}
	hours.Advance(59 * time.Minute)
	time.Sleep(20 * bounds.readPeriod)
	if slots, _, _ := listener.read(); len(slots) != 2 {
		t.Fatalf("the run slots went %v before the hour ended", slots)
	}
	hours.Advance(time.Minute)
	awaitCondition(t, "the slots coming back an hour after the halving", 10*time.Second, func() bool {
		slots, _, _ := listener.read()
		return slices.Equal(slots, []int{agentRunSlots, agentRunSlots / 2, agentRunSlots})
	})
}

func TestKillsForMemoryThatARunAloneCausedLeaveTheSlots(t *testing.T) {
	t.Parallel()
	listener := newStandInListener(t, standInAllocates, standInAllocates, standInServes)
	listener.alone = true
	bounds := standInBounds()
	bounds.ceiling = 192 << 20
	run := superviseStandIn(t, listener, nil, bounds, clocktest.New(time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)))
	for range 3 {
		listener.awaitHello(t)
	}
	time.Sleep(20 * bounds.readPeriod)
	if slots, _, _ := listener.read(); !slices.Equal(slots, []int{agentRunSlots}) {
		t.Fatalf("the run slots went %v after two kills that one run alone caused, want %v", slots, []int{agentRunSlots})
	}
	if count := len(killedForMemoryLine.FindAllString(run.logs.String(), -1)); count != 2 {
		t.Fatalf("%d kills for memory, want 2:\n%s", count, run.logs)
	}
}

func TestTheAgentGetsOnlyItsModelSettings(t *testing.T) {
	t.Parallel()
	listener := newStandInListener(t, standInServes)
	env := envGetter(headerIdentityEnvironment(map[string]string{
		"DISPATCH_COMMAND_BAR_MODEL_KIND":              "anthropic",
		"DISPATCH_COMMAND_BAR_MODEL_ENDPOINT":          "https://models.example",
		"DISPATCH_COMMAND_BAR_MODEL_DEPLOYMENT":        "claude-fixture",
		"DISPATCH_COMMAND_BAR_MODEL_KEY_FILE":          "/run/keys/model",
		"DISPATCH_COMMAND_BAR_MODEL_TOKENS_PER_MINUTE": "100000",
		"DISPATCH_MODEL_DEPLOYMENT_QUOTAS":             "claude-fixture=1000000",
		"DISPATCH_TEST_MODEL_URL":                      "http://127.0.0.1:9",
		"DISPATCH_TEST_HOOKS":                          "1",
		"DISPATCH_REWRITE_DEFINE_MODEL_KEY_FILE":       "/run/keys/rewrite",
		"DISPATCH_AZURE_FEDERATED_TOKEN_FILE":          "/run/keys/azure",
	}))
	superviseStandIn(t, listener, agentModelSettings(env), agentBoundsFor(memorybudget.SplitOf(8<<30)), clock.Real())
	hello := listener.awaitHello(t)
	if hello.secret != hex.EncodeToString(listener.secret) {
		t.Fatalf("the agent read the secret %s from its standard input, want %x", hello.secret, listener.secret)
	}
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", hello.pid))
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
	slices.Sort(got)
	want := []string{
		"DISPATCH_AGENT_SOCKET=" + listener.path,
		"DISPATCH_COMMAND_BAR_MODEL_DEPLOYMENT=claude-fixture",
		"DISPATCH_COMMAND_BAR_MODEL_ENDPOINT=https://models.example",
		"DISPATCH_COMMAND_BAR_MODEL_KEY_FILE=/run/keys/model",
		"DISPATCH_COMMAND_BAR_MODEL_KIND=anthropic",
		"DISPATCH_COMMAND_BAR_MODEL_TOKENS_PER_MINUTE=100000",
		"DISPATCH_MODEL_DEPLOYMENT_QUOTAS=claude-fixture=1000000",
		"DISPATCH_TEST_HOOKS=1",
		"DISPATCH_TEST_MODEL_URL=http://127.0.0.1:9",
		"GOMAXPROCS=4",
		"GOMEMLIMIT=1073741857",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the agent's environment is\n%s\nwant exactly\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestTheAgentRunsAtNiceTenInAProcessGroupOfItsOwn(t *testing.T) {
	t.Parallel()
	listener := newStandInListener(t, standInServes)
	superviseStandIn(t, listener, nil, agentDefaultBounds, clock.Real())
	hello := listener.awaitHello(t)
	awaitCondition(t, "the agent's renewals", 10*time.Second, func() bool { return !listener.LastRenewal().IsZero() })
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", hello.pid))
	if err != nil {
		t.Fatal(err)
	}
	_, after, _ := bytes.Cut(stat, []byte(") "))
	if group := strings.Fields(string(after))[2]; group != strconv.Itoa(hello.pid) || group == strconv.Itoa(syscall.Getpgrp()) {
		t.Fatalf("agent %d is in process group %s, want a group of its own, apart from the server's %d", hello.pid, group, syscall.Getpgrp())
	}
	awaitCondition(t, "nice 10 on every thread of the agent", 5*time.Second, func() bool {
		niceness := threadNiceness(t, hello.pid)
		for _, nice := range niceness {
			if nice != strconv.Itoa(agentNice) {
				return false
			}
		}
		return len(niceness) > 1
	})
}

func TestReniceReachesEveryThreadOfARunningAgent(t *testing.T) {
	t.Parallel()
	listener := newStandInListener(t, standInServes)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(executable, agentwire.Subcommand)
	cmd.Env = []string{agentwire.SocketSetting + "=" + listener.path}
	cmd.SysProcAttr = agentProcessAttributes()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	})
	if _, err := io.WriteString(stdin, agentwire.StartLine(listener.secret)); err != nil {
		t.Fatal(err)
	}
	hello := listener.awaitHello(t)
	awaitCondition(t, "three threads in the agent", 10*time.Second, func() bool { return len(threadNiceness(t, hello.pid)) >= 3 })
	(&agentChild{pid: hello.pid}).renice()
	for thread, nice := range threadNiceness(t, hello.pid) {
		if nice != strconv.Itoa(agentNice) {
			t.Errorf("thread %s of agent %d runs at nice %s after the renice, want %d", thread, hello.pid, nice, agentNice)
		}
	}
}

func threadNiceness(t *testing.T, pid int) map[string]string {
	t.Helper()
	tasks, err := os.ReadDir(fmt.Sprintf("/proc/%d/task", pid))
	if err != nil {
		t.Fatal(err)
	}
	niceness := map[string]string{}
	for _, task := range tasks {
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/task/%s/stat", pid, task.Name()))
		if err != nil {
			continue
		}
		_, after, _ := bytes.Cut(stat, []byte(") "))
		if fields := strings.Fields(string(after)); len(fields) > 16 {
			niceness[task.Name()] = fields[16]
		}
	}
	t.Logf("nice of each thread of agent %d: %v", pid, niceness)
	return niceness
}

func TestAnAgentSocketInADirectoryOthersCanOpenStartsNoAgent(t *testing.T) {
	t.Parallel()
	listener := newStandInListener(t, standInServes)
	if err := os.Chmod(filepath.Dir(listener.path), 0o755); err != nil {
		t.Fatal(err)
	}
	run := superviseStandIn(t, listener, nil, standInBounds(), clock.Real())
	select {
	case <-run.supervisor.done:
	case <-time.After(10 * time.Second):
		t.Fatal("the supervisor did not refuse a socket directory that others can open")
	}
	select {
	case hello := <-listener.hellos:
		t.Fatalf("agent %d started beside a socket that others can open", hello.pid)
	default:
	}
	if _, _, closedBy := listener.read(); closedBy.IsZero() || !strings.Contains(run.logs.String(), "only this user may open it") {
		t.Fatalf("the listener was closed by %v, and the log reads:\n%s", closedBy, run.logs)
	}
}

func TestTheServersAgentSocketIsInADirectoryOnlyThisUserOpens(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	boot, err := resolveBootConfig(envGetter(headerIdentityEnvironment(map[string]string{"DISPATCH_NATS_DISABLED": "1"})))
	if err != nil {
		t.Fatal(err)
	}
	app, err := appContextFor(t, boot, routes.AppContextOptions{ServerURL: "http://127.0.0.1", Store: db, Lifetime: t.Context(),
		People: peoplestore.NewPgPeopleStore(db.Pool, testSigningKey, nil)})
	if err != nil {
		t.Fatal(err)
	}
	_, background := routes.New(app, dispatchapp.MountAPI, dispatchroles.All)
	t.Cleanup(background.Wait)
	listener, err := background.ListenAgent("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	info, err := os.Stat(filepath.Dir(listener.Path()))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o700 {
		t.Fatalf("the agent socket's directory has mode %v, want 0700", perm)
	}
	if err := privateAgentDirectory(listener.Path()); err != nil {
		t.Fatal(err)
	}
}

func TestClosingTheStandardInputStopsTheAgentWithinTheGrace(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		behaviour string
		exitGrace time.Duration
		stopGrace time.Duration
		killed    bool
	}{
		{"an agent that reads its standard input exits at its end", standInServes, 2 * time.Second, 3 * time.Second, false},
		{"an agent that does not is killed at the grace", standInHolds, 300 * time.Millisecond, 600 * time.Millisecond, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener := newStandInListener(t, row.behaviour)
			bounds := standInBounds()
			bounds.exitGrace, bounds.stopGrace = row.exitGrace, row.stopGrace
			run := superviseStandIn(t, listener, nil, bounds, clock.Real())
			hello := listener.awaitHello(t)
			awaitCondition(t, "the agent's renewals", 10*time.Second, func() bool { return !listener.LastRenewal().IsZero() })
			stopped := time.Now()
			run.stop()
			select {
			case <-run.supervisor.done:
			case <-time.After(row.stopGrace + 10*time.Second):
				t.Fatalf("the supervisor's stop did not end within its grace of %v", row.stopGrace)
			}
			took := time.Since(stopped)
			if row.killed && (took < row.exitGrace || took > row.stopGrace+time.Second) {
				t.Fatalf("the stop took %v, want the exit grace %v and at most the stop grace %v", took, row.exitGrace, row.stopGrace)
			}
			if !row.killed && took >= row.exitGrace {
				t.Fatalf("the stop took %v: the agent did not exit when its standard input closed", took)
			}
			if !processGone(hello.pid) {
				t.Fatalf("agent %d still exists after the stop", hello.pid)
			}
			_, exits, closedBy := listener.read()
			latest := stopped.Add(row.stopGrace + 100*time.Millisecond)
			if !slices.Equal(exits, []bool{true}) || closedBy.IsZero() || closedBy.After(latest) {
				t.Fatalf("AgentExited was told %v and the listener closed by %v, want one stop and a close by %v", exits, closedBy, latest)
			}
			if killedLine := strings.Contains(run.logs.String(), "did not exit when its standard input closed"); killedLine != row.killed {
				t.Fatalf("the log reads:\n%s", run.logs)
			}
		})
	}
}

func TestMetricsShowTheAgentsFiguresOnlyWhileAnAgentRuns(t *testing.T) {
	t.Parallel()
	listener := newStandInListener(t, standInServes)
	supervisor := newAgentSupervisor(listener, "", nil, standInBounds(), clock.Real(), slog.New(slog.DiscardHandler))
	met := metrics.New()
	registerAgentMetrics(met, supervisor)
	registerProcessMetrics(met)
	agentFigures := []string{"envoy_dispatch_agent_goroutines", "envoy_dispatch_agent_heap_live_bytes", "envoy_dispatch_agent_memory_total_bytes",
		"envoy_dispatch_agent_memory_limit_bytes", "envoy_dispatch_agent_runs_working", "envoy_dispatch_agent_stuck_goroutines", "envoy_dispatch_agent_start_time_seconds"}
	for _, name := range agentFigures {
		if text := string(met.Text(name)); strings.Contains(text, "\n"+name+" ") {
			t.Errorf("with no agent, %s has a sample:\n%s", name, text)
		}
	}
	listener.mu.Lock()
	listener.health = &agentwire.Health{Goroutines: 12, HeapLiveBytes: 3 << 20, TotalBytes: 9 << 20, MemoryLimitBytes: 3 << 30, Working: 2, StuckGoroutines: 1}
	listener.mu.Unlock()
	supervisor.childStarted.Store(1767000000)
	for name, want := range map[string]int64{
		"envoy_dispatch_agent_goroutines": 12, "envoy_dispatch_agent_heap_live_bytes": 3 << 20, "envoy_dispatch_agent_memory_total_bytes": 9 << 20,
		"envoy_dispatch_agent_memory_limit_bytes": 3 << 30, "envoy_dispatch_agent_runs_working": 2, "envoy_dispatch_agent_stuck_goroutines": 1,
		"envoy_dispatch_agent_start_time_seconds": 1767000000, "envoy_dispatch_api_start_time_seconds": processStarted.Unix(),
		"envoy_dispatch_agent_memory_ceiling_bytes": standInBounds().ceiling,
	} {
		if text := string(met.Text(name)); !strings.Contains(text, fmt.Sprintf("\n%s %d\n", name, want)) {
			t.Errorf("%s reads %q, want %d", name, text, want)
		}
	}
	runtime.GC()
	for _, name := range []string{"envoy_dispatch_api_goroutines", "envoy_dispatch_api_memory_total_bytes", "envoy_dispatch_api_memory_limit_bytes"} {
		sample := regexp.MustCompile(`\n` + name + ` (\d+)\n`).FindStringSubmatch(string(met.Text(name)))
		if sample == nil {
			t.Errorf("%s has no sample", name)
			continue
		}
		if value, _ := strconv.ParseInt(sample[1], 10, 64); value <= 0 {
			t.Errorf("%s reads %d, want a positive figure of this process", name, value)
		}
	}
}
