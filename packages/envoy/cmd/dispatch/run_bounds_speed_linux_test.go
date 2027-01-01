//go:build memory && testhooks

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	speedReads          = 500
	speedLeast          = 3 * time.Second
	speedLivez          = 100 * time.Millisecond
	speedLivezBound     = time.Second
	speedDecision       = 100 * time.Millisecond
	speedFirstStep      = 483 * time.Millisecond
	speedFirstWord      = 3199 * time.Millisecond
	speedFullShare      = 0.9
	speedGCPercent      = 100
	speedOtherWorkShare = 0.1
)

const speedControlEnv = "RUN_BOUNDS_TEST_DELAY_FIXED_READ"

type speedWindow struct {
	reads, livez []time.Duration
	working      []int
	served       []servedLine
}

type servedLine struct {
	path                            string
	elapsed, database, calls, waits int64
}

func servedLines(output string) []servedLine {
	var lines []servedLine
	for line := range strings.Lines(output) {
		if !strings.HasPrefix(line, "{") || !strings.Contains(line, `"message":"dispatch: request"`) {
			continue
		}
		var fields struct {
			Path     string `json:"path"`
			Elapsed  int64  `json:"elapsed_ms"`
			Database int64  `json:"db_ms"`
			Calls    int64  `json:"db_calls"`
			Waits    int64  `json:"db_wait_ms"`
		}
		if json.Unmarshal([]byte(line), &fields) == nil {
			lines = append(lines, servedLine{path: fields.Path, elapsed: fields.Elapsed, database: fields.Database, calls: fields.Calls, waits: fields.Waits})
		}
	}
	return lines
}

func (w speedWindow) servedSplit(path string) string {
	var fixed []servedLine
	var others, otherDatabase, otherWaits int64
	for _, line := range w.served {
		if line.path == path {
			fixed = append(fixed, line)
			continue
		}
		others++
		otherDatabase += line.database
		otherWaits += line.waits
	}
	if len(fixed) == 0 {
		return "the server wrote no line of " + path
	}
	slices.SortFunc(fixed, func(a, b servedLine) int { return int(b.elapsed - a.elapsed) })
	slowest := fixed[:max(1, len(fixed)/100)]
	var elapsed, database, calls, waits int64
	for _, line := range slowest {
		elapsed += line.elapsed
		database += line.database
		calls += line.calls
		waits += line.waits
	}
	n := float64(len(slowest))
	return fmt.Sprintf("the server's %d lines of the read: its slowest %d took %.1f ms in the handler, %.1f ms in the database over %.1f statements and %.1f ms waiting for a connection on average; %d lines of other paths, %d ms in the database and %d ms waiting",
		len(fixed), len(slowest), float64(elapsed)/n, float64(database)/n, float64(calls)/n, float64(waits)/n, others, otherDatabase, otherWaits)
}

func (w speedWindow) full() float64 {
	full := 0
	for _, working := range w.working {
		if working >= runBoundsPlaces {
			full++
		}
	}
	return float64(full) / float64(max(1, len(w.working)))
}

func (w speedWindow) String() string {
	sorted := slices.Sorted(slices.Values(w.reads))
	at := func(share float64) time.Duration { return sorted[min(len(sorted)-1, int(share*float64(len(sorted))))] }
	return fmt.Sprintf("%d reads: p50 %v, p90 %v, p99 %v, max %v; /livez %d asks, max %v; every place working in %.0f%% of %d samples",
		len(w.reads), at(0.5), at(0.9), p99(w.reads), sorted[len(sorted)-1], len(w.livez), slices.Max(w.livez), 100*w.full(), len(w.working))
}

type windowCost struct {
	serverCPU, agentCPU time.Duration
	collections         uint32
	paused              time.Duration
	server, agent, test sched
	postgres            map[int]sched
	backends            int
	postgresRan         sched
	cpus                cpuTimes
	goRuntime           map[string]goRuntimeFigure
}

func (c windowCost) String() string {
	return fmt.Sprintf("server CPU %v, agent CPU %v, %d collections of the server pausing it %v; %s; the server's threads %s, the agent's %s, this test's %s, Postgres's %d backends %s",
		c.serverCPU.Round(time.Millisecond), c.agentCPU.Round(time.Millisecond), c.collections, c.paused, c.cpus, c.server, c.agent, c.test, c.backends, c.postgresRan)
}

func (c windowCost) runtimeWords() string {
	figure := func(name string) float64 { return c.goRuntime[name].Value }
	seconds := func(name string) time.Duration {
		return time.Duration(figure(name) * float64(time.Second)).Round(time.Millisecond)
	}
	waits := c.goRuntime["/sched/latencies:seconds"]
	var total, over uint64
	for i, n := range waits.Counts {
		total += n
		if waits.Upper[i] > 0.001 {
			over += n
		}
	}
	at := func(share float64) string {
		want := uint64(math.Ceil(share * float64(total)))
		var seen uint64
		for i, n := range waits.Counts {
			seen += n
			if seen >= want && n > 0 {
				return time.Duration(waits.Upper[i] * float64(time.Second)).Round(time.Microsecond).String()
			}
		}
		return "UNKNOWN"
	}
	return fmt.Sprintf("the server's goroutines waited to run %d times: p99 under %s, p99.9 under %s, the longest under %s, %d over 1ms; its collector ran %v cycles, assists %v, dedicated workers %v, idle workers %v, pauses %v of CPU and %v of the program's time; it allocated %.0f MiB and kept %.0f MiB live",
		total, at(0.99), at(0.999), at(1), over, figure("/gc/cycles/total:gc-cycles"),
		seconds("/cpu/classes/gc/mark/assist:cpu-seconds"), seconds("/cpu/classes/gc/mark/dedicated:cpu-seconds"),
		seconds("/cpu/classes/gc/mark/idle:cpu-seconds"), seconds("/cpu/classes/gc/pause:cpu-seconds"),
		seconds("/sched/pauses/total/gc:seconds"), figure("/gc/heap/allocs:bytes")/(1<<20), figure("/gc/heap/live:bytes")/(1<<20))
}

func (s *runServer) costNow(t *testing.T) windowCost {
	t.Helper()
	agent, _ := s.agentPID(t)
	cost := windowCost{serverCPU: processCPU(t, s.command.Process.Pid), agentCPU: processCPU(t, agent)}
	answer, err := http.Get("http://" + s.profiler + "/debug/vars")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = answer.Body.Close() }()
	var vars struct {
		Memstats struct {
			NumGC        uint32
			PauseTotalNs uint64
		} `json:"memstats"`
		GoRuntime map[string]goRuntimeFigure `json:"go_runtime"`
	}
	if err := json.NewDecoder(answer.Body).Decode(&vars); err != nil {
		t.Fatalf("read the server's memstats: %v", err)
	}
	cost.collections, cost.paused = vars.Memstats.NumGC, time.Duration(vars.Memstats.PauseTotalNs)
	cost.goRuntime = vars.GoRuntime
	cost.server, cost.agent, cost.test = threadsSched(s.command.Process.Pid), threadsSched(agent), threadsSched(os.Getpid())
	if cost.postgres, err = s.postgresSched(t.Context()); err != nil {
		t.Fatalf("read the schedstat of Postgres's backends: %v", err)
	}
	cost.cpus = allowedCPUs()
	return cost
}

func (c windowCost) otherWork() (other, had time.Duration) {
	ours := c.serverCPU + c.agentCPU + c.test.cpu + c.postgresRan.cpu
	return max(0, c.cpus.busy-ours), c.cpus.busy + c.cpus.idle + c.cpus.stolen
}

func (c windowCost) since(before windowCost) windowCost {
	ran, backends := backendsSince(c.postgres, before.postgres)
	return windowCost{serverCPU: c.serverCPU - before.serverCPU, agentCPU: c.agentCPU - before.agentCPU,
		collections: c.collections - before.collections, paused: c.paused - before.paused,
		server: c.server.minus(before.server), agent: c.agent.minus(before.agent), test: c.test.minus(before.test),
		backends: backends, postgresRan: ran, cpus: c.cpus.minus(before.cpus), goRuntime: runtimeSince(c.goRuntime, before.goRuntime)}
}

func runtimeSince(now, before map[string]goRuntimeFigure) map[string]goRuntimeFigure {
	since := make(map[string]goRuntimeFigure, len(now))
	for name, figure := range now {
		was := before[name]
		if name == "/gc/heap/live:bytes" {
			since[name] = figure
			continue
		}
		delta := goRuntimeFigure{Value: figure.Value - was.Value, Upper: figure.Upper}
		if figure.Counts != nil {
			delta.Counts = make([]uint64, len(figure.Counts))
			for i, n := range figure.Counts {
				if i < len(was.Counts) {
					n -= was.Counts[i]
				}
				delta.Counts[i] = n
			}
		}
		since[name] = delta
	}
	return since
}

func processCPU(t *testing.T, pid int) time.Duration {
	t.Helper()
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
	var user, system int64
	if _, err := fmt.Sscan(fields[11], &user); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Sscan(fields[12], &system); err != nil {
		t.Fatal(err)
	}
	return time.Duration(user+system) * 10 * time.Millisecond
}

func (s *runServer) timeWindow(t *testing.T, path string) speedWindow {
	t.Helper()
	ctx := testwait.Context(t)
	var window speedWindow
	stop := make(chan struct{})
	var beside sync.WaitGroup
	var livezErr, workingErr error
	beside.Go(func() {
		client := &http.Client{Transport: &http.Transport{}}
		defer client.CloseIdleConnections()
		ticker := time.NewTicker(speedLivez)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
			}
			began := time.Now()
			request, err := http.NewRequestWithContext(ctx, http.MethodGet, s.base+"/livez", nil)
			if err != nil {
				livezErr = err
				return
			}
			answer, err := client.Do(request)
			if err != nil {
				livezErr = err
				return
			}
			_, _ = io.Copy(io.Discard, answer.Body)
			_ = answer.Body.Close()
			if answer.StatusCode/100 != 2 {
				livezErr = fmt.Errorf("GET /livez: %d", answer.StatusCode)
				return
			}
			window.livez = append(window.livez, time.Since(began))
		}
	})
	beside.Go(func() {
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
			}
			var working int
			if err := s.memory.database.Pool.QueryRow(ctx, `select count(*) from going_runs
				where state = 'working' and lease_ends_at > statement_timestamp()`).Scan(&working); err != nil {
				workingErr = err
				return
			}
			window.working = append(window.working, working)
		}
	})
	client := &http.Client{Transport: &http.Transport{}}
	defer client.CloseIdleConnections()
	from := s.output.Len()
	started := time.Now()
	var readErr error
	for readErr == nil && (len(window.reads) < speedReads || time.Since(started) < speedLeast) {
		began := time.Now()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, s.base+path, nil)
		if err != nil {
			readErr = err
			break
		}
		request.Header.Set("X-Dispatch-User", "alice")
		answer, err := client.Do(request)
		if err != nil {
			readErr = err
			break
		}
		_, _ = io.Copy(io.Discard, answer.Body)
		_ = answer.Body.Close()
		if answer.StatusCode != http.StatusOK {
			readErr = fmt.Errorf("GET %s: %d", path, answer.StatusCode)
			break
		}
		window.reads = append(window.reads, time.Since(began))
	}
	close(stop)
	beside.Wait()
	window.served = servedLines(s.output.String()[from:])
	for _, err := range []error{readErr, livezErr, workingErr} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(window.livez) == 0 {
		t.Fatal("the window asked /livez no time")
	}
	return window
}

type sampled struct {
	activity       activityCounts
	postgres, test probeRuns
}

func (s sampled) lines() []string {
	return append(s.activity.lines(), "a statement of fixed work in Postgres: "+s.postgres.String(), "fixed work on a thread of this test: "+s.test.String())
}

func (s *runServer) sampledWindow(t *testing.T, path string, fixed map[string]bool) (speedWindow, sampled) {
	t.Helper()
	stop := make(chan struct{})
	var sampling sync.WaitGroup
	var seen sampled
	var sampleErr, probeErr error
	sampling.Go(func() { seen.activity, sampleErr = s.sampleActivity(testwait.Context(t), fixed, stop) })
	sampling.Go(func() { seen.postgres, probeErr = s.probePostgres(testwait.Context(t), stop) })
	sampling.Go(func() { seen.test = probeGo(stop) })
	window := s.timeWindow(t, path)
	close(stop)
	sampling.Wait()
	if sampleErr != nil {
		t.Fatalf("sample pg_stat_activity: %v", sampleErr)
	}
	if probeErr != nil {
		t.Fatalf("run the fixed statement beside the window: %v", probeErr)
	}
	return window, seen
}

// TestRunsLeaveTheServerItsSpeed: the planner's runs cannot take the server's speed (check c29,
// in its form of version 85). With every run place of the server in use - 4 Deep runs of 4
// people working at once, kept full by more runs queued - the p99 of one fixed server read, an
// issue, stays below twice its p99 with no run working and nothing owed by the database (settle),
// and /livez answers each time in less than 1 s. The stand-in models take the times the real models
// took (speedDecision, speedFirstStep, speedFirstWord), so the runs read as often as production's
// runs read; the ratio with stand-ins that answer at once is logged beside it, and asserts nothing.
// The server collects at Go's default GOGC, as production's does (speedGCPercent). Each window
// times the read at least 500 times and for at least 3 s (timeWindow). The server holds as many
// issues as production's largest project lists (5,000 of the 6,000 here), and each run reads them,
// a search, the roster, and a spec of 1 MB with its newest comments. The test fails where fewer
// than 90% of the loaded window's samples saw every place working, as that window measured less
// than the check names. Twin windows beside the timed ones sample pg_stat_activity (sampledWindow),
// so the sampling does not weigh on the windows the test times. A run on a machine that other work
// holds busy measures nothing: where work of no process of the test's own takes more than
// speedOtherWorkShare of its CPUs' time in the idle or the loaded window, the test fails and says
// so, and asserts nothing of the read. Where speedExplainEnv is set, Postgres explains the server's
// slow statements, and the test logs their plans for each window.
func TestRunsLeaveTheServerItsSpeed(t *testing.T) { //nolint:paralleltest // it times one server's reads, so it runs with no other test beside it
	control := os.Getenv(speedControlEnv) == "1"
	delayFile := filepath.Join(t.TempDir(), "fixed-read-delay")
	s := prepareRunServer(t, runSeed{issues: 6000, targets: runBoundsPlaces, spec: 1_000_000, comments: 1000, roster: 15})
	fixed := "/api/v2/issues/" + s.memory.issue
	env := []string{"GOGC=" + strconv.Itoa(speedGCPercent)}
	if control {
		env = append(env, runBoundsDelayPathEnv+"="+fixed, runBoundsDelayFileEnv+"="+delayFile)
	}
	var explains explainLog
	explaining := os.Getenv(speedExplainEnv) == "1"
	if explaining {
		var err error
		if explains, err = s.explainSlowStatements(t); err != nil {
			t.Fatalf("explain the server's slow statements: %v", err)
		}
	}
	s.writerDelay = speedFirstWord
	s.launch(t, env...)
	s.model.set(speedDecision, 0)
	s.model.setFirst(speedFirstStep)
	if err := s.round(t, nil); err != nil {
		t.Fatalf("the round before the windows: %v\n%s", err, s.outputTail())
	}
	s.settle(t)
	ctx := testwait.Context(t)
	t.Logf("c29: %s", s.postgresPlaces(ctx))
	before := s.costNow(t)
	idleFrom := explains.size()
	idle := s.timeWindow(t, fixed)
	idleTo := explains.size()
	idleCost := s.costNow(t).since(before)
	t.Logf("c29 idle: %s", idle)
	t.Logf("c29 idle: %s", idleCost)
	t.Logf("c29 idle: %s", idleCost.runtimeWords())
	t.Logf("c29 idle: %s", idle.servedSplit(fixed))
	_, idleSampled := s.sampledWindow(t, fixed, nil)
	fixedStatements := idleSampled.activity.clientStatements()
	for _, line := range idleSampled.lines() {
		t.Logf("c29 idle, sampled: %s", line)
	}
	if control {
		delay := max(time.Millisecond, 3*p99(idle.reads))
		if err := os.WriteFile(delayFile, []byte(delay.String()), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Logf("c29 negative control: the server delays %s by %v from now on", fixed, delay)
	}

	stop, fed := make(chan struct{}), make(chan struct{})
	var feeding sync.WaitGroup
	var planned int
	var feedErr error
	feeding.Go(func() {
		defer close(fed)
		planned, feedErr = s.feed(ctx, 3, 0, stop)
	})
	allWorking := func() {
		testwait.Until(t, "every run place to work", func() (int, bool) {
			select {
			case <-fed:
				t.Fatalf("the runs stopped before every run place worked, %d planned: %v\n%s", planned, feedErr, s.outputTail())
			default:
			}
			states, err := s.states(ctx)
			if err != nil {
				t.Fatal(err)
			}
			return states.total("working"), states.total("working") >= runBoundsPlaces
		})
	}
	allWorking()
	calls, written := s.model.calls.Load(), len(s.words.Requests())
	before = s.costNow(t)
	loadedFrom := explains.size()
	loaded := s.timeWindow(t, fixed)
	loadedTo := explains.size()
	loadedCost := s.costNow(t).since(before)
	calls, written = s.model.calls.Load()-calls, len(s.words.Requests())-written
	_, loadedSampled := s.sampledWindow(t, fixed, fixedStatements)
	switched := time.Now()
	s.model.set(0, 0)
	s.model.setFirst(0)
	s.writerInstant.Store(true)
	allWorking()
	before = s.costNow(t)
	instant := s.timeWindow(t, fixed)
	instantCost := s.costNow(t).since(before)
	close(stop)
	feeding.Wait()
	if feedErr != nil {
		t.Fatalf("the runs of the loaded window: %v\n%s", feedErr, s.outputTail())
	}
	t.Logf("c29 loaded: %s", loaded)
	t.Logf("c29 loaded: %s", loadedCost)
	t.Logf("c29 loaded: %s", loadedCost.runtimeWords())
	t.Logf("c29 loaded: %s", loaded.servedSplit(fixed))
	t.Logf("c29 loaded: %d decisions and %d writings answered while it was timed, %d runs planned while it was timed or fed; this machine runs %d CPUs, this test %d",
		calls, written, planned, runtime.NumCPU(), runtime.GOMAXPROCS(0))
	for _, line := range loadedSampled.lines() {
		t.Logf("c29 loaded, sampled: %s", line)
	}
	t.Logf("c29 loaded, the stand-in models answering at once: %s", instant)
	t.Logf("c29 loaded, the stand-in models answering at once: %s", instantCost)
	t.Logf("c29 loaded, the stand-in models answering at once: %s", instantCost.runtimeWords())
	t.Logf("c29 loaded, the stand-in models answering at once: %s", instant.servedSplit(fixed))
	if rows, err := s.memory.database.Pool.Query(ctx, `select state, count(*),
		coalesce(percentile_cont(0.5) within group (order by (budget_used->>'working_ms')::float8), -1),
		coalesce(percentile_cont(0.9) within group (order by (budget_used->>'working_ms')::float8), -1),
		coalesce(percentile_cont(0.5) within group (order by (extract(epoch from finished_at - first_step_at) * 1000)::float8), -1),
		coalesce(percentile_cont(0.9) within group (order by (extract(epoch from finished_at - first_step_at) * 1000)::float8), -1),
		coalesce(percentile_cont(0.5) within group (order by (extract(epoch from first_text_at - first_step_at) * 1000)::float8), -1),
		coalesce(percentile_cont(0.5) within group (order by (extract(epoch from first_step_at - created_at) * 1000)::float8), -1)
		from going_runs where first_step_at is not null and coalesce(finished_at, statement_timestamp()) < $1 group by state order by state`, switched); err != nil {
		t.Logf("c29 runs: %v", err)
	} else {
		for rows.Next() {
			var state string
			var n int
			var working50, working90, finish50, finish90, text50, queued50 float64
			if err := rows.Scan(&state, &n, &working50, &working90, &finish50, &finish90, &text50, &queued50); err != nil {
				t.Logf("c29 runs: %v", err)
				break
			}
			t.Logf("c29 runs ended before the stand-ins answered at once, %s: %d; working_ms p50 %.0f p90 %.0f; first step to finish p50 %.0fms p90 %.0fms; first step to first text p50 %.0fms; created to first step p50 %.0fms",
				state, n, working50, working90, finish50, finish90, text50, queued50)
		}
		rows.Close()
	}
	if explaining {
		for _, line := range explains.explainWords(idleFrom, idleTo) {
			t.Logf("c29 idle, explained: %s", line)
		}
		for _, line := range explains.explainWords(loadedFrom, loadedTo) {
			t.Logf("c29 loaded, explained: %s", line)
		}
	}
	for _, window := range []struct {
		name  string
		reads []time.Duration
	}{{"idle", idle.reads}, {"loaded", loaded.reads}, {"instant", instant.reads}} {
		sorted := slices.Sorted(slices.Values(window.reads))
		parts := make([]string, len(sorted))
		for i, read := range sorted {
			parts[i] = strconv.FormatInt(read.Microseconds(), 10)
		}
		t.Logf("c29 %s sorted µs: %s", window.name, strings.Join(parts, " "))
	}
	t.Logf("c29: the loaded p99 is %.2f times the idle p99 (bound: below 2); with the stand-in models answering at once it is %.2f times (no bound)",
		float64(p99(loaded.reads))/float64(p99(idle.reads)), float64(p99(instant.reads))/float64(p99(idle.reads)))
	for _, window := range []struct {
		name string
		cost windowCost
	}{{"idle", idleCost}, {"loaded", loadedCost}} {
		other, had := window.cost.otherWork()
		t.Logf("c29 %s: work of no process of this test took %v of the %v its CPUs had", window.name, other, had)
		if had == 0 || float64(other) > speedOtherWorkShare*float64(had) {
			t.Fatalf("c29 measured nothing on this run: in the %s window, work of no process of this test took %v of the %v its CPUs had, more than %.0f%%, so the machine was busy with other work; run it again",
				window.name, other, had, 100*speedOtherWorkShare)
		}
	}

	if full := loaded.full(); full < speedFullShare {
		t.Errorf("every run place worked in %.0f%% of the loaded window's samples, want at least %.0f%%: the window measured fewer runs than the server's %d places",
			100*full, 100*speedFullShare, runBoundsPlaces)
	}
	if loadedP99, idleP99 := p99(loaded.reads), p99(idle.reads); loadedP99 >= 2*idleP99 {
		t.Errorf("with every run place working the fixed read's p99 is %v, want below twice its idle p99 of %v (%v)", loadedP99, idleP99, 2*idleP99)
	}
	if longest := slices.Max(loaded.livez); longest >= speedLivezBound {
		t.Errorf("with every run place working /livez took %v, want less than %v", longest, speedLivezBound)
	}
}
