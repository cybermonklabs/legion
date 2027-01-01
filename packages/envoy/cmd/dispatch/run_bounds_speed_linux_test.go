//go:build memory && testhooks

package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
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

	"github.com/google/pprof/profile"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The windows of c29.
const (
	// speedReads and speedLeast are the fewest reads of the fixed read a window times, and the
	// least time it takes: enough reads that one slow burst cannot set their p99.
	speedReads = 500
	speedLeast = 3 * time.Second
	// speedLivez is how often a window asks /livez, and speedLivezBound the longest it may take.
	speedLivez      = 100 * time.Millisecond
	speedLivezBound = time.Second
	// speedDecision, speedFirstStep and speedFirstWord are how long the stand-in models take, as
	// the real models took on the command bar's runs (check c34's records): a decision about
	// 0.1 s at p50; a run's first step, its first decision, 483 ms; and the writer's first word
	// 3,199 ms.
	speedDecision  = 100 * time.Millisecond
	speedFirstStep = 483 * time.Millisecond
	speedFirstWord = 3199 * time.Millisecond
	// speedFullShare is the least share of a loaded window's samples in which every run place
	// works: otherwise the window measured fewer runs than the check names.
	speedFullShare = 0.9
	// speedGCPercent is the server's GOGC: Go's default, which production's server runs at, and
	// not the memory harness's 25, which collects four times as often to read the heap tightly.
	speedGCPercent = 100
	// speedOtherWorkShare is the most of its CPUs' time that work of no process of the test's own
	// may take in a timed window: past it, the machine was busy with other work and the window
	// measured that work, not the runs.
	speedOtherWorkShare = 0.1
)

// speedControlEnv, set to 1, runs c29's negative control: the server delays the fixed read by
// three times its idle p99 once the idle window has ended (runBoundsDelayPathEnv), and the
// latency assertion is to fail.
const speedControlEnv = "RUN_BOUNDS_TEST_DELAY_FIXED_READ"

// speedWindow is what one window timed: each fixed read, each /livez, and how many runs worked
// at each 100 ms sample, and the server's own lines of the requests it served in the window.
type speedWindow struct {
	reads, livez []time.Duration
	working      []int
	served       []servedLine
}

// servedLine is the server's line of one request it served: its path, and in whole milliseconds
// its time in the handler, in the database, and waiting for a pooled connection.
type servedLine struct {
	path                            string
	elapsed, database, calls, waits int64
}

// servedLines reads the request lines of output.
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

// servedSplit is where the server spent the time of the slowest 1% of its lines of path: in the
// handler, in the database and waiting for a pooled connection, on average; and how many lines of
// other paths it wrote, with their database time and waits.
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

// windowCost is what the server and its agent spent over one window: their CPU time, and the
// server's collections and their pauses, so a window's latency can be read beside them; and what
// the kernel counted of the threads of the server, the agent, this test and Postgres's backends.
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

// runtimeWords words what the server's Go runtime counted over a window (goRuntimeFigures): how
// long its goroutines waited to run once they could, what its collector took, and what it
// allocated and kept.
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

// costNow reads the CPU time the server and its agent have spent, and the server's collections
// and their pauses so far (its profiler's memstats).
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

// otherWork is the CPU time that this test's CPUs spent over a window on work of no process of
// the test's own (what /proc/stat counts as busy beyond the server, its agent, this test and the
// database's backends), and the time those CPUs had.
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

// runtimeSince is what the runtime counted from before to now: each count's difference, each
// histogram's by bucket, and the live heap as now holds it.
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

// processCPU is the user and system CPU time process pid has spent, from /proc/<pid>/stat.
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

// timeWindow times the fixed read at path as alice, one after another over one connection, at
// least speedReads times and for at least speedLeast, while it asks /livez every speedLivez and
// samples how many runs work every 100 ms.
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

// sampled is what a sampled window saw beside the fixed read: pg_stat_activity's samples, and
// the costs of a fixed statement in Postgres and of fixed work on a thread of this test.
type sampled struct {
	activity       activityCounts
	postgres, test probeRuns
	cpu            []string
}

func (s sampled) lines() []string {
	return append(append(s.activity.lines(), "a statement of fixed work in Postgres: "+s.postgres.String(), "fixed work on a thread of this test: "+s.test.String()), s.cpu...)
}

func (s *runServer) profileCPU(seconds int) ([]string, error) {
	address := fmt.Sprintf("http://%s/debug/pprof/profile?seconds=%d", s.profiler, seconds)
	answer, err := http.Get(address)
	if err != nil {
		return nil, err
	}
	defer func() { _ = answer.Body.Close() }()
	if answer.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(answer.Body)
		return nil, fmt.Errorf("GET %s: %d %.300s", address, answer.StatusCode, body)
	}
	read, err := profile.Parse(answer.Body)
	if err != nil {
		return nil, err
	}
	index := len(read.SampleType) - 1
	flat, cum, site := map[string]int64{}, map[string]int64{}, map[string]int64{}
	var total int64
	for _, sample := range read.Sample {
		value := sample.Value[index]
		total += value
		seen := map[string]bool{}
		nearest := ""
		for i, location := range sample.Location {
			for j, line := range location.Line {
				if line.Function == nil {
					continue
				}
				name := line.Function.Name
				if i == 0 && j == 0 {
					flat[name] += value
				}
				if !seen[name] {
					seen[name] = true
					cum[name] += value
				}
				if nearest == "" && strings.HasPrefix(name, "github.com/sjawhar/envoy/") {
					nearest = name
				}
			}
		}
		if nearest == "" {
			nearest = "(outside this repository)"
		}
		site[nearest] += value
	}
	top := func(label string, values map[string]int64, most int, keep func(string) bool) []string {
		names := slices.SortedFunc(maps.Keys(values), func(a, b string) int { return cmp.Compare(values[b], values[a]) })
		var told []string
		for _, name := range names {
			if len(told) == most {
				break
			}
			if keep(name) {
				told = append(told, fmt.Sprintf("cpu %s: %v %s", label, time.Duration(values[name]).Round(time.Millisecond), name))
			}
		}
		return told
	}
	lines := []string{fmt.Sprintf("cpu profile: %v over %ds, %d samples", time.Duration(total).Round(time.Millisecond), seconds, len(read.Sample))}
	lines = append(lines, top("flat", flat, 40, func(string) bool { return true })...)
	lines = append(lines, top("nearest", site, 50, func(string) bool { return true })...)
	lines = append(lines, top("cum", cum, 120, func(name string) bool { return strings.HasPrefix(name, "github.com/sjawhar/envoy/") })...)
	lines = append(lines, top("cumall", cum, 60, func(name string) bool { return !strings.HasPrefix(name, "github.com/sjawhar/envoy/") })...)
	return lines, nil
}

func (s *runServer) sampledWindow(t *testing.T, path string, fixed map[string]bool) (speedWindow, sampled) {
	t.Helper()
	stop := make(chan struct{})
	var sampling sync.WaitGroup
	var seen sampled
	var sampleErr, probeErr, cpuErr error
	sampling.Go(func() { seen.activity, sampleErr = s.sampleActivity(testwait.Context(t), fixed, stop) })
	sampling.Go(func() { seen.postgres, probeErr = s.probePostgres(testwait.Context(t), stop) })
	sampling.Go(func() { seen.test = probeGo(stop) })
	sampling.Go(func() { seen.cpu, cpuErr = s.profileCPU(3) })
	window := s.timeWindow(t, path)
	close(stop)
	sampling.Wait()
	if sampleErr != nil {
		t.Fatalf("sample pg_stat_activity: %v", sampleErr)
	}
	if probeErr != nil {
		t.Fatalf("run the fixed statement beside the window: %v", probeErr)
	}
	if cpuErr != nil {
		t.Fatalf("profile: %v", cpuErr)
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
	if explaining {
		for _, line := range explains.explainWords(idleFrom, idleTo) {
			t.Logf("c29 idle, explained: %s", line)
		}
		for _, line := range explains.explainWords(loadedFrom, loadedTo) {
			t.Logf("c29 loaded, explained: %s", line)
		}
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
