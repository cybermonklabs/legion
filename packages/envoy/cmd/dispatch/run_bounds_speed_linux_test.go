//go:build memory && testhooks

package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/google/pprof/profile"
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
	reads, livez      []time.Duration
	working           []int
	served            []servedLine
	probes            []readProbe
	cgBefore, cgAfter map[string]map[string]int64
	waits             *waitSampler
}

type servedLine struct {
	path                            string
	elapsed, database, calls, waits int64
	each                            string
	elapsedNs, startedNs            int64
}

func servedLines(output string) []servedLine {
	var lines []servedLine
	for line := range strings.Lines(output) {
		if !strings.HasPrefix(line, "{") || !strings.Contains(line, `"message":"dispatch: request"`) {
			continue
		}
		var fields struct {
			Path      string `json:"path"`
			Elapsed   int64  `json:"elapsed_ms"`
			Database  int64  `json:"db_ms"`
			Calls     int64  `json:"db_calls"`
			Waits     int64  `json:"db_wait_ms"`
			Each      string `json:"db_each"`
			ElapsedNs int64  `json:"elapsed_ns"`
			StartedNs int64  `json:"started_ns"`
		}
		if json.Unmarshal([]byte(line), &fields) == nil {
			lines = append(lines, servedLine{path: fields.Path, elapsed: fields.Elapsed, database: fields.Database, calls: fields.Calls, waits: fields.Waits, each: fields.Each, elapsedNs: fields.ElapsedNs, startedNs: fields.StartedNs})
		}
	}
	return lines
}

type eachSpan struct {
	label        string
	start, spent int64
}

func spansOf(each string) []eachSpan {
	var spans []eachSpan
	if each == "" {
		return nil
	}
	for part := range strings.SplitSeq(each, "|") {
		at := strings.LastIndexByte(part, '@')
		if at < 0 {
			continue
		}
		plus := strings.IndexByte(part[at:], '+')
		if plus < 0 {
			continue
		}
		start, _ := strconv.ParseInt(part[at+1:at+plus], 10, 64)
		spent, _ := strconv.ParseInt(part[at+plus+1:], 10, 64)
		spans = append(spans, eachSpan{label: part[:at], start: start, spent: spent})
	}
	return spans
}

func unionOf(spans []eachSpan) (union, extent int64) {
	if len(spans) == 0 {
		return 0, 0
	}
	sorted := slices.SortedFunc(slices.Values(spans), func(a, b eachSpan) int { return cmp.Compare(a.start, b.start) })
	from, to := sorted[0].start, sorted[0].start+sorted[0].spent
	first, last := from, to
	for _, span := range sorted[1:] {
		end := span.start + span.spent
		last = max(last, end)
		if span.start > to {
			union += to - from
			from, to = span.start, end
			continue
		}
		to = max(to, end)
	}
	union += to - from
	return union, last - first
}

func quantileOf(values []int64, share float64) int64 {
	if len(values) == 0 {
		return 0
	}
	sorted := slices.Sorted(slices.Values(values))
	return sorted[min(len(sorted)-1, max(0, int(math.Ceil(share*float64(len(sorted))))-1))]
}

func markWindows(output string) [][2]int64 {
	var pauses []int64
	for line := range strings.Lines(output) {
		rest, ok := strings.CutPrefix(line, "diag-gc-pause ")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) != 2 {
			continue
		}
		at, _ := strconv.ParseInt(fields[0], 10, 64)
		n, _ := strconv.ParseInt(fields[1], 10, 64)
		for int64(len(pauses)) < n {
			pauses = append(pauses, at)
		}
	}
	var windows [][2]int64
	for i := 0; i+1 < len(pauses); i += 2 {
		windows = append(windows, [2]int64{pauses[i], pauses[i+1]})
	}
	return windows
}

func (w speedWindow) markLines(path string, marks [][2]int64) []string {
	var fixed []servedLine
	for _, line := range w.served {
		if line.path == path {
			fixed = append(fixed, line)
		}
	}
	if len(fixed) == 0 || len(marks) == 0 {
		return []string{fmt.Sprintf("marks: UNKNOWN, %d reads and %d mark windows", len(fixed), len(marks))}
	}
	from, to := fixed[0].startedNs, fixed[0].startedNs
	for _, line := range fixed {
		from, to = min(from, line.startedNs), max(to, line.startedNs+line.elapsedNs)
	}
	var marked time.Duration
	var inWindow, longest int64
	for _, mark := range marks {
		if mark[1] > from && mark[0] < to {
			inWindow++
			marked += time.Duration(min(mark[1], to) - max(mark[0], from))
			longest = max(longest, mark[1]-mark[0])
		}
	}
	overlaps := func(line servedLine) bool {
		for _, mark := range marks {
			if mark[0] < line.startedNs+line.elapsedNs && mark[1] > line.startedNs {
				return true
			}
		}
		return false
	}
	var over, clear []int64
	for _, line := range fixed {
		if overlaps(line) {
			over = append(over, line.elapsedNs)
		} else {
			clear = append(clear, line.elapsedNs)
		}
	}
	slices.SortFunc(fixed, func(a, b servedLine) int { return cmp.Compare(b.elapsedNs, a.elapsedNs) })
	slowest := fixed[:max(1, len(fixed)/100)]
	slowOver := 0
	for _, line := range slowest {
		if overlaps(line) {
			slowOver++
		}
	}
	us := func(v int64) float64 { return float64(v) / 1000 }
	return []string{fmt.Sprintf("marks: %d GC mark phases in the window, %v of its %v marking (%.1f%%), the longest %.0fµs; %d reads overlap a mark phase (p50 %.0fµs, p99 %.0fµs), %d do not (p50 %.0fµs, p99 %.0fµs); of the %d slowest reads %d overlap one",
		inWindow, marked.Round(time.Millisecond), time.Duration(to-from).Round(time.Millisecond), 100*float64(marked)/float64(max(1, to-from)), us(longest),
		len(over), us(quantileOf(over, 0.5)), us(quantileOf(over, 0.99)), len(clear), us(quantileOf(clear, 0.5)), us(quantileOf(clear, 0.99)), len(slowest), slowOver)}
}

func (w speedWindow) eachLines(path string) []string {
	var fixed []servedLine
	for _, line := range w.served {
		if line.path == path {
			fixed = append(fixed, line)
		}
	}
	if len(fixed) == 0 {
		return []string{"each: no line of the read"}
	}
	slices.SortFunc(fixed, func(a, b servedLine) int { return cmp.Compare(b.elapsedNs, a.elapsedNs) })
	slowest := fixed[:max(1, len(fixed)/100)]
	var order []string
	all, slow := map[string][]int64{}, map[string][]int64{}
	slowSet := map[int]bool{}
	for i := range slowest {
		slowSet[i] = true
	}
	var elapsedAll, unionAll, extentAll []int64
	var elapsedSlow, unionSlow, extentSlow []int64
	for i, line := range fixed {
		spans := plainSpans(line.each)
		union, extent := unionOf(spans)
		elapsedAll, unionAll, extentAll = append(elapsedAll, line.elapsedNs), append(unionAll, union), append(extentAll, extent)
		if slowSet[i] {
			elapsedSlow, unionSlow, extentSlow = append(elapsedSlow, line.elapsedNs), append(unionSlow, union), append(extentSlow, extent)
		}
		for _, span := range spans {
			if _, ok := all[span.label]; !ok {
				order = append(order, span.label)
			}
			all[span.label] = append(all[span.label], span.spent)
			if slowSet[i] {
				slow[span.label] = append(slow[span.label], span.spent)
			}
		}
	}
	mean := func(values []int64) float64 {
		if len(values) == 0 {
			return 0
		}
		var sum int64
		for _, v := range values {
			sum += v
		}
		return float64(sum) / float64(len(values)) / 1000
	}
	us := func(v int64) float64 { return float64(v) / 1000 }
	lines := []string{fmt.Sprintf("each: %d reads, %d slowest; all: elapsed mean %.0fµs p50 %.0fµs p99 %.0fµs, statements' union mean %.0fµs p99 %.0fµs, first send to last end mean %.0fµs; slowest: elapsed mean %.0fµs, union mean %.0fµs, first send to last end mean %.0fµs",
		len(fixed), len(slowest), mean(elapsedAll), us(quantileOf(elapsedAll, 0.5)), us(quantileOf(elapsedAll, 0.99)), mean(unionAll), us(quantileOf(unionAll, 0.99)), mean(extentAll),
		mean(elapsedSlow), mean(unionSlow), mean(extentSlow))}
	for _, label := range order {
		values := all[label]
		lines = append(lines, fmt.Sprintf("each: %.2f a read, p50 %.0fµs p90 %.0fµs p99 %.0fµs max %.0fµs, slowest reads' mean %.0fµs (%d): %s",
			float64(len(values))/float64(len(fixed)), us(quantileOf(values, 0.5)), us(quantileOf(values, 0.9)), us(quantileOf(values, 0.99)), us(slices.Max(values)),
			mean(slow[label]), len(slow[label]), label))
	}
	for i, line := range fixed[:min(6, len(fixed))] {
		spans := plainSpans(line.each)
		slices.SortFunc(spans, func(a, b eachSpan) int { return cmp.Compare(a.start, b.start) })
		var parts []string
		for _, span := range spans {
			label := span.label
			if len(label) > 40 {
				label = label[:40]
			}
			parts = append(parts, fmt.Sprintf("+%.0f %.0fµs %s", us(span.start-spans[0].start), us(span.spent), label))
		}
		lines = append(lines, fmt.Sprintf("each, slow read %d: elapsed %.0fµs; %s", i+1, us(line.elapsedNs), strings.Join(parts, "; ")))
	}
	return lines
}

func plainSpans(each string) []eachSpan {
	return slices.DeleteFunc(spansOf(each), func(span eachSpan) bool {
		return strings.HasPrefix(span.label, "sched ") || strings.HasPrefix(span.label, "qs ")
	})
}

func sortedMicros(reads []time.Duration) string {
	sorted := slices.Sorted(slices.Values(reads))
	parts := make([]string, len(sorted))
	for i, read := range sorted {
		parts[i] = strconv.FormatInt(read.Microseconds(), 10)
	}
	return strings.Join(parts, " ")
}

func (s *runServer) statementsStart(t *testing.T) bool {
	t.Helper()
	pool := s.memory.database.Pool
	if _, err := pool.Exec(t.Context(), `create extension if not exists pg_stat_statements`); err != nil {
		t.Logf("c29 statements: UNKNOWN: create extension: %v", err)
		return false
	}
	if _, err := pool.Exec(t.Context(), `select pg_stat_statements_reset()`); err != nil {
		t.Logf("c29 statements: UNKNOWN: reset: %v", err)
		return false
	}
	return true
}

var tableUpkeep map[string]int64

func (s *runServer) upkeepNow(t *testing.T) map[string]int64 {
	t.Helper()
	counts := map[string]int64{}
	rows, err := s.memory.database.Pool.Query(t.Context(), `select relname, autovacuum_count, autoanalyze_count, vacuum_count, analyze_count from pg_stat_user_tables`)
	if err != nil {
		t.Logf("c29 upkeep: %v", err)
		return counts
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var vacuums, analyzes, manualVacuums, manualAnalyzes int64
		if err := rows.Scan(&name, &vacuums, &analyzes, &manualVacuums, &manualAnalyzes); err != nil {
			t.Logf("c29 upkeep: %v", err)
			return counts
		}
		counts[name+" vacuum"], counts[name+" analyze"] = vacuums, analyzes
		counts[name+" manual vacuum"], counts[name+" manual analyze"] = manualVacuums, manualAnalyzes
	}
	return counts
}

func (s *runServer) statementsReset(t *testing.T, on bool) {
	t.Helper()
	if !on {
		return
	}
	tableUpkeep = s.upkeepNow(t)
	if _, err := s.memory.database.Pool.Exec(t.Context(), `select pg_stat_statements_reset()`); err != nil {
		t.Logf("c29 statements: reset: %v", err)
	}
}

func (s *runServer) statementsTop(t *testing.T, on bool, name string, reads int) {
	t.Helper()
	if !on {
		return
	}
	now := s.upkeepNow(t)
	var upkept []string
	for _, key := range slices.Sorted(maps.Keys(now)) {
		if now[key] != tableUpkeep[key] {
			upkept = append(upkept, fmt.Sprintf("%s +%d", key, now[key]-tableUpkeep[key]))
		}
	}
	t.Logf("c29 %s upkeep in the window: %s", name, strings.Join(upkept, ", "))
	rows, err := s.memory.database.Pool.Query(t.Context(), `select calls, total_exec_time, total_plan_time, mean_exec_time, max_exec_time, stddev_exec_time, rows,
		shared_blks_hit + shared_blks_read, max_plan_time, left(regexp_replace(query, '\s+', ' ', 'g'), 220)
		from pg_stat_statements where query not like '%pg_stat_statements%' order by total_exec_time + total_plan_time desc`)
	if err != nil {
		t.Logf("c29 %s statements: %v", name, err)
		return
	}
	defer rows.Close()
	var calls, total, plan float64
	var n int
	for rows.Next() {
		var c, r, blocks int64
		var exec, planned, mean, most, stddev, mostPlan float64
		var query string
		if err := rows.Scan(&c, &exec, &planned, &mean, &most, &stddev, &r, &blocks, &mostPlan, &query); err != nil {
			t.Logf("c29 %s statements: %v", name, err)
			return
		}
		calls, total, plan = calls+float64(c), total+exec, plan+planned
		n++
		line := fmt.Sprintf("%d calls, exec %.1fms (mean %.3fms, max %.3fms, sd %.3fms), plan %.1fms (max %.3fms), %d rows, %d blocks: %s", c, exec, mean, most, stddev, planned, mostPlan, r, blocks, query)
		if n <= 45 {
			t.Logf("c29 %s statements: %s", name, line)
		}
		if float64(c) >= 0.95*float64(reads) && float64(c) <= 1.3*float64(reads) {
			t.Logf("c29 %s statements as often as the read: %s", name, line)
		}
	}
	t.Logf("c29 %s statements: all %d statements: %.0f calls, exec %.1fms, plan %.1fms", name, n, calls, total, plan)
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
	server := s.command.Process.Pid
	if *speedWaits {
		window.waits = &waitSampler{}
		beside.Go(func() { s.sampleWaits(ctx, stop, window.waits) })
	}
	window.cgBefore = cgroupStats(speedDirs)
	started := time.Now()
	var readErr error
	for readErr == nil && (len(window.reads) < speedReads || time.Since(started) < speedLeast) {
		waitsBefore, throttledBefore := threadWaits(server), throttleSum(speedDirs)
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
		ended := time.Now()
		window.reads = append(window.reads, ended.Sub(began))
		probe := readProbe{began: began, ended: ended}
		for tid, waited := range threadWaits(server) {
			was, seen := waitsBefore[tid]
			if !seen {
				continue
			}
			grew := waited - was
			probe.serverWait += grew
			probe.serverWaitMax = max(probe.serverWaitMax, grew)
		}
		throttledAfter := throttleSum(speedDirs)
		probe.throttled, probe.throttledUsec = throttledAfter[0]-throttledBefore[0], throttledAfter[1]-throttledBefore[1]
		window.probes = append(window.probes, probe)
	}
	window.cgAfter = cgroupStats(speedDirs)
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
	cpu, allocs    []string
}

func (s sampled) lines() []string {
	return append(append(append(s.activity.lines(), "a statement of fixed work in Postgres: "+s.postgres.String(), "fixed work on a thread of this test: "+s.test.String()), s.cpu...), s.allocs...)
}

func (s *runServer) profileOf(kind, sampleType string, seconds int, unit time.Duration) ([]string, error) {
	address := fmt.Sprintf("http://%s/debug/pprof/%s?seconds=%d", s.profiler, kind, seconds)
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
	for i, one := range read.SampleType {
		if one.Type == sampleType {
			index = i
		}
	}
	show := func(v int64) string {
		if unit == 0 {
			return fmt.Sprintf("%.1fMiB", float64(v)/(1<<20))
		}
		return time.Duration(v).Round(time.Millisecond).String()
	}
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
				told = append(told, fmt.Sprintf("%s %s: %s %s", kind, label, show(values[name]), name))
			}
		}
		return told
	}
	lines := []string{fmt.Sprintf("%s profile: %s over %ds, %d samples", kind, show(total), seconds, len(read.Sample))}
	lines = append(lines, top("flat", flat, 30, func(string) bool { return true })...)
	lines = append(lines, top("nearest", site, 40, func(string) bool { return true })...)
	lines = append(lines, top("cum", cum, 100, func(name string) bool { return strings.HasPrefix(name, "github.com/sjawhar/envoy/") })...)
	lines = append(lines, top("cumall", cum, 40, func(name string) bool { return !strings.HasPrefix(name, "github.com/sjawhar/envoy/") })...)
	return lines, nil
}

func (s *runServer) sampledWindow(t *testing.T, path string, fixed map[string]bool) (speedWindow, sampled) {
	t.Helper()
	stop := make(chan struct{})
	var sampling sync.WaitGroup
	var seen sampled
	var sampleErr, probeErr, cpuErr, allocsErr error
	sampling.Go(func() { seen.activity, sampleErr = s.sampleActivity(testwait.Context(t), fixed, stop) })
	sampling.Go(func() { seen.postgres, probeErr = s.probePostgres(testwait.Context(t), stop) })
	sampling.Go(func() { seen.test = probeGo(stop) })
	sampling.Go(func() { seen.cpu, cpuErr = s.profileOf("profile", "cpu", 3, time.Nanosecond) })
	sampling.Go(func() { seen.allocs, allocsErr = s.profileOf("allocs", "alloc_space", 3, 0) })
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
		t.Logf("c29 cpu profile: %v", cpuErr)
	}
	if allocsErr != nil {
		t.Logf("c29 allocs profile: %v", allocsErr)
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
	if *speedPin > 0 {
		s.launchPinned(t, *speedPin, env...)
	} else {
		s.launch(t, env...)
	}
	s.model.set(speedDecision, 0)
	s.model.setFirst(speedFirstStep)
	if err := s.round(t, nil); err != nil {
		t.Fatalf("the round before the windows: %v\n%s", err, s.outputTail())
	}
	s.settle(t)
	ctx := testwait.Context(t)
	t.Logf("c29: %s", s.postgresPlaces(ctx))
	for _, line := range s.cgroupLines(ctx) {
		t.Logf("c29 diag-f %s", line)
	}
	procs := "UNKNOWN, the server printed no diag-procs line"
	for line := range strings.Lines(s.output.String()) {
		if rest, ok := strings.CutPrefix(line, "diag-procs "); ok {
			procs = strings.TrimSpace(rest)
		}
	}
	t.Logf("c29 diag-f the server's GOMAXPROCS and NumCPU: %s", procs)
	stats := s.statementsStart(t)
	s.statementsReset(t, stats)
	before := s.costNow(t)
	idleFrom := explains.size()
	idle := s.timeWindow(t, fixed)
	idleTo := explains.size()
	idleCost := s.costNow(t).since(before)
	s.statementsTop(t, stats, "idle", len(idle.reads))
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
	s.statementsReset(t, stats)
	before = s.costNow(t)
	loadedFrom := explains.size()
	loaded := s.timeWindow(t, fixed)
	loadedTo := explains.size()
	loadedCost := s.costNow(t).since(before)
	s.statementsTop(t, stats, "loaded", len(loaded.reads))
	calls, written = s.model.calls.Load()-calls, len(s.words.Requests())-written
	_, loadedSampled := s.sampledWindow(t, fixed, fixedStatements)
	s.model.set(0, 0)
	s.model.setFirst(0)
	s.writerInstant.Store(true)
	allWorking()
	s.statementsReset(t, stats)
	before = s.costNow(t)
	instant := s.timeWindow(t, fixed)
	instantCost := s.costNow(t).since(before)
	s.statementsTop(t, stats, "instant", len(instant.reads))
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
	for _, window := range []struct {
		name   string
		window speedWindow
	}{{"idle", idle}, {"loaded", loaded}, {"instant", instant}} {
		for _, line := range append(window.window.markLines(fixed, markWindows(s.output.String())), window.window.eachLines(fixed)...) {
			t.Logf("c29 %s %s", window.name, line)
		}
		t.Logf("c29 %s sorted µs: %s", window.name, sortedMicros(window.window.reads))
	}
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
	output := s.output.String()
	marks, goWaits := markWindows(output), schedWaits(output)
	t.Logf("c29 diag-f: %d GC mark windows and %d Go scheduler wait lines in the server's output", len(marks), len(goWaits))
	for _, window := range []struct {
		name   string
		window speedWindow
	}{{"idle", idle}, {"loaded", loaded}, {"instant", instant}} {
		for _, line := range window.window.cgroupWindowLines() {
			t.Logf("c29 diag-f %s: %s", window.name, line)
		}
		splits := window.window.splits(fixed, marks, goWaits)
		window.window.waits.attribute(splits)
		t.Logf("c29 diag-f %s: %s", window.name, splitQuantiles(splits))
		for _, line := range slices.Concat(coldTable(splits), window.window.waits.noteLines(), window.window.waits.classLines("every read", splits), window.window.waits.classLines("the 15 slowest reads", slowestSplits(splits, 15))) {
			t.Logf("c29 diag-g %s: %s", window.name, line)
		}
		for i, split := range slowestSplits(splits, 15) {
			t.Logf("c29 diag-f %s, slow read %d: %s", window.name, i+1, split)
			for _, line := range split.spanLines(window.window.waits) {
				t.Logf("c29 diag-g %s, slow read %d: %s", window.name, i+1, line)
			}
		}
	}
	t.Logf("c29 diag-f control, throttling: %s", throttleControl())
	loops := 2 * runtime.NumCPU()
	stopLoops := s.spinning(loops)
	spun := s.timeWindow(t, fixed)
	stopLoops()
	output = s.output.String()
	spunSplits := spun.splits(fixed, markWindows(output), schedWaits(output))
	t.Logf("c29 diag-f control, %d busy loops beside the reads: %s", loops, splitQuantiles(spunSplits))
	for _, line := range spun.cgroupWindowLines() {
		t.Logf("c29 diag-f control, %d busy loops: %s", loops, line)
	}
	for i, split := range slowestSplits(spunSplits, 5) {
		t.Logf("c29 diag-f control, %d busy loops, slow read %d: %s", loops, i+1, split)
	}
	locked, lockErr := s.lockedReads(t, fixed, 20, 10*time.Millisecond)
	for i, line := range locked {
		t.Logf("c29 diag-f control, a read while issue_external_links is locked for 10ms, %d: %s", i+1, line)
	}
	if lockErr != nil {
		t.Logf("c29 diag-f control, locked reads: UNKNOWN after %d reads: %v", len(locked), lockErr)
	}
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

type readProbe struct {
	began, ended              time.Time
	serverWait, serverWaitMax time.Duration
	throttled, throttledUsec  int64
}

var speedDirs []string

func cgroupDirOf(pid int) string {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	if err != nil {
		return ""
	}
	for line := range strings.Lines(string(raw)) {
		if path, ok := strings.CutPrefix(strings.TrimSpace(line), "0::"); ok {
			return filepath.Join("/sys/fs/cgroup", path)
		}
	}
	return ""
}

func cgroupChain(dir string) []string {
	var chain []string
	for dir != "" && strings.HasPrefix(dir, "/sys/fs/cgroup") {
		chain = append(chain, dir)
		if dir == "/sys/fs/cgroup" {
			break
		}
		dir = filepath.Dir(dir)
	}
	return chain
}

func cpuStat(dir string) map[string]int64 {
	raw, err := os.ReadFile(filepath.Join(dir, "cpu.stat"))
	if err != nil {
		return nil
	}
	stat := map[string]int64{}
	for line := range strings.Lines(string(raw)) {
		fields := strings.Fields(line)
		if len(fields) == 2 {
			stat[fields[0]], _ = strconv.ParseInt(fields[1], 10, 64)
		}
	}
	return stat
}

func cgroupStats(dirs []string) map[string]map[string]int64 {
	stats := map[string]map[string]int64{}
	for _, dir := range dirs {
		stats[dir] = cpuStat(dir)
	}
	return stats
}

func throttleSum(dirs []string) [2]int64 {
	var sum [2]int64
	for _, dir := range dirs {
		stat := cpuStat(dir)
		sum[0] += stat["nr_throttled"]
		sum[1] += stat["throttled_usec"]
	}
	return sum
}

func threadWaits(pid int) map[string]time.Duration {
	tasks, _ := os.ReadDir(fmt.Sprintf("/proc/%d/task", pid))
	waits := make(map[string]time.Duration, len(tasks))
	for _, task := range tasks {
		if one, ok := schedstat(fmt.Sprintf("/proc/%d/task/%s/schedstat", pid, task.Name())); ok {
			waits[task.Name()] = one.waited
		}
	}
	return waits
}

func fileWords(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "UNKNOWN (" + err.Error() + ")"
	}
	return strings.TrimSpace(string(raw))
}

func cpusIn(list string) int {
	n := 0
	for part := range strings.SplitSeq(strings.TrimSpace(list), ",") {
		from, to, ranged := strings.Cut(part, "-")
		if !ranged {
			to = from
		}
		first, errFirst := strconv.Atoi(from)
		last, errLast := strconv.Atoi(to)
		if errFirst == nil && errLast == nil {
			n += last - first + 1
		}
	}
	return n
}

func (s *runServer) cgroupLines(ctx context.Context) []string {
	var pg int
	_ = s.memory.database.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pg)
	seen := map[string]bool{}
	speedDirs = nil
	var lines []string
	for _, who := range []struct {
		name string
		pid  int
	}{{"this test", os.Getpid()}, {"the server", s.command.Process.Pid}, {"a Postgres backend", pg}} {
		dir := cgroupDirOf(who.pid)
		lines = append(lines, fmt.Sprintf("cgroups: %s (pid %d) is in %s", who.name, who.pid, cmp.Or(dir, "UNKNOWN")))
		for _, each := range cgroupChain(dir) {
			if seen[each] {
				continue
			}
			seen[each] = true
			speedDirs = append(speedDirs, each)
			cpus := fileWords(filepath.Join(each, "cpuset.cpus.effective"))
			lines = append(lines, fmt.Sprintf("cgroups: %s: cpu.max %s, cpuset.cpus.effective %s (%d CPUs), cpu.weight %s, cpu.stat %v",
				each, fileWords(filepath.Join(each, "cpu.max")), cpus, cpusIn(cpus), fileWords(filepath.Join(each, "cpu.weight")), cpuStat(each)))
		}
	}
	if len(speedDirs) == 0 {
		lines = append(lines, "cgroups: UNKNOWN, no cgroup directory could be read")
	}
	return lines
}

func (w speedWindow) cgroupWindowLines() []string {
	var lines []string
	for _, dir := range speedDirs {
		before, after := w.cgBefore[dir], w.cgAfter[dir]
		if before == nil || after == nil {
			lines = append(lines, fmt.Sprintf("cgroup %s: UNKNOWN, cpu.stat unreadable", dir))
			continue
		}
		lines = append(lines, fmt.Sprintf("cgroup %s: usage %v, periods %d, throttled %d times for %v",
			dir, time.Duration(after["usage_usec"]-before["usage_usec"])*time.Microsecond, after["nr_periods"]-before["nr_periods"],
			after["nr_throttled"]-before["nr_throttled"], time.Duration(after["throttled_usec"]-before["throttled_usec"])*time.Microsecond))
	}
	if len(lines) == 0 {
		lines = append(lines, "cgroup: UNKNOWN, no directory was measured")
	}
	return lines
}

type schedWait struct{ at, lower, n int64 }

func schedWaits(output string) []schedWait {
	var waits []schedWait
	for line := range strings.Lines(output) {
		rest, ok := strings.CutPrefix(line, "diag-sched-wait ")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) != 3 {
			continue
		}
		var wait schedWait
		wait.at, _ = strconv.ParseInt(fields[0], 10, 64)
		wait.lower, _ = strconv.ParseInt(fields[1], 10, 64)
		wait.n, _ = strconv.ParseInt(fields[2], 10, 64)
		waits = append(waits, wait)
	}
	return waits
}

type readSplit struct {
	client, server, before, pool, pg, after, between time.Duration
	backendCPU, backendWait                          time.Duration
	goWaits                                          int64
	goLongest                                        time.Duration
	marked                                           bool
	probe                                            readProbe
	matched                                          bool
	schedSeen                                        int
	seen                                             []spanSeen
	startedNs                                        int64
}

type spanSeen struct {
	label                                             string
	start, spent                                      int64
	pid                                               int32
	cpu, waited                                       time.Duration
	tracerAge                                         time.Duration
	before, queued, uncached, fresh, cached, capacity int64
	statementCPU                                      []time.Duration
	classes                                           map[string]int
	rounds                                            int
	backendAge                                        time.Duration
}

func (w speedWindow) splits(path string, marks [][2]int64, waits []schedWait) []readSplit {
	var fixed []servedLine
	for _, line := range w.served {
		if line.path == path {
			fixed = append(fixed, line)
		}
	}
	splits := make([]readSplit, len(w.probes))
	for i, probe := range w.probes {
		split := readSplit{client: probe.ended.Sub(probe.began), probe: probe}
		from, to := probe.began.UnixNano(), probe.ended.UnixNano()
		for _, line := range fixed {
			if line.startedNs < from-int64(time.Millisecond) || line.startedNs > to {
				continue
			}
			split.matched = true
			split.server = time.Duration(line.elapsedNs)
			split.startedNs = line.startedNs
			spans := spansOf(line.each)
			var statements []eachSpan
			first, last := line.startedNs+line.elapsedNs, line.startedNs
			split.seen = seenSpans(spans)
			for _, span := range spans {
				switch {
				case strings.HasPrefix(span.label, "sched "):
					var pid, ran, waited, turns int64
					if _, err := fmt.Sscan(strings.TrimPrefix(span.label, "sched "), &pid, &ran, &waited, &turns); err == nil && ran+waited > 0 {
						split.backendCPU += time.Duration(ran)
						split.backendWait += time.Duration(waited)
						split.schedSeen++
					}
					continue
				case strings.HasPrefix(span.label, "qs "):
					continue
				case span.label == "acquire":
					split.pool += time.Duration(span.spent)
				case strings.HasPrefix(span.label, "q "):
				default:
					statements = append(statements, span)
				}
				first, last = min(first, span.start), max(last, span.start+span.spent)
			}
			union, _ := unionOf(statements)
			split.pg = time.Duration(union)
			if len(spans) > 0 {
				split.before = time.Duration(first - line.startedNs)
				split.after = time.Duration(line.startedNs + line.elapsedNs - last)
			}
			split.between = split.server - split.before - split.after - split.pg - split.pool
			for _, wait := range waits {
				if wait.at >= line.startedNs && wait.at <= line.startedNs+line.elapsedNs+int64(500*time.Microsecond) {
					split.goWaits += wait.n
					split.goLongest = max(split.goLongest, time.Duration(wait.lower))
				}
			}
			for _, mark := range marks {
				if mark[0] < line.startedNs+line.elapsedNs && mark[1] > line.startedNs {
					split.marked = true
				}
			}
			break
		}
		splits[i] = split
	}
	return splits
}

func (r readSplit) String() string {
	us := func(d time.Duration) string { return strconv.FormatInt(d.Microseconds(), 10) }
	if !r.matched {
		return fmt.Sprintf("client %sµs; UNKNOWN: no access log line of the server matched this read", us(r.client))
	}
	return fmt.Sprintf("client %sµs = server %sµs + outside the server %sµs; server: before the first statement %s, pool %s, in Postgres %s, between statements %s, after the last %s; "+
		"its backends %sµs on a CPU and %sµs on the run queue (%d statements measured); the server's threads %sµs on the run queue (one thread at most %s); goroutines that waited 200µs or more to run: %d (the longest at least %s); in a GC mark phase: %t; cgroup throttled %d times for %dµs",
		us(r.client), us(r.server), us(r.client-r.server), us(r.before), us(r.pool), us(r.pg), us(r.between), us(r.after),
		us(r.backendCPU), us(r.backendWait), r.schedSeen, us(r.probe.serverWait), us(r.probe.serverWaitMax), r.goWaits, us(r.goLongest), r.marked, r.probe.throttled, r.probe.throttledUsec)
}

func splitQuantiles(splits []readSplit) string {
	pick := func(get func(readSplit) time.Duration) string {
		var values []int64
		for _, split := range splits {
			if split.matched {
				values = append(values, int64(get(split)))
			}
		}
		return fmt.Sprintf("p50 %dµs p99 %dµs", quantileOf(values, 0.5)/1000, quantileOf(values, 0.99)/1000)
	}
	matched, throttled, goWaits, scheduled := 0, 0, int64(0), 0
	for _, split := range splits {
		if split.matched {
			matched++
		}
		if split.schedSeen > 0 {
			scheduled++
		}
		if split.probe.throttled > 0 {
			throttled++
		}
		goWaits += split.goWaits
	}
	return fmt.Sprintf("%d reads, %d matched to the server's log, %d with a backend's schedstat: client %s; server %s; before %s; in Postgres %s; between %s; after %s; outside the server %s; backends on the run queue %s; server threads on the run queue %s; %d reads with a cgroup throttle; %d goroutine waits of 200µs or more",
		len(splits), matched, scheduled, pick(func(r readSplit) time.Duration { return r.client }), pick(func(r readSplit) time.Duration { return r.server }),
		pick(func(r readSplit) time.Duration { return r.before }), pick(func(r readSplit) time.Duration { return r.pg }), pick(func(r readSplit) time.Duration { return r.between }),
		pick(func(r readSplit) time.Duration { return r.after }), pick(func(r readSplit) time.Duration { return r.client - r.server }),
		pick(func(r readSplit) time.Duration { return r.backendWait }), pick(func(r readSplit) time.Duration { return r.probe.serverWait }), throttled, goWaits)
}

func slowestSplits(splits []readSplit, n int) []readSplit {
	sorted := slices.SortedFunc(slices.Values(splits), func(a, b readSplit) int { return cmp.Compare(b.client, a.client) })
	return sorted[:min(n, len(sorted))]
}

func throttleControl() string {
	dir := cgroupDirOf(os.Getpid())
	if dir == "" {
		return "UNKNOWN: this test's cgroup is unreadable"
	}
	child := filepath.Join(dir, "diag-spin")
	if err := os.Mkdir(child, 0o755); err != nil && !os.IsExist(err) {
		return "UNKNOWN: cannot make a child cgroup: " + err.Error()
	}
	defer func() { _ = os.Remove(child) }()
	_ = os.WriteFile(filepath.Join(dir, "cgroup.subtree_control"), []byte("+cpu"), 0o644)
	if err := os.WriteFile(filepath.Join(child, "cpu.max"), []byte("10000 100000"), 0o644); err != nil {
		return "UNKNOWN: cannot set cpu.max of the child cgroup: " + err.Error()
	}
	spin := exec.Command("sh", "-c", "while :; do :; done")
	if err := spin.Start(); err != nil {
		return "UNKNOWN: cannot start a busy loop: " + err.Error()
	}
	defer func() { _ = spin.Process.Kill(); _ = spin.Wait() }()
	if err := os.WriteFile(filepath.Join(child, "cgroup.procs"), []byte(strconv.Itoa(spin.Process.Pid)), 0o644); err != nil {
		return "UNKNOWN: cannot move the busy loop into the child cgroup: " + err.Error()
	}
	before := cpuStat(child)
	time.Sleep(time.Second)
	after := cpuStat(child)
	return fmt.Sprintf("a busy loop under cpu.max 10000 100000 for 1s: usage %dµs, periods %d, throttled %d times for %dµs",
		after["usage_usec"]-before["usage_usec"], after["nr_periods"]-before["nr_periods"], after["nr_throttled"]-before["nr_throttled"], after["throttled_usec"]-before["throttled_usec"])
}

func (s *runServer) spinning(n int) func() {
	var spins []*exec.Cmd
	for range n {
		spin := exec.Command("sh", "-c", "while :; do :; done")
		if spin.Start() == nil {
			spins = append(spins, spin)
		}
	}
	return func() {
		for _, spin := range spins {
			_ = spin.Process.Kill()
			_ = spin.Wait()
		}
	}
}

func (s *runServer) lockedReads(t *testing.T, path string, n int, hold time.Duration) ([]string, error) {
	t.Helper()
	ctx := testwait.Context(t)
	client := &http.Client{Transport: &http.Transport{}}
	defer client.CloseIdleConnections()
	var lines []string
	for range n {
		tx, err := s.memory.database.Pool.Begin(ctx)
		if err != nil {
			return lines, err
		}
		if _, err := tx.Exec(ctx, `lock table issue_external_links in access exclusive mode`); err != nil {
			_ = tx.Rollback(ctx)
			return lines, err
		}
		from := s.output.Len()
		began := time.Now()
		done := make(chan error, 1)
		go func() {
			request, err := http.NewRequestWithContext(ctx, http.MethodGet, s.base+path, nil)
			if err != nil {
				done <- err
				return
			}
			request.Header.Set("X-Dispatch-User", "alice")
			answer, err := client.Do(request)
			if err == nil {
				_, _ = io.Copy(io.Discard, answer.Body)
				_ = answer.Body.Close()
			}
			done <- err
		}()
		time.Sleep(hold)
		if err := tx.Commit(ctx); err != nil {
			return lines, err
		}
		if err := <-done; err != nil {
			return lines, err
		}
		ended := time.Now()
		time.Sleep(20 * time.Millisecond)
		window := speedWindow{served: servedLines(s.output.String()[from:]), probes: []readProbe{{began: began, ended: ended}}}
		lines = append(lines, window.splits(path, nil, nil)[0].String())
	}
	return lines, nil
}

var (
	speedPin   = flag.Int("c29.pin", 0, "hold the server and its agent to this many of the test's CPUs, GOMAXPROCS the same, and Postgres to the others")
	speedWaits = flag.Bool("c29.waits", false, "sample the state and wait event of Postgres's backends while the fixed read is timed")
)

const speedWaitsSQL = `select (extract(epoch from clock_timestamp()) * 1000000000)::int8, pid, coalesce((extract(epoch from backend_start) * 1000000000)::int8, 0),
	coalesce(state, ''), coalesce(wait_event_type || ':' || wait_event, ''), backend_type,
	case when backend_type <> 'client backend' or query ~* '^\s*(analyze|vacuum|create|drop|alter|truncate|reindex|cluster|refresh|comment|grant|revoke|lock|discard)'
		then left(regexp_replace(query, '\s+', ' ', 'g'), 80) else '' end
	from pg_stat_activity
	where pid <> pg_backend_pid() and backend_type in ('client backend', 'autovacuum worker') and state is distinct from 'idle'`

type waitSample struct {
	at                      int64
	pid                     int32
	state, wait, kind, note string
}

type waitSampler struct {
	samples []waitSample
	rounds  []int64
	starts  map[int32]int64
	err     error
}

func (s *runServer) sampleWaits(ctx context.Context, stop <-chan struct{}, into *waitSampler) {
	conn, err := s.memory.database.Pool.Acquire(ctx)
	if err != nil {
		into.err = err
		return
	}
	defer conn.Release()
	into.starts = map[int32]int64{}
	for {
		select {
		case <-stop:
			return
		default:
		}
		before := time.Now().UnixNano()
		rows, err := conn.Query(ctx, speedWaitsSQL)
		if err != nil {
			into.err = err
			return
		}
		for rows.Next() {
			var sample waitSample
			var started int64
			if err := rows.Scan(&sample.at, &sample.pid, &started, &sample.state, &sample.wait, &sample.kind, &sample.note); err != nil {
				rows.Close()
				into.err = err
				return
			}
			into.starts[sample.pid] = started
			into.samples = append(into.samples, sample)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			into.err = err
			return
		}
		into.rounds = append(into.rounds, (before+time.Now().UnixNano())/2)
	}
}

func seenSpans(spans []eachSpan) []spanSeen {
	var seen []spanSeen
	for _, span := range spans {
		rest, ok := strings.CutPrefix(span.label, "sched ")
		if !ok {
			continue
		}
		var one spanSeen
		var ran, waited, turns, age int64
		if _, err := fmt.Sscan(rest, &one.pid, &ran, &waited, &turns, &age, &one.before, &one.queued, &one.uncached, &one.fresh, &one.cached, &one.capacity); err != nil {
			continue
		}
		one.start, one.spent, one.cpu, one.waited, one.tracerAge = span.start, span.spent, time.Duration(ran), time.Duration(waited), time.Duration(age)*time.Microsecond
		for _, other := range spans {
			if other.start == span.start && other.spent == span.spent && !strings.HasPrefix(other.label, "sched ") && !strings.HasPrefix(other.label, "qs ") && !strings.HasPrefix(other.label, "q ") {
				one.label = other.label
			}
		}
		type mark struct {
			order      int
			ran, start int64
		}
		var marks []mark
		for _, other := range spans {
			words, ok := strings.CutPrefix(other.label, "qs ")
			if !ok || other.start < span.start || other.start > span.start+span.spent {
				continue
			}
			var order int
			var cpu, wait int64
			if _, err := fmt.Sscan(words, &order, &cpu, &wait); err == nil {
				marks = append(marks, mark{order, cpu, other.start})
			}
		}
		slices.SortFunc(marks, func(a, b mark) int { return cmp.Compare(a.order, b.order) })
		for _, m := range marks {
			one.statementCPU = append(one.statementCPU, time.Duration(m.ran))
		}
		seen = append(seen, one)
	}
	return seen
}

func (w *waitSampler) attribute(splits []readSplit) {
	if w == nil || len(w.rounds) == 0 {
		return
	}
	for i := range splits {
		for j := range splits[i].seen {
			span := &splits[i].seen[j]
			from, to := span.start, span.start+span.spent
			if started := w.starts[span.pid]; started > 0 {
				span.backendAge = time.Duration(from - started)
			}
			low, _ := slices.BinarySearch(w.rounds, from)
			high, _ := slices.BinarySearch(w.rounds, to)
			span.rounds = high - low
			span.classes = map[string]int{}
			first, _ := slices.BinarySearchFunc(w.samples, from, func(sample waitSample, at int64) int { return cmp.Compare(sample.at, at) })
			for _, sample := range w.samples[first:] {
				if sample.at > to {
					break
				}
				if sample.pid == span.pid {
					span.classes[sampleClass(sample)]++
				}
			}
		}
	}
}

func sampleClass(sample waitSample) string {
	switch {
	case sample.state == "active" && sample.wait == "":
		return "on a CPU"
	case sample.wait == "":
		return sample.state
	default:
		return sample.state + " " + sample.wait
	}
}

func (w *waitSampler) noteLines() []string {
	if w == nil {
		return []string{"waits: not sampled"}
	}
	if w.err != nil {
		return []string{"waits: UNKNOWN, the sampler stopped: " + w.err.Error()}
	}
	if len(w.rounds) == 0 {
		return []string{"waits: UNKNOWN, no round was sampled"}
	}
	gaps := make([]int64, 0, len(w.rounds))
	for i := 1; i < len(w.rounds); i++ {
		gaps = append(gaps, w.rounds[i]-w.rounds[i-1])
	}
	lines := []string{fmt.Sprintf("waits: %d rounds, %d rows; the gap between rounds p50 %dµs p99 %dµs", len(w.rounds), len(w.samples), quantileOf(gaps, 0.5)/1000, quantileOf(gaps, 0.99)/1000)}
	type note struct {
		first, last int64
		n           int
	}
	notes := map[string]*note{}
	var order []string
	for _, sample := range w.samples {
		if sample.note == "" {
			continue
		}
		key := sample.kind + ": " + sample.note
		if notes[key] == nil {
			notes[key] = &note{first: sample.at}
			order = append(order, key)
		}
		notes[key].last = sample.at
		notes[key].n++
	}
	for _, key := range order {
		n := notes[key]
		lines = append(lines, fmt.Sprintf("waits, maintenance or DDL seen: %d rounds from +%dms to +%dms: %s", n.n, (n.first-w.rounds[0])/1e6, (n.last-w.rounds[0])/1e6, key))
	}
	if len(order) == 0 {
		lines = append(lines, "waits: no autovacuum worker and no DDL, VACUUM, ANALYZE or LOCK statement was seen")
	}
	return lines
}

func (w *waitSampler) lastNoteBefore(at int64) string {
	if w == nil {
		return ""
	}
	for i := len(w.samples) - 1; i >= 0; i-- {
		if w.samples[i].at < at && w.samples[i].note != "" {
			return fmt.Sprintf("%dms before it: %s: %s", (at-w.samples[i].at)/1e6, w.samples[i].kind, w.samples[i].note)
		}
	}
	return "none seen before it"
}

func (r readSplit) spanLines(waits *waitSampler) []string {
	us := func(d time.Duration) int64 { return d.Microseconds() }
	var lines []string
	for _, span := range r.seen {
		label := span.label
		if len(label) > 48 {
			label = label[:48]
		}
		per := make([]string, len(span.statementCPU))
		for i, cpu := range span.statementCPU {
			per[i] = strconv.FormatInt(us(cpu), 10)
		}
		classes := make([]string, 0, len(span.classes))
		seen := 0
		for _, class := range slices.Sorted(maps.Keys(span.classes)) {
			classes = append(classes, fmt.Sprintf("%s %d", class, span.classes[class]))
			seen += span.classes[class]
		}
		age := "UNKNOWN"
		if span.backendAge > 0 {
			age = span.backendAge.Round(time.Millisecond).String()
		}
		lines = append(lines, fmt.Sprintf("%dµs %s: pid %d, backend started %s before (first seen by the tracer %s before), %d statements before on it; %d of %d texts not in pgx's cache (cache %d of %d), %d new to the backend; backend %dµs on a CPU (by result read: %s) and %dµs queued; samples: %s, not seen %d of %d rounds",
			us(time.Duration(span.spent)), label, span.pid, age, span.tracerAge.Round(time.Millisecond), span.before, span.uncached, span.queued, span.cached, span.capacity, span.fresh,
			us(span.cpu), strings.Join(per, " "), us(span.waited), strings.Join(classes, ", "), span.rounds-seen, span.rounds))
	}
	if waits != nil && r.matched {
		lines = append(lines, "the last maintenance or DDL: "+waits.lastNoteBefore(r.startedNs))
	}
	return lines
}

func coldTable(splits []readSplit) []string {
	var cpus []int64
	for _, split := range splits {
		if split.matched && split.schedSeen > 0 {
			cpus = append(cpus, int64(split.backendCPU))
		}
	}
	if len(cpus) == 0 {
		return []string{"cold: UNKNOWN, no read has a backend's schedstat"}
	}
	threshold := time.Duration(max(int64(3*time.Millisecond), 2*quantileOf(cpus, 0.5)))
	counts := map[string][2]int{}
	kinds := []string{"a text new to its backend", "a text pgx prepared again (not new to the backend)", "every text prepared and seen before"}
	for _, split := range splits {
		if !split.matched || split.schedSeen == 0 {
			continue
		}
		kind := kinds[2]
		for _, span := range split.seen {
			if span.fresh > 0 {
				kind = kinds[0]
				break
			}
			if span.uncached > 0 {
				kind = kinds[1]
			}
		}
		count := counts[kind]
		if split.backendCPU >= threshold {
			count[0]++
		} else {
			count[1]++
		}
		counts[kind] = count
	}
	lines := []string{fmt.Sprintf("cold: a spike is a read whose backends used %v or more of CPU (the larger of 3ms and twice the median %v)", threshold, time.Duration(quantileOf(cpus, 0.5)))}
	for _, kind := range kinds {
		lines = append(lines, fmt.Sprintf("cold: reads with %s: %d spikes, %d others", kind, counts[kind][0], counts[kind][1]))
	}
	return lines
}

func (w *waitSampler) classLines(name string, splits []readSplit) []string {
	if w == nil || len(w.rounds) == 0 {
		return nil
	}
	total := map[string]int{}
	var all, rounds int
	for _, split := range splits {
		for _, span := range split.seen {
			for class, n := range span.classes {
				total[class] += n
				all += n
			}
			rounds += span.rounds
		}
	}
	parts := []string{fmt.Sprintf("%d rounds inside the reads' statements, not seen %d", rounds, rounds-all)}
	for _, class := range slices.Sorted(maps.Keys(total)) {
		parts = append(parts, fmt.Sprintf("%s %d", class, total[class]))
	}
	return []string{"waits of the own backends of " + name + ": " + strings.Join(parts, ", ")}
}

func allowedList() []int {
	status, _ := os.ReadFile("/proc/self/status")
	var cpus []int
	for line := range strings.Lines(string(status)) {
		list, ok := strings.CutPrefix(line, "Cpus_allowed_list:")
		if !ok {
			continue
		}
		for part := range strings.SplitSeq(strings.TrimSpace(list), ",") {
			from, to, ranged := strings.Cut(part, "-")
			if !ranged {
				to = from
			}
			first, errFirst := strconv.Atoi(from)
			last, errLast := strconv.Atoi(to)
			if errFirst != nil || errLast != nil {
				continue
			}
			for cpu := first; cpu <= last; cpu++ {
				cpus = append(cpus, cpu)
			}
		}
	}
	return cpus
}

func setAffinity(tid int, cpus []int) error {
	var mask [32]uint64
	for _, cpu := range cpus {
		mask[cpu/64] |= 1 << (uint(cpu) % 64)
	}
	if _, _, errno := syscall.RawSyscall(syscall.SYS_SCHED_SETAFFINITY, uintptr(tid), uintptr(len(mask)*8), uintptr(unsafe.Pointer(&mask[0]))); errno != 0 {
		return errno
	}
	return nil
}

func pinProcess(pid int, cpus []int) error {
	tasks, err := os.ReadDir(fmt.Sprintf("/proc/%d/task", pid))
	if err != nil {
		return err
	}
	for _, task := range tasks {
		tid, err := strconv.Atoi(task.Name())
		if err != nil {
			continue
		}
		if err := setAffinity(tid, cpus); err != nil {
			return fmt.Errorf("thread %d of %d: %w", tid, pid, err)
		}
	}
	return nil
}

func parentOf(pid int) int {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0
	}
	rest := string(raw)
	if close := strings.LastIndexByte(rest, ')'); close >= 0 {
		rest = rest[close+1:]
	}
	fields := strings.Fields(rest)
	if len(fields) < 2 {
		return 0
	}
	parent, _ := strconv.Atoi(fields[1])
	return parent
}

func childrenOf(parent int) []int {
	entries, _ := os.ReadDir("/proc")
	var children []int
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err == nil && parentOf(pid) == parent {
			children = append(children, pid)
		}
	}
	return children
}

func allowedOf(pid int) string {
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return "UNKNOWN (" + err.Error() + ")"
	}
	for line := range strings.Lines(string(status)) {
		if list, ok := strings.CutPrefix(line, "Cpus_allowed_list:"); ok {
			return strings.TrimSpace(list)
		}
	}
	return "UNKNOWN"
}

func (s *runServer) launchPinned(t *testing.T, n int, env ...string) {
	t.Helper()
	allowed := allowedList()
	if n <= 0 || len(allowed) <= n {
		t.Fatalf("c29 pinned: %d CPUs asked for the server, %d allowed to this test", n, len(allowed))
	}
	serverCPUs, otherCPUs := allowed[:n], allowed[n:]
	var backend int
	if err := s.memory.database.Pool.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&backend); err != nil {
		t.Fatalf("c29 pinned: %v", err)
	}
	postmaster := parentOf(backend)
	held := 0
	for _, pid := range append([]int{postmaster}, childrenOf(postmaster)...) {
		if err := pinProcess(pid, otherCPUs); err != nil {
			t.Logf("c29 pinned: Postgres process %d: %v", pid, err)
			continue
		}
		held++
	}
	if err := pinProcess(os.Getpid(), serverCPUs); err != nil {
		t.Fatalf("c29 pinned: hold this test to the server's CPUs while it starts the server: %v", err)
	}
	s.launch(t, append(env, "GOMAXPROCS="+strconv.Itoa(n))...)
	for range 3 {
		if err := pinProcess(os.Getpid(), allowed); err != nil {
			t.Logf("c29 pinned: give this test its CPUs back: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	var fresh int
	if err := s.memory.database.Pool.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&fresh); err != nil {
		t.Logf("c29 pinned: %v", err)
	}
	agent, _ := s.agentPID(t)
	want := allowedOf(s.command.Process.Pid)
	astray := 0
	for _, pid := range []int{s.command.Process.Pid, agent} {
		tasks, _ := os.ReadDir(fmt.Sprintf("/proc/%d/task", pid))
		for _, task := range tasks {
			tid, _ := strconv.Atoi(task.Name())
			if allowedOf(tid) != want {
				astray++
			}
		}
	}
	t.Logf("c29 pinned: the server %d may run on %s (GOMAXPROCS %d), its agent %d on %s, %d threads of the two elsewhere; Postgres's postmaster %d and %d of its processes on %s (a backend %d on %s); this test on %s",
		s.command.Process.Pid, want, n, agent, allowedOf(agent), astray, postmaster, held, allowedOf(postmaster), fresh, allowedOf(fresh), allowedOf(os.Getpid()))
}
