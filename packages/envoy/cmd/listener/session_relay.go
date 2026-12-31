package main

import (
	"bytes"
	"cmp"
	"context"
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
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/internal/routing"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/pace"
)

const (
	relayHeaderAnswer       = "Envoy-Relay-Answer"
	relayHeaderAnswerReason = "Envoy-Relay-Answer-Reason"
	relayAnswerWithheld     = "withheld"
	relayHeaderWithheld     = "Envoy-Relay-Withheld"
	relayHeaderSending      = "Envoy-Relay-Sending"
)

const (
	relayHeaderFirstHandling      = bus.FirstHandlingHeader
	relayHeaderFirstHandlingReply = "Envoy-First-Handling-Reply"
	relayFirstHandlingPrefix      = "first:v1:"
	directSendProofWriteBudget    = 500 * time.Millisecond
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
	relayReplyReadWait        = 2 * time.Second
	relayPauseFirst           = 2 * time.Second
	relayPauseMax             = 30 * time.Second
	relayNakDelay             = time.Second
	relayNakDelayMax          = 30 * time.Second
	relayRetryFirst           = time.Second
	relayRetryMax             = 30 * time.Second
	relayMissingBound         = 30 * time.Second
	relayPruneInterval        = 30 * time.Second
	relayRequeueRepeats       = 2
	relayRestartLimit         = 32
	relayRefusedReplyLogEvery = time.Minute
)

var (
	relayReceiptWaitBuild string
	relayPauseFirstBuild  string
)

var (
	listenerRelayReceiptWait = listenerBuildDuration("relayReceiptWaitBuild", relayReceiptWaitBuild, relayReceiptWait)
	listenerRelayPauseFirst  = listenerBuildDuration("relayPauseFirstBuild", relayPauseFirstBuild, relayPauseFirst)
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
	relayMissing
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
	delivery          *sessionDelivery
	checkCounters     productionCheckCounters
	cfg               listenerDeliveryHandlerConfig
	registry          *store.Registry
	sessions          *session.SessionRegistry
	machineID         string
	logger            *logging.Logger
	inbox             string
	replyPrefix       string
	pauseFirst        time.Duration
	pauseMax          time.Duration
	receiptWait       time.Duration
	replyReadWait     time.Duration
	doneRangesBound   int
	floorReadInterval time.Duration
	clock             clock.Clock
	nakDelay          time.Duration
	missingCopiesMu   sync.Mutex
	missingCopies     pace.Repeat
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

	ctx           context.Context
	cancel        context.CancelCauseFunc
	owned         atomic.Bool
	stopChange    func()
	runs          inflight
	loopDone      chan struct{}
	stopOnce      sync.Once
	handOverTimer clock.Timer
	handOverEnded error

	eventsMu             sync.Mutex
	events               map[string]relayNotice
	ownershipChanged     bool
	ownershipLost        bool
	ownedBind            *bindEvidence
	wake                 chan struct{}
	beforeOwnershipDrain func()
	beforeStartRecord    func(observationPoint)
	beforeGapSettle      func(sessionID string, why relayCancelReason, revision uint64)

	relays            map[string]*relayRun
	stopped           map[string]*relayRun
	listed            map[string]*jetstream.ConsumerInfo
	listedAt          uint64
	listAsked         time.Time
	gain              *bindEvidence
	gaining           bool
	passOwned         bool
	registering       map[string]struct{}
	listRefusedLogged bool
	sweep             *sessionConsumerSweep
	bindings          *bindEvidenceHolder
	log               *relayLog
	moves             relayMoveMarks
	registrations     *relayRegistrations

	restarts chan struct{}

	framesMu                       sync.Mutex
	repliesClosed                  bool
	frames                         map[string]*relayFrame
	noticeFrames                   map[string]string
	refusedLoggedAt                time.Time
	refusedHeld                    int
	proofs                         map[string]*relaySessionProofs
	receiptBinding                 uint64
	records                        map[*relayRecord]struct{}
	forgotten                      map[string]relayReceipt
	openReceipts, awaitingReceipts int
	refusals                       map[string]map[relayRefusal]relayRefused
	leftAnswers                    map[string]map[string]seqRanges
	heldAnswers                    map[string]map[session.ExpiryKey]*heldRelayAnswer
	waitingAnswers                 map[string]*answerWrite
	stops                          map[string][]*stopEvidence
	judgingAnswers                 map[string]bool
	answerWrites                   sessionLocks
	lines                          inflight
	runStarts                      uint64

	gaps                gapNotices
	expiry              expiryWalker
	beforeReconnectWait func(sessionID string)
	beforeReply         func()
	beforeProbe         func(sessionID string)
	afterProbeLost      func(sessionID string, why relayCancelReason)
}

type relayRefusal struct {
	streamID string
	seq      uint64
}

type relayRefused struct {
	owner              *relayRun
	firstNak           time.Time
	naks               int
	delivered          uint64
	classes            uint8
	noticeNotCanonical bool
	lastActive         time.Time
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

func (m *sessionRelays) edgeRefusedNotice(sessionID, streamID string, seq uint64) bool {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	return m.refusals[sessionID][relayRefusal{streamID: streamID, seq: seq}].noticeNotCanonical
}

func (m *sessionRelays) noteRefusalLocked(frame *relayFrame, now time.Time, noticeNotCanonical bool) (relayRefusal, relayRefused, bool) {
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
	refused.noticeNotCanonical = refused.noticeNotCanonical || noticeNotCanonical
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
	relayCancelTermEnded
)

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
	case relayCancelTermEnded:
		return "term_ended"
	default:
		return "unknown"
	}
}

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
	entry             session.SessionEntry
	entryRevision     uint64
	id                string
	cancel            context.CancelCauseFunc
	endedFor          atomic.Uint32
	relay             *relayRecord
	returned          bool
	done              chan struct{}
	lockedAt, heardAt time.Time
	sentFrame         bool
	unresolvedNamed   bool
	restartedAt       atomic.Uint64
	attemptedAt       atomic.Uint64
	resume            chan uint64
	pausedOn          uint64
	probe             *relayFrame
	replied           chan struct{}
	consumerName      string
	consumerCreated   time.Time
	filter            []string
	unfollowed        bool
	answered          atomic.Bool
	listed            *jetstream.ConsumerInfo
	listedAt          uint64
	listAsked         time.Time
	gain              *bindEvidence
	outstanding       map[string]*relayFrame
	unanswered        []*relayFrame
	lost              *bus.SessionPull
	pull              *bus.SessionPull
	requestLeft       time.Time
	connLost          error
	connLostOnMain    bool
	missingUntil      time.Time
	missingWait       time.Duration
	sentSeq           uint64
	startID           uint64
	receiptBinding    uint64
	proofFloorRead    time.Time
	requeueRepeats    int
	exitMu            sync.Mutex
	exiting           bool
}

func (r *relayRun) decideEnd(ctx context.Context, cause relayCancelReason) relayCancelReason {
	if cancelled := relayCancelledFor(ctx); cancelled != relayCancelUnknown {
		cause = cancelled
	}
	if r.endedFor.CompareAndSwap(uint32(relayCancelUnknown), uint32(cause)) {
		return cause
	}
	return relayCancelReason(r.endedFor.Load())
}

func (r *relayRun) stop(ctx context.Context, cause relayCancelReason) relayCancelReason {
	cause = r.decideEnd(ctx, cause)
	r.cancel(cause)
	return cause
}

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
	return heard > r.attemptedAt.Load()
}

func (r *relayRun) restartedBefore(heard uint64) bool {
	at := r.restartedAt.Load()
	return at != 0 && at < heard
}

func registeredAgain(was, now session.SessionEntry) bool {
	return now.AdmissionToken != was.AdmissionToken || now.RepositoryGap == was.RepositoryGap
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
	pull           *bus.SessionPull
	acker          bus.SessionAcker
	sentAt         time.Time
	sentSeq        uint64
	sentMark       uint64
	delivered      uint64
	sending        uint64
	answered       bool
	proofReply     string
	proofEpoch     string
	summaryHeard   bool
	gapMark        string
	reply, subject string
	storedAt       time.Time
	gap            bool
	gapReason      bus.RelayGapReason
	gapKey         *session.ExpiryKey
	probed         bool
	probeReply     string
	probeReceipt   bool
	nakUntil       time.Time
	noticeReply    string
	receipt        bus.KeptReceipt
	item           contracts.Envelope
	streamSeq      uint64
	streamID       string
	judgedBy       string
	relay          *relayRecord
	identity       *relayIdentity
	again          bool
	afterNak       bool
	role           string
	delivery       session.ExpiryDelivery
	mail           session.ExpiryCandidate
	handedOut      bool
	withheld       *session.ExpiryDelivery
	takenSince     bool
	write          *answerWrite
	recordedFirst  bool
}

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

type relaySessionProofs struct {
	receiver, streamID string
	byPublication      map[relayReceiptPublication]*relaySendProof
	byToken            map[string]*relaySendProof
	skippedThrough     uint64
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
		pauseFirst:        listenerRelayPauseFirst,
		nakDelay:          relayNakDelay,
		pauseMax:          relayPauseMax,
		receiptWait:       listenerRelayReceiptWait,
		replyReadWait:     relayReplyReadWait,
		doneRangesBound:   relayDoneRangesBound,
		floorReadInterval: relayFloorReadInterval,
		handOverWait:      bus.SessionPullDrainWait,
		loopDone:          make(chan struct{}),
		events:            map[string]relayNotice{},
		wake:              make(chan struct{}, 1),
		relays:            map[string]*relayRun{},
		stopped:           map[string]*relayRun{},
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
	delivery.consumers.SetOwed(m.oldestOwed)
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
	m.framesMu.Lock()
	changed := m.owned.Swap(owned) != owned
	if changed && !owned {
		m.receiptBinding++
		m.proofs = nil
	}
	m.framesMu.Unlock()
	if !changed {
		m.eventsMu.Unlock()
		return
	}
	if owned {
		m.sweep.termGained()
	} else {
		m.delivery.registrations.clear()
		m.sweep.termLost()
	}
	m.ownershipChanged = true
	if !owned {
		m.ownershipLost = true
	} else {
		m.ownedBind = m.bindings.evidence()
	}
	m.eventsMu.Unlock()
	m.logger.Info("session relays follow the receive-term election", slog.Bool("relaying", owned))
	m.signal()
}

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

func (m *sessionRelays) beginStop() {
	m.stopOnce.Do(func() {
		if m.stopChange != nil {
			m.stopChange()
		}
		m.eventsMu.Lock()
		m.events = nil
		m.eventsMu.Unlock()
		ended := fmt.Errorf("the listener's stop gave its relays' hand-overs %s", m.handOverWait)
		m.handOverEnded = ended
		m.handOverTimer = m.clk().AfterFunc(m.handOverWait, func() { m.handOverEnd(ended) })
		m.cancel(relayCancelListenerStopping)
	})
}

func (m *sessionRelays) waitReplyWrites(ctx context.Context) bool {
	m.framesMu.Lock()
	m.repliesClosed = true
	m.framesMu.Unlock()
	m.retryHeldAnswers()
	m.lines.wait(ctx)
	m.retryHeldAnswers()
	return m.lines.wait(ctx)
}

func (m *sessionRelays) waitCleanStopWrites(ctx context.Context) {
	if m == nil || m.cancel == nil {
		return
	}
	m.beginStop()
	if !closedWithin(ctx, m.loopDone) {
		m.logger.Warn("session relay loop still running before lease release")
		return
	}
	if !m.runs.wait(ctx) {
		m.logger.Warn("session relays still running before lease release")
		return
	}
	if !m.waitReplyWrites(ctx) {
		m.logger.Warn("session relay writes still in flight before lease release")
	}
}

func (m *sessionRelays) stop(ctx context.Context) {
	if m == nil || m.cancel == nil {
		return
	}
	m.beginStop()
	defer func() {
		m.handOverTimer.Stop()
		m.handOverEnd(m.handOverEnded)
	}()
	if !closedWithin(ctx, m.loopDone) {
		m.logger.Warn("session relay loop still running at shutdown")
		return
	}
	if !m.runs.wait(ctx) {
		m.logger.Warn("session relays still running at shutdown")
	}
	if !m.waitReplyWrites(ctx) {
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
			m.pruneStopped()
			continue
		case <-m.wake:
		}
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
		var owned bool
		var gain *bindEvidence
		for {
			if lost {
				ownershipChanged = true
				m.stopAll(relayCancelTermEnded)
			}
			var changed bool
			changed, lost, owned, gain = m.takeOwnershipState()
			ownershipChanged = ownershipChanged || changed
			if !lost {
				break
			}
		}
		m.passOwned = owned
		if ownershipChanged {
			if !owned {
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
			m.listedAt, m.listAsked = m.delivery.mark(), m.clk().Now()
			var complete bool
			m.listed, complete = m.listConsumers()
			m.eventsMu.Lock()
			if !m.ownershipChanged {
				if complete {
					m.sweep.termListed(m.listed)
				} else {
					m.sweep.termListFailed()
				}
			}
			m.eventsMu.Unlock()
			observeGainStart(len(events))
		}
		for sessionID, notice := range events {
			m.apply(sessionID, notice)
		}
		m.listed, m.gain, m.gaining = nil, nil, false
		observeLoopPass(m.passOwned && m.owned.Load())
	}
}

func (m *sessionRelays) apply(sessionID string, notice relayNotice) {
	event := notice.event
	run := m.relays[sessionID]
	if ours, why, revision := m.wantedInPass(sessionID); !ours {
		m.framesMu.Lock()
		var ended relayCancelReason
		if run != nil {
			ended = m.stopRun(sessionID, run, why)
		}
		delete(m.proofs, sessionID)
		delete(m.heldAnswers, sessionID)
		m.framesMu.Unlock()
		if run != nil {
			m.endReturnedRefusals(run, ended)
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
		m.gaps.notWanted(sessionID, why, revision)
		return
	}
	entry, revision, err := m.sessions.GetRevision(sessionID)
	epochChanged := false
	if run != nil && err == nil {
		epochChanged = entry.Epoch != run.entry.Epoch
		if epochChanged {
			event |= relayRestart
		}
		if epochChanged || revision != run.entryRevision && registeredAgain(run.entry, entry) {
			event |= relayResume
			notice.woke = max(notice.woke, m.delivery.mark())
		}
		run.entry, run.entryRevision = entry, revision
	}
	_, registering := m.registering[sessionID]
	cause := startCauseOf(m.gaining, event, registering)
	if event&relayRestart != 0 {
		m.framesMu.Lock()
		if proofs := m.proofs[sessionID]; proofs != nil && proofs.receiver != m.receiptReceiver(sessionID) {
			delete(m.proofs, sessionID)
		}
		m.framesMu.Unlock()
	}
	switch {
	case run == nil:
		m.start(sessionID, entry, revision, nil, cause, "")
	case run.ended():
		if event&relayResume != 0 && run.owes(notice.woke) {
			m.start(sessionID, entry, revision, run, cause, runReplacedResumedAfterEnd)
		}
	case epochChanged || event&relayRestart != 0 && run.restartedBefore(notice.heard):
		run.stop(m.ctx, relayCancelNewEpoch)
		m.start(sessionID, entry, revision, run, cause, runReplacedNewEpoch)
	case event&relayResume != 0:
		m.floorOffered(run, notice.floor)
		if !run.wake(notice.woke) && run.owes(notice.woke) {
			m.start(sessionID, entry, revision, run, cause, runReplacedReturning)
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
		ended := m.stopRun(sessionID, run, reason)
		m.endReturnedRefusals(run, ended)
		m.consumerCounts().left(sessionID)
		m.endRelayOf(run, ended)
	}
	m.repositoryGapsMu.Lock()
	clear(m.repositoryGaps)
	clear(m.givenBack)
	m.repositoryGapsMu.Unlock()
	observeStopAll(reason)
}

func (m *sessionRelays) stopRun(sessionID string, run *relayRun, reason relayCancelReason) relayCancelReason {
	ended := run.stop(m.ctx, reason)
	delete(m.relays, sessionID)
	m.stopped[sessionID] = run
	return ended
}

func (m *sessionRelays) pruneStopped() {
	for sessionID, run := range m.stopped {
		if run.ended() && !m.mayMeetOwnRequest(run) {
			delete(m.stopped, sessionID)
		}
	}
}

// mayMeetOwnRequest says whether a pull request that a run of this listener could not take back can
// still wait on the session's consumer. The run that sent it notes until when (handOver), each later
// run of the session takes that over (start), and it goes with a restart that worked. It says nothing
// of another listener's request.
func (m *sessionRelays) mayMeetOwnRequest(run *relayRun) bool {
	return m.clk().Now().Before(run.requestLeft)
}

func (m *sessionRelays) takeOwnershipState() (changed, lost, owned bool, evidence *bindEvidence) {
	m.eventsMu.Lock()
	defer m.eventsMu.Unlock()
	changed, lost = m.ownershipChanged, m.ownershipLost
	m.ownershipChanged, m.ownershipLost = false, false
	return changed, lost, m.owned.Load(), m.ownedBind
}

func (m *sessionRelays) wantedInPass(sessionID string) (bool, relayCancelReason, uint64) {
	if !m.passOwned {
		return false, relayCancelTermEnded, 0
	}
	return m.wanted(sessionID)
}

func (m *sessionRelays) wanted(sessionID string) (bool, relayCancelReason, uint64) {
	if !m.owned.Load() {
		return false, relayCancelTermEnded, 0
	}
	if m.delivery.configuredNoGrant() {
		return false, relayCancelNotOurs, 0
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

func (m *sessionRelays) listConsumers() (map[string]*jetstream.ConsumerInfo, bool) {
	if m.delivery.configuredNoGrant() {
		return nil, false
	}
	ctx, cancel := clock.WithShownTimeout(m.clk(), m.ctx, sessionConsumerCallTimeout)
	defer cancel()
	listed, complete, err := m.delivery.consumers.ListSessionConsumers(ctx)
	for bus.Reconnected(ctx, err) {
		listed, complete, err = m.delivery.consumers.ListSessionConsumers(ctx)
	}
	switch {
	case err == nil:
		return listed, complete
	case consumerGrantRefused(err):
		if !m.listRefusedLogged {
			m.listRefusedLogged = true
			m.logger.Warn("the NATS user may not list session consumers; each relay reads its own consumer at the listener's start", slog.String("error", err.Error()))
		}
	default:
		m.logger.Warn("session relays could not list the session consumers; each relay reads its own", slog.String("error", err.Error()))
	}
	return nil, false
}

func (m *sessionRelays) start(sessionID string, entry session.SessionEntry, revision uint64, previous *relayRun, cause relayStartCause, replaced runReplacedCause) {
	before := m.stopped[sessionID]
	delete(m.stopped, sessionID)
	if previous != nil {
		before = previous
	}
	ctx, cancel := context.WithCancelCause(m.ctx)
	m.runStarts++
	run := &relayRun{sessionID: sessionID, entry: entry, entryRevision: revision, id: nuid.Next(), cancel: cancel, done: make(chan struct{}), resume: make(chan uint64, 1), replied: make(chan struct{}, 1), listed: m.listed[sessionID], listedAt: m.listedAt, listAsked: m.listAsked, gain: m.gain, startID: m.runStarts}
	m.framesMu.Lock()
	run.receiptBinding = m.receiptBinding
	m.framesMu.Unlock()
	record, joined := m.relayFor(sessionID, previous, run, cause)
	if joined {
		m.log.runReplaced(sessionID, record.id, run.id, replaced)
	}
	origin := bus.PullOrigin{SessionID: sessionID, RelayID: record.id, RunID: run.id}
	if record.gain != nil {
		origin.BindID = record.gain.bindID
	}
	ctx = bus.WithPullOrigin(ctx, origin)
	observeRunStart(ctx, sessionID, run.done)
	m.relays[sessionID] = run
	m.runs.Go(func() {
		defer close(run.done)
		if before != nil {
			<-before.done
			run.requestLeft = before.requestLeft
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
		lostFor := relayCancelUnknown
		if probeNext {
			outcome, lostFor = m.probeNATS(ctx, run, probeWoken)
		} else if goesOn, why := m.settleProbeBeforeRewind(ctx, run); !goesOn {
			outcome, lostFor = relayEnded, why
		} else {
			outcome = m.relayNATS(ctx, run)
		}
		if outcome != relayRewind {
			m.forgetWithheld(run)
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
		case relayMissing:
			m.forget(run, relayForgetPullEnd)
			if run.lost != nil {
				run.lost.Stop()
				run.lost = nil
			}
			if !run.waitRetry(ctx, m.clk(), run.missingWait) {
				return relayCancelUnknown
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
// or pauses (the session has had no consumer for relayMissingBound, and its next registration
// creates one, or the grant does not carry session consumers), relayMissing when the session has no
// consumer and the relay looks again (lookAgain), relayReconnected when a request of it lost its
// connection (relayRun.connLost), and relayRetry otherwise. Every one of them returns with the session's
// lock and the restart's turn released, so a restart whose request a disconnect cut off holds
// neither while the relay waits for the connection to come back (relay), and a registration of
// the session takes the lock at once.
//
// The restart that follows a pull of the run that itself ended (relayRun.lost), or a pull that an
// earlier run of the session could not take back (mayMeetOwnRequest), keeps the consumer
// only when the server reports no waiting pull request for it
// (bus.SessionConsumers.RestartAtFloorDroppingRequests), and otherwise creates it again at its
// floor: a pull lost with its connection can leave the server a request that the old connection's
// subscription reaches until the server reads that connection's close, which nothing on the
// client can take away, and a consumer kept with that request waiting would hand it the next
// message stored, which the session would then be sent only once the consumer's ack wait had
// passed.
//
// A restart that read the floor and then failed, its delete or its create, leaves the consumer's
// start pending (bus.SessionConsumers.RestartAtFloor): the retry creates a consumer it finds
// missing at that start rather than pausing, and so does a registration's create meanwhile, so no
// restart loses the session's position. A consumer missing with no start pending was never created,
// was removed after its inactive threshold, or was deleted by another listener's restart, which
// creates it again: the relay looks again (lookAgain) and pauses until the next registration only
// once the consumer has been missing for relayMissingBound.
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
// The first restart of a run the burst of gaining the receive term started has the session's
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
	listed := run.listed
	run.listed = nil
	if listed != nil && !run.listAsked.Before(run.requestLeft) {
		run.attemptedAt.Store(run.listedAt)
		unlock := m.delivery.locks.lock(sessionID)
		run.relock(m.clk().Now())
		callCtx, cancel := clock.WithShownTimeout(m.clk(), ctx, relayRestartCallBudget())
		defer cancel()
		locked := bus.WithLockHeld(callCtx)
		filter, _, read, err := m.storedFilter(locked, sessionID)
		if err != nil || read != rebuildStored {
			unlock()
			return m.storedFilterFailed(run, read, err)
		}
		start, kept, err := m.delivery.consumers.KeepListed(locked, sessionID, filter, listed)
		var publish func()
		if err == nil && kept {
			publish = m.restarted(run, run.listedAt, start, filter)
		}
		unlock()
		if err == nil && kept {
			publish()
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
	run.relock(m.clk().Now())
	if m.delivery.inFlight(sessionID) != nil {
		unlock()
		m.logger.Info("session relay paused: the session's consumer create is in flight; its landing starts the relay", slog.String("session_id", sessionID))
		return bus.SessionConsumerStart{}, nil, relayEnded
	}
	at := m.delivery.mark()
	run.attemptedAt.Store(at)
	callCtx, cancel := clock.WithShownTimeout(m.clk(), ctx, relayRestartCallBudget())
	defer cancel()
	locked := bus.WithLockHeld(callCtx)
	filter, revision, read, err := m.storedFilter(locked, sessionID)
	if err != nil || read != rebuildStored {
		unlock()
		return m.storedFilterFailed(run, read, err)
	}
	var start bus.SessionConsumerStart
	switch {
	case run.unfollowed:
		start, err = m.delivery.consumers.RestartAtFloorDroppingUnfollowed(locked, sessionID, filter)
	case run.lost != nil || !run.missingUntil.IsZero() || m.mayMeetOwnRequest(run):
		start, err = m.delivery.consumers.RestartAtFloorDroppingRequests(locked, sessionID, filter)
	default:
		start, err = m.delivery.consumers.RestartAtFloor(locked, sessionID, filter)
	}
	if err == nil {
		run.missingUntil = time.Time{}
	}
	if start.Created || err != nil && !consumerCallAnswered(err) {
		m.delivery.registrations.mark(sessionID)
	}
	var holds bool
	var settleLost error
	if err == nil || !consumerCallAnswered(err) {
		holds, settleLost = m.settleFilter(locked, sessionID, revision)
	}
	var publish func()
	if err == nil && settleLost == nil && !holds {
		publish = m.restarted(run, at, start, filter)
	}
	unlock()
	if err == nil && settleLost != nil {
		return bus.SessionConsumerStart{}, nil, m.connectionLost(run, "settle the session's filter", settleLost, true)
	}
	if err == nil && holds {
		return bus.SessionConsumerStart{}, nil, relayRetry
	}
	if err == nil {
		publish()
		if observeRelayAfterRestart(ctx, sessionID, observedBoundaryOf(start, false)) && ctx.Err() != nil {
			return bus.SessionConsumerStart{}, nil, relayEnded
		}
		var pull *bus.SessionPull
		if pull, err = m.delivery.consumers.Pull(ctx, sessionID, start.Name, bus.PullRequeued(start.Requeued)); err == nil {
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

func (m *sessionRelays) restarted(run *relayRun, at uint64, start bus.SessionConsumerStart, filter []string) (publish func()) {
	run.restartedAt.Store(at)
	run.consumerName, run.consumerCreated, run.filter, run.requestLeft, run.unfollowed = start.Name, start.CreatedAt, filter, time.Time{}, false
	m.consumerCounts().started(run.sessionID, start)
	return m.relayStarted(run, start)
}

func (m *sessionRelays) storedFilter(ctx context.Context, sessionID string) ([]string, uint64, rebuildRead, error) {
	topics, revision, read, err := m.delivery.readRebuildRow(ctx, m.registry, m.sessions, sessionID, filterAfterRestart, true)
	if err != nil {
		if !errors.Is(err, bus.ErrRequestLostWithConnection) {
			m.logger.Warn("session relay could not read the session's interests; retrying", slog.String("session_id", sessionID), slog.String("error", err.Error()))
		}
		return nil, 0, rebuildUnread, err
	}
	if read != rebuildStored {
		return nil, 0, read, nil
	}
	if m.delivery.afterStoredRowRead != nil {
		m.delivery.afterStoredRowRead()
	}
	filtered, err := m.delivery.storedRowFilter(ctx, m.registry, sessionID, topics)
	if err != nil {
		if !errors.Is(err, bus.ErrRequestLostWithConnection) {
			m.logger.Warn("session relay could not filter the session's stored interests; retrying", slog.String("session_id", sessionID), slog.String("error", err.Error()))
		}
		return nil, 0, rebuildUnread, err
	}
	return filtered, revision, rebuildStored, nil
}

func (m *sessionRelays) storedFilterFailed(run *relayRun, read rebuildRead, err error) (bus.SessionConsumerStart, *bus.SessionPull, relayOutcome) {
	switch {
	case errors.Is(err, bus.ErrRequestLostWithConnection):
		return bus.SessionConsumerStart{}, nil, m.connectionLost(run, "read the session's interests", err, true)
	case read == rebuildSessionGone:
		return bus.SessionConsumerStart{}, nil, relayEnded
	}
	return bus.SessionConsumerStart{}, nil, relayRetry
}

func (m *sessionRelays) probedFilter(ctx context.Context, sessionID string) ([]string, error) {
	topics, _, err := storedTopics(ctx, m.registry, sessionID)
	if err == nil {
		topics, err = m.delivery.storedRowFilter(ctx, m.registry, sessionID, topics)
	}
	if err != nil && !errors.Is(err, bus.ErrRequestLostWithConnection) {
		m.logger.Warn("session relay stays paused: its probe could not read the session's interests", slog.String("session_id", sessionID), slog.String("error", err.Error()))
	}
	return topics, err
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
// the restart put it. The fence's judgement of a missing row and each corrective pass read the row
// with one reader (leaderRow).
//
// The caller holds the session's lock, as it does for the restart's own call, so the corrections
// are ordered with every other consumer call this listener makes for the session, and each one
// is the step every writer of the stored row's filter takes (storedFilterStep): a consumer gone
// by the time a correction is sent is left to the session's next registration, as the restart
// itself leaves it. A restart whose answer did not come back is settled here too, since it may
// have created the consumer on the filter it carried (restart, consumerCallAnswered).
//
// holds says the restart must start no pull: the settle found the row missing, and held over it
// (errFilterHeld) or could not judge it (errFilterMissingUnjudged). lost is the
// first error of a request of the fence whose connection was lost (bus.ErrRequestLostWithConnection),
// a correction's or the fence's own read of the bucket after a write, and nil for every other end:
// on it the restart returns relayReconnected, and the relay restarts once the connection is back,
// holding no turn and no lock while it waits, which settles the filter again.
func (m *sessionRelays) settleFilter(ctx context.Context, sessionID string, wrote uint64) (holds bool, lost error) {
	leaders := m.delivery.leaderRow(m.registry, m.sessions, sessionID, filterAfterRestart)
	restart := true
	end := m.delivery.fenceFilterWrite(ctx, m.registry, sessionID, filterAfterRestart, leaders, func() (uint64, filterWriteOutcome) {
		if restart {
			restart = false
			return wrote, filterWriteLanded
		}
		revision, outcome, err := m.delivery.storedFilterStep(ctx, m.registry, sessionID, filterAfterRestart, leaders)
		lost = cmp.Or(lost, lostConnection(err))
		return revision, outcome
	})
	return errors.Is(end, errFilterHeld) || errors.Is(end, errFilterMissingUnjudged), cmp.Or(lost, lostConnection(end))
}

func (m *sessionRelays) restartFailed(ctx context.Context, run *relayRun, err error) (bus.SessionConsumerStart, *bus.SessionPull, relayOutcome) {
	sessionID := run.sessionID
	switch {
	case ctx.Err() != nil:
		return bus.SessionConsumerStart{}, nil, relayEnded
	case errors.Is(err, bus.ErrSessionConsumerNotFound) || errors.Is(err, bus.ErrNoSessionConsumerName):
		if errors.Is(err, bus.ErrSessionConsumerNotFound) && m.lookAgain(ctx, run) {
			return bus.SessionConsumerStart{}, nil, relayMissing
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

func (m *sessionRelays) lookAgain(ctx context.Context, run *relayRun) bool {
	now := m.clk().Now()
	newLoss := m.consumerCounts().foundNone(ctx, run.sessionID)
	if ctx.Err() != nil {
		return false
	}
	m.delivery.registrations.mark(run.sessionID)
	if newLoss || run.missingUntil.IsZero() {
		run.missingUntil, run.missingWait = now.Add(relayMissingBound), relayRetryFirst
		m.logger.Info("session relay found no consumer for the session; it looks again before it pauses",
			slog.String("session_id", run.sessionID), slog.String("bound", relayMissingBound.String()))
	} else {
		run.missingWait *= 2
	}
	left := run.missingUntil.Sub(now)
	run.missingWait = min(run.missingWait, left)
	return left > 0
}

const (
	consumerRestartRedeliver = "redeliver"
	// consumerRestartLost: a session whose relay found no consumer had it made again by its next
	// registration (sessionConsumerCounts.registered).
	consumerRestartLost   = "lost"
	consumerRestartRepair = "repair"
)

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

	mu      sync.Mutex
	lacking map[string]struct{}
}

func newSessionConsumerCounts(met *metrics.Registry) *sessionConsumerCounts {
	return &sessionConsumerCounts{
		without: met.NewFixedGauge(sessionsWithoutConsumerMetric,
			"Sessions whose relay on this listener found no consumer and that have not had one since: no registration, repair or relay start has given them one, and their relay has not left this listener"),
		missing: met.NewFixedCounter(consumerMissingMetric,
			"Restarts of a session's relay on this listener that found no consumer for the session, one for each time it went missing"),
		restarts: met.NewFixedCounter(consumerRestartsMetric,
			"Recreations of a session's consumer, which are not relay starts, by reason: redeliver (a relay's restart with messages awaiting an acknowledgement), lost (a registration made again the consumer its relay found missing), repair (the repair after a registration or a delete made the consumer the entry promised), other",
			metrics.Label{Name: "reason", Values: []string{consumerRestartRedeliver, consumerRestartLost, consumerRestartRepair}}),
		lacking: map[string]struct{}{},
	}
}

func (c *sessionConsumerCounts) foundNone(ctx context.Context, sessionID string) bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if ctx.Err() != nil {
		return false
	}
	if _, lacked := c.lacking[sessionID]; lacked {
		return false
	}
	c.missing.Inc()
	c.lacking[sessionID] = struct{}{}
	c.without.Set(float64(len(c.lacking)))
	return true
}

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

func (c *sessionConsumerCounts) registered(sessionID string, created bool) {
	if c.clear(sessionID) && created {
		c.restarts.Inc(consumerRestartLost)
	}
}

func (c *sessionConsumerCounts) repaired(sessionID string) {
	if c == nil {
		return
	}
	c.clear(sessionID)
	c.restarts.Inc(consumerRestartRepair)
}

func (c *sessionConsumerCounts) started(sessionID string, start bus.SessionConsumerStart) {
	if c == nil {
		return
	}
	c.clear(sessionID)
	switch {
	case start.Created && start.Redeliver:
		c.restarts.Inc(consumerRestartRedeliver)
	case start.Created:
		c.restarts.Inc(metrics.Other)
	}
}

func (c *sessionConsumerCounts) left(sessionID string) { c.clear(sessionID) }

func (m *sessionRelays) consumerCounts() *sessionConsumerCounts {
	if m.delivery == nil {
		return nil
	}
	return m.delivery.consumerCounts
}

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
	eventline.APIError("sessionRelays.probeIncarnationMatches", "STREAM.MSG.GET", err)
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
	if selectedControl == "first" {
		return m.settleProbeBeforeRewindControlFirst(ctx, run)
	}
	if selectedControl == "forgotten" {
		return m.settleProbeBeforeRewindControlForgotten(ctx, run)
	}
	if selectedControl == "locked" {
		return m.settleProbeBeforeRewindControlLocked(ctx, run)
	}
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
	waits := frame.write != nil && frame.recordedFirst
	if frame.probeReceipt {
		sent := false
		m.settleMatchingProbe(ctx, run, frame, func(ctx context.Context) {
			nakUntil = m.sendOwedReceipt(ctx, frame)
			sent = nakUntil.IsZero()
			if sent && !waits {
				m.acknowledgeAnswered(frame)
			}
		})
		if !sent || !waits {
			return m.waitProbeRetry(ctx, nakUntil), relayCancelUnknown
		}
	}
	if waits {
		m.keepAnswer(frame)
		select {
		case <-frame.write.ended:
		case <-ctx.Done():
			return false, relayCancelUnknown
		}
	}
	m.settleMatchingProbe(ctx, run, frame, func(context.Context) { m.acknowledgeAnswered(frame) })
	return m.waitProbeRetry(ctx, nakUntil), relayCancelUnknown
}

func (m *sessionRelays) settleMatchingProbe(ctx context.Context, run *relayRun, frame *relayFrame, settle func(context.Context)) {
	unlock := m.delivery.locks.lock(run.sessionID)
	defer unlock()
	callCtx, cancel := clock.WithShownTimeout(m.clk(), ctx, relayRestartCallBudget())
	defer cancel()
	locked := bus.WithLockHeld(callCtx)
	if _, _, incarnation := m.probeIncarnationMatches(locked, run, frame); incarnation == probeMatches {
		settle(locked)
	}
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
// filter that cannot be read, a missing interest row among them (probedFilter), send nothing and
// pause again: the backoff, or the next registration, probes again.
// Where its own check finds the session no longer this listener's (wanted), it ends the run with
// relayEnded and answers the cause that decided the run's end beside it (relayRun.decideEnd),
// relayCancelUnknown otherwise.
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
		run.unfollowed = true
		return rewind(filterChanged)
	}
	filter, err := m.probedFilter(locked, run.sessionID)
	if err != nil {
		return relayPaused, relayCancelUnknown
	}
	run.unfollowed = !slices.ContainsFunc(bus.SessionConsumerFilters(bus.SessionOwnSubjects(run.sessionID), filter), matches)
	if run.unfollowed || !slices.Equal(filter, run.filter) {
		return rewind(filterChanged)
	}
	msg := bus.SessionMessage{Subject: stored.Subject, Header: stored.Header, Data: stored.Data,
		StreamSeq: stored.Sequence, ConsumerSeq: frame.delivery.Number, StoredAt: stored.Time, Delivered: frame.delivered, SessionAcker: frame.acker}
	checked, refusal := copyrules.ReadStoredFrame(msg.Subject, msg.Data)
	verdict, taken := frameDrops(refusal), roleFrameResult{}
	if refusal != "" {
		refuseStoredFrame(m.cfg, msg.Subject, msg.Data, refusal)
	}
	if refusal == "" {
		verdict, taken = m.judgeCheckedFrame(callCtx, run.sessionID, frame.streamID, msg, checked, framePasses(), func() bool {
			return m.reserveProbeTakeover(run, frame)
		})
	}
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
	verdict = lastFrameStep(verdict, msg.Data, m.repositories == nil, run.sessionID, m.logger)
	if verdict.action != framePass {
		return rewind(relayRewindEdgeWithheld)
	}
	msg, found, err := m.resolveCICopy(callCtx, run, frame.streamID, msg)
	if err != nil {
		m.logger.Warn("session relay could not resolve a CI copy reference; it pauses and sends the frame again",
			slog.String("session_id", run.sessionID), slog.String("subject", msg.Subject),
			slog.Uint64("stream_seq", msg.StreamSeq), slog.String("error", err.Error()))
		return relayPaused, relayCancelUnknown
	}
	if !found {
		return rewind(relayRewindMismatch)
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
	if frame.gapKey != nil && !m.expiryFrameCarries(run.sessionID, *frame.gapKey) {
		frame.gapKey = nil
		frame.gap, frame.gapReason = gapWithoutNotice(frame.gapMark)
	}
	notice := owed != "" && owed != frame.gapMark
	if owed != "" {
		if !frame.gap {
			frame.gap, frame.gapReason = true, bus.RelayGapRepositoryWithheld
		}
		frame.gapMark = owed
	}
	frame.judgedBy = verdict.judgedBy
	frame.sentAt, frame.sentMark, frame.again = m.clk().Now(), m.delivery.mark(), true
	frame.sending++
	run.pausedOn = frame.sentMark
	deadline := frame.sentAt.Add(m.receiptWait)
	m.framesMu.Unlock()
	m.endGiveBacks(run.sessionID, verdict)
	msg.Data = verdict.data(msg.Data)
	if err := m.sendFrame(callCtx, run, msg, frame); err != nil {
		return rewind(relayRewindSendFailed)
	}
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

type readyFrame struct {
	msg     bus.SessionMessage
	role    string
	verdict frameVerdict
	mail    shownMail
}

func (m *sessionRelays) relayNATS(ctx context.Context, run *relayRun) relayOutcome {
	if selectedControl == "early" {
		return m.relayNATSControlEarly(ctx, run)
	}
	if selectedControl == "late" {
		return m.relayNATSControlLate(ctx, run)
	}
	if selectedControl == "ungrouped" {
		return m.relayNATSControlUngrouped(ctx, run)
	}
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
	run.pull = pull
	m.expiryPulls(run, pull)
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
	streamID, gapReason, owed, carried := start.StreamID, bus.RelayGapRetention, "", ""
	earlier := map[uint64]uint64{}
	if start.Requeued > 0 {
		if came, err := pull.AwaitRequeued(ctx, start); err == nil && came == 0 && run.requeueRepeats < relayRequeueRepeats {
			run.requeueRepeats++
			m.logger.Info("session relay restarts again: none of the unconfirmed messages its restart had the server put back came",
				slog.String("session_id", sessionID), slog.Int("unconfirmed", start.Requeued), slog.Int("repeat", run.requeueRepeats))
			return relayRewind
		}
	}
	run.requeueRepeats = 0
	gap := start.Gap && m.frontGap(sessionID, streamID, start.AckFloor, start.FirstSeq, nil)
	var gone *session.ExpiryKey
	if gap {
		gone = &session.ExpiryKey{StreamID: session.FrontKeyStream(streamID), Sequence: start.FirstSeq - 1}
	}
	var notice *expiryNotice
	if gap {
		entry, _ := m.sessions.Get(sessionID)
		notice = &expiryNotice{key: *gone, confirms: entry.ConfirmsGap, front: true}
	}
	judged := m.judgeExpiryStart(ctx, sessionID, start, gone)
	m.pruneRefusals(run, start)
	m.pruneProofs(run, start)
	take := func(msg bus.SessionMessage) (frame readyFrame, shows bool) {
		again := start.HandedOutBefore(msg)
		if start.Requeued > 0 && msg.StreamSeq <= start.PriorDelivered {
			if before, seen := earlier[msg.StreamSeq]; !seen || msg.Delivered <= before {
				earlier[msg.StreamSeq] = msg.Delivered - 1
			}
			msg.Delivered -= earlier[msg.StreamSeq]
		}
		checked, refusal := copyrules.ReadStoredFrame(msg.Subject, msg.Data)
		mail := m.takeExpiry(run, streamID, msg, checked, refusal, again)
		if refusal != "" {
			m.refuse(run, streamID, msg, "", refusal, m.acknowledgeWithheld(sessionID, streamID, msg, refusal))
			return readyFrame{}, false
		}
		if m.answersRepeat(run, streamID, msg) {
			return readyFrame{}, false
		}
		verdict, taken := m.judgeCheckedFrame(ctx, sessionID, streamID, msg, checked, m.laneVerdict(ctx, sessionID, msg), nil)
		if taken.handled {
			if taken.ended {
				m.endRefusal(sessionID, streamID, msg.StreamSeq, relayRefusalEndKeptLane)
			}
			return readyFrame{}, false
		}
		verdict = lastFrameStep(verdict, msg.Data, m.repositories == nil, sessionID, m.logger)
		switch verdict.action {
		case frameHold:
			return readyFrame{}, false
		case frameGiveBack:
			if err := msg.NakWithDelay(relayNakDelayFor(m.nakDelay, msg.Delivered)); err != nil {
				m.logger.Warn("listener could not give back a frame of a private project it cannot place yet, or a lane frame it could not read again; the consumer delivers it again once its ack wait has passed",
					slog.String("session_id", sessionID), slog.String("subject", msg.Subject), slog.String("error", err.Error()))
			}
			return readyFrame{}, false
		case frameAnswerUnknown:
			mark, err := m.noteRepositoryGap(ctx, sessionID)
			if err != nil {
				m.giveBackWithheld(sessionID, msg, err)
				return readyFrame{}, false
			}
			gap, gapReason, owed = true, bus.JoinRelayGap(gap, gapReason, bus.RelayGapRepositoryWithheld), mark
			m.refuse(run, streamID, msg, checked.Role(), verdict.reason, m.acknowledgeWithheld(sessionID, streamID, msg, verdict.reason))
			return readyFrame{}, false
		case frameDrop:
			m.endGiveBacks(sessionID, verdict)
			role := checked.Role()
			if verdict.reason == withheldAnotherSessionForm || verdict.reason == withheldSessionList {
				role = ""
			}
			m.refuse(run, streamID, msg, role, verdict.reason, m.acknowledgeWithheld(sessionID, streamID, msg, verdict.reason))
			return readyFrame{}, false
		}
		msg, found, err := m.resolveCICopy(ctx, run, streamID, msg)
		if err != nil {
			named, nakErr := m.giveBackUnresolvedCopy(run, msg, err)
			if named {
				m.logger.Warn("listener could not resolve a CI copy reference; the consumer will retry it",
					slog.String("session_id", sessionID), slog.String("subject", msg.Subject),
					slog.Uint64("stream_seq", msg.StreamSeq), slog.Any("error", errors.Join(err, nakErr)))
			}
			return readyFrame{}, false
		}
		if !found {
			if m.acknowledgeWithheld(sessionID, streamID, msg, "ci_copy_absent") {
				m.takenElsewhere(sessionID, streamID, msg.StreamSeq)
			}
			return readyFrame{}, false
		}
		return readyFrame{msg: msg, role: checked.Role(), verdict: verdict, mail: mail}, true
	}
	show := func(frame readyFrame) (outcome relayOutcome, ended bool) {
		if owed == "" {
			if mark := m.owedRepositoryGap(sessionID); mark != "" && mark != carried {
				owed = mark
				gap, gapReason = true, bus.JoinRelayGap(gap, gapReason, bus.RelayGapRepositoryWithheld)
			}
		}
		m.endGiveBacks(sessionID, frame.verdict)
		frame.msg.Data = frame.verdict.data(frame.msg.Data)
		if notice != nil && !m.frontGap(sessionID, streamID, start.AckFloor, start.FirstSeq, nil) {
			gap, gapReason = gapWithoutNotice(owed)
			notice = nil
		}
		if notice == nil {
			select {
			case ready := <-judged:
				if m.expiryFrameCarries(sessionID, ready.key) {
					notice = ready
					gap, gapReason = true, bus.JoinRelayGap(gap, gapReason, bus.RelayGapRetention)
				}
			default:
			}
		}
		if notice != nil && notice.front {
			m.frontFramed(run, notice.key)
		}
		source := frameSource{role: frame.role, streamID: streamID, judgedBy: frame.verdict.judgedBy}
		if err := m.publishFrame(ctx, run, frame.msg, source, gap, gapReason, owed, notice); err != nil {
			if ctx.Err() != nil {
				return relayEnded, true
			}
			m.logger.Warn("session relay could not publish a frame; restarting at the ack floor", slog.String("session_id", sessionID), slog.String("error", err.Error()))
			return relayRetry, true
		}
		run.sentFrame = true
		if notice != nil {
			if told := *notice; !told.confirms {
				m.runs.Go(func() { m.expiryTold(context.WithoutCancel(ctx), sessionID, told.key) })
			}
			notice = nil
		}
		if owed != "" {
			m.repositoryGapSent(ctx, sessionID, owed)
			carried = owed
		}
		gap, gapReason, owed = false, bus.RelayGapRetention, ""
		return relayEnded, false
	}
	for {
		next := ctx
		cancelNext := context.CancelFunc(func() {})
		if deadline, sent, waiting := m.receiptDeadline(run); waiting {
			c := m.clk()
			if !c.Now().Before(deadline) {
				m.readReplies(ctx)
				if deadline, sent, waiting = m.receiptDeadline(run); waiting && !c.Now().Before(deadline) && m.rememberProbe(run, sent) {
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
		first, shows := take(msg)
		if !shows {
			continue
		}
		frames := []readyFrame{first}
		for first.mail.due && m.moreHandedOut(ctx, run, pull, start, len(frames)) {
			msg, err := pull.Next(ctx)
			if err != nil {
				break
			}
			if frame, shows := take(msg); shows {
				frames = append(frames, frame)
			}
		}
		if err := m.oweShown(ctx, run, streamID, frames); err != nil {
			if ctx.Err() != nil {
				return relayEnded
			}
			m.logger.Warn("session relay could not record as owed to the session the messages that it is about to show again; restarting at the ack floor",
				slog.String("session_id", sessionID), slog.Uint64("stream_seq", first.msg.StreamSeq), slog.Int("messages", len(frames)), slog.String("error", err.Error()))
			return relayRetry
		}
		for _, frame := range frames {
			if outcome, ended := show(frame); ended {
				return outcome
			}
		}
	}
}

func (m *sessionRelays) moreHandedOut(ctx context.Context, run *relayRun, pull *bus.SessionPull, start bus.SessionConsumerStart, taken int) bool {
	m.framesMu.Lock()
	full := len(run.outstanding)+taken >= m.delivery.consumers.MaxAckPending()
	m.framesMu.Unlock()
	if full {
		return pull.HoldsHandedOut(start)
	}
	return pull.AwaitHandedOut(ctx, start)
}

func (m *sessionRelays) handOver(run *relayRun, pull *bus.SessionPull, reason relayCancelReason) {
	if m.handOverBegins != nil {
		m.handOverBegins(run.sessionID, reason)
	}
	_ = pull.Detach(m.handOverCtx)
	m.readReplies(m.handOverCtx)
	returned, err := m.release(run)
	fromPull, pullErr := pull.Release(m.handOverCtx)
	returned += fromPull
	if pull.MayLeaveRequest() {
		run.requestLeft = m.clk().Now().Add(m.delivery.consumers.PullExpires())
	}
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

func (m *sessionRelays) judgeCheckedFrame(ctx context.Context, sessionID, streamID string, msg bus.SessionMessage, checked copyrules.StoredFrame, lane frameVerdict, reserve func() bool) (frameVerdict, roleFrameResult) {
	if refusal := checked.Refusal(); refusal != "" {
		return frameDrops(refusal), roleFrameResult{}
	}
	if strings.HasPrefix(msg.Subject, native.SessionListPrefix) {
		return frameDrops(withheldSessionList), roleFrameResult{}
	}
	formOf, underForm := formSession(msg.Subject)
	if underForm && formOf != sessionID {
		return frameDrops(withheldAnotherSessionForm), roleFrameResult{}
	}
	if lane.action != framePass {
		return lane, roleFrameResult{}
	}
	afterTakeover := m.private != nil && (underForm || strings.HasPrefix(msg.Subject, contracts.AgentTopicPrefix))
	verdict := framePasses()
	if !afterTakeover {
		if verdict = m.edgeCheckedWithholds(sessionID, msg, checked); verdict.action != framePass {
			return verdict, roleFrameResult{}
		}
	}
	if taken := m.takeOverCheckedFrame(ctx, sessionID, streamID, msg, checked, reserve); taken.handled {
		return verdict, taken
	}
	if afterTakeover {
		verdict = m.edgeCheckedWithholds(sessionID, msg, checked)
	}
	return verdict, roleFrameResult{}
}

func (m *sessionRelays) edgeCheckedWithholds(sessionID string, msg bus.SessionMessage, checked copyrules.StoredFrame) frameVerdict {
	if refusal := checked.Refusal(); refusal != "" {
		return frameDrops(refusal)
	}
	if m.repositories == nil {
		return m.privateCheckedWithholds(sessionID, bus.KeepOf(msg.Subject, msg.Header).Origin, checked)
	}
	projects, verdict := m.edgeProjects(sessionID)
	if verdict.action != framePass {
		return verdict
	}
	scope := checkedCopyScope(sessionID, bus.KeepOf(msg.Subject, msg.Header).Origin, checked)
	verdict = edgeFrameVerdict(m.repositories, projects, scope)
	if verdict.action == framePass && scope.text.Event != nil {
		verdict.judgedBy = oauthwire.JoinProjects(projects)
	}
	return verdict
}

func (m *sessionRelays) edgeProjects(sessionID string) ([]string, frameVerdict) {
	projects, admitted := m.delivery.admissions.of(sessionID)
	if !admitted {
		return nil, frameHolds()
	}
	if m.sessions != nil {
		if entry, err := m.sessions.Get(sessionID); err != nil || len(projects) == 0 || !sameProjects(projects, entryScope(entry).mail().receives) {
			return nil, frameGivesBack()
		}
	}
	return projects, framePasses()
}

func (m *sessionRelays) acknowledgeWithheld(sessionID, streamID string, msg bus.SessionMessage, reason string) bool {
	who := "edge listener"
	if m.repositories == nil {
		who = "listener"
	}
	switch {
	case laneRefusal(reason):
		m.cfg.laneRefused.Inc([2]string{"reason", reason}, [2]string{"path", laneRefusedRelay})
	case m.repositories != nil:
		m.repositories.withheld.Inc([2]string{"reason", reason})
	default:
		m.privateWithheld.Inc([2]string{"reason", reason})
	}
	if !m.settleWithheld(sessionID, streamID, msg) {
		return false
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

// frameSource says where a frame's message came from: the role it was sent to, the stream that holds it, and the projects
// that its reader was judged by.
type frameSource struct {
	role     string
	streamID string
	judgedBy string
}

func (m *sessionRelays) publishFrame(ctx context.Context, run *relayRun, msg bus.SessionMessage, source frameSource, gap bool, gapReason bus.RelayGapReason, owed string, notice *expiryNotice) error {
	attempt, publication := bus.DirectSendOnFrame(run.sessionID, source.streamID, msg)
	proofReply := m.proofForFrame(ctx, run, relayReceiptPublication{attempt: attempt, publication: publication})
	replySession := run.sessionID
	if proofReply != "" {
		replySession += "." + replyLastToken(proofReply)
	}
	reply := bus.SessionReplySubject(m.inbox, replySession)
	token := reply[len(m.inbox)+len(run.sessionID)+2:]
	frame := &relayFrame{run: run, acker: msg.SessionAcker, sentAt: m.clk().Now(), sentMark: m.delivery.mark(), delivered: msg.Delivered, sending: 1, gapMark: owed,
		reply: reply, subject: msg.Subject, streamID: source.streamID, streamSeq: msg.StreamSeq, role: source.role, judgedBy: source.judgedBy, storedAt: msg.StoredAt, gap: gap, gapReason: gapReason}
	if notice != nil && notice.confirms {
		frame.gapKey = &notice.key
	}
	if receipt := bus.KeepOf(msg.Subject, msg.Header).Receipt; receipt.ID != "" {
		if item, err := roleframe.DecodeEnvelope(msg.Data); err == nil {
			frame.item, frame.receipt = item, receipt
		}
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
	frame.pull = run.pull
	if frame.pull != nil {
		frame.pull.FrameSent()
	}
	m.frames[token] = frame
	if frame.relay = run.relay; frame.relay != nil {
		progress := frame.relay.expiry.progress
		frame.delivery, frame.mail = progress.Delivery(msg.ConsumerSeq), progress.Unsettled(msg.StreamSeq)
		frame.handedOut = progress.HandedOutBefore(msg.StreamSeq, msg.StoredAt)
	}
	m.frameRecordedLocked(frame, msg)
	m.framesMu.Unlock()
	if err := m.sendFrame(ctx, run, msg, frame); err != nil {
		m.framePublishFailed(frame)
		return err
	}
	m.gaps.frameSent(run.sessionID, gap && (notice == nil || notice.front))
	m.framePublished(frame)
	return nil
}

func (m *sessionRelays) sendFrame(ctx context.Context, run *relayRun, msg bus.SessionMessage, frame *relayFrame) error {
	stored := msg
	shown, scope := bus.RelayFrameSubjects(msg.Subject, bus.KeepOf(msg.Subject, msg.Header).Origin)
	msg.Subject = shown
	header := bus.RelayFrameHeader(shown, msg.StreamSeq, frame.streamID, msg.Delivered, msg.StoredAt, frame.gap, frame.gapReason)
	bus.MarkRelayScope(header, scope)
	if frame.gapKey != nil {
		header.Set(bus.RelayHeaderGapStreamID, frame.gapKey.StreamID)
		header.Set(bus.RelayHeaderGapStreamSeq, strconv.FormatUint(frame.gapKey.Sequence, 10))
	}
	if frame.proofReply != "" {
		header.Set(relayHeaderFirstHandling, frame.proofEpoch)
		header.Set(relayHeaderFirstHandlingReply, frame.proofReply)
	}
	if frame.sending > 1 {
		header.Set(relayHeaderSending, strconv.FormatUint(frame.sending, 10))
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
	if frame.gapKey != nil {
		header.Del(bus.RelayHeaderGapStreamID)
		header.Del(bus.RelayHeaderGapStreamSeq)
		header.Del(bus.RelayHeaderGap)
		header.Del(bus.RelayHeaderGapReason)
		if gap, reason := gapWithoutNotice(frame.gapMark); gap {
			bus.MarkRelayGap(header, reason)
		}
		if err := m.delivery.consumers.Publish(ctx, out); !errors.As(err, &tooLarge) {
			return err
		}
	}
	if frame.proofReply != "" {
		header.Del(relayHeaderFirstHandling)
		header.Del(relayHeaderFirstHandlingReply)
		if err := m.delivery.consumers.Publish(ctx, out); !errors.As(err, &tooLarge) {
			return err
		}
	}
	if scope != "" && !scopeDecides(stored, scope) {
		header.Del(bus.RelayHeaderScopeSubject)
		if err := m.delivery.consumers.Publish(ctx, out); !errors.As(err, &tooLarge) {
			return err
		}
	}
	out.Reply = m.noticeReply(run, frame.reply)
	if err := m.publishTooLargeNotice(ctx, run.sessionID, out, msg, frame.streamID, frame.judgedBy, tooLarge); err != nil {
		return err
	}
	m.refuse(run, frame.streamID, msg, "", refusalTooLarge, false)
	return nil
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

func (f *relayFrame) noticeToken() string {
	if f.noticeReply == "" {
		return ""
	}
	return replyLastToken(f.noticeReply)
}

func (m *sessionRelays) readReplies(ctx context.Context) {
	readCtx, cancel := context.WithTimeout(ctx, m.replyReadWait)
	defer cancel()
	_ = m.delivery.consumers.ReadDelivered(readCtx)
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
// that starts through restart counts from its first delivery, so where every hand-over nak reaches the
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

func (r *relayRun) relock(at time.Time) {
	r.lockedAt, r.sentFrame, r.unresolvedNamed = at, false, false
}

func (r *relayRun) namesUnresolvedCopy(delivered uint64, giveBackFailed bool) bool {
	first := !r.unresolvedNamed
	r.unresolvedNamed = true
	return first || delivered <= 1 || giveBackFailed
}

func (m *sessionRelays) giveBackUnresolvedCopy(run *relayRun, msg bus.SessionMessage, err error) (named bool, nakErr error) {
	delay, repeat := relayNakDelayFor(m.nakDelay, msg.Delivered), false
	if errors.Is(err, nats.ErrStreamNotFound) {
		m.missingCopiesMu.Lock()
		repeat = m.missingCopies.Due(m.clk().Now(), delay)
		m.missingCopiesMu.Unlock()
	}
	nakErr = msg.NakWithDelay(delay)
	return run.namesUnresolvedCopy(msg.Delivered, nakErr != nil) || repeat, nakErr
}

func (m *sessionRelays) onReply(msg *nats.Msg) {
	if selectedControl == "copy-answered" {
		m.onReplyControlCopyAnswered(msg)
		return
	}
	if selectedControl == "done" {
		m.onReplyControlDone(msg)
		return
	}
	if selectedControl == "host-first" {
		m.onReplyControlHostFirst(msg)
		return
	}
	if selectedControl == "outcomes-host" {
		m.onReplyControlOutcomesHost(msg)
		return
	}
	if selectedControl == "outcomes-ignored" {
		m.onReplyControlOutcomesIgnored(msg)
		return
	}
	if selectedControl == "outcomes-since" {
		m.onReplyControlOutcomesSince(msg)
		return
	}
	if selectedControl == "sending" {
		m.onReplyControlSending(msg)
		return
	}
	if m.beforeReply != nil {
		m.beforeReply()
	}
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
			if !m.repliesClosed {
				if proof := m.settleProofLocked(sessionID, proofToken); proof != nil {
					m.recordFirstHandlingLocked(proof.key.attempt, proof.key.publication, key, proofToken)
				}
			}
			m.framesMu.Unlock()
		}
		return
	}
	reply := string(bytes.TrimSpace(msg.Data))
	countedWithheld, reason := relayAnswerOf(msg)
	noticeNotCanonical := countedWithheld && reason == withheldNoticeNotCanonical
	withheld := (reply == bus.RelayReplyNak || reply == bus.RelayReplyDone) &&
		(countedWithheld || msg.Header.Get(relayHeaderWithheld) == "true")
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
	if m.repliesClosed {
		m.framesMu.Unlock()
		return
	}
	awaited, notice := token, false
	if frameToken, ok := m.noticeFrames[token]; ok {
		awaited, notice = frameToken, true
	}
	frame := m.frames[awaited]
	live := frame != nil
	var receipt relayReceipt
	if live {
		receipt = frame.receiptOf(notice)
	} else {
		if !withheld && !isClass && !isSummary {
			if proofToken, ok := relayTransportProofToken(token); ok {
				m.settleProofLocked(sessionID, proofToken)
			}
		}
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
	if receipt.notice && (countedWithheld || reply != bus.RelayReplyNak) {
		countedWithheld, reason = true, refusalTooLarge
	}
	if withheld && (receipt.heard || receipt.withheld || namesEarlierSending(msg, receipt.sending)) {
		if countedWithheld {
			m.refusalCountedLocked(receipt, reason)
		}
		m.framesMu.Unlock()
		return
	}
	if receipt.withheld {
		m.replyCountedLocked(receipt, reply, countedWithheld, reason)
		m.hostAfterWithheldLocked(token, receipt, reply)
		m.framesMu.Unlock()
		return
	}
	if !withheld && !live {
		receipt.heard = true
		m.forgotten[token] = receipt
	}
	var completed session.ExpiryKey
	switch {
	case live:
		completed = session.ExpiryKey{StreamID: frame.streamID, Sequence: frame.streamSeq}
	case receipt.identity != nil:
		completed = session.ExpiryKey{StreamID: receipt.identity.key.streamID, Sequence: receipt.identity.key.seq}
	}
	var word *session.ExpiryDelivery
	if withheld {
		word = &receipt.delivery
	}
	var write *answerWrite
	recordedFirst, takenSince := false, reply == bus.RelayReplyDone && !m.expiryAnsweredLocked(receipt.relay, completed, word)
	if countedWithheld && takenSince {
		m.refusalCountedLocked(receipt, reason)
	} else {
		m.replyCountedLocked(receipt, reply, countedWithheld, reason)
	}
	if reply == bus.RelayReplyDone && !takenSince {
		if m.expiryAnswerCounts(sessionID, completed) || m.markedElsewhere(receipt) {
			recordedFirst = live && m.reserveAnswerLocked(frame) != nil
			write = m.writeAnswerLocked(sessionID, completed, word)
		}
		if withheld {
			m.keepWithheldLocked(token, receipt)
		}
	}
	if !live {
		m.framesMu.Unlock()
		return
	}
	frame.withheld, frame.takenSince, frame.write, frame.recordedFirst = word, takenSince, write, recordedFirst
	if frame.pull != nil && !frame.answered {
		frame.pull.FrameAnswered(withheld)
	}
	if !withheld && frame.proofReply != "" {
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
	case bus.RelayReplyNak:
		notedAt = m.clk().Now()
		evicted = m.evictedLineLocked(m.noteRefusalLocked(frame, notedAt, noticeNotCanonical))
	case bus.RelayReplyDone:
		if takenKey, takenRefused, takenLine = m.takeRefusalLocked(frame); takenLine && takenRefused.naks > 0 {
			takenAt = m.clk().Now()
			m.lines.Add()
		} else {
			takenLine = false
		}
		owesReceipt = !notice && !withheld && frame.receipt.ID != ""
		if (owesReceipt || write != nil) && !frame.probed {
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
		switch {
		case owesReceipt:
			go func() {
				defer m.lines.Done()
				m.settleOwedReceipt(context.Background(), frame)
			}()
		case write != nil:
			go func() {
				defer m.lines.Done()
				m.acknowledgeAnswered(frame)
			}()
		default:
			m.acknowledgeAnswered(frame)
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

func (m *sessionRelays) recordFirstHandlingLocked(attempt bus.DirectSendAttempt, publication bus.DirectSendPublication, requestKey, token string) {
	at := time.Now()
	m.lines.Add()
	go func() {
		defer m.lines.Done()
		ctx, cancel := clock.WithShownTimeout(m.cfg.clk(), context.Background(), directSendProofWriteBudget)
		defer cancel()
		if err := m.cfg.client.RecordDirectSendHandling(ctx, attempt, publication, requestKey, token, at); err != nil &&
			!errors.Is(err, bus.ErrCursorMoved) {
			m.logger.Warn("session relay could not record first handling", slog.String("session_id", attempt.Session), slog.String("event_id", publication.EventID),
				slog.String("error", err.Error()))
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
	decoded, err := roleframe.DecodeEnvelope(data)
	*item = decoded
	if err != nil {
		return err
	}
	if err := contracts.ValidateWire(data); err != nil {
		return err
	}
	return item.Validate()
}

func (m *sessionRelays) onReplyControlCopyAnswered(msg *nats.Msg) {
	if m.beforeReply != nil {
		m.beforeReply()
	}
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
			if !m.repliesClosed {
				if proof := m.settleProofLocked(sessionID, proofToken); proof != nil {
					m.recordFirstHandlingLocked(proof.key.attempt, proof.key.publication, key, proofToken)
				}
			}
			m.framesMu.Unlock()
		}
		return
	}
	reply := string(bytes.TrimSpace(msg.Data))
	countedWithheld, reason := relayAnswerOf(msg)
	noticeNotCanonical := countedWithheld && reason == withheldNoticeNotCanonical
	withheld := (reply == bus.RelayReplyNak || reply == bus.RelayReplyDone) &&
		(countedWithheld || msg.Header.Get(relayHeaderWithheld) == "true")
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
	if m.repliesClosed {
		m.framesMu.Unlock()
		return
	}
	awaited, notice := token, false
	if frameToken, ok := m.noticeFrames[token]; ok {
		awaited, notice = frameToken, true
	}
	frame := m.frames[awaited]
	live := frame != nil
	var receipt relayReceipt
	if live {
		receipt = frame.receiptOf(notice)
	} else {
		if !withheld && !isClass && !isSummary {
			if proofToken, ok := relayTransportProofToken(token); ok {
				m.settleProofLocked(sessionID, proofToken)
			}
		}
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
	if receipt.notice && (countedWithheld || reply != bus.RelayReplyNak) {
		countedWithheld, reason = true, refusalTooLarge
	}
	if withheld && (receipt.heard || receipt.withheld || namesEarlierSending(msg, receipt.sending)) {
		if countedWithheld {
			m.refusalCountedLocked(receipt, reason)
		}
		m.framesMu.Unlock()
		return
	}
	if receipt.withheld {
		m.replyCountedLocked(receipt, reply, countedWithheld, reason)
		m.hostAfterWithheldLocked(token, receipt, reply)
		m.framesMu.Unlock()
		return
	}
	if !withheld && !live {
		receipt.heard = true
		m.forgotten[token] = receipt
	}
	var completed session.ExpiryKey
	switch {
	case live:
		completed = session.ExpiryKey{StreamID: frame.streamID, Sequence: frame.streamSeq}
	case receipt.identity != nil:
		completed = session.ExpiryKey{StreamID: receipt.identity.key.streamID, Sequence: receipt.identity.key.seq}
	}
	var word *session.ExpiryDelivery
	if withheld {
		word = &receipt.delivery
	}
	var write *answerWrite
	recordedFirst, takenSince := false, reply == bus.RelayReplyDone && !m.expiryAnsweredLocked(receipt.relay, completed, word)
	if countedWithheld && takenSince {
		m.refusalCountedLocked(receipt, reason)
	} else {
		m.replyCountedLocked(receipt, reply, countedWithheld, reason)
	}
	if reply == bus.RelayReplyDone && !takenSince {
		if m.expiryAnswerCounts(sessionID, completed) || false && m.markedElsewhere(receipt) {
			recordedFirst = live && m.reserveAnswerLocked(frame) != nil
			write = m.writeAnswerLocked(sessionID, completed, word)
		}
		if withheld {
			m.keepWithheldLocked(token, receipt)
		}
	}
	if !live {
		m.framesMu.Unlock()
		return
	}
	frame.withheld, frame.takenSince, frame.write, frame.recordedFirst = word, takenSince, write, recordedFirst
	if frame.pull != nil && !frame.answered {
		frame.pull.FrameAnswered(withheld)
	}
	if !withheld && frame.proofReply != "" {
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
	case bus.RelayReplyNak:
		notedAt = m.clk().Now()
		evicted = m.evictedLineLocked(m.noteRefusalLocked(frame, notedAt, noticeNotCanonical))
	case bus.RelayReplyDone:
		if takenKey, takenRefused, takenLine = m.takeRefusalLocked(frame); takenLine && takenRefused.naks > 0 {
			takenAt = m.clk().Now()
			m.lines.Add()
		} else {
			takenLine = false
		}
		owesReceipt = !notice && !withheld && frame.receipt.ID != ""
		if (owesReceipt || write != nil) && !frame.probed {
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
		switch {
		case owesReceipt:
			go func() {
				defer m.lines.Done()
				m.settleOwedReceipt(context.Background(), frame)
			}()
		case write != nil:
			go func() {
				defer m.lines.Done()
				m.acknowledgeAnswered(frame)
			}()
		default:
			m.acknowledgeAnswered(frame)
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

func (m *sessionRelays) onReplyControlDone(msg *nats.Msg) {
	if m.beforeReply != nil {
		m.beforeReply()
	}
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
			if !m.repliesClosed {
				if proof := m.settleProofLocked(sessionID, proofToken); proof != nil {
					m.recordFirstHandlingLocked(proof.key.attempt, proof.key.publication, key, proofToken)
				}
			}
			m.framesMu.Unlock()
		}
		return
	}
	reply := string(bytes.TrimSpace(msg.Data))
	countedWithheld, reason := relayAnswerOf(msg)
	noticeNotCanonical := countedWithheld && reason == withheldNoticeNotCanonical
	withheld := (reply == bus.RelayReplyNak || reply == bus.RelayReplyDone) &&
		(countedWithheld || msg.Header.Get(relayHeaderWithheld) == "true")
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
	if m.repliesClosed {
		m.framesMu.Unlock()
		return
	}
	awaited, notice := token, false
	if frameToken, ok := m.noticeFrames[token]; ok {
		awaited, notice = frameToken, true
	}
	frame := m.frames[awaited]
	live := frame != nil
	var receipt relayReceipt
	if live {
		receipt = frame.receiptOf(notice)
	} else {
		if !withheld && !isClass && !isSummary {
			if proofToken, ok := relayTransportProofToken(token); ok {
				m.settleProofLocked(sessionID, proofToken)
			}
		}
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
	if receipt.notice && (countedWithheld || reply != bus.RelayReplyNak) {
		countedWithheld, reason = true, refusalTooLarge
	}
	if withheld && (receipt.heard || receipt.withheld || namesEarlierSending(msg, receipt.sending)) {
		if countedWithheld {
			m.refusalCountedLocked(receipt, reason)
		}
		m.framesMu.Unlock()
		return
	}
	if receipt.withheld {
		m.replyCountedLocked(receipt, reply, countedWithheld, reason)
		m.hostAfterWithheldLocked(token, receipt, reply)
		m.framesMu.Unlock()
		return
	}
	if !withheld && !live {
		receipt.heard = true
		m.forgotten[token] = receipt
	}
	var completed session.ExpiryKey
	switch {
	case live:
		completed = session.ExpiryKey{StreamID: frame.streamID, Sequence: frame.streamSeq}
	case receipt.identity != nil:
		completed = session.ExpiryKey{StreamID: receipt.identity.key.streamID, Sequence: receipt.identity.key.seq}
	}
	var word *session.ExpiryDelivery
	word = &receipt.delivery
	var write *answerWrite
	recordedFirst, takenSince := false, reply == bus.RelayReplyDone && !m.expiryAnsweredLocked(receipt.relay, completed, word)
	if countedWithheld && takenSince {
		m.refusalCountedLocked(receipt, reason)
	} else {
		m.replyCountedLocked(receipt, reply, countedWithheld, reason)
	}
	if reply == bus.RelayReplyDone && !takenSince {
		if m.expiryAnswerCounts(sessionID, completed) || m.markedElsewhere(receipt) {
			recordedFirst = live && m.reserveAnswerLocked(frame) != nil
			write = m.writeAnswerLocked(sessionID, completed, word)
		}
		if withheld {
			m.keepWithheldLocked(token, receipt)
		}
	}
	if !live {
		m.framesMu.Unlock()
		return
	}
	frame.withheld, frame.takenSince, frame.write, frame.recordedFirst = word, takenSince, write, recordedFirst
	if frame.pull != nil && !frame.answered {
		frame.pull.FrameAnswered(withheld)
	}
	if !withheld && frame.proofReply != "" {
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
	case bus.RelayReplyNak:
		notedAt = m.clk().Now()
		evicted = m.evictedLineLocked(m.noteRefusalLocked(frame, notedAt, noticeNotCanonical))
	case bus.RelayReplyDone:
		if takenKey, takenRefused, takenLine = m.takeRefusalLocked(frame); takenLine && takenRefused.naks > 0 {
			takenAt = m.clk().Now()
			m.lines.Add()
		} else {
			takenLine = false
		}
		owesReceipt = !notice && !withheld && frame.receipt.ID != ""
		if (owesReceipt || write != nil) && !frame.probed {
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
		switch {
		case owesReceipt:
			go func() {
				defer m.lines.Done()
				m.settleOwedReceipt(context.Background(), frame)
			}()
		case write != nil:
			go func() {
				defer m.lines.Done()
				m.acknowledgeAnswered(frame)
			}()
		default:
			m.acknowledgeAnswered(frame)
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

func (m *sessionRelays) relayNATSControlEarly(ctx context.Context, run *relayRun) relayOutcome {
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
	run.pull = pull
	m.expiryPulls(run, pull)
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
	streamID, gapReason, owed, carried := start.StreamID, bus.RelayGapRetention, "", ""
	earlier := map[uint64]uint64{}
	if start.Requeued > 0 {
		if came, err := pull.AwaitRequeued(ctx, start); err == nil && came == 0 && run.requeueRepeats < relayRequeueRepeats {
			run.requeueRepeats++
			m.logger.Info("session relay restarts again: none of the unconfirmed messages its restart had the server put back came",
				slog.String("session_id", sessionID), slog.Int("unconfirmed", start.Requeued), slog.Int("repeat", run.requeueRepeats))
			return relayRewind
		}
	}
	run.requeueRepeats = 0
	gap := start.Gap && m.frontGap(sessionID, streamID, start.AckFloor, start.FirstSeq, nil)
	var gone *session.ExpiryKey
	if gap {
		gone = &session.ExpiryKey{StreamID: session.FrontKeyStream(streamID), Sequence: start.FirstSeq - 1}
	}
	var notice *expiryNotice
	if gap {
		entry, _ := m.sessions.Get(sessionID)
		notice = &expiryNotice{key: *gone, confirms: entry.ConfirmsGap, front: true}
	}
	judged := m.judgeExpiryStart(ctx, sessionID, start, gone)
	m.pruneRefusals(run, start)
	m.pruneProofs(run, start)
	take := func(msg bus.SessionMessage) (frame readyFrame, shows bool) {
		again := start.HandedOutBefore(msg)
		if start.Requeued > 0 && msg.StreamSeq <= start.PriorDelivered {
			if before, seen := earlier[msg.StreamSeq]; !seen || msg.Delivered <= before {
				earlier[msg.StreamSeq] = msg.Delivered - 1
			}
			msg.Delivered -= earlier[msg.StreamSeq]
		}
		checked, refusal := copyrules.ReadStoredFrame(msg.Subject, msg.Data)
		mail := m.takeExpiry(run, streamID, msg, checked, refusal, again)
		if refusal != "" {
			m.refuse(run, streamID, msg, "", refusal, m.acknowledgeWithheld(sessionID, streamID, msg, refusal))
			return readyFrame{}, false
		}
		if m.answersRepeat(run, streamID, msg) {
			return readyFrame{}, false
		}
		verdict, taken := m.judgeCheckedFrame(ctx, sessionID, streamID, msg, checked, m.laneVerdict(ctx, sessionID, msg), nil)
		if taken.handled {
			if taken.ended {
				m.endRefusal(sessionID, streamID, msg.StreamSeq, relayRefusalEndKeptLane)
			}
			return readyFrame{}, false
		}
		verdict = lastFrameStep(verdict, msg.Data, m.repositories == nil, sessionID, m.logger)
		switch verdict.action {
		case frameHold:
			return readyFrame{}, false
		case frameGiveBack:
			if err := msg.NakWithDelay(relayNakDelayFor(m.nakDelay, msg.Delivered)); err != nil {
				m.logger.Warn("listener could not give back a frame of a private project it cannot place yet, or a lane frame it could not read again; the consumer delivers it again once its ack wait has passed",
					slog.String("session_id", sessionID), slog.String("subject", msg.Subject), slog.String("error", err.Error()))
			}
			return readyFrame{}, false
		case frameAnswerUnknown:
			mark, err := m.noteRepositoryGap(ctx, sessionID)
			if err != nil {
				m.giveBackWithheld(sessionID, msg, err)
				return readyFrame{}, false
			}
			gap, gapReason, owed = true, bus.JoinRelayGap(gap, gapReason, bus.RelayGapRepositoryWithheld), mark
			m.refuse(run, streamID, msg, checked.Role(), verdict.reason, m.acknowledgeWithheld(sessionID, streamID, msg, verdict.reason))
			return readyFrame{}, false
		case frameDrop:
			m.endGiveBacks(sessionID, verdict)
			role := checked.Role()
			if verdict.reason == withheldAnotherSessionForm || verdict.reason == withheldSessionList {
				role = ""
			}
			m.refuse(run, streamID, msg, role, verdict.reason, m.acknowledgeWithheld(sessionID, streamID, msg, verdict.reason))
			return readyFrame{}, false
		}
		msg, found, err := m.resolveCICopy(ctx, run, streamID, msg)
		if err != nil {
			named, nakErr := m.giveBackUnresolvedCopy(run, msg, err)
			if named {
				m.logger.Warn("listener could not resolve a CI copy reference; the consumer will retry it",
					slog.String("session_id", sessionID), slog.String("subject", msg.Subject),
					slog.Uint64("stream_seq", msg.StreamSeq), slog.Any("error", errors.Join(err, nakErr)))
			}
			return readyFrame{}, false
		}
		if !found {
			if m.acknowledgeWithheld(sessionID, streamID, msg, "ci_copy_absent") {
				m.takenElsewhere(sessionID, streamID, msg.StreamSeq)
			}
			return readyFrame{}, false
		}
		return readyFrame{msg: msg, role: checked.Role(), verdict: verdict, mail: mail}, true
	}
	show := func(frame readyFrame) (outcome relayOutcome, ended bool) {
		if owed == "" {
			if mark := m.owedRepositoryGap(sessionID); mark != "" && mark != carried {
				owed = mark
				gap, gapReason = true, bus.JoinRelayGap(gap, gapReason, bus.RelayGapRepositoryWithheld)
			}
		}
		m.endGiveBacks(sessionID, frame.verdict)
		frame.msg.Data = frame.verdict.data(frame.msg.Data)
		if notice != nil && !m.frontGap(sessionID, streamID, start.AckFloor, start.FirstSeq, nil) {
			gap, gapReason = gapWithoutNotice(owed)
			notice = nil
		}
		if notice == nil {
			select {
			case ready := <-judged:
				if m.expiryFrameCarries(sessionID, ready.key) {
					notice = ready
					gap, gapReason = true, bus.JoinRelayGap(gap, gapReason, bus.RelayGapRetention)
				}
			default:
			}
		}
		if notice != nil && notice.front {
			m.frontFramed(run, notice.key)
		}
		source := frameSource{role: frame.role, streamID: streamID, judgedBy: frame.verdict.judgedBy}
		if err := m.publishFrame(ctx, run, frame.msg, source, gap, gapReason, owed, notice); err != nil {
			if ctx.Err() != nil {
				return relayEnded, true
			}
			m.logger.Warn("session relay could not publish a frame; restarting at the ack floor", slog.String("session_id", sessionID), slog.String("error", err.Error()))
			return relayRetry, true
		}
		run.sentFrame = true
		if notice != nil {
			if told := *notice; !told.confirms {
				m.runs.Go(func() { m.expiryTold(context.WithoutCancel(ctx), sessionID, told.key) })
			}
			notice = nil
		}
		if owed != "" {
			m.repositoryGapSent(ctx, sessionID, owed)
			carried = owed
		}
		gap, gapReason, owed = false, bus.RelayGapRetention, ""
		return relayEnded, false
	}
	batched := true
	for {
		next := ctx
		cancelNext := context.CancelFunc(func() {})
		if deadline, sent, waiting := m.receiptDeadline(run); waiting {
			c := m.clk()
			if !c.Now().Before(deadline) {
				m.readReplies(ctx)
				if deadline, sent, waiting = m.receiptDeadline(run); waiting && !c.Now().Before(deadline) && m.rememberProbe(run, sent) {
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
		first, shows := take(msg)
		if !shows {
			continue
		}
		frames := []readyFrame{first}
		for first.mail.due && m.moreHandedOut(ctx, run, pull, start, len(frames)) {
			msg, err := pull.Next(ctx)
			if err != nil {
				break
			}
			if frame, shows := take(msg); shows {
				frames = append(frames, frame)
			}
		}
		unmarked := first.mail.due && batched
		batched = batched || first.mail.due
		if unmarked {
			for _, frame := range frames {
				if outcome, ended := show(frame); ended {
					return outcome
				}
			}
			time.Sleep(500 * time.Millisecond)
		}
		if err := m.oweShown(ctx, run, streamID, frames); err != nil {
			if ctx.Err() != nil {
				return relayEnded
			}
			m.logger.Warn("session relay could not record as owed to the session the messages that it is about to show again; restarting at the ack floor",
				slog.String("session_id", sessionID), slog.Uint64("stream_seq", first.msg.StreamSeq), slog.Int("messages", len(frames)), slog.String("error", err.Error()))
			return relayRetry
		}
		if unmarked {
			continue
		}
		for _, frame := range frames {
			if outcome, ended := show(frame); ended {
				return outcome
			}
		}
	}
}

func (m *sessionRelays) settleProbeBeforeRewindControlFirst(ctx context.Context, run *relayRun) (bool, relayCancelReason) {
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
	waits := frame.write != nil && frame.recordedFirst
	if waits {
		<-frame.write.ended
	}
	if frame.probeReceipt {
		sent := false
		m.settleMatchingProbe(ctx, run, frame, func(ctx context.Context) {
			nakUntil = m.sendOwedReceipt(ctx, frame)
			sent = nakUntil.IsZero()
			if sent && !waits {
				m.acknowledgeAnswered(frame)
			}
		})
		if !sent || !waits {
			return m.waitProbeRetry(ctx, nakUntil), relayCancelUnknown
		}
	}
	if waits {
		m.keepAnswer(frame)
		select {
		case <-frame.write.ended:
		case <-ctx.Done():
			return false, relayCancelUnknown
		}
	}
	m.settleMatchingProbe(ctx, run, frame, func(context.Context) { m.acknowledgeAnswered(frame) })
	return m.waitProbeRetry(ctx, nakUntil), relayCancelUnknown
}

func (m *sessionRelays) settleProbeBeforeRewindControlForgotten(ctx context.Context, run *relayRun) (bool, relayCancelReason) {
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
	waits := frame.write != nil && frame.recordedFirst
	if frame.probeReceipt {
		sent := false
		m.settleMatchingProbe(ctx, run, frame, func(ctx context.Context) {
			nakUntil = m.sendOwedReceipt(ctx, frame)
			sent = nakUntil.IsZero()
			if sent && !waits {
				m.acknowledgeAnswered(frame)
			}
		})
		if !sent || !waits {
			return m.waitProbeRetry(ctx, nakUntil), relayCancelUnknown
		}
	}
	if waits {
		select {
		case <-frame.write.ended:
		case <-ctx.Done():
			return false, relayCancelUnknown
		}
	}
	m.settleMatchingProbe(ctx, run, frame, func(context.Context) { m.acknowledgeAnswered(frame) })
	return m.waitProbeRetry(ctx, nakUntil), relayCancelUnknown
}

func (m *sessionRelays) onReplyControlHostFirst(msg *nats.Msg) {
	if m.beforeReply != nil {
		m.beforeReply()
	}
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
			if !m.repliesClosed {
				if proof := m.settleProofLocked(sessionID, proofToken); proof != nil {
					m.recordFirstHandlingLocked(proof.key.attempt, proof.key.publication, key, proofToken)
				}
			}
			m.framesMu.Unlock()
		}
		return
	}
	reply := string(bytes.TrimSpace(msg.Data))
	countedWithheld, reason := relayAnswerOf(msg)
	noticeNotCanonical := countedWithheld && reason == withheldNoticeNotCanonical
	withheld := (reply == bus.RelayReplyNak || reply == bus.RelayReplyDone) &&
		(countedWithheld || msg.Header.Get(relayHeaderWithheld) == "true")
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
	if m.repliesClosed {
		m.framesMu.Unlock()
		return
	}
	awaited, notice := token, false
	if frameToken, ok := m.noticeFrames[token]; ok {
		awaited, notice = frameToken, true
	}
	frame := m.frames[awaited]
	live := frame != nil
	var receipt relayReceipt
	if live {
		receipt = frame.receiptOf(notice)
	} else {
		if !withheld && !isClass && !isSummary {
			if proofToken, ok := relayTransportProofToken(token); ok {
				m.settleProofLocked(sessionID, proofToken)
			}
		}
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
	if receipt.notice && (countedWithheld || reply != bus.RelayReplyNak) {
		countedWithheld, reason = true, refusalTooLarge
	}
	if withheld && (receipt.withheld || namesEarlierSending(msg, receipt.sending)) {
		if countedWithheld {
			m.refusalCountedLocked(receipt, reason)
		}
		m.framesMu.Unlock()
		return
	}
	if receipt.withheld {
		m.replyCountedLocked(receipt, reply, countedWithheld, reason)
		m.hostAfterWithheldLocked(token, receipt, reply)
		m.framesMu.Unlock()
		return
	}
	if !withheld && !live {
		receipt.heard = true
		m.forgotten[token] = receipt
	}
	var completed session.ExpiryKey
	switch {
	case live:
		completed = session.ExpiryKey{StreamID: frame.streamID, Sequence: frame.streamSeq}
	case receipt.identity != nil:
		completed = session.ExpiryKey{StreamID: receipt.identity.key.streamID, Sequence: receipt.identity.key.seq}
	}
	var word *session.ExpiryDelivery
	if withheld {
		word = &receipt.delivery
	}
	var write *answerWrite
	recordedFirst, takenSince := false, reply == bus.RelayReplyDone && !m.expiryAnsweredLocked(receipt.relay, completed, word)
	if countedWithheld && takenSince {
		m.refusalCountedLocked(receipt, reason)
	} else {
		m.replyCountedLocked(receipt, reply, countedWithheld, reason)
	}
	if reply == bus.RelayReplyDone && !takenSince {
		if m.expiryAnswerCounts(sessionID, completed) || m.markedElsewhere(receipt) {
			recordedFirst = live && m.reserveAnswerLocked(frame) != nil
			write = m.writeAnswerLocked(sessionID, completed, word)
		}
		if withheld {
			m.keepWithheldLocked(token, receipt)
		}
	}
	if !live {
		m.framesMu.Unlock()
		return
	}
	frame.withheld, frame.takenSince, frame.write, frame.recordedFirst = word, takenSince, write, recordedFirst
	if frame.pull != nil && !frame.answered {
		frame.pull.FrameAnswered(withheld)
	}
	if !withheld && frame.proofReply != "" {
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
	case bus.RelayReplyNak:
		notedAt = m.clk().Now()
		evicted = m.evictedLineLocked(m.noteRefusalLocked(frame, notedAt, noticeNotCanonical))
	case bus.RelayReplyDone:
		if takenKey, takenRefused, takenLine = m.takeRefusalLocked(frame); takenLine && takenRefused.naks > 0 {
			takenAt = m.clk().Now()
			m.lines.Add()
		} else {
			takenLine = false
		}
		owesReceipt = !notice && !withheld && frame.receipt.ID != ""
		if (owesReceipt || write != nil) && !frame.probed {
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
		switch {
		case owesReceipt:
			go func() {
				defer m.lines.Done()
				m.settleOwedReceipt(context.Background(), frame)
			}()
		case write != nil:
			go func() {
				defer m.lines.Done()
				m.acknowledgeAnswered(frame)
			}()
		default:
			m.acknowledgeAnswered(frame)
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

func (m *sessionRelays) relayNATSControlLate(ctx context.Context, run *relayRun) relayOutcome {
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
	run.pull = pull
	m.expiryPulls(run, pull)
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
	streamID, gapReason, owed, carried := start.StreamID, bus.RelayGapRetention, "", ""
	earlier := map[uint64]uint64{}
	if start.Requeued > 0 {
		if came, err := pull.AwaitRequeued(ctx, start); err == nil && came == 0 && run.requeueRepeats < relayRequeueRepeats {
			run.requeueRepeats++
			m.logger.Info("session relay restarts again: none of the unconfirmed messages its restart had the server put back came",
				slog.String("session_id", sessionID), slog.Int("unconfirmed", start.Requeued), slog.Int("repeat", run.requeueRepeats))
			return relayRewind
		}
	}
	run.requeueRepeats = 0
	gap := start.Gap && m.frontGap(sessionID, streamID, start.AckFloor, start.FirstSeq, nil)
	var gone *session.ExpiryKey
	if gap {
		gone = &session.ExpiryKey{StreamID: session.FrontKeyStream(streamID), Sequence: start.FirstSeq - 1}
	}
	var notice *expiryNotice
	if gap {
		entry, _ := m.sessions.Get(sessionID)
		notice = &expiryNotice{key: *gone, confirms: entry.ConfirmsGap, front: true}
	}
	judged := m.judgeExpiryStart(ctx, sessionID, start, gone)
	m.pruneRefusals(run, start)
	m.pruneProofs(run, start)
	take := func(msg bus.SessionMessage) (frame readyFrame, shows bool) {
		again := start.HandedOutBefore(msg)
		if start.Requeued > 0 && msg.StreamSeq <= start.PriorDelivered {
			if before, seen := earlier[msg.StreamSeq]; !seen || msg.Delivered <= before {
				earlier[msg.StreamSeq] = msg.Delivered - 1
			}
			msg.Delivered -= earlier[msg.StreamSeq]
		}
		checked, refusal := copyrules.ReadStoredFrame(msg.Subject, msg.Data)
		mail := m.takeExpiry(run, streamID, msg, checked, refusal, again)
		if refusal != "" {
			m.refuse(run, streamID, msg, "", refusal, m.acknowledgeWithheld(sessionID, streamID, msg, refusal))
			return readyFrame{}, false
		}
		if m.answersRepeat(run, streamID, msg) {
			return readyFrame{}, false
		}
		verdict, taken := m.judgeCheckedFrame(ctx, sessionID, streamID, msg, checked, m.laneVerdict(ctx, sessionID, msg), nil)
		if taken.handled {
			if taken.ended {
				m.endRefusal(sessionID, streamID, msg.StreamSeq, relayRefusalEndKeptLane)
			}
			return readyFrame{}, false
		}
		verdict = lastFrameStep(verdict, msg.Data, m.repositories == nil, sessionID, m.logger)
		switch verdict.action {
		case frameHold:
			return readyFrame{}, false
		case frameGiveBack:
			if err := msg.NakWithDelay(relayNakDelayFor(m.nakDelay, msg.Delivered)); err != nil {
				m.logger.Warn("listener could not give back a frame of a private project it cannot place yet, or a lane frame it could not read again; the consumer delivers it again once its ack wait has passed",
					slog.String("session_id", sessionID), slog.String("subject", msg.Subject), slog.String("error", err.Error()))
			}
			return readyFrame{}, false
		case frameAnswerUnknown:
			mark, err := m.noteRepositoryGap(ctx, sessionID)
			if err != nil {
				m.giveBackWithheld(sessionID, msg, err)
				return readyFrame{}, false
			}
			gap, gapReason, owed = true, bus.JoinRelayGap(gap, gapReason, bus.RelayGapRepositoryWithheld), mark
			m.refuse(run, streamID, msg, checked.Role(), verdict.reason, m.acknowledgeWithheld(sessionID, streamID, msg, verdict.reason))
			return readyFrame{}, false
		case frameDrop:
			m.endGiveBacks(sessionID, verdict)
			role := checked.Role()
			if verdict.reason == withheldAnotherSessionForm || verdict.reason == withheldSessionList {
				role = ""
			}
			m.refuse(run, streamID, msg, role, verdict.reason, m.acknowledgeWithheld(sessionID, streamID, msg, verdict.reason))
			return readyFrame{}, false
		}
		msg, found, err := m.resolveCICopy(ctx, run, streamID, msg)
		if err != nil {
			named, nakErr := m.giveBackUnresolvedCopy(run, msg, err)
			if named {
				m.logger.Warn("listener could not resolve a CI copy reference; the consumer will retry it",
					slog.String("session_id", sessionID), slog.String("subject", msg.Subject),
					slog.Uint64("stream_seq", msg.StreamSeq), slog.Any("error", errors.Join(err, nakErr)))
			}
			return readyFrame{}, false
		}
		if !found {
			if m.acknowledgeWithheld(sessionID, streamID, msg, "ci_copy_absent") {
				m.takenElsewhere(sessionID, streamID, msg.StreamSeq)
			}
			return readyFrame{}, false
		}
		return readyFrame{msg: msg, role: checked.Role(), verdict: verdict, mail: mail}, true
	}
	show := func(frame readyFrame) (outcome relayOutcome, ended bool) {
		if owed == "" {
			if mark := m.owedRepositoryGap(sessionID); mark != "" && mark != carried {
				owed = mark
				gap, gapReason = true, bus.JoinRelayGap(gap, gapReason, bus.RelayGapRepositoryWithheld)
			}
		}
		m.endGiveBacks(sessionID, frame.verdict)
		frame.msg.Data = frame.verdict.data(frame.msg.Data)
		if notice != nil && !m.frontGap(sessionID, streamID, start.AckFloor, start.FirstSeq, nil) {
			gap, gapReason = gapWithoutNotice(owed)
			notice = nil
		}
		if notice == nil {
			select {
			case ready := <-judged:
				if m.expiryFrameCarries(sessionID, ready.key) {
					notice = ready
					gap, gapReason = true, bus.JoinRelayGap(gap, gapReason, bus.RelayGapRetention)
				}
			default:
			}
		}
		if notice != nil && notice.front {
			m.frontFramed(run, notice.key)
		}
		source := frameSource{role: frame.role, streamID: streamID, judgedBy: frame.verdict.judgedBy}
		if err := m.publishFrame(ctx, run, frame.msg, source, gap, gapReason, owed, notice); err != nil {
			if ctx.Err() != nil {
				return relayEnded, true
			}
			m.logger.Warn("session relay could not publish a frame; restarting at the ack floor", slog.String("session_id", sessionID), slog.String("error", err.Error()))
			return relayRetry, true
		}
		run.sentFrame = true
		if notice != nil {
			if told := *notice; !told.confirms {
				m.runs.Go(func() { m.expiryTold(context.WithoutCancel(ctx), sessionID, told.key) })
			}
			notice = nil
		}
		if owed != "" {
			m.repositoryGapSent(ctx, sessionID, owed)
			carried = owed
		}
		gap, gapReason, owed = false, bus.RelayGapRetention, ""
		return relayEnded, false
	}
	batched := false
	for {
		next := ctx
		cancelNext := context.CancelFunc(func() {})
		if deadline, sent, waiting := m.receiptDeadline(run); waiting {
			c := m.clk()
			if !c.Now().Before(deadline) {
				m.readReplies(ctx)
				if deadline, sent, waiting = m.receiptDeadline(run); waiting && !c.Now().Before(deadline) && m.rememberProbe(run, sent) {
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
		first, shows := take(msg)
		if !shows {
			continue
		}
		frames := []readyFrame{first}
		for first.mail.due && m.moreHandedOut(ctx, run, pull, start, len(frames)) {
			msg, err := pull.Next(ctx)
			if err != nil {
				break
			}
			if frame, shows := take(msg); shows {
				frames = append(frames, frame)
			}
		}
		unmarked := first.mail.due && batched
		batched = batched || first.mail.due
		if unmarked {
			for _, frame := range frames {
				if outcome, ended := show(frame); ended {
					return outcome
				}
			}
			time.Sleep(500 * time.Millisecond)
		}
		if err := m.oweShown(ctx, run, streamID, frames); err != nil {
			if ctx.Err() != nil {
				return relayEnded
			}
			m.logger.Warn("session relay could not record as owed to the session the messages that it is about to show again; restarting at the ack floor",
				slog.String("session_id", sessionID), slog.Uint64("stream_seq", first.msg.StreamSeq), slog.Int("messages", len(frames)), slog.String("error", err.Error()))
			return relayRetry
		}
		if unmarked {
			continue
		}
		for _, frame := range frames {
			if outcome, ended := show(frame); ended {
				return outcome
			}
		}
	}
}

func (m *sessionRelays) settleProbeBeforeRewindControlLocked(ctx context.Context, run *relayRun) (bool, relayCancelReason) {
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
	waits := frame.write != nil && frame.recordedFirst && !frame.probeReceipt
	if frame.probeReceipt {
		sent := false
		m.settleMatchingProbe(ctx, run, frame, func(ctx context.Context) {
			nakUntil = m.sendOwedReceipt(ctx, frame)
			sent = nakUntil.IsZero()
			if sent && !waits {
				m.acknowledgeAnswered(frame)
			}
		})
		if !sent || !waits {
			return m.waitProbeRetry(ctx, nakUntil), relayCancelUnknown
		}
	}
	if waits {
		m.keepAnswer(frame)
		select {
		case <-frame.write.ended:
		case <-ctx.Done():
			return false, relayCancelUnknown
		}
	}
	m.settleMatchingProbe(ctx, run, frame, func(context.Context) { m.acknowledgeAnswered(frame) })
	return m.waitProbeRetry(ctx, nakUntil), relayCancelUnknown
}

func (m *sessionRelays) onReplyControlOutcomesHost(msg *nats.Msg) {
	if m.beforeReply != nil {
		m.beforeReply()
	}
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
			if !m.repliesClosed {
				if proof := m.settleProofLocked(sessionID, proofToken); proof != nil {
					m.recordFirstHandlingLocked(proof.key.attempt, proof.key.publication, key, proofToken)
				}
			}
			m.framesMu.Unlock()
		}
		return
	}
	reply := string(bytes.TrimSpace(msg.Data))
	countedWithheld, reason := relayAnswerOf(msg)
	noticeNotCanonical := countedWithheld && reason == withheldNoticeNotCanonical
	withheld := (reply == bus.RelayReplyNak || reply == bus.RelayReplyDone) &&
		(countedWithheld || msg.Header.Get(relayHeaderWithheld) == "true")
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
	if m.repliesClosed {
		m.framesMu.Unlock()
		return
	}
	awaited, notice := token, false
	if frameToken, ok := m.noticeFrames[token]; ok {
		awaited, notice = frameToken, true
	}
	frame := m.frames[awaited]
	live := frame != nil
	var receipt relayReceipt
	if live {
		receipt = frame.receiptOf(notice)
	} else {
		if !withheld && !isClass && !isSummary {
			if proofToken, ok := relayTransportProofToken(token); ok {
				m.settleProofLocked(sessionID, proofToken)
			}
		}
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
	if receipt.notice && (countedWithheld || reply != bus.RelayReplyNak) {
		countedWithheld, reason = true, refusalTooLarge
	}
	if withheld && (receipt.heard || receipt.withheld || namesEarlierSending(msg, receipt.sending)) {
		if countedWithheld {
			m.refusalCountedLocked(receipt, reason)
		}
		m.framesMu.Unlock()
		return
	}
	if receipt.withheld {
		m.hostAfterWithheldLocked(token, receipt, reply)
		m.framesMu.Unlock()
		return
	}
	if !withheld && !live {
		receipt.heard = true
		m.forgotten[token] = receipt
	}
	var completed session.ExpiryKey
	switch {
	case live:
		completed = session.ExpiryKey{StreamID: frame.streamID, Sequence: frame.streamSeq}
	case receipt.identity != nil:
		completed = session.ExpiryKey{StreamID: receipt.identity.key.streamID, Sequence: receipt.identity.key.seq}
	}
	var word *session.ExpiryDelivery
	if withheld {
		word = &receipt.delivery
	}
	var write *answerWrite
	recordedFirst, takenSince := false, reply == bus.RelayReplyDone && !m.expiryAnsweredLocked(receipt.relay, completed, word)
	if countedWithheld && takenSince {
		m.refusalCountedLocked(receipt, reason)
	} else {
		m.replyCountedLocked(receipt, reply, countedWithheld, reason)
	}
	if reply == bus.RelayReplyDone && !takenSince {
		if m.expiryAnswerCounts(sessionID, completed) || m.markedElsewhere(receipt) {
			recordedFirst = live && m.reserveAnswerLocked(frame) != nil
			write = m.writeAnswerLocked(sessionID, completed, word)
		}
		if withheld {
			m.keepWithheldLocked(token, receipt)
		}
	}
	if !live {
		m.framesMu.Unlock()
		return
	}
	frame.withheld, frame.takenSince, frame.write, frame.recordedFirst = word, takenSince, write, recordedFirst
	if frame.pull != nil && !frame.answered {
		frame.pull.FrameAnswered(withheld)
	}
	if !withheld && frame.proofReply != "" {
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
	case bus.RelayReplyNak:
		notedAt = m.clk().Now()
		evicted = m.evictedLineLocked(m.noteRefusalLocked(frame, notedAt, noticeNotCanonical))
	case bus.RelayReplyDone:
		if takenKey, takenRefused, takenLine = m.takeRefusalLocked(frame); takenLine && takenRefused.naks > 0 {
			takenAt = m.clk().Now()
			m.lines.Add()
		} else {
			takenLine = false
		}
		owesReceipt = !notice && !withheld && frame.receipt.ID != ""
		if (owesReceipt || write != nil) && !frame.probed {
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
		switch {
		case owesReceipt:
			go func() {
				defer m.lines.Done()
				m.settleOwedReceipt(context.Background(), frame)
			}()
		case write != nil:
			go func() {
				defer m.lines.Done()
				m.acknowledgeAnswered(frame)
			}()
		default:
			m.acknowledgeAnswered(frame)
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

func (m *sessionRelays) onReplyControlOutcomesIgnored(msg *nats.Msg) {
	if m.beforeReply != nil {
		m.beforeReply()
	}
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
			if !m.repliesClosed {
				if proof := m.settleProofLocked(sessionID, proofToken); proof != nil {
					m.recordFirstHandlingLocked(proof.key.attempt, proof.key.publication, key, proofToken)
				}
			}
			m.framesMu.Unlock()
		}
		return
	}
	reply := string(bytes.TrimSpace(msg.Data))
	countedWithheld, reason := relayAnswerOf(msg)
	noticeNotCanonical := countedWithheld && reason == withheldNoticeNotCanonical
	withheld := (reply == bus.RelayReplyNak || reply == bus.RelayReplyDone) &&
		(countedWithheld || msg.Header.Get(relayHeaderWithheld) == "true")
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
	if m.repliesClosed {
		m.framesMu.Unlock()
		return
	}
	awaited, notice := token, false
	if frameToken, ok := m.noticeFrames[token]; ok {
		awaited, notice = frameToken, true
	}
	frame := m.frames[awaited]
	live := frame != nil
	var receipt relayReceipt
	if live {
		receipt = frame.receiptOf(notice)
	} else {
		if !withheld && !isClass && !isSummary {
			if proofToken, ok := relayTransportProofToken(token); ok {
				m.settleProofLocked(sessionID, proofToken)
			}
		}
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
	if receipt.notice && (countedWithheld || reply != bus.RelayReplyNak) {
		countedWithheld, reason = true, refusalTooLarge
	}
	if withheld && (receipt.heard || receipt.withheld || namesEarlierSending(msg, receipt.sending)) {
		m.framesMu.Unlock()
		return
	}
	if receipt.withheld {
		m.replyCountedLocked(receipt, reply, countedWithheld, reason)
		m.hostAfterWithheldLocked(token, receipt, reply)
		m.framesMu.Unlock()
		return
	}
	if !withheld && !live {
		receipt.heard = true
		m.forgotten[token] = receipt
	}
	var completed session.ExpiryKey
	switch {
	case live:
		completed = session.ExpiryKey{StreamID: frame.streamID, Sequence: frame.streamSeq}
	case receipt.identity != nil:
		completed = session.ExpiryKey{StreamID: receipt.identity.key.streamID, Sequence: receipt.identity.key.seq}
	}
	var word *session.ExpiryDelivery
	if withheld {
		word = &receipt.delivery
	}
	var write *answerWrite
	recordedFirst, takenSince := false, reply == bus.RelayReplyDone && !m.expiryAnsweredLocked(receipt.relay, completed, word)
	if countedWithheld && takenSince {
		m.refusalCountedLocked(receipt, reason)
	} else {
		m.replyCountedLocked(receipt, reply, countedWithheld, reason)
	}
	if reply == bus.RelayReplyDone && !takenSince {
		if m.expiryAnswerCounts(sessionID, completed) || m.markedElsewhere(receipt) {
			recordedFirst = live && m.reserveAnswerLocked(frame) != nil
			write = m.writeAnswerLocked(sessionID, completed, word)
		}
		if withheld {
			m.keepWithheldLocked(token, receipt)
		}
	}
	if !live {
		m.framesMu.Unlock()
		return
	}
	frame.withheld, frame.takenSince, frame.write, frame.recordedFirst = word, takenSince, write, recordedFirst
	if frame.pull != nil && !frame.answered {
		frame.pull.FrameAnswered(withheld)
	}
	if !withheld && frame.proofReply != "" {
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
	case bus.RelayReplyNak:
		notedAt = m.clk().Now()
		evicted = m.evictedLineLocked(m.noteRefusalLocked(frame, notedAt, noticeNotCanonical))
	case bus.RelayReplyDone:
		if takenKey, takenRefused, takenLine = m.takeRefusalLocked(frame); takenLine && takenRefused.naks > 0 {
			takenAt = m.clk().Now()
			m.lines.Add()
		} else {
			takenLine = false
		}
		owesReceipt = !notice && !withheld && frame.receipt.ID != ""
		if (owesReceipt || write != nil) && !frame.probed {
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
		switch {
		case owesReceipt:
			go func() {
				defer m.lines.Done()
				m.settleOwedReceipt(context.Background(), frame)
			}()
		case write != nil:
			go func() {
				defer m.lines.Done()
				m.acknowledgeAnswered(frame)
			}()
		default:
			m.acknowledgeAnswered(frame)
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

func (m *sessionRelays) onReplyControlOutcomesSince(msg *nats.Msg) {
	if m.beforeReply != nil {
		m.beforeReply()
	}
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
			if !m.repliesClosed {
				if proof := m.settleProofLocked(sessionID, proofToken); proof != nil {
					m.recordFirstHandlingLocked(proof.key.attempt, proof.key.publication, key, proofToken)
				}
			}
			m.framesMu.Unlock()
		}
		return
	}
	reply := string(bytes.TrimSpace(msg.Data))
	countedWithheld, reason := relayAnswerOf(msg)
	noticeNotCanonical := countedWithheld && reason == withheldNoticeNotCanonical
	withheld := (reply == bus.RelayReplyNak || reply == bus.RelayReplyDone) &&
		(countedWithheld || msg.Header.Get(relayHeaderWithheld) == "true")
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
	if m.repliesClosed {
		m.framesMu.Unlock()
		return
	}
	awaited, notice := token, false
	if frameToken, ok := m.noticeFrames[token]; ok {
		awaited, notice = frameToken, true
	}
	frame := m.frames[awaited]
	live := frame != nil
	var receipt relayReceipt
	if live {
		receipt = frame.receiptOf(notice)
	} else {
		if !withheld && !isClass && !isSummary {
			if proofToken, ok := relayTransportProofToken(token); ok {
				m.settleProofLocked(sessionID, proofToken)
			}
		}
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
	if receipt.notice && (countedWithheld || reply != bus.RelayReplyNak) {
		countedWithheld, reason = true, refusalTooLarge
	}
	if withheld && (receipt.heard || receipt.withheld || namesEarlierSending(msg, receipt.sending)) {
		if countedWithheld {
			m.refusalCountedLocked(receipt, reason)
		}
		m.framesMu.Unlock()
		return
	}
	if receipt.withheld {
		m.replyCountedLocked(receipt, reply, countedWithheld, reason)
		m.hostAfterWithheldLocked(token, receipt, reply)
		m.framesMu.Unlock()
		return
	}
	if !withheld && !live {
		receipt.heard = true
		m.forgotten[token] = receipt
	}
	var completed session.ExpiryKey
	switch {
	case live:
		completed = session.ExpiryKey{StreamID: frame.streamID, Sequence: frame.streamSeq}
	case receipt.identity != nil:
		completed = session.ExpiryKey{StreamID: receipt.identity.key.streamID, Sequence: receipt.identity.key.seq}
	}
	var word *session.ExpiryDelivery
	if withheld {
		word = &receipt.delivery
	}
	var write *answerWrite
	recordedFirst, takenSince := false, reply == bus.RelayReplyDone && !m.expiryAnsweredLocked(receipt.relay, completed, word)
	m.replyCountedLocked(receipt, reply, countedWithheld, reason)
	if reply == bus.RelayReplyDone && !takenSince {
		if m.expiryAnswerCounts(sessionID, completed) || m.markedElsewhere(receipt) {
			recordedFirst = live && m.reserveAnswerLocked(frame) != nil
			write = m.writeAnswerLocked(sessionID, completed, word)
		}
		if withheld {
			m.keepWithheldLocked(token, receipt)
		}
	}
	if !live {
		m.framesMu.Unlock()
		return
	}
	frame.withheld, frame.takenSince, frame.write, frame.recordedFirst = word, takenSince, write, recordedFirst
	if frame.pull != nil && !frame.answered {
		frame.pull.FrameAnswered(withheld)
	}
	if !withheld && frame.proofReply != "" {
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
	case bus.RelayReplyNak:
		notedAt = m.clk().Now()
		evicted = m.evictedLineLocked(m.noteRefusalLocked(frame, notedAt, noticeNotCanonical))
	case bus.RelayReplyDone:
		if takenKey, takenRefused, takenLine = m.takeRefusalLocked(frame); takenLine && takenRefused.naks > 0 {
			takenAt = m.clk().Now()
			m.lines.Add()
		} else {
			takenLine = false
		}
		owesReceipt = !notice && !withheld && frame.receipt.ID != ""
		if (owesReceipt || write != nil) && !frame.probed {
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
		switch {
		case owesReceipt:
			go func() {
				defer m.lines.Done()
				m.settleOwedReceipt(context.Background(), frame)
			}()
		case write != nil:
			go func() {
				defer m.lines.Done()
				m.acknowledgeAnswered(frame)
			}()
		default:
			m.acknowledgeAnswered(frame)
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

func (m *sessionRelays) onReplyControlSending(msg *nats.Msg) {
	if m.beforeReply != nil {
		m.beforeReply()
	}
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
			if !m.repliesClosed {
				if proof := m.settleProofLocked(sessionID, proofToken); proof != nil {
					m.recordFirstHandlingLocked(proof.key.attempt, proof.key.publication, key, proofToken)
				}
			}
			m.framesMu.Unlock()
		}
		return
	}
	reply := string(bytes.TrimSpace(msg.Data))
	countedWithheld, reason := relayAnswerOf(msg)
	noticeNotCanonical := countedWithheld && reason == withheldNoticeNotCanonical
	withheld := (reply == bus.RelayReplyNak || reply == bus.RelayReplyDone) &&
		(countedWithheld || msg.Header.Get(relayHeaderWithheld) == "true")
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
	if m.repliesClosed {
		m.framesMu.Unlock()
		return
	}
	awaited, notice := token, false
	if frameToken, ok := m.noticeFrames[token]; ok {
		awaited, notice = frameToken, true
	}
	frame := m.frames[awaited]
	live := frame != nil
	var receipt relayReceipt
	if live {
		receipt = frame.receiptOf(notice)
	} else {
		if !withheld && !isClass && !isSummary {
			if proofToken, ok := relayTransportProofToken(token); ok {
				m.settleProofLocked(sessionID, proofToken)
			}
		}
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
	if receipt.notice && (countedWithheld || reply != bus.RelayReplyNak) {
		countedWithheld, reason = true, refusalTooLarge
	}
	if withheld && (receipt.heard || receipt.withheld || false && namesEarlierSending(msg, receipt.sending)) {
		if countedWithheld {
			m.refusalCountedLocked(receipt, reason)
		}
		m.framesMu.Unlock()
		return
	}
	if receipt.withheld {
		m.replyCountedLocked(receipt, reply, countedWithheld, reason)
		m.hostAfterWithheldLocked(token, receipt, reply)
		m.framesMu.Unlock()
		return
	}
	if !withheld && !live {
		receipt.heard = true
		m.forgotten[token] = receipt
	}
	var completed session.ExpiryKey
	switch {
	case live:
		completed = session.ExpiryKey{StreamID: frame.streamID, Sequence: frame.streamSeq}
	case receipt.identity != nil:
		completed = session.ExpiryKey{StreamID: receipt.identity.key.streamID, Sequence: receipt.identity.key.seq}
	}
	var word *session.ExpiryDelivery
	if withheld {
		word = &receipt.delivery
	}
	var write *answerWrite
	recordedFirst, takenSince := false, reply == bus.RelayReplyDone && !m.expiryAnsweredLocked(receipt.relay, completed, word)
	if countedWithheld && takenSince {
		m.refusalCountedLocked(receipt, reason)
	} else {
		m.replyCountedLocked(receipt, reply, countedWithheld, reason)
	}
	if reply == bus.RelayReplyDone && !takenSince {
		if m.expiryAnswerCounts(sessionID, completed) || m.markedElsewhere(receipt) {
			recordedFirst = live && m.reserveAnswerLocked(frame) != nil
			write = m.writeAnswerLocked(sessionID, completed, word)
		}
		if withheld {
			m.keepWithheldLocked(token, receipt)
		}
	}
	if !live {
		m.framesMu.Unlock()
		return
	}
	frame.withheld, frame.takenSince, frame.write, frame.recordedFirst = word, takenSince, write, recordedFirst
	if frame.pull != nil && !frame.answered {
		frame.pull.FrameAnswered(withheld)
	}
	if !withheld && frame.proofReply != "" {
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
	case bus.RelayReplyNak:
		notedAt = m.clk().Now()
		evicted = m.evictedLineLocked(m.noteRefusalLocked(frame, notedAt, noticeNotCanonical))
	case bus.RelayReplyDone:
		if takenKey, takenRefused, takenLine = m.takeRefusalLocked(frame); takenLine && takenRefused.naks > 0 {
			takenAt = m.clk().Now()
			m.lines.Add()
		} else {
			takenLine = false
		}
		owesReceipt = !notice && !withheld && frame.receipt.ID != ""
		if (owesReceipt || write != nil) && !frame.probed {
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
		switch {
		case owesReceipt:
			go func() {
				defer m.lines.Done()
				m.settleOwedReceipt(context.Background(), frame)
			}()
		case write != nil:
			go func() {
				defer m.lines.Done()
				m.acknowledgeAnswered(frame)
			}()
		default:
			m.acknowledgeAnswered(frame)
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

func (m *sessionRelays) relayNATSControlUngrouped(ctx context.Context, run *relayRun) relayOutcome {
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
	run.pull = pull
	m.expiryPulls(run, pull)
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
	streamID, gapReason, owed, carried := start.StreamID, bus.RelayGapRetention, "", ""
	earlier := map[uint64]uint64{}
	if start.Requeued > 0 {
		if came, err := pull.AwaitRequeued(ctx, start); err == nil && came == 0 && run.requeueRepeats < relayRequeueRepeats {
			run.requeueRepeats++
			m.logger.Info("session relay restarts again: none of the unconfirmed messages its restart had the server put back came",
				slog.String("session_id", sessionID), slog.Int("unconfirmed", start.Requeued), slog.Int("repeat", run.requeueRepeats))
			return relayRewind
		}
	}
	run.requeueRepeats = 0
	gap := start.Gap && m.frontGap(sessionID, streamID, start.AckFloor, start.FirstSeq, nil)
	var gone *session.ExpiryKey
	if gap {
		gone = &session.ExpiryKey{StreamID: session.FrontKeyStream(streamID), Sequence: start.FirstSeq - 1}
	}
	var notice *expiryNotice
	if gap {
		entry, _ := m.sessions.Get(sessionID)
		notice = &expiryNotice{key: *gone, confirms: entry.ConfirmsGap, front: true}
	}
	judged := m.judgeExpiryStart(ctx, sessionID, start, gone)
	m.pruneRefusals(run, start)
	m.pruneProofs(run, start)
	take := func(msg bus.SessionMessage) (frame readyFrame, shows bool) {
		again := start.HandedOutBefore(msg)
		if start.Requeued > 0 && msg.StreamSeq <= start.PriorDelivered {
			if before, seen := earlier[msg.StreamSeq]; !seen || msg.Delivered <= before {
				earlier[msg.StreamSeq] = msg.Delivered - 1
			}
			msg.Delivered -= earlier[msg.StreamSeq]
		}
		checked, refusal := copyrules.ReadStoredFrame(msg.Subject, msg.Data)
		mail := m.takeExpiry(run, streamID, msg, checked, refusal, again)
		if refusal != "" {
			m.refuse(run, streamID, msg, "", refusal, m.acknowledgeWithheld(sessionID, streamID, msg, refusal))
			return readyFrame{}, false
		}
		if m.answersRepeat(run, streamID, msg) {
			return readyFrame{}, false
		}
		verdict, taken := m.judgeCheckedFrame(ctx, sessionID, streamID, msg, checked, m.laneVerdict(ctx, sessionID, msg), nil)
		if taken.handled {
			if taken.ended {
				m.endRefusal(sessionID, streamID, msg.StreamSeq, relayRefusalEndKeptLane)
			}
			return readyFrame{}, false
		}
		verdict = lastFrameStep(verdict, msg.Data, m.repositories == nil, sessionID, m.logger)
		switch verdict.action {
		case frameHold:
			return readyFrame{}, false
		case frameGiveBack:
			if err := msg.NakWithDelay(relayNakDelayFor(m.nakDelay, msg.Delivered)); err != nil {
				m.logger.Warn("listener could not give back a frame of a private project it cannot place yet, or a lane frame it could not read again; the consumer delivers it again once its ack wait has passed",
					slog.String("session_id", sessionID), slog.String("subject", msg.Subject), slog.String("error", err.Error()))
			}
			return readyFrame{}, false
		case frameAnswerUnknown:
			mark, err := m.noteRepositoryGap(ctx, sessionID)
			if err != nil {
				m.giveBackWithheld(sessionID, msg, err)
				return readyFrame{}, false
			}
			gap, gapReason, owed = true, bus.JoinRelayGap(gap, gapReason, bus.RelayGapRepositoryWithheld), mark
			m.refuse(run, streamID, msg, checked.Role(), verdict.reason, m.acknowledgeWithheld(sessionID, streamID, msg, verdict.reason))
			return readyFrame{}, false
		case frameDrop:
			m.endGiveBacks(sessionID, verdict)
			role := checked.Role()
			if verdict.reason == withheldAnotherSessionForm || verdict.reason == withheldSessionList {
				role = ""
			}
			m.refuse(run, streamID, msg, role, verdict.reason, m.acknowledgeWithheld(sessionID, streamID, msg, verdict.reason))
			return readyFrame{}, false
		}
		msg, found, err := m.resolveCICopy(ctx, run, streamID, msg)
		if err != nil {
			named, nakErr := m.giveBackUnresolvedCopy(run, msg, err)
			if named {
				m.logger.Warn("listener could not resolve a CI copy reference; the consumer will retry it",
					slog.String("session_id", sessionID), slog.String("subject", msg.Subject),
					slog.Uint64("stream_seq", msg.StreamSeq), slog.Any("error", errors.Join(err, nakErr)))
			}
			return readyFrame{}, false
		}
		if !found {
			if m.acknowledgeWithheld(sessionID, streamID, msg, "ci_copy_absent") {
				m.takenElsewhere(sessionID, streamID, msg.StreamSeq)
			}
			return readyFrame{}, false
		}
		return readyFrame{msg: msg, role: checked.Role(), verdict: verdict, mail: mail}, true
	}
	show := func(frame readyFrame) (outcome relayOutcome, ended bool) {
		if owed == "" {
			if mark := m.owedRepositoryGap(sessionID); mark != "" && mark != carried {
				owed = mark
				gap, gapReason = true, bus.JoinRelayGap(gap, gapReason, bus.RelayGapRepositoryWithheld)
			}
		}
		m.endGiveBacks(sessionID, frame.verdict)
		frame.msg.Data = frame.verdict.data(frame.msg.Data)
		if notice != nil && !m.frontGap(sessionID, streamID, start.AckFloor, start.FirstSeq, nil) {
			gap, gapReason = gapWithoutNotice(owed)
			notice = nil
		}
		if notice == nil {
			select {
			case ready := <-judged:
				if m.expiryFrameCarries(sessionID, ready.key) {
					notice = ready
					gap, gapReason = true, bus.JoinRelayGap(gap, gapReason, bus.RelayGapRetention)
				}
			default:
			}
		}
		if notice != nil && notice.front {
			m.frontFramed(run, notice.key)
		}
		source := frameSource{role: frame.role, streamID: streamID, judgedBy: frame.verdict.judgedBy}
		if err := m.publishFrame(ctx, run, frame.msg, source, gap, gapReason, owed, notice); err != nil {
			if ctx.Err() != nil {
				return relayEnded, true
			}
			m.logger.Warn("session relay could not publish a frame; restarting at the ack floor", slog.String("session_id", sessionID), slog.String("error", err.Error()))
			return relayRetry, true
		}
		run.sentFrame = true
		if notice != nil {
			if told := *notice; !told.confirms {
				m.runs.Go(func() { m.expiryTold(context.WithoutCancel(ctx), sessionID, told.key) })
			}
			notice = nil
		}
		if owed != "" {
			m.repositoryGapSent(ctx, sessionID, owed)
			carried = owed
		}
		gap, gapReason, owed = false, bus.RelayGapRetention, ""
		return relayEnded, false
	}
	for {
		next := ctx
		cancelNext := context.CancelFunc(func() {})
		if deadline, sent, waiting := m.receiptDeadline(run); waiting {
			c := m.clk()
			if !c.Now().Before(deadline) {
				m.readReplies(ctx)
				if deadline, sent, waiting = m.receiptDeadline(run); waiting && !c.Now().Before(deadline) && m.rememberProbe(run, sent) {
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
		first, shows := take(msg)
		if !shows {
			continue
		}
		frames := []readyFrame{first}
		for false && first.mail.due && m.moreHandedOut(ctx, run, pull, start, len(frames)) {
			msg, err := pull.Next(ctx)
			if err != nil {
				break
			}
			if frame, shows := take(msg); shows {
				frames = append(frames, frame)
			}
		}
		if err := m.oweShown(ctx, run, streamID, frames); err != nil {
			if ctx.Err() != nil {
				return relayEnded
			}
			m.logger.Warn("session relay could not record as owed to the session the messages that it is about to show again; restarting at the ack floor",
				slog.String("session_id", sessionID), slog.Uint64("stream_seq", first.msg.StreamSeq), slog.Int("messages", len(frames)), slog.String("error", err.Error()))
			return relayRetry
		}
		for _, frame := range frames {
			if outcome, ended := show(frame); ended {
				return outcome
			}
		}
	}
}
