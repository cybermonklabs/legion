package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/testkit/testport"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

func fixtureLocks(t *testing.T) *sampler {
	t.Helper()
	text, err := os.ReadFile("testdata/metrics_advisory_locks.txt")
	if err != nil {
		t.Fatal(err)
	}
	var scrapes []string
	for line := range strings.Lines(string(text)) {
		if strings.HasPrefix(line, "# scrape ") {
			scrapes = append(scrapes, "")
		}
		if len(scrapes) > 0 {
			scrapes[len(scrapes)-1] += line
		}
	}
	if len(scrapes) != 2 {
		t.Fatalf("the fixture holds %d scrapes, want 2", len(scrapes))
	}
	at := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)
	s := &sampler{}
	for i, scrape := range scrapes {
		m, err := parseMetrics(strings.NewReader(scrape), metricsPrefixes...)
		if err != nil {
			t.Fatalf("scrape %d: %v", i+1, err)
		}
		s.keep(sample{At: at.Add(time.Duration(i) * 5 * time.Second), InWindow: true, MetricsInWindow: true, Metrics: m})
	}
	return s
}

// The report reads each lock the window moved, by its row's name, from the increase of the two
// histograms over the in-window scrapes.
// The fixture's creates each took the project's owner lock and the rank lock while a direct
// connection held the rank lock for 2 s: the first create waited about 2 s at the rank lock, the
// second about 2 s at the project's owner lock, which the first held, so each of those p99s is the
// slower take's bucket. The server's own passes took other locks in the same seconds. A lock taken
// only before the first scrape (the boot's migration lock) did not move, so the report leaves it
// out.
func TestTheReportSummarizesLockWaitsAndHoldsByName(t *testing.T) {
	t.Parallel()
	s := fixtureLocks(t)
	if v, kept := counterIncreases(s.all())[`envoy_dispatch_advisory_lock_wait_seconds_count{lock="migration"}`]; !kept || v != 0 {
		t.Fatal("the fixture's scrapes hold no unmoved migration lock series; the case of a lock that did not move reads nothing")
	}
	for i, sm := range s.all() {
		for key := range sm.Metrics {
			if strings.HasPrefix(key, advisoryLockPrefix) {
				t.Fatalf("sample %d keeps the lock series %s", i+1, key)
			}
		}
	}
	got := summarizeAdvisoryLocks(counterIncreases(s.all()))
	ms := func(v float64) *float64 { return &v }
	want := map[string]advisoryLockTimes{
		"owner-lock/project": {Wait: lockTimer{Count: 2, P50Ms: ms(2), P99Ms: ms(2000)}, Hold: lockTimer{Count: 2, P50Ms: ms(200), P99Ms: ms(2000)}},
		"issue-rank":         {Wait: lockTimer{Count: 2, P50Ms: ms(1), P99Ms: ms(2000)}, Hold: lockTimer{Count: 2, P50Ms: ms(100), P99Ms: ms(200)}},
		"owner-lock/issue":   {Wait: lockTimer{Count: 2, P50Ms: ms(50), P99Ms: ms(50)}, Hold: lockTimer{Count: 2, P50Ms: ms(1), P99Ms: ms(2)}},
		"document-room":      {Wait: lockTimer{Count: 2, P50Ms: ms(1), P99Ms: ms(5)}, Hold: lockTimer{Count: 2, P50Ms: ms(200), P99Ms: ms(2000)}},
		"duty-lease":         {Wait: lockTimer{Count: 3, P50Ms: ms(1), P99Ms: ms(1)}, Hold: lockTimer{Count: 4, P50Ms: ms(20), P99Ms: ms(100)}},
		"search-items":       {Wait: lockTimer{Count: 2, P50Ms: ms(1), P99Ms: ms(1)}, Hold: lockTimer{Count: 2, P50Ms: ms(5), P99Ms: ms(5)}},
	}
	gotJSON, _ := json.Marshal(got)
	wantJSON, _ := json.Marshal(want)
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("advisory_locks = %s\nwant %s", gotJSON, wantJSON)
	}

	md := renderTables([]stepData{{name: "fixture", sum: summary{Config: summaryConfig{Step: "fixture"}, AdvisoryLocks: got}}, {name: "none", sum: summary{Config: summaryConfig{Step: "none"}}}})
	text := section(md, "Advisory locks")
	for _, row := range []string{
		"| fixture | owner-lock/project | 2 | 2 / 2,000 | 2 | 200 / 2,000 |",
		"| fixture | duty-lease | 3 | 1 / 1 | 4 | 20 / 100 |",
		"| none | - | - | - | - | - |",
	} {
		if !strings.Contains(text, row+"\n") {
			t.Errorf("the Advisory locks table lacks %q:\n%s", row, text)
		}
	}
	checkRowWidths(t, md)

	if got := summarizeAdvisoryLocks(counterIncreases(s.all()[:1])); got != nil {
		t.Errorf("one in-window scrape reads %v, want none", got)
	}
}

// A restart of Dispatch (`--restart-at`) starts its histograms again from 0, so the report sums
// each scrape's increase over the one before it and counts a restarted Dispatch's scrape whole:
// a lock's waits on both sides of the restart count, a lock taken only before it keeps its waits,
// and the restarted Dispatch's boot counts its own take of the migration lock, though that series
// reads 1 as the first Dispatch's did. A restart that ends before the second scrape that worked
// counts the new Dispatch's first scrape whole too, not as the window's baseline. A scrape that
// answered while the restart ran, or whose send and answer straddle a restart, counts nothing.
func TestTheReportCountsLockWaitsOnBothSidesOfARestart(t *testing.T) {
	t.Parallel()
	waits := func(lock string, fast, slow int) string {
		var b strings.Builder
		for _, bucket := range []struct {
			le string
			n  int
		}{{"0.001", fast}, {"2", fast + slow}, {"+Inf", fast + slow}} {
			fmt.Fprintf(&b, "%s_bucket{lock=%q,le=%q} %d\n", advisoryLockWaitMetric, lock, bucket.le, bucket.n)
		}
		return b.String()
	}
	at := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)
	keep := func(s *sampler, scrape string) {
		m, err := parseMetrics(strings.NewReader(scrape), metricsPrefixes...)
		if err != nil {
			t.Fatalf("scrape %d: %v", len(s.samples)+1, err)
		}
		sm := sample{At: at.Add(time.Duration(len(s.samples)) * 5 * time.Second), InWindow: true, MetricsInWindow: true, Metrics: m}
		sm.restartScrape, sm.newProcesses = s.answeredScrape(s.scrapeGeneration())
		s.keep(sm)
	}
	ms := func(v float64) *float64 { return &v }
	read := func(what string, s *sampler, want map[string]advisoryLockTimes) {
		gotJSON, _ := json.Marshal(summarizeAdvisoryLocks(counterIncreases(s.all())))
		wantJSON, _ := json.Marshal(want)
		if string(gotJSON) != string(wantJSON) {
			t.Errorf("advisory_locks %s = %s\nwant %s", what, gotJSON, wantJSON)
		}
	}

	between := &sampler{}
	for _, scrape := range []string{
		waits("owner-lock/project", 10, 0) + waits("migration", 1, 0) + waits("issue-rank", 5, 0),
		waits("owner-lock/project", 14, 1) + waits("migration", 1, 0) + waits("issue-rank", 6, 0),
		waits("owner-lock/project", 2, 1) + waits("migration", 1, 0),
		waits("owner-lock/project", 3, 1) + waits("migration", 1, 0) + waits("duty-lease", 2, 0),
	} {
		keep(between, scrape)
	}
	read("across a restart", between, map[string]advisoryLockTimes{
		"owner-lock/project": {Wait: lockTimer{Count: 9, P50Ms: ms(1), P99Ms: ms(2000)}},
		"migration":          {Wait: lockTimer{Count: 1, P50Ms: ms(1), P99Ms: ms(1)}},
		"issue-rank":         {Wait: lockTimer{Count: 1, P50Ms: ms(1), P99Ms: ms(1)}},
		"duty-lease":         {Wait: lockTimer{Count: 2, P50Ms: ms(1), P99Ms: ms(1)}},
	})

	afterTheNew := map[string]advisoryLockTimes{
		"owner-lock/project": {Wait: lockTimer{Count: 6, P50Ms: ms(1), P99Ms: ms(2000)}},
		"migration":          {Wait: lockTimer{Count: 1, P50Ms: ms(1), P99Ms: ms(1)}},
		"issue-rank":         {Wait: lockTimer{Count: 2, P50Ms: ms(1), P99Ms: ms(1)}},
	}
	first := &sampler{}
	first.setRestarting("dispatch")
	first.endRestart(true)
	keep(first, waits("owner-lock/project", 3, 1)+waits("migration", 1, 0))
	keep(first, waits("owner-lock/project", 5, 1)+waits("migration", 1, 0)+waits("issue-rank", 2, 0))
	read("across a restart before the second scrape", first, afterTheNew)

	during := &sampler{}
	keep(during, waits("owner-lock/project", 10, 0))
	during.setRestarting("dispatch")
	keep(during, waits("owner-lock/project", 1, 0)+waits("migration", 1, 0))
	during.endRestart(true)
	keep(during, waits("owner-lock/project", 3, 1)+waits("migration", 1, 0))
	keep(during, waits("owner-lock/project", 5, 1)+waits("migration", 1, 0)+waits("issue-rank", 2, 0))
	read("with a scrape of the new Dispatch while the restart runs", during, afterTheNew)

	late := &sampler{}
	oldMetrics, err := parseMetrics(strings.NewReader(waits("owner-lock/project", 10, 0)), metricsPrefixes...)
	if err != nil {
		t.Fatal(err)
	}
	oldSample := sample{At: at, InWindow: true, MetricsInWindow: true, Metrics: oldMetrics}
	sent := late.scrapeGeneration()
	late.setRestarting("dispatch")
	late.endRestart(true)
	oldSample.restartScrape, oldSample.newProcesses = late.answeredScrape(sent)
	late.keep(oldSample)
	keep(late, waits("owner-lock/project", 3, 1)+waits("migration", 1, 0))
	keep(late, waits("owner-lock/project", 5, 1)+waits("migration", 1, 0)+waits("issue-rank", 2, 0))
	read("with a scrape whose send and answer straddle the restart", late, afterTheNew)
}

//nolint:paralleltest // isolatePG sets the PG environment and HOME with t.Setenv, which panics in a parallel test.
func TestTheReportCountsLockWaitsThroughTheRestarter(t *testing.T) {
	isolatePG(t)
	pgURL := "postgres://postgres@" + testport.Refused(t) + "/restart?sslmode=disable"
	shellWord := func(value string) string { return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'" }
	for _, tc := range []struct {
		name           string
		withoutPID     bool
		publishNewPID  bool
		during         bool
		failCommand    bool
		keepProcess    bool
		stalePID       bool
		unreadablePre  bool
		unreadablePost bool
	}{
		{name: "successful restart without PID metadata", withoutPID: true},
		{name: "old response crosses a successful restart"},
		{name: "scrape starts during a successful restart", during: true},
		{name: "failed restart keeps the same PID", failCommand: true, keepProcess: true},
		{name: "failed restart replaces the PID", failCommand: true},
		{name: "failed restart publishes a PID without initial PID metadata", withoutPID: true, publishNewPID: true, failCommand: true},
		{name: "failed restart keeps the same PID despite stale initial cache", failCommand: true, keepProcess: true, stalePID: true},
		{name: "failed restart has unreadable pre-command metadata", failCommand: true, keepProcess: true, unreadablePre: true},
		{name: "failed restart has unreadable post-command metadata", failCommand: true, keepProcess: true, unreadablePost: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(testwait.Context(t))
			t.Cleanup(cancel)
			startProcess := func() int {
				t.Helper()
				cmd := exec.CommandContext(ctx, "bash", "-c", "read -r _")
				input, err := cmd.StdinPipe()
				if err != nil {
					t.Fatal(err)
				}
				if err := cmd.Start(); err != nil {
					_ = input.Close()
					t.Fatal(err)
				}
				t.Cleanup(func() {
					_ = input.Close()
					_ = cmd.Process.Kill()
					_ = cmd.Wait()
				})
				return cmd.Process.Pid
			}
			oldPID, newPID := startProcess(), startProcess()
			firstReading, releaseFirst := make(chan struct{}), make(chan struct{})
			restartEntered, releaseRestart := make(chan struct{}), make(chan struct{})
			var requests atomic.Int32
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/restart-gate":
					close(restartEntered)
					select {
					case <-releaseRestart:
						w.WriteHeader(http.StatusOK)
					case <-ctx.Done():
					}
				case "/metrics":
					n := requests.Add(1)
					if n > 3 {
						<-ctx.Done()
						return
					}
					if n == 1 {
						close(firstReading)
						if !tc.keepProcess {
							select {
							case <-releaseFirst:
							case <-ctx.Done():
								return
							}
						}
					}
					if n == 2 {
						http.Error(w, "metrics unavailable", http.StatusServiceUnavailable)
						return
					}
					count := 3
					if n == 1 {
						count = 10
					} else if tc.keepProcess {
						count = 13
					}
					for _, metric := range []string{advisoryLockWaitMetric, advisoryLockHoldMetric} {
						for _, bound := range []string{"0.001", "+Inf"} {
							_, _ = fmt.Fprintf(w, "%s_bucket{lock=\"owner-lock/project\",le=%q} %d\n", metric, bound, count)
						}
						_, _ = fmt.Fprintf(w, "%s_count{lock=\"owner-lock/project\"} %d\n", metric, count)
					}
				case "/debug/pprof/goroutine":
					_, _ = fmt.Fprintln(w, "goroutine profile: total 1")
				case "/varz", "/jsz":
					_, _ = fmt.Fprintln(w, "{}")
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(func() {
				cancel()
				endpoint.Close()
			})

			dir := t.TempDir()
			stackPath, nextStack := filepath.Join(dir, "stack.json"), filepath.Join(dir, "next-stack.json")
			stack := stackFile{Name: "restart-locks", DispatchToken: "fixture", ListenerToken: "fixture",
				Ports: stackPorts{Postgres: 1, NATS: 1, NATSMonitor: 1, Listener: 1, Dispatch: 1, Pprof: 1}}
			pids := map[string]int{}
			if !tc.withoutPID {
				pids["dispatch"] = oldPID
				stack.PIDs.Dispatch = oldPID
				if tc.stalePID || tc.unreadablePre {
					pids["dispatch"] = newPID
				}
			}
			writeStack := func(path string) {
				t.Helper()
				body, err := json.Marshal(stack)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, body, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			writeStack(stackPath)
			if tc.unreadablePre {
				if err := os.WriteFile(stackPath, []byte("{"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if !tc.keepProcess && (!tc.withoutPID || tc.publishNewPID) {
				stack.PIDs.Dispatch = newPID
			}
			writeStack(nextStack)
			address := strings.ReplaceAll(strings.TrimPrefix(endpoint.URL, "http://"), ":", "/")
			command := fmt.Sprintf("set -e\n[ \"$1\" = restart-dispatch ]\nexec 3<>/dev/tcp/%s\n"+
				"printf 'GET /restart-gate HTTP/1.0\\r\\nHost: localhost\\r\\n\\r\\n' >&3\n"+
				"IFS= read -r status <&3\n[[ \"$status\" == *'200 OK'* ]]\nexec 3<&-\nexec 3>&-\n", address)
			if !tc.keepProcess {
				command += fmt.Sprintf("kill %d\n", oldPID)
			}
			if !tc.keepProcess || tc.unreadablePre {
				command += fmt.Sprintf("cp -- %s %s\n", shellWord(nextStack), shellWord(stackPath))
			}
			if tc.unreadablePost {
				command += fmt.Sprintf("printf '{' > %s\n", shellWord(stackPath))
			}
			if tc.failCommand {
				command += "exit 1\n"
			}
			script := filepath.Join(dir, "restart.sh")
			if err := os.WriteFile(script, []byte(command), 0o600); err != nil {
				t.Fatal(err)
			}
			samplerStack := stackPath
			if tc.stalePID {
				samplerStack = ""
			}
			smp := newSampler(endpoints{pids: pids, stack: samplerStack, pg: pgURL,
				pprof: endpoint.URL, metrics: endpoint.URL, natsMon: endpoint.URL})
			logger := log.New(io.Discard, "", 0)
			restart := &restarter{stackSh: script, stackPath: stackPath, at: time.Now(), done: make(chan struct{})}
			if tc.during {
				go restart.run(ctx, smp, logger)
				testwait.Receive(t, "the restart command to reach its gate", restartEntered)
			}
			loopDone := make(chan struct{})
			go func() {
				defer close(loopDone)
				smp.loop(ctx, time.Now().Add(-time.Second), time.Now().Add(time.Minute), logger)
			}()
			t.Cleanup(func() {
				cancel()
				testwait.ReceiveInCleanup(t, "the sampler loop to stop", loopDone)
			})
			testwait.Receive(t, "the first metrics request", firstReading)
			if tc.keepProcess {
				testwait.Until(t, "the original process's initial sample", func() (int, bool) {
					n := len(smp.all())
					return n, n == 1
				})
			}
			if !tc.during {
				go restart.run(ctx, smp, logger)
				testwait.Receive(t, "the restart command to reach its gate", restartEntered)
			}
			close(releaseRestart)
			testwait.Receive(t, "the restart command to finish", restart.done)
			wantOldPID, wantNewPID := oldPID, newPID
			if tc.withoutPID {
				wantOldPID = 0
				if !tc.publishNewPID {
					wantNewPID = 0
				}
			} else if tc.keepProcess {
				wantNewPID = oldPID
				if tc.unreadablePre {
					wantOldPID = newPID
				}
			}
			if (restart.sum.Error != "") != tc.failCommand || restart.sum.OldPID != wantOldPID || restart.sum.NewPID != wantNewPID {
				t.Errorf("restart command summary = %+v, want failure %t and PID %d -> %d",
					restart.sum, tc.failCommand, wantOldPID, wantNewPID)
			}
			if !tc.keepProcess {
				close(releaseFirst)
			}
			for count := 1; count <= 3; count++ {
				testwait.Until(t, fmt.Sprintf("the sampler to keep %d reads", count), func() (int, bool) {
					n := len(smp.all())
					return n, n >= count
				})
				if count < 3 {
					smp.sampleNow()
				}
			}
			cancel()
			testwait.Receive(t, "the sampler loop to finish", loopDone)
			samples := smp.all()
			if len(samples) != 3 {
				t.Fatalf("kept %d samples, want three", len(samples))
			}
			for i, sm := range samples {
				wantReads := []string{readPostgres}
				if i == 1 {
					wantReads = append(wantReads, readMetrics)
				}
				if !slices.Equal(sm.FailedReads, wantReads) {
					t.Fatalf("sample %d: failed reads = %v, want %v", i+1, sm.FailedReads, wantReads)
				}
			}
			locks := summarizeAdvisoryLocks(counterIncreases(smp.all()))
			row := locks["owner-lock/project"]
			if row.Wait.Count != 3 || row.Hold.Count != 3 {
				t.Fatalf("report reads %g waits and %g holds, want 3 and 3: %+v", row.Wait.Count, row.Hold.Count, row)
			}
			if row.Wait.P99Ms == nil || *row.Wait.P99Ms != 1 || row.Hold.P99Ms == nil || *row.Hold.P99Ms != 1 {
				t.Fatalf("restart percentiles = %+v, want 1 ms wait and hold p99", row)
			}
		})
	}
}

// A wait past the last finite bound reads as above it, never as a bound it did not reach.
func TestALockTimerPastItsLastBoundReadsAsAbove(t *testing.T) {
	t.Parallel()
	inf := math.Inf(1)
	timer := summarizeLockTimer([]histBucket{{0.001, 0}, {3600, 1}, {inf, 4}})
	if timer.Count != 4 || timer.P50Ms != nil || timer.P99Ms != nil || timer.AboveMs == nil || *timer.AboveMs != 3_600_000 {
		t.Fatalf("a timer whose percentiles are in +Inf reads %+v, want count 4, no p50 or p99, above 3,600,000 ms", timer)
	}
	if got := timer.percentiles(); got != ">3,600,000 / >3,600,000" {
		t.Fatalf("its cell reads %q", got)
	}
}

func section(md, title string) string {
	_, rest, _ := strings.Cut(md, "## "+title+"\n")
	text, _, _ := strings.Cut(rest, "\n## ")
	return text
}

func checkRowWidths(t *testing.T, md string) {
	t.Helper()
	width := 0
	for line := range strings.SplitSeq(md, "\n") {
		if strings.HasPrefix(line, "|---") {
			continue
		}
		if !strings.HasPrefix(line, "| ") {
			width = 0
			continue
		}
		cells := len(strings.Split(strings.TrimSuffix(strings.TrimPrefix(line, "| "), " |"), " | "))
		if width == 0 {
			width = cells
			continue
		}
		if cells != width {
			t.Errorf("row has %d cells, its header %d: %s", cells, width, line)
		}
	}
}
