//go:build memory && testhooks && linux

package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"fmt"
	"maps"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// speedActivityEvery is how often c29 samples pg_stat_activity in the windows it samples.
const speedActivityEvery = 5 * time.Millisecond

// The groups c29 sorts the backends of the server's database into.
const (
	activityFixed    = "the fixed read"
	activityRuns     = "the runs and the server's own work"
	activityParallel = "parallel workers"
	activityTest     = "this test's own reads"
)

// activityQuery reads every backend of the test's database but the one it runs on that is not
// idle.
const activityQuery = `select a.pid, coalesce(a.backend_type, ''), coalesce(a.state, ''), coalesce(a.wait_event_type, ''),
	coalesce(a.wait_event, ''), coalesce(a.query, ''), coalesce(a.leader_pid, 0),
	coalesce(extract(epoch from clock_timestamp() - a.query_start) * 1000, 0), coalesce(a.query_start::text, '')
	from pg_stat_activity a
	where a.datname = current_database() and a.pid <> pg_backend_pid() and a.state is distinct from 'idle'`

// testStatements are the starts of this test's own statements (timeWindow, runServer.states),
// which run beside the server's.
var testStatements = []string{"select count(*) from going_runs", "select author_login, state, count(*) from going_runs"}

// statementSeen is what the samples saw of one statement: how often, in which group, with which
// waits, and the longest it had run at a sample.
type statementSeen struct {
	group   string
	seen    int
	longest time.Duration
	waits   map[string]int
}

// activityCounts is what the samples of one window saw: how many samples, each group's backends
// in each state and wait, each statement, and what the kernel counted of each statement's
// backend from the first sample that saw the statement running to the last.
type activityCounts struct {
	samples    int
	groups     map[string]map[string]int
	statements map[string]*statementSeen
	running    map[string]*statementRun
}

// statementRun is one statement that ran on one backend: its group, and the time and the
// backend's schedstat at the first and at the last sample that saw it.
type statementRun struct {
	group             string
	first, last       time.Time
	firstRan, lastRan sched
	samples           int
}

// sched is what the kernel counted of a set of threads: their time on a CPU, their time
// runnable but waiting for a CPU, and how many times they were put on a CPU
// (/proc/<pid>/schedstat).
type sched struct {
	cpu, waited time.Duration
	turns       int64
}

func (s sched) minus(before sched) sched {
	return sched{cpu: s.cpu - before.cpu, waited: s.waited - before.waited, turns: s.turns - before.turns}
}

func (s sched) plus(other sched) sched {
	return sched{cpu: s.cpu + other.cpu, waited: s.waited + other.waited, turns: s.turns + other.turns}
}

func (s sched) String() string {
	return fmt.Sprintf("%v on a CPU and %v waiting for one over %d turns (%v a turn)", s.cpu.Round(time.Millisecond), s.waited.Round(time.Millisecond),
		s.turns, (s.waited / time.Duration(max(1, s.turns))).Round(time.Microsecond))
}

func schedstat(path string) (sched, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return sched{}, false
	}
	var cpu, waited, turns int64
	if _, err := fmt.Sscan(string(raw), &cpu, &waited, &turns); err != nil {
		return sched{}, false
	}
	return sched{cpu: time.Duration(cpu), waited: time.Duration(waited), turns: turns}, true
}

// threadsSched is the schedstat of every thread process pid runs now, summed.
func threadsSched(pid int) sched {
	tasks, _ := os.ReadDir(fmt.Sprintf("/proc/%d/task", pid))
	var sum sched
	for _, task := range tasks {
		if one, ok := schedstat(fmt.Sprintf("/proc/%d/task/%s/schedstat", pid, task.Name())); ok {
			sum = sum.plus(one)
		}
	}
	return sum
}

// postgresSched is the schedstat of each backend of the test's database.
func (s *runServer) postgresSched(ctx context.Context) (map[int]sched, error) {
	rows, err := s.memory.database.Pool.Query(ctx, `select pid from pg_stat_activity where datname = current_database()`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	backends := map[int]sched{}
	for rows.Next() {
		var pid int
		if err := rows.Scan(&pid); err != nil {
			return nil, err
		}
		if ran, ok := schedstat(fmt.Sprintf("/proc/%d/schedstat", pid)); ok {
			backends[pid] = ran
		}
	}
	return backends, rows.Err()
}

// backendsSince sums what each backend of now that before holds too ran since before.
func backendsSince(now, before map[int]sched) (sched, int) {
	var sum sched
	n := 0
	for pid, ran := range now {
		if was, ok := before[pid]; ok {
			sum = sum.plus(ran.minus(was))
			n++
		}
	}
	return sum, n
}

// sampleActivity samples pg_stat_activity every speedActivityEvery on a connection of its own
// until stop is closed. A client backend whose statement is one of fixed is the fixed read's.
func (s *runServer) sampleActivity(ctx context.Context, fixed map[string]bool, stop <-chan struct{}) (activityCounts, error) {
	counts := activityCounts{groups: map[string]map[string]int{}, statements: map[string]*statementSeen{}, running: map[string]*statementRun{}}
	conn, err := s.memory.database.Pool.Acquire(ctx)
	if err != nil {
		return counts, err
	}
	defer conn.Release()
	ticker := time.NewTicker(speedActivityEvery)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return counts, nil
		case <-ctx.Done():
			return counts, ctx.Err()
		case <-ticker.C:
		}
		rows, err := conn.Query(ctx, activityQuery)
		if err != nil {
			return counts, err
		}
		counts.samples++
		for rows.Next() {
			var backend, state, waitType, wait, query, started string
			var pid, leader int
			var ranMS float64
			if err := rows.Scan(&pid, &backend, &state, &waitType, &wait, &query, &leader, &ranMS, &started); err != nil {
				rows.Close()
				return counts, err
			}
			query = strings.Join(strings.Fields(query), " ")
			group := activityRuns
			switch {
			case backend == "parallel worker" || leader != 0:
				group = activityParallel
			case backend != "client backend":
				group = backend
			case slices.ContainsFunc(testStatements, func(start string) bool { return strings.HasPrefix(query, start) }):
				group = activityTest
			case fixed[query]:
				group = activityFixed
			}
			label := state
			if waitType != "" {
				label += " " + waitType + ":" + wait
			} else if state == "active" {
				label += " on CPU"
			}
			if counts.groups[group] == nil {
				counts.groups[group] = map[string]int{}
			}
			counts.groups[group][label]++
			seen := counts.statements[query]
			if seen == nil {
				seen = &statementSeen{group: group, waits: map[string]int{}}
				counts.statements[query] = seen
			}
			seen.seen++
			seen.waits[label]++
			seen.longest = max(seen.longest, time.Duration(ranMS*float64(time.Millisecond)))
			if state != "active" || (group != activityFixed && group != activityRuns) {
				continue
			}
			ran, ok := schedstat(fmt.Sprintf("/proc/%d/schedstat", pid))
			if !ok {
				continue
			}
			key := fmt.Sprintf("%d %s", pid, started)
			at := time.Now()
			if run := counts.running[key]; run != nil {
				run.last, run.lastRan = at, ran
				run.samples++
			} else {
				counts.running[key] = &statementRun{group: group, first: at, last: at, firstRan: ran, lastRan: ran, samples: 1}
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return counts, err
		}
	}
}

// clientStatements are the statements the samples saw client backends of the server run.
func (c activityCounts) clientStatements() map[string]bool {
	statements := map[string]bool{}
	for query, seen := range c.statements {
		if seen.group == activityRuns || seen.group == activityFixed {
			statements[query] = true
		}
	}
	return statements
}

// lines words what the samples saw, a line for each group and each statement most seen, so that
// no line of the test's log grows past what its runner keeps of one.
func (c activityCounts) lines() []string {
	lines := []string{fmt.Sprintf("%d samples of pg_stat_activity, every %v", c.samples, speedActivityEvery)}
	for _, group := range slices.Sorted(maps.Keys(c.groups)) {
		labels := c.groups[group]
		total := 0
		for _, n := range labels {
			total += n
		}
		lines = append(lines, fmt.Sprintf("%s: %.2f backends a sample (%s)", group, float64(total)/float64(max(1, c.samples)), shares(labels, total)))
	}
	for _, group := range []string{activityFixed, activityRuns} {
		var apart time.Duration
		var ran sched
		long := 0
		for _, run := range c.running {
			if run.group != group || run.samples < 2 {
				continue
			}
			long++
			apart += run.last.Sub(run.first)
			ran = ran.plus(run.lastRan.minus(run.firstRan))
		}
		lines = append(lines, fmt.Sprintf("%s: %d statements seen running at 2 samples or more, %v between their first and last samples, their backends %s meanwhile",
			group, long, apart.Round(time.Millisecond), ran))
	}
	for _, group := range slices.Sorted(maps.Keys(c.groups)) {
		if group == activityTest {
			continue
		}
		var queries []string
		for query, seen := range c.statements {
			if seen.group == group {
				queries = append(queries, query)
			}
		}
		slices.SortFunc(queries, func(a, b string) int {
			return cmp.Or(cmp.Compare(c.statements[b].seen, c.statements[a].seen), cmp.Compare(a, b))
		})
		for _, query := range queries[:min(len(queries), 4)] {
			seen := c.statements[query]
			lines = append(lines, fmt.Sprintf("%s statement in %d samples, longest seen %v (%s): %.160s", group, seen.seen, seen.longest.Round(100*time.Microsecond), shares(seen.waits, seen.seen), query))
		}
	}
	return lines
}

// shares words each label's share of total, the largest first.
func shares(labels map[string]int, total int) string {
	keys := slices.SortedFunc(maps.Keys(labels), func(a, b string) int { return cmp.Or(cmp.Compare(labels[b], labels[a]), cmp.Compare(a, b)) })
	words := make([]string, 0, len(keys))
	for _, key := range keys {
		words = append(words, fmt.Sprintf("%s %.0f%%", key, 100*float64(labels[key])/float64(max(1, total))))
	}
	return strings.Join(words, ", ")
}

// postgresPlaces is what Postgres may use of this machine, read from a backend of the test's
// database: the CPUs the kernel lets it run on, its cgroup's CPU quota, and the settings that
// bound its parallel plans, its commits and its memory.
func (s *runServer) postgresPlaces(ctx context.Context) string {
	var pid int
	if err := s.memory.database.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		return "UNKNOWN: " + err.Error()
	}
	var words []string
	if status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid)); err != nil {
		words = append(words, "its CPUs UNKNOWN: "+err.Error())
	} else {
		for line := range strings.Lines(string(status)) {
			if value, ok := strings.CutPrefix(line, "Cpus_allowed_list:"); ok {
				words = append(words, "CPUs "+strings.TrimSpace(value))
			}
		}
	}
	if cgroup, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid)); err != nil {
		words = append(words, "its cgroup UNKNOWN: "+err.Error())
	} else {
		path := strings.TrimSpace(string(cgroup))
		if _, after, ok := strings.Cut(path, "::"); ok {
			path = after
		}
		quota, err := os.ReadFile("/sys/fs/cgroup" + path + "/cpu.max")
		if err != nil {
			words = append(words, "cgroup "+path+", its CPU quota UNKNOWN: "+err.Error())
		} else {
			words = append(words, "cgroup "+path+" cpu.max "+strings.TrimSpace(string(quota)))
		}
	}
	if quota, err := os.ReadFile("/sys/fs/cgroup/cpu.max"); err == nil {
		words = append(words, "this test's cgroup cpu.max "+strings.TrimSpace(string(quota)))
	}
	rows, err := s.memory.database.Pool.Query(ctx, `select name, setting from pg_settings where name in
		('max_parallel_workers_per_gather', 'max_parallel_workers', 'max_worker_processes', 'parallel_setup_cost',
		'min_parallel_table_scan_size', 'shared_buffers', 'work_mem', 'synchronous_commit', 'fsync', 'jit', 'max_connections')
		order by name`)
	if err != nil {
		return strings.Join(append(words, "settings UNKNOWN: "+err.Error()), "; ")
	}
	defer rows.Close()
	for rows.Next() {
		var name, setting string
		if err := rows.Scan(&name, &setting); err != nil {
			return strings.Join(append(words, "settings UNKNOWN: "+err.Error()), "; ")
		}
		words = append(words, name+"="+setting)
	}
	return fmt.Sprintf("Postgres backend %d: %s", pid, strings.Join(words, "; "))
}

// cpuTimes is what the kernel counted of this test's CPUs (/proc/stat): their time running
// anything, their idle time, and the time their hypervisor gave to others.
type cpuTimes struct {
	cpus               int
	busy, idle, stolen time.Duration
}

func (c cpuTimes) minus(before cpuTimes) cpuTimes {
	return cpuTimes{cpus: c.cpus, busy: c.busy - before.busy, idle: c.idle - before.idle, stolen: c.stolen - before.stolen}
}

func (c cpuTimes) String() string {
	return fmt.Sprintf("this test's %d CPUs busy %v, idle %v, stolen %v", c.cpus, c.busy, c.idle, c.stolen)
}

// allowedCPUs is what /proc/stat counts of the CPUs this test may run on, which the server,
// its agent and Postgres's backends share with it; a CPU it cannot read leaves it out.
func allowedCPUs() cpuTimes {
	status, _ := os.ReadFile("/proc/self/status")
	allowed := map[string]bool{}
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
				allowed["cpu"+strconv.Itoa(cpu)] = true
			}
		}
	}
	stat, _ := os.ReadFile("/proc/stat")
	var times cpuTimes
	for line := range strings.Lines(string(stat)) {
		fields := strings.Fields(line)
		if len(fields) < 9 || !allowed[fields[0]] {
			continue
		}
		var ticks [8]int64
		for i := range ticks {
			ticks[i], _ = strconv.ParseInt(fields[i+1], 10, 64)
		}
		const tick = 10 * time.Millisecond
		times.cpus++
		times.busy += time.Duration(ticks[0]+ticks[1]+ticks[2]+ticks[5]+ticks[6]) * tick
		times.idle += time.Duration(ticks[3]+ticks[4]) * tick
		times.stolen += time.Duration(ticks[7]) * tick
	}
	return times
}

// probeRuns is what one fixed piece of work cost each time c29 ran it beside a window: the time
// it took, and its thread's time on a CPU and waiting for one.
type probeRuns struct {
	took, ran, waited []time.Duration
}

func (p *probeRuns) add(took time.Duration, cost sched) {
	p.took, p.ran, p.waited = append(p.took, took), append(p.ran, cost.cpu), append(p.waited, cost.waited)
}

func (p probeRuns) String() string {
	if len(p.took) == 0 {
		return "UNKNOWN: it ran no time"
	}
	at := func(of []time.Duration, share float64) time.Duration {
		sorted := slices.Sorted(slices.Values(of))
		return sorted[min(len(sorted)-1, int(share*float64(len(sorted))))].Round(time.Microsecond)
	}
	return fmt.Sprintf("%d runs: took p50 %v, p99 %v; on a CPU p50 %v, p99 %v; waiting for one p50 %v, p99 %v", len(p.took),
		at(p.took, 0.5), at(p.took, 0.99), at(p.ran, 0.5), at(p.ran, 0.99), at(p.waited, 0.5), at(p.waited, 0.99))
}

// speedProbeEvery is how often c29 runs each fixed piece of work beside a sampled window.
const speedProbeEvery = 20 * time.Millisecond

// probePostgres runs one statement of fixed work on a connection of its own every
// speedProbeEvery until stop is closed, with its backend's schedstat before and after each.
func (s *runServer) probePostgres(ctx context.Context, stop <-chan struct{}) (probeRuns, error) {
	var runs probeRuns
	conn, err := s.memory.database.Pool.Acquire(ctx)
	if err != nil {
		return runs, err
	}
	defer conn.Release()
	var pid int
	if err := conn.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		return runs, err
	}
	path := fmt.Sprintf("/proc/%d/schedstat", pid)
	ticker := time.NewTicker(speedProbeEvery)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return runs, nil
		case <-ctx.Done():
			return runs, ctx.Err()
		case <-ticker.C:
		}
		before, _ := schedstat(path)
		began := time.Now()
		if _, err := conn.Exec(ctx, `select count(*) from generate_series(1, 20000)`); err != nil {
			return runs, err
		}
		took := time.Since(began)
		after, _ := schedstat(path)
		runs.add(took, after.minus(before))
	}
}

// probeGo hashes 256 KiB on one thread of this test every speedProbeEvery until stop is closed,
// with the thread's schedstat before and after each.
func probeGo(stop <-chan struct{}) probeRuns {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var runs probeRuns
	path := fmt.Sprintf("/proc/self/task/%d/schedstat", syscall.Gettid())
	block := make([]byte, 64<<10)
	ticker := time.NewTicker(speedProbeEvery)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return runs
		case <-ticker.C:
		}
		before, _ := schedstat(path)
		ran := threadCPU()
		began := time.Now()
		for range 4 {
			sum := sha256.Sum256(block)
			block[0] = sum[0]
		}
		took := time.Since(began)
		after, _ := schedstat(path)
		cost := after.minus(before)
		cost.cpu = threadCPU() - ran
		runs.add(took, cost)
	}
}

// rusageThread is Linux's RUSAGE_THREAD: getrusage of the calling thread alone.
const rusageThread = 1

// threadCPU is the CPU time of the calling thread. Its schedstat counts no time of the turn it
// is in, so it cannot time work on itself.
func threadCPU() time.Duration {
	var usage syscall.Rusage
	if syscall.Getrusage(rusageThread, &usage) != nil {
		return 0
	}
	return time.Duration(usage.Utime.Nano() + usage.Stime.Nano())
}
