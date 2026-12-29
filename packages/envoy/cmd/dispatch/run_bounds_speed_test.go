//go:build memory && testhooks

package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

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
	// speedModelDelay is how long the fake model takes for each decision of the loaded window:
	// slow, so the runs work as long as a real model makes them, and short beside their reads,
	// so the runs read most of the time.
	speedModelDelay = 50 * time.Millisecond
	// speedFullShare is the least share of a loaded window's samples in which every run place
	// works: otherwise the window measured fewer runs than the check names.
	speedFullShare = 0.9
)

// speedControlEnv, set to 1, runs c29's negative control: the server delays the fixed read by
// three times its idle p99 once the idle window has ended (runBoundsDelayPathEnv), and the
// latency assertion is to fail.
const speedControlEnv = "RUN_BOUNDS_TEST_DELAY_FIXED_READ"

// speedWindow is what one window timed: each fixed read, each /livez, and how many runs worked
// at each 100 ms sample.
type speedWindow struct {
	reads, livez []time.Duration
	working      []int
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

// TestRunsLeaveTheServerItsSpeed: the planner's runs cannot take the server's speed (check c29,
// in its form of version 85). With every run place of the server in use - 4 Deep runs of 4
// people working at once, kept full by more runs queued, their decisions slow at the fake model
// (speedModelDelay) - the p99 of one fixed server read, an issue, stays below twice its p99 with
// no run working, and /livez answers each time in less than 1 s. Each window times the read at
// least 500 times and for at least 3 s (timeWindow). The server holds as many issues as
// production's largest project lists (5,000 of the 6,000 here), and each run reads them, a
// search, the roster, and a spec of 1 MB with its newest comments. The test fails where fewer
// than 90% of the loaded window's samples saw every place working, as that window measured less
// than the check names.
func TestRunsLeaveTheServerItsSpeed(t *testing.T) { //nolint:paralleltest // it times one server's reads, so it runs with no other test beside it
	control := os.Getenv(speedControlEnv) == "1"
	delayFile := filepath.Join(t.TempDir(), "fixed-read-delay")
	s := prepareRunServer(t, runSeed{issues: 6000, targets: runBoundsPlaces, spec: 1_000_000, comments: 1000, roster: 15})
	fixed := "/api/v2/issues/" + s.memory.issue
	var env []string
	if control {
		env = append(env, runBoundsDelayPathEnv+"="+fixed, runBoundsDelayFileEnv+"="+delayFile)
	}
	s.launch(t, env...)
	s.model.set(speedModelDelay, 0)
	if err := s.round(t, nil); err != nil {
		t.Fatalf("the round before the windows: %v\n%s", err, s.outputTail())
	}
	idle := s.timeWindow(t, fixed)
	t.Logf("c29 idle: %s", idle)
	if control {
		delay := max(time.Millisecond, 3*p99(idle.reads))
		if err := os.WriteFile(delayFile, []byte(delay.String()), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Logf("c29 negative control: the server delays %s by %v from now on", fixed, delay)
	}

	ctx := testwait.Context(t)
	stop := make(chan struct{})
	var feeding sync.WaitGroup
	var planned int
	var feedErr error
	feeding.Go(func() { planned, feedErr = s.feed(ctx, 3, 0, stop) })
	testwait.Until(t, "every run place to work", func() (int, bool) {
		states, err := s.states(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return states.total("working"), states.total("working") >= runBoundsPlaces
	})
	calls := s.model.calls.Load()
	loaded := s.timeWindow(t, fixed)
	calls = s.model.calls.Load() - calls
	close(stop)
	feeding.Wait()
	if feedErr != nil {
		t.Fatalf("the runs of the loaded window: %v\n%s", feedErr, s.outputTail())
	}
	t.Logf("c29 loaded: %s; %d decisions answered and %d runs planned while it was timed or fed",
		loaded, calls, planned)
	t.Logf("c29: the loaded p99 is %.2f times the idle p99 (bound: below 2)", float64(p99(loaded.reads))/float64(p99(idle.reads)))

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
