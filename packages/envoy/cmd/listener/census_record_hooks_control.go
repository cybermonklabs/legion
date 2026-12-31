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
	"time"

	"github.com/sjawhar/envoy/internal/logging"
)

type censusRecordHook string

const (
	censusHookBeforeWrapper        censusRecordHook = "registration-before-wrapper"
	censusHookPanicBeforeStatus    censusRecordHook = "registration-panic-before-status"
	censusHookPanicAfterCommit     censusRecordHook = "registration-panic-after-commit"
	censusHookWithoutWrapper       censusRecordHook = "registration-without-wrapper"
	censusHookSocketInUpgrade      censusRecordHook = "socket-in-upgrade"
	censusHookSocketBeforeAttach   censusRecordHook = "socket-before-attach"
	censusHookSocketLeft           censusRecordHook = "socket-left"
	censusHookStoppingBeforeRecord censusRecordHook = "stopping-before-record"
	censusHookExit                 censusRecordHook = "exit"
)

var censusRecordHooksArmed = []censusRecordHook{
	censusHookBeforeWrapper, censusHookPanicBeforeStatus, censusHookPanicAfterCommit, censusHookWithoutWrapper,
	censusHookSocketInUpgrade, censusHookSocketBeforeAttach, censusHookStoppingBeforeRecord, censusHookExit,
}

const censusRecordHookLine = "census record hook"

var observedCensusRecordHolds atomic.Pointer[censusRecordHolds]

func init() {
	startCensusRecordHooks = startCensusRecordHooksControl
}

func startCensusRecordHooksControl(logger *logging.Logger) censusRecordHooks {
	h := &censusRecordHolds{logger: logger, armed: map[censusRecordHook]chan struct{}{}, held: map[censusRecordHook]chan struct{}{}}
	observedCensusRecordHolds.Store(h)
	return h
}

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

func (h *censusRecordHolds) registrationDecoded()  { h.panicAt(censusHookPanicBeforeStatus) }
func (h *censusRecordHolds) registrationAnswered() { h.panicAt(censusHookPanicAfterCommit) }
func (h *censusRecordHolds) stoppingBeforeRecord() { h.reach(censusHookStoppingBeforeRecord) }
func (h *censusRecordHolds) socketBeforeAttach()   { h.reach(censusHookSocketBeforeAttach) }
func (h *censusRecordHolds) exiting()              { h.reach(censusHookExit) }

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

func censusRecordHookRoutes(mux *http.ServeMux) {
	command := func(do func(holds *censusRecordHolds, hook censusRecordHook, answer func())) http.HandlerFunc {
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
			do(holds, hook, func() {
				time.Sleep(500 * time.Millisecond)
				w.WriteHeader(http.StatusNoContent)
				_ = http.NewResponseController(w).Flush()
			})
		}
	}
	mux.HandleFunc("POST /test/census-record-hooks/{hook}/arm", command(func(holds *censusRecordHolds, hook censusRecordHook, answer func()) {
		holds.arm(hook)
		answer()
	}))
	mux.HandleFunc("POST /test/census-record-hooks/{hook}/release", command(func(holds *censusRecordHolds, hook censusRecordHook, answer func()) {
		if hook == censusHookExit {
			answer()
			holds.release(hook)
			return
		}
		holds.release(hook)
		answer()
	}))
}
