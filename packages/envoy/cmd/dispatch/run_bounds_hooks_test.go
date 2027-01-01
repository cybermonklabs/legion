//go:build memory && testhooks

package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"go.uber.org/goleak"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
)

const (
	runBoundsDelayPathEnv  = "DISPATCH_RUN_BOUNDS_TEST_DELAY_PATH"
	runBoundsDelayFileEnv  = "DISPATCH_RUN_BOUNDS_TEST_DELAY_FILE"
	runBoundsKeepEnv       = "DISPATCH_RUN_BOUNDS_TEST_KEEP_PER_RUN"
	runBoundsLeaksEnv      = "DISPATCH_RUN_BOUNDS_TEST_GOLEAK"
	runBoundsHoldEnv       = "DISPATCH_RUN_BOUNDS_TEST_HOLD_GOROUTINE"
	runBoundsAgentKeepEnv  = "DISPATCH_RUN_BOUNDS_TEST_AGENT_KEEP_PER_RUN"
	runBoundsAgentHoldEnv  = "DISPATCH_RUN_BOUNDS_TEST_AGENT_HOLD_GOROUTINE"
	runBoundsAgentPanicEnv = "DISPATCH_RUN_BOUNDS_TEST_AGENT_PANIC"
)

const (
	runBoundsServer = "server"
	runBoundsAgent  = "agent"
)

func init() {
	if startedAsAgent() && startedByMemoryServer() {
		agentRunBoundsHooks()
		return
	}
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
		reportLeaksOnSignal(runBoundsServer)
	}
}

func agentRunBoundsHooks() {
	keep, _ := strconv.Atoi(parentSetting(runBoundsAgentKeepEnv))
	hold := parentSetting(runBoundsAgentHoldEnv) == "1"
	panicking := parentSetting(runBoundsAgentPanicEnv)
	if keep > 0 || hold || panicking != "" {
		shapeAgent(func(agent *goingagent.Agent) {
			agent.Wire = &claimHooks{Wire: agent.Wire, keep: keep, hold: hold, panicking: panicking, panics: map[string]bool{}}
		})
	}
	if parentSetting(runBoundsLeaksEnv) == "1" {
		reportLeaksOnSignal(runBoundsAgent)
	}
}

func shapeAgent(shape func(*goingagent.Agent)) {
	before := shapeAgentForTest
	shapeAgentForTest = func(agent *goingagent.Agent) {
		if before != nil {
			before(agent)
		}
		shape(agent)
	}
}

type claimHooks struct {
	goingagent.Wire
	keep      int
	hold      bool
	panicking string

	mu     sync.Mutex
	panics map[string]bool
}

func (w *claimHooks) Claim(ctx context.Context, request agentwire.ClaimRequest) (agentwire.ClaimAnswer, error) {
	answer, err := w.Wire.Claim(ctx, request)
	if err == nil && answer.Run != nil {
		keepForRun(w.keep, w.hold)
		if w.panicking != "" && strings.Contains(answer.Run.Words, w.panicking) {
			w.mu.Lock()
			w.panics[answer.Run.ID] = true
			w.mu.Unlock()
		}
	}
	return answer, err
}

func (w *claimHooks) Call(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error) {
	if request.Kind == agentwire.KindDecision {
		w.mu.Lock()
		panics := w.panics[request.Run]
		delete(w.panics, request.Run)
		w.mu.Unlock()
		if panics {
			panic("run bounds test: the planned panic of run " + request.Run)
		}
	}
	return w.Wire.Call(ctx, request)
}

func keepForRun(keep int, hold bool) {
	if hold {
		go func() { <-runBoundsHeld }()
	}
	if keep <= 0 {
		return
	}
	kept := make([]byte, keep)
	share := (keep + runtime.GOMAXPROCS(0) - 1) / runtime.GOMAXPROCS(0)
	var written sync.WaitGroup
	for start := 0; start < keep; start += share {
		part := kept[start:min(start+share, keep)]
		written.Go(func() {
			for i := range part {
				part[i] = byte(i)
			}
		})
	}
	written.Wait()
	runBoundsKept.Lock()
	runBoundsKept.runs = append(runBoundsKept.runs, kept)
	runBoundsKept.Unlock()
}

var runBoundsKept struct {
	sync.Mutex
	runs [][]byte
}

var runBoundsHeld = make(chan struct{})

func runBoundsHooks(next http.Handler, delayPath, delayFile string, keep int, hold bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if delayPath != "" && r.Method == http.MethodGet && r.URL.Path == delayPath {
			if delay, ok := fileDuration(delayFile); ok {
				time.Sleep(delay)
			}
		}
		if (keep <= 0 && !hold) || r.Method != http.MethodPost || r.URL.Path != "/api/v2/going-runs" {
			next.ServeHTTP(w, r)
			return
		}
		status := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(status, r)
		if status.status == http.StatusCreated {
			keepForRun(keep, hold)
		}
	})
}

func fileDuration(path string) (time.Duration, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	duration, err := time.ParseDuration(strings.TrimSpace(string(raw)))
	return duration, err == nil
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

const runBoundsLeakLine = "run bounds test: %s goroutines %d agent calls %d live %d goleak %s\n"

func liveAfterCollection() uint64 {
	samples := []metrics.Sample{{Name: "/gc/cycles/total:gc-cycles"}, {Name: "/gc/heap/live:bytes"}}
	for {
		debug.FreeOSMemory()
		metrics.Read(samples)
		number, live := samples[0].Value.Uint64(), samples[1].Value.Uint64()
		metrics.Read(samples[:1])
		if samples[0].Value.Uint64() == number {
			return live
		}
	}
}

const agentCall = "github.com/sjawhar/envoy/internal/dispatch/api/going.(*AgentListener).serve"

func reportLeaksOnSignal(process string) {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGUSR2)
	go func() {
		var marked goleak.Option
		for range signals {
			http.DefaultTransport.(*http.Transport).CloseIdleConnections()
			if marked == nil {
				marked = goleak.IgnoreCurrent()
				others, calls := leastGoroutines()
				fmt.Fprintf(os.Stderr, runBoundsLeakLine, process, others, calls, liveAfterCollection(), "marked")
				continue
			}
			var found error
			for range 20 {
				http.DefaultTransport.(*http.Transport).CloseIdleConnections()
				if found = goleak.Find(marked, goleak.IgnoreAnyFunction(agentCall), goleak.IgnoreAnyFunction(agentCall+".func2")); found == nil {
					break
				}
				time.Sleep(500 * time.Millisecond)
			}
			verdict := "none"
			if found != nil {
				verdict = strings.ReplaceAll(found.Error(), "\n", " | ")
			}
			others, calls := leastGoroutines()
			fmt.Fprintf(os.Stderr, runBoundsLeakLine, process, others, calls, liveAfterCollection(), verdict)
		}
	}()
}

func leastGoroutines() (others, calls int) {
	others, calls = goroutineCounts()
	for range 20 {
		time.Sleep(100 * time.Millisecond)
		other, call := goroutineCounts()
		others, calls = min(others, other), min(calls, call)
	}
	return others, calls
}

func goroutineCounts() (others, calls int) {
	stacks := make([]byte, 1<<20)
	for {
		written := runtime.Stack(stacks, true)
		if written < len(stacks) {
			stacks = stacks[:written]
			break
		}
		stacks = make([]byte, 2*len(stacks))
	}
	for goroutine := range bytes.SplitSeq(bytes.TrimSpace(stacks), []byte("\n\n")) {
		if agentCallStack(goroutine) {
			calls++
		} else {
			others++
		}
	}
	return others, calls
}

func agentCallStack(stack []byte) bool {
	return bytes.Contains(stack, []byte("\n"+agentCall+"(")) || bytes.Contains(stack, []byte("\n"+agentCall+".func2("))
}
