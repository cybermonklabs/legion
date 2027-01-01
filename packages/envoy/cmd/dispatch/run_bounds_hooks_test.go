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

// The hooks of the run-bounds tests (run_bounds_harness_test.go) inside the server they start: this
// test binary, run as the server (memoryTestServeEnv), and inside the server's agent, this binary
// run as the agent (startedByMemoryServer), which reads the variables from its server's
// environment. Each acts only where its variable is set, so every other memory test's server
// serves as before.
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
	// runBoundsAgentKeepEnv and runBoundsAgentHoldEnv are runBoundsKeepEnv and runBoundsHoldEnv
	// for the agent: they act for each run the agent claims.
	runBoundsAgentKeepEnv = "DISPATCH_RUN_BOUNDS_TEST_AGENT_KEEP_PER_RUN"
	runBoundsAgentHoldEnv = "DISPATCH_RUN_BOUNDS_TEST_AGENT_HOLD_GOROUTINE"
	// runBoundsAgentPanicEnv names words: the agent panics at the first decision of each run it
	// claims whose words hold them, in the goroutine that works the run (c21's panics).
	runBoundsAgentPanicEnv = "DISPATCH_RUN_BOUNDS_TEST_AGENT_PANIC"
)

// The processes whose leak lines runBoundsLeakLine names.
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

// shapeAgent adds shape to what shapeAgentForTest does to the agent its main builds.
func shapeAgent(shape func(*goingagent.Agent)) {
	before := shapeAgentForTest
	shapeAgentForTest = func(agent *goingagent.Agent) {
		if before != nil {
			before(agent)
		}
		shape(agent)
	}
}

// claimHooks keeps bytes or holds a goroutine for each run the agent claims
// (runBoundsAgentKeepEnv, runBoundsAgentHoldEnv), and panics at the first decision of each claimed
// run whose words hold panicking (runBoundsAgentPanicEnv).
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

// keepForRun keeps keep bytes for as long as the process lives, and with hold starts a goroutine
// that never ends. It writes every byte it keeps, a part on each processor the process has, so the
// bytes become resident as fast as the process can make them.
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

// runBoundsHeld is never closed: each goroutine runBoundsHoldEnv starts waits on it for good.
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

// fileDuration is the duration the file at path holds, once the file exists.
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

// runBoundsLeakLine is what the server or its agent writes at each SIGUSR2: which of them writes
// it, the goroutines it runs that serve no call of the server's agent and those that do
// (agentCall), its live heap after a collection, and either "marked" (the first signal) or what
// goleak found beyond the marked ones, "none" or the stacks it found with each line break written
// as " | ".
const runBoundsLeakLine = "run bounds test: %s goroutines %d agent calls %d live %d goleak %s\n"

// liveAfterCollection is the live heap that a collection the process asks for finds, read where
// no other collection ran beside it.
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

// agentCall serves one call of the server's agent, and its func2 watches that call's
// connection. An idle agent holds a claim and a renewal in flight while the server waits for a
// change of its runs, so they are no leak; the leak line counts them apart, and c21 bounds them
// (soakAgentCalls).
const agentCall = "github.com/sjawhar/envoy/internal/dispatch/api/going.(*AgentListener).serve"

func reportLeaksOnSignal(process string) {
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

// leastGoroutines is the least of 20 counts 100 ms apart of the process's goroutines that serve
// no call of the server's agent, and the least of the goroutines that do (agentCall), so a
// goroutine that ends within those 2 s is not counted.
func leastGoroutines() (others, calls int) {
	others, calls = goroutineCounts()
	for range 20 {
		time.Sleep(100 * time.Millisecond)
		other, call := goroutineCounts()
		others, calls = min(others, other), min(calls, call)
	}
	return others, calls
}

// goroutineCounts is how many of the process's goroutines serve no call of the server's agent,
// and how many do: those with agentCall or its func1 on their stack.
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

// agentCallStack reports whether one goroutine's stack, as runtime.Stack writes it, runs agentCall
// or its func2. The line that names the goroutine that started it is no frame of it.
func agentCallStack(stack []byte) bool {
	return bytes.Contains(stack, []byte("\n"+agentCall+"(")) || bytes.Contains(stack, []byte("\n"+agentCall+".func2("))
}
