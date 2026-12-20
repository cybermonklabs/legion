//go:build envoy_observation_test

package main

import (
	"bufio"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/logging"
)

// The census records' hooks of the observation build (censusRecordHooks): a test arms a hook
// through the control server (censusRecordHookRoutes), and the first reach of it after that takes
// it. A hold then waits until the test releases it; a panic hook panics as a handler's own panic
// would; the without-wrapper hook serves one registration by the route's handler alone. Each step
// is a log line (censusRecordHookLine) beside the records the hooks hold, which the test reads
// with them.

type censusRecordHook string

const (
	// censusHookBeforeWrapper holds a registration request behind authentication, before it
	// enters the record wrapper.
	censusHookBeforeWrapper censusRecordHook = "registration-before-wrapper"
	// censusHookPanicBeforeStatus panics in a registration before any status.
	censusHookPanicBeforeStatus censusRecordHook = "registration-panic-before-status"
	// censusHookPanicAfterCommit panics in a registration after its 200 is written.
	censusHookPanicAfterCommit censusRecordHook = "registration-panic-after-commit"
	// censusHookWithoutWrapper serves one registration by the route's handler alone, without the
	// record wrapper, which then neither joins the pending count nor writes a record.
	censusHookWithoutWrapper censusRecordHook = "registration-without-wrapper"
	// censusHookBeforeIssue holds a registration's record before its number is issued.
	censusHookBeforeIssue censusRecordHook = "registration-before-issue"
	// censusHookRecordHeld holds a registration's record after its number is issued and before
	// it is written.
	censusHookRecordHeld censusRecordHook = "registration-record-held"
	// censusHookProcessTicker holds the process-record ticker once it has written a process
	// record, before it waits for its next tick.
	censusHookProcessTicker censusRecordHook = "process-record-ticker"
	// censusHookSocketInUpgrade holds a relay socket inside its upgrade, once its connection is
	// hijacked and before the upgrade answers.
	censusHookSocketInUpgrade censusRecordHook = "socket-in-upgrade"
	// censusHookSocketBeforeAttach holds a relay socket after its upgrade and before attach.
	censusHookSocketBeforeAttach censusRecordHook = "socket-before-attach"
	// censusHookSocketLeft is no hold and is never armed: each relay socket writes its line, with
	// the socket's pairing, once its deferred leave of the pending count has run.
	censusHookSocketLeft censusRecordHook = "socket-left"
	// censusHookStoppingBeforePending holds the stopping record once the process-record ticker
	// has ended, before it reads the pending count.
	censusHookStoppingBeforePending censusRecordHook = "stopping-before-pending"
	// censusHookExit holds the process's exit after its stopping record.
	censusHookExit censusRecordHook = "exit"
)

var censusRecordHooksArmed = []censusRecordHook{
	censusHookBeforeWrapper, censusHookPanicBeforeStatus, censusHookPanicAfterCommit, censusHookWithoutWrapper,
	censusHookBeforeIssue, censusHookRecordHeld, censusHookProcessTicker, censusHookSocketInUpgrade,
	censusHookSocketBeforeAttach, censusHookStoppingBeforePending, censusHookExit,
}

const censusRecordHookLine = "census record hook"

// observedCensusRecordHolds is the holds of the census record writer started last, the
// listener's one writer, which the control server's routes arm and release.
var observedCensusRecordHolds atomic.Pointer[censusRecordHolds]

func init() {
	startCensusRecordHooks = startCensusRecordHooksControl
}

func startCensusRecordHooksControl(logger *logging.Logger) censusRecordHooks {
	h := &censusRecordHolds{logger: logger, armed: map[censusRecordHook]chan struct{}{}, held: map[censusRecordHook]chan struct{}{}}
	observedCensusRecordHolds.Store(h)
	return h
}

// censusRecordHolds are the census records' hooks of one writer: armed hooks no reach has taken
// yet, and holds caught and waiting for their release, by hook.
type censusRecordHolds struct {
	logger *logging.Logger
	mu     sync.Mutex
	armed  map[censusRecordHook]chan struct{}
	held   map[censusRecordHook]chan struct{}
}

func (h *censusRecordHolds) arm(hook censusRecordHook) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.armed[hook] = make(chan struct{})
}

func (h *censusRecordHolds) release(hook censusRecordHook) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if released, held := h.held[hook]; held {
		delete(h.held, hook)
		close(released)
		return
	}
	delete(h.armed, hook)
}

func (h *censusRecordHolds) take(hook censusRecordHook) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, armed := h.armed[hook]
	delete(h.armed, hook)
	return armed
}

func (h *censusRecordHolds) armedFor(hook censusRecordHook) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, armed := h.armed[hook]
	return armed
}

func (h *censusRecordHolds) reach(hook censusRecordHook) {
	h.mu.Lock()
	released, armed := h.armed[hook]
	if armed {
		delete(h.armed, hook)
		h.held[hook] = released
	}
	h.mu.Unlock()
	if !armed {
		return
	}
	h.logger.Info(censusRecordHookLine, slog.String("hook", string(hook)), slog.String("step", "held"))
	<-released
	h.logger.Info(censusRecordHookLine, slog.String("hook", string(hook)), slog.String("step", "released"))
}

func (h *censusRecordHolds) signal(hook censusRecordHook, attrs ...slog.Attr) {
	h.logger.Info(censusRecordHookLine, append([]slog.Attr{slog.String("hook", string(hook)), slog.String("step", "signalled")}, attrs...)...)
}

func (h *censusRecordHolds) panicAt(hook censusRecordHook) {
	if h.take(hook) {
		panic("census record hook: " + string(hook))
	}
}

// Call wrapped directly: another HandlerFunc.ServeHTTP frame would change net/http's panic stack
// only on the wrapped path, invalidating the comparison with the handler alone.
func (h *censusRecordHolds) registrationRoute(wrapped http.HandlerFunc, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.reach(censusHookBeforeWrapper)
		if h.take(censusHookWithoutWrapper) {
			next.ServeHTTP(w, r)
			return
		}
		wrapped(w, r)
	})
}

func (h *censusRecordHolds) registrationDecoded()   { h.panicAt(censusHookPanicBeforeStatus) }
func (h *censusRecordHolds) registrationAnswered()  { h.panicAt(censusHookPanicAfterCommit) }
func (h *censusRecordHolds) recordBeforeIssue()     { h.reach(censusHookBeforeIssue) }
func (h *censusRecordHolds) recordIssued()          { h.reach(censusHookRecordHeld) }
func (h *censusRecordHolds) processRecorded()       { h.reach(censusHookProcessTicker) }
func (h *censusRecordHolds) stoppingBeforePending() { h.reach(censusHookStoppingBeforePending) }
func (h *censusRecordHolds) socketBeforeAttach()    { h.reach(censusHookSocketBeforeAttach) }
func (h *censusRecordHolds) exiting()               { h.reach(censusHookExit) }

func (h *censusRecordHolds) socketLeft(pairing uint64) {
	h.signal(censusHookSocketLeft, slog.Uint64("pairing", pairing))
}

func (h *censusRecordHolds) socketUpgrade(w http.ResponseWriter) http.ResponseWriter {
	if !h.armedFor(censusHookSocketInUpgrade) {
		return w
	}
	return &hijackHeld{ResponseWriter: w, holds: h}
}

type hijackHeld struct {
	http.ResponseWriter
	holds *censusRecordHolds
}

func (w *hijackHeld) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err == nil {
		w.holds.reach(censusHookSocketInUpgrade)
	}
	return conn, rw, err
}

func (w *hijackHeld) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// censusRecordHookRoutes serves the census records' hooks on the control server:
//
//	POST /test/census-record-hooks/{hook}/arm      arm hook for its next reach
//	POST /test/census-record-hooks/{hook}/release  let the reach hook holds go on, or disarm it
//
// Each answers 204, 400 for a hook no test may arm, and 503 before the listener started its census
// record writer.
func censusRecordHookRoutes(mux *http.ServeMux) {
	command := func(do func(*censusRecordHolds, censusRecordHook)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			hook := censusRecordHook(r.PathValue("hook"))
			if !slices.Contains(censusRecordHooksArmed, hook) {
				writeObservationError(w, http.StatusBadRequest, fmt.Errorf("no census record hook a test arms is named %q; they are %v", hook, censusRecordHooksArmed))
				return
			}
			holds := observedCensusRecordHolds.Load()
			if holds == nil {
				writeObservationError(w, http.StatusServiceUnavailable, errors.New("the listener has not started its census record writer"))
				return
			}
			do(holds, hook)
			w.WriteHeader(http.StatusNoContent)
		}
	}
	mux.HandleFunc("POST /test/census-record-hooks/{hook}/arm", command((*censusRecordHolds).arm))
	mux.HandleFunc("POST /test/census-record-hooks/{hook}/release", command((*censusRecordHolds).release))
}
