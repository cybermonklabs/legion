package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

// The barriers of the listener's observation build: points in the listener's own code where a test
// holds the process, or one session's relay, until it releases them, through the control server of
// that build (observation_hooks_control.go, built with the tag envoy_observation_test). Every other
// build passes each point at once (observation_hooks.go). The names are what a test arms a hold by
// (internal/listenertest), and what the control stream's events name.
const (
	// barrierRelayBeforeRestart: in sessionRelays.restart, before the consumer's start call
	// (KeepListed or RestartAtFloor), holding no session lock and no restart turn. It waits on
	// the run's context.
	barrierRelayBeforeRestart = "relay-before-restart"
	// barrierRelayAfterRestartBeforePull: after the start kept or recreated the consumer and its
	// filter settled, before the run's Pull, with the session's lock released; its reached event
	// reports the boundary the start read (observedBoundary). It waits on the run's context.
	barrierRelayAfterRestartBeforePull = "relay-after-restart-before-pull"
	// barrierRelayBeforePull: before each pull request the run's pull sends, the first Pull
	// sends and every renewal Next sends (bus.PullObserver.BeforeRequest), under the context of
	// the call that sends it, before the pull reads that context: a hold that ends by the run's
	// cancellation sends no request.
	barrierRelayBeforePull = "relay-before-pull"
	// barrierRelayBeforeMoveHeard: in the session cache, before it applies a record of the session
	// its watcher delivered (session.BeforeMoveHeard): the record, and the session's records after
	// it, wait unapplied while every other session's apply, and apply at the release, or when the
	// session's latest run ends. Neither the watcher's goroutine nor the registry's lock waits.
	barrierRelayBeforeMoveHeard = "relay-before-move-heard"
	// barrierListenerBeforeBind: after /v1 opens and before the first attempt to bind the
	// machine's durable, and before a rebuild's attempt once the health probe found the binding
	// lost. It waits on the listener's stopping context.
	barrierListenerBeforeBind = "listener-before-bind"
	// barrierListenerBeforeHealthCheck: before each tick of the self-health monitor, which reads
	// the copied buckets (checkMonitoredBuckets) and then probes (checkSelfHealth). It waits on
	// the listener's stopping context.
	barrierListenerBeforeHealthCheck = "listener-before-health-check"
	// barrierListenerBeforeOwnershipDrain: in the relay loop, after a wake and before the loop
	// takes its batch of events or reads ownership, holding no mutex, so the real callers of
	// setOwned run while it holds. Its released event is the loop's release. It waits on the
	// listener's stopping context.
	barrierListenerBeforeOwnershipDrain = "listener-before-ownership-drain"
	// barrierRelayStartAfterJudgmentBeforeRecord: after a gain's relay start has judged its move
	// and captured its record, before it writes the record. A hold selects it by session and
	// acquisition ordinal, or by bind id where the test knows one, and its reached event names
	// the bind id the record carries. It waits on the listener's stopping context, never the
	// run's, so a record delayed here survives its run's cancellation.
	barrierRelayStartAfterJudgmentBeforeRecord = "relay-start-after-judgment-before-record"
	// barrierCensusBeforeFetch: in the census's batch loop, before each fetch of the census
	// durable, between two batches. It waits on the census's own context, which the store's
	// retirement ends. Reached with no hold, it records a passed event.
	barrierCensusBeforeFetch = "census-before-fetch"
	// barrierCensusBeforeCommit: the census has counted a batch in its series and has neither
	// recorded nor acknowledged it. It waits on the census's own context.
	barrierCensusBeforeCommit = "census-before-commit"
	// barrierCensusAfterCommit: the batch is recorded in the census record and not yet
	// acknowledged. It waits on the census's own context.
	barrierCensusAfterCommit = "census-after-commit"
	// barrierCensusAfterStart: the start rule's commit is done and nothing of the batch that
	// brought the pin is counted yet. It waits on the census's own context. Reached with no
	// hold, it records a passed event.
	barrierCensusAfterStart = "census-after-start"
	// barrierFloorBeforeCommit: the census holder's floor counting has built a proposal of the
	// floor checkpoint and not yet sent its commit; the listener serves the totals it served. It
	// waits on the census's own context. Reached with no hold, it records a passed event.
	barrierFloorBeforeCommit = "floor-before-commit"
	// barrierFloorAfterCommitBeforePublish: the commit of the floor checkpoint landed, and the
	// listener still serves the totals it served before it. It waits on the census's own context.
	// Reached with no hold, it records a passed event.
	barrierFloorAfterCommitBeforePublish = "floor-after-commit-before-publish"
	// barrierFloorAfterPublish: the listener serves the totals of the commit that landed. It waits
	// on the census's own context. Reached with no hold, it records a passed event.
	barrierFloorAfterPublish = "floor-after-publish"
	// barrierRegistrationAfterMarkBeforeEntryWrite: in each pass of a registration (registerPass),
	// after the pass set the session's machine mark where its previous entry named another machine
	// id, and before its entry write, holding the session's registration and consumer locks. A
	// hold selects it by session. It waits on the registration's own context.
	barrierRegistrationAfterMarkBeforeEntryWrite = "registration-after-mark-before-entry-write"
	// barrierRegistrationBeforeConfirm: at the start of a registration's confirm
	// (sessionDelivery.confirmRegistered), after its entry write and before the repair reads the
	// session's record, row and consumer, holding the session's registration and consumer locks. A
	// hold selects it by session. It waits on the confirm's context, which keeps the registration's
	// deadline and not its client's cancel.
	barrierRegistrationBeforeConfirm = "registration-before-confirm"
	// barrierRelayAfterExitBeforeDone: in a run's goroutine, after the run returned and marked
	// itself returning (relayRun.exit) and before it closes its done channel, holding no lock. A
	// registration the relay loop applies while it holds finds the run neither waking nor ended,
	// so a run in its place takes it as a run replacement of cause returning. A hold selects it
	// by session, relay id or run id. It waits on the run's context.
	barrierRelayAfterExitBeforeDone = "relay-after-exit-before-done"
)

// gateRelayBeforeFirstStart is the observation build's gate on the making of a new relay of a
// session (sessionRelays.relayFor), which a test arms by session id through the control server.
// An attempt to make a new relay of a session it holds is refused before the relay's id, its
// record, its move judgment or its run exist, and is reported (holdStart). The gate waits for
// nothing: the attempt returns at once, and the relay loop, the cache's watcher, the registry and
// every other session go on. A run that replaces a run of a relay that exists makes no new relay,
// and the gate leaves it alone. The gate releases no session: a discard, or the listener's stop,
// marks a held session discarded, and it is still refused until the relays stop with the process.
const gateRelayBeforeFirstStart = "relay-before-first-start"

// startGateAuditLine is the message of the gate's audit, which the observation build writes once
// its relays stopped for the listener's stop, where the gate held any session (auditStartGate).
const startGateAuditLine = "observation gate discarded"

// observationBarrierNames is every barrier, in the order the docs above list them; processBarrier
// says which of them a hold of ENVOY_OBSERVATION_HOLD may name: the barriers of the listener's
// start, which a test cannot arm through the control server before the start reaches them.
var observationBarrierNames = []string{
	barrierRelayBeforeRestart,
	barrierRelayAfterRestartBeforePull,
	barrierRelayBeforePull,
	barrierRelayBeforeMoveHeard,
	barrierListenerBeforeBind,
	barrierListenerBeforeHealthCheck,
	barrierListenerBeforeOwnershipDrain,
	barrierRelayStartAfterJudgmentBeforeRecord,
	barrierCensusBeforeFetch,
	barrierCensusBeforeCommit,
	barrierCensusAfterCommit,
	barrierCensusAfterStart,
	barrierFloorBeforeCommit,
	barrierFloorAfterCommitBeforePublish,
	barrierFloorAfterPublish,
	barrierRegistrationAfterMarkBeforeEntryWrite,
	barrierRegistrationBeforeConfirm,
	barrierRelayAfterExitBeforeDone,
	barrierAPIAttemptRecorded,
	barrierAPIAnswerBeforeAccounting,
	barrierAPIAnswerAccounted,
	barrierAPIRawRefusalBeforeAccounting,
	barrierAPICutCopied,
	barrierAPIStartupComplete,
	barrierAPIPeriodicBeforeWork,
	barrierAPIOperationSettled,
	barrierAPIResetRequestParked,
	barrierAPIResetBeforeAccounting,
	barrierConsumerNamesBeforePage,
	barrierConsumerNamesAfterFailure,
}

// processBarrier reports whether barrier is one of the listener's process barriers, which
// ENVOY_OBSERVATION_HOLD may hold from the start: the start's own, and census-before-fetch, so a
// test stores what the census's first fetch takes before that fetch is made.
func processBarrier(barrier string) bool {
	switch barrier {
	case barrierListenerBeforeBind, barrierListenerBeforeHealthCheck, barrierListenerBeforeOwnershipDrain, barrierCensusBeforeFetch:
		return true
	case barrierAPIStartupComplete, barrierAPIPeriodicBeforeWork, barrierConsumerNamesBeforePage, barrierConsumerNamesAfterFailure:
		return true
	}
	return false
}

// The settings of the observation build, which every other build refuses at its start.
const (
	// observationAddrSetting is the loopback address the control server binds, port 0 for one
	// the kernel chooses.
	observationAddrSetting = "ENVOY_OBSERVATION_ADDR"
	// observationHoldSetting is a comma-separated list of process barriers held from the start,
	// each until the test releases it.
	observationHoldSetting  = "ENVOY_OBSERVATION_HOLD"
	observationClockSetting = "ENVOY_OBSERVATION_CLOCK"
)

// The kinds of the control stream's events (observationEvent).
const (
	// observationReached: a reach of a barrier that a hold caught; it waits.
	observationReached = "reached"
	// observationReleased: a reach a hold caught went on at the hold's release, or the stop's.
	observationReleased = "released"
	// observationCanceled: a reach a hold caught went on because the context it waited on ended.
	observationCanceled = "canceled"
	// observationLoopPass: the relay loop finished the work of one wake.
	observationLoopPass = "loop-pass"
	// observationStopAll: the relay loop's stopAll cancelled every relay.
	observationStopAll = "stop-all"
	// observationGainStart: the relay loop, holding the binding newly, is starting the relay of
	// every session it lists.
	observationGainStart = "gain-start"
	// observationPullRequest: a pull published one of its requests, or tried to.
	observationPullRequest = "pull-request"
	// observationPassed: a reach of a barrier that reports every reach (census-before-fetch,
	// census-after-start and the floor's three) went on at once, since no hold caught it.
	observationPassed = "passed"
	// observationCensusBatchSettled: the census is done with a batch it fetched, as the event's
	// census report says (observedCensus.End). It is a report and never a hold.
	observationCensusBatchSettled = "census-batch-settled"
	// observationRunExit: a run finished its relay accounting and exit bookkeeping.
	observationRunExit = "run-exit"
	// observationBindHolderRead: an acquisition read found another process holding the binding,
	// after advancing the marks' epoch and before releasing the lock a mark snapshots it under.
	observationBindHolderRead       = "bind-holder-read"
	observationBindingReadSettled   = "binding-read-settled"
	observationBindingProbeReturned = "binding-probe-returned"
	// observationStartHeld: relay-before-first-start refused an attempt to make a new relay of the
	// event's session (holdStart); its barrier field names the gate.
	observationStartHeld = "start-held"
)

// The ends of a batch the census fetched, as a census-batch-settled event names them.
const (
	// censusEndAcknowledged: the batch is recorded, where it held a message to count, and
	// acknowledged.
	censusEndAcknowledged = "acknowledged"
	// censusEndDroppedAtPinCheck: the durable's pinned client was not the batch's pin id, at the
	// batch's pin check or at the start rule's read of the durable. Nothing of the batch is
	// counted or acknowledged.
	censusEndDroppedAtPinCheck = "dropped-at-pin-check"
	// censusEndDroppedAtRefusedCommit: the batch was counted, its commit was refused, and the
	// durable's pinned client was no longer its pin id. Nothing of it is recorded or acknowledged.
	censusEndDroppedAtRefusedCommit = "dropped-at-refused-commit"
	// censusEndRecordedInNewCount: the batch was counted, its commit found no record, and the new
	// count this listener started records it; it is acknowledged.
	censusEndRecordedInNewCount = "recorded-in-new-count"
	// censusEndLeft: the batch is left unacknowledged for the server to deliver again, and nothing
	// of it is recorded: its eligibility could not be judged whole, the start rule or a commit
	// could not be completed, or the listener is stopping.
	censusEndLeft = "left-unacknowledged"
)

// observationPoint is what a barrier is reached for, and what a hold selects reaches by: the
// session, the relay and its run, the binding and the ordinal of the acquisition of it, each zero
// where the call site knows none.
type observationPoint struct {
	SessionID   string `json:"session_id,omitempty"`
	RelayID     string `json:"relay_id,omitempty"`
	RunID       string `json:"run_id,omitempty"`
	BindID      string `json:"bind_id,omitempty"`
	Acquisition uint64 `json:"acquisition,omitempty"`
	Family      string `json:"family,omitempty"`
	Origin      string `json:"origin,omitempty"`
	Caller      string `json:"caller,omitempty"`
	Offset      string `json:"offset,omitempty"`
}

// selects reports whether a hold whose selector is s catches a reach for point: each field s sets
// equals point's. A selector that sets none is process-wide and catches every reach.
func (s observationPoint) selects(point observationPoint) bool {
	return (s.SessionID == "" || s.SessionID == point.SessionID) &&
		(s.RelayID == "" || s.RelayID == point.RelayID) &&
		(s.RunID == "" || s.RunID == point.RunID) &&
		(s.BindID == "" || s.BindID == point.BindID) &&
		(s.Acquisition == 0 || s.Acquisition == point.Acquisition) &&
		(s.Family == "" || s.Family == point.Family) &&
		(s.Origin == "" || s.Origin == point.Origin) &&
		(s.Caller == "" || s.Caller == point.Caller) &&
		(s.Offset == "" || s.Offset == point.Offset)
}

// observedBoundary is what a relay's consumer start read, as relay-after-restart-before-pull's
// reached event reports it before the barrier waits. LastSeq is the stream's last sequence the
// start read (bus.SessionConsumerStart.LastSeq), the reading the relay's boundary takes. The other
// fields are the start's, and Kept says the start kept the listed consumer with no call.
type observedBoundary struct {
	LastSeq  uint64 `json:"last_seq"`
	StartSeq uint64 `json:"start_seq"`
	AckFloor uint64 `json:"ack_floor"`
	Created  bool   `json:"created"`
	Kept     bool   `json:"kept"`
	StreamID string `json:"stream_id,omitempty"`
}

// observedBoundaryOf is what start, a relay's consumer start, read, kept when the start kept the
// listed consumer with no call.
func observedBoundaryOf(start bus.SessionConsumerStart, kept bool) observedBoundary {
	return observedBoundary{LastSeq: start.LastSeq, StartSeq: start.StartSeq, AckFloor: start.AckFloor, Created: start.Created, Kept: kept, StreamID: start.StreamID}
}

// observedPullRequest is one pull request as a pull-request event, or a relay-before-pull reach,
// names it (bus.PullRequest): the consumer, the inbox the server answers on, the ordinal and kind,
// and, for a published one, the publish's error, "" for none.
type observedPullRequest struct {
	Consumer string `json:"consumer"`
	Inbox    string `json:"inbox"`
	Ordinal  uint64 `json:"ordinal"`
	Kind     string `json:"kind"`
	Error    string `json:"error,omitempty"`
}

// observedCensus is what the census reports at one of its boundaries: Nonce the nonce of the
// census record its engine holds there (at census-before-commit the record the commit writes over,
// at census-after-commit and census-after-start the commit just made, and empty while it holds
// none), FirstSeq and LastSeq the lowest and highest stream sequence of the batch in hand (both 0
// at census-before-fetch, which has none), and End a census-batch-settled event's end.
type observedCensus struct {
	Nonce    string `json:"nonce,omitempty"`
	FirstSeq uint64 `json:"first_seq,omitempty"`
	LastSeq  uint64 `json:"last_seq,omitempty"`
	End      string `json:"end,omitempty"`
}

// observedFloor is what the floor counting reports at one of its commit's boundaries: the nonce and
// revision of the floor checkpoint the commit writes over at floor-before-commit (both empty where
// the bucket holds none), and of the commit that landed at floor-after-commit-before-publish and
// floor-after-publish.
type observedFloor struct {
	Nonce    string `json:"nonce,omitempty"`
	Revision uint64 `json:"revision,omitempty"`
}

// observationEvent is one event of the control stream, in the one order Seq gives every event of
// the process: a barrier's reach a hold caught and its end, a reach that passed where its barrier
// reports each one, each relay loop pass, each stopAll, each gain's start, each pull request and
// each batch the census settled.
type observationEvent struct {
	Seq     uint64                   `json:"seq"`
	Kind    string                   `json:"kind"`
	Barrier string                   `json:"barrier,omitempty"`
	Hold    string                   `json:"hold,omitempty"`
	Binding *observedBindingEvidence `json:"binding,omitempty"`
	observationPoint
	Boundary *observedBoundary    `json:"boundary,omitempty"`
	Request  *observedPullRequest `json:"request,omitempty"`
	Census   *observedCensus      `json:"census,omitempty"`
	Floor    *observedFloor       `json:"floor,omitempty"`
	API      *observedAPI         `json:"api,omitempty"`
	// Owned is the relay loop's ownership at a loop-pass event.
	Owned *bool `json:"owned,omitempty"`
	// Reason is a stop-all event's cause (relayCancelReason).
	Reason string `json:"reason,omitempty"`
	// Sessions is how many sessions a gain-start event's gain starts.
	Sessions *int `json:"sessions,omitempty"`
}

// observationHold is one hold a test armed: it catches every reach of Barrier its Selector selects
// until it is released.
type observationHold struct {
	ID       string           `json:"id"`
	Barrier  string           `json:"barrier"`
	Selector observationPoint `json:"selector"`
	// Reached is every reach the hold holds now.
	Reached []observationPoint `json:"reached"`

	released chan struct{}
}

// observation is the barriers' state: the holds armed, in the order they were armed, the sessions
// relay-before-first-start holds, and the control stream's events. A reach is held by the first
// armed hold of its barrier that selects it. It is built in every build, and only the observation
// build makes one.
type observation struct {
	mu       sync.Mutex
	holds    []*observationHold
	nextHold uint64
	events   []observationEvent
	// appended is closed and replaced at each event, for a reader that waits for the next.
	appended chan struct{}
	// stopped is closed once the listener stops: every hold is released and no hold is armed.
	stopped chan struct{}
	// starts is every session relay-before-first-start holds, by id; a session once armed is
	// never taken out. startsAudited is set once the stop's audit of them was taken (auditStarts).
	starts        map[string]*observedStartHold
	startsAudited bool
}

// observedStartHold is one session relay-before-first-start holds, as the control server reports
// it: Engaged once an attempt to make a new relay of it met the gate, FirstAttempt that attempt's
// time on the wall clock, Attempts how many met it, and Discarded once a discard or the listener's
// stop marked the hold denied for good. A discarded session is refused as a held one is: the gate
// releases none.
type observedStartHold struct {
	SessionID    string     `json:"session_id"`
	Engaged      bool       `json:"engaged"`
	FirstAttempt *time.Time `json:"first_attempt,omitempty"`
	Attempts     int        `json:"attempts"`
	Discarded    bool       `json:"discarded"`
}

func newObservation() *observation {
	return &observation{appended: make(chan struct{}), stopped: make(chan struct{})}
}

// errObservationStopped refuses a hold armed once the listener has begun to stop.
var errObservationStopped = errors.New("the listener is stopping, so it holds no barrier")

// arm arms a hold of barrier selecting reaches by selector, and returns it as the control server
// reports it.
func (o *observation) arm(barrier string, selector observationPoint) (observationHold, error) {
	if !slices.Contains(observationBarrierNames, barrier) {
		return observationHold{}, fmt.Errorf("no barrier is named %q; the barriers are %v", barrier, observationBarrierNames)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	select {
	case <-o.stopped:
		return observationHold{}, errObservationStopped
	default:
	}
	o.nextHold++
	hold := &observationHold{ID: "h" + strconv.FormatUint(o.nextHold, 10), Barrier: barrier, Selector: selector, released: make(chan struct{})}
	o.holds = append(o.holds, hold)
	return hold.view(), nil
}

// view is hold as the control server reports it: a copy that shares no slice with it.
func (h *observationHold) view() observationHold {
	return observationHold{ID: h.ID, Barrier: h.Barrier, Selector: h.Selector, Reached: append([]observationPoint{}, h.Reached...)}
}

// errNoSuchHold refuses the release of a hold that is not armed.
var errNoSuchHold = errors.New("no such hold is armed")

// release releases the hold id: every reach it holds goes on, and it catches none after.
func (o *observation) release(id string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	i := slices.IndexFunc(o.holds, func(h *observationHold) bool { return h.ID == id })
	if i < 0 {
		return fmt.Errorf("%w: %s", errNoSuchHold, id)
	}
	close(o.holds[i].released)
	o.holds = slices.Delete(o.holds, i, i+1)
	return nil
}

// list is every hold armed, in the order they were armed, with the reaches each holds now.
func (o *observation) list() []observationHold {
	o.mu.Lock()
	defer o.mu.Unlock()
	holds := make([]observationHold, 0, len(o.holds))
	for _, hold := range o.holds {
		holds = append(holds, hold.view())
	}
	return holds
}

// stop releases every hold, as the listener's stop does, and arms none after. The sessions
// relay-before-first-start holds are discarded, never released: a start the gate refused is not
// made again.
func (o *observation) stop() {
	o.mu.Lock()
	defer o.mu.Unlock()
	select {
	case <-o.stopped:
		return
	default:
	}
	close(o.stopped)
	for _, hold := range o.holds {
		close(hold.released)
	}
	o.holds = nil
	o.discardStartsLocked()
}

// errNoSessionToHold refuses an arm of relay-before-first-start that names no session, or a
// session by the empty id.
var errNoSessionToHold = errors.New("name each session relay-before-first-start holds by its id")

// armStarts holds every new relay of each of sessionIDs at relay-before-first-start, stored under
// the barriers' lock before it returns, so an attempt made after its answer meets the gate. It
// answers every session the gate holds now, sorted by id. A session armed again keeps its state;
// one armed after a discard is held, not discarded, until the next discard or the listener's stop.
func (o *observation) armStarts(sessionIDs []string) ([]string, error) {
	if len(sessionIDs) == 0 || slices.Contains(sessionIDs, "") {
		return nil, errNoSessionToHold
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	select {
	case <-o.stopped:
		return nil, errObservationStopped
	default:
	}
	if o.starts == nil {
		o.starts = map[string]*observedStartHold{}
	}
	for _, sessionID := range sessionIDs {
		if _, held := o.starts[sessionID]; !held {
			o.starts[sessionID] = &observedStartHold{SessionID: sessionID}
		}
	}
	return slices.Sorted(maps.Keys(o.starts)), nil
}

// holdStart is relay-before-first-start for an attempt to make a new relay of sessionID: it
// reports whether the gate holds the session, and records the attempt of a held one, in its hold
// and as a start-held event. It waits for nothing and takes no lock but the barriers' own, so the
// relay set calls it under its frames lock.
func (o *observation) holdStart(sessionID string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	hold, held := o.starts[sessionID]
	if !held {
		return false
	}
	if !hold.Engaged {
		now := time.Now()
		hold.Engaged, hold.FirstAttempt = true, &now
	}
	hold.Attempts++
	o.recordLocked(observationEvent{Kind: observationStartHeld, Barrier: gateRelayBeforeFirstStart, observationPoint: observationPoint{SessionID: sessionID}})
	return true
}

// startHolds is every session relay-before-first-start holds, sorted by id.
func (o *observation) startHolds() []observedStartHold {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.startHoldsLocked()
}

func (o *observation) startHoldsLocked() []observedStartHold {
	holds := make([]observedStartHold, 0, len(o.starts))
	for _, sessionID := range slices.Sorted(maps.Keys(o.starts)) {
		holds = append(holds, *o.starts[sessionID])
	}
	return holds
}

// discardStarts marks every session relay-before-first-start holds discarded, and answers them as
// startHolds does: each stays refused, and no attempt the gate refused is made again.
func (o *observation) discardStarts() []observedStartHold {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.discardStartsLocked()
	return o.startHoldsLocked()
}

func (o *observation) discardStartsLocked() {
	for _, hold := range o.starts {
		hold.Discarded = true
	}
}

// auditStarts discards every session relay-before-first-start holds and answers them, once, for
// the audit the listener's stop writes; it answers none on a later call, nor where the gate never
// held a session.
func (o *observation) auditStarts() []observedStartHold {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.startsAudited || len(o.starts) == 0 {
		return nil
	}
	o.startsAudited = true
	o.discardStartsLocked()
	return o.startHoldsLocked()
}

// record appends event to the control stream, numbering it.
func (o *observation) record(event observationEvent) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.recordLocked(event)
}

func (o *observation) recordLocked(event observationEvent) {
	event.Seq = uint64(len(o.events)) + 1
	o.events = append(o.events, event)
	close(o.appended)
	o.appended = make(chan struct{})
}

// eventsAfter is every event numbered after seq, and a channel closed at the next event.
func (o *observation) eventsAfter(seq uint64) ([]observationEvent, <-chan struct{}) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if seq >= uint64(len(o.events)) {
		return nil, o.appended
	}
	return slices.Clone(o.events[seq:]), o.appended
}

// observationReach is one reach of a barrier a hold caught, waiting for its end.
type observationReach struct {
	o       *observation
	hold    *observationHold
	barrier string
	point   observationPoint
	// describe adds what the call site reports to each of the reach's events.
	describe func(*observationEvent)
}

// reach is a reach of barrier for point: the reach the first armed hold of barrier that selects
// point caught, with its reached event recorded, or nil when no hold catches it, which goes on at
// once. describe, when not nil, adds what the call site reports to the reach's events.
func (o *observation) reach(barrier string, point observationPoint, describe func(*observationEvent)) *observationReach {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, hold := range o.holds {
		if hold.Barrier != barrier || !hold.Selector.selects(point) {
			continue
		}
		hold.Reached = append(hold.Reached, point)
		r := &observationReach{o: o, hold: hold, barrier: barrier, point: point, describe: describe}
		o.recordLocked(r.event(observationReached))
		return r
	}
	return nil
}

func (r *observationReach) event(kind string) observationEvent {
	event := observationEvent{Kind: kind, Barrier: r.barrier, Hold: r.hold.ID, observationPoint: r.point}
	if r.describe != nil {
		r.describe(&event)
	}
	return event
}

// released is closed once the reach's hold is released, or the listener stops.
func (r *observationReach) released() <-chan struct{} { return r.hold.released }

// end ends the reach, released or canceled, as its event says.
func (r *observationReach) end(released bool) {
	r.o.mu.Lock()
	defer r.o.mu.Unlock()
	if i := slices.Index(r.hold.Reached, r.point); i >= 0 {
		r.hold.Reached = slices.Delete(r.hold.Reached, i, i+1)
	}
	kind := observationCanceled
	if released {
		kind = observationReleased
	}
	r.o.recordLocked(r.event(kind))
}

// await waits until the reach's hold is released, or the listener stops, and reports true; or
// until ctx ends first, and reports false.
func (r *observationReach) await(ctx context.Context) bool {
	select {
	case <-r.released():
		r.end(true)
		return true
	case <-ctx.Done():
		r.end(false)
		return false
	}
}

// wait is a reach of barrier for point that waits, on ctx, while a hold catches it (reach, await).
// It reports whether a hold caught it.
func (o *observation) wait(ctx context.Context, barrier string, point observationPoint, describe func(*observationEvent)) bool {
	r := o.reach(barrier, point, describe)
	if r == nil {
		return false
	}
	r.await(ctx)
	return true
}
