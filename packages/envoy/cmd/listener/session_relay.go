package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nuid"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/routing"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/natsgrant"
)

const relayHeaderWithheld = "Envoy-Relay-Withheld"

const (
	relayHeaderFirstHandling      = bus.FirstHandlingHeader
	relayHeaderFirstHandlingReply = "Envoy-First-Handling-Reply"
	relayFirstHandlingPrefix      = "first:v1:"
	directSendProofWriteBudget    = 500 * time.Millisecond
)

// The replies a session sends on a frame's reply subject, each exactly one ASCII word, beside the
// two that are no word, a refusal's class (parseRelayRefusedClass) and a refusal summary
// (parseRelayRefusalSummary).
const (
	relayReplyReceived = "received"
	relayReplyProgress = "progress"
	relayReplyDone     = "done"
	relayReplyNak      = "nak"
)

const (
	relayRefusedClassPrefix   = "refused:"
	relayRefusalSummaryPrefix = "refusal:"
	relayRefusalSummaryMax    = 128
	relayRefusalCountDigits   = 10
)

var relayRefusalClasses = []string{"busy", "switch", "shutdown", "claim_release", "startup_deferral", "other"}

func relayRefusalClassIndex(class string) int {
	return slices.Index(relayRefusalClasses, class)
}

func relayRefusalClassNames(classes uint8) string {
	var names []string
	for at, class := range relayRefusalClasses {
		if classes&(1<<at) != 0 {
			names = append(names, class)
		}
	}
	return strings.Join(names, "+")
}

func parseRelayRefusedClass(data []byte) (int, bool) {
	class, ok := bytes.CutPrefix(data, []byte(relayRefusedClassPrefix))
	if !ok {
		return 0, false
	}
	at := relayRefusalClassIndex(string(class))
	return at, at >= 0
}

type relayRefusalSummary struct {
	end                                string
	refusedMS, lastRefusalMS, refusals uint64
	classes                            string
}

func parseRelayRefusalSummary(data []byte) (relayRefusalSummary, bool) {
	if len(data) > relayRefusalSummaryMax {
		return relayRefusalSummary{}, false
	}
	rest, ok := bytes.CutPrefix(data, []byte(relayRefusalSummaryPrefix))
	if !ok {
		return relayRefusalSummary{}, false
	}
	fields := strings.Split(string(rest), ":")
	if len(fields) != 5 || (fields[0] != "taken" && fields[0] != "closed") || !relayRefusalClassesValid(fields[4]) {
		return relayRefusalSummary{}, false
	}
	var counts [3]uint64
	for i, field := range fields[1:4] {
		if len(field) > relayRefusalCountDigits {
			return relayRefusalSummary{}, false
		}
		count, err := strconv.ParseUint(field, 10, 64)
		if err != nil {
			return relayRefusalSummary{}, false
		}
		counts[i] = count
	}
	summary := relayRefusalSummary{end: fields[0], refusedMS: counts[0], lastRefusalMS: counts[1], refusals: counts[2], classes: fields[4]}
	if summary.lastRefusalMS > summary.refusedMS || summary.refusals == 0 {
		return relayRefusalSummary{}, false
	}
	return summary, true
}

func relayRefusalClassesValid(field string) bool {
	next := 0
	for class := range strings.SplitSeq(field, "+") {
		at := relayRefusalClassIndex(class)
		if at < next {
			return false
		}
		next = at + 1
	}
	return true
}

const (
	relayReceiptWait          = 3 * time.Second
	relayPauseFirst           = 2 * time.Second
	relayPauseMax             = 30 * time.Second
	relayNakDelay             = time.Second
	relayNakDelayMax          = 30 * time.Second
	relayRetryFirst           = time.Second
	relayRetryMax             = 30 * time.Second
	relayPruneInterval        = 30 * time.Second
	relayRestartLimit         = 32
	relayRefusedReplyLogEvery = time.Minute
)

type relayEvent uint8

const (
	relayCheck  relayEvent = 0
	relayResume relayEvent = 1 << iota
	relayRestart
)

type relayNotice struct {
	event relayEvent
	heard uint64
	woke  uint64
}

type relayOutcome uint8

const (
	// relayEnded: the relay was stopped, or it may start again only at the session's next
	// registration, or, at the edge, a role claim.
	relayEnded relayOutcome = iota
	relayRetry
	relayReconnected
	relayPaused
	relayRewind
)

type relayRewindCause uint8

const (
	relayRewindReply relayRewindCause = iota
	relayRewindMismatch
	relayRewindFilterChanged
	relayRewindWakeFilterChanged
	relayRewindEdgeWithheld
	relayRewindRoleTakenOver
	relayRewindSendFailed
)

// String is the word the rewind line carries for the cause.
func (c relayRewindCause) String() string {
	switch c {
	case relayRewindReply:
		return "reply"
	case relayRewindMismatch:
		return "definite_mismatch"
	case relayRewindFilterChanged:
		return "filter_changed"
	case relayRewindWakeFilterChanged:
		return "wake_filter_changed"
	case relayRewindEdgeWithheld:
		return "edge_withheld"
	case relayRewindRoleTakenOver:
		return "role_taken_over"
	case relayRewindSendFailed:
		return "send_failed"
	default:
		return "unknown"
	}
}

type sessionRelays struct {
	delivery         *sessionDelivery
	checkCounters    productionCheckCounters
	cfg              listenerDeliveryHandlerConfig
	registry         *store.Registry
	sessions         *session.SessionRegistry
	machineID        string
	logger           *logging.Logger
	inbox            string
	replyPrefix      string
	pauseFirst       time.Duration
	pauseMax         time.Duration
	receiptWait      time.Duration
	clock            clock.Clock
	nakDelay         time.Duration
	handOverWait     time.Duration
	handOverCtx      context.Context
	handOverEnd      context.CancelCauseFunc
	handOverBegins   func(sessionID string, reason relayCancelReason)
	repositories     *edgeRepositories
	private          *privateProjects
	privateWithheld  *metrics.Counter
	repositoryGapsMu sync.Mutex
	repositoryGaps   map[string]string
	givenBack        map[string]int
	reMark           func(sessionID string)
	reMarkMu         sync.Mutex
	reMarking        map[string]bool
	reMarkAgain      map[string]bool

	ctx        context.Context
	cancel     context.CancelCauseFunc
	owned      atomic.Bool
	stopChange func()
	runs       inflight
	loopDone   chan struct{}

	eventsMu         sync.Mutex
	events           map[string]relayNotice
	ownershipChanged bool
	wake             chan struct{}

	relays            map[string]*relayRun
	listed            map[string]*jetstream.ConsumerInfo
	listedAt          uint64
	listRefusedLogged bool
	sweep             *sessionConsumerSweep

	restarts chan struct{}

	framesMu        sync.Mutex
	frames          map[string]*relayFrame
	noticeFrames    map[string]string
	refusedLoggedAt time.Time
	refusedHeld     int
	proofs          map[string]*relaySessionProofs
	receiptBinding  uint64
	// refusals holds, by session, each stored message of the session's consumer that the session
	// refused, by a nak or a refusal's class, and of which no frame has been answered done since
	// (relayRefused). A redelivery is another frame with another token, so the stored message is
	// the key (relayRefusal, which each frame carries). The session's client measures the refusals
	// it makes, but gives up on a frame after a few, so how long a message stays refused past that
	// is the relay's to see. An entry the session naked ends with one line (logRefusedFrameEnd):
	// when a later frame of the message is answered done (onReply), when the relay ends the message
	// itself (endRefusal), or when the session leaves this listener's relay, moved, gone, the
	// binding lost or the listener stopping (settleRefusals, endReturnedRefusals). An entry that
	// holds only a class, with no nak after it, ends with no line: the relay saw no refusal of it.
	// A pause, a restart at the ack floor and a new epoch keep the session and end nothing: the
	// message is still pending, and comes back to the same session. An entry a restart finds its
	// consumer no longer holds unacknowledged ends with no line (pruneRefusals). So it holds only
	// refused messages still awaiting an ack, of sessions this listener relays, and at most
	// relayRefusalsMax of each.
	refusals map[string]map[relayRefusal]relayRefused
	// lines counts measurement lines and first-handling writes that onReply starts off the
	// shared reply callback. Add each write under framesMu, where the callback decides to
	// start it, so a stop cannot miss a write that the callback already decided to start.
	lines inflight
	// runStarts numbers the runs start makes (relayRun.startID). Only the loop reads or writes it.
	runStarts uint64

	beforeReconnectWait func(sessionID string)
}

type relayRefusal struct {
	streamID string
	seq      uint64
}

type relayRefused struct {
	owner      *relayRun
	firstNak   time.Time
	naks       int
	delivered  uint64
	classes    uint8
	lastActive time.Time
}

const (
	relayRefusalEndKeptLane     = "role_kept_lane"
	relayRefusalEndEdgeWithheld = "edge_withheld"
	relayRefusalEndEvicted      = "evicted"
)

func relayRunAtLeastAsNew(run, owner *relayRun) bool {
	return owner == nil || run.startID >= owner.startID
}

const relayRefusalsMax = bus.SessionConsumerMaxAckPending

func (m *sessionRelays) sessionRefusalsLocked(sessionID string) map[relayRefusal]relayRefused {
	refusals := m.refusals[sessionID]
	if refusals == nil {
		if m.refusals == nil {
			m.refusals = map[string]map[relayRefusal]relayRefused{}
		}
		refusals = map[relayRefusal]relayRefused{}
		m.refusals[sessionID] = refusals
	}
	return refusals
}

func makeRefusalRoom(refusals map[relayRefusal]relayRefused) (relayRefusal, relayRefused, bool) {
	if len(refusals) < relayRefusalsMax {
		return relayRefusal{}, relayRefused{}, false
	}
	var stalest relayRefusal
	var stalestAt time.Time
	found := false
	for key, refused := range refusals {
		older := refused.lastActive.Compare(stalestAt)
		if !found || older < 0 || older == 0 && cmp.Or(cmp.Compare(key.seq, stalest.seq), strings.Compare(key.streamID, stalest.streamID)) < 0 {
			stalest, stalestAt, found = key, refused.lastActive, true
		}
	}
	evicted := refusals[stalest]
	delete(refusals, stalest)
	return stalest, evicted, true
}

func (m *sessionRelays) noteRefusalLocked(frame *relayFrame, now time.Time) (relayRefusal, relayRefused, bool) {
	refusals := m.sessionRefusalsLocked(frame.run.sessionID)
	key := relayRefusal{streamID: frame.streamID, seq: frame.streamSeq}
	refused, noted := refusals[key]
	var evictedKey relayRefusal
	var evicted relayRefused
	var dropped bool
	if !noted {
		evictedKey, evicted, dropped = makeRefusalRoom(refusals)
	}
	if refused.naks == 0 {
		refused.firstNak = now
	}
	refused.naks++
	refused.delivered = frame.delivered
	refused.lastActive = now
	if relayRunAtLeastAsNew(frame.run, refused.owner) {
		refused.owner = frame.run
	}
	refusals[key] = refused
	return evictedKey, evicted, dropped
}

func (m *sessionRelays) noteRefusalClassLocked(frame *relayFrame, class int, now time.Time) (relayRefusal, relayRefused, bool) {
	refusals := m.sessionRefusalsLocked(frame.run.sessionID)
	key := relayRefusal{streamID: frame.streamID, seq: frame.streamSeq}
	refused, noted := refusals[key]
	var evictedKey relayRefusal
	var evicted relayRefused
	var dropped bool
	if !noted {
		evictedKey, evicted, dropped = makeRefusalRoom(refusals)
		refused.firstNak = now
	}
	refused.classes |= 1 << class
	refused.lastActive = now
	if relayRunAtLeastAsNew(frame.run, refused.owner) {
		refused.owner = frame.run
	}
	refusals[key] = refused
	return evictedKey, evicted, dropped
}

func (m *sessionRelays) takeRefusalLocked(frame *relayFrame) (relayRefusal, relayRefused, bool) {
	sessionID := frame.run.sessionID
	refusals := m.refusals[sessionID]
	key := relayRefusal{streamID: frame.streamID, seq: frame.streamSeq}
	refused, noted := refusals[key]
	if !noted {
		return key, relayRefused{}, false
	}
	delete(refusals, key)
	if len(refusals) == 0 {
		delete(m.refusals, sessionID)
	}
	return key, refused, true
}

func (m *sessionRelays) takeOwnedRefusalsLocked(run *relayRun) map[relayRefusal]relayRefused {
	refusals := m.refusals[run.sessionID]
	var taken map[relayRefusal]relayRefused
	for key, refused := range refusals {
		if owner := refused.owner; owner != nil && owner != run && (!owner.returned || !relayRunAtLeastAsNew(run, owner)) {
			continue
		}
		if taken == nil {
			taken = map[relayRefusal]relayRefused{}
		}
		taken[key] = refused
		delete(refusals, key)
	}
	if len(refusals) == 0 {
		delete(m.refusals, run.sessionID)
	}
	return taken
}

func (m *sessionRelays) endRefusal(sessionID, streamID string, seq uint64, end string) {
	key := relayRefusal{streamID: streamID, seq: seq}
	m.framesMu.Lock()
	refusals := m.refusals[sessionID]
	refused, held := refusals[key]
	delete(refusals, key)
	if len(refusals) == 0 {
		delete(m.refusals, sessionID)
	}
	m.framesMu.Unlock()
	if held && refused.naks > 0 {
		m.logRefusedFrameEnd(sessionID, key, refused, refused.delivered, end, m.clk().Now())
	}
}

func (m *sessionRelays) pruneRefusals(run *relayRun, start bus.SessionConsumerStart) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	sessionID := run.sessionID
	refusals := m.refusals[sessionID]
	for key, refused := range refusals {
		if key.streamID != start.StreamID || key.seq <= start.AckFloor {
			delete(refusals, key)
			continue
		}
		if relayRunAtLeastAsNew(run, refused.owner) {
			refused.owner = run
			refusals[key] = refused
		}
	}
	if len(refusals) == 0 {
		delete(m.refusals, sessionID)
	}
}

func (m *sessionRelays) settleRefusals(ctx context.Context, run *relayRun, lost bool, reason relayCancelReason) {
	m.framesMu.Lock()
	run.returned = true
	if !lost && ctx.Err() != nil {
		reason = relayCancelledFor(ctx)
		lost = reason != relayCancelNewEpoch
	}
	var refusals map[relayRefusal]relayRefused
	if lost {
		refusals = m.takeOwnedRefusalsLocked(run)
	}
	m.framesMu.Unlock()
	m.logRefusalsEnded(run.sessionID, refusals, reason)
}

func (m *sessionRelays) endReturnedRefusals(run *relayRun, reason relayCancelReason) {
	m.framesMu.Lock()
	var refusals map[relayRefusal]relayRefused
	if run.returned {
		refusals = m.takeOwnedRefusalsLocked(run)
	}
	m.framesMu.Unlock()
	m.logRefusalsEnded(run.sessionID, refusals, reason)
}

func (m *sessionRelays) logRefusalsEnded(sessionID string, refusals map[relayRefusal]relayRefused, reason relayCancelReason) {
	if len(refusals) == 0 {
		return
	}
	now := m.clk().Now()
	inOrder := slices.SortedFunc(maps.Keys(refusals), func(a, b relayRefusal) int {
		return cmp.Or(strings.Compare(a.streamID, b.streamID), cmp.Compare(a.seq, b.seq))
	})
	for _, key := range inOrder {
		if refused := refusals[key]; refused.naks > 0 {
			m.logRefusedFrameEnd(sessionID, key, refused, refused.delivered, reason.String(), now)
		}
	}
}

func (m *sessionRelays) logRefusedFrameEnd(sessionID string, key relayRefusal, refused relayRefused, delivered uint64, end string, now time.Time) {
	m.logger.Info("session relay saw a refused frame end",
		slog.String("session_id", sessionID),
		slog.String("relay_machine_id", m.machineID),
		slog.Uint64("stream_seq", key.seq),
		slog.Int("naks", refused.naks),
		slog.Int64("refused_ms", now.Sub(refused.firstNak).Milliseconds()),
		slog.Uint64("delivered", delivered),
		slog.String("end", end),
		slog.String("classes", relayRefusalClassNames(refused.classes)))
}

type relayCancelReason uint32

const (
	relayCancelUnknown relayCancelReason = iota
	relayCancelNotOurs
	relayCancelSessionGone
	relayCancelNewEpoch
	relayCancelListenerStopping
	relayCancelBindingLost
)

// String is the word the log line carries for the reason.
func (r relayCancelReason) String() string {
	switch r {
	case relayCancelNotOurs:
		return "session_not_ours"
	case relayCancelSessionGone:
		return "session_gone"
	case relayCancelNewEpoch:
		return "new_epoch"
	case relayCancelListenerStopping:
		return "listener_stopping"
	case relayCancelBindingLost:
		return "binding_lost"
	default:
		return "unknown"
	}
}

// Error is the same word as String, so a reason is usable as the cause of a cancellation
// (context.WithCancelCause), which takes an error.
func (r relayCancelReason) Error() string { return r.String() }

func relayHandOverLines(reason relayCancelReason) (whole, failed string) {
	if reason == relayCancelSessionGone {
		return "session relay stopped; the session has no record, so nothing relays it; the messages it held stand on the session's consumer, which delivers them when the session registers again, and nobody is delivered them where a stop or a reap deleted that consumer with the record",
			"session relay stopped; it could not give the server back every message it held, and the session has no record, so nothing relays it; the messages it held stand on the session's consumer, those it could not give back only once their ack wait passes, and nobody is delivered them where a stop or a reap deleted that consumer with the record"
	}
	return "session relay stopped; it gave the server back the messages it held, so they are delivered again at once rather than after the consumer's ack wait",
		"session relay stopped; it could not give the server back every message it held, and each one it did not is delivered again only after the consumer's ack wait"
}

func relayCancelledFor(ctx context.Context) relayCancelReason {
	reason, ok := context.Cause(ctx).(relayCancelReason)
	if !ok {
		return relayCancelUnknown
	}
	return reason
}

type relayRun struct {
	sessionID         string
	cancel            context.CancelCauseFunc
	done              chan struct{}
	lockedAt, heardAt time.Time
	sentFrame         bool
	// restartedAt is the mark (sessionDelivery.mark) the run's last successful restart at the ack
	// floor took before it read the session's topics and consumer, 0 before the first one. The
	// restart records it before it releases the session's lock, so the loop reads it for every
	// registration that takes that lock after the restart (relayRun.restartedBefore), and the run's
	// retry wait reads it for every wake it takes (relayRun.waitRetry).
	restartedAt atomic.Uint64
	// resume carries, at most one at a time, the wakes the loop sent for the session's registrations
	// and edge role claims, as the highest of their marks (sessionDelivery.mark) not taken yet
	// (relayRun.wake): a run waiting to retry takes one above the mark of its last restart instead
	// of waiting its backoff out, and a paused run one above the mark of the frame it paused on
	// (sessionRelays.apply, relayRun.waitRetry, relayRun.waitPause).
	resume chan uint64
	// pausedOn is the mark (relayFrame.sentMark) of the frame the run last paused on: the oldest
	// one the session had not answered when its receipt wait passed (relayNATS), moved to that
	// frame's new mark each time a probe sends it again (probeNATS). Only the run's own goroutine
	// reads or writes it.
	pausedOn uint64
	// probe retains only the oldest unanswered frame after a pause, under framesMu; the old
	// pull and every other frame are dropped. replied wakes its pause after a valid reply.
	probe   *relayFrame
	replied chan struct{}
	// The consumer identity was read before this pull started, or came from the binding's list.
	// A missing or replaced consumer cannot be probed with the original delivery's acker.
	consumerName    string
	consumerCreated time.Time
	// filter is the filter the run's last restart started its pull on, as it read the session's
	// stored row under the session's lock (sessionRelays.restart). A probe that reads another
	// takes the full restart: the messages between the ack floor and the probe's are then others,
	// and one the new filter adds below the probe's would reach the session after it (probeNATS).
	// Only the run's own goroutine reads or writes it.
	filter []string
	// answered is set whenever the session answers a frame of the run and cleared each time the run
	// pauses, so the pause reads whether the session answered anything since the last one: the
	// backoff starts again from the first wait and the pause is logged as a new episode.
	answered atomic.Bool
	// listed is the session's consumer as the burst that started the run listed it
	// (sessionRelays.listed), which its first restart keeps without a call when it can
	// (bus.SessionConsumers.KeepListed); nil for a run started alone, and after that first restart.
	// listedAt is the mark taken before that list.
	listed   *jetstream.ConsumerInfo
	listedAt uint64
	// outstanding holds the run's frames awaiting done or nak, by token; unanswered holds, in the
	// order they were sent, its frames the session may not have answered yet. Both under
	// sessionRelays.framesMu.
	outstanding map[string]*relayFrame
	unanswered  []*relayFrame
	// lost is the last pull the run started, once that pull itself ended (pullEnded), lost with
	// its connection (relayReconnected) or failed (relayRetry): kept with the run's frames until
	// the run's next restart starts a pull, which forgets those frames and stops it (relayNATS),
	// or until the run returns, which hands them over when the run lost its session
	// (sessionRelays.relay, sessionRelays.handOver); nil otherwise. It is detached at once where
	// its connection is connected, and otherwise by the run's next restart, before it takes its
	// turn and the session's lock, once the relay's wait has found that connection back
	// (sessionRelays.restart), or by a hand-over. Only the run's own goroutine reads or writes it.
	lost *bus.SessionPull
	// connLost is the error of the request whose connection the run lost (relayReconnected),
	// which the relay's wait for that connection reads (bus.Reconnected); nil otherwise. Only the
	// run's own goroutine reads or writes it.
	connLost error
	// connLostOnMain is whether that request was on the main connection (the interests' read, the
	// filter's settle) rather than the session-consumer connection: the two reconnect apart, so a
	// loss of one after the other came back is no second loss of the same connection (relay).
	connLostOnMain bool
	// sentSeq orders this run's sends and is guarded by sessionRelays.framesMu.
	sentSeq uint64
	// startID numbers the run among the runs start made, from 1, later runs higher: a refused
	// message moves only to a run at least as new as the one that owns it (relayRunAtLeastAsNew).
	// Set by start before the run's goroutine starts, and read-only after.
	startID uint64
	// First-handling replies may cross a connection epoch, but not a loss of the binding.
	receiptBinding uint64
	proofFloorRead time.Time // Only the relay goroutine reads or writes this.
	// returned is set, under sessionRelays.framesMu, once the run's goroutine has settled its
	// session's refused messages as it returned (settleRefusals). The loop reads it under that lock
	// after it cancels the run for a session that left the relay (endReturnedRefusals), so whether
	// the run returned before or after that cancellation, one of the two ends them.
	returned bool
	// exitMu orders the run's return against the loop's wakes. exiting is set under it once the
	// run returns, and a wake the loop sends after that is refused (relayRun.wake), so the loop starts
	// a run in its place; a wake sent before it is taken by the exit (relayRun.exit), which asks the
	// loop for that run. A registration heard while the run was returning is never lost.
	exitMu  sync.Mutex
	exiting bool
}

func (r *relayRun) wake(heard uint64) bool {
	r.exitMu.Lock()
	defer r.exitMu.Unlock()
	if r.exiting {
		return false
	}
	select {
	case waiting := <-r.resume:
		heard = max(heard, waiting)
	default:
	}
	r.resume <- heard
	return true
}

func (r *relayRun) exit() (uint64, bool) {
	r.exitMu.Lock()
	defer r.exitMu.Unlock()
	r.exiting = true
	select {
	case heard := <-r.resume:
		if r.owes(heard) {
			return heard, true
		}
	default:
	}
	return 0, false
}

func (r *relayRun) owes(heard uint64) bool {
	return heard > r.restartedAt.Load()
}

func (r *relayRun) restartedBefore(heard uint64) bool {
	at := r.restartedAt.Load()
	return at != 0 && at < heard
}

func (r *relayRun) dropWake() {
	select {
	case <-r.resume:
	default:
	}
}

func (r *relayRun) waitPause(ctx context.Context, c clock.Clock, d time.Duration, from uint64) (goesOn, woken bool) {
	timer := c.NewTimer(d)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return false, false
		case heard := <-r.resume:
			if heard > from {
				return true, true
			}
		case <-r.replied:
			return true, false
		case <-timer.C():
			return true, false
		}
	}
}

func (r *relayRun) waitRetry(ctx context.Context, c clock.Clock, d time.Duration) bool {
	timer := c.NewTimer(d)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case heard := <-r.resume:
			if r.owes(heard) {
				return true
			}
		case <-timer.C():
			return true
		}
	}
}

// ended reports whether the run's goroutine has returned: it was stopped, or it may start again
// only at the session's next registration, or at the edge a role claim it makes through this listener.
func (r *relayRun) ended() bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

type relayFrame struct {
	run    *relayRun
	acker  bus.SessionAcker
	sentAt time.Time
	// sentSeq orders frames of the run stamped with the same sentAt.
	sentSeq uint64
	// sentMark is the mark (sessionDelivery.mark) the frame took just before it was published
	// (publishFrame). A registration whose mark is above it may have opened the session's relay
	// subject only after the frame went out, so a pause on this frame ends at that registration's
	// wake (relayRun.waitPause).
	sentMark uint64
	// delivered is the message's delivery count, 1 the first, as the consumer reported it to the
	// pull that published the frame (bus.SessionMessage.Delivered, bus.RelayHeaderDelivered). The
	// count is the message's and not the reply's, so the frame carries it from publishFrame to
	// the nak onReply sends (relayNakDelayFor).
	delivered uint64
	// answered is set once the session sent any reply word for the frame (a refusal's class or
	// summary is none), under framesMu.
	answered bool
	// streamID and streamSeq name the stored message the frame carries (publishFrame). A redelivery
	// of it is another frame with another token, so the message's refusals are kept by these
	// (sessionRelays.refusals).
	streamID   string
	streamSeq  uint64
	proofReply string
	proofEpoch string
	// summaryHeard is set, under framesMu, once onReply has logged a refusal summary sent on the
	// frame's reply subject, so a frame has one summary logged whatever is sent after it.
	summaryHeard bool
	// gapMark is the repository gap mark the frame carried (the owed mark publishFrame was given),
	// "" for a frame that carried none and for a stream retention gap. The relay clears the mark
	// when it publishes the frame; a nak means the session did not take it (a slow consumer, or the
	// socket withholding it on a replica with no fresh answer), so onReply re-marks the session by
	// this, and the mark is not lost to a frame that never reached the client.
	gapMark        string
	reply, subject string
	storedAt       time.Time
	gap            bool
	gapReason      bus.RelayGapReason
	probed         bool
	probeReply     string
	probeReceipt   bool
	nakUntil       time.Time
	noticeReply    string
	receipt        bus.KeptReceipt
	item           contracts.Envelope
}

// Each consumer can have this many outstanding publications. No session can evict another's
// capabilities, and rewinding a publication does not allocate another capability.
const relayProofLimit = bus.SessionConsumerMaxAckPending

type relayReceiptPublication struct {
	attempt     bus.DirectSendAttempt
	publication bus.DirectSendPublication
}

type relaySendProof struct {
	key     relayReceiptPublication
	subject string
	settled bool
}

// All access is under framesMu. Keep settled decisions until a confirmed ack floor passes
// them; sending done locally does not mean the consumer got the ack.
type relaySessionProofs struct {
	receiver, streamID string
	byPublication      map[relayReceiptPublication]*relaySendProof
	byToken            map[string]*relaySendProof
	// Never enroll a delivery again after sending it without a proof under pressure.
	skippedThrough uint64
}

func newRelaySessionProofs(receiver, streamID string) *relaySessionProofs {
	return &relaySessionProofs{
		receiver: receiver, streamID: streamID,
		byPublication: make(map[relayReceiptPublication]*relaySendProof),
		byToken:       make(map[string]*relaySendProof),
	}
}

func (s *relaySessionProofs) add(inbox string, key relayReceiptPublication) *relaySendProof {
	if proof := s.byPublication[key]; proof != nil {
		return proof
	}
	seq := key.publication.Sequence
	if seq <= s.skippedThrough {
		return nil
	}
	if len(s.byPublication) >= relayProofLimit {
		s.skippedThrough = seq
		return nil
	}
	subject := bus.SessionReplySubject(inbox+"."+key.attempt.Session, "first")
	proof := &relaySendProof{key: key, subject: subject}
	s.byPublication[key] = proof
	s.byToken[replyLastToken(subject)] = proof
	return proof
}

func (s *relaySessionProofs) prune(floor uint64) {
	for key, proof := range s.byPublication {
		if key.publication.Sequence <= floor {
			delete(s.byToken, replyLastToken(proof.subject))
			delete(s.byPublication, key)
		}
	}
	if s.skippedThrough <= floor {
		s.skippedThrough = 0
	}
}

func replyLastToken(subject string) string {
	return subject[strings.LastIndexByte(subject, '.')+1:]
}

func relayProofToken(suffix string) (string, bool) {
	token, found := strings.CutPrefix(suffix, "first.")
	return token, found && bus.FirstHandlingToken(token)
}

func relayTransportProofToken(suffix string) (string, bool) {
	proof, ack, found := strings.Cut(suffix, ".")
	return proof, found && bus.FirstHandlingToken(proof) && bus.FirstHandlingToken(ack)
}

// relayEdgeInFlight is how many of a session's frames an edge listener's relay holds in flight,
// awaiting done or nak: its session consumers' MaxAckPending (bus.SessionConsumers.SetMaxAckPending),
// in place of bus.SessionConsumerMaxAckPending. A relay socket buffers what a client has not read
// yet (relaySocketPendingMsgs, relaySocketPendingBytes), so a restart at the ack floor sends a
// prompt client no more than its socket holds, however large the session's backlog.
const relayEdgeInFlight = 16

func startSessionRelays(delivery *sessionDelivery, cfg listenerDeliveryHandlerConfig) (*sessionRelays, error) {
	inbox := delivery.consumers.NewInbox()
	if cfg.edge != nil {
		inbox = natsgrant.EdgeRelayReplyPrefix(cfg.machineID) + "." + nuid.Next()
		delivery.consumers.SetMaxAckPending(relayEdgeInFlight)
	}
	m := &sessionRelays{
		delivery:      delivery,
		checkCounters: delivery.checkCounters,
		cfg:           cfg,
		registry:      cfg.registry,
		sessions:      cfg.sessions,
		machineID:     cfg.machineID,
		logger:        cfg.logger,
		inbox:         inbox,
		replyPrefix:   inbox + ".",
		pauseFirst:    relayPauseFirst,
		nakDelay:      relayNakDelay,
		pauseMax:      relayPauseMax,
		receiptWait:   relayReceiptWait,
		handOverWait:  bus.SessionPullDrainWait,
		loopDone:      make(chan struct{}),
		events:        map[string]relayNotice{},
		wake:          make(chan struct{}, 1),
		relays:        map[string]*relayRun{},
		restarts:      make(chan struct{}, relayRestartLimit),
		frames:        map[string]*relayFrame{},
		noticeFrames:  map[string]string{},
	}
	m.reMark = m.reMarkWithheldGap
	if err := delivery.consumers.SubscribeReplies(inbox+".>", m.onReply); err != nil {
		return nil, err
	}
	m.ctx, m.cancel = context.WithCancelCause(context.Background())
	m.handOverCtx, m.handOverEnd = context.WithCancelCause(context.Background())
	m.stopChange = cfg.sessions.OnChange(m.onChange)
	delivery.relay = m
	go m.loop()
	return m, nil
}

func (m *sessionRelays) clk() clock.Clock {
	if m.clock == nil {
		return clock.Real()
	}
	return m.clock
}

func (m *sessionRelays) setOwned(owned bool) {
	if m == nil {
		return
	}
	m.framesMu.Lock()
	changed := m.owned.Swap(owned) != owned
	if changed && !owned {
		m.receiptBinding++
		m.proofs = nil
	}
	m.framesMu.Unlock()
	if !changed {
		return
	}
	if owned {
		m.sweep.bindingGained()
	} else {
		m.delivery.registrations.clear()
		m.sweep.bindingLost()
	}
	m.logger.Info("session relays follow the durable binding", slog.Bool("relaying", owned))
	m.eventsMu.Lock()
	m.ownershipChanged = true
	m.eventsMu.Unlock()
	m.signal()
}

func (m *sessionRelays) registered(sessionID string, epochChanged bool, heard uint64) {
	event := relayResume
	if epochChanged {
		event |= relayRestart
	}
	m.enqueue(sessionID, event, heard)
}

func (m *sessionRelays) onChange(sessionID string) {
	if m.owned.Load() {
		m.enqueue(sessionID, relayCheck, 0)
	}
}

func (m *sessionRelays) enqueue(sessionID string, event relayEvent, heard uint64) {
	m.eventsMu.Lock()
	if m.events == nil {
		m.eventsMu.Unlock()
		return
	}
	notice := m.events[sessionID]
	notice.event |= event
	if event&relayResume != 0 {
		notice.woke = max(notice.woke, heard)
	}
	if event&relayRestart != 0 {
		notice.heard = max(notice.heard, heard)
	}
	m.events[sessionID] = notice
	m.eventsMu.Unlock()
	m.signal()
}

func (m *sessionRelays) signal() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

func (m *sessionRelays) stop(ctx context.Context) {
	if m == nil {
		return
	}
	m.stopChange()
	m.eventsMu.Lock()
	m.events = nil
	m.eventsMu.Unlock()
	ended := fmt.Errorf("the listener's stop gave its relays' hand-overs %s", m.handOverWait)
	end := m.clk().AfterFunc(m.handOverWait, func() { m.handOverEnd(ended) })
	defer func() {
		end.Stop()
		m.handOverEnd(ended)
	}()
	m.cancel(relayCancelListenerStopping)
	if !closedWithin(ctx, m.loopDone) {
		m.logger.Warn("session relay loop still running at shutdown")
		return
	}
	if !m.runs.wait(ctx) {
		m.logger.Warn("session relays still running at shutdown")
	}
	if !m.lines.wait(ctx) {
		m.logger.Warn("session relay lines still being written at shutdown")
	}
}

func (m *sessionRelays) loop() {
	defer close(m.loopDone)
	prune := time.NewTicker(relayPruneInterval)
	defer prune.Stop()
	for {
		select {
		case <-m.ctx.Done():
			m.stopAll(relayCancelListenerStopping)
			return
		case now := <-prune.C:
			m.sessions.PruneLapsed()
			m.pruneAdmissions(now)
			continue
		case <-m.wake:
		}
		m.eventsMu.Lock()
		events, ownershipChanged := m.events, m.ownershipChanged
		m.ownershipChanged = false
		if events == nil {
			m.eventsMu.Unlock()
			continue
		}
		m.events = map[string]relayNotice{}
		m.eventsMu.Unlock()
		if ownershipChanged {
			if !m.owned.Load() {
				m.stopAll(relayCancelBindingLost)
				continue
			}
			entries, err := m.sessions.List()
			if err != nil {
				m.logger.Warn("session relays could not list the session cache", slog.String("error", err.Error()))
			}
			for _, entry := range entries {
				if _, ok := events[entry.SessionID]; !ok && (entry.Delivery == session.DeliveryConsumer || m.relays[entry.SessionID] != nil) {
					events[entry.SessionID] = relayNotice{}
				}
			}
			m.listedAt = m.delivery.mark()
			m.listed = m.listConsumers()
			m.sweep.bindingListed(m.listed)
		}
		for sessionID, notice := range events {
			m.apply(sessionID, notice)
		}
		m.listed = nil
	}
}

func (m *sessionRelays) apply(sessionID string, notice relayNotice) {
	event := notice.event
	run := m.relays[sessionID]
	if ours, why := m.wanted(sessionID); !ours {
		m.framesMu.Lock()
		if run != nil {
			run.cancel(why)
		}
		delete(m.proofs, sessionID)
		m.framesMu.Unlock()
		if run != nil {
			delete(m.relays, sessionID)
			m.endReturnedRefusals(run, why)
		}
		m.forgetRepositoryGap(sessionID)
		m.repositoryGapsMu.Lock()
		delete(m.givenBack, sessionID)
		m.repositoryGapsMu.Unlock()
		return
	}
	if event&relayRestart != 0 {
		m.framesMu.Lock()
		if proofs := m.proofs[sessionID]; proofs != nil && proofs.receiver != m.receiptReceiver(sessionID) {
			delete(m.proofs, sessionID)
		}
		m.framesMu.Unlock()
	}
	switch {
	case run == nil:
		m.start(sessionID, nil)
	case run.ended():
		if event&relayResume != 0 && run.owes(notice.woke) {
			m.start(sessionID, run.done)
		}
	case event&relayRestart != 0 && run.restartedBefore(notice.heard):
		run.cancel(relayCancelNewEpoch)
		m.start(sessionID, run.done)
	case event&relayResume != 0:
		if !run.wake(notice.woke) && run.owes(notice.woke) {
			m.start(sessionID, run.done)
		}
	}
}

func (m *sessionRelays) pruneAdmissions(now time.Time) {
	gone := func(sessionID string) bool {
		_, err := m.sessions.Get(sessionID)
		return err != nil
	}
	m.delivery.admissions.prune(now.Add(-edgeAdmissionGrace), gone)
}

func (m *sessionRelays) stopAll(reason relayCancelReason) {
	for sessionID, run := range m.relays {
		run.cancel(reason)
		delete(m.relays, sessionID)
		m.endReturnedRefusals(run, reason)
	}
}

func (m *sessionRelays) wanted(sessionID string) (bool, relayCancelReason) {
	if !m.owned.Load() {
		return false, relayCancelBindingLost
	}
	entry, err := m.sessions.Get(sessionID)
	if err != nil {
		return false, relayCancelSessionGone
	}
	if entry.Delivery != session.DeliveryConsumer || entry.MachineID != m.machineID {
		return false, relayCancelNotOurs
	}
	return true, relayCancelUnknown
}

// receiptReceiver reads the live local session cache, not JetStream. The connection suffix
// can change while the process that received the Send stays the same.
func (m *sessionRelays) receiptReceiver(sessionID string) string {
	if !m.owned.Load() || m.ctx.Err() != nil {
		return ""
	}
	entry, err := m.sessions.Get(sessionID)
	if err != nil || entry.Delivery != session.DeliveryConsumer || entry.MachineID != m.machineID ||
		!bus.FirstHandlingEpoch(entry.Epoch) {
		return ""
	}
	return receiptEpochReceiver(entry.Epoch)
}

func receiptEpochReceiver(epoch string) string {
	receiver, _, _ := strings.Cut(epoch, ".")
	return receiver
}

// proofSetLocked admits only a publication for the current receiver and binding.
func (m *sessionRelays) proofSetLocked(run *relayRun, pub bus.DirectSendPublication) *relaySessionProofs {
	if run.receiptBinding != m.receiptBinding {
		return nil
	}
	receiver := m.receiptReceiver(run.sessionID)
	if receiver == "" || receiver != receiptEpochReceiver(pub.Epoch) {
		return nil
	}
	proofs := m.proofs[run.sessionID]
	if proofs == nil || proofs.receiver != receiver || proofs.streamID != pub.StreamID {
		proofs = newRelaySessionProofs(receiver, pub.StreamID)
		if m.proofs == nil {
			m.proofs = make(map[string]*relaySessionProofs)
		}
		m.proofs[run.sessionID] = proofs
	}
	return proofs
}

func (m *sessionRelays) pruneProofs(run *relayRun, start bus.SessionConsumerStart) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	if run.receiptBinding != m.receiptBinding {
		return
	}
	if proofs := m.proofs[run.sessionID]; proofs != nil {
		if proofs.streamID != start.StreamID {
			delete(m.proofs, run.sessionID)
		} else {
			proofs.prune(start.AckFloor)
		}
	}
}

// Under pressure, reclaim confirmed acknowledgements before deciding whether the new frame
// can offer a proof. This runs on the relay goroutine, not on the shared reply callback.
func (m *sessionRelays) proofForFrame(ctx context.Context, run *relayRun, key relayReceiptPublication) string {
	if key.publication.Epoch == "" || ctx.Err() != nil {
		return ""
	}
	m.framesMu.Lock()
	proofs := m.proofSetLocked(run, key.publication)
	if proofs == nil {
		m.framesMu.Unlock()
		return ""
	}
	if proof := proofs.byPublication[key]; proof != nil {
		m.framesMu.Unlock()
		return proof.subject
	}
	if len(proofs.byPublication) >= relayProofLimit {
		now := m.clk().Now()
		if !now.Before(run.proofFloorRead) {
			run.proofFloorRead = now.Add(time.Second)
			m.framesMu.Unlock()
			read, cancel := clock.WithShownTimeout(m.clk(), ctx, relayRestartCallBudget())
			info, err := m.delivery.consumers.Info(read, run.sessionID)
			cancel()
			m.framesMu.Lock()
			// Ownership may have changed during the read. Its answer must not prune a new set.
			if m.proofs[run.sessionID] != proofs || ctx.Err() != nil ||
				run.receiptBinding != m.receiptBinding || m.receiptReceiver(run.sessionID) != proofs.receiver {
				m.framesMu.Unlock()
				return ""
			}
			if err == nil && info.Name == run.consumerName && info.Created.Equal(run.consumerCreated) {
				proofs.prune(info.AckFloor.Stream)
			}
		}
	}
	proof := proofs.add(m.inbox, key)
	m.framesMu.Unlock()
	if proof == nil {
		return ""
	}
	return proof.subject
}

// listConsumers reads every session consumer at once (bus.SessionConsumers.ListSessionConsumers)
// for the relays that gaining the durable binding starts together, so a relay whose consumer a
// restart would keep unchanged starts pulling with no call of its own (sessionRelays.restart). It
// returns nil when the list fails, and each relay then reads its own consumer; a list the NATS
// user may not make is logged once. A list whose connection was lost
// (bus.ErrRequestLostWithConnection) is made again once the connection is back, inside the list's
// budget (bus.Reconnected): it holds nothing while it waits, and the session consumers' client
// answers a list made while its connection is down with that error at once.
func (m *sessionRelays) listConsumers() map[string]*jetstream.ConsumerInfo {
	ctx, cancel := clock.WithShownTimeout(m.clk(), m.ctx, sessionConsumerCallTimeout)
	defer cancel()
	listed, err := m.delivery.consumers.ListSessionConsumers(ctx)
	for bus.Reconnected(ctx, err) {
		listed, err = m.delivery.consumers.ListSessionConsumers(ctx)
	}
	switch {
	case err == nil:
		return listed
	case consumerGrantRefused(err):
		if !m.listRefusedLogged {
			m.listRefusedLogged = true
			m.logger.Warn("the NATS user may not list session consumers; each relay reads its own consumer at the listener's start", slog.String("error", err.Error()))
		}
	default:
		m.logger.Warn("session relays could not list the session consumers; each relay reads its own", slog.String("error", err.Error()))
	}
	return nil
}

func (m *sessionRelays) start(sessionID string, previous <-chan struct{}) {
	ctx, cancel := context.WithCancelCause(m.ctx)
	m.runStarts++
	run := &relayRun{sessionID: sessionID, cancel: cancel, done: make(chan struct{}), resume: make(chan uint64, 1), replied: make(chan struct{}, 1), listed: m.listed[sessionID], listedAt: m.listedAt, startID: m.runStarts}
	m.framesMu.Lock()
	run.receiptBinding = m.receiptBinding
	m.framesMu.Unlock()
	m.relays[sessionID] = run
	m.runs.Go(func() {
		defer close(run.done)
		if previous != nil {
			<-previous
		}
		m.relay(ctx, run)
		if heard, woken := run.exit(); woken && ctx.Err() == nil {
			m.enqueue(sessionID, relayResume, heard)
		}
	})
}

func (m *sessionRelays) relay(ctx context.Context, run *relayRun) {
	sessionLost, sessionLostFor := false, relayCancelUnknown
	defer func() { m.settleRefusals(ctx, run, sessionLost, sessionLostFor) }()
	defer func() {
		if run.lost == nil {
			m.forget(run)
			return
		}
		if ctx.Err() != nil {
			m.handOver(run, run.lost, relayCancelledFor(ctx))
		} else {
			m.forget(run)
			run.lost.Stop()
		}
		run.lost = nil
	}()
	retry, pause, paused, resumed := relayRetryFirst, m.pauseFirst, false, false
	afterLoss, lastLossOnMain := false, false
	probeNext, probeWoken := false, false
	for {
		run.heardAt = time.Time{}
		var outcome relayOutcome
		if probeNext {
			outcome = m.probeNATS(ctx, run, probeWoken)
		} else {
			if !m.settleProbeBeforeRewind(ctx, run) {
				return
			}
			outcome = m.relayNATS(ctx, run)
		}
		probeNext, probeWoken = false, false
		if !run.heardAt.IsZero() && run.heardAt.Sub(run.lockedAt) >= relayRetryMax {
			retry = relayRetryFirst
		}
		reconnected := outcome == relayReconnected
		lost, onMain := run.connLost, run.connLostOnMain
		run.connLost = nil
		quickLoss := reconnected && afterLoss && onMain == lastLossOnMain && !run.sentFrame && m.clk().Now().Sub(run.lockedAt) < relayRetryFirst
		if reconnected {
			lastLossOnMain = onMain
		}
		if quickLoss {
			m.logger.Info("session relay backed off: it lost its connection again soon after its restart took the session's lock, with no frame sent, so it waits out the retry backoff before it restarts",
				slog.String("session_id", run.sessionID),
				slog.String("backoff", retry.String()))
		}
		switch outcome {
		case relayEnded:
			if ctx.Err() == nil {
				m.delivery.registrations.mark(run.sessionID)
			}
			return
		case relayReconnected:
			if m.beforeReconnectWait != nil {
				m.beforeReconnectWait(run.sessionID)
			}
			bus.Reconnected(ctx, lost)
			if ctx.Err() != nil {
				return
			}
			if !quickLoss {
				retry = relayRetryFirst
				break
			}
			if !run.waitRetry(ctx, m.clk(), retry) {
				return
			}
			retry = min(retry*2, relayRetryMax)
		case relayPaused:
			if run.answered.Swap(false) {
				pause, paused, resumed = m.pauseFirst, false, false
			}
			if !paused {
				paused = true
				m.logger.Info("session relay paused: the session answered no frame within the receipt wait; it sends again after the pause backoff, or at once at a registration of the session, or at the edge a role claim, heard after the frame it paused on went out",
					slog.String("session_id", run.sessionID),
					slog.String("receipt_wait", m.receiptWait.String()),
					slog.String("backoff", pause.String()))
			}
			goesOn, woken := run.waitPause(ctx, m.clk(), pause, run.pausedOn)
			if !goesOn {
				return
			}
			if woken && !resumed {
				resumed = true
				m.logger.Info("session relay resumed: the session registered, or at the edge claimed a role, after the frame the relay paused on went out, so it sends again at once rather than after the pause backoff",
					slog.String("session_id", run.sessionID),
					slog.String("backoff", pause.String()))
			}
			pause = min(pause*2, m.pauseMax)
			if probeNext = !m.probeAnswered(run); probeNext {
				probeWoken = woken
			} else {
				m.logRewind(run.sessionID, relayRewindReply)
			}
		case relayRetry:
			if !run.waitRetry(ctx, m.clk(), retry) {
				return
			}
			retry = min(retry*2, relayRetryMax)
		}
		afterLoss = reconnected
		if ours, why := m.wanted(run.sessionID); !ours {
			sessionLost, sessionLostFor = true, why
			if run.lost != nil && ctx.Err() == nil {
				m.handOver(run, run.lost, why)
				run.lost = nil
			}
			return
		}
	}
}

// restart restarts the session's consumer at its ack floor with its current filter and starts
// pulling it. A pull of nil comes with the outcome to return: relayEnded when the relay was stopped
// or pauses (the session has no consumer, which its next registration creates, or the grant does
// not carry session consumers), relayReconnected when a request of it lost its connection
// (relayRun.connLost), and relayRetry otherwise. Every one of them returns with the session's
// lock and the restart's turn released, so a restart whose request a disconnect cut off holds
// neither while the relay waits for the connection to come back (relay), and a registration of
// the session takes the lock at once.
//
// The restart that follows a pull of the run that itself ended (relayRun.lost) keeps the consumer
// only when nothing awaits an ack and the server reports no waiting pull request for it
// (bus.SessionConsumers.RestartAtFloorDroppingRequests), and otherwise creates it again at its
// floor: a pull lost with its connection can leave the server a request that the old connection's
// subscription reaches until the server reads that connection's close, which nothing on the
// client can take away, and a consumer kept with that request waiting would hand it the next
// message stored, which the session would then be sent only once the consumer's ack wait had
// passed. Every other restart keeps a consumer with nothing awaiting an ack
// (bus.SessionConsumers.RestartAtFloor).
//
// A restart that read the floor and then failed, its delete or its create, leaves the consumer's
// start pending (bus.SessionConsumers.RestartAtFloor): the retry creates a consumer it finds
// missing at that start rather than pausing, and so does a registration's create meanwhile, so no
// restart loses the session's position. Only a consumer missing with no start pending (never
// created, or removed after its inactive threshold) pauses the relay until the next registration.
//
// The restart reads the session's stored topics from the bucket under the session's lock, as an
// unsubscribe reads them before it writes the filter, and a registration holds that lock from the
// filter it sets, on the plan it is about to store, through that plan's write (registerPass): so
// the restart never reads the row between a registration's filter and that registration's write,
// and the filter it writes is the row as the bucket held it when it read it under that lock. The
// lock orders only this listener's calls, so the write is fenced on the row it was built from
// against a registration made on another listener (storedFilter, settleFilter). The restart takes
// its mark (sessionDelivery.mark) first, under the lock, and once it succeeds records it
// (relayRun.restartedAt) before it releases that lock. A registration takes its own mark under the
// same lock (sessionDelivery.consumerFor), so one that takes the lock after the restart has a
// later mark, and the loop that hears it already reads this restart's mark: a new epoch it
// registered restarts the run (relayRun.restartedBefore). Recorded after the release instead, the
// mark could still be missing when the loop hears a registration that took the lock in between; on
// the run's first restart that registration's new epoch would then only wake the run, and the
// restart's pull would drop the wake (relayRun.dropWake).
// Each branch starts its call budget (relayRestartCallBudget) on the relay's clock after taking
// the session's lock. The pull it starts is not one of those calls: it lasts as long as the run, so
// it is started under the run's context, ctx, which only the run's end ends. A pull of a run that
// has ended sends nothing (bus.SessionConsumers.Pull), and the restart returns relayEnded
// (restartFailed); a pull started after the budget ran out, which a settle whose read of the
// interest row outlived the budget lets the restart reach (fenceFilterWrite leaves that filter
// unjudged), still pulls, rather than waiting out a retry backoff on a hub that is only slow.
//
// The first restart of a run the burst of gaining the durable binding started has the session's
// consumer as that burst listed it (relayRun.listed): when the restart would keep it unchanged
// (bus.SessionConsumers.KeepListed), the relay takes no turn and sends no call before it pulls,
// and its mark is the one taken before that list (relayRun.listedAt), recorded before the release
// as well.
func (m *sessionRelays) restart(ctx context.Context, run *relayRun) (bus.SessionConsumerStart, *bus.SessionPull, relayOutcome) {
	sessionID := run.sessionID
	if listed := run.listed; listed != nil {
		run.listed = nil
		unlock := m.delivery.locks.lock(sessionID)
		run.lockedAt, run.sentFrame = m.clk().Now(), false
		callCtx, cancel := clock.WithShownTimeout(m.clk(), ctx, relayRestartCallBudget())
		defer cancel()
		locked := bus.WithLockHeld(callCtx)
		filter, _, err := m.storedFilter(locked, sessionID)
		if err != nil {
			unlock()
			return m.storedFilterFailed(run, err)
		}
		start, kept, err := m.delivery.consumers.KeepListed(locked, sessionID, filter, listed)
		if err == nil && kept {
			run.restartedAt.Store(run.listedAt)
		}
		unlock()
		if err == nil && kept {
			run.consumerName, run.consumerCreated, run.filter = start.Name, start.CreatedAt, filter
			var pull *bus.SessionPull
			if pull, err = m.delivery.consumers.Pull(ctx, sessionID, start.Name); err == nil {
				run.dropWake()
				return start, pull, relayRetry
			}
		}
		if err != nil {
			return m.restartFailed(ctx, run, err)
		}
	}
	if run.lost != nil {
		detachCtx, cancelDetach := clock.WithShownTimeout(m.clk(), ctx, relayRestartCallBudget())
		connected := run.lost.WaitConnected(detachCtx)
		if connected {
			_ = run.lost.Detach(detachCtx)
		}
		cancelDetach()
		if !connected && ctx.Err() == nil {
			if lost := run.lost.Lost(); lost != nil {
				return bus.SessionConsumerStart{}, nil, m.connectionLost(run, "detach the pull the restart keeps", lost, false)
			}
		}
	}
	select {
	case m.restarts <- struct{}{}:
	case <-ctx.Done():
		return bus.SessionConsumerStart{}, nil, relayEnded
	}
	defer func() { <-m.restarts }()
	unlock := m.delivery.locks.lock(sessionID)
	run.lockedAt, run.sentFrame = m.clk().Now(), false
	if m.delivery.inFlight(sessionID) != nil {
		unlock()
		m.logger.Info("session relay paused: the session's consumer create is in flight; its landing starts the relay", slog.String("session_id", sessionID))
		return bus.SessionConsumerStart{}, nil, relayEnded
	}
	at := m.delivery.mark()
	callCtx, cancel := clock.WithShownTimeout(m.clk(), ctx, relayRestartCallBudget())
	defer cancel()
	locked := bus.WithLockHeld(callCtx)
	filter, revision, err := m.storedFilter(locked, sessionID)
	if err != nil {
		unlock()
		return m.storedFilterFailed(run, err)
	}
	var start bus.SessionConsumerStart
	if run.lost != nil {
		start, err = m.delivery.consumers.RestartAtFloorDroppingRequests(locked, sessionID, filter)
	} else {
		start, err = m.delivery.consumers.RestartAtFloor(locked, sessionID, filter)
	}
	if start.Created || err != nil && !consumerCallAnswered(err) {
		m.delivery.registrations.mark(sessionID)
	}
	var settleLost error
	if err == nil || !consumerCallAnswered(err) {
		settleLost = m.settleFilter(locked, sessionID, revision)
	}
	if err == nil && settleLost == nil {
		run.restartedAt.Store(at)
	}
	unlock()
	if err == nil && settleLost != nil {
		return bus.SessionConsumerStart{}, nil, m.connectionLost(run, "settle the session's filter", settleLost, true)
	}
	if err == nil {
		run.consumerName, run.consumerCreated, run.filter = start.Name, start.CreatedAt, filter
		var pull *bus.SessionPull
		if pull, err = m.delivery.consumers.Pull(ctx, sessionID, start.Name); err == nil {
			run.dropWake()
			return start, pull, relayRetry
		}
	}
	return m.restartFailed(ctx, run, err)
}

func (m *sessionRelays) recordLastFloor(ctx context.Context, sessionID string, start bus.SessionConsumerStart) {
	if start.Created || start.StartSeq == 0 {
		return
	}
	for {
		err := m.delivery.consumers.RecordLastFloor(ctx, sessionID, start.Name, start.StartSeq-1, start.StreamID)
		if err == nil {
			return
		}
		if lostConnection(err) != nil {
			m.logger.Info("session relay waits for its NATS connection to record the consumer's last floor",
				slog.String("session_id", sessionID), slog.String("consumer", start.Name), slog.String("error", err.Error()))
			if bus.Reconnected(ctx, err) {
				continue
			}
		}
		m.logger.Warn("session relay could not record the consumer's last floor; its record's start stands",
			slog.String("session_id", sessionID), slog.String("consumer", start.Name), slog.String("error", err.Error()))
		return
	}
}

func relayRestartCallBudget() time.Duration {
	return storeRequestWaitOr(sessionConsumerCallTimeout)
}

func (m *sessionRelays) storedFilter(ctx context.Context, sessionID string) ([]string, uint64, error) {
	topics, revision, err := storedTopics(ctx, m.registry, sessionID)
	if err != nil {
		if !errors.Is(err, bus.ErrRequestLostWithConnection) {
			m.logger.Warn("session relay could not read the session's interests; retrying", slog.String("session_id", sessionID), slog.String("error", err.Error()))
		}
		return nil, 0, err
	}
	if m.delivery.afterStoredRowRead != nil {
		m.delivery.afterStoredRowRead()
	}
	filtered, err := m.delivery.storedRowFilter(ctx, m.registry, sessionID, topics)
	if err != nil {
		if !errors.Is(err, bus.ErrRequestLostWithConnection) {
			m.logger.Warn("session relay could not filter the session's stored interests; retrying", slog.String("session_id", sessionID), slog.String("error", err.Error()))
		}
		return nil, 0, err
	}
	return filtered, revision, nil
}

func (m *sessionRelays) storedFilterFailed(run *relayRun, err error) (bus.SessionConsumerStart, *bus.SessionPull, relayOutcome) {
	if errors.Is(err, bus.ErrRequestLostWithConnection) {
		return bus.SessionConsumerStart{}, nil, m.connectionLost(run, "read the session's interests", err, true)
	}
	return bus.SessionConsumerStart{}, nil, relayRetry
}

func (m *sessionRelays) connectionLost(run *relayRun, doing string, err error, onMain bool) relayOutcome {
	m.logger.Info("session relay lost its NATS connection to "+doing+"; it restarts at the ack floor once the connection is back",
		slog.String("session_id", run.sessionID), slog.String("error", err.Error()))
	run.connLost, run.connLostOnMain = err, onMain
	return relayReconnected
}

// settleFilter holds a restart's filter write to the interest row it was built from: wrote is the
// KV revision of that row, and while the bucket answers a higher one the consumer's filter is set
// again from the newest row (fenceFilterWrite), since the restart's write may be an older row's
// filter over the one a registration on another listener set. The correction is a filter update
// and no second restart: the consumer the restart left keeps the position it has, which is where
// the restart put it.
//
// The caller holds the session's lock, as it does for the restart's own call, so the corrections
// are ordered with every other consumer call this listener makes for the session, and each one
// is the step every writer of the stored row's filter takes (storedFilterStep): a consumer gone
// by the time a correction is sent is left to the session's next registration, as the restart
// itself leaves it. A restart whose answer did not come back is settled here too, since it may
// have created the consumer on the filter it carried (restart, consumerCallAnswered).
//
// It returns the first error of a request of the fence whose connection was lost
// (bus.ErrRequestLostWithConnection), a correction's or the fence's own read of the bucket after
// a write, and nil for every other end: the restart then returns relayReconnected, and the relay
// restarts once the connection is back, holding no turn and no lock while it waits, which settles
// the filter again.
func (m *sessionRelays) settleFilter(ctx context.Context, sessionID string, wrote uint64) error {
	restart := true
	var lost error
	end := m.delivery.fenceFilterWrite(ctx, m.registry, sessionID, filterAfterRestart, func() (uint64, filterWriteOutcome) {
		if restart {
			restart = false
			return wrote, filterWriteLanded
		}
		revision, outcome, err := m.delivery.storedFilterStep(ctx, m.registry, sessionID, filterAfterRestart)
		lost = cmp.Or(lost, lostConnection(err))
		return revision, outcome
	})
	return cmp.Or(lost, lostConnection(end))
}

func (m *sessionRelays) restartFailed(ctx context.Context, run *relayRun, err error) (bus.SessionConsumerStart, *bus.SessionPull, relayOutcome) {
	sessionID := run.sessionID
	switch {
	case ctx.Err() != nil:
		return bus.SessionConsumerStart{}, nil, relayEnded
	case errors.Is(err, bus.ErrSessionConsumerNotFound) || errors.Is(err, bus.ErrNoSessionConsumerName):
		m.delivery.registrations.mark(sessionID)
		m.logger.Info("session relay paused: the session has no consumer; its next registration creates one", slog.String("session_id", sessionID))
		return bus.SessionConsumerStart{}, nil, relayEnded
	case errors.Is(err, bus.ErrRequestLostWithConnection):
		return bus.SessionConsumerStart{}, nil, m.connectionLost(run, "restart the session's consumer", err, false)
	case consumerGrantRefused(err):
		m.delivery.registrations.mark(sessionID)
		m.delivery.refused(sessionID, err)
		return bus.SessionConsumerStart{}, nil, relayEnded
	default:
		m.logger.Warn("session relay could not restart the session's consumer; retrying", slog.String("session_id", sessionID), slog.String("error", err.Error()))
		return bus.SessionConsumerStart{}, nil, relayRetry
	}
}

func (m *sessionRelays) rememberProbe(run *relayRun, sent uint64) bool {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	if len(run.unanswered) == 0 {
		return false
	}
	frame := run.unanswered[0]
	if frame.answered || frame.sentMark != sent {
		return false
	}
	for token, held := range run.outstanding {
		if held != frame {
			delete(m.frames, token)
			delete(m.noticeFrames, held.noticeToken())
			delete(run.outstanding, token)
		}
	}
	run.unanswered = nil
	frame.probed = true
	run.probe, run.pausedOn = frame, frame.sentMark
	return true
}

func (m *sessionRelays) probeAnswered(run *relayRun) bool {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	return run.probe == nil || run.probe.answered
}

func (m *sessionRelays) retireProbe(run *relayRun) (*relayFrame, string, time.Time) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	frame := run.probe
	if frame == nil {
		return nil, "", time.Time{}
	}
	for token, held := range run.outstanding {
		delete(m.frames, token)
		delete(m.noticeFrames, held.noticeToken())
	}
	run.outstanding = nil
	run.unanswered = nil
	run.probe = nil
	select {
	case <-run.replied:
	default:
	}
	return frame, frame.probeReply, frame.nakUntil
}

type probeIncarnation uint8

const (
	probeMatches probeIncarnation = iota
	probeMismatch
	probeUnknown
)

func (m *sessionRelays) probeIncarnationMatches(ctx context.Context, run *relayRun, frame *relayFrame) (*jetstream.ConsumerInfo, *nats.RawStreamMsg, probeIncarnation) {
	if run.consumerCreated.IsZero() {
		return nil, nil, probeMismatch
	}
	unread := func(read string, err error) (*jetstream.ConsumerInfo, *nats.RawStreamMsg, probeIncarnation) {
		m.logger.Warn("session relay could not read whether the delivery of the frame it paused on still stands",
			slog.String("session_id", run.sessionID), slog.String("read", read), slog.String("error", err.Error()))
		return nil, nil, probeUnknown
	}
	info, err := m.delivery.consumers.Info(ctx, run.sessionID)
	switch {
	case errors.Is(err, bus.ErrSessionConsumerNotFound) || errors.Is(err, bus.ErrNoSessionConsumerName):
		return nil, nil, probeMismatch
	case err != nil:
		return unread("consumer", err)
	case info.Name != run.consumerName || !info.Created.Equal(run.consumerCreated):
		return nil, nil, probeMismatch
	}
	streamID, err := m.cfg.client.StreamID(ctx)
	switch {
	case errors.Is(err, bus.ErrNoStreamID):
		return nil, nil, probeMismatch
	case err != nil:
		return unread("stream", err)
	case streamID != frame.streamID:
		return nil, nil, probeMismatch
	}
	stored, _, err := bus.BoundedOnConnection(ctx, m.cfg.client, func() (*nats.RawStreamMsg, error) {
		return m.cfg.client.JS().GetMsg(bus.Stream, frame.streamSeq, nats.Context(ctx))
	})
	switch {
	case errors.Is(err, nats.ErrMsgNotFound):
		return nil, nil, probeMismatch
	case err != nil:
		return unread("message", err)
	case stored.Sequence != frame.streamSeq || stored.Subject != frame.subject || !stored.Time.Equal(frame.storedAt):
		return nil, nil, probeMismatch
	}
	return info, stored, probeMatches
}

func (m *sessionRelays) logRewind(sessionID string, cause relayRewindCause) {
	m.logger.Info("session relay ends its pause probe and restarts at the ack floor",
		slog.String("session_id", sessionID),
		slog.String("cause", cause.String()))
}

func (m *sessionRelays) settleProbeBeforeRewind(ctx context.Context, run *relayRun) bool {
	frame, reply, nakUntil := m.retireProbe(run)
	if frame == nil {
		return true
	}
	if !m.waitProbeRetry(ctx, nakUntil) {
		return false
	}
	if ours, _ := m.wanted(run.sessionID); !ours {
		return false
	}
	if reply != relayReplyDone {
		return true
	}
	if m.repositories != nil {
		if _, admitted := m.delivery.admissions.of(run.sessionID); !admitted {
			return true
		}
	}
	unlock := m.delivery.locks.lock(run.sessionID)
	callCtx, cancel := clock.WithShownTimeout(m.clk(), ctx, relayRestartCallBudget())
	_, _, incarnation := m.probeIncarnationMatches(bus.WithLockHeld(callCtx), run, frame)
	if incarnation == probeMatches {
		if frame.probeReceipt {
			nakUntil = m.settleOwedReceipt(bus.WithLockHeld(callCtx), frame)
		} else {
			m.answerConsumer(frame, relayReplyDone, frame.acker.Ack())
		}
	}
	cancel()
	unlock()
	return m.waitProbeRetry(ctx, nakUntil)
}

func (m *sessionRelays) waitProbeRetry(ctx context.Context, until time.Time) bool {
	if remaining := until.Sub(m.clk().Now()); remaining > 0 {
		return m.clk().Sleep(ctx, remaining) == nil
	}
	return ctx.Err() == nil
}

func (m *sessionRelays) reserveProbeTakeover(run *relayRun, frame *relayFrame) bool {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	if run.probe != frame || frame.answered {
		return false
	}
	for token, held := range run.outstanding {
		delete(m.frames, token)
		delete(m.noticeFrames, held.noticeToken())
		delete(run.outstanding, token)
	}
	return true
}

// probeNATS resends the exact stored message, never the old acker's memory copy. A valid silent
// probe changes no consumer delivery state. Role handling keeps its copy/ACK/NAK rules, and a
// refusal's NAK deadline survives the full rewind that restores unseen discarded messages.
//
// woken is whether a registration, or at the edge a role claim, heard after the paused frame went
// out sent this probe at once (waitPause); a wake above pausedOn still queued counts the same.
// Neither restarts the consumer: the frame's new mark moves pausedOn above that registration, so
// this probe is the one it earns. The probe takes the full restart, and writes the line naming
// why (logRewind), only when the session answered, a read answers that the delivery no longer
// stands (probeMismatch), the consumer's or the stored filter is no longer the one the run last
// restarted on (relayRun.filter), the edge withholds the message, a role takeover handles it, or
// its frame cannot be published. A read that fails without answering (probeUnknown), and a stored
// filter that cannot be read, send nothing and pause again: the backoff, or the next
// registration, probes again.
func (m *sessionRelays) probeNATS(ctx context.Context, run *relayRun, woken bool) relayOutcome {
	rewind := func(cause relayRewindCause) relayOutcome {
		m.logRewind(run.sessionID, cause)
		return relayRewind
	}
	if ctx.Err() != nil {
		return relayEnded
	}
	if ours, _ := m.wanted(run.sessionID); !ours {
		m.forget(run)
		return relayEnded
	}
	if m.probeAnswered(run) {
		return rewind(relayRewindReply)
	}
	if run.consumerCreated.IsZero() {
		return rewind(relayRewindMismatch)
	}
	select {
	case heard := <-run.resume:
		woken = woken || heard > run.pausedOn
	default:
	}
	filterChanged := relayRewindFilterChanged
	if woken {
		filterChanged = relayRewindWakeFilterChanged
	}
	frame := run.probe
	unlock := m.delivery.locks.lock(run.sessionID)
	defer func() { unlock() }()
	callCtx, cancel := clock.WithShownTimeout(m.clk(), ctx, relayRestartCallBudget())
	defer cancel()
	locked := bus.WithLockHeld(callCtx)
	subject := strings.Split(frame.subject, ".")
	matches := func(pattern string) bool { return routing.MatchTokens(pattern, subject) }
	info, stored, incarnation := m.probeIncarnationMatches(locked, run, frame)
	switch incarnation {
	case probeMismatch:
		return rewind(relayRewindMismatch)
	case probeUnknown:
		return relayPaused
	}
	if !matches(info.Config.FilterSubject) && !slices.ContainsFunc(info.Config.FilterSubjects, matches) {
		return rewind(filterChanged)
	}
	filter, _, err := m.storedFilter(locked, run.sessionID)
	if err != nil {
		return relayPaused
	}
	if !slices.Equal(filter, run.filter) || !slices.ContainsFunc(filter, matches) {
		return rewind(filterChanged)
	}
	msg := bus.SessionMessage{Subject: stored.Subject, Header: stored.Header, Data: stored.Data,
		StreamSeq: stored.Sequence, StoredAt: stored.Time, Delivered: frame.delivered, SessionAcker: frame.acker}
	verdict, taken := m.judgeFrame(callCtx, run.sessionID, msg, func() bool {
		return m.reserveProbeTakeover(run, frame)
	})
	if taken.handled {
		if taken.ended {
			m.endRefusal(run.sessionID, frame.streamID, msg.StreamSeq, relayRefusalEndKeptLane)
		}
		m.framesMu.Lock()
		if taken.nakUntil.After(frame.nakUntil) {
			frame.nakUntil = taken.nakUntil
		}
		m.framesMu.Unlock()
		return rewind(relayRewindRoleTakenOver)
	}
	if verdict.action != framePass {
		return rewind(relayRewindEdgeWithheld)
	}
	if ctx.Err() != nil {
		return relayEnded
	}
	if ours, _ := m.wanted(run.sessionID); !ours {
		m.forget(run)
		return relayEnded
	}
	owed := m.owedRepositoryGap(run.sessionID)
	m.framesMu.Lock()
	if frame.answered {
		m.framesMu.Unlock()
		return rewind(relayRewindReply)
	}
	if owed != "" {
		if !frame.gap {
			frame.gap, frame.gapReason = true, bus.RelayGapRepositoryWithheld
		}
		frame.gapMark = owed
	}
	frame.sentAt, frame.sentMark = m.clk().Now(), m.delivery.mark()
	run.pausedOn = frame.sentMark
	deadline := frame.sentAt.Add(m.receiptWait)
	m.framesMu.Unlock()
	m.endGiveBacks(run.sessionID, verdict)
	if err := m.sendFrame(callCtx, run, msg, frame); err != nil {
		return rewind(relayRewindSendFailed)
	}
	if owed != "" {
		m.repositoryGapSent(ctx, run.sessionID, owed)
	}
	unlock()
	unlock = func() {}
	wait, endWait := m.clk().WithDeadline(ctx, deadline)
	defer endWait()
	select {
	case <-ctx.Done():
		return relayEnded
	case <-run.replied:
		return rewind(relayRewindReply)
	case <-wait.Done():
		if m.probeAnswered(run) {
			return rewind(relayRewindReply)
		}
		return relayPaused
	}
}

func (m *sessionRelays) relayNATS(ctx context.Context, run *relayRun) relayOutcome {
	sessionID := run.sessionID
	if m.repositories != nil {
		if _, admitted := m.delivery.admissions.of(sessionID); !admitted {
			m.delivery.registrations.mark(sessionID)
			m.logger.Info("edge relay holds the session's messages in its consumer until the session registers or claims a role through this listener",
				slog.String("session_id", sessionID))
			return relayEnded
		}
	}
	start, pull, outcome := m.restart(ctx, run)
	if pull == nil {
		return outcome
	}
	recordCtx, cancelRecord := clock.WithShownTimeout(m.clk(), ctx, relayRestartCallBudget())
	m.recordLastFloor(recordCtx, sessionID, start)
	cancelRecord()
	if run.lost != nil {
		m.forget(run)
		run.lost.Stop()
		run.lost = nil
	}
	endedByPull := false
	defer func() {
		now := m.clk().Now()
		if ago, heard := pull.HeardServer(); heard {
			run.heardAt = now.Add(-ago)
		}
		if ctx.Err() == nil {
			if endedByPull {
				if pull.Connected() {
					_ = pull.Detach(m.handOverCtx)
				}
				run.lost = pull
				return
			}
			if run.probe == nil {
				m.forget(run)
			}
			pull.Stop()
			return
		}
		m.handOver(run, pull, relayCancelledFor(ctx))
	}()
	if start.StreamID == "" {
		m.logger.Warn("session relay could not read the stream's identity; retrying", slog.String("session_id", sessionID), slog.String("error", bus.ErrNoStreamID.Error()))
		return relayRetry
	}
	streamID, gap, gapReason, owed, carried := start.StreamID, start.Gap, bus.RelayGapRetention, "", ""
	m.pruneRefusals(run, start)
	m.pruneProofs(run, start)
	for {
		next := ctx
		cancelNext := context.CancelFunc(func() {})
		if deadline, sent, waiting := m.receiptDeadline(run); waiting {
			c := m.clk()
			if !c.Now().Before(deadline) {
				if m.rememberProbe(run, sent) {
					return relayPaused
				}
				continue
			}
			next, cancelNext = c.WithDeadline(ctx, deadline)
		}
		msg, err := pull.Next(next)
		cancelNext()
		if err != nil {
			if ctx.Err() != nil {
				return relayEnded
			}
			if errors.Is(err, context.DeadlineExceeded) {
				continue
			}
			endedByPull = true
			return m.pullEnded(run, err)
		}
		verdict, taken := m.judgeFrame(ctx, sessionID, msg, nil)
		if taken.handled {
			if taken.ended {
				m.endRefusal(sessionID, streamID, msg.StreamSeq, relayRefusalEndKeptLane)
			}
			continue
		}
		switch verdict.action {
		case frameHold:
			continue
		case frameGiveBack:
			if err := msg.NakWithDelay(relayNakDelayFor(m.nakDelay, msg.Delivered)); err != nil {
				m.logger.Warn("listener could not give back a frame of a private project it cannot place yet; the consumer delivers it again once its ack wait has passed",
					slog.String("session_id", sessionID), slog.String("subject", msg.Subject), slog.String("error", err.Error()))
			}
			continue
		case frameAnswerUnknown:
			mark, err := m.noteRepositoryGap(ctx, sessionID)
			if err != nil {
				m.giveBackWithheld(sessionID, msg, err)
				continue
			}
			if !gap {
				gapReason = bus.RelayGapRepositoryWithheld
			}
			gap, owed = true, mark
			m.acknowledgeWithheld(sessionID, streamID, msg, verdict.reason)
			continue
		case frameDrop:
			m.endGiveBacks(sessionID, verdict)
			m.acknowledgeWithheld(sessionID, streamID, msg, verdict.reason)
			continue
		}
		if owed == "" {
			if mark := m.owedRepositoryGap(sessionID); mark != "" && mark != carried {
				owed = mark
				if !gap {
					gap, gapReason = true, bus.RelayGapRepositoryWithheld
				}
			}
		}
		m.endGiveBacks(sessionID, verdict)
		if err := m.publishFrame(ctx, run, msg, streamID, gap, gapReason, owed); err != nil {
			if ctx.Err() != nil {
				return relayEnded
			}
			m.logger.Warn("session relay could not publish a frame; restarting at the ack floor", slog.String("session_id", sessionID), slog.String("error", err.Error()))
			return relayRetry
		}
		run.sentFrame = true
		if owed != "" {
			m.repositoryGapSent(ctx, sessionID, owed)
			carried = owed
		}
		gap, gapReason, owed = false, bus.RelayGapRetention, ""
	}
}

func (m *sessionRelays) handOver(run *relayRun, pull *bus.SessionPull, reason relayCancelReason) {
	if m.handOverBegins != nil {
		m.handOverBegins(run.sessionID, reason)
	}
	_ = pull.Detach(m.handOverCtx)
	returned, err := m.release(run)
	fromPull, pullErr := pull.Release(m.handOverCtx)
	returned += fromPull
	whole, failed := relayHandOverLines(reason)
	if err := errors.Join(err, pullErr); err != nil {
		m.logger.Warn(failed,
			slog.String("session_id", run.sessionID),
			slog.String("relay_machine_id", m.machineID),
			slog.String("reason", reason.String()),
			slog.Int("returned", returned),
			slog.String("error", err.Error()))
		return
	}
	m.logger.Info(whole,
		slog.String("session_id", run.sessionID),
		slog.String("relay_machine_id", m.machineID),
		slog.String("reason", reason.String()),
		slog.Int("returned", returned))
}

func (m *sessionRelays) noteRepositoryGap(ctx context.Context, sessionID string) (string, error) {
	mark := id.New()
	writeCtx, cancel := clock.WithShownTimeout(m.clk(), ctx, repositoryGapWriteTimeout)
	defer cancel()
	if err := m.sessions.SetRepositoryGap(writeCtx, sessionID, mark, sentSeries(m.checkCounters.EdgeSessionWrites, "kind", "gap_mark_set")); err != nil {
		return "", err
	}
	m.repositoryGapsMu.Lock()
	given := m.givenBack[sessionID]
	delete(m.givenBack, sessionID)
	if m.repositoryGaps == nil {
		m.repositoryGaps = map[string]string{}
	}
	m.repositoryGaps[sessionID] = mark
	m.repositoryGapsMu.Unlock()
	if given > 0 {
		m.logger.Info("edge listener recorded a gap mark on the session's entry again, after giving back the GitHub events it withheld while the entry could not record one",
			slog.String("session_id", sessionID), slog.Int("given_back", given))
	}
	return mark, nil
}

const repositoryGapWriteTimeout = 2 * time.Second

func (m *sessionRelays) owedRepositoryGap(sessionID string) string {
	m.repositoryGapsMu.Lock()
	mark, noted := m.repositoryGaps[sessionID]
	m.repositoryGapsMu.Unlock()
	if noted {
		return mark
	}
	entry, _ := m.sessions.Lookup(sessionID)
	return entry.RepositoryGap
}

func (m *sessionRelays) repositoryGapSent(ctx context.Context, sessionID, mark string) {
	m.repositoryGapsMu.Lock()
	if m.repositoryGaps[sessionID] == mark {
		delete(m.repositoryGaps, sessionID)
	}
	m.repositoryGapsMu.Unlock()
	if entry, _ := m.sessions.Lookup(sessionID); entry.RepositoryGap == "" {
		return
	}
	writeCtx, cancel := clock.WithShownTimeout(m.clk(), ctx, repositoryGapWriteTimeout)
	defer cancel()
	if err := m.sessions.ClearRepositoryGap(writeCtx, sessionID, mark, sentSeries(m.checkCounters.EdgeSessionWrites, "kind", "gap_mark_clear")); err != nil {
		m.logger.Warn("edge listener could not clear the session's repository gap on its entry; its next relay run sends the mark again",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
	}
}

func (m *sessionRelays) forgetRepositoryGap(sessionID string) {
	m.repositoryGapsMu.Lock()
	defer m.repositoryGapsMu.Unlock()
	delete(m.repositoryGaps, sessionID)
}

func (m *sessionRelays) judgeFrame(ctx context.Context, sessionID string, msg bus.SessionMessage, reserve func() bool) (frameVerdict, roleFrameResult) {
	afterTakeover := m.private != nil && strings.HasPrefix(msg.Subject, contracts.AgentTopicPrefix)
	verdict := framePasses()
	if !afterTakeover {
		if verdict = m.edgeWithholds(sessionID, msg); verdict.action != framePass {
			return verdict, roleFrameResult{}
		}
	}
	if taken := m.takeOverFrame(ctx, sessionID, msg, reserve); taken.handled {
		return verdict, taken
	}
	if afterTakeover {
		verdict = m.edgeWithholds(sessionID, msg)
	}
	return verdict, roleFrameResult{}
}

func (m *sessionRelays) edgeWithholds(sessionID string, msg bus.SessionMessage) frameVerdict {
	if m.repositories == nil {
		return m.privateWithholds(sessionID, msg)
	}
	projects, admitted := m.delivery.admissions.of(sessionID)
	if !admitted {
		return frameHolds()
	}
	return edgeFrameVerdict(m.repositories, sessionID, projects, msg.Subject, msg.Data)
}

func (m *sessionRelays) acknowledgeWithheld(sessionID, streamID string, msg bus.SessionMessage, reason string) {
	who := "edge listener"
	if m.repositories != nil {
		m.repositories.withheld.Inc([2]string{"reason", reason})
	} else {
		who = "listener"
		if m.privateWithheld != nil {
			m.privateWithheld.Inc([2]string{"reason", reason})
		}
	}
	if err := msg.Ack(); err != nil {
		m.logger.Warn(who+" could not acknowledge a frame it withholds; the consumer delivers it again",
			slog.String("session_id", sessionID), slog.String("subject", msg.Subject), slog.String("error", err.Error()))
		return
	}
	m.endRefusal(sessionID, streamID, msg.StreamSeq, relayRefusalEndEdgeWithheld)
	m.logger.Info(who+" withheld a frame from a session",
		slog.String("session_id", sessionID), slog.String("subject", msg.Subject), slog.String("reason", reason))
}

func (m *sessionRelays) giveBackWithheld(sessionID string, msg bus.SessionMessage, err error) {
	nakErr := msg.NakWithDelay(relayNakDelayFor(m.nakDelay, msg.Delivered))
	m.repositoryGapsMu.Lock()
	if m.givenBack == nil {
		m.givenBack = map[string]int{}
	}
	m.givenBack[sessionID]++
	first := m.givenBack[sessionID] == 1
	m.repositoryGapsMu.Unlock()
	if first {
		m.logger.Warn("edge listener gave a withheld GitHub event back to the server: the session's entry could not record its gap mark; the server delivers it again, and each withheld event of the session is given back unlogged until a mark write of the session lands or a fresh repository answer decides its GitHub events, which is logged",
			slog.String("session_id", sessionID),
			slog.String("subject", msg.Subject),
			slog.Uint64("stream_seq", msg.StreamSeq),
			slog.String("error", err.Error()))
	}
	if nakErr != nil {
		m.logger.Warn("edge listener could not give a withheld GitHub event back to the server: its nak failed, so the consumer delivers it again once its ack wait has passed",
			slog.String("session_id", sessionID),
			slog.String("subject", msg.Subject),
			slog.Uint64("stream_seq", msg.StreamSeq),
			slog.String("error", nakErr.Error()))
	}
}

func (m *sessionRelays) endGiveBacks(sessionID string, verdict frameVerdict) {
	if !verdict.answered {
		return
	}
	m.repositoryGapsMu.Lock()
	given := m.givenBack[sessionID]
	delete(m.givenBack, sessionID)
	m.repositoryGapsMu.Unlock()
	if given > 0 {
		m.logger.Info("edge listener decides the session's GitHub events by a fresh repository answer again, after giving back the events it withheld while the session's entry could not record a gap mark",
			slog.String("session_id", sessionID), slog.Int("given_back", given))
	}
}

func (m *sessionRelays) pullEnded(run *relayRun, err error) relayOutcome {
	if errors.Is(err, bus.ErrSessionPullReconnected) {
		return m.connectionLost(run, "pull the session's consumer", err, false)
	}
	m.logger.Warn("session relay pull ended; restarting at the ack floor", slog.String("session_id", run.sessionID), slog.String("error", err.Error()))
	return relayRetry
}

func (m *sessionRelays) publishFrame(ctx context.Context, run *relayRun, msg bus.SessionMessage, streamID string, gap bool, gapReason bus.RelayGapReason, owed string) error {
	attempt, publication := bus.DirectSendOnFrame(run.sessionID, streamID, msg)
	proofReply := m.proofForFrame(ctx, run, relayReceiptPublication{attempt: attempt, publication: publication})
	replySession := run.sessionID
	if proofReply != "" {
		replySession += "." + replyLastToken(proofReply)
	}
	reply := bus.SessionReplySubject(m.inbox, replySession)
	token := reply[len(m.inbox)+len(run.sessionID)+2:]
	frame := &relayFrame{run: run, acker: msg.SessionAcker, sentAt: m.clk().Now(), sentMark: m.delivery.mark(), delivered: msg.Delivered, gapMark: owed,
		reply: reply, subject: msg.Subject, streamID: streamID, streamSeq: msg.StreamSeq, storedAt: msg.StoredAt, gap: gap, gapReason: gapReason}
	if receipt := bus.KeepOf(msg.Header).Receipt; receipt.ID != "" && json.Unmarshal(msg.Data, &frame.item) == nil {
		frame.receipt = receipt
	}
	if proofReply != "" {
		frame.proofReply, frame.proofEpoch = proofReply, publication.Epoch
	}
	m.framesMu.Lock()
	run.sentSeq++
	frame.sentSeq = run.sentSeq
	if run.outstanding == nil {
		run.outstanding = map[string]*relayFrame{}
	}
	run.outstanding[token] = frame
	run.unanswered = append(run.unanswered, frame)
	m.frames[token] = frame
	m.framesMu.Unlock()
	return m.sendFrame(ctx, run, msg, frame)
}

// sendFrame is the shared wire path for a pulled frame and its revalidated pause probes. A frame
// the bus refuses for its size goes out as msg's notice in its place, under the frame's headers
// and the frame's notice reply subject (noticeReply, publishTooLargeNotice), so a probe of such a
// message sends its notice again, as its first send did (publishFrame), and a probe that fits sends
// the whole frame under reply. The frame keeps the receipt it owes its sender either way: onReply
// sends it only for a done under reply, the whole frame's, since a notice stands for a message the
// session never receives (settleOwedReceipt).
func (m *sessionRelays) sendFrame(ctx context.Context, run *relayRun, msg bus.SessionMessage, frame *relayFrame) error {
	header := bus.RelayFrameHeader(msg.Subject, msg.StreamSeq, frame.streamID, msg.Delivered, msg.StoredAt, frame.gap, frame.gapReason)
	if frame.proofReply != "" {
		header.Set(relayHeaderFirstHandling, frame.proofEpoch)
		header.Set(relayHeaderFirstHandlingReply, frame.proofReply)
	}
	out := &nats.Msg{
		Subject: bus.DeliverSubject(run.sessionID),
		Reply:   frame.reply,
		Header:  header,
		Data:    msg.Data,
	}
	err := m.delivery.consumers.Publish(ctx, out)
	var tooLarge *bus.MessageTooLargeError
	if !errors.As(err, &tooLarge) {
		return err
	}
	if frame.proofReply != "" {
		// Retry without proof so a notice records the same frame size the edge can verify.
		header.Del(relayHeaderFirstHandling)
		header.Del(relayHeaderFirstHandlingReply)
		if err := m.delivery.consumers.Publish(ctx, out); !errors.As(err, &tooLarge) {
			return err
		}
	}
	out.Reply = m.noticeReply(run, frame.reply)
	return m.publishTooLargeNotice(ctx, run.sessionID, out, msg, frame.streamID, tooLarge)
}

func (m *sessionRelays) noticeReply(run *relayRun, reply string) string {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	token := reply[len(m.inbox)+len(run.sessionID)+2:]
	frame := m.frames[token]
	if frame == nil {
		return reply
	}
	if frame.noticeReply == "" {
		frame.noticeReply = bus.SessionReplySubject(m.inbox, run.sessionID)
		m.noticeFrames[frame.noticeToken()] = token
	}
	return frame.noticeReply
}

// noticeToken is the token of the frame's notice reply subject, "" while it has none.
func (f *relayFrame) noticeToken() string {
	if f.noticeReply == "" {
		return ""
	}
	return replyLastToken(f.noticeReply)
}

func (m *sessionRelays) receiptDeadline(run *relayRun) (time.Time, uint64, bool) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	for len(run.unanswered) > 0 && run.unanswered[0].answered {
		run.unanswered[0] = nil
		run.unanswered = run.unanswered[1:]
	}
	if len(run.unanswered) == 0 {
		return time.Time{}, 0, false
	}
	oldest := run.unanswered[0]
	return oldest.sentAt.Add(m.receiptWait), oldest.sentMark, true
}

func (m *sessionRelays) forget(run *relayRun) map[string]*relayFrame {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	dropped := run.outstanding
	for token, held := range dropped {
		delete(m.frames, token)
		delete(m.noticeFrames, held.noticeToken())
	}
	run.outstanding = nil
	run.unanswered = nil
	run.probe = nil
	select {
	case <-run.replied:
	default:
	}
	return dropped
}

// release forgets run and returns the message of every frame it dropped to the server, so the
// session's next owner is delivered them at once rather than after their ack wait
// (bus.SessionConsumerAckWait). A session whose record is gone has no owner at all, since no
// listener relays a session with no record: the naks of such a hand-over reach the consumer a
// lapsed record leaves standing, which holds those messages for the session's next
// registration, and are publishes the server drops where a stop or a reap took the consumer
// with the record; the run's line says both (relayCancelSessionGone, relayHandOverLines). A nak
// is safe to repeat as far as the server goes, since the session consumer sets MaxDeliver = -1
// (internal/bus/session_consumers.go, applySettings): a message returned here spends no server
// redelivery budget. Each delivery still raises the message's delivery count, which the nak
// ladder climbs by (relayNakDelayFor), so a message handed over to a next owner whose pull waits
// on the same consumer is naked a rung higher the next time the session refuses it. A next owner
// that starts through restart recreates the consumer, so where every hand-over nak reaches the
// consumer before the restarted next owner's pull request does, the count and the ladder start
// again at 1; handOver says when a later nak brings the message back as delivery 2. It returns
// how many messages it returned, and the naks that failed as one error, so that the run's one
// hand-over line can say whether the hand-over was whole rather than claiming it was.
func (m *sessionRelays) release(run *relayRun) (int, error) {
	dropped := slices.Collect(maps.Values(m.forget(run)))
	slices.SortFunc(dropped, func(a, b *relayFrame) int {
		if order := a.sentAt.Compare(b.sentAt); order != 0 {
			return order
		}
		return cmp.Compare(a.sentSeq, b.sentSeq)
	})
	held := make([]bus.SessionAcker, 0, len(dropped))
	for _, frame := range dropped {
		held = append(held, frame.acker)
	}
	return bus.ReturnMessages("the relay of session "+run.sessionID, held)
}

func relayNakDelayFor(first time.Duration, delivered uint64) time.Duration {
	if delivered == 0 || first <= 0 {
		return relayNakDelayMax
	}
	shift := delivered - 1
	if first > relayNakDelayMax>>shift {
		return relayNakDelayMax
	}
	return first << shift
}

func (m *sessionRelays) onReply(msg *nats.Msg) {
	rest, ok := strings.CutPrefix(msg.Subject, m.replyPrefix)
	if !ok {
		return
	}
	sessionID, token, ok := strings.Cut(rest, ".")
	if !ok {
		return
	}
	if proofToken, proof := relayProofToken(token); proof {
		if key, ok := relayFirstHandling(msg.Data); ok {
			m.framesMu.Lock()
			if proof := m.settleProofLocked(sessionID, proofToken); proof != nil {
				m.recordFirstHandlingLocked(proof.key.attempt, proof.key.publication, key, proofToken)
			}
			m.framesMu.Unlock()
		}
		return
	}
	reply := string(bytes.TrimSpace(msg.Data))
	var (
		summary   relayRefusalSummary
		isSummary bool
		class     int
		isClass   bool
	)
	switch reply {
	case relayReplyReceived, relayReplyProgress, relayReplyDone, relayReplyNak:
	default:
		if summary, isSummary = parseRelayRefusalSummary(msg.Data); !isSummary {
			if class, isClass = parseRelayRefusedClass(msg.Data); !isClass {
				return
			}
		}
	}
	m.framesMu.Lock()
	awaited, notice := token, false
	if frameToken, ok := m.noticeFrames[token]; ok {
		awaited, notice = frameToken, true
	}
	frame := m.frames[awaited]
	if frame == nil {
		if !isClass && !isSummary {
			if proofToken, ok := relayTransportProofToken(token); ok {
				m.settleProofLocked(sessionID, proofToken)
			}
		}
		m.framesMu.Unlock()
		return
	}
	if frame.run.sessionID != sessionID {
		now := m.clk().Now()
		logLine := m.refusedLoggedAt.IsZero() || now.Sub(m.refusedLoggedAt) >= relayRefusedReplyLogEvery
		held := m.refusedHeld
		if logLine {
			m.refusedLoggedAt, m.refusedHeld = now, 0
		} else {
			m.refusedHeld++
		}
		m.framesMu.Unlock()
		if logLine {
			m.logger.Warn("session relay refused a reply naming another session than the one its frame was sent to; the frame is unchanged",
				slog.String("session_id", frame.run.sessionID), slog.String("reply_session_id", sessionID), slog.String("reply", reply),
				slog.Int("held", held))
		}
		return
	}
	if isClass {
		now := m.clk().Now()
		evicted := m.evictedLineLocked(m.noteRefusalClassLocked(frame, class, now))
		m.framesMu.Unlock()
		evicted.write(m, sessionID, now)
		return
	}
	if isSummary {
		first := !frame.summaryHeard
		frame.summaryHeard = true
		if first {
			m.lines.Add()
		}
		m.framesMu.Unlock()
		if first {
			go func() {
				defer m.lines.Done()
				m.logRefusalSummary(sessionID, summary)
			}()
		}
		return
	}
	if frame.proofReply != "" {
		m.settleProofLocked(sessionID, replyLastToken(frame.proofReply))
	}
	frame.answered = true
	var (
		takenLine    bool
		takenKey     relayRefusal
		takenRefused relayRefused
		takenAt      time.Time
		evicted      relayEvictedLine
		notedAt      time.Time
		owesReceipt  bool
	)
	switch reply {
	case relayReplyNak:
		notedAt = m.clk().Now()
		evicted = m.evictedLineLocked(m.noteRefusalLocked(frame, notedAt))
	case relayReplyDone:
		if takenKey, takenRefused, takenLine = m.takeRefusalLocked(frame); takenLine && takenRefused.naks > 0 {
			takenAt = m.clk().Now()
			m.lines.Add()
		} else {
			takenLine = false
		}
		owesReceipt = !notice && frame.receipt.ID != "" && msg.Header.Get(relayHeaderWithheld) != "true"
		if owesReceipt && !frame.probed {
			m.lines.Add()
		}
	}
	if reply == relayReplyDone || reply == relayReplyNak {
		delete(m.frames, awaited)
		delete(frame.run.outstanding, awaited)
		delete(m.noticeFrames, frame.noticeToken())
	}
	frame.run.answered.Store(true)
	probed, reMark := frame.probed, false
	if probed {
		frame.probeReply = reply
		frame.probeReceipt = owesReceipt
		if reply == relayReplyNak {
			frame.nakUntil = m.clk().Now().Add(relayNakDelayFor(m.nakDelay, frame.delivered))
		}
		select {
		case frame.run.replied <- struct{}{}:
		default:
		}
		reMark = reply == relayReplyNak && frame.gapMark != ""
	}
	m.framesMu.Unlock()
	var err error
	switch {
	case probed:
		if reMark {
			m.scheduleReMark(frame.run.sessionID)
		}
	case reply == relayReplyProgress:
		err = frame.acker.InProgress()
	case reply == relayReplyDone:
		if owesReceipt {
			go func() {
				defer m.lines.Done()
				m.settleOwedReceipt(context.Background(), frame)
			}()
		} else {
			err = frame.acker.Ack()
		}
	case reply == relayReplyNak:
		err = frame.acker.NakWithDelay(relayNakDelayFor(m.nakDelay, frame.delivered))
		if frame.gapMark != "" {
			m.scheduleReMark(frame.run.sessionID)
		}
	}
	if err != nil {
		m.logger.Warn("session relay could not answer the consumer for a frame", slog.String("session_id", frame.run.sessionID), slog.String("reply", reply), slog.String("error", err.Error()))
	}
	evicted.write(m, sessionID, notedAt)
	if takenLine {
		go func() {
			defer m.lines.Done()
			m.logRefusedFrameEnd(sessionID, takenKey, takenRefused, frame.delivered, relayReplyDone, takenAt)
		}()
	}
}

// The first claim or ordinary receipt decides eligibility, without changing relay or consumer
// state. The token must be the one the owning listener registered for this session's receiver.
func (m *sessionRelays) settleProofLocked(sessionID, token string) *relaySendProof {
	proofs := m.proofs[sessionID]
	if proofs == nil {
		return nil
	}
	proof := proofs.byToken[token]
	if proof == nil || proof.settled || m.receiptReceiver(sessionID) != proofs.receiver {
		return nil
	}
	proof.settled = true
	return proof
}

// Capture the time and count the write under framesMu. The shared NATS callback never
// waits for JetStream, and the receipt uses wall time, not the relay's scheduling clock.
func (m *sessionRelays) recordFirstHandlingLocked(attempt bus.DirectSendAttempt, publication bus.DirectSendPublication, requestKey, token string) {
	at := time.Now()
	m.lines.Add()
	go func() {
		defer m.lines.Done()
		ctx, cancel := context.WithTimeout(context.Background(), directSendProofWriteBudget)
		defer cancel()
		if err := m.cfg.client.RecordDirectSendHandling(ctx, attempt, publication, requestKey, token, at); err != nil &&
			!errors.Is(err, bus.ErrCursorMoved) {
			m.logger.Warn("session relay could not record first handling", slog.String("session_id", attempt.Session), slog.String("event_id", publication.EventID))
		}
	}()
}

func relayFirstHandling(data []byte) (string, bool) {
	if len(data) != len(relayFirstHandlingPrefix)+36 {
		return "", false
	}
	key, ok := strings.CutPrefix(string(data), relayFirstHandlingPrefix)
	return key, ok && bus.FirstHandlingKey(key)
}

// relayEvictedLine is the line owed to a refused message a refusal past the cap dropped
// (makeRefusalRoom), decided under framesMu and written after it (evictedLineLocked, write).
type relayEvictedLine struct {
	owed    bool
	key     relayRefusal
	refused relayRefused
}

func (m *sessionRelays) evictedLineLocked(key relayRefusal, refused relayRefused, dropped bool) relayEvictedLine {
	if !dropped || refused.naks == 0 {
		return relayEvictedLine{}
	}
	m.lines.Add()
	return relayEvictedLine{owed: true, key: key, refused: refused}
}

func (l relayEvictedLine) write(m *sessionRelays, sessionID string, now time.Time) {
	if !l.owed {
		return
	}
	go func() {
		defer m.lines.Done()
		m.logRefusedFrameEnd(sessionID, l.key, l.refused, l.refused.delivered, relayRefusalEndEvicted, now)
	}()
}

func (m *sessionRelays) logRefusalSummary(sessionID string, summary relayRefusalSummary) {
	m.logger.Info("session relay heard how long the session's host could not take frames",
		slog.String("session_id", sessionID),
		slog.String("relay_machine_id", m.machineID),
		slog.String("end", summary.end),
		slog.Uint64("refused_ms", summary.refusedMS),
		slog.Uint64("last_refusal_ms", summary.lastRefusalMS),
		slog.Uint64("refusals", summary.refusals),
		slog.String("classes", summary.classes))
}

func (m *sessionRelays) reMarkWithheldGap(sessionID string) {
	ctx, cancel := context.WithTimeout(context.Background(), listenerSendRequestBudget)
	defer cancel()
	if _, err := m.noteRepositoryGap(ctx, sessionID); err != nil {
		m.repositoryGapsMu.Lock()
		if m.repositoryGaps == nil {
			m.repositoryGaps = map[string]string{}
		}
		m.repositoryGaps[sessionID] = id.New()
		m.repositoryGapsMu.Unlock()
		m.logger.Warn("session relay could not re-mark a withheld gap frame's session; its next run sends a fresh mark it noted",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
	}
}

func (m *sessionRelays) scheduleReMark(sessionID string) {
	m.reMarkMu.Lock()
	if m.reMarking == nil {
		m.reMarking, m.reMarkAgain = map[string]bool{}, map[string]bool{}
	}
	if m.reMarking[sessionID] {
		m.reMarkAgain[sessionID] = true
		m.reMarkMu.Unlock()
		return
	}
	m.reMarking[sessionID] = true
	m.reMarkMu.Unlock()
	go func() {
		for {
			m.reMark(sessionID)
			m.reMarkMu.Lock()
			if m.reMarkAgain[sessionID] {
				delete(m.reMarkAgain, sessionID)
				m.reMarkMu.Unlock()
				continue
			}
			delete(m.reMarking, sessionID)
			m.reMarkMu.Unlock()
			return
		}
	}()
}

func decodeStoredEnvelope(data []byte, item *contracts.Envelope) error {
	if err := json.Unmarshal(data, item); err != nil {
		return err
	}
	if err := contracts.ValidateWire(data); err != nil {
		return err
	}
	return item.Validate()
}
