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
	"sync/atomic"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
)

const observationListeningLine = "observation control listening"

const observationEventsWaitMax = 30 * time.Second

var listenerObservation = newObservation()

var observationClock = clocktest.New(time.Now())

var observationTokenClock, observationSocketClock, observationKeptWalksClock *clocktest.Fake

var observedSocketIDs atomic.Uint64

var observationClockMoves sync.Mutex

var observedRuns struct {
	sync.Mutex
	bySession map[string]observedRun
}

type observedRun struct {
	id   string
	ctx  context.Context
	done <-chan struct{}
}

var heldMoves struct {
	sync.Mutex
	bySession map[string][]func()
}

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
	observeBeforePresenceExit = observeBeforePresenceExitControl
	observeBeforeKVLoopsWait = observeBeforeKVLoopsWaitControl
	observeBeforeDrain = observeBeforeDrainControl
	observeLoopPass = observeLoopPassControl
	observeStopAll = observeStopAllControl
	observeGainStart = observeGainStartControl
	presenceClock = presenceClockControl
	keptWalksClock = func() clock.Clock {
		if observationKeptWalksClock == nil {
			return clock.Real()
		}
		return observationKeptWalksClock
	}
	relayTokenNow = func() func() time.Time {
		if observationTokenClock == nil {
			return nil
		}
		return observationTokenClock.Now
	}
	configureRelaySocketObservation = func(s *relaySockets) {
		if observationTokenClock != nil {
			s.now = observationTokenClock.Now
			s.newExpiryTimer = observationTokenClock.NewTimer
			s.clock = observationSocketClock
		}
	}
	newRelaySocketObservation = func(socket *relaySocket) *relaySocketObservation {
		if observationTokenClock == nil {
			return nil
		}
		return &relaySocketObservation{
			point:  observationPoint{SessionID: socket.session, SocketID: observedSocketIDs.Add(1)},
			record: listenerObservation.record,
		}
	}
}

func startObservationControl(lookup func(string) (string, bool), logger *logging.Logger) error {
	if err := initializeObservationClocks(lookup); err != nil {
		return err
	}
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
	_, walksHeld := lookup(observationKeptWalksSetting)
	addr, set := lookup(observationAddrSetting)
	if !set {
		if walksHeld {
			return fmt.Errorf("%s is set and %s is unset, so nothing could move the clock", observationKeptWalksSetting, observationAddrSetting)
		}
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
	if walksHeld {
		observationKeptWalksClock = clocktest.New(time.Now())
	}
	server := &http.Server{Handler: observationRoutes(listenerObservation), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = server.Serve(listener) }()
	logger.Info(observationListeningLine, slog.String("addr", listener.Addr().String()))
	return nil
}

func initializeObservationClocks(lookup func(string) (string, bool)) error {
	origin, set := lookup(observationClockStartSetting)
	switch relayLifecycleBuild {
	case "":
		if set {
			return fmt.Errorf("%s requires main.relayLifecycleBuild=controlled", observationClockStartSetting)
		}
		return nil
	case "controlled":
	default:
		return fmt.Errorf("main.relayLifecycleBuild=%q is not controlled", relayLifecycleBuild)
	}
	if !set {
		return fmt.Errorf("main.relayLifecycleBuild=controlled requires %s", observationClockStartSetting)
	}
	if _, present := lookup(observationAddrSetting); !present {
		return fmt.Errorf("main.relayLifecycleBuild=controlled requires %s", observationAddrSetting)
	}
	at, err := time.Parse(time.RFC3339, origin)
	if err != nil || at.IsZero() || at.Nanosecond() != 0 {
		return fmt.Errorf("%s must be an RFC 3339 whole-second moment", observationClockStartSetting)
	}
	observationTokenClock, observationSocketClock = clocktest.New(at), clocktest.New(at)
	return nil
}

func namedObservationClock(name string) (*clocktest.Fake, error) {
	switch name {
	case "", "presence":
		return observationClock, nil
	case "token-lifecycle":
		if observationTokenClock != nil {
			return observationTokenClock, nil
		}
	case "socket-check":
		if observationSocketClock != nil {
			return observationSocketClock, nil
		}
	case observationKeptWalksClockName:
		if observationKeptWalksClock != nil {
			return observationKeptWalksClock, nil
		}
	}
	return nil, fmt.Errorf("clock %q is not enabled in this observation build", name)
}

func observationStopsWithControl(stopping context.Context) {
	context.AfterFunc(stopping, listenerObservation.stop)
}

func observeSessionConsumersControl(consumers *bus.SessionConsumers) {
	consumers.SetPullObserver(observedPulls{})
}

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

func observeRunStartControl(ctx context.Context, sessionID string, done <-chan struct{}) {
	origin, _ := bus.PullOriginOf(ctx)
	observedRuns.Lock()
	defer observedRuns.Unlock()
	if observedRuns.bySession == nil {
		observedRuns.bySession = map[string]observedRun{}
	}
	observedRuns.bySession[sessionID] = observedRun{id: origin.RunID, ctx: ctx, done: done}
}

func observeRunExitControl(ctx context.Context, cause relayCancelReason) {
	origin, _ := bus.PullOriginOf(ctx)
	listenerObservation.record(observationEvent{Kind: observationRunExit, observationPoint: originPoint(origin), Reason: cause.String()})
}

func latestRun(sessionID string) (observedRun, bool) {
	observedRuns.Lock()
	defer observedRuns.Unlock()
	run, ok := observedRuns.bySession[sessionID]
	return run, ok
}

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

func observeRelayStartBeforeRecordControl(ctx context.Context, point observationPoint) {
	listenerObservation.wait(ctx, barrierRelayStartAfterJudgmentBeforeRecord, point, nil)
}

func observeRegistrationBeforeEntryWriteControl(ctx context.Context, sessionID string) {
	listenerObservation.wait(ctx, barrierRegistrationAfterMarkBeforeEntryWrite, observationPoint{SessionID: sessionID}, nil)
}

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

func observeBeforePresenceExitControl() {
	listenerObservation.wait(context.Background(), barrierPresenceObserverBeforeExit, observationPoint{}, nil)
}

func observeBeforeKVLoopsWaitControl() {
	listenerObservation.record(observationEvent{Kind: observationKVLoopsWait})
}

func observeBeforeDrainControl() {
	listenerObservation.wait(context.Background(), barrierListenerBeforeDrain, observationPoint{}, nil)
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

func presenceClockControl() clock.Clock { return observationClock }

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
	mux.HandleFunc("GET /test/clock", func(w http.ResponseWriter, r *http.Request) {
		selected, err := namedObservationClock(r.URL.Query().Get("name"))
		if err != nil {
			writeObservationError(w, http.StatusBadRequest, err)
			return
		}
		writeObservationClock(w, selected)
	})
	mux.HandleFunc("POST /test/clock", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name    string     `json:"name"`
			Advance string     `json:"advance"`
			Set     *time.Time `json:"set"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeObservationError(w, http.StatusBadRequest, fmt.Errorf("decode the move: %w", err))
			return
		}
		observationClockMoves.Lock()
		defer observationClockMoves.Unlock()
		selected, err := namedObservationClock(body.Name)
		if err != nil {
			writeObservationError(w, http.StatusBadRequest, err)
			return
		}
		switch {
		case body.Advance != "" && body.Set != nil:
			writeObservationError(w, http.StatusBadRequest, errors.New("name advance or set, not both"))
			return
		case body.Set != nil:
			if body.Name == "" {
				selected.Set(*body.Set)
			} else if _, moved := selected.SetWhen(func(now time.Time, _ []time.Time) (time.Time, bool) {
				return *body.Set, !body.Set.Before(now)
			}); !moved {
				writeObservationError(w, http.StatusBadRequest, errors.New("a named clock cannot move backward"))
				return
			}
		case body.Advance != "":
			d, err := time.ParseDuration(body.Advance)
			if err != nil || d < 0 {
				writeObservationError(w, http.StatusBadRequest, fmt.Errorf("advance=%q is no duration of zero or more", body.Advance))
				return
			}
			selected.Advance(d)
		default:
			writeObservationError(w, http.StatusBadRequest, errors.New("name advance or set"))
			return
		}
		writeObservationClock(w, selected)
	})
	return mux
}

func writeObservationClock(w http.ResponseWriter, selected *clocktest.Fake) {
	writeObservationJSON(w, http.StatusOK, map[string]any{"now": selected.Now(), "armed": selected.Armed()})
}

func writeObservationJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeObservationError(w http.ResponseWriter, status int, err error) {
	writeObservationJSON(w, status, map[string]string{"error": err.Error()})
}
