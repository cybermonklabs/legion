//go:build envoy_observation_test

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/censusstate"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
)

// The listener's observation build, which only tests build (the tag envoy_observation_test, after
// cmd/cipherd's cipher_test_time_unit): a control server on the loopback address
// ENVOY_OBSERVATION_ADDR names, through which a test holds the listener at each named barrier
// (observation_barriers.go) and releases it, reads the one ordered stream of the barriers' events,
// the relay loop's passes and stops, the gains' starts, every pull request the relays send and
// every batch the census settled, reads the census record the listener serves, and reads and moves
// the listener's observation clocks. It also arms relay-before-first-start by session id
// (gateRelayBeforeFirstStart) and serves recipient-row-observed, a read-only report of a session's
// cached interest row as delivery judges it. Settings, authentication, registration, the NATS
// connections and metrics run the production code in this build as in every other. Events go to
// the control stream alone, never to the log; the one line the gate adds is its audit at the
// relays' stop (auditStartGate). internal/listenertest is the client.
//
// The routes, under /test/:
//
//	POST /test/holds               arm a hold: {"barrier", "session_id", "relay_id", "run_id", "bind_id", "acquisition"}; each
//	                               selector field left out matches every reach, and none set holds the barrier process-wide
//	GET  /test/holds               {"holds": [...]}: every hold armed, with the reaches it holds now
//	POST /test/holds/{id}/release  release a hold: every reach it holds goes on
//	GET  /test/events?after=N&wait=D  {"events": [...]}: the events numbered after N, waiting up to D for one
//	GET  /test/clock               {"now", "armed"}: the presence/census clock and its controlled deadlines, if any
//	POST /test/clock               {"advance": D} or {"set": time}: move the controlled clock; native mode refuses changes
//	GET  /test/census              the census record the listener serves now: {"served", "epoch", "bucket", "record"}
//	GET  /test/metric-clock        {"now"}: the independent metric-freshness clock
//	POST /test/metric-clock        {"advance": D}: advance metric freshness only; native mode refuses changes
//	POST /test/binding-probe       run the production durable probe; events report raw reads and its health return
//	POST /test/gates/relay-before-first-start          {"session_ids": [...]}: hold every new relay of each; 201
//	                                                   {"gate", "instance", "process_id", "session_ids", "count"}: every
//	                                                   session held now; process_id is the relay log records' process id
//	GET  /test/gates/relay-before-first-start          {"gate", "instance", "process_id", "holds": [...]}: each held session's
//	                                                   "engaged", "first_attempt", "attempts" and "discarded"
//	POST /test/gates/relay-before-first-start/discard  mark every held session discarded, still refused; answers as GET does
//	GET  /test/recipient-row-observed?session_id=S&subject=T  the cached row of S, its hash, its known-session topics,
//	                                                   its consumer filter and, for subject T, the recipient judgment

// observationListeningLine is the message of the log line that names the control server's bound
// address, as its addr field, which internal/listenertest reads.
const observationListeningLine = "observation control listening"

// observationEventsWaitMax caps the wait one GET /test/events asks for.
const observationEventsWaitMax = 30 * time.Second

// listenerObservation is the observation build's barriers and control stream.
var listenerObservation = newObservation()

var observationClock = clocktest.New(time.Now())
var observationNativeClock bool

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

// observedCensusStore is the listener's census store (observeCensusStore), whose snapshot GET
// /test/census reports; nil on a listener that runs none.
var observedCensusStore atomic.Pointer[censusstate.Store]

// observationLogger is the listener's logger, which the gate's audit writes on (auditStartGate);
// nil on a listener that serves no control server, which no test can arm.
var observationLogger atomic.Pointer[logging.Logger]

// observationProcess is the process's identity (startObservationControl), whose lifetime the relay
// log records name as their process id (newRelayLog) and the gate's answers and audit name too
// (observationProcessID).
var observationProcess atomic.Pointer[metrics.ProcessIdentity]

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
	observeRelayAfterExitBeforeDone = observeRelayAfterExitBeforeDoneControl
	observeRelayBeforeRestart = observeRelayBeforeRestartControl
	observeRelayAfterRestart = observeRelayAfterRestartControl
	observeRelayStartBeforeRecord = observeRelayStartBeforeRecordControl
	observeRegistrationBeforeEntryWrite = observeRegistrationBeforeEntryWriteControl
	observeRegistrationBeforeConfirm = observeRegistrationBeforeConfirmControl
	observeRelayBeforeFirstStart = listenerObservation.holdStart
	observeBindHolderRead = observeBindHolderReadControl
	observeBeforeBind = observeBeforeBindControl
	observeBeforeHealthCheck = observeBeforeHealthCheckControl
	observeBeforeOwnershipDrain = observeBeforeOwnershipDrainControl
	observeLoopPass = observeLoopPassControl
	observeStopAll = observeStopAllControl
	observeGainStart = observeGainStartControl
	presenceClock = presenceClockControl
	observeCensus = observeCensusControl
	observeFloor = observeFloorControl
	observeCensusStore = observeCensusStoreControl
	censusListClock = censusListClockControl
	bindingMetricClock = bindingMetricClockControl
	observeBindingReadSettled = observeBindingReadSettledControl
	bindingReadGeneration = bindingReadGenerationControl
	observeBindingProbe = observeBindingProbeControl
	observePublicationFixtures = observePublicationFixturesControl
	observePublicationContext = observePublicationContextControl
}

// startObservationControl reads ENVOY_OBSERVATION_HOLD and ENVOY_OBSERVATION_ADDR, arms the holds
// the first names, process-wide, and serves the control server on the loopback address the second
// names, logging the address it bound. Both are read here, before the start reaches any process
// barrier, so a test holds the start without racing it. It refuses an address that is not loopback,
// a hold that names no process barrier, and holds with no address to release them through. It
// keeps process, the process's identity, for the gate's answers.
func startObservationControl(lookup func(string) (string, bool), logger *logging.Logger, process *metrics.ProcessIdentity) error {
	value, clockSet := lookup(observationClockSetting)
	if clockSet && value != "native" {
		return fmt.Errorf("%s=%q is not supported. Use native or unset %s for controlled clocks", observationClockSetting, value, observationClockSetting)
	}
	observationNativeClock = clockSet
	observationProcess.Store(process)
	value, _ = lookup(observationHoldSetting)
	var holds []string
	for _, barrier := range strings.Split(value, ",") {
		if barrier = strings.TrimSpace(barrier); barrier == "" {
			continue
		}
		if !processBarrier(barrier) {
			return fmt.Errorf("%s names %q, which is no process barrier: it holds %s, %s, %s and %s",
				observationHoldSetting, barrier, barrierListenerBeforeBind, barrierListenerBeforeHealthCheck, barrierListenerBeforeOwnershipDrain, barrierCensusBeforeFetch)
		}
		holds = append(holds, barrier)
	}
	addr, set := lookup(observationAddrSetting)
	if !set {
		if len(holds) > 0 {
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
	startAPIObservation()
	observationLogger.Store(logger)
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

// observeRelayAfterExitBeforeDoneControl holds sessionID's run at relay-after-exit-before-done, on
// ctx, the run's context, after it marked itself returning and before its done channel closes.
func observeRelayAfterExitBeforeDoneControl(ctx context.Context, sessionID string) {
	listenerObservation.wait(ctx, barrierRelayAfterExitBeforeDone, relayPoint(ctx, sessionID), nil)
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

// observeRegistrationBeforeConfirmControl holds sessionID's registration at
// registration-before-confirm, on ctx, the confirm's context, which keeps the registration's
// deadline and not its client's cancel.
func observeRegistrationBeforeConfirmControl(ctx context.Context, sessionID string) {
	listenerObservation.wait(ctx, barrierRegistrationBeforeConfirm, observationPoint{SessionID: sessionID}, nil)
}

// observeBindHolderReadControl records a holder read while its epoch's lock is held, before a
// mark can snapshot the new epoch. A test that reads the stream after a registration's answer can
// therefore wait for a holder read after that answer rather than reuse an earlier read of the
// acquisition.
func observeBindHolderReadControl(acquisition uint64) {
	listenerObservation.record(observationEvent{Kind: observationBindHolderRead, observationPoint: observationPoint{Acquisition: acquisition}})
}

func observeBeforeBindControl(ctx context.Context) {
	observeAPIEvent(bus.APIObservation{Boundary: barrierAPIStartupComplete})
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

// observeStopAllControl records the stop-all event. The relay loop's stopAll for the listener's
// stop is its last act, after which no relay starts, so it writes the gate's audit too.
func observeStopAllControl(reason relayCancelReason) {
	listenerObservation.record(observationEvent{Kind: observationStopAll, Reason: reason.String()})
	if reason == relayCancelListenerStopping {
		auditStartGate()
	}
}

// auditStartGate writes the audit of relay-before-first-start once the relay loop stopped for the
// listener's stop, where the gate held any session: one INFO line naming the gate, the listener's
// instance and process id, every session it held, all discarded now, and those an attempt met. It
// is no relay log record, and a listener whose gate held no session writes none.
func auditStartGate() {
	holds := listenerObservation.auditStarts()
	logger := observationLogger.Load()
	if len(holds) == 0 || logger == nil {
		return
	}
	discarded := make([]string, 0, len(holds))
	engaged := []string{}
	for _, hold := range holds {
		discarded = append(discarded, hold.SessionID)
		if hold.Engaged {
			engaged = append(engaged, hold.SessionID)
		}
	}
	logger.Info(startGateAuditLine, slog.String("gate", gateRelayBeforeFirstStart), slog.String("instance", observationInstance()),
		slog.String("process_id", observationProcessID()), slog.Any("discarded", discarded), slog.Any("engaged", engaged))
}

// observationInstance is the listener's instance id (listenerInstance), which names the process
// generation a gate's answers and audit come from; the start already refused a listener that has
// none.
func observationInstance() string {
	instance, _ := listenerInstance()
	return instance
}

// observationProcessID is the process id the relay log records of this process carry: the
// lifetime of its identity, read as newRelayLog reads it, "" before the start kept one.
func observationProcessID() string {
	process := observationProcess.Load()
	if process == nil {
		return ""
	}
	return process.Snapshot().Lifetime()
}

func observeGainStartControl(sessions int) {
	listenerObservation.record(observationEvent{Kind: observationGainStart, Sessions: &sessions})
}

// observeCensusControl is the census at boundary, reporting census: census-batch-settled is recorded and
// never held; each of the census's barriers waits on ctx while a hold catches it, and
// census-before-fetch and census-after-start, reached with no hold, record a passed event.
func observeCensusControl(ctx context.Context, boundary string, census observedCensus) {
	describe := func(event *observationEvent) { event.Census = &census }
	switch boundary {
	case observationCensusBatchSettled:
		listenerObservation.record(observationEvent{Kind: observationCensusBatchSettled, Census: &census})
	case barrierCensusBeforeFetch, barrierCensusAfterStart:
		if !listenerObservation.wait(ctx, boundary, observationPoint{}, describe) {
			listenerObservation.record(observationEvent{Kind: observationPassed, Barrier: boundary, Census: &census})
		}
	default:
		listenerObservation.wait(ctx, boundary, observationPoint{}, describe)
	}
}

// observeFloorControl is the floor counting at one of its commit's boundaries, reporting floor: each waits
// on ctx while a hold catches it, and records a passed event when none does, so a test sees every
// commit of the floor checkpoint the listener made and published.
func observeFloorControl(ctx context.Context, boundary string, floor observedFloor) {
	describe := func(event *observationEvent) { event.Floor = &floor }
	if !listenerObservation.wait(ctx, boundary, observationPoint{}, describe) {
		listenerObservation.record(observationEvent{Kind: observationPassed, Barrier: boundary, Floor: &floor})
	}
}

// observeCensusStoreControl names store as the census store whose record GET /test/census reports.
func observeCensusStoreControl(store *censusstate.Store) {
	observedCensusStore.Store(store)
}

// observedCensusRecord is the census record the listener serves, as GET /test/census reports it
// from the census store's snapshot (censusstate.Store.Snapshot), with no request: Served says the
// store serves a snapshot now, Epoch and Bucket name the bucket incarnation the snapshot was read
// from, as the store's watcher counts them and by the creation time of its stream, and Record is
// the census record that incarnation holds, nil where it holds none.
type observedCensusRecord struct {
	Served bool              `json:"served"`
	Epoch  uint64            `json:"epoch,omitempty"`
	Bucket *time.Time        `json:"bucket,omitempty"`
	Record *observedFrontier `json:"record,omitempty"`
}

// observedFrontier is a census record as observedCensusRecord carries it (censusstate.Frontier),
// with the revision it is stored at.
type observedFrontier struct {
	Revision          uint64    `json:"revision"`
	Nonce             string    `json:"nonce"`
	Stream            string    `json:"stream"`
	BaselineSequence  uint64    `json:"baseline_sequence"`
	BaselineWrittenAt time.Time `json:"baseline_written_at"`
	Frontier          uint64    `json:"frontier"`
	Awaited           []uint64  `json:"awaited"`
	Uncounted         uint64    `json:"uncounted"`
}

// servedCensusRecord is the census record the listener serves now (observedCensusRecord).
func servedCensusRecord() observedCensusRecord {
	snapshot, ok := observedCensusStore.Load().Snapshot()
	if !ok {
		return observedCensusRecord{}
	}
	served := observedCensusRecord{Served: true, Epoch: snapshot.Epoch, Bucket: &snapshot.Bucket}
	if committed := snapshot.Frontier; committed != nil {
		record := committed.Frontier
		served.Record = &observedFrontier{
			Revision: committed.Revision, Nonce: record.Nonce, Stream: record.Stream,
			BaselineSequence: record.BaselineSequence, BaselineWrittenAt: record.BaselineWrittenAt,
			Frontier: record.Frontier, Awaited: append([]uint64{}, record.Awaited...), Uncounted: record.Uncounted,
		}
	}
	return served
}

func presenceClockControl() clock.Clock {
	if observationNativeClock {
		return clock.Real()
	}
	return observationClock
}

func censusListClockControl() clock.Clock {
	if observationNativeClock {
		return clock.Real()
	}
	return observationClock
}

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
	apiObservationRoutes(mux)
	bindingObservationRoutes(mux)
	publicationObservationRoutes(mux)
	startGateObservationRoutes(mux, o)
	recipientRowObservationRoutes(mux)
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
		if observationNativeClock {
			writeObservationError(w, http.StatusConflict, fmt.Errorf("%s=native refuses clock changes", observationClockSetting))
			return
		}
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
	mux.HandleFunc("GET /test/census", func(w http.ResponseWriter, _ *http.Request) {
		writeObservationJSON(w, http.StatusOK, servedCensusRecord())
	})
	return mux
}

func writeObservationClock(w http.ResponseWriter) {
	var armed []time.Time
	if !observationNativeClock {
		armed = observationClock.Armed()
	}
	writeObservationJSON(w, http.StatusOK, map[string]any{"now": presenceClock().Now(), "armed": armed})
}

func writeObservationJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeObservationError(w http.ResponseWriter, status int, err error) {
	writeObservationJSON(w, status, map[string]string{"error": err.Error()})
}

// This clock is independent of the presence/list clock and every delivery/probe deadline.
var observationMetricClock = clocktest.New(time.Now())
var observationBindingProbe atomic.Pointer[func() error]

func bindingMetricClockControl() clock.Clock {
	if observationNativeClock {
		return clock.Real()
	}
	return observationMetricClock
}

// bindingReadGenerationControl names the binding generation a read began on: the bind id of the
// latest successful bind then, the id the bind's relay log record carries, new at each bind. It
// reads the immutable bind evidence and changes nothing.
func bindingReadGenerationControl(binding *bindEvidence) string {
	if binding == nil {
		return ""
	}
	return binding.bindID
}

func observeBindingReadSettledControl(report observedBindingEvidence, err error) {
	if err != nil {
		report.Error = err.Error()
	}
	listenerObservation.record(observationEvent{Kind: observationBindingReadSettled, Binding: &report})
}

func observeBindingProbeControl(probe func() error) { observationBindingProbe.Store(&probe) }

func bindingObservationRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /test/metric-clock", func(w http.ResponseWriter, _ *http.Request) {
		writeObservationJSON(w, http.StatusOK, map[string]any{"now": bindingMetricClock().Now()})
	})
	mux.HandleFunc("POST /test/metric-clock", func(w http.ResponseWriter, r *http.Request) {
		if observationNativeClock {
			writeObservationError(w, http.StatusConflict, fmt.Errorf("%s=native refuses clock changes", observationClockSetting))
			return
		}
		var body struct {
			Advance string `json:"advance"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeObservationError(w, http.StatusBadRequest, err)
			return
		}
		d, err := time.ParseDuration(body.Advance)
		if err != nil || d < 0 {
			writeObservationError(w, http.StatusBadRequest, errors.New("advance must be a nonnegative duration"))
			return
		}
		observationMetricClock.Advance(d)
		writeObservationJSON(w, http.StatusOK, map[string]any{"now": bindingMetricClock().Now()})
	})
	mux.HandleFunc("POST /test/binding-probe", func(w http.ResponseWriter, _ *http.Request) {
		probe := observationBindingProbe.Load()
		if probe == nil {
			writeObservationError(w, http.StatusServiceUnavailable, errors.New("the binding probe is not installed yet"))
			return
		}
		go func() {
			report := observedBindingEvidence{}
			if err := (*probe)(); err != nil {
				report.Error = err.Error()
			}
			listenerObservation.record(observationEvent{Kind: observationBindingProbeReturned, Binding: &report})
		}()
		w.WriteHeader(http.StatusAccepted)
	})
}

// observedStartArm is relay-before-first-start's answer to an arm: the listener's instance, which
// names its process generation, the process id its relay log records carry, and every session the
// gate holds now, sorted, with their count.
type observedStartArm struct {
	Gate       string   `json:"gate"`
	Instance   string   `json:"instance"`
	ProcessID  string   `json:"process_id"`
	SessionIDs []string `json:"session_ids"`
	Count      int      `json:"count"`
}

// observedStartGate is relay-before-first-start's report, which a discard answers too: the
// listener's instance and process id, as an arm's answer names them, and every session the gate
// holds, sorted by id.
type observedStartGate struct {
	Gate      string              `json:"gate"`
	Instance  string              `json:"instance"`
	ProcessID string              `json:"process_id"`
	Holds     []observedStartHold `json:"holds"`
}

// startGateObservationRoutes serves relay-before-first-start's arm, report and discard over o.
func startGateObservationRoutes(mux *http.ServeMux, o *observation) {
	const path = "/test/gates/" + gateRelayBeforeFirstStart
	report := func(w http.ResponseWriter, holds []observedStartHold) {
		writeObservationJSON(w, http.StatusOK, observedStartGate{Gate: gateRelayBeforeFirstStart, Instance: observationInstance(), ProcessID: observationProcessID(), Holds: holds})
	}
	mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			SessionIDs []string `json:"session_ids"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeObservationError(w, http.StatusBadRequest, fmt.Errorf("decode the sessions to hold: %w", err))
			return
		}
		held, err := o.armStarts(body.SessionIDs)
		switch {
		case errors.Is(err, errObservationStopped):
			writeObservationError(w, http.StatusConflict, err)
		case err != nil:
			writeObservationError(w, http.StatusBadRequest, err)
		default:
			writeObservationJSON(w, http.StatusCreated, observedStartArm{Gate: gateRelayBeforeFirstStart, Instance: observationInstance(), ProcessID: observationProcessID(), SessionIDs: held, Count: len(held)})
		}
	})
	mux.HandleFunc("GET "+path, func(w http.ResponseWriter, _ *http.Request) {
		report(w, o.startHolds())
	})
	mux.HandleFunc("POST "+path+"/discard", func(w http.ResponseWriter, _ *http.Request) {
		report(w, o.discardStarts())
	})
}

// observedRecipientRow is recipient-row-observed: what the listener holds of a session's interest
// row and how delivery judges it, read from memory but for the claims of the controller lanes the
// judgment reads (store.Registry.ReadLaneHolders), and changing nothing. Row is the interest
// copy's cached row (store.Registry.Cached), nil where it holds none, and RowSHA256 the hex SHA-256
// of that row as encoding/json writes a store.Interest, which a test that stored the row compares
// with its own. Known and KnownTopics are the known-session record's (session.KnownSessions.Get).
// Filter is the consumer filter delivery builds from the cached row's topics, by storedRowFilter's
// judgment (store.LaneHolders.Keeps, then sessionFilter), and LeftOut the topics that filter leaves
// out by its fourth or fifth kind; neither is logged nor counted, as a read of a row into a
// consumer's filter is. For a subject, RowKeeps and KnownKeeps are recipientJudgment.keeps over the
// row's and the record's topics, and Counted says whether the recipient walk of the census and the
// publish count (recipientJudgment.eachRecipient) visits the session.
type observedRecipientRow struct {
	SessionID   string          `json:"session_id"`
	Subject     string          `json:"subject,omitempty"`
	Row         *store.Interest `json:"row,omitempty"`
	RowSHA256   string          `json:"row_sha256,omitempty"`
	Known       bool            `json:"known"`
	KnownTopics []string        `json:"known_topics,omitempty"`
	Filter      []string        `json:"filter"`
	LeftOut     []string        `json:"left_out"`
	RowKeeps    *bool           `json:"row_keeps,omitempty"`
	KnownKeeps  *bool           `json:"known_keeps,omitempty"`
	Counted     *bool           `json:"counted,omitempty"`
}

// recipientRowObservationRoutes serves recipient-row-observed, from the listener's stores once its
// routes are ready (observePublicationFixturesControl). It holds no lock of the control server
// across its reads.
func recipientRowObservationRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /test/recipient-row-observed", func(w http.ResponseWriter, r *http.Request) {
		sessionID, subject := r.URL.Query().Get("session_id"), r.URL.Query().Get("subject")
		if sessionID == "" {
			writeObservationError(w, http.StatusBadRequest, errors.New("name the session by session_id"))
			return
		}
		d := observedPublicationReady.Load()
		if d == nil {
			writeObservationError(w, http.StatusConflict, errors.New("the listener's stores are not ready"))
			return
		}
		ctx, cancel := clock.WithShownTimeout(d.clk(), r.Context(), listenerSendRequestBudget)
		defer cancel()
		report, err := observedRecipientRowOf(ctx, d, sessionID, subject)
		if err != nil {
			writeObservationError(w, http.StatusServiceUnavailable, err)
			return
		}
		writeObservationJSON(w, http.StatusOK, report)
	})
}

// observedRecipientRowOf is sessionID's recipient-row-observed on d, judged for subject where it is
// not empty (observedRecipientRow).
func observedRecipientRowOf(ctx context.Context, d *listenerDeps, sessionID, subject string) (observedRecipientRow, error) {
	report := observedRecipientRow{SessionID: sessionID, Subject: subject, LeftOut: []string{}}
	var topics []string
	if row, cached := d.registry.Cached(sessionID); cached {
		encoded, err := json.Marshal(row)
		if err != nil {
			return report, fmt.Errorf("encode %s's cached row: %w", sessionID, err)
		}
		sum := sha256.Sum256(encoded)
		report.Row, report.RowSHA256, topics = &row, hex.EncodeToString(sum[:]), row.Topics
	}
	record, known := d.known.Get(sessionID)
	if known {
		report.Known, report.KnownTopics = true, record.Topics
	}
	holders, err := d.registry.ReadLaneHolders(ctx, topics)
	if err != nil {
		return report, fmt.Errorf("read the claims of the lanes %s's row names: %w", sessionID, err)
	}
	kept := slices.DeleteFunc(slices.Clone(topics), func(topic string) bool { return !holders.Keeps(sessionID, topic) })
	filter, leftOut := sessionFilter(sessionID, kept)
	report.Filter = filter
	for _, left := range leftOut {
		report.LeftOut = append(report.LeftOut, left.topic)
	}
	if subject == "" {
		return report, nil
	}
	var laneHolders store.LaneHolders
	if _, lane := bus.ControllerNoticeRole(subject); lane {
		if laneHolders, err = d.registry.ReadLaneHolders(ctx, []string{subject}); err != nil {
			return report, fmt.Errorf("read the claim of the lane %s: %w", subject, err)
		}
	}
	judgment := newRecipientJudgment(subject, laneHolders)
	rowKeeps := report.Row != nil && judgment.keeps(sessionID, topics)
	knownKeeps := known && judgment.keeps(sessionID, record.Topics)
	counted := judgment.eachRecipient(d, func(candidate string) bool { return candidate != sessionID }, nil) == 1
	report.RowKeeps, report.KnownKeeps, report.Counted = &rowKeeps, &knownKeeps, &counted
	return report, nil
}
