//go:build memory && testhooks

package main

import (
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"go.uber.org/goleak"
)

// The hooks of the run-bounds tests (run_bounds_harness_test.go) inside the server they start: this
// test binary, run as the server (memoryTestServeEnv). Each acts only where its variable is set, so
// every other memory test's server serves as before.
const (
	// runBoundsDelayPathEnv and runBoundsDelayFileEnv delay each GET of the path the first names
	// by the duration the file the second names holds, once the file exists: c29's negative
	// control, which writes the file once the fixed read's idle p99 is known.
	runBoundsDelayPathEnv = "DISPATCH_RUN_BOUNDS_TEST_DELAY_PATH"
	runBoundsDelayFileEnv = "DISPATCH_RUN_BOUNDS_TEST_DELAY_FILE"
	// runBoundsKeepEnv keeps that many bytes for each run the server queues (a POST of
	// /api/v2/going-runs answered 201), for as long as the process lives: c21's negative control.
	runBoundsKeepEnv = "DISPATCH_RUN_BOUNDS_TEST_KEEP_PER_RUN"
	// runBoundsLeaksEnv makes SIGUSR2 mark the goroutines alive at its first signal, and at each
	// later one report what goleak finds beyond them (runBoundsLeakLine).
	runBoundsLeaksEnv = "DISPATCH_RUN_BOUNDS_TEST_GOLEAK"
	// runBoundsHoldEnv, set to 1, starts a goroutine that never ends for each run the server
	// queues: the negative control of c21's goroutine bound.
	runBoundsHoldEnv = "DISPATCH_RUN_BOUNDS_TEST_HOLD_GOROUTINE"
)

func init() {
	if os.Getenv(memoryTestServeEnv) != "1" {
		return
	}
	path, file := os.Getenv(runBoundsDelayPathEnv), os.Getenv(runBoundsDelayFileEnv)
	keep, _ := strconv.Atoi(os.Getenv(runBoundsKeepEnv))
	hold := os.Getenv(runBoundsHoldEnv) == "1"
	if (path != "" && file != "") || keep > 0 || hold {
		wrapServedForTest = func(next http.Handler) http.Handler {
			return runBoundsHooks(next, path, file, keep, hold)
		}
	}
	if os.Getenv(runBoundsLeaksEnv) == "1" {
		reportLeaksOnSignal()
	}
}

var runBoundsKept struct {
	sync.Mutex
	runs [][]byte
}

// runBoundsHeld is never closed: each goroutine runBoundsHoldEnv starts waits on it for good.
var runBoundsHeld = make(chan struct{})

func runBoundsHooks(next http.Handler, delayPath, delayFile string, keep int, hold bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if delayPath != "" && r.Method == http.MethodGet && r.URL.Path == delayPath {
			if raw, err := os.ReadFile(delayFile); err == nil {
				if delay, err := time.ParseDuration(strings.TrimSpace(string(raw))); err == nil {
					time.Sleep(delay)
				}
			}
		}
		if (keep <= 0 && !hold) || r.Method != http.MethodPost || r.URL.Path != "/api/v2/going-runs" {
			next.ServeHTTP(w, r)
			return
		}
		status := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(status, r)
		if status.status == http.StatusCreated && hold {
			go func() { <-runBoundsHeld }()
		}
		if status.status == http.StatusCreated && keep > 0 {
			kept := make([]byte, keep)
			for i := range kept {
				kept[i] = byte(i)
			}
			runBoundsKept.Lock()
			runBoundsKept.runs = append(runBoundsKept.runs, kept)
			runBoundsKept.Unlock()
		}
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(p)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// runBoundsLeakLine is what the server writes at each SIGUSR2: the goroutines it runs, and
// either "marked" (the first signal) or what goleak found beyond the marked ones, "none" or the
// stacks it found with each line break written as " | ".
const runBoundsLeakLine = "run bounds test: goroutines %d goleak %s\n"

func reportLeaksOnSignal() {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGUSR2)
	go func() {
		var marked goleak.Option
		for range signals {
			// The planner calls its models through http.DefaultTransport (agentloop), which keeps
			// two idle connections to each host and dials more while four runs call at once, each
			// with a reader and a writer goroutine. Closing the idle ones first leaves only the
			// connections in use, so an idle connection dialed during the soak is no leak, and a
			// connection still open is one.
			http.DefaultTransport.(*http.Transport).CloseIdleConnections()
			if marked == nil {
				marked = goleak.IgnoreCurrent()
				fmt.Fprintf(os.Stderr, runBoundsLeakLine, runtime.NumGoroutine(), "marked")
				continue
			}
			var found error
			for range 20 {
				http.DefaultTransport.(*http.Transport).CloseIdleConnections()
				if found = goleak.Find(marked); found == nil {
					break
				}
				time.Sleep(500 * time.Millisecond)
			}
			verdict := "none"
			if found != nil {
				verdict = strings.ReplaceAll(found.Error(), "\n", " | ")
			}
			fmt.Fprintf(os.Stderr, runBoundsLeakLine, runtime.NumGoroutine(), verdict)
		}
	}()
}
