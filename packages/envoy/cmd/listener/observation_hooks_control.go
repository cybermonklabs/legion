//go:build envoy_observation_test

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
)

// The listener's observation build, which only tests build (the tag envoy_observation_test, after
// cmd/cipherd's cipher_test_time_unit): a control server on the loopback address
// ENVOY_OBSERVATION_ADDR names, through which a test holds the listener at each named barrier
// (observation_barriers.go) and releases it, reads the one ordered stream of the barriers' events,
// the relay loop's passes and stops, the gains' starts and every pull request the relays send,
// reads and moves the listener's controlled clock, arms and releases the census records' hooks,
// holds the event Log's writer and closes the socket /v1 is served on (event_log_hooks_control.go).
// Settings, authentication, registration, the NATS connections and metrics run the
// production code in this build as in every other. Events go to the control stream alone, never
// to the log, but the census records' hooks write their steps to the log, beside the records they
// hold (census_record_hooks_control.go). internal/listenertest is the client.
//
// The routes, under /test/:
//
//	POST /test/holds               arm a hold: {"barrier", "session_id", "relay_id", "run_id", "bind_id", "acquisition"}; each
//	                               selector field left out matches every reach, and none set holds the barrier process-wide
//	GET  /test/holds               {"holds": [...]}: every hold armed, with the reaches it holds now
//	POST /test/holds/{id}/release  release a hold: every reach it holds goes on
//	GET  /test/events?after=N&wait=D  {"events": [...]}: the events numbered after N, waiting up to D for one
//	GET  /test/clock               {"now", "armed"}: the controlled clock's present and pending deadlines
//	POST /test/clock               {"advance": D} or {"set": time}: move the controlled clock, then answer as GET does
//	POST /test/census-record-hooks/{hook}/arm      arm a census records' hook for its next reach
//	POST /test/census-record-hooks/{hook}/release  release it: the reach it holds goes on, or it is disarmed
//	POST /test/event-log/hold, /test/event-log/release, /test/v1-socket/close  (eventLogRoutes)

// observationListeningLine is the message of the log line that names the control server's bound
// address, as its addr field, which internal/listenertest reads.
const observationListeningLine = "observation control listening"

// observationEventsWaitMax caps the wait one GET /test/events asks for.
const observationEventsWaitMax = 30 * time.Second

// listenerObservation is the observation build's barriers and control stream.
var listenerObservation = newObservation()

// observationClock is the listener's controlled clock: GET and POST /test/clock read and move it.
// It drives only the presence observer; the API, the NATS deadlines, the pulls and every session's
// timing keep the real clock.
var observationClock = clocktest.New(time.Now())

// observedRuns is each session's latest relay run: its id, context and returned boundary,
// which relay-before-move-heard waits on.
var observedRuns struct {
	sync.Mutex
	bySession map[string]observedRun
}

type observedRun struct {
	id   string
	ctx  context.Context
	done <-chan struct{}
}

// heldMoves is the records of each session the session cache set aside at relay-before-move-heard,
// in the order its watcher delivered them; a session present holds its records while its hold
// stands, and while they apply.
var heldMoves struct {
	sync.Mutex
	bySession map[string][]func()
}

// init installs this build's relay-before-move-heard in the session cache and replaces every
// observation hook's default (observation_hooks.go) with this build's own: a hook left at its
// default would pass its barrier at once and observe nothing.
func init() {
	session.BeforeMoveHeard = beforeMoveHeard
	startObservation = startObservationControl
	observationStopsWith = observationStopsWithControl
	observeSessionConsumers = observeSessionConsumersControl
	observeRunStart = observeRunStartControl
	observeRunExit = observeRunExitControl
	observeRelayBeforeRestart = observeRelayBeforeRestartControl
	observeRelayAfterRestart = observeRelayAfterRestartControl
	observeRelayStartBeforeRecord = observeRelayStartBeforeRecordControl
	observeRegistrationBeforeEntryWrite = observeRegistrationBeforeEntryWriteControl
	observeBindHolderRead = observeBindHolderReadControl
	observeBeforeBind = observeBeforeBindControl
	observeBeforeHealthCheck = observeBeforeHealthCheckControl
	observeBeforeOwnershipDrain = observeBeforeOwnershipDrainControl
	observeLoopPass = observeLoopPassControl
	observeStopAll = observeStopAllControl
	observeGainStart = observeGainStartControl
	presenceClock = presenceClockControl
}

// startObservationControl reads ENVOY_OBSERVATION_HOLD and ENVOY_OBSERVATION_ADDR, arms the holds
// the first names, process-wide, and serves the control server on the loopback address the second
// names, logging the address it bound. Both are read here, before the start reaches any process
// barrier, so a test holds the start without racing it; the first's eventLogWriterHold was taken
// at the event Log's start (observeEventLogStartControl). It refuses an address that is not
// loopback, a hold that names neither a process barrier nor eventLogWriterHold, and holds with no
// address to release them through.
func startObservationControl(lookup func(string) (string, bool), logger *logging.Logger) error {
	value, _ := lookup(observationHoldSetting)
	var holds []string
	held := false
	for _, barrier := range strings.Split(value, ",") {
		if barrier = strings.TrimSpace(barrier); barrier == "" {
			continue
		}
		if barrier == eventLogWriterHold {
			held = true
			continue
		}
		if !processBarrier(barrier) {
			return fmt.Errorf("%s names %q, which is no process barrier: it holds %s, %s, %s and %s",
				observationHoldSetting, barrier, barrierListenerBeforeBind, barrierListenerBeforeHealthCheck, barrierListenerBeforeOwnershipDrain, eventLogWriterHold)
		}
		holds = append(holds, barrier)
	}
	addr, set := lookup(observationAddrSetting)
	if !set {
		if len(holds) > 0 || held {
			return fmt.Errorf("%s names holds and %s is unset, so no control server could release them", observationHoldSetting, observationAddrSetting)
		}
		return nil
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("%s=%q is no host and port: %w", observationAddrSetting, addr, err)
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("%s=%q is not a loopback address: the control server holds and releases the listener's work for any caller, so it binds an address of 127.0.0.0/8 or ::1 alone", observationAddrSetting, addr)
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("%s=%q: %w", observationAddrSetting, addr, err)
	}
	for _, barrier := range holds {
		if _, err := listenerObservation.arm(barrier, observationPoint{}); err != nil {
			return err
		}
	}
	server := &http.Server{Handler: observationRoutes(listenerObservation), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = server.Serve(listener) }()
	logger.Info(observationListeningLine, slog.String("addr", listener.Addr().String()))
	return nil
}

// observationStopsWithControl releases every hold once stopping ends: the listener's stop waits
// on no barrier. The control server keeps serving until the process exits, so a test reads the
// stop's events.
func observationStopsWithControl(stopping context.Context) {
	context.AfterFunc(stopping, listenerObservation.stop)
}

// observeSessionConsumersControl has every pull of consumers hold at relay-before-pull and report
// each request it sends.
func observeSessionConsumersControl(consumers *bus.SessionConsumers) {
	consumers.SetPullObserver(observedPulls{})
}

// observedPulls is the pull observer of the observation build (bus.PullObserver).
type observedPulls struct{}

func (observedPulls) BeforeRequest(ctx context.Context, request bus.PullRequest) {
	listenerObservation.wait(ctx, barrierRelayBeforePull, originPoint(request.Origin), func(event *observationEvent) {
		event.Request = observedRequestOf(request, nil)
	})
}

func (observedPulls) RequestSent(request bus.PullRequest, err error) {
	listenerObservation.record(observationEvent{Kind: observationPullRequest, observationPoint: originPoint(request.Origin), Request: observedRequestOf(request, err)})
}

func originPoint(origin bus.PullOrigin) observationPoint {
	return observationPoint{SessionID: origin.SessionID, RelayID: origin.RelayID, RunID: origin.RunID, BindID: origin.BindID}
}

func observedRequestOf(request bus.PullRequest, err error) *observedPullRequest {
	observed := &observedPullRequest{Consumer: request.Consumer, Inbox: request.Inbox, Ordinal: request.Ordinal, Kind: request.Kind.String()}
	if err != nil {
		observed.Error = err.Error()
	}
	return observed
}

// observeRunStartControl records the run whose context is ctx as sessionID's latest, with its
// returned boundary done and the run id ctx carries (bus.WithPullOrigin, set by sessionRelays.start
// beside its relay's id), which the run's barriers and pull requests name.
func observeRunStartControl(ctx context.Context, sessionID string, done <-chan struct{}) {
	origin, _ := bus.PullOriginOf(ctx)
	observedRuns.Lock()
	defer observedRuns.Unlock()
	if observedRuns.bySession == nil {
		observedRuns.bySession = map[string]observedRun{}
	}
	observedRuns.bySession[sessionID] = observedRun{id: origin.RunID, ctx: ctx, done: done}
}

// observeRunExitControl records that the run finished its relay accounting and exit bookkeeping.
func observeRunExitControl(ctx context.Context, cause relayCancelReason) {
	origin, _ := bus.PullOriginOf(ctx)
	listenerObservation.record(observationEvent{Kind: observationRunExit, observationPoint: originPoint(origin), Reason: cause.String()})
}

// latestRun is sessionID's latest run, and false when no run of it started.
func latestRun(sessionID string) (observedRun, bool) {
	observedRuns.Lock()
	defer observedRuns.Unlock()
	run, ok := observedRuns.bySession[sessionID]
	return run, ok
}

// relayPoint is the point a run's barrier is reached for: its session, and the ids its context
// carries.
func relayPoint(ctx context.Context, sessionID string) observationPoint {
	origin, _ := bus.PullOriginOf(ctx)
	point := originPoint(origin)
	point.SessionID = sessionID
	return point
}

func observeRelayBeforeRestartControl(ctx context.Context, sessionID string) bool {
	return listenerObservation.wait(ctx, barrierRelayBeforeRestart, relayPoint(ctx, sessionID), nil)
}

func observeRelayAfterRestartControl(ctx context.Context, sessionID string, boundary observedBoundary) bool {
	return listenerObservation.wait(ctx, barrierRelayAfterRestartBeforePull, relayPoint(ctx, sessionID), func(event *observationEvent) {
		event.Boundary = &boundary
	})
}

// observeRelayStartBeforeRecordControl holds a gain's relay start at
// relay-start-after-judgment-before-record, for point, on ctx, the relays' own context, which the
// listener's stop ends: never the run's, so a record held here outlives its run's cancellation.
func observeRelayStartBeforeRecordControl(ctx context.Context, point observationPoint) {
	listenerObservation.wait(ctx, barrierRelayStartAfterJudgmentBeforeRecord, point, nil)
}

// observeRegistrationBeforeEntryWriteControl holds a pass of sessionID's registration at
// registration-after-mark-before-entry-write, on ctx, the registration's own context.
func observeRegistrationBeforeEntryWriteControl(ctx context.Context, sessionID string) {
	listenerObservation.wait(ctx, barrierRegistrationAfterMarkBeforeEntryWrite, observationPoint{SessionID: sessionID}, nil)
}

// observeBindHolderReadControl records a holder read while its epoch's lock is held, before a
// mark can snapshot the new epoch. A test that reads the stream after a registration's answer can
// therefore wait for a holder read after that answer rather than reuse an earlier read of the
// acquisition.
func observeBindHolderReadControl(acquisition uint64) {
	listenerObservation.record(observationEvent{Kind: observationBindHolderRead, observationPoint: observationPoint{Acquisition: acquisition}})
}

func observeBeforeBindControl(ctx context.Context) {
	listenerObservation.wait(ctx, barrierListenerBeforeBind, observationPoint{}, nil)
}

func observeBeforeHealthCheckControl(ctx context.Context) {
	listenerObservation.wait(ctx, barrierListenerBeforeHealthCheck, observationPoint{}, nil)
}

func observeBeforeOwnershipDrainControl(ctx context.Context) {
	listenerObservation.wait(ctx, barrierListenerBeforeOwnershipDrain, observationPoint{}, nil)
}

func observeLoopPassControl(owned bool) {
	listenerObservation.record(observationEvent{Kind: observationLoopPass, Owned: &owned})
}

func observeStopAllControl(reason relayCancelReason) {
	listenerObservation.record(observationEvent{Kind: observationStopAll, Reason: reason.String()})
}

func observeGainStartControl(sessions int) {
	listenerObservation.record(observationEvent{Kind: observationGainStart, Sessions: &sessions})
}

// presenceClockControl is the clock the presence observer's cycles run on: the controlled clock,
// which a test moves through POST /test/clock to step a cycle.
func presenceClockControl() clock.Clock { return observationClock }

// beforeMoveHeard is the session cache's relay-before-move-heard (session.BeforeMoveHeard): a
// record of a session a hold catches, and every later record of that session, wait unapplied; a
// goroutine of the hold applies them, in the order the watcher delivered them, at the hold's
// release, the listener's stop, or the end of the session's latest run, whichever comes first. The
// watcher's goroutine never waits here.
func beforeMoveHeard(sessionID string, apply func()) bool {
	heldMoves.Lock()
	if queue, held := heldMoves.bySession[sessionID]; held {
		heldMoves.bySession[sessionID] = append(queue, apply)
		heldMoves.Unlock()
		return true
	}
	heldMoves.Unlock()
	run, _ := latestRun(sessionID)
	reach := listenerObservation.reach(barrierRelayBeforeMoveHeard, observationPoint{SessionID: sessionID, RunID: run.id}, nil)
	if reach == nil {
		return false
	}
	heldMoves.Lock()
	if heldMoves.bySession == nil {
		heldMoves.bySession = map[string][]func(){}
	}
	heldMoves.bySession[sessionID] = []func(){apply}
	heldMoves.Unlock()
	go func() {
		reach.end(awaitMoveRelease(reach, sessionID))
		for {
			heldMoves.Lock()
			queue := heldMoves.bySession[sessionID]
			if len(queue) == 0 {
				delete(heldMoves.bySession, sessionID)
				heldMoves.Unlock()
				return
			}
			heldMoves.bySession[sessionID] = nil
			heldMoves.Unlock()
			for _, apply := range queue {
				apply()
			}
		}
	}()
	return true
}

// awaitMoveRelease waits until reach is released, and reports true, or until the session's latest
// run ends with no later run started, and reports false. A session with no run waits for the
// release alone.
func awaitMoveRelease(reach *observationReach, sessionID string) bool {
	for {
		run, ok := latestRun(sessionID)
		var canceled, returned <-chan struct{}
		if ok {
			canceled, returned = run.ctx.Done(), run.done
		}
		select {
		case <-reach.released():
			return true
		case <-canceled:
		case <-returned:
		}
		if later, _ := latestRun(sessionID); later.id == run.id {
			return false
		}
	}
}

// observationRoutes is the control server's handler over o.
func observationRoutes(o *observation) http.Handler {
	mux := http.NewServeMux()
	censusRecordHookRoutes(mux)
	eventLogRoutes(mux)
	mux.HandleFunc("POST /test/holds", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Barrier string `json:"barrier"`
			observationPoint
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeObservationError(w, http.StatusBadRequest, fmt.Errorf("decode the hold: %w", err))
			return
		}
		hold, err := o.arm(body.Barrier, body.observationPoint)
		switch {
		case errors.Is(err, errObservationStopped):
			writeObservationError(w, http.StatusConflict, err)
		case err != nil:
			writeObservationError(w, http.StatusBadRequest, err)
		default:
			writeObservationJSON(w, http.StatusCreated, hold)
		}
	})
	mux.HandleFunc("GET /test/holds", func(w http.ResponseWriter, _ *http.Request) {
		writeObservationJSON(w, http.StatusOK, map[string]any{"holds": o.list()})
	})
	mux.HandleFunc("POST /test/holds/{id}/release", func(w http.ResponseWriter, r *http.Request) {
		if err := o.release(r.PathValue("id")); err != nil {
			writeObservationError(w, http.StatusNotFound, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /test/events", func(w http.ResponseWriter, r *http.Request) {
		var after uint64
		if value := r.URL.Query().Get("after"); value != "" {
			parsed, err := strconv.ParseUint(value, 10, 64)
			if err != nil {
				writeObservationError(w, http.StatusBadRequest, fmt.Errorf("after=%q is no event number: %w", value, err))
				return
			}
			after = parsed
		}
		var wait time.Duration
		if value := r.URL.Query().Get("wait"); value != "" {
			parsed, err := time.ParseDuration(value)
			if err != nil {
				writeObservationError(w, http.StatusBadRequest, fmt.Errorf("wait=%q is no duration: %w", value, err))
				return
			}
			wait = min(parsed, observationEventsWaitMax)
		}
		events, appended := o.eventsAfter(after)
		if len(events) == 0 && wait > 0 {
			timer := time.NewTimer(wait)
			defer timer.Stop()
			select {
			case <-appended:
				events, _ = o.eventsAfter(after)
			case <-timer.C:
			case <-r.Context().Done():
				return
			}
		}
		if events == nil {
			events = []observationEvent{}
		}
		writeObservationJSON(w, http.StatusOK, map[string]any{"events": events})
	})
	mux.HandleFunc("GET /test/clock", func(w http.ResponseWriter, _ *http.Request) {
		writeObservationClock(w)
	})
	mux.HandleFunc("POST /test/clock", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Advance string     `json:"advance"`
			Set     *time.Time `json:"set"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeObservationError(w, http.StatusBadRequest, fmt.Errorf("decode the move: %w", err))
			return
		}
		switch {
		case body.Advance != "" && body.Set != nil:
			writeObservationError(w, http.StatusBadRequest, errors.New("name advance or set, not both"))
			return
		case body.Set != nil:
			observationClock.Set(*body.Set)
		case body.Advance != "":
			d, err := time.ParseDuration(body.Advance)
			if err != nil || d < 0 {
				writeObservationError(w, http.StatusBadRequest, fmt.Errorf("advance=%q is no duration of zero or more", body.Advance))
				return
			}
			observationClock.Advance(d)
		default:
			writeObservationError(w, http.StatusBadRequest, errors.New("name advance or set"))
			return
		}
		writeObservationClock(w)
	})
	return mux
}

func writeObservationClock(w http.ResponseWriter) {
	writeObservationJSON(w, http.StatusOK, map[string]any{"now": observationClock.Now(), "armed": observationClock.Armed()})
}

func writeObservationJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeObservationError(w http.ResponseWriter, status int, err error) {
	writeObservationJSON(w, status, map[string]string{"error": err.Error()})
}
