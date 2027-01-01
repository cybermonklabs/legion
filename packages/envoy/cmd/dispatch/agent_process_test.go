//go:build memory && testhooks

package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
	"github.com/sjawhar/envoy/internal/dispatch/memorybudget"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	agentClockFileEnv       = "DISPATCH_RUN_BOUNDS_TEST_AGENT_CLOCK_FILE"
	agentStuckProseEnv      = "DISPATCH_RUN_BOUNDS_TEST_AGENT_STUCK_PROSE"
	agentCallbackPanicEnv   = "DISPATCH_RUN_BOUNDS_TEST_AGENT_CALLBACK_PANIC"
	serverRoutePanicFileEnv = "DISPATCH_RUN_BOUNDS_TEST_SERVER_ROUTE_PANIC_FILE"

	agentStuckWords    = "(the harbour's stuck call)"
	agentPanicWords    = "(the harbour's planned panic)"
	agentCallbackWords = "(the harbour's callback panic)"

	agentStuckLine    = "run bounds test: a model call ignores its context\n"
	agentCallbackLine = "run bounds test: a model loop's callback panics\n"

	agentStuckGrace     = 30 * time.Second
	agentGaveUp         = "dispatch: a command-bar run's model call passed its deadline and did not return, so the agent gives up its lease"
	agentExits          = "dispatch: the agent gives up its goroutines and exits"
	agentPlanPanicked   = "dispatch: planning a change panicked"
	agentKilledUnended  = "AGENT_KILLED: the work on this run stopped three times without an end"
	agentKilledPanicked = "AGENT_KILLED: planning the change panicked"
	serverCallPanicked  = "dispatch: command-bar call panicked"
	agentStopsToEnd     = 3
)

func init() {
	if !startedAsAgent() || !startedByMemoryServer() {
		return
	}
	clockFile, stuck, callback := parentSetting(agentClockFileEnv), parentSetting(agentStuckProseEnv), parentSetting(agentCallbackPanicEnv)
	if clockFile == "" && stuck == "" && callback == "" {
		return
	}
	shapeAgent(func(agent *goingagent.Agent) {
		if clockFile != "" {
			agent.Clock = &fileClock{Clock: clock.Real(), path: clockFile}
		}
		if stuck != "" || callback != "" {
			agent.Proser = &plantedProser{Proser: agent.Proser, stuck: stuck, callback: callback}
		}
	})
}

func init() {
	file := os.Getenv(serverRoutePanicFileEnv)
	if startedAsAgent() || os.Getenv(memoryTestServeEnv) != "1" || file == "" {
		return
	}
	builders := core.RouteRegistryRowBuildersForTest(core.ApiRegistryForTest)
	for at, build := range builders {
		builders[at] = func(s *core.Server) core.RouteRow {
			row := build(s)
			if row.Method == http.MethodGet && row.Pattern == "/issues/{key}" {
				row.Handler = panicOnceAt(file, row.Handler)
			}
			return row
		}
	}
}

func panicOnceAt(file string, next http.HandlerFunc) http.HandlerFunc {
	var panicked atomic.Bool
	return func(w http.ResponseWriter, r *http.Request) {
		if path, err := os.ReadFile(file); err == nil && len(path) > 0 && strings.HasSuffix(r.URL.Path, string(path)) && panicked.CompareAndSwap(false, true) {
			panic("run bounds test: the route of an issue panics")
		}
		next(w, r)
	}
}

type fileClock struct {
	clock.Clock
	path string

	mu     sync.Mutex
	read   time.Time
	offset time.Duration
}

func (c *fileClock) Now() time.Time {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if now.Sub(c.read) >= 20*time.Millisecond {
		c.read = now
		if offset, ok := fileDuration(c.path); ok {
			c.offset = offset
		}
	}
	return now.Add(c.offset)
}

func setAgentClock(t *testing.T, path string, offset time.Duration) {
	t.Helper()
	next := path + ".next"
	if err := os.WriteFile(next, []byte(offset.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, path); err != nil {
		t.Fatal(err)
	}
}

type plantedProser struct {
	goingagent.Proser
	stuck, callback string
}

func (p *plantedProser) Prose(ctx context.Context, bound going.Bound, system, input string, onText func(string) error) (going.Prosed, error) {
	switch {
	case p.callback != "" && strings.Contains(input, p.callback):
		return p.Proser.Prose(ctx, bound, system, input, func(string) error {
			fmt.Print(agentCallbackLine)
			panic("run bounds test: the planned panic of a model loop's callback")
		})
	case p.stuck != "" && strings.Contains(input, p.stuck):
		_, _ = p.Proser.Prose(context.WithoutCancel(ctx), bound, system, input, onText)
		fmt.Print(agentStuckLine)
		<-runBoundsHeld
	}
	return p.Proser.Prose(ctx, bound, system, input, onText)
}

type agentRun struct {
	state, reason string
	kills         int
	leased        bool
}

func (s *runServer) agentRuns(t *testing.T, ctx context.Context, ids []string) map[string]agentRun {
	t.Helper()
	rows, err := s.memory.database.Pool.Query(ctx, `select id::text, state, coalesce(stop_reason, ''), kills,
		coalesce(lease_ends_at > statement_timestamp(), false) from going_runs where id = any($1::uuid[])`, ids)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	runs := map[string]agentRun{}
	for rows.Next() {
		var id string
		var run agentRun
		if err := rows.Scan(&id, &run.state, &run.reason, &run.kills, &run.leased); err != nil {
			t.Fatal(err)
		}
		runs[id] = run
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return runs
}

func told(runs map[string]agentRun, ids []string) string {
	shown := make([]string, len(ids))
	for i, id := range ids {
		run := runs[id]
		shown[i] = fmt.Sprintf("%s %s kills=%d leased=%t %q", id, run.state, run.kills, run.leased, run.reason)
	}
	return strings.Join(shown, "; ")
}

func (s *runServer) requireServing(t *testing.T) {
	t.Helper()
	s.requireRunning(t)
	answer, err := s.trySend(http.MethodGet, "/healthz", "", nil, nil)
	if err != nil || answer.status != http.StatusOK {
		t.Fatalf("the server process %d answers /healthz with %d, %v; want 200", s.pid, answer.status, err)
	}
}

func (s *runServer) requireRunning(t *testing.T) {
	t.Helper()
	select {
	case <-s.exited:
		t.Fatalf("the server process %d exited:\n%s", s.pid, s.outputTail())
	default:
	}
}

// TestAStuckStepGivesUpItsLeaseAndTheAgentStartsAgain: four ask runs whose model call does not
// return, even once its context ends, hold the agent's four places. Each time the agent's clock
// passes their calls' deadline and the 30 s grace, the agent gives up each lease, counts each
// goroutine stuck and exits, and the server starts it again; the runs are claimed again, and each
// claim counts one stop of their work. The third time, the claim fails them AGENT_KILLED, and a
// fifth run that stayed queued behind them plans and waits. The server is one process all along,
// and each start of the agent is a new process.
func TestAStuckStepGivesUpItsLeaseAndTheAgentStartsAgain(t *testing.T) { //nolint:paralleltest // it counts one server's agent processes
	clock := filepath.Join(t.TempDir(), "agent-clock")
	setAgentClock(t, clock, 0)
	s := startRunServer(t, runSeed{targets: 1, spec: 1 << 10, comments: 2, roster: len(runBoundsPeople)},
		agentClockFileEnv+"="+clock, agentStuckProseEnv+"="+agentStuckWords)
	ctx := testwait.ReadingContext(t)
	key := s.targets[0].Key
	var stuck []string
	for _, login := range []string{"alice", "alice", "bob", "bob"} {
		id, err := s.queueLine(login, "ask", "What does "+key+" say about the harbour hull "+agentStuckWords, "")
		if err != nil {
			t.Fatal(err)
		}
		stuck = append(stuck, id)
	}
	stuckCalls := func(want int) func() (string, bool) {
		return func() (string, bool) {
			n := strings.Count(s.output.String(), agentStuckLine)
			return fmt.Sprintf("%d model calls stuck; %s", n, told(s.agentRuns(t, ctx, stuck), stuck)), n >= want
		}
	}
	testwait.Until(t, "the four runs' model calls", stuckCalls(runBoundsPlaces))
	fifth, err := s.queueRun("carol", runBoundsWords(key), "")
	if err != nil {
		t.Fatal(err)
	}
	all := append(slices.Clone(stuck), fifth)
	if runs := s.agentRuns(t, ctx, all); runs[fifth].state != "queued" {
		t.Fatalf("the fifth run is not queued while four stuck runs hold the agent's places: %s", told(runs, all))
	}
	if pids := s.agentPIDs(); len(pids) != 1 {
		t.Fatalf("the server started %d agent processes before any call was stuck, want 1: %v", len(pids), pids)
	}
	var offset time.Duration
	for round := 1; round <= agentStopsToEnd; round++ {
		offset += going.ProseTime + agentStuckGrace + 2*time.Second
		setAgentClock(t, clock, offset)
		testwait.Until(t, fmt.Sprintf("start %d of the agent, once its clock passed the stuck calls' deadline and grace", round+1),
			func() (string, bool) {
				return told(s.agentRuns(t, ctx, all), all), len(s.agentPIDs()) == round+1
			})
		if round == agentStopsToEnd {
			break
		}
		testwait.Until(t, fmt.Sprintf("the four runs claimed again after exit %d of the agent", round), stuckCalls(runBoundsPlaces*(round+1)))
		runs := s.agentRuns(t, ctx, all)
		for _, id := range stuck {
			if run := runs[id]; run.state != "working" || run.kills != round {
				t.Fatalf("after exit %d of the agent: %s; want each stuck run working with %d stops counted", round, told(runs, all), round)
			}
		}
		if runs[fifth].state != "queued" {
			t.Fatalf("after exit %d of the agent the fifth run is not queued behind the four claimed again: %s", round, told(runs, all))
		}
	}
	testwait.Until(t, "the stuck runs to fail and the fifth to plan", func() (string, bool) {
		runs := s.agentRuns(t, ctx, all)
		ended := runs[fifth].state == "waiting"
		for _, id := range stuck {
			ended = ended && runs[id].state == "failed"
		}
		return told(runs, all), ended
	})
	runs := s.agentRuns(t, ctx, all)
	for _, id := range stuck {
		if run := runs[id]; run.reason != agentKilledUnended || run.kills != agentStopsToEnd {
			t.Errorf("stuck run %s failed with %q and %d stops counted, want %q and %d", id, run.reason, run.kills, agentKilledUnended, agentStopsToEnd)
		}
	}
	output := s.output.String()
	if n := strings.Count(output, agentGaveUp); n != agentStopsToEnd*runBoundsPlaces {
		t.Errorf("the agents gave up %d leases of stuck calls, want %d", n, agentStopsToEnd*runBoundsPlaces)
	}
	if n := strings.Count(output, agentExits); n != agentStopsToEnd {
		t.Errorf("the agent exited %d times for its stuck goroutines, want %d", n, agentStopsToEnd)
	}
	pids := s.agentPIDs()
	if distinct := len(slices.Compact(slices.Sorted(slices.Values(pids)))); len(pids) != agentStopsToEnd+1 || distinct != len(pids) {
		t.Errorf("the server started the agent as processes %v, want %d distinct processes", pids, agentStopsToEnd+1)
	}
	s.requireServing(t)
	t.Logf("server process %d; agent processes %v; the fifth run %s %s", s.pid, pids, fifth, runs[fifth].state)
}

// TestAPanicInTheAgentStopsNoRequestOfTheServer: a run whose first decision panics in the agent's
// goroutine for it fails with "AGENT_KILLED: planning the change panicked", and an ask run whose model loop's text callback panics
// ends, while a run queued beside them plans and waits. The agent is the one process the server
// started, and the server, the process the test started, answers the next request. Then the route
// of one issue panics once in the server while it serves a read of the agent: that run fails
// with the same words, the server logs the recovered panic, the same server process carries out
// the next run of that issue, and it answers the next request.
func TestAPanicInTheAgentStopsNoRequestOfTheServer(t *testing.T) { //nolint:paralleltest // it counts one server's agent processes
	routePanic := filepath.Join(t.TempDir(), "route-panic")
	s := startRunServer(t, runSeed{targets: 1, spec: 1 << 10, comments: 2, roster: len(runBoundsPeople)},
		runBoundsAgentPanicEnv+"="+agentPanicWords, agentCallbackPanicEnv+"="+agentCallbackWords, serverRoutePanicFileEnv+"="+routePanic)
	ctx := testwait.ReadingContext(t)
	key := s.targets[0].Key
	first, _ := s.agentPID(t)
	settled := func(what string, ids []string) map[string]agentRun {
		t.Helper()
		testwait.Until(t, what+" to end, a second agent process, or the server's exit", func() (string, bool) {
			runs := s.agentRuns(t, ctx, ids)
			select {
			case <-s.exited:
				return fmt.Sprintf("the server process %d exited; %s", s.pid, told(runs, ids)), true
			default:
			}
			if pids := s.agentPIDs(); len(pids) > 1 {
				return fmt.Sprintf("agent processes %v; %s", pids, told(runs, ids)), true
			}
			for _, id := range ids {
				if state := runs[id].state; state == "queued" || state == "working" {
					return told(runs, ids), false
				}
			}
			return told(runs, ids), true
		})
		s.requireRunning(t)
		runs := s.agentRuns(t, ctx, ids)
		if pids := s.agentPIDs(); !slices.Equal(pids, []int{first}) {
			t.Fatalf("the server started the agent as process %d, and as processes %v by the end of %s; want the one process: %s", first, pids, what, told(runs, ids))
		}
		return runs
	}
	panicking, err := s.queueRun("alice", runBoundsWords(key)+" "+agentPanicWords, "")
	if err != nil {
		t.Fatal(err)
	}
	callback, err := s.queueLine("bob", "ask", "What does "+key+" say about the harbour hull "+agentCallbackWords, "")
	if err != nil {
		t.Fatal(err)
	}
	beside, err := s.queueRun("carol", runBoundsWords(key), "")
	if err != nil {
		t.Fatal(err)
	}
	all := []string{panicking, callback, beside}
	runs := settled("the three runs", all)
	if run := runs[panicking]; run.state != "failed" || run.reason != agentKilledPanicked {
		t.Errorf("the run that panicked in its goroutine ended %s %q, want failed %q", run.state, run.reason, agentKilledPanicked)
	}
	if runs[beside].state != "waiting" {
		t.Errorf("the run beside the panics did not plan: %s", told(runs, all))
	}
	output := s.output.String()
	if !strings.Contains(output, agentPlanPanicked) {
		t.Error("the agent logged no recovered panic of a run's goroutine")
	}
	if !strings.Contains(output, agentCallbackLine) {
		t.Error("no model loop's callback panicked: the ask run's model sent no text")
	}
	s.requireServing(t)
	t.Logf("server process %d; agent process %d; %s", s.pid, first, told(runs, all))

	next := routePanic + ".next"
	if err := os.WriteFile(next, []byte("/issues/"+key), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, routePanic); err != nil {
		t.Fatal(err)
	}
	routed, err := s.queueRun("dave", runBoundsWords(key), "")
	if err != nil {
		t.Fatal(err)
	}
	runs = settled("the run whose read panics in the server", []string{routed})
	if run := runs[routed]; run.state != "failed" || run.reason != agentKilledPanicked {
		t.Errorf("the run whose read of %s panicked in the server ended %s %q, want failed %q", key, run.state, run.reason, agentKilledPanicked)
	}
	if !strings.Contains(s.output.String(), serverCallPanicked) {
		t.Errorf("the server logged no recovered panic of the route it ran for the agent (%q)", serverCallPanicked)
	}
	s.requireServing(t)
	again, err := s.queueRun("dave", runBoundsWords(key), "")
	if err != nil {
		t.Fatal(err)
	}
	if runs = settled("the next run of the same issue", []string{again}); runs[again].state != "waiting" {
		t.Errorf("after the route's panic the server process %d did not carry out the next run of %s: %s", s.pid, key, told(runs, []string{again}))
	}
	s.requireServing(t)
	t.Logf("server process %d; agent process %d; %s", s.pid, first, told(s.agentRuns(t, ctx, []string{routed, again}), []string{routed, again}))
}

const (
	// raceAloneEnv, set to 1, says that this test process is alone in its container, whose memory
	// limit is at most raceContainerMost, so a kernel kill there ends no other work.
	raceAloneEnv      = "DISPATCH_TEST_ALONE_IN_CONTAINER"
	raceContainerMost = 8 << 30
	// raceServerHeld is what the server holds above its rest while its agent grows: the bound of
	// TestTheServerHeapWithEveryRunPlaceInUse.
	raceServerHeld = 1 << 30
	raceKills      = 2
	raceSample     = 5 * time.Millisecond

	agentMemoryKilled = "dispatch: agent killed for memory"
)

// TestTheServerKillsItsAgentBeforeTheKernelDoes: alone in a container whose memory limit is at
// most 8 GiB, and with the server holding 1 GiB above its rest (the bound of
// TestTheServerHeapWithEveryRunPlaceInUse), the real agent writes as many bytes as the container's
// limit, on each of its processors, for each run it claims. Each time, the server kills the agent
// for memory above its share of the container before the kernel acts: the container's oom_kill
// count does not move, the server is the process the test started and answers, and the agent
// starts again as a new process. The test logs the agent's largest growth in one of the server's
// memory reads (agentMemoryPeriod) and the container's highest anonymous memory. A kernel kill
// would end whatever else shares the container, so the test runs only where raceAloneEnv says that
// it is alone there.
func TestTheServerKillsItsAgentBeforeTheKernelDoes(t *testing.T) { //nolint:paralleltest // it reads its whole container's memory
	limit := aloneInContainer(t)
	ceiling := memorybudget.SplitOf(limit).AgentCeiling
	oomKills := func() int64 {
		t.Helper()
		kills, err := containerValue("memory.events", "oom_kill")
		if err != nil {
			t.Fatal(err)
		}
		return kills
	}
	s := startRunServer(t, runSeed{targets: 1, spec: 1 << 10, comments: 2, roster: len(runBoundsPeople)},
		runBoundsKeepEnv+"="+strconv.Itoa(raceServerHeld/len(runBoundsPeople)),
		runBoundsAgentKeepEnv+"="+strconv.FormatInt(limit, 10))
	oomBefore := oomKills()
	rest, err := statusBytes(s.pid, "VmRSS")
	if err != nil {
		t.Fatal(err)
	}
	first, _ := s.agentPID(t)
	race := s.watchRace(t)
	key := s.targets[0].Key
	for _, login := range runBoundsPeople {
		if _, err := s.queueRun(login, runBoundsWords(key), ""); err != nil {
			t.Fatal(err)
		}
	}
	held := testwait.Until(t, "the server to hold its bytes above its rest", func() (int64, bool) {
		s.requireRunning(t)
		resident, err := statusBytes(s.pid, "VmRSS")
		return resident, err == nil && resident-rest >= raceServerHeld
	})
	heldFrom := len(s.memoryKills())
	testwait.Until(t, fmt.Sprintf("%d kills of the agent for memory while the server holds its bytes, or a kernel kill", raceKills), func() (string, bool) {
		kills, oom := len(s.memoryKills())-heldFrom, oomKills()
		select {
		case <-s.exited:
			return "the server exited", true
		default:
		}
		return fmt.Sprintf("%d kills; oom_kill %d; %s", kills, oom, race.told()), kills >= raceKills || oom != oomBefore
	})
	if oom := oomKills(); oom != oomBefore {
		t.Fatalf("the kernel killed %d processes of the container for memory (memory.events oom_kill %d to %d) before the server killed its agent %d times with its bytes held: %s",
			oom-oomBefore, oomBefore, oom, raceKills, race.told())
	}
	s.requireServing(t)
	kills := s.memoryKills()
	pids := s.agentPIDs()
	for _, kill := range kills {
		if kill.ceiling != ceiling || kill.memory <= ceiling || !slices.Contains(pids, kill.pid) {
			t.Errorf("the server killed process %d at %d bytes above a ceiling of %d; want an agent it started, above %d, the agent's share of a container of %d bytes",
				kill.pid, kill.memory, kill.ceiling, ceiling, limit)
		}
	}
	last := kills[len(kills)-1].pid
	pids = testwait.Until(t, "the agent to start again after its last kill", func() ([]int, bool) {
		pids := s.agentPIDs()
		return pids, pids[len(pids)-1] != last
	})
	if distinct := len(slices.Compact(slices.Sorted(slices.Values(pids)))); distinct != len(pids) || pids[0] != first {
		t.Errorf("the server started the agent as processes %v, want distinct processes from %d", pids, first)
	}
	race.stop()
	t.Logf("server process %d, %d MiB at rest and %d MiB holding its bytes; agent processes %v; kills %v; %s; the container's limit %d MiB",
		s.pid, rest>>20, held>>20, pids, kills, race.told(), limit>>20)
}

// aloneInContainer is the memory limit of this test's container, where raceAloneEnv says that the
// test process is alone there; elsewhere it skips the test.
func aloneInContainer(t *testing.T) int64 {
	t.Helper()
	if os.Getenv(raceAloneEnv) != "1" {
		t.Skipf("a kernel kill ends whatever shares the container, so this test runs only alone in a container whose memory limit is at most %d GiB, with %s=1",
			raceContainerMost>>30, raceAloneEnv)
	}
	limit := memorybudget.ContainerLimit()
	if limit <= 0 || limit > raceContainerMost {
		t.Fatalf("%s=1 says that this test is alone in a container limited to at most %d GiB, but its memory limit is %d bytes", raceAloneEnv, raceContainerMost>>30, limit)
	}
	return limit
}

// containerValue is the value of key in the file of this process's cgroup, such as oom_kill in
// memory.events.
func containerValue(file, key string) (int64, error) {
	lines, err := os.ReadFile(filepath.Join("/sys/fs/cgroup", file))
	if err != nil {
		return 0, err
	}
	for line := range strings.Lines(string(lines)) {
		if named, value, ok := strings.Cut(strings.TrimSpace(line), " "); ok && named == key {
			return strconv.ParseInt(value, 10, 64)
		}
	}
	return 0, fmt.Errorf("no %s in the cgroup's %s", key, file)
}

// memoryKill is one kill of the agent for memory, as the server logs it.
type memoryKill struct {
	pid             int
	memory, ceiling int64
}

func (k memoryKill) String() string {
	return fmt.Sprintf("%d at %d MiB", k.pid, k.memory>>20)
}

// memoryKills is each kill of its agent for memory that the server logged, in order.
func (s *runServer) memoryKills() []memoryKill {
	var kills []memoryKill
	for _, line := range dispatchlog.ServerLines(s.output.String()) {
		if line.Message != agentMemoryKilled {
			continue
		}
		var kill memoryKill
		pid, _ := line.Field("pid")
		memory, _ := line.Field("memory_bytes")
		ceiling, _ := line.Field("ceiling_bytes")
		kill.pid, _ = strconv.Atoi(pid)
		kill.memory, _ = strconv.ParseInt(memory, 10, 64)
		kill.ceiling, _ = strconv.ParseInt(ceiling, 10, 64)
		kills = append(kills, kill)
	}
	return kills
}

// raceWatch reads, every raceSample, the resident memory of the agent the server started last and
// the anonymous memory of the container.
type raceWatch struct {
	stop func()

	mu       sync.Mutex
	grew     int64
	grewOver time.Duration
	grewPID  int
	anon     int64
	reads    int
}

func (s *runServer) watchRace(t *testing.T) *raceWatch {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	w := &raceWatch{stop: func() { cancel(); <-done }}
	t.Cleanup(w.stop)
	go func() {
		defer close(done)
		type reading struct {
			at       time.Time
			resident int64
		}
		var pid int
		var window []reading
		var named time.Time
		tick := time.NewTicker(raceSample)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			now := time.Now()
			if now.Sub(named) >= 20*raceSample {
				if pids := s.agentPIDs(); len(pids) > 0 && pids[len(pids)-1] != pid {
					pid, window = pids[len(pids)-1], nil
				}
				named = now
			}
			resident, residentErr := statusBytes(pid, "VmRSS")
			anon, anonErr := containerValue("memory.stat", "anon")
			w.mu.Lock()
			w.reads++
			if residentErr == nil {
				window = append(window, reading{now, resident})
				for len(window) > 1 && now.Sub(window[1].at) >= agentMemoryPeriod {
					window = window[1:]
				}
				if grew := resident - window[0].resident; grew > w.grew {
					w.grew, w.grewOver, w.grewPID = grew, now.Sub(window[0].at), pid
				}
			}
			if anonErr == nil {
				w.anon = max(w.anon, anon)
			}
			w.mu.Unlock()
		}
	}()
	return w
}

// told says the agent's largest growth in one of the server's memory reads, and the container's
// highest anonymous memory.
func (w *raceWatch) told() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	rate := 0.0
	if w.grewOver > 0 {
		rate = float64(w.grew) / w.grewOver.Seconds() / (1 << 30)
	}
	return fmt.Sprintf("agent %d grew %d MiB in %s (%.2f GiB/s), the most in one memory read of %s; the container's anonymous memory peaked at %d MiB in %d readings",
		w.grewPID, w.grew>>20, w.grewOver.Round(time.Millisecond), rate, agentMemoryPeriod, w.anon>>20, w.reads)
}
