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

const (
	// relayHeaderAnswer marks a reply on a frame's receipt subject that a listener wrote itself
	// rather than the session: relayAnswerWithheld, the edge's relay socket answering a frame it
	// withholds (relaySocket.withhold), with the verdict's reason in relayHeaderAnswerReason. The
	// owning relay takes such a reply as a refusal of the message, never as the session's receipt,
	// completion or nak, and acknowledges by its body as for any reply (onReply). A relay that reads
	// no header reads the body alone, which is the same.
	relayHeaderAnswer       = "Envoy-Relay-Answer"
	relayHeaderAnswerReason = "Envoy-Relay-Answer-Reason"
	relayAnswerWithheld     = "withheld"
	// relayHeaderWithheld is "true" on an edge relay socket's done answer for a frame it withheld
	// from its session (relaySocket.withhold): the relay acknowledges the frame and sends it no
	// receipt, since the session never received it (settleOwedReceipt). The answer stays the word
	// done, which a relay of an earlier release acknowledges as it always has; a relay socket of an
	// earlier release sets no header, so during a roll a frame such a socket withholds still sends
	// its receipt.
	relayHeaderWithheld = "Envoy-Relay-Withheld"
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
	floor relayConsumerFloor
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
	delivery      *sessionDelivery
	checkCounters productionCheckCounters
	cfg           listenerDeliveryHandlerConfig
	registry      *store.Registry
	sessions      *session.SessionRegistry
	machineID     string
	logger        *logging.Logger
	inbox         string
	replyPrefix   string
	pauseFirst    time.Duration
	pauseMax      time.Duration
	receiptWait   time.Duration
	// doneRangesBound and floorReadInterval are when a relay reads its own consumer for a floor to
	// prune its record to (relayDoneRangesBound, relayFloorReadInterval, floorReadDueLocked); a
	// bound of 0, a relay a test builds by hand, reads none. Set before the first relay starts and
	// read-only after.
	doneRangesBound   int
	floorReadInterval time.Duration
	clock             clock.Clock
	nakDelay          time.Duration
	handOverWait      time.Duration
	handOverCtx       context.Context
	handOverEnd       context.CancelCauseFunc
	handOverBegins    func(sessionID string, reason relayCancelReason)
	repositories      *edgeRepositories
	private           *privateProjects
	privateWithheld   *metrics.Counter
	repositoryGapsMu  sync.Mutex
	repositoryGaps    map[string]string
	givenBack         map[string]int
	reMark            func(sessionID string)
	reMarkMu          sync.Mutex
	reMarking         map[string]bool
	reMarkAgain       map[string]bool

	ctx        context.Context
	cancel     context.CancelCauseFunc
	owned      atomic.Bool
	stopChange func()
	runs       inflight
	loopDone   chan struct{}

	eventsMu         sync.Mutex
	events           map[string]relayNotice
	ownershipChanged bool
	ownershipLost    bool
	// ownedBind is the bind evidence captured at the latest true transition, under eventsMu.
	// Publishing the next bind's evidence alone does not change the gain the loop reads.
	ownedBind *bindEvidence
	wake      chan struct{}
	// beforeOwnershipDrain, when set, runs where the observation build's
	// listener-before-ownership-drain holds the loop, after a wake and before the loop takes its
	// events, with no mutex held: a package test holds the loop there while setOwned's callers
	// run. beforeStartRecord, when set, runs where relay-start-after-judgment-before-record holds a
	// gain's relay start, after its judgment and before its record, with no mutex held, for the
	// point the start reaches it for: a package test holds the record's line there while the
	// process binds again. beforeGapSettle, when set, runs in a pass that found a session not this
	// listener's to relay, after its read of the session's entry and before it settles the
	// session's gap mark (gapNotices.notWanted), with no mutex held: a package test registers the
	// session there, so the pass settles on an entry older than the answer's. All three nil in
	// production; set before the first wake and read-only after.
	beforeOwnershipDrain func()
	beforeStartRecord    func(observationPoint)
	beforeGapSettle      func(sessionID string, why relayCancelReason, revision uint64)

	relays            map[string]*relayRun
	listed            map[string]*jetstream.ConsumerInfo
	listedAt          uint64
	gain              *bindEvidence
	gaining           bool
	registering       map[string]struct{}
	listRefusedLogged bool
	sweep             *sessionConsumerSweep
	// bindings is the listener's holder of its binds' evidence, which every successful bind
	// publishes into before it calls setOwned(true); nil, which judges no binding move, for a relay
	// a test gives the binding by setOwned alone. startSessionRelays sets this pointer before
	// registering session-cache callbacks, and no caller replaces it.
	bindings *bindEvidenceHolder
	// log writes the relay log records (relay_log.go), nil for none. main sets it before the first
	// setOwned(true), and it is read-only after.
	log *relayLog
	// moves is each session's machine mark (relayMoveMarks), which a registration sets before its
	// entry write, or a change of the session cache sets (onChange), and the relay's first start
	// takes; the registrations reach it through the delivery (sessionDelivery.moves).
	moves relayMoveMarks
	// registrations is each session's registrations under way through this listener
	// (relayRegistrations), which the registrations begin and settle through the delivery
	// (sessionDelivery.registrationsUnderWay), and the loop takes after each take of its notices.
	registrations *relayRegistrations

	restarts chan struct{}

	framesMu        sync.Mutex
	frames          map[string]*relayFrame
	noticeFrames    map[string]string
	refusedLoggedAt time.Time
	refusedHeld     int
	// records is every relay's identity record the finisher has not ended (relayRecord).
	records map[*relayRecord]struct{}
	// forgotten maps a forgotten frame's token to its receipt metadata alone, for a message its
	// relay has not settled. A late reply counts once and answers the server nothing
	// (onReply, relayForgottenTokensKept).
	forgotten map[string]relayReceipt
	// openReceipts and awaitingReceipts are the sums over records of their open receipts and of
	// their messages framed with no receipt yet, which the gauges read (deliveryOutcomes).
	openReceipts, awaitingReceipts int
	refusals                       map[string]map[relayRefusal]relayRefused
	lines                          inflight
	runStarts                      uint64

	// gaps is each session's gap mark between a registration's answer and the session's next
	// frame (gapNotices), which counts each gap notice once; the registrations reach it through
	// the delivery (sessionDelivery.gaps), publishFrame tells it of each frame, and a pass that
	// finds the session not this listener's to relay settles it (apply).
	gaps                gapNotices
	beforeReconnectWait func(sessionID string)
	// beforeProbe, when not nil, runs on a relay run's goroutine as a paused run's probe begins,
	// before the probe's own check of the session (probeNATS, wanted), and after the relay's check
	// at the end of the pause. Nothing outside a test sets it.
	beforeProbe func(sessionID string)
	// afterProbeLost, when not nil, runs on a relay run's goroutine once a probe or the settle
	// before a rewind found the run's session no longer this listener's (probeNATS,
	// settleProbeBeforeRewind), with the cause that decided the run's end (relayRun.decideEnd),
	// before relay returns it to the finisher (runExited). Nothing outside a test sets it.
	afterProbeLost func(sessionID string, why relayCancelReason)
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
		reason = run.endCause(ctx)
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
	sessionID string
	// id is the run's id, new at each run's start; the run's context carries it, and its relay's
	// id, to its pulls (bus.WithPullOrigin).
	id     string
	cancel context.CancelCauseFunc
	// endedFor is the cause the run's end was decided for (decideEnd), relayCancelUnknown until the
	// first of the run's own lookup of its session, a stop of the run and the run's first look at
	// the listener's cancel (endCause) decides it. A later one does not replace it, so the run's
	// exit, its lines and its relay's end name the cause that decided first.
	endedFor atomic.Uint32
	// relay is the identity record of the relay the run belongs to (sessionRelays.relayFor), nil
	// for a run a test drives by hand. returned is set once the run's goroutine has returned: by
	// settleRefusals, as the run settles its session's refused messages on its way out, and again
	// at the run's exit (sessionRelays.runExited). The loop reads it after it cancels the run for a
	// session that left the relay (endReturnedRefusals), so whether the run returned before or
	// after that cancellation, one of the two ends those messages. Both under
	// sessionRelays.framesMu.
	relay             *relayRecord
	returned          bool
	done              chan struct{}
	lockedAt, heardAt time.Time
	sentFrame         bool
	restartedAt       atomic.Uint64
	resume            chan uint64
	pausedOn          uint64
	probe             *relayFrame
	replied           chan struct{}
	consumerName      string
	consumerCreated   time.Time
	filter            []string
	answered          atomic.Bool
	listed            *jetstream.ConsumerInfo
	listedAt          uint64
	gain              *bindEvidence
	outstanding       map[string]*relayFrame
	unanswered        []*relayFrame
	lost              *bus.SessionPull
	connLost          error
	connLostOnMain    bool
	sentSeq           uint64
	startID           uint64
	exitMu            sync.Mutex
	exiting           bool
}

// decideEnd decides run's end for cause, unless a stop, the run's own lookup or its first look at a
// cancel (endCause) decided it first, and answers the cause that decided. Its compare-and-swap is
// the decision: a lookup or a stop that read the session or the cancel earlier but whose swap comes
// later decides nothing. A cancel of ctx for a relay cause that this call reads is the cause it
// offers the swap: the listener's stop cancels every run's context at once, before its loop stops
// each run (stopAll), so a lookup or a stop that reads that cancel, or the run's own first look at
// it (endCause), records the listener's stop where its swap comes first.
func (r *relayRun) decideEnd(ctx context.Context, cause relayCancelReason) relayCancelReason {
	if cancelled := relayCancelledFor(ctx); cancelled != relayCancelUnknown {
		cause = cancelled
	}
	if r.endedFor.CompareAndSwap(uint32(relayCancelUnknown), uint32(cause)) {
		return cause
	}
	return relayCancelReason(r.endedFor.Load())
}

// stop is the relay loop's stop of run for cause, with ctx the relay set's context: it cancels the
// run for the cause that decided its end (decideEnd), and answers that cause.
func (r *relayRun) stop(ctx context.Context, cause relayCancelReason) relayCancelReason {
	cause = r.decideEnd(ctx, cause)
	r.cancel(cause)
	return cause
}

// endCause is the cause run ended for, as its exit, its hand-overs and its refusals name it: the
// one that decided its end (decideEnd), or else the one ctx, its context, was cancelled for, which
// this first look at it decides, and relayCancelUnknown for a run that returned on its own. Every
// line of the run then names the cause that decided its end, though the listener's stop cancels ctx
// after a lookup decided, or between a loop's stop's read of the relay set's context and its
// decision.
func (r *relayRun) endCause(ctx context.Context) relayCancelReason {
	if decided := relayCancelReason(r.endedFor.Load()); decided != relayCancelUnknown {
		return decided
	}
	if cancelled := relayCancelledFor(ctx); cancelled != relayCancelUnknown {
		return r.decideEnd(ctx, cancelled)
	}
	return relayCancelUnknown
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
	run            *relayRun
	acker          bus.SessionAcker
	sentAt         time.Time
	sentSeq        uint64
	sentMark       uint64
	delivered      uint64
	answered       bool
	summaryHeard   bool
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
	// streamSeq and streamID are the stored message's stream sequence and the stream's identity
	// (publishFrame), which name it in its relay's identity record (relayIdentityKey); a redelivery
	// of it after a restart is another frame with another token, so the message's refusals are kept
	// by them too (sessionRelays.refusals), while a pause's probe sends this frame again under its own
	// token (probeNATS). relay is that record, nil
	// for a frame of a run a test drives by hand, and identity the message's entry in it, nil for a
	// copy of a message the record settled. again is set for a copy that is not the message's
	// first send in the relay, and afterNak for the copy after the session's own nak of it, which
	// counts in that nak (sessionRelays.frameRecordedLocked). All set before the frame is published.
	streamSeq uint64
	streamID  string
	relay     *relayRecord
	identity  *relayIdentity
	again     bool
	afterNak  bool
}

const relayEdgeInFlight = 16

func startSessionRelays(delivery *sessionDelivery, cfg listenerDeliveryHandlerConfig, bindings *bindEvidenceHolder) (*sessionRelays, error) {
	inbox := delivery.consumers.NewInbox()
	if cfg.edge != nil {
		inbox = natsgrant.EdgeRelayReplyPrefix(cfg.machineID) + "." + nuid.Next()
		delivery.consumers.SetMaxAckPending(relayEdgeInFlight)
	}
	m := &sessionRelays{
		delivery:          delivery,
		checkCounters:     delivery.checkCounters,
		cfg:               cfg,
		registry:          cfg.registry,
		sessions:          cfg.sessions,
		bindings:          bindings,
		machineID:         cfg.machineID,
		logger:            cfg.logger,
		inbox:             inbox,
		replyPrefix:       inbox + ".",
		pauseFirst:        relayPauseFirst,
		nakDelay:          relayNakDelay,
		pauseMax:          relayPauseMax,
		receiptWait:       relayReceiptWait,
		doneRangesBound:   relayDoneRangesBound,
		floorReadInterval: relayFloorReadInterval,
		handOverWait:      bus.SessionPullDrainWait,
		loopDone:          make(chan struct{}),
		events:            map[string]relayNotice{},
		wake:              make(chan struct{}, 1),
		relays:            map[string]*relayRun{},
		restarts:          make(chan struct{}, relayRestartLimit),
		frames:            map[string]*relayFrame{},
		noticeFrames:      map[string]string{},
	}
	m.reMark = m.reMarkWithheldGap
	if err := delivery.consumers.SubscribeReplies(inbox+".>", m.onReply); err != nil {
		return nil, err
	}
	m.ctx, m.cancel = context.WithCancelCause(context.Background())
	m.handOverCtx, m.handOverEnd = context.WithCancelCause(context.Background())
	m.moves.epoch = m.bindEpoch
	m.gaps.epoch = m.bindEpoch
	m.stopChange = cfg.sessions.OnChange(m.onChange)
	delivery.relay = m
	delivery.outcomes.follow(m)
	m.gaps.delivery = delivery
	delivery.gaps = &m.gaps
	delivery.moves = &m.moves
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
	m.eventsMu.Lock()
	if m.owned.Swap(owned) == owned {
		m.eventsMu.Unlock()
		return
	}
	if owned {
		m.sweep.bindingGained()
	} else {
		m.delivery.registrations.clear()
		m.sweep.bindingLost()
	}
	m.ownershipChanged = true
	if !owned {
		m.ownershipLost = true
	} else {
		m.ownedBind = m.bindings.evidence()
	}
	m.eventsMu.Unlock()
	m.logger.Info("session relays follow the durable binding", slog.Bool("relaying", owned))
	m.signal()
}

// bindEpoch snapshots the epoch machine marks and answered-gap marks use: each actual acquisition
// read that found another process holding the binding advances it (bindEvidenceHolder.holderEpoch).
// Neither a loss nor completion of a bind changes it.
func (m *sessionRelays) bindEpoch() uint64 {
	return m.bindings.holderEpoch()
}

func (m *sessionRelays) registered(sessionID string, epochChanged bool, heard uint64, floor relayConsumerFloor) {
	event := relayResume
	if epochChanged {
		event |= relayRestart
	}
	m.enqueue(sessionID, event, heard, floor)
}

func (m *sessionRelays) onChange(change session.Change) {
	if _, err := m.sessions.Get(change.SessionID); err != nil {
		m.moves.departed(change.SessionID)
	} else if previous, entry := change.Previous, change.Entry; previous != nil && entry != nil &&
		previous.Delivery == session.DeliveryConsumer && previous.MachineID != m.machineID && entry.MachineID == m.machineID {
		m.moves.cacheChanged(change.SessionID)
	}
	if m.owned.Load() {
		m.enqueue(change.SessionID, relayCheck, 0, relayConsumerFloor{})
	}
}

func (m *sessionRelays) enqueue(sessionID string, event relayEvent, heard uint64, floor relayConsumerFloor) {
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
	if !floor.created.IsZero() {
		notice.floor = floor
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
		// The observation build's listener-before-ownership-drain holds here, with no mutex held,
		// so setOwned's callers run while it holds; every other build passes at once.
		observeBeforeOwnershipDrain(m.ctx)
		if m.beforeOwnershipDrain != nil {
			m.beforeOwnershipDrain()
		}
		m.eventsMu.Lock()
		events := m.events
		if events == nil {
			m.eventsMu.Unlock()
			continue
		}
		ownershipChanged, lost := m.ownershipChanged, m.ownershipLost
		m.ownershipChanged, m.ownershipLost = false, false
		m.events = map[string]relayNotice{}
		registrations := m.registrations
		m.eventsMu.Unlock()
		m.registering = registrations.take()
		// The loss latch is drained before ownership is read: every relay of a binding this
		// process lost ends here, also where a gain followed the loss before this pass, so no
		// relay of the lost binding runs on beside the gain's. A loss latched while that stopAll
		// ran is drained the same way before the latest gain starts; the session notices heard
		// meanwhile, and the change that loss marked, wait for the next pass.
		var owned bool
		var gain *bindEvidence
		for {
			if lost {
				ownershipChanged = true
				m.stopAll(relayCancelBindingLost)
			}
			lost, owned, gain = m.takeOwnershipState()
			if !lost {
				break
			}
		}
		if ownershipChanged {
			if !owned {
				m.stopAll(relayCancelBindingLost)
				observeLoopPass(false)
				continue
			}
			m.gain, m.gaining = gain, true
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
			observeGainStart(len(events))
		}
		for sessionID, notice := range events {
			m.apply(sessionID, notice)
		}
		m.listed, m.gain, m.gaining = nil, nil, false
		observeLoopPass(m.owned.Load())
	}
}

func (m *sessionRelays) apply(sessionID string, notice relayNotice) {
	event := notice.event
	run := m.relays[sessionID]
	if ours, why, revision := m.wanted(sessionID); !ours {
		if run != nil {
			ended := run.stop(m.ctx, why)
			delete(m.relays, sessionID)
			m.endReturnedRefusals(run, ended)
			// The session is no longer this listener's to relay, so its relay ends: at once where
			// its run returned already, and at the run's exit otherwise (endRelayOf).
			m.endRelayOf(run, ended)
		}
		m.consumerCounts().left(sessionID)
		m.forgetRepositoryGap(sessionID)
		m.repositoryGapsMu.Lock()
		delete(m.givenBack, sessionID)
		m.repositoryGapsMu.Unlock()
		if m.beforeGapSettle != nil {
			m.beforeGapSettle(sessionID, why, revision)
		}
		// An answered gap mark goes where this pass rejected the entry it stands on, or a later
		// one; its machine mark stays, since its entry write can still be in flight
		// (relayMoveMarks).
		m.gaps.notWanted(sessionID, why, revision)
		return
	}
	// A relay this pass starts was made by the gain the pass applies, by a registration, the one
	// the notice carries or one under way since the pass took its notices, or by a change of the
	// cache (startCauseOf); a run that joins its previous run's relay names why it replaced that
	// run instead (relayFor).
	_, registering := m.registering[sessionID]
	cause := startCauseOf(m.gaining, event, registering)
	switch {
	case run == nil:
		m.start(sessionID, nil, cause, "")
	case run.ended():
		if event&relayResume != 0 && run.owes(notice.woke) {
			m.start(sessionID, run, cause, runReplacedResumedAfterEnd)
		}
	case event&relayRestart != 0 && run.restartedBefore(notice.heard):
		run.stop(m.ctx, relayCancelNewEpoch)
		m.start(sessionID, run, cause, runReplacedNewEpoch)
	case event&relayResume != 0:
		// A run that goes on takes the floor a registration read of its consumer: its record
		// prunes to it in the run's pass (floorOffered). A run that starts in its place drops it
		// at its start (relayStarted).
		m.floorOffered(run, notice.floor)
		if !run.wake(notice.woke) && run.owes(notice.woke) {
			m.start(sessionID, run, cause, runReplacedReturning)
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
		ended := run.stop(m.ctx, reason)
		delete(m.relays, sessionID)
		m.endReturnedRefusals(run, ended)
		m.consumerCounts().left(sessionID)
		m.endRelayOf(run, ended)
	}
	observeStopAll(reason)
}

// takeOwnershipState takes and clears the loss latch, and snapshots ownership with its immutable
// bind evidence under the same lock as setOwned. A loss latched during retirement is drained
// before the loop starts any relay of this snapshot.
func (m *sessionRelays) takeOwnershipState() (lost, owned bool, evidence *bindEvidence) {
	m.eventsMu.Lock()
	defer m.eventsMu.Unlock()
	lost = m.ownershipLost
	m.ownershipLost = false
	return lost, m.owned.Load(), m.ownedBind
}

func (m *sessionRelays) wanted(sessionID string) (bool, relayCancelReason, uint64) {
	if !m.owned.Load() {
		return false, relayCancelBindingLost, 0
	}
	entry, revision, err := m.sessions.GetRevision(sessionID)
	if err != nil {
		return false, relayCancelSessionGone, revision
	}
	if entry.Delivery != session.DeliveryConsumer || entry.MachineID != m.machineID {
		return false, relayCancelNotOurs, revision
	}
	return true, relayCancelUnknown, revision
}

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

func (m *sessionRelays) start(sessionID string, previous *relayRun, cause relayStartCause, replaced runReplacedCause) {
	ctx, cancel := context.WithCancelCause(m.ctx)
	m.runStarts++
	run := &relayRun{sessionID: sessionID, id: nuid.Next(), cancel: cancel, done: make(chan struct{}), resume: make(chan uint64, 1), replied: make(chan struct{}, 1), listed: m.listed[sessionID], listedAt: m.listedAt, gain: m.gain, startID: m.runStarts}
	record, joined := m.relayFor(sessionID, previous, run, cause)
	if joined {
		m.log.runReplaced(sessionID, record.id, run.id, replaced)
	}
	origin := bus.PullOrigin{SessionID: sessionID, RelayID: record.id, RunID: run.id}
	if record.gain != nil {
		origin.BindID = record.gain.bindID
	}
	ctx = bus.WithPullOrigin(ctx, origin)
	// The observation build records the run as its session's latest here, by the ids ctx carries;
	// every other build records nothing.
	observeRunStart(ctx, sessionID, run.done)
	m.relays[sessionID] = run
	m.runs.Go(func() {
		defer close(run.done)
		if previous != nil {
			<-previous.done
		}
		cause := m.relay(ctx, run)
		if ended := run.endCause(ctx); ended != relayCancelUnknown {
			cause = ended
		}
		m.runExited(run, cause)
		if heard, woken := run.exit(); woken && ctx.Err() == nil {
			m.enqueue(sessionID, relayResume, heard, relayConsumerFloor{})
		}
		observeRunExit(ctx, cause)
	})
}

func (m *sessionRelays) relay(ctx context.Context, run *relayRun) relayCancelReason {
	sessionLost, sessionLostFor := false, relayCancelUnknown
	defer func() { m.settleRefusals(ctx, run, sessionLost, sessionLostFor) }()
	defer func() {
		if run.lost == nil {
			m.forget(run, relayForgetPause)
			return
		}
		if ctx.Err() != nil {
			m.handOver(run, run.lost, run.endCause(ctx))
		} else {
			m.forget(run, relayForgetPullEnd)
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
		// lostFor is the cause that decided the run's end where a probe or the settle before a
		// rewind found the session no longer this listener's (relayRun.decideEnd),
		// relayCancelUnknown where its check did not end the run.
		lostFor := relayCancelUnknown
		if probeNext {
			outcome, lostFor = m.probeNATS(ctx, run, probeWoken)
		} else if goesOn, why := m.settleProbeBeforeRewind(ctx, run); !goesOn {
			outcome, lostFor = relayEnded, why
		} else {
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
			// A probe and the settle before a rewind end the run where their own check finds the
			// session no longer this listener's, and the run answers the cause that decided its end
			// (relayRun.decideEnd), as the check below does.
			if lostFor != relayCancelUnknown {
				sessionLost, sessionLostFor = relayEndedBy(lostFor), lostFor
				if m.afterProbeLost != nil {
					m.afterProbeLost(run.sessionID, lostFor)
				}
			}
			if ctx.Err() == nil {
				m.delivery.registrations.mark(run.sessionID)
			}
			return lostFor
		case relayReconnected:
			if m.beforeReconnectWait != nil {
				m.beforeReconnectWait(run.sessionID)
			}
			bus.Reconnected(ctx, lost)
			if ctx.Err() != nil {
				return relayCancelUnknown
			}
			if !quickLoss {
				retry = relayRetryFirst
				break
			}
			if !run.waitRetry(ctx, m.clk(), retry) {
				return relayCancelUnknown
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
				return relayCancelUnknown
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
				return relayCancelUnknown
			}
			retry = min(retry*2, relayRetryMax)
		}
		afterLoss = reconnected
		if ours, why, _ := m.wanted(run.sessionID); !ours {
			why = run.decideEnd(ctx, why)
			sessionLost, sessionLostFor = relayEndedBy(why), why
			if run.lost != nil && ctx.Err() == nil {
				m.handOver(run, run.lost, why)
				run.lost = nil
			}
			return why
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
//
// The observation build holds the restart at relay-before-restart, before the start call and
// before it takes a turn or the session's lock, and at relay-after-restart-before-pull, once the
// start and its filter's settling are done and the lock is released, before the pull; each waits
// on the run's context, and a run cancelled while one held it returns relayEnded. Every other
// build passes both at once.
func (m *sessionRelays) restart(ctx context.Context, run *relayRun) (bus.SessionConsumerStart, *bus.SessionPull, relayOutcome) {
	sessionID := run.sessionID
	if observeRelayBeforeRestart(ctx, sessionID) && ctx.Err() != nil {
		return bus.SessionConsumerStart{}, nil, relayEnded
	}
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
			m.consumerCounts().started(sessionID, start)
			m.relayStarted(run, start)
			if observeRelayAfterRestart(ctx, sessionID, observedBoundaryOf(start, true)) && ctx.Err() != nil {
				return bus.SessionConsumerStart{}, nil, relayEnded
			}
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
		m.consumerCounts().started(sessionID, start)
		m.relayStarted(run, start)
		if observeRelayAfterRestart(ctx, sessionID, observedBoundaryOf(start, false)) && ctx.Err() != nil {
			return bus.SessionConsumerStart{}, nil, relayEnded
		}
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
		// A session id that names no consumer is no consumer lost: no registration of it is
		// taken (refusedInvalidSessionID), so it counts in neither series.
		if errors.Is(err, bus.ErrSessionConsumerNotFound) {
			m.consumerCounts().foundNone(ctx, sessionID)
		}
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

// The reasons envoy_session_consumer_restarts_total counts a recreation of a session's consumer
// by, beside metrics.Other for a recreation of none of them: a restart that created a consumer at
// the start a failed restart left pending, one that created again a consumer whose next sequence
// was past the stream's end, or one that created again a consumer with nothing awaiting an
// acknowledgement for which the server still held a waiting pull request
// (bus.SessionConsumers.RestartAtFloorDroppingRequests).
const (
	// consumerRestartRedeliver: a relay's restart deleted and created the consumer because messages
	// it delivered awaited an acknowledgement (bus.SessionConsumerStart.Redeliver), as a paused
	// relay's rewind out of its probe does; the routine work of every session that stalls.
	consumerRestartRedeliver = "redeliver"
	// consumerRestartLost: a session whose relay found no consumer had it made again by its next
	// registration (sessionConsumerCounts.registered).
	consumerRestartLost = "lost"
	// consumerRestartRepair: the repair after a registration's entry or a consumer delete made a
	// consumer the session's entry promised and the stream lacked (repairRegistered).
	consumerRestartRepair = "repair"
)

// Every series sessionConsumerCounts writes.
const (
	sessionsWithoutConsumerMetric = "envoy_sessions_without_consumer"
	consumerMissingMetric         = "envoy_session_consumer_missing_total"
	consumerRestartsMetric        = "envoy_session_consumer_restarts_total"
)

// sessionConsumerCounts counts the session consumers this listener's relays found missing, and
// each recreation of a session's consumer, which is no relay start. A session is without its
// consumer from its relay's restart that found none (restartFailed's
// bus.ErrSessionConsumerNotFound) until something gives it one again or its relay leaves this
// listener: its next registration's consumer call (registered), a repair (repaired), a later
// restart of its relay that finds or makes one (started), or the relay's end here (left). A
// start that keeps its consumer (the keep of RestartAtFloor, KeepListed) counts no restart. A nil
// sessionConsumerCounts counts nothing: a test's delivery that reads no count.
type sessionConsumerCounts struct {
	without  *metrics.FixedGauge
	missing  *metrics.FixedCounter
	restarts *metrics.FixedCounter

	// mu guards lacking: the sessions this listener holds without a consumer, which without
	// reads as its value.
	mu      sync.Mutex
	lacking map[string]struct{}
}

// newSessionConsumerCounts registers the three series on met, each written at 0 from the start.
func newSessionConsumerCounts(met *metrics.Registry) *sessionConsumerCounts {
	return &sessionConsumerCounts{
		without: met.NewFixedGauge(sessionsWithoutConsumerMetric,
			"Sessions whose relay on this listener found no consumer and that have not had one since: no registration, repair or relay start has given them one, and their relay has not left this listener"),
		missing: met.NewFixedCounter(consumerMissingMetric,
			"Restarts of a session's relay on this listener that found no consumer for the session"),
		restarts: met.NewFixedCounter(consumerRestartsMetric,
			"Recreations of a session's consumer, which are not relay starts, by reason: redeliver (a relay's restart with messages awaiting an acknowledgement), lost (a registration made again the consumer its relay found missing), repair (the repair after a registration or a delete made the consumer the entry promised), other",
			metrics.Label{Name: "reason", Values: []string{consumerRestartRedeliver, consumerRestartLost, consumerRestartRepair}}),
		lacking: map[string]struct{}{},
	}
}

// foundNone counts a restart of sessionID's relay that found no consumer, and holds the session
// as one without its consumer unless the run ended before the count could be recorded.
func (c *sessionConsumerCounts) foundNone(ctx context.Context, sessionID string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	if ctx.Err() != nil {
		c.mu.Unlock()
		return
	}
	c.missing.Inc()
	c.lacking[sessionID] = struct{}{}
	c.without.Set(float64(len(c.lacking)))
	c.mu.Unlock()
}

// clear ends sessionID's time without its consumer, and reports whether it was without one.
func (c *sessionConsumerCounts) clear(sessionID string) bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, lacked := c.lacking[sessionID]; !lacked {
		return false
	}
	delete(c.lacking, sessionID)
	c.without.Set(float64(len(c.lacking)))
	return true
}

// registered is a registration's consumer call for sessionID that left the session a consumer,
// created reporting whether the call created it: one it created for a session whose relay found
// none is the lost consumer made again.
func (c *sessionConsumerCounts) registered(sessionID string, created bool) {
	if c.clear(sessionID) && created {
		c.restarts.Inc(consumerRestartLost)
	}
}

// repaired is a repair that created sessionID's consumer (repairRegistered).
func (c *sessionConsumerCounts) repaired(sessionID string) {
	if c == nil {
		return
	}
	c.clear(sessionID)
	c.restarts.Inc(consumerRestartRepair)
}

// started is a restart of sessionID's relay that answered start: the session has a consumer, and
// one the restart created is a recreation, redeliver when it created the consumer again for the
// messages awaiting an acknowledgement, other otherwise.
func (c *sessionConsumerCounts) started(sessionID string, start bus.SessionConsumerStart) {
	if c == nil {
		return
	}
	c.clear(sessionID)
	switch {
	case start.Redeliver:
		c.restarts.Inc(consumerRestartRedeliver)
	case start.Created:
		c.restarts.Inc(metrics.Other)
	}
}

// left is the end of sessionID's relay on this listener: a session it no longer relays is none of
// its sessions without a consumer.
func (c *sessionConsumerCounts) left(sessionID string) { c.clear(sessionID) }

// consumerCounts is the delivery's sessionConsumerCounts, nil for a relay a test built without a
// delivery.
func (m *sessionRelays) consumerCounts() *sessionConsumerCounts {
	if m.delivery == nil {
		return nil
	}
	return m.delivery.consumerCounts
}

// outcomes is the delivery's deliveryOutcomes, nil for a relay a test built without a delivery or
// whose delivery counts none.
func (m *sessionRelays) outcomes() *deliveryOutcomes {
	if m.delivery == nil {
		return nil
	}
	return m.delivery.outcomes
}

func (m *sessionRelays) rememberProbe(run *relayRun, sent uint64) bool {
	m.framesMu.Lock()
	if len(run.unanswered) == 0 {
		m.framesMu.Unlock()
		return false
	}
	frame := run.unanswered[0]
	if frame.answered || frame.sentMark != sent {
		m.framesMu.Unlock()
		return false
	}
	var dropped map[string]*relayFrame
	for token, held := range run.outstanding {
		if held != frame {
			delete(m.frames, token)
			delete(m.noticeFrames, held.noticeToken())
			delete(run.outstanding, token)
			m.forgottenLocked(token, held)
			if dropped == nil {
				dropped = map[string]*relayFrame{}
			}
			dropped[token] = held
		}
	}
	run.unanswered = nil
	frame.probed = true
	run.probe, run.pausedOn = frame, frame.sentMark
	record := run.relay
	m.framesMu.Unlock()
	if record != nil && len(dropped) > 0 {
		m.log.forget(record.sessionID, record.id, run.id, relayForgetPause, dropped)
	}
	return true
}

func (m *sessionRelays) probeAnswered(run *relayRun) bool {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	return run.probe == nil || run.probe.answered
}

func (m *sessionRelays) retireProbe(run *relayRun) (*relayFrame, string, time.Time) {
	m.framesMu.Lock()
	frame := run.probe
	if frame == nil {
		m.framesMu.Unlock()
		return nil, "", time.Time{}
	}
	dropped := run.outstanding
	for token, held := range dropped {
		delete(m.frames, token)
		delete(m.noticeFrames, held.noticeToken())
		m.forgottenLocked(token, held)
	}
	run.outstanding = nil
	run.unanswered = nil
	run.probe = nil
	select {
	case <-run.replied:
	default:
	}
	record := run.relay
	m.framesMu.Unlock()
	if record != nil && len(dropped) > 0 {
		m.log.forget(record.sessionID, record.id, run.id, relayForgetPause, dropped)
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

func (m *sessionRelays) settleProbeBeforeRewind(ctx context.Context, run *relayRun) (bool, relayCancelReason) {
	frame, reply, nakUntil := m.retireProbe(run)
	if frame == nil {
		return true, relayCancelUnknown
	}
	if !m.waitProbeRetry(ctx, nakUntil) {
		return false, relayCancelUnknown
	}
	if ours, why, _ := m.wanted(run.sessionID); !ours {
		return false, run.decideEnd(ctx, why)
	}
	if reply != bus.RelayReplyDone {
		return true, relayCancelUnknown
	}
	if m.repositories != nil {
		if _, admitted := m.delivery.admissions.of(run.sessionID); !admitted {
			return true, relayCancelUnknown
		}
	}
	unlock := m.delivery.locks.lock(run.sessionID)
	callCtx, cancel := clock.WithShownTimeout(m.clk(), ctx, relayRestartCallBudget())
	_, _, incarnation := m.probeIncarnationMatches(bus.WithLockHeld(callCtx), run, frame)
	if incarnation == probeMatches {
		if frame.probeReceipt {
			nakUntil = m.settleOwedReceipt(bus.WithLockHeld(callCtx), frame)
		} else {
			m.answerConsumer(frame, bus.RelayReplyDone, frame.acker.Ack())
		}
	}
	cancel()
	unlock()
	return m.waitProbeRetry(ctx, nakUntil), relayCancelUnknown
}

func (m *sessionRelays) waitProbeRetry(ctx context.Context, until time.Time) bool {
	if remaining := until.Sub(m.clk().Now()); remaining > 0 {
		return m.clk().Sleep(ctx, remaining) == nil
	}
	return ctx.Err() == nil
}

func (m *sessionRelays) reserveProbeTakeover(run *relayRun, frame *relayFrame) bool {
	m.framesMu.Lock()
	if run.probe != frame || frame.answered {
		m.framesMu.Unlock()
		return false
	}
	dropped := run.outstanding
	for token, held := range dropped {
		delete(m.frames, token)
		delete(m.noticeFrames, held.noticeToken())
		m.forgottenLocked(token, held)
	}
	run.outstanding = nil
	record := run.relay
	m.framesMu.Unlock()
	if record != nil && len(dropped) > 0 {
		m.log.forget(record.sessionID, record.id, run.id, relayForgetPause, dropped)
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
// registration, probes again. Where its own check finds the session no longer this listener's
// (wanted), it ends the run with relayEnded and answers the cause that decided the run's end
// beside it (relayRun.decideEnd), relayCancelUnknown otherwise.
func (m *sessionRelays) probeNATS(ctx context.Context, run *relayRun, woken bool) (relayOutcome, relayCancelReason) {
	rewind := func(cause relayRewindCause) (relayOutcome, relayCancelReason) {
		m.logRewind(run.sessionID, cause)
		return relayRewind, relayCancelUnknown
	}
	if ctx.Err() != nil {
		return relayEnded, relayCancelUnknown
	}
	if m.beforeProbe != nil {
		m.beforeProbe(run.sessionID)
	}
	if ours, why, _ := m.wanted(run.sessionID); !ours {
		why = run.decideEnd(ctx, why)
		m.forget(run, relayForgetPause)
		return relayEnded, why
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
		return relayPaused, relayCancelUnknown
	}
	if !matches(info.Config.FilterSubject) && !slices.ContainsFunc(info.Config.FilterSubjects, matches) {
		return rewind(filterChanged)
	}
	filter, _, err := m.storedFilter(locked, run.sessionID)
	if err != nil {
		return relayPaused, relayCancelUnknown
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
		return relayEnded, relayCancelUnknown
	}
	if ours, why, _ := m.wanted(run.sessionID); !ours {
		why = run.decideEnd(ctx, why)
		m.forget(run, relayForgetPause)
		return relayEnded, why
	}
	owed := m.owedRepositoryGap(run.sessionID)
	m.framesMu.Lock()
	if frame.answered {
		m.framesMu.Unlock()
		return rewind(relayRewindReply)
	}
	// The gap the frame carried when it was sent before is no new notice: only a repository mark
	// the frame has not carried yet is one.
	notice := owed != "" && owed != frame.gapMark
	if owed != "" {
		if !frame.gap {
			frame.gap, frame.gapReason = true, bus.RelayGapRepositoryWithheld
		}
		frame.gapMark = owed
	}
	frame.sentAt, frame.sentMark, frame.again = m.clk().Now(), m.delivery.mark(), true
	run.pausedOn = frame.sentMark
	deadline := frame.sentAt.Add(m.receiptWait)
	m.framesMu.Unlock()
	m.endGiveBacks(run.sessionID, verdict)
	if err := m.sendFrame(callCtx, run, msg, frame.streamID, frame.gap, frame.gapReason, frame.reply); err != nil {
		return rewind(relayRewindSendFailed)
	}
	// The probe is one more copy of the message sent to the session: it counts as sent, and as a
	// redelivery (framePublished). It tells the gap mark only of a notice it carries (notice): a
	// resend of a frame the session already had is not the next frame an answered mark pairs.
	if notice {
		m.gaps.frameSent(run.sessionID, true)
	}
	m.framePublished(frame)
	if owed != "" {
		m.repositoryGapSent(ctx, run.sessionID, owed)
	}
	unlock()
	unlock = func() {}
	wait, endWait := m.clk().WithDeadline(ctx, deadline)
	defer endWait()
	select {
	case <-ctx.Done():
		return relayEnded, relayCancelUnknown
	case <-run.replied:
		return rewind(relayRewindReply)
	case <-wait.Done():
		if m.probeAnswered(run) {
			return rewind(relayRewindReply)
		}
		return relayPaused, relayCancelUnknown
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
		m.forget(run, relayForgetPullEnd)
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
				m.forget(run, relayForgetOther)
			}
			pull.Stop()
			return
		}
		m.handOver(run, pull, run.endCause(ctx))
	}()
	if start.StreamID == "" {
		m.logger.Warn("session relay could not read the stream's identity; retrying", slog.String("session_id", sessionID), slog.String("error", bus.ErrNoStreamID.Error()))
		return relayRetry
	}
	streamID, gap, gapReason, owed, carried := start.StreamID, start.Gap, bus.RelayGapRetention, "", ""
	m.pruneRefusals(run, start)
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
			// The relay's refusal of the message, counted once in its relay under the verdict's
			// reason; acknowledged, the message is settled.
			m.refuse(run, streamID, msg, verdict.reason, m.acknowledgeWithheld(sessionID, streamID, msg, verdict.reason))
			continue
		case frameDrop:
			m.endGiveBacks(sessionID, verdict)
			m.refuse(run, streamID, msg, verdict.reason, m.acknowledgeWithheld(sessionID, streamID, msg, verdict.reason))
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

func (m *sessionRelays) acknowledgeWithheld(sessionID, streamID string, msg bus.SessionMessage, reason string) bool {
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
		return false
	}
	m.endRefusal(sessionID, streamID, msg.StreamSeq, relayRefusalEndEdgeWithheld)
	m.logger.Info(who+" withheld a frame from a session",
		slog.String("session_id", sessionID), slog.String("subject", msg.Subject), slog.String("reason", reason))
	return true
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
	reply := bus.SessionReplySubject(m.inbox, run.sessionID)
	token := reply[strings.LastIndexByte(reply, '.')+1:]
	frame := &relayFrame{run: run, acker: msg.SessionAcker, sentAt: m.clk().Now(), sentMark: m.delivery.mark(), delivered: msg.Delivered, gapMark: owed,
		reply: reply, subject: msg.Subject, streamID: streamID, streamSeq: msg.StreamSeq, storedAt: msg.StoredAt, gap: gap, gapReason: gapReason}
	if receipt := bus.KeepOf(msg.Header).Receipt; receipt.ID != "" && json.Unmarshal(msg.Data, &frame.item) == nil {
		frame.receipt = receipt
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
	frame.relay = run.relay
	m.frameRecordedLocked(frame, msg)
	m.framesMu.Unlock()
	err := m.sendFrame(ctx, run, msg, streamID, gap, gapReason, reply)
	if err != nil {
		m.framePublishFailed(frame)
		return err
	}
	m.gaps.frameSent(run.sessionID, gap)
	m.framePublished(frame)
	return nil
}

func (m *sessionRelays) sendFrame(ctx context.Context, run *relayRun, msg bus.SessionMessage, streamID string, gap bool, gapReason bus.RelayGapReason, reply string) error {
	out := &nats.Msg{
		Subject: bus.DeliverSubject(run.sessionID),
		Reply:   reply,
		Header:  bus.RelayFrameHeader(msg.Subject, msg.StreamSeq, streamID, msg.Delivered, msg.StoredAt, gap, gapReason),
		Data:    msg.Data,
	}
	err := m.delivery.consumers.Publish(ctx, out)
	var tooLarge *bus.MessageTooLargeError
	if !errors.As(err, &tooLarge) {
		return err
	}
	out.Reply = m.noticeReply(run, reply)
	if err := m.publishTooLargeNotice(ctx, run.sessionID, out, msg, streamID, tooLarge); err != nil {
		return err
	}
	// The notice that went out is the relay's own refusal of the message under too_large, counted
	// once for the message whether or not the session answers it (onReply).
	m.refuse(run, streamID, msg, refusalTooLarge, false)
	return nil
}

func (m *sessionRelays) noticeReply(run *relayRun, reply string) string {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	token := replyToken(reply)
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

func replyToken(reply string) string {
	return reply[strings.LastIndexByte(reply, '.')+1:]
}

func (f *relayFrame) noticeToken() string {
	if f.noticeReply == "" {
		return ""
	}
	return replyToken(f.noticeReply)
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

func (m *sessionRelays) forget(run *relayRun, cause relayForgetCause) map[string]*relayFrame {
	m.framesMu.Lock()
	dropped := run.outstanding
	for token, held := range dropped {
		delete(m.frames, token)
		delete(m.noticeFrames, held.noticeToken())
		m.forgottenLocked(token, held)
	}
	run.outstanding = nil
	run.unanswered = nil
	run.probe = nil
	select {
	case <-run.replied:
	default:
	}
	record := run.relay
	m.framesMu.Unlock()
	if record != nil && len(dropped) > 0 {
		m.log.forget(record.sessionID, record.id, run.id, cause, dropped)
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
	dropped := slices.Collect(maps.Values(m.forget(run, relayForgetHandOver)))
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
	reply := string(bytes.TrimSpace(msg.Data))
	var (
		summary   relayRefusalSummary
		isSummary bool
		class     int
		isClass   bool
	)
	switch reply {
	case bus.RelayReplyReceived, bus.RelayReplyProgress, bus.RelayReplyDone, bus.RelayReplyNak:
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
	live := frame != nil
	var receipt relayReceipt
	if live {
		receipt = relayReceipt{sessionID: frame.run.sessionID, relay: frame.relay, identity: frame.identity, notice: notice}
	} else {
		var known bool
		if receipt, known = m.forgotten[token]; !known {
			m.framesMu.Unlock()
			return
		}
	}
	if receipt.sessionID != sessionID {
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
				slog.String("session_id", receipt.sessionID), slog.String("reply_session_id", sessionID), slog.String("reply", reply),
				slog.Int("held", held))
		}
		return
	}
	if isClass || isSummary {
		// A refusal's class and a refusal summary are measurements of the session's refusals, not
		// a receipt, a completion or a nak: no outcome counts them (replyCountedLocked), and one for
		// a frame the relay has forgotten (forgotten) has no frame to note it on.
		if !live {
			m.framesMu.Unlock()
			return
		}
		if isClass {
			now := m.clk().Now()
			evicted := m.evictedLineLocked(m.noteRefusalClassLocked(frame, class, now))
			m.framesMu.Unlock()
			evicted.write(m, sessionID, now)
			return
		}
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
	withheld, reason := relayAnswerOf(msg)
	// An answer to a too-large notice stands for a message the session never received whole: it
	// counts no receipt or completion. Any marked answer to a notice (withhold), and any of the
	// session's answers but its own nak, which has the message sent again and counts as the
	// session's nak, is the message's too_large refusal, whichever reaches the record first: the
	// notice's publish (sendFrame), or an answer that arrives before sendFrame counts, such as an
	// edge socket's nak of a notice it holds, marked withheld under the hold's reason. A done
	// settles the message.
	if receipt.notice && (withheld || reply != bus.RelayReplyNak) {
		withheld, reason = true, refusalTooLarge
	}
	m.replyCountedLocked(receipt.relay, receipt.identity, reply, withheld, reason)
	if !live {
		m.framesMu.Unlock()
		return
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
	case bus.RelayReplyNak:
		notedAt = m.clk().Now()
		evicted = m.evictedLineLocked(m.noteRefusalLocked(frame, notedAt))
	case bus.RelayReplyDone:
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
	if reply == bus.RelayReplyDone || reply == bus.RelayReplyNak {
		delete(m.frames, awaited)
		delete(frame.run.outstanding, awaited)
		delete(m.noticeFrames, frame.noticeToken())
	}
	frame.run.answered.Store(true)
	probed, reMark := frame.probed, false
	if probed {
		frame.probeReply = reply
		frame.probeReceipt = owesReceipt
		if reply == bus.RelayReplyNak {
			frame.nakUntil = m.clk().Now().Add(relayNakDelayFor(m.nakDelay, frame.delivered))
		}
		select {
		case frame.run.replied <- struct{}{}:
		default:
		}
		reMark = reply == bus.RelayReplyNak && frame.gapMark != ""
	}
	m.framesMu.Unlock()
	var err error
	switch {
	case probed:
		if reMark {
			m.scheduleReMark(frame.run.sessionID)
		}
	case reply == bus.RelayReplyProgress:
		err = frame.acker.InProgress()
	case reply == bus.RelayReplyDone:
		if owesReceipt {
			go func() {
				defer m.lines.Done()
				m.settleOwedReceipt(context.Background(), frame)
			}()
		} else {
			err = frame.acker.Ack()
		}
	case reply == bus.RelayReplyNak:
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
			m.logRefusedFrameEnd(sessionID, takenKey, takenRefused, frame.delivered, bus.RelayReplyDone, takenAt)
		}()
	}
}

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
