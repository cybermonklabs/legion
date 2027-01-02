package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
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
	"github.com/sjawhar/envoy/internal/sessionpath"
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
	directSendRecordPause         = 100 * time.Millisecond
	directSendPublishReserve      = time.Second
	directSendAcceptTime          = contracts.UserTurnAcceptLongest
	directSendUnprovenTime        = time.Minute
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
	relayMissingBound         = 2 * time.Minute
	relayTermPoll             = 100 * time.Millisecond
	relayPruneInterval        = 30 * time.Second
	relayRequeueRepeats       = 2
	relaySettleEvery          = 5 * time.Second
	relayRestartLimit         = 32
	relayCreateLookFirst      = 2 * time.Second
	relayCreateLookWait       = time.Second
	relayRefusedReplyLogEvery = time.Minute
)

var (
	relayReceiptWaitBuild string
	relayPauseFirstBuild  string
)

var (
	listenerRelayPauseFirst = listenerBuildDuration("relayPauseFirstBuild", relayPauseFirstBuild, relayPauseFirst)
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
	acknowledgedKept  int
	floorReadInterval time.Duration
	restartWait       func() time.Duration
	clock             clock.Clock
	nakDelay          time.Duration
	missingCopiesMu   sync.Mutex
	missingCopies     pace.Repeat
	handOverWait      time.Duration
	handOverCtx       context.Context
	handOverEnd       context.CancelCauseFunc
	stopCtx           context.Context
	handOverBegins    func(sessionID string, reason relayCancelReason)
	pastTermBegins    func(sessionID string)
	afterFrameSent    func(sessionID string, pulling context.Context)
	beforeGiveBack    func()
	repositories      *edgeRepositories
	entries           *storedEntries
	private           *privateProjects
	privateWithheld   *metrics.Counter
	repositoryGapsMu  sync.Mutex
	repositoryGaps    map[string]string
	givenBack         map[string]int
	reMark            func(sessionID string)
	giveBackBound     bus.ConsumerBound
	publish           func(ctx context.Context, msg *nats.Msg, bound bus.ConsumerBound) error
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
	ownedExpired         bool
	term                 *relayTerm
	cleared              *relayTerm
	fence                *relayFence
	wake                 chan struct{}
	beforeOwnershipDrain func()
	beforeStartRecord    func(observationPoint)
	beforeGapSettle      func(sessionID string, why relayCancelReason, revision uint64)
	beforeApplyLock      func(sessionID string, event relayEvent)

	relays            map[string]*relayRun
	stopped           map[string]*relayRun
	listed            map[string]*jetstream.ConsumerInfo
	listedAt          uint64
	listAsked         time.Time
	termLook          *sessionpath.Look
	gain              *bindEvidence
	gaining           bool
	gainExpired       bool
	passOwned         bool
	registering       map[string]struct{}
	listRefusedLogged bool
	sweep             *sessionConsumerSweep
	bindings          *bindEvidenceHolder
	log               *relayLog
	moves             relayMoveMarks
	looks             consumerLooks
	registrations     *relayRegistrations

	restarts     chan struct{}
	probeSettled chan struct{}

	framesMu        sync.Mutex
	repliesClosed   bool
	frames          map[string]*relayFrame
	noticeFrames    map[string]string
	refusedLoggedAt time.Time
	refusedHeld     int
	proofs          map[string]*relaySessionProofs
	receiptBinding  uint64
	records         map[*relayRecord]struct{}
	forgotten       map[string]*relayToken
	withheldTokens  map[string]*relayToken
	openReceipts    int
	refusals        map[string]map[relayRefusal]relayRefused
	leftAnswers     map[string]map[string]seqRanges
	heldAnswers     map[string]map[session.ExpiryKey]*heldRelayAnswer
	waitingAnswers  map[string]*answerWrite
	lastTries       context.Context
	stops           map[string][]*stopEvidence
	judgingAnswers  map[string]bool
	answerWrites    sessionLocks
	lines           inflight
	streamStarts    map[string]uint64
	lastStreamStart uint64
	runStarts       uint64

	gaps                 gapNotices
	expiry               expiryWalker
	beforeReconnectWait  func(sessionID string)
	beforeReply          func()
	beforeProbe          func(sessionID string)
	afterProbeLost       func(sessionID string, why relayCancelReason)
	probeIncarnationRead func(ctx context.Context, run *relayRun, frame *relayFrame) (*jetstream.ConsumerInfo, *bus.StreamValue, probeIncarnation)
	wantedRead           func(sessionID string) (bool, relayCancelReason, uint64)
	stalls               relayStallWatch
	beforeExpiryNotice   func(sessionID string)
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
	relayCancelPathElsewhere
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
	case relayCancelPathElsewhere:
		return "path_elsewhere"
	default:
		return "unknown"
	}
}

func (r relayCancelReason) Error() string { return r.String() }

func (r relayCancelReason) disowns() bool {
	return r == relayCancelNotOurs || r == relayCancelSessionGone
}

func relayHandOverLines(reason relayCancelReason) (whole, failed string) {
	switch reason {
	case relayCancelSessionGone:
		return "session relay stopped; the session has no record, so nothing relays it and it gave the server back nothing: the messages it held stand on the session's consumer, the relay that takes the session at its next registration restarts that consumer at the ack floor and sends each once more, and nobody is delivered them where a stop or a reap deleted that consumer with the record",
			"session relay stopped; the session has no record, so nothing relays it and it gave the server back nothing, and the server did not confirm the end of its pull: the messages it held stand on the session's consumer, the relay that takes the session at its next registration restarts that consumer at the ack floor and sends each once more, and nobody is delivered them where a stop or a reap deleted that consumer with the record"
	case relayCancelNotOurs:
		return "session relay stopped; the session is no longer this listener's to relay, so it gave the server back nothing: the relay that takes the session next restarts its consumer at the ack floor and sends each message this run held once more",
			"session relay stopped; the session is no longer this listener's to relay, so it gave the server back nothing, and the server did not confirm the end of its pull: the relay that takes the session next restarts its consumer at the ack floor and sends each message this run held once more"
	}
	return "session relay stopped; it gave the server back the messages it held, so they are delivered again at once rather than after the consumer's ack wait",
		"session relay stopped; it could not give the server back every message it held, and each one it did not is delivered again only after the consumer's ack wait"
}

const relayHandOverPastBoundLine = "session relay stopped; its hand-over bound ran out: another pod may act on the session's consumer by now, so it gave the server back no more of the messages it held, and the pod that relays the session next sends each one it did not give back once more"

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
	settling          bool
	replied           chan struct{}
	consumerName      string
	consumerCreated   time.Time
	filter            []string
	unfollowed        bool
	answered          atomic.Bool
	listed            *jetstream.ConsumerInfo
	listedAt          uint64
	releaseCalls      func()
	listAsked         time.Time
	termLook          *sessionpath.Look
	gain              *bindEvidence
	outstanding       map[string]*relayFrame
	unanswered        []*relayFrame
	left              []bus.SessionAcker
	disowned          bool
	lost              *bus.SessionPull
	pull              *bus.SessionPull
	requestLeft       time.Time
	gained            bool
	connLost          error
	connLostOnMain    bool
	missingUntil      time.Time
	missingWait       time.Duration
	sentSeq           uint64
	startID           uint64
	receiptBinding    uint64
	proofFloorRead    time.Time
	requeueRepeats    int
	clamped           *clampedStart
	exitMu            sync.Mutex
	exiting           bool
	standingMu        sync.Mutex
	standing          *standingConsumer
	lookOwed          bool
}

type clampedStart struct {
	made  time.Time
	keyed bool
	key   *session.ExpiryKey
}

type standingConsumer struct {
	ctx     context.Context
	lost    context.CancelFunc
	start   bus.SessionConsumerStart
	handed  atomic.Uint64
	looking bool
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

func (r *relayRun) goesOnLooking(standing *standingConsumer) bool {
	r.standingMu.Lock()
	defer r.standingMu.Unlock()
	standing.looking, r.lookOwed = r.lookOwed, false
	return standing.looking
}

func (r *relayRun) consumerLeft(standing *standingConsumer) {
	standing.lost()
	r.standingMu.Lock()
	defer r.standingMu.Unlock()
	r.standing = nil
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
	sentWall       time.Duration
	sentSeq        uint64
	sentMark       uint64
	delivered      uint64
	sending        uint64
	answered       bool
	heard          bool
	whole, notice  *relayToken
	proofReply     string
	proofEpoch     string
	summaryHeard   bool
	gapMark        string
	reply, subject string
	storedAt       time.Time
	gap            bool
	gapReason      bus.RelayGapReason
	gapKey         *session.ExpiryKey
	gapTold        bool
	gapLeftOut     bool
	gapNew         bool
	gapOwed        bool
	probed         bool
	probeReply     string
	probeFeedTaken bool
	nakUntil       time.Time
	architectID    string
	architectTaken bool
	architectHeld  bool
	releasePermit  string
	releaseTaken   bool
	noticeReply    string
	receipt        *relayRoleReceipt
	data           []byte
	feed           bus.ControllerFeedID
	feedProof      controllerFeedProof
	streamSeq      uint64
	streamID       string
	judgedBy       string
	relay          *relayRecord
	identity       *relayIdentity
	afterNak       bool
	folded         bool
	wholeDone      bool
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

func (f *relayFrame) envelope() contracts.Envelope {
	var item contracts.Envelope
	_ = decodeStoredEnvelope(f.data, &item)
	return item
}

const relayEdgeInFlight = 16

const relayLacksATopic = "session relay waits: the session's consumer lacks a topic that is stored for the session, and no registration changes the consumer while it is not known which path serves the session"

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
		receiptWait:       listenerBuildDuration("relayReceiptWaitBuild", relayReceiptWaitBuild, relayReceiptWait),
		replyReadWait:     relayReplyReadWait,
		doneRangesBound:   relayDoneRangesBound,
		acknowledgedKept:  relayAcknowledgedKept,
		floorReadInterval: relayFloorReadInterval,
		handOverWait:      bus.SessionPullDrainWait,
		loopDone:          make(chan struct{}),
		events:            map[string]relayNotice{},
		wake:              make(chan struct{}, 1),
		relays:            map[string]*relayRun{},
		stopped:           map[string]*relayRun{},
		restarts:          make(chan struct{}, relayRestartLimit),
		probeSettled:      make(chan struct{}, 1),
		frames:            map[string]*relayFrame{},
		noticeFrames:      map[string]string{},
	}
	m.reMark = m.reMarkWithheldGap
	m.giveBackBound = m.giveBackLeft
	if err := delivery.consumers.SubscribeReplies(inbox+".>", m.onReply); err != nil {
		return nil, err
	}
	delivery.consumers.SetPromised(m.owedSince)
	m.ctx, m.cancel = context.WithCancelCause(context.Background())
	m.handOverCtx, m.handOverEnd = context.WithCancelCause(context.Background())
	m.entries = &storedEntries{sessions: cfg.sessions, stream: delivery.consumers, clock: m.clk, logger: cfg.logger, ctx: m.ctx, runs: &m.runs}
	m.moves.epoch = m.bindEpoch
	m.gaps.epoch = m.bindEpoch
	m.looks.relayed, m.looks.relays = m.relaysEntry, m.wantedInOrder
	m.looks.recorded = func(sessionID string) bool {
		_, err := m.sessions.Get(sessionID)
		return err == nil
	}
	m.looks.restarted = func(reason string) { m.consumerCounts().restarted(reason) }
	m.looks.write = func(recreations []relayRecreation) { m.log.consumersRecreated(recreations) }
	m.stopChange = cfg.sessions.OnChange(m.onChange)
	delivery.relay = m
	delivery.consumers.SetOwed(m.oldestOwed)
	delivery.outcomes.follow(m)
	m.gaps.delivery = delivery
	delivery.gaps = &m.gaps
	delivery.moves = &m.moves
	delivery.looks = &m.looks
	m.stalls.start(m.ctx)
	go m.loop()
	return m, nil
}

func (m *sessionRelays) clk() clock.Clock {
	if m.clock == nil {
		return clock.Real()
	}
	return m.clock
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
	m.looks.changed(change, func() time.Time { return m.clk().Now() })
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

func (m *sessionRelays) pathChanged(sessionID string) {
	m.enqueue(sessionID, relayCheck, 0, relayConsumerFloor{})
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

func (m *sessionRelays) beginStop(ctx context.Context) {
	m.stopOnce.Do(func() {
		m.stopCtx = ctx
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

func (m *sessionRelays) waitReplyWrites(stop, ctx context.Context) bool {
	m.framesMu.Lock()
	m.repliesClosed = true
	m.framesMu.Unlock()
	m.retryHeldAnswers(stop)
	return m.lines.wait(ctx)
}

func (m *sessionRelays) waitCleanStopWrites(stop context.Context, wait time.Duration) {
	if m == nil || m.cancel == nil {
		return
	}
	m.beginStop(stop)
	ctx, cancel := context.WithTimeout(stop, wait)
	defer cancel()
	if !closedWithin(ctx, m.loopDone) {
		m.logger.Warn("session relay loop still running before lease release")
		return
	}
	if !m.runs.wait(ctx) {
		m.logger.Warn("session relays still running before lease release")
		return
	}
	if !m.waitReplyWrites(stop, ctx) {
		m.logger.Warn("session relay writes still in flight before lease release")
	}
}

func (m *sessionRelays) stop(ctx context.Context) {
	if m == nil || m.cancel == nil {
		return
	}
	m.beginStop(ctx)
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
	if !m.waitReplyWrites(ctx, ctx) {
		m.logger.Warn("session relay lines, acknowledgements or role receipts still out at shutdown")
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
		var expired bool
		release := func() {}
		for {
			if lost {
				ownershipChanged = true
				m.stopAll(relayCancelTermEnded)
			}
			var changed bool
			changed, lost, owned, gain, expired = m.takeOwnershipState()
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
			m.gain, m.gaining, m.gainExpired = gain, true, expired
			entries, err := m.sessions.List()
			if err != nil {
				m.logger.Warn("session relays could not list the session cache", slog.String("error", err.Error()))
			}
			for _, entry := range entries {
				if _, ok := events[entry.SessionID]; !ok && (entry.Delivery == session.DeliveryConsumer || m.relays[entry.SessionID] != nil) {
					events[entry.SessionID] = relayNotice{}
				}
			}
			m.termLook = m.delivery.lookAtMoves()
			release = m.looks.holdCalls()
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
		release()
		m.listed, m.termLook, m.gain, m.gaining, m.gainExpired = nil, nil, nil, false, false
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
			ended = m.stopRunLocked(sessionID, run, why)
		}
		delete(m.proofs, sessionID)
		delete(m.heldAnswers, sessionID)
		m.framesMu.Unlock()
		if run != nil {
			m.endReturnedRefusals(run, ended)
			m.endRelayOf(run, ended)
		}
		m.consumerCounts().clear(sessionID)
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
	epochChanged, endDoubted := false, false
	if run != nil && err == nil {
		endDoubted = entry.EndDoubt != "" && entry.EndDoubt != run.entry.EndDoubt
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
	if m.beforeApplyLock != nil {
		m.beforeApplyLock(sessionID, event)
	}
	m.framesMu.Lock()
	receiver := m.receiptReceiver(sessionID)
	if proofs := m.proofs[sessionID]; event&relayRestart != 0 && proofs != nil && proofs.receiver != receiver {
		delete(m.proofs, sessionID)
	}
	if run != nil {
		m.receiverSeenLocked(run.relay, receiver)
	}
	m.framesMu.Unlock()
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
		if endDoubted {
			m.lookAtEnd(run)
		}
		if !run.wake(notice.woke) && run.owes(notice.woke) {
			m.start(sessionID, entry, revision, run, cause, runReplacedReturning)
		}
	}
	if started := m.relays[sessionID]; started != nil && started != run {
		m.framesMu.Lock()
		m.receiverSeenLocked(started.relay, m.receiptReceiver(sessionID))
		m.framesMu.Unlock()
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
		m.framesMu.Lock()
		ended := m.stopRunLocked(sessionID, run, reason)
		m.framesMu.Unlock()
		m.endReturnedRefusals(run, ended)
		m.consumerCounts().clear(sessionID)
		m.endRelayOf(run, ended)
	}
	m.repositoryGapsMu.Lock()
	clear(m.repositoryGaps)
	clear(m.givenBack)
	m.repositoryGapsMu.Unlock()
	observeStopAll(reason)
}

func (m *sessionRelays) stopRunLocked(sessionID string, run *relayRun, reason relayCancelReason) relayCancelReason {
	if reason.disowns() {
		run.disowned = true
	}
	ended := run.stop(m.ctx, reason)
	delete(m.relays, sessionID)
	m.stopped[sessionID] = run
	return ended
}

func (m *sessionRelays) disown(run *relayRun) {
	m.framesMu.Lock()
	run.disowned = true
	m.framesMu.Unlock()
}

func (m *sessionRelays) pruneStopped() {
	for sessionID, run := range m.stopped {
		if run.ended() && !m.mayMeetOwnRequest(run) {
			delete(m.stopped, sessionID)
		}
	}
}

// mayMeetOwnRequest says whether a pull request that nobody took back can still wait on the session's
// consumer. A run that could not take its own back notes until when (handOver), and so does a restart
// that keeps the consumer while the session's side is not known, for a request that can also be another
// listener's. Each later run of the session takes the note over (start), and only a restart that worked
// while the side was known ends it.
func (m *sessionRelays) mayMeetOwnRequest(run *relayRun) bool {
	return m.clk().Now().Before(run.requestLeft)
}

func (m *sessionRelays) takeOwnershipState() (changed, lost, owned bool, evidence *bindEvidence, expired bool) {
	m.eventsMu.Lock()
	defer m.eventsMu.Unlock()
	changed, lost = m.ownershipChanged, m.ownershipLost
	m.ownershipChanged, m.ownershipLost = false, false
	return changed, lost, m.owned.Load(), m.ownedBind, m.ownedExpired
}

func (m *sessionRelays) wantedInPass(sessionID string) (bool, relayCancelReason, uint64) {
	if !m.passOwned {
		return false, relayCancelTermEnded, 0
	}
	return m.wanted(sessionID)
}

func (m *sessionRelays) relaysEntry(entry session.SessionEntry) bool {
	return entry.Delivery == session.DeliveryConsumer && entry.MachineID == m.machineID
}

func (m *sessionRelays) wanted(sessionID string) (ours bool, why relayCancelReason, revision uint64) {
	return m.wantedBy(sessionID, m.sessions.GetRevision)
}

func (m *sessionRelays) wantedInOrder(sessionID string) (ours bool, why relayCancelReason, order uint64) {
	return m.wantedBy(sessionID, m.sessions.GetOrdered)
}

func (m *sessionRelays) wantedBy(sessionID string, get func(string) (session.SessionEntry, uint64, error)) (bool, relayCancelReason, uint64) {
	if !m.owned.Load() {
		return false, relayCancelTermEnded, 0
	}
	if m.delivery.configuredNoGrant() {
		return false, relayCancelNotOurs, 0
	}
	if m.wantedRead != nil {
		return m.wantedRead(sessionID)
	}
	entry, place, err := get(sessionID)
	if err != nil {
		return false, relayCancelSessionGone, place
	}
	if !m.relaysEntry(entry) {
		return false, relayCancelNotOurs, place
	}
	if m.delivery.lastSide(sessionID, nil).Side == sessionpath.NotOld {
		return false, relayCancelPathElsewhere, place
	}
	return true, relayCancelUnknown, place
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
	run := &relayRun{sessionID: sessionID, entry: entry, entryRevision: revision, id: nuid.Next(), cancel: cancel, done: make(chan struct{}), resume: make(chan uint64, 1), replied: make(chan struct{}, 1), listed: m.listed[sessionID], termLook: m.termLook, listedAt: m.listedAt, listAsked: m.listAsked, gain: m.gain, gained: m.gainExpired, startID: m.runStarts}
	m.framesMu.Lock()
	run.receiptBinding = m.receiptBinding
	m.framesMu.Unlock()
	if run.listed != nil {
		run.releaseCalls = m.looks.holdCalls()
	}
	record, joined := m.relayFor(sessionID, previous, run, cause)
	if joined {
		m.log.runReplaced(sessionID, record.id, run.id, replaced)
	}
	ctx = withRunOrigin(ctx, record, run)
	observeRunStart(ctx, sessionID, run.done)
	m.relays[sessionID] = run
	m.runs.Go(func() {
		defer close(run.done)
		defer run.dropList()
		if before != nil {
			<-before.done
			run.requestLeft, run.gained = before.requestLeft, run.gained || before.gained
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
	defer m.relayReturned(ctx, run)
	if wait := m.restartWaitLeft(); wait > 0 {
		m.logger.LogEvent(slog.LevelDebug, "session relay waits out a former holder's settle or a standby mark before it restarts the session's consumer",
			slog.String("session_id", run.sessionID), slog.String("wait", wait.String()))
		for ; wait > 0; wait = m.restartWaitLeft() {
			if clock.Real().Sleep(ctx, min(wait, settlePoll)) != nil {
				return run.endCause(ctx)
			}
		}
	}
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

func (m *sessionRelays) restartWaitLeft() time.Duration {
	if m.restartWait == nil {
		return 0
	}
	return m.restartWait()
}

func (m *sessionRelays) relayReturned(ctx context.Context, run *relayRun) {
	if run.lost != nil {
		if ctx.Err() != nil {
			m.handOver(run, run.lost, run.endCause(ctx))
		} else {
			m.forget(run, relayForgetPullEnd)
			run.lost.Stop()
		}
		run.lost = nil
	}
	if relayCancelledFor(ctx) == relayCancelListenerStopping {
		m.settleProbeBeforeRewind(ctx, run)
	}
	m.forget(run, relayForgetPause)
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
// The restart that follows a pull of the run that itself ended (relayRun.lost), a pull that an
// earlier run of the session could not take back (mayMeetOwnRequest), or the gain of a receive
// term whose lease was taken from an expired record (relayRun.gained, until a restart works), keeps
// the consumer only when the server reports no waiting pull request for it
// (bus.SessionConsumers.RestartAtFloorDroppingRequests), and otherwise creates it again at its
// floor: a pull lost with its connection, this pod's or a lost node's, can leave the server a
// request that the old connection's subscription reaches until the server reads that connection's
// close, which nothing on the client can take away, and a consumer kept with that request waiting
// would hand it the next message stored. So that gain's list keeps no consumer a request waited on.
//
// A restart that read the floor and then failed, its delete or its create, leaves the consumer's
// start pending (bus.SessionConsumers.RestartAtFloor): the retry creates a consumer it finds
// missing at that start rather than pausing, and so does a registration's create meanwhile, so no
// restart loses the session's position. A create that was lost leaves its start pending as well
// (bus.SessionConsumers.CreateUnderWay). A restart whose create landed and that gives the relay no
// start leaves that create with the relay (relayLooks), for its next start. A consumer missing with
// no start pending was never created, was removed after its inactive threshold, or was deleted by
// another listener's restart, which creates it again: the relay looks again (lookAgain) and pauses
// until the next registration only once the consumer has been missing for relayMissingBound. While a
// create of it is unanswered (bus.SessionConsumers.CreateUnderWay), the relay looks without that
// bound, and a consumer that it finds is used only where it starts no later than that create.
//
// Between its delete and its create the restart asks owedSince for the start that a registration
// made meanwhile was promised, and creates the consumer no later than that. It asks too where it
// finds a consumer after a create that brought no answer, since a registration can have been answered
// an earlier start than the consumer's while that create was under way (startNoLater).
//
// While it is not known which path serves the session, the restart changes nothing and pulls from the
// consumer as it stands. It waits where that consumer lacks a stored topic: the place that a pull
// confirms would pass the messages of that topic, and no later filter brings them back.
//
// The restart reads the session's stored topics from the bucket under the session's lock, as an
// unsubscribe reads them before it writes the filter, and a registration holds that lock from the
// filter it sets, on the plan it is about to store, through that plan's write (registerPass): so
// the restart never reads the row between a registration's filter and that registration's write,
// and the filter it writes is the row as the bucket held it when it read it under that lock. The
// lock orders only this listener's calls, so the write is fenced on the row it was built from
// against a registration made on another listener (storedFilter, settleFilter). The restart takes
// its mark (sessionDelivery.mark) first, under the lock, and records it (relayRun.restartedAt) before
// it releases that lock, once it has a consumer with a settled filter, also where the read of the
// stream then refuses the start. A registration takes its own mark under the
// same lock (sessionDelivery.consumerFor), so one that takes the lock after the restart has a
// later mark, and the loop that hears it already reads this restart's mark: a new epoch it
// registered restarts the run (relayRun.restartedBefore). Recorded after the release instead, the
// mark could still be missing when the loop hears a registration that took the lock in between; on
// the run's first restart that registration's new epoch would then only wake the run, and the
// restart's pull would drop the wake (relayRun.dropWake).
// Each branch starts its call budget (relayRestartCallBudget) on the relay's clock after taking
// the session's lock. The check of the filter that it wrote runs in what is left of that budget and gets
// no more: after a restart that failed, the old filter of a consumer tells the next one to begin at the
// floor, and a correction would hide that a waiting pull request has passed a message.
// The pull it starts is not one of those calls: it lasts as long as the run, so
// it is started under the run's context, ctx, which only the run's end ends. A pull of a run that
// has ended sends nothing (bus.SessionConsumers.Pull), and the restart returns relayEnded
// (restartFailed); a pull started after the budget ran out, which a settle whose read of the
// interest row outlived the budget lets the restart reach (fenceFilterWrite leaves that filter
// unjudged), still pulls, rather than waiting out a retry backoff on a hub that is only slow.
//
// Just before its RestartAtFloor the restart checks that this task's receive term is current, and
// sends that call and the settle of its filter on a context held to the term (termContext, whose
// doc has the rule). Its pull starts only while the term is still current, by the same bound
// (pullBound): a term that was cleared or ended, or a lease that another pod may hold, leaves the
// consumer to the pod that takes the lease next. Whether the term was over before the
// RestartAtFloor, during it, or during the settle after it, the restart sends no further call,
// starts no pull, and answers relayRetry, so the relay tries again after its retry wait while the
// session is still this listener's, and the term's clear stops it meanwhile. A call it had already
// sent can still land (termContext).
//
// The first restart of a run the burst of gaining the receive term started has the session's
// consumer as that burst listed it (relayRun.listed): when the restart would keep it unchanged
// (bus.SessionConsumers.KeepListed, sent on the term's context as RestartAtFloor is), the relay
// takes no turn and sends no consumer call before it pulls, and its mark is the one taken before
// that list (relayRun.listedAt), recorded before the release as well. It asks which path serves the
// session of one look at the records of moves that all runs of the burst share (relayRun.termLook),
// since a read for each session at once would fill the server's queue of API calls. It waits for the
// look before it takes the session's lock, and asks anew where the lock came more than
// sideAnswerHolds after it asked. Where a call of this listener on the session's consumer ended
// since the list began, the relay reads the consumer once more before it starts, for the facts of
// its start alone: the call can have made the consumer again. No answer of that read ends or delays
// the start by another restart, which would have a message sent again that another listener's
// session works on. The check after a pause still compares with the listed consumer
// (probeIncarnationMatches), so it is that check which restarts the relay where the consumer was
// made again.
//
// The observation build holds the restart at relay-before-restart, before the start call and
// before it takes a turn or the session's lock, and at relay-after-restart-before-pull, once the
// start and its filter's settling are done and the lock is released, before the pull; each waits
// on the run's context, and a run cancelled while one held it returns relayEnded. Every other
// build passes both at once.
//
// A relay's restart whose consumer call gets no answer still drops the kept registration, so the
// session's next heartbeat takes the full path and is refused while the hub stays silent.
func (m *sessionRelays) restart(ctx context.Context, run *relayRun) (bus.SessionConsumerStart, *bus.SessionPull, relayOutcome) {
	sessionID := run.sessionID
	if observeRelayBeforeRestart(ctx, sessionID) && ctx.Err() != nil {
		return bus.SessionConsumerStart{}, nil, relayEnded
	}
	if run.listed != nil && (run.listAsked.Before(run.requestLeft) || (run.listed.NumWaiting != 0 && run.gained)) {
		run.dropList()
	}
	var newLoss bool
	if listed := run.listed; listed != nil {
		asked := m.clk().Now()
		if m.delivery.sideAtTerm(ctx, run.termLook, sessionID) == sessionpath.NotOld {
			return bus.SessionConsumerStart{}, nil, relayEnded
		}
		run.attemptedAt.Store(run.listedAt)
		unlock := m.delivery.locks.lock(sessionID)
		called := m.looks.callEnded(sessionID)
		run.dropList()
		run.relock(m.clk().Now())
		callCtx, cancel := clock.WithShownTimeout(m.clk(), ctx, relayRestartCallBudget())
		defer cancel()
		locked := bus.WithLockHeld(callCtx)
		filter, _, read, err := m.storedFilter(locked, sessionID)
		if err != nil || read != rebuildStored {
			unlock()
			return m.storedFilterFailed(run, read, err)
		}
		keepCtx, stopKeep, current := m.termContext(locked)
		if !current {
			unlock()
			m.logger.Info("session relay did not restart the session's consumer: this pod's receive term is over, or another pod may hold the machine's lease; it tries again after its retry wait while the session is still this listener's",
				slog.String("session_id", sessionID))
			return bus.SessionConsumerStart{}, nil, relayRetry
		}
		defer stopKeep()
		start, kept, err := m.delivery.consumers.KeepListed(keepCtx, sessionID, filter, listed)
		if cutByTerm(err, keepCtx, callCtx) {
			unlock()
			m.logger.Info("session relay restart cut off: this pod's receive term ended, or another pod may hold the machine's lease, before the restart was over; a call it had already sent can still land, and it tries again after its retry wait while the session is still this listener's",
				slog.String("session_id", sessionID), slog.String("error", err.Error()))
			return bus.SessionConsumerStart{}, nil, relayRetry
		}
		kept = kept && m.clk().Now().Sub(asked) <= sideAnswerHolds
		var publish func()
		if err == nil && kept {
			run.restarted(run.listedAt, start, filter)
			known := true
			if called {
				reading, cancelRead := clock.WithShownTimeout(m.clk(), locked, storeRequestWaitOr(relayFactReadMost))
				start, known = m.delivery.consumers.OnTheConsumerNow(reading, start)
				cancelRead()
			}
			if known {
				m.looked(ctx, run, start, nil)
			}
			start, publish = m.recordRelayStart(run, start)
		}
		unlock()
		if err == nil && kept {
			publish()
			if observeRelayAfterRestart(ctx, sessionID, observedBoundaryOf(start, true)) && ctx.Err() != nil {
				return bus.SessionConsumerStart{}, nil, relayEnded
			}
			var pull *bus.SessionPull
			if pull, err = m.delivery.consumers.Pull(ctx, sessionID, start.Name, m.pullBound); err == nil {
				run.dropWake()
				return start, pull, relayRetry
			}
			newLoss = errors.Is(err, bus.ErrSessionConsumerNotFound) && m.consumerCounts().foundNone(ctx, sessionID)
		}
		if err != nil {
			return m.restartFailed(ctx, run, err, newLoss)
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
	if m.delivery.inFlight(sessionID) == nil {
		if m.delivery.consumers.CreateUnderWay(sessionID) && m.delivery.askSide(ctx, sessionID, nil).Side == sessionpath.NotOld {
			return bus.SessionConsumerStart{}, nil, relayEnded
		}
		settled, err := m.createSettled(ctx, run)
		switch {
		case err != nil:
			return m.restartFailed(ctx, run, err, false)
		case !settled && m.lookAgain(ctx, run, m.consumerCounts().foundNone(ctx, sessionID)):
			return bus.SessionConsumerStart{}, nil, relayMissing
		case !settled:
			return bus.SessionConsumerStart{}, nil, relayEnded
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
	side := m.delivery.askSide(locked, sessionID, nil).Side
	if side == sessionpath.NotOld {
		unlock()
		return bus.SessionConsumerStart{}, nil, relayEnded
	}
	filter, revision, read, err := m.storedFilter(locked, sessionID)
	if err != nil || read != rebuildStored {
		unlock()
		return m.storedFilterFailed(run, read, err)
	}
	restartCtx, stopRestart, current := m.termContext(locked)
	if !current {
		unlock()
		m.logger.Info("session relay did not restart the session's consumer: this pod's receive term is over, or another pod may hold the machine's lease; it tries again after its retry wait while the session is still this listener's",
			slog.String("session_id", sessionID))
		return bus.SessionConsumerStart{}, nil, relayRetry
	}
	defer stopRestart()
	var start bus.SessionConsumerStart
	serves := true
	switch {
	case side == sessionpath.NotKnown:
		start, serves, err = m.delivery.consumers.Standing(locked, sessionID, filter)
	case run.unfollowed:
		start, err = m.delivery.consumers.RestartAtFloorDroppingUnfollowed(restartCtx, sessionID, filter)
	case run.lost != nil || !run.missingUntil.IsZero() || m.mayMeetOwnRequest(run) || run.gained:
		start, err = m.delivery.consumers.RestartAtFloorDroppingRequests(restartCtx, sessionID, filter)
	default:
		start, err = m.delivery.consumers.RestartAtFloor(restartCtx, sessionID, filter)
	}
	if cutByTerm(err, restartCtx, callCtx) {
		unlock()
		m.logger.Info("session relay restart cut off: this pod's receive term ended, or another pod may hold the machine's lease, before the restart was over; a call it had already sent can still land, and it tries again after its retry wait while the session is still this listener's",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
		return bus.SessionConsumerStart{}, nil, relayRetry
	}
	newLoss = m.looked(ctx, run, start, err)
	m.delivery.noteLostTopics(locked, sessionID, start.Steps, filter, filter)
	if err == nil && !serves {
		unlock()
		m.logger.Info(relayLacksATopic, slog.String("session_id", sessionID), slog.String("consumer", start.Name), slog.Any("filter", filter))
		return bus.SessionConsumerStart{}, nil, relayRetry
	}
	mayWait := !run.missingUntil.IsZero() || run.lost != nil && run.lost.MayLeaveRequest()
	if err == nil {
		run.missingUntil = time.Time{}
	}
	var unconfirmed *bus.UnconfirmedCreateError
	made := start
	if errors.As(err, &unconfirmed) {
		made = unconfirmed.Start
	}
	if made.Clamped {
		run.clamped = &clampedStart{made: made.CreatedAt}
	}
	if made.Created || err != nil && !consumerCallAnswered(err) {
		m.delivery.registrations.mark(sessionID)
	}
	var holds bool
	var settleLost error
	if side == sessionpath.Old && (err == nil || !consumerCallAnswered(err)) {
		holds, settleLost = m.settleFilter(restartCtx, sessionID, revision)
	}
	var publish func()
	var refused bool
	if err == nil && settleLost == nil && !holds {
		if side == sessionpath.NotKnown {
			run.goesOn(at, start, filter)
			if mayWait {
				run.requestLeft = m.clk().Now().Add(m.delivery.consumers.PullExpires())
			}
		} else {
			run.restarted(at, start, filter)
		}
		reading, cancelRead := clock.WithShownTimeout(m.clk(), locked, storeRequestWaitOr(relayFactReadMost))
		start, err = m.cfg.client.OnItsStream(reading, start)
		cancelRead()
		if refused = err != nil; !refused {
			start, publish = m.recordRelayStart(run, start)
		}
	}
	unlock()
	if refused && ctx.Err() == nil {
		m.stopLost(run)
		run.dropWake()
	}
	switch {
	case err == nil && (settleLost != nil || holds):
		if settleLost != nil {
			return bus.SessionConsumerStart{}, nil, m.connectionLost(run, "settle the session's filter", settleLost, true)
		}
		return bus.SessionConsumerStart{}, nil, relayRetry
	case err == nil:
		publish()
		if observeRelayAfterRestart(ctx, sessionID, observedBoundaryOf(start, false)) && ctx.Err() != nil {
			return bus.SessionConsumerStart{}, nil, relayEnded
		}
		var pull *bus.SessionPull
		if pull, err = m.delivery.consumers.Pull(ctx, sessionID, start.Name, m.pullBound, bus.PullRequeued(start.Requeued)); err == nil {
			run.dropWake()
			return start, pull, relayRetry
		}
		newLoss = errors.Is(err, bus.ErrSessionConsumerNotFound) && m.consumerCounts().foundNone(ctx, sessionID)
	}
	return m.restartFailed(ctx, run, err, newLoss)
}

func (m *sessionRelays) createSettled(ctx context.Context, run *relayRun) (settled bool, refused error) {
	consumers := m.delivery.consumers
	if !consumers.CreateUnderWay(run.sessionID) {
		return true, nil
	}
	run.attemptedAt.Store(m.delivery.mark())
	if run.missingUntil.IsZero() {
		return false, nil
	}
	unlock := m.delivery.locks.lock(run.sessionID)
	defer unlock()
	look, cancel := clock.WithShownTimeout(m.clk(), ctx, relayCreateLookWait)
	defer cancel()
	info, err := consumers.Info(bus.WithLockHeld(look), run.sessionID)
	if consumerGrantRefused(err) {
		return false, err
	}
	if start, underWay := consumers.StartUnderWay(run.sessionID); underWay {
		return err == nil && info.Config.OptStartSeq <= start.StartSeq, nil
	}
	if errors.Is(err, bus.ErrSessionConsumerNotFound) {
		m.looked(ctx, run, bus.SessionConsumerStart{Steps: []bus.SessionConsumerStep{{Kind: bus.ConsumerMissing, Open: true}}}, nil)
	}
	return true, nil
}

func (m *sessionRelays) owedSince(ctx context.Context, sessionID string, read bus.ConsumerRead) (uint64, error) {
	entry, err := m.sessions.RefreshFromLeader(ctx, sessionID)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return m.delivery.ofStay(sessionID, entry).OwedSince(read), nil
}

func (m *sessionRelays) consumerStands(ctx context.Context, run *relayRun, start bus.SessionConsumerStart) *standingConsumer {
	standing := &standingConsumer{start: start}
	standing.ctx, standing.lost = context.WithCancel(ctx)
	run.standingMu.Lock()
	defer run.standingMu.Unlock()
	run.standing = standing
	m.beginLookLocked(run, start.Unsettled)
	return standing
}

func (m *sessionRelays) lookAtEnd(run *relayRun) {
	run.standingMu.Lock()
	defer run.standingMu.Unlock()
	run.lookOwed = true
	m.beginLookLocked(run, false)
}

func (m *sessionRelays) beginLookLocked(run *relayRun, unsettled bool) {
	standing := run.standing
	if standing == nil || standing.looking || !unsettled && !run.lookOwed {
		return
	}
	standing.looking = true
	if !unsettled {
		run.lookOwed = false
	}
	m.runs.Go(func() { m.settleEnd(run, standing, unsettled) })
}

func (m *sessionRelays) settleEnd(run *relayRun, standing *standingConsumer, unsettled bool) {
	start := standing.start
	for {
		if unsettled && m.clk().Sleep(standing.ctx, relaySettleEvery) != nil {
			return
		}
		call, cancel := clock.WithShownTimeout(m.clk(), standing.ctx, relayRestartCallBudget())
		gone, doubt, err := m.delivery.consumers.SettleEnd(call, run.sessionID, start, standing.handed.Load())
		if gone && m.delivery.askSide(call, run.sessionID, nil).Side == sessionpath.NotKnown {
			gone, doubt = false, true
		}
		cancel()
		switch {
		case standing.ctx.Err() != nil:
			return
		case err != nil:
			m.logger.Warn("session relay could not ask whether the stream lost messages; retrying",
				slog.String("session_id", run.sessionID), slog.String("error", err.Error()))
		case gone:
			m.logger.Warn("session relay restarts the session's consumer: the stream lost messages that the consumer was past",
				slog.String("session_id", run.sessionID), slog.Uint64("consumer_start", start.StartSeq), slog.Uint64("delivered", start.PriorDelivered))
			standing.lost()
			return
		}
		unsettled = doubt
		if !unsettled && !run.goesOnLooking(standing) {
			return
		}
	}
}

func (m *sessionRelays) recordLastFloor(ctx context.Context, sessionID string, start bus.SessionConsumerStart) {
	if start.Created || start.StartSeq == 0 {
		return
	}
	termCtx, stop, current := m.termContext(ctx)
	if !current {
		return
	}
	defer stop()
	for {
		err := m.delivery.consumers.RecordLastFloor(termCtx, sessionID, start.Name, start.StartSeq-1, start.StreamID)
		if err == nil {
			return
		}
		if lostConnection(err) != nil && !cutByTerm(err, termCtx, ctx) {
			m.logger.Info("session relay waits for its NATS connection to record the consumer's last floor",
				slog.String("session_id", sessionID), slog.String("consumer", start.Name), slog.String("error", err.Error()))
			if bus.Reconnected(termCtx, err) {
				continue
			}
		}
		if cutByTerm(err, termCtx, ctx) {
			return
		}
		m.logger.Warn("session relay could not record the consumer's last floor; its record's start stands",
			slog.String("session_id", sessionID), slog.String("consumer", start.Name), slog.String("error", err.Error()))
		return
	}
}

func relayRestartCallBudget() time.Duration {
	return storeRequestWaitOr(sessionConsumerCallTimeout)
}

const relayFactReadMost = time.Second

func (r *relayRun) restarted(at uint64, start bus.SessionConsumerStart, filter []string) {
	r.requestLeft, r.unfollowed, r.gained = time.Time{}, false, false
	r.goesOn(at, start, filter)
}

func (r *relayRun) goesOn(at uint64, start bus.SessionConsumerStart, filter []string) {
	r.restartedAt.Store(at)
	r.consumerName, r.consumerCreated, r.filter = start.Name, start.CreatedAt, filter
}

func (m *sessionRelays) stopLost(run *relayRun) {
	if run.lost == nil {
		return
	}
	m.forget(run, relayForgetPullEnd)
	run.lost.Stop()
	run.lost = nil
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

func (r *relayRun) dropList() {
	r.listed = nil
	if r.releaseCalls != nil {
		r.releaseCalls()
	}
}

func (m *sessionRelays) looked(ctx context.Context, run *relayRun, start bus.SessionConsumerStart, err error) (newLoss bool) {
	look := consumerLook{by: lookRestart, steps: start.Steps, start: start, runID: run.id}
	look.findsNothing = ctx.Err() != nil && relayCancelledFor(ctx) != relayCancelNewEpoch
	if run.relay != nil {
		look.relay = run.relay.looks
	}
	var unconfirmed *bus.UnconfirmedCreateError
	switch {
	case errors.As(err, &unconfirmed):
		look.start = unconfirmed.Start
	case err != nil:
		look.start = bus.SessionConsumerStart{}
		look.pauses = errors.Is(err, bus.ErrSessionConsumerNotFound) && !errors.Is(err, bus.ErrSessionConsumerUnsettled)
	}
	m.looks.look(run.sessionID, look)
	if look.findsNothing {
		return false
	}
	switch look.ends() {
	case lookEndsWithNone:
		return m.consumerCounts().foundNone(ctx, run.sessionID)
	case lookEndsWithOne:
		m.consumerCounts().clear(run.sessionID)
	}
	return false
}

func (m *sessionRelays) restartFailed(ctx context.Context, run *relayRun, err error, newLoss bool) (bus.SessionConsumerStart, *bus.SessionPull, relayOutcome) {
	sessionID := run.sessionID
	switch {
	case ctx.Err() != nil:
		return bus.SessionConsumerStart{}, nil, relayEnded
	case errors.Is(err, bus.ErrSessionConsumerBound):
		m.logger.Info("session relay started no pull of the session's consumer: this pod's receive term is over, or another pod may hold the machine's lease; it tries again after its retry wait while the session is still this listener's",
			slog.String("session_id", sessionID))
		return bus.SessionConsumerStart{}, nil, relayRetry
	case errors.Is(err, bus.ErrSessionConsumerNotFound) || errors.Is(err, bus.ErrSessionConsumerCreating) || errors.Is(err, bus.ErrNoSessionConsumerName):
		if !errors.Is(err, bus.ErrNoSessionConsumerName) && m.lookAgain(ctx, run, newLoss) {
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

func firstCreateLook(sessionID string) time.Duration {
	spread := fnv.New64a()
	_, _ = spread.Write([]byte(sessionID))
	return relayCreateLookFirst + time.Duration(spread.Sum64()%uint64(relayCreateLookFirst/2))
}

func nextConsumerLook(wait time.Duration) time.Duration { return min(2*wait, relayRetryMax) }

func (m *sessionRelays) lookAgain(ctx context.Context, run *relayRun, newLoss bool) bool {
	now := m.clk().Now()
	if ctx.Err() != nil {
		return false
	}
	m.delivery.registrations.mark(run.sessionID)
	if m.delivery.consumers.CreateUnderWay(run.sessionID) {
		if run.missingUntil.IsZero() {
			run.missingUntil, run.missingWait = now.Add(relayMissingBound), firstCreateLook(run.sessionID)
			m.logger.Info("session relay waits for the session's consumer: its create brought no answer, so the relay looks until the server has made it",
				slog.String("session_id", run.sessionID))
		} else {
			run.missingWait = nextConsumerLook(run.missingWait)
		}
		return true
	}
	if newLoss || run.missingUntil.IsZero() {
		run.missingUntil, run.missingWait = now.Add(relayMissingBound), relayRetryFirst
		m.logger.Info("session relay found no consumer for the session; it looks again before it pauses",
			slog.String("session_id", run.sessionID), slog.String("bound", relayMissingBound.String()))
	} else {
		run.missingWait = nextConsumerLook(run.missingWait)
	}
	left := run.missingUntil.Sub(now)
	run.missingWait = min(run.missingWait, left)
	return left > 0
}

const (
	consumerRestartRedeliver = "redeliver"
	consumerRestartLost      = "lost"
	consumerRestartRepair    = "repair"
)

const (
	sessionsWithoutConsumerMetric = "envoy_sessions_without_consumer"
	consumerMissingMetric         = "envoy_session_consumer_missing_total"
	consumerRestartsMetric        = "envoy_session_consumer_restarts_total"
)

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
			"Sessions whose relay on this listener found no consumer and that have not had one since: no registration or repair has given them one, no later restart of the relay has found or made one, and their relay has not left this listener"),
		missing: met.NewFixedCounter(consumerMissingMetric,
			"Restarts of a session's relay on this listener that found no consumer for the session, one for each time it went missing"),
		restarts: met.NewFixedCounter(consumerRestartsMetric,
			"Restarts of a session's consumer: how often this listener, while it relayed the session, found another consumer there than it last found, by reason: redeliver (its relay's restart replaced one with messages awaiting an acknowledgement), lost (its relay or its registration found none), repair (its repair after a registration or a delete made the consumer the entry promised, or a registration made again one that started later than the session asks), other",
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

func (c *sessionConsumerCounts) clear(sessionID string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, lacked := c.lacking[sessionID]; !lacked {
		return
	}
	delete(c.lacking, sessionID)
	c.without.Set(float64(len(c.lacking)))
}

func (c *sessionConsumerCounts) restarted(reason string) {
	if c != nil {
		c.restarts.Inc(reason)
	}
}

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
	for _, token := range framesInSendOrder(run.outstanding) {
		if held := run.outstanding[token]; held != frame {
			delete(run.outstanding, token)
			m.forgetFrameLocked(token, held)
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
		m.forgetFrameLocked(token, held)
	}
	run.outstanding = nil
	run.unanswered = nil
	run.probe, run.settling = nil, frame.probeReply == bus.RelayReplyDone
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

func (m *sessionRelays) probeIncarnationMatches(ctx context.Context, run *relayRun, frame *relayFrame) (*jetstream.ConsumerInfo, *bus.StreamValue, probeIncarnation) {
	if run.consumerCreated.IsZero() {
		return nil, nil, probeMismatch
	}
	if m.probeIncarnationRead != nil {
		return m.probeIncarnationRead(ctx, run, frame)
	}
	unread := func(read string, err error) (*jetstream.ConsumerInfo, *bus.StreamValue, probeIncarnation) {
		m.logger.Warn("session relay could not read whether the delivery of the frame it paused on still stands",
			slog.String("session_id", run.sessionID), slog.String("read", read), slog.String("error", err.Error()))
		return nil, nil, probeUnknown
	}
	read, of := m.delivery.consumers.Info, run.sessionID
	if m.ctx.Err() != nil {
		read, of = m.delivery.consumers.InfoByName, run.consumerName
	}
	info, err := read(ctx, of)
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
	exact, err := bus.ReadExactValue(ctx, bus.JetStreamAPI{Requests: m.cfg.client.APIRequester()}, bus.Stream, frame.streamSeq)
	stored := &exact.Value
	switch {
	case errors.Is(err, bus.ErrNoMessage), errors.Is(err, bus.ErrWrongSequence):
		return nil, nil, probeMismatch
	case err != nil && !errors.Is(err, bus.ErrBrokenHeader):
		return unread("message", err)
	case stored.Subject != frame.subject || !stored.StoredAt.Equal(frame.storedAt):
		return nil, nil, probeMismatch
	}
	return info, stored, probeMatches
}

func (m *sessionRelays) logRewind(sessionID string, cause relayRewindCause) {
	m.logger.Info("session relay ends its pause probe and restarts at the ack floor",
		slog.String("session_id", sessionID),
		slog.String("cause", cause.String()))
}

type probeSettlement struct {
	goesOn   bool
	lost     bool
	why      relayCancelReason
	nakUntil time.Time
}

func (m *sessionRelays) settleProbeBeforeRewind(ctx context.Context, run *relayRun) (bool, relayCancelReason) {
	frame, reply, nakUntil := m.retireProbe(run)
	if frame == nil {
		return true, relayCancelUnknown
	}
	settling, end := ctx, func() {}
	if reply == bus.RelayReplyDone {
		settling, end = m.throughStop(ctx)
	}
	settled := make(chan probeSettlement, 1)
	go func() {
		defer end()
		result := m.settleProbe(settling, run, frame, reply, nakUntil)
		m.endSettling(run)
		settled <- result
	}()
	var result probeSettlement
	select {
	case result = <-settled:
	case <-ctx.Done():
		if relayCancelledFor(ctx) == relayCancelListenerStopping {
			m.lines.Go(func() { <-settled })
			return false, relayCancelUnknown
		}
		result = <-settled
	}
	if result.lost {
		return false, run.decideEnd(ctx, result.why)
	}
	return result.goesOn && m.waitProbeRetry(ctx, result.nakUntil), relayCancelUnknown
}

func (m *sessionRelays) settleProbe(ctx context.Context, run *relayRun, frame *relayFrame, reply string, nakUntil time.Time) probeSettlement {
	if !m.waitProbeRetry(ctx, nakUntil) {
		return probeSettlement{}
	}
	if ours, why, _ := m.wanted(run.sessionID); !ours {
		return probeSettlement{lost: true, why: why}
	}
	if reply != bus.RelayReplyDone {
		return probeSettlement{goesOn: true}
	}
	if m.repositories != nil {
		if _, admitted := m.delivery.admissions.of(run.sessionID); !admitted {
			return probeSettlement{goesOn: true}
		}
	}
	sent := false
	receiptSettled := func(ctx context.Context) bool {
		if sent {
			return true
		}
		m.framesMu.Lock()
		owed := m.receiptInFrameLocked(frame)
		m.framesMu.Unlock()
		if owed == nil {
			return true
		}
		var answer string
		answer, nakUntil = m.sendOwedReceipt(ctx, run.sessionID, frame.relay, frame.identity, owed, frame)
		sent = answer == bus.RelayReplyDone
		return sent
	}
	if frame.write != nil && frame.recordedFirst {
		if m.owesRoleReceipt(frame) && !frame.probeFeedTaken && !frame.architectTaken && !frame.architectHeld {
			settled := false
			m.settleMatchingProbe(ctx, run, frame, func(ctx context.Context) { settled = receiptSettled(ctx) })
			if !settled {
				return probeSettlement{goesOn: true, nakUntil: nakUntil}
			}
		}
		m.keepAnswer(frame)
		select {
		case <-frame.write.ended:
		case <-ctx.Done():
			return probeSettlement{}
		}
	}
	m.settleMatchingProbe(ctx, run, frame, func(ctx context.Context) {
		switch {
		case frame.probeFeedTaken:
			nakUntil = m.settleControllerFeedReceipt(ctx, frame)
		case frame.architectTaken:
			nakUntil = m.settleArchitectAcceptance(ctx, frame)
		case frame.architectHeld:
			nakUntil = m.settleArchitectWithheld(ctx, frame)
		case frame.releaseTaken:
			nakUntil = m.settleHistoricalMailTaken(ctx, frame)
		default:
			if receiptSettled(ctx) {
				m.acknowledgeAnswered(frame)
			}
		}
	})
	return probeSettlement{goesOn: true, nakUntil: nakUntil}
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

func (m *sessionRelays) throughStop(ctx context.Context) (context.Context, func()) {
	if ctx.Err() != nil {
		if relayCancelledFor(ctx) == relayCancelListenerStopping {
			return m.stopCtx, func() {}
		}
		return ctx, func() {}
	}
	through, end := context.WithCancelCause(context.WithoutCancel(ctx))
	release := context.AfterFunc(ctx, func() {
		if relayCancelledFor(ctx) == relayCancelListenerStopping {
			context.AfterFunc(m.stopCtx, func() { end(context.Cause(m.stopCtx)) })
			return
		}
		end(context.Cause(ctx))
	})
	return through, func() {
		release()
		end(nil)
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
		m.forgetFrameLocked(token, held)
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
	_, fence, left := m.fencedTerm()
	if left <= 0 {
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
	defer context.AfterFunc(fence, cancel)()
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
	header, _ := nats.DecodeHeadersMsg(stored.Header)
	msg := bus.SessionMessage{Subject: stored.Subject, Header: header, Data: stored.Data,
		StreamSeq: stored.Seq, ConsumerSeq: frame.delivery.Number, StoredAt: stored.StoredAt, Delivered: frame.delivered, SessionAcker: frame.acker}
	held := m.messageHeld(run, frame.streamID, msg.StreamSeq)
	checked, refusal := copyrules.ReadStoredFrame(msg.Subject, msg.Data)
	checked, verdict := m.sourceVerdict(msg, checked, refusal)
	taken := roleFrameResult{}
	if refusal != "" && verdict.source == nil {
		refuseStoredFrame(m.cfg, msg.Subject, msg.Data, refusal)
	}
	if refusal == "" {
		verdict, taken = m.judgeCheckedFrame(callCtx, run.sessionID, frame.streamID, msg, checked, verdict, func() bool {
			return m.reserveProbeTakeover(run, frame)
		}, run)
	}
	if taken.handled {
		if taken.ended {
			m.acknowledged(held)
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
	msg, resolved, err := m.resolveCICopy(callCtx, run, frame.streamID, msg)
	if err != nil {
		m.logger.Warn("session relay could not resolve a CI copy reference; it pauses and sends the frame again",
			slog.String("session_id", run.sessionID), slog.String("subject", msg.Subject),
			slog.Uint64("stream_seq", msg.StreamSeq), slog.String("error", err.Error()))
		return relayPaused, relayCancelUnknown
	}
	if resolved.action != framePass {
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
	deadline, err := m.sendProbe(ctx, callCtx, run, frame, msg, verdict, m.frameBound(fence))
	switch {
	case errors.Is(err, errRelayProbeAnswered):
		return rewind(relayRewindReply)
	case err != nil:
		if errors.Is(err, errOversizeNoticeDeclined) {
			m.retireOversizeFrame(frame, msg, true)
		}
		return rewind(relayRewindSendFailed)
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

var errRelayProbeAnswered = errors.New("the probe's frame was answered before the probe went out")

func (m *sessionRelays) sendProbe(ctx, callCtx context.Context, run *relayRun, frame *relayFrame, msg bus.SessionMessage, verdict frameVerdict, bound bus.ConsumerBound) (time.Time, error) {
	owed := m.owedRepositoryGap(run.sessionID)
	m.framesMu.Lock()
	if frame.answered {
		m.framesMu.Unlock()
		return time.Time{}, errRelayProbeAnswered
	}
	if frame.gapKey != nil && !m.expiryFrameCarries(run.sessionID, *frame.gapKey) {
		frame.gapKey = nil
		frame.gap, frame.gapReason = gapWithoutNotice(frame.gapMark)
		m.gaps.topicGapLeaves(run.sessionID, frame, false)
	}
	notice := owed != "" && owed != frame.gapMark
	frame.gapNew = frame.gapMark == "" && (frame.gapKey != nil || !frame.gap)
	if owed != "" {
		if !frame.gap {
			frame.gap, frame.gapReason = true, bus.RelayGapRepositoryWithheld
		}
		frame.gapMark = owed
	}
	frame.judgedBy = verdict.judgedBy
	frame.sentAt, frame.sentMark, frame.whole.again = m.clk().Now(), m.delivery.mark(), true
	frame.whole.state &^= relayTokenUnsent
	frame.sending++
	run.pausedOn = frame.sentMark
	deadline := frame.sentAt.Add(m.receiptWait)
	m.framesMu.Unlock()
	m.endGiveBacks(run.sessionID, verdict)
	msg.Data = verdict.data(msg.Data)
	whole, err := m.sendFrame(callCtx, run, msg, frame, bound)
	if err != nil {
		m.framesMu.Lock()
		m.unsentLocked(frame.whole)
		m.framesMu.Unlock()
		return time.Time{}, err
	}
	if first := frame.gapKey != nil && !frame.gapLeftOut && !frame.gapTold; notice && !frame.gapOwed || first {
		m.gaps.frameSent(run.sessionID, true)
	}
	frame.gapTold = frame.gapTold || !frame.gapLeftOut
	m.framePublished(frame, whole)
	if owed != "" && !frame.gapOwed {
		m.repositoryGapSent(ctx, run.sessionID, owed)
	}
	return deadline, nil
}

func (m *sessionRelays) notReturned(ctx context.Context, sessionID string, start bus.SessionConsumerStart, came int) int {
	read, cancel := clock.WithShownTimeout(m.clk(), ctx, relayRestartCallBudget())
	defer cancel()
	missing, err := m.delivery.consumers.NotReturned(read, start, came)
	if err != nil && ctx.Err() == nil {
		m.logger.Warn("session relay could not read how many of the unconfirmed messages its restart had the server put back are missing, so it counts each one that did not come",
			slog.String("session_id", sessionID), slog.Int("unconfirmed", start.Requeued), slog.Int("came", came), slog.String("error", err.Error()))
	}
	if err != nil {
		return start.Requeued - came
	}
	return missing
}

type readyFrame struct {
	msg     bus.SessionMessage
	role    string
	verdict frameVerdict
	mail    shownMail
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
	run.pull = pull
	m.expiryPulls(run, pull)
	recordCtx, cancelRecord := clock.WithShownTimeout(m.clk(), ctx, relayRestartCallBudget())
	m.recordLastFloor(recordCtx, sessionID, start)
	cancelRecord()
	m.stopLost(run)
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
		came, err := pull.AwaitRequeued(ctx, start)
		if err == nil && came < start.Requeued && run.requeueRepeats < relayRequeueRepeats {
			missing := start.Requeued
			if came > 0 {
				missing = m.notReturned(ctx, sessionID, start, came)
			}
			if ctx.Err() != nil {
				return relayEnded
			}
			if missing > 0 {
				run.requeueRepeats++
				m.logger.Info("session relay restarts again: not all of the unconfirmed messages its restart had the server put back came",
					slog.String("session_id", sessionID), slog.Int("unconfirmed", start.Requeued), slog.Int("came", came),
					slog.Int("missing", missing), slog.Int("repeat", run.requeueRepeats))
				return relayRewind
			}
		}
	}
	run.requeueRepeats = 0
	notice, front := m.startNotice(run, start)
	gap := notice != nil
	owesFront := func() bool { return m.frontGap(sessionID, streamID, front.position, front.first, nil) }
	if clamped := run.clamped; clamped != nil {
		if !clamped.keyed {
			clamped.key, clamped.keyed = m.clampedKey(sessionID, streamID, start.FirstSeq, clamped.made), true
		}
		owesClamped := func() bool { return clamped.key == nil || !m.gapConfirmed(sessionID, *clamped.key) }
		if owesClamped() {
			gap, notice, owesFront = true, nil, owesClamped
			if clamped.key != nil {
				entry, _ := m.sessions.Get(sessionID)
				notice = &expiryNotice{key: *clamped.key, confirms: entry.ConfirmsGap, front: true}
			}
		}
	}
	var gone *session.ExpiryKey
	if notice != nil {
		gone = &notice.key
	}
	judged := m.judgeExpiryStart(ctx, run, start, gone)
	m.pruneRefusals(run, start)
	m.pruneProofs(run, start)
	pullCtx, cancelPull := context.WithCancel(ctx)
	defer cancelPull()
	_, fence, _ := m.fencedTerm()
	if fence != nil {
		unwatch := context.AfterFunc(fence, cancelPull)
		defer unwatch()
	}
	bound := m.frameBound(fence)
	standing := m.consumerStands(pullCtx, run, start)
	defer run.consumerLeft(standing)
	take := func(msg bus.SessionMessage) (frame readyFrame, shows bool) {
		standing.handed.Store(max(standing.handed.Load(), msg.StreamSeq))
		again := start.HandedOutBefore(msg)
		if start.Requeued > 0 && msg.StreamSeq <= start.PriorDelivered {
			if before, seen := earlier[msg.StreamSeq]; !seen || msg.Delivered <= before {
				earlier[msg.StreamSeq] = msg.Delivered - 1
			}
			msg.Delivered -= earlier[msg.StreamSeq]
		}
		raw := msg
		msg.SessionAcker = termAcker{SessionAcker: raw.SessionAcker, bound: bound}
		held := m.messageHeld(run, streamID, msg.StreamSeq)
		checked, refusal := copyrules.ReadStoredFrame(msg.Subject, msg.Data)
		checked, rules := m.sourceVerdict(msg, checked, refusal)
		mail := m.takeExpiry(run, streamID, msg, checked, rules.reason, again)
		if refusal != "" {
			m.refuse(run, streamID, msg, "", rules.reason, m.acknowledgeWithheld(sessionID, streamID, msg, rules), held)
			return readyFrame{}, false
		}
		if m.answersRepeat(run, held, raw) {
			return readyFrame{}, false
		}
		if lane := m.laneVerdict(ctx, sessionID, msg); lane.action != framePass {
			rules = lane
		}
		verdict, taken := m.judgeCheckedFrame(ctx, sessionID, streamID, msg, checked, rules, nil, run)
		if taken.handled {
			if taken.ended {
				m.acknowledged(held)
				m.endRefusal(sessionID, streamID, msg.StreamSeq, relayRefusalEndKeptLane)
			}
			if taken.left {
				m.framesMu.Lock()
				run.left = append(run.left, raw.SessionAcker)
				m.framesMu.Unlock()
			}
			return readyFrame{}, false
		}
		verdict = lastFrameStep(verdict, msg.Data, m.repositories == nil, sessionID, m.logger)
		switch verdict.action {
		case frameHold:
			return readyFrame{}, false
		case frameGiveBack:
			if err := msg.NakWithDelay(relayNakDelayFor(m.nakDelay, msg.Delivered)); err != nil {
				m.logger.Warn("listener could not give back a frame of a private project it cannot place yet, a message to a role of a private project that the session still holds, or a lane frame it could not read again; the consumer delivers it again once its ack wait has passed",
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
			m.refuse(run, streamID, msg, checked.Role(), verdict.reason, m.acknowledgeWithheld(sessionID, streamID, msg, verdict), held)
			return readyFrame{}, false
		case frameDrop:
			m.endGiveBacks(sessionID, verdict)
			role := checked.Role()
			if verdict.reason == withheldAnotherSessionForm || verdict.reason == withheldSessionList {
				role = ""
			}
			m.refuse(run, streamID, msg, role, verdict.reason, m.acknowledgeWithheld(sessionID, streamID, msg, verdict), held)
			return readyFrame{}, false
		}
		msg, resolved, err := m.resolveCICopy(ctx, run, streamID, msg)
		if err != nil {
			named, nakErr := m.giveBackUnresolvedCopy(run, msg, err)
			if named {
				m.logger.Warn("listener could not resolve a CI copy reference; the consumer will retry it",
					slog.String("session_id", sessionID), slog.String("subject", msg.Subject),
					slog.Uint64("stream_seq", msg.StreamSeq), slog.Any("error", errors.Join(err, nakErr)))
			}
			return readyFrame{}, false
		}
		if resolved.action != framePass {
			acked := m.acknowledgeWithheld(sessionID, streamID, msg, resolved)
			if resolved.source != nil {
				m.refuse(run, streamID, msg, checked.Role(), resolved.reason, acked, held)
			} else if acked {
				m.acknowledged(held)
				m.takenElsewhere(sessionID, streamID, msg.StreamSeq)
			}
			return readyFrame{}, false
		}
		msg.SessionAcker = raw.SessionAcker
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
		if notice != nil && !owesFront() {
			gap, gapReason = gapWithoutNotice(owed)
			notice = nil
		}
		if notice == nil {
			select {
			case ready := <-judged:
				if m.expiryFrameCarries(sessionID, ready.key) {
					notice, owesFront = ready, func() bool { return m.expiryFrameCarries(sessionID, ready.key) }
					gap, gapReason = true, bus.JoinRelayGap(gap, gapReason, bus.RelayGapRetention)
				}
			default:
			}
		}
		if notice != nil && notice.front {
			m.frontFramed(run, notice.key)
		}
		if m.gaps.owesTopicGap(sessionID) {
			gap, gapReason = true, bus.JoinRelayGap(gap, gapReason, bus.RelayGapRetention)
		}
		source := frameSource{role: frame.role, streamID: streamID, judgedBy: frame.verdict.judgedBy}
		gapOwed, err := m.publishFrame(pullCtx, run, frame.msg, source, gap, gapReason, owed, notice, bound)
		if err != nil {
			if ctx.Err() != nil {
				return relayEnded, true
			}
			if errors.Is(err, bus.ErrSessionConsumerBound) || pullCtx.Err() != nil {
				endedByPull = true
				return m.pastTerm(ctx, sessionID, pull), true
			}
			if errors.Is(err, errOversizeNoticeDeclined) {
				return relayEnded, false
			}
			if errors.Is(err, errOversizeNoticeDeferred) {
				named, nakErr := m.giveBackUnresolvedCopy(run, frame.msg, err)
				if named {
					m.logger.Warn("session relay kept an oversized frame pending without a replacement notice",
						slog.String("session_id", sessionID), slog.Uint64("stream_seq", frame.msg.StreamSeq),
						slog.Any("error", errors.Join(err, nakErr)))
				}
				return relayEnded, false
			}
			if errors.Is(err, bus.ErrReconnecting) || errors.Is(err, nats.ErrConnectionClosed) {
				endedByPull = true
			}
			m.logger.Warn("session relay could not publish a frame; restarting at the ack floor", slog.String("session_id", sessionID), slog.String("error", err.Error()))
			return relayRetry, true
		}
		run.sentFrame = true
		if m.afterFrameSent != nil {
			m.afterFrameSent(sessionID, standing.ctx)
		}
		if gapOwed {
			if notice != nil && notice.confirms {
				gap, gapReason = gapWithoutNotice(owed)
				notice = nil
			}
			return relayEnded, false
		}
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
		if standing.ctx.Err() != nil && pullCtx.Err() == nil {
			return relayRewind
		}
		next := standing.ctx
		cancelNext := context.CancelFunc(func() {})
		if deadline, sent, waiting := m.receiptDeadline(run); waiting {
			c := m.clk()
			if !c.Now().Before(deadline) {
				m.readReplies(ctx)
				if deadline, sent, waiting = m.receiptDeadline(run); waiting && !c.Now().Before(deadline) {
					if m.restampAfterStall(run, c.Now()) {
						continue
					}
					if m.rememberProbe(run, sent) {
						return relayPaused
					}
				}
				continue
			}
			next, cancelNext = c.WithDeadline(standing.ctx, deadline)
		}
		msg, err := pull.Next(next)
		cancelNext()
		if err != nil {
			if ctx.Err() != nil {
				return relayEnded
			}
			if errors.Is(err, bus.ErrSessionConsumerBound) || pullCtx.Err() != nil {
				endedByPull = true
				return m.pastTerm(ctx, sessionID, pull)
			}
			if errors.Is(err, context.DeadlineExceeded) || standing.ctx.Err() != nil {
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
		for first.mail.due && m.moreHandedOut(standing.ctx, run, pull, start, len(frames)) {
			msg, err := pull.Next(standing.ctx)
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

type relayHeldPull interface {
	Detach(context.Context) error
	MayLeaveRequest() bool
	Release(context.Context, bus.ConsumerBound) (int, error)
}

func (m *sessionRelays) handOver(run *relayRun, pull relayHeldPull, reason relayCancelReason) {
	sessionID := run.sessionID
	if reason.disowns() {
		m.disown(run)
	}
	if m.handOverBegins != nil {
		m.handOverBegins(sessionID, reason)
	}
	detached := pull.Detach(m.handOverCtx)
	m.readReplies(m.handOverCtx)
	left := m.takeLeft(run)
	dropped := m.endFrames(run)
	var returned int
	var err error
	if reason.disowns() {
		err = detached
	} else {
		returned, err = m.release(sessionID, dropped, left)
		fromPull, pullErr := pull.Release(m.handOverCtx, m.giveBackBound)
		returned += fromPull
		err = errors.Join(err, pullErr)
		if err == nil && returned > 0 {
			err = m.confirmGiveBack()
		}
	}
	if pull.MayLeaveRequest() {
		run.requestLeft = m.clk().Now().Add(m.delivery.consumers.PullExpires())
	}
	whole, failed := relayHandOverLines(reason)
	fields := []slog.Attr{
		slog.String("session_id", sessionID),
		slog.String("relay_machine_id", m.machineID),
		slog.String("reason", reason.String()),
		slog.Int("returned", returned),
	}
	switch {
	case errors.Is(err, bus.ErrSessionConsumerBound):
		m.logger.Info(relayHandOverPastBoundLine, append(fields, slog.String("error", err.Error()))...)
	case err != nil:
		m.logger.Warn(failed, append(fields, slog.String("error", err.Error()))...)
	default:
		m.logger.Info(whole, fields...)
	}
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

func readByNoSession(subject string) bool {
	return strings.HasPrefix(subject, native.SessionListPrefix) || strings.HasPrefix(subject, native.DeadLetterPrefix)
}

func (m *sessionRelays) judgeCheckedFrame(ctx context.Context, sessionID, streamID string, msg bus.SessionMessage, checked copyrules.StoredFrame, rules frameVerdict, reserve func() bool, run *relayRun) (frameVerdict, roleFrameResult) {
	if refusal := checked.Refusal(); refusal != "" {
		return frameDrops(refusal), roleFrameResult{}
	}
	if readByNoSession(msg.Subject) {
		return frameDrops(withheldSessionList), roleFrameResult{}
	}
	formOf, underForm := formSession(msg.Subject)
	if underForm && formOf != sessionID {
		return frameDrops(withheldAnotherSessionForm), roleFrameResult{}
	}
	var deliberateHistory bool
	if addressed, direct := bus.HistoricalDirectMailboxSession(msg.Subject); direct && addressed == sessionID &&
		judgeSource(m.cfg, msg.Subject, bus.KeepOf(msg.Subject, msg.Header).Origin, msg.Data).reason == "" {
		mail, historical, _ := bus.ReadHistoricalDispatchMail(msg.Subject, msg.Data, msg.Header)
		if historical && !mail.Deliberate {
			return m.holdHistoricalRelayMail(ctx, run, sessionID, streamID, msg), roleFrameResult{}
		}
		deliberateHistory = historical && mail.Deliberate
	}
	if rules.action != framePass {
		return rules, roleFrameResult{}
	}
	afterTakeover := m.private != nil && (underForm || strings.HasPrefix(msg.Subject, contracts.AgentTopicPrefix))
	verdict := framePasses()
	if !afterTakeover {
		if verdict = m.withholds(sessionID, streamID, msg, checked); verdict.action != framePass {
			return m.keepWithheldArchitect(ctx, sessionID, streamID, msg, verdict), roleFrameResult{}
		}
	}
	if taken := m.takeOverCheckedFrame(ctx, sessionID, streamID, msg, checked, reserve); taken.handled {
		return verdict, taken
	}
	if afterTakeover {
		if verdict = m.withholds(sessionID, streamID, msg, checked); verdict.unnamedRole {
			verdict = frameGivesBack()
		}
		verdict = m.keepWithheldArchitect(ctx, sessionID, streamID, msg, verdict)
	}
	if verdict.action == framePass {
		if deliberateHistory {
			return markHistoricalRelayMail(verdict, msg.Data), roleFrameResult{}
		}
		if delivery := m.controllerDeliveryFrame(ctx, sessionID, streamID, msg); delivery.action != framePass {
			return delivery, roleFrameResult{}
		}
	}
	return verdict, roleFrameResult{}
}

func (m *sessionRelays) keepWithheldArchitect(ctx context.Context, sessionID, streamID string, msg bus.SessionMessage, verdict frameVerdict) frameVerdict {
	if (verdict.action != frameDrop && verdict.action != frameAnswerUnknown) || !sessionCopySubject(msg.Subject, sessionID) {
		return verdict
	}
	item, err := roleframe.DecodeEnvelope(msg.Data)
	if err != nil || item.ControllerDelivery != bus.ControllerDeliveryArchitect {
		return verdict
	}
	if _, valid := bus.ControllerArchitectEventID(msg.Subject, item); !valid || verdict.action != frameDrop {
		return frameGivesBack()
	}
	ctx, cancel := context.WithTimeout(ctx, bus.PublishBound)
	defer cancel()
	if err := returnControllerArchitectCopy(ctx, m.cfg.client, m.machineID, m.cfg.edge != nil, bus.ControllerArchitectReturnRequest{
		SessionID: sessionID, StreamID: streamID, Sequence: msg.StreamSeq, PrivacyDenied: true,
	}); err != nil {
		m.logger.Warn("could not return an architect notice withheld by the project scope check",
			slog.String("session_id", sessionID), slog.Uint64("sequence", msg.StreamSeq), slog.Any("error", err))
		return frameGivesBack()
	}
	return verdict
}

func sessionCopySubject(subject, sessionID string) bool {
	return subject == contracts.LegacyAgentSubject(sessionID) || contracts.DispatchFormFor(subject, sessionID)
}

func (m *sessionRelays) withholds(sessionID, streamID string, msg bus.SessionMessage, checked copyrules.StoredFrame) frameVerdict {
	place := storedMessagePlace{streamID: streamID, seq: msg.StreamSeq}
	covered := m.entries.cover(place)
	verdict := m.edgeCheckedWithholds(sessionID, msg, checked)
	if covered || checked.Refusal() != "" || verdict.action != frameDrop && verdict.action != frameAnswerUnknown {
		return verdict
	}
	m.entries.ask(place)
	return frameGivesBack()
}

func (m *sessionRelays) edgeCheckedWithholds(sessionID string, msg bus.SessionMessage, checked copyrules.StoredFrame) frameVerdict {
	if refusal := checked.Refusal(); refusal != "" {
		return frameDrops(refusal)
	}
	if m.repositories == nil {
		return m.privateCheckedWithholds(sessionID, bus.KeepOf(msg.Subject, msg.Header).Origin, checked)
	}
	return m.edgeJudges(sessionID, func(projects []string) frameVerdict {
		scope := checkedCopyScope(sessionID, bus.KeepOf(msg.Subject, msg.Header).Origin, checked)
		verdict := edgeFrameVerdict(m.repositories, projects, scope)
		if verdict.action == framePass && scope.text.Event != nil {
			verdict.judgedBy = oauthwire.JoinProjects(projects)
		}
		return verdict
	})
}

func (m *sessionRelays) edgeJudges(sessionID string, judge func(projects []string) frameVerdict) frameVerdict {
	projects, admitted := m.delivery.admissions.of(sessionID)
	if !admitted {
		return frameHolds()
	}
	narrowing := false
	if m.sessions != nil {
		var names bool
		entry, _ := m.sessions.Get(sessionID)
		if names, narrowing = entryNames(m.sessions, entry, projects); !names {
			return frameGivesBack()
		}
	}
	verdict := judge(projects)
	if narrowing && verdict.action != framePass {
		return frameGivesBack()
	}
	return verdict
}

func (m *sessionRelays) acknowledgeWithheld(sessionID, streamID string, msg bus.SessionMessage, verdict frameVerdict) bool {
	reason := verdict.reason
	who := "edge listener"
	if m.repositories == nil {
		who = "listener"
	}
	switch {
	case verdict.source != nil:
		m.cfg.reportSourceRefusal(originCopyRelay, sessionID, "", msg.Subject, msg.Header.Get(nats.MsgIdHdr), streamID, msg.StreamSeq, *verdict.source)
	case reason == withheldHistoricalMail:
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

func (m *sessionRelays) publishFrame(ctx context.Context, run *relayRun, msg bus.SessionMessage, source frameSource, gap bool, gapReason bus.RelayGapReason, owed string, notice *expiryNotice, bound bus.ConsumerBound) (gapOwed bool, err error) {
	attempt, publication := bus.DirectSendOnFrame(run.sessionID, source.streamID, msg)
	proofReply := m.proofForFrame(ctx, run, relayReceiptPublication{attempt: attempt, publication: publication})
	replySession := run.sessionID
	if proofReply != "" {
		replySession += "." + replyLastToken(proofReply)
	}
	reply := bus.SessionReplySubject(m.inbox, replySession)
	token := m.replyToken(run, reply)
	frame := &relayFrame{run: run, acker: msg.SessionAcker, sentAt: m.clk().Now(), sentWall: m.stalls.now(), sentMark: m.delivery.mark(), delivered: msg.Delivered, sending: 1, gapMark: owed,
		reply: reply, subject: msg.Subject, streamID: source.streamID, streamSeq: msg.StreamSeq, storedAt: msg.StoredAt, gap: gap, gapReason: gapReason, gapNew: gap, role: source.role, judgedBy: source.judgedBy,
		data: msg.Data, whole: &relayToken{name: token}}
	frame.whole.copied = frame.counted()
	if notice != nil && notice.confirms {
		frame.gapKey = &notice.key
	}
	if owed := bus.KeepOf(msg.Subject, msg.Header).Receipt; strings.HasPrefix(owed.ID, receiptKeyPrefix) {
		if item, err := roleframe.DecodeEnvelope(msg.Data); err == nil {
			frame.receipt = &relayRoleReceipt{owed: owed, item: roleReceiptItem(item), storedAt: msg.StoredAt, delivered: msg.Delivered}
		}
	}
	if permit, released := bus.HistoricalMailReleasePermit(msg.Subject, run.sessionID, msg.Header); released {
		frame.releasePermit = permit
	}
	if sessionCopySubject(msg.Subject, run.sessionID) && bytes.Contains(msg.Data, []byte(`"architect"`)) {
		if item, err := roleframe.DecodeEnvelope(msg.Data); err == nil {
			if _, valid := bus.ControllerArchitectEventID(msg.Subject, item); valid {
				frame.architectID = msg.Header.Get(nats.MsgIdHdr)
			}
		}
	}
	if sessionCopySubject(msg.Subject, run.sessionID) && bytes.Contains(msg.Data, []byte(`\"controller.feed\"`)) {
		if item, err := roleframe.DecodeEnvelope(msg.Data); err == nil {
			frame.feed, _ = bus.ControllerFeedOf(item)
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
	if gap && gapReason == bus.RelayGapRetention {
		m.gaps.topicGapGoesWith(run.sessionID, frame)
	}
	whole, err := m.sendFrame(ctx, run, msg, frame, bound)
	if err != nil {
		m.framePublishFailed(frame)
		declined := errors.Is(err, errOversizeNoticeDeclined)
		if declined || errors.Is(err, errOversizeNoticeDeferred) {
			m.retireOversizeFrame(frame, msg, declined)
		}
		return false, err
	}
	frame.gapTold = !frame.gapLeftOut
	if frame.gapTold {
		run.clamped = nil
	}
	m.gaps.frameSent(run.sessionID, gap && (frame.gapTold || frame.gapMark != ""))
	m.framePublished(frame, whole)
	return frame.gapOwed, nil
}

func (m *sessionRelays) retireOversizeFrame(frame *relayFrame, msg bus.SessionMessage, declined bool) {
	run := frame.run
	_, token, _ := strings.Cut(strings.TrimPrefix(frame.reply, m.replyPrefix), ".")
	m.framesMu.Lock()
	if frame.answered {
		m.framesMu.Unlock()
		return
	}
	m.dropTokensLocked(token, frame)
	delete(run.outstanding, token)
	frame.answered = true
	m.framesMu.Unlock()
	held := m.messageHeld(run, frame.streamID, msg.StreamSeq)
	settled := declined && m.acknowledgeWithheld(run.sessionID, frame.streamID, msg, frameDrops("oversize_notice_refused"))
	m.refuse(run, frame.streamID, msg, frame.role, refusalTooLarge, settled, held)
}

func (m *sessionRelays) sendFrame(ctx context.Context, run *relayRun, msg bus.SessionMessage, frame *relayFrame, bound bus.ConsumerBound) (bool, error) {
	stored := msg
	shown, scope := bus.RelayFrameSubjects(msg.Subject, bus.KeepOf(msg.Subject, msg.Header).Origin)
	msg.Subject = shown
	header := bus.RelayFrameHeader(shown, msg.StreamSeq, frame.streamID, msg.Delivered, msg.StoredAt, frame.gap, frame.gapReason)
	bus.MarkRelayScope(header, scope)
	if epoch := stored.Header.Get(bus.ControllerDeliveryEpochHeader); epoch != "" {
		header.Set(bus.ControllerDeliveryEpochHeader, epoch)
	}
	if frame.feed.EventID != 0 {
		version := "1"
		if m.cfg.edge != nil {
			version = "2:" + bus.ListenerSpelling(m.machineID)
		}
		header.Set(bus.ControllerFeedReceiptHeader, version)
	}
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
	publish := m.delivery.publishRelayFrame
	if m.publish != nil {
		publish = m.publish
	}
	frame.gapLeftOut, frame.gapOwed = false, false
	err := publish(ctx, out, bound)
	var tooLarge *bus.MessageTooLargeError
	if !errors.As(err, &tooLarge) {
		return err == nil, err
	}
	if frame.gapKey != nil {
		header.Del(bus.RelayHeaderGapStreamID)
		header.Del(bus.RelayHeaderGapStreamSeq)
		header.Del(bus.RelayHeaderGap)
		header.Del(bus.RelayHeaderGapReason)
		frame.gapLeftOut = true
		m.gaps.topicGapLeaves(run.sessionID, frame, false)
		if gap, reason := gapWithoutNotice(frame.gapMark); gap {
			bus.MarkRelayGap(header, reason)
		}
		if err := publish(ctx, out, bound); !errors.As(err, &tooLarge) {
			return err == nil, err
		}
	}
	if frame.proofReply != "" {
		header.Del(relayHeaderFirstHandling)
		header.Del(relayHeaderFirstHandlingReply)
		if err := publish(ctx, out, bound); !errors.As(err, &tooLarge) {
			return err == nil, err
		}
	}
	if scope != "" && !scopeDecides(stored, scope) {
		header.Del(bus.RelayHeaderScopeSubject)
		if err := publish(ctx, out, bound); !errors.As(err, &tooLarge) {
			return err == nil, err
		}
	}
	if gap, reason := bus.RelayGapOf(header); gap && frame.gapNew {
		putBack := m.takeGapOff(frame)
		header.Del(bus.RelayHeaderGap)
		header.Del(bus.RelayHeaderGapReason)
		var withoutGap *bus.MessageTooLargeError
		if err := publish(ctx, out, bound); !errors.As(err, &withoutGap) {
			return err == nil, err
		}
		putBack()
		bus.MarkRelayGap(header, reason)
	}
	item, unread := roleframe.DecodeEnvelope(msg.Data)
	if unread == nil {
		manifest, feed, err := contracts.DispatchControllerFeedManifest(item)
		if err != nil {
			return false, err
		}
		if feed {
			out.Data, err = json.Marshal(manifest)
			if err != nil {
				return false, fmt.Errorf("encode the relay manifest for %s: %w", item.EventID, err)
			}
			err = publish(ctx, out, bound)
			return err == nil, err
		}
	}
	noticeReply, fresh, wasPending := m.noticeReply(run, frame)
	out.Reply = noticeReply
	if err := m.publishTooLargeNotice(ctx, run.sessionID, out, msg, item, frame.streamID, frame.judgedBy, tooLarge, bound); err != nil {
		m.noticeUnsent(frame, fresh, wasPending)
		return false, err
	}
	return false, nil
}

func (m *sessionRelays) takeGapOff(frame *relayFrame) (putBack func()) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	gap, mark, leftOut := frame.gap, frame.gapMark, frame.gapLeftOut
	frame.gap, frame.gapMark = frame.gapKey != nil, ""
	frame.gapLeftOut, frame.gapOwed = true, true
	topic := m.gaps.topicGapLeaves(frame.run.sessionID, frame, false)
	return func() {
		m.framesMu.Lock()
		defer m.framesMu.Unlock()
		if topic {
			m.gaps.topicGapGoesWith(frame.run.sessionID, frame)
		}
		frame.gap, frame.gapMark = gap, mark
		frame.gapLeftOut, frame.gapOwed = leftOut, false
	}
}

func (m *sessionRelays) noticeReply(run *relayRun, frame *relayFrame) (string, bool, bool) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	token := frame.noticeToken()
	_, live := m.noticeFrames[token]
	_, kept := m.forgotten[token]
	fresh := frame.noticeReply == "" || !live && !kept
	m.unsentLocked(frame.whole)
	if fresh {
		frame.noticeReply = bus.SessionReplySubject(m.inbox, run.sessionID)
		frame.notice = &relayToken{name: frame.noticeToken(), notice: true, copied: frame.counted()}
		switch token := m.replyToken(run, frame.reply); {
		case m.frames[token] == frame:
			m.noticeFrames[frame.notice.name] = token
		case m.forgetsLocked(frame):
			m.keepForgottenLocked(frame, frame.notice)
		}
	}
	frame.notice.again = frame.whole.again
	var wasPending bool
	if identity := frame.identity; m.heldLocked(frame.relay, identity) && !identity.phase.settled() {
		if wasPending = slices.Contains(identity.notices, frame.notice); !wasPending {
			identity.notices = append(identity.notices, frame.notice)
		}
		var evicted *relayToken
		identity.notices = slices.DeleteFunc(identity.notices, func(pending *relayToken) bool {
			_, live := m.noticeFrames[pending.name]
			_, kept := m.forgotten[pending.name]
			if live || kept {
				return false
			}
			evicted = cmp.Or(evicted, pending)
			return pending != evicted
		})
	}
	return frame.noticeReply, fresh, wasPending
}

func (m *sessionRelays) noticeUnsent(frame *relayFrame, fresh, wasPending bool) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	token := frame.noticeToken()
	frame.notice.state &^= relayTokenProven
	if fresh && frame.notice.is(relayTokenPublished) {
		return
	}
	if identity := frame.identity; m.heldLocked(frame.relay, identity) && !wasPending {
		identity.notices = slices.DeleteFunc(identity.notices, func(pending *relayToken) bool { return pending == frame.notice })
	}
	if !fresh {
		return
	}
	delete(m.noticeFrames, token)
	m.unsentLocked(frame.notice)
	frame.noticeReply, frame.notice = "", nil
}

func (m *sessionRelays) replyToken(run *relayRun, reply string) string {
	return reply[len(m.inbox)+len(run.sessionID)+2:]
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
	for _, token := range framesInSendOrder(dropped) {
		m.forgetFrameLocked(token, dropped[token])
	}
	run.outstanding = nil
	run.unanswered = nil
	run.left = nil
	if cause != relayForgetHandOver || run.probe != nil && run.probe.probeReply != bus.RelayReplyDone {
		run.probe = nil
	}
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

func framesInSendOrder(frames map[string]*relayFrame) []string {
	return slices.SortedFunc(maps.Keys(frames), func(a, b string) int {
		return cmp.Or(cmp.Compare(frames[a].sentMark, frames[b].sentMark), cmp.Compare(a, b))
	})
}

func (m *sessionRelays) outstanding(run *relayRun) int {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	return len(run.outstanding)
}

func (m *sessionRelays) takeLeft(run *relayRun) []bus.SessionAcker {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	left := run.left
	run.left = nil
	return left
}

func (m *sessionRelays) release(sessionID string, frames map[string]*relayFrame, left []bus.SessionAcker) (int, error) {
	dropped := slices.Collect(maps.Values(frames))
	slices.SortFunc(dropped, func(a, b *relayFrame) int {
		if order := a.sentAt.Compare(b.sentAt); order != 0 {
			return order
		}
		return cmp.Compare(a.sentSeq, b.sentSeq)
	})
	held := make([]bus.SessionAcker, 0, len(dropped)+len(left))
	for _, frame := range dropped {
		held = append(held, frame.acker)
	}
	return bus.ReturnMessages("the relay of session "+sessionID, append(held, left...), m.giveBackBound)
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
	feedProof, signedFeed := parseControllerFeedProof(msg.Data)
	feedTaken := signedFeed || reply == bus.ControllerFeedAcceptedReply
	if feedTaken {
		reply = bus.RelayReplyDone
	}
	countedWithheld, withheld, reason := relayAnswerOf(msg, reply)
	noticeNotCanonical := countedWithheld && reason == withheldNoticeNotCanonical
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
	inBound := false
	if reply == bus.RelayReplyProgress || reply == bus.RelayReplyNak {
		inBound = m.handOverLeft() > 0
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
	if feedTaken {
		if frame == nil || frame.feed.EventID == 0 || notice || withheld || signedFeed != (m.cfg.edge != nil) {
			m.framesMu.Unlock()
			return
		}
	}
	live := frame != nil
	var (
		answered *relayToken
		owner    string
		record   *relayRecord
		identity *relayIdentity
		sent     relaySending
	)
	counts := true
	if live {
		answered, owner, record, identity, sent = frame.whole, frame.run.sessionID, frame.relay, frame.identity, frame.sendingNow()
		if notice {
			answered = frame.notice
		}
	} else {
		if !withheld && !isClass && !isSummary {
			if proofToken, ok := relayTransportProofToken(token); ok {
				m.settleProofLocked(sessionID, proofToken)
			}
		}
		if answered = m.forgotten[token]; answered == nil {
			answered, counts = m.withheldTokens[token], false
		}
		if answered == nil {
			m.framesMu.Unlock()
			return
		}
		owner, record, identity, sent = answered.sessionID, answered.relay, answered.identity, answered.sending
	}
	if owner != sessionID {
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
				slog.String("session_id", owner), slog.String("reply_session_id", sessionID), slog.String("reply", reply),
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
	architectWithheld := live && !notice && m.cfg.edge != nil && frame.architectID != "" &&
		reply == bus.RelayReplyDone && countedWithheld && reason == withheldProjectNotHeld &&
		msg.Header.Get(relayHeaderWithheld) == "true"
	edge := countedWithheld || withheld
	earlier := namesEarlierSending(msg, sent.number)
	if withheld && (earlier || sent.heard) {
		if !earlier && record != nil && !record.ended {
			m.proveLocked(answered, record, identity)
		}
		m.edgeRefusedLocked(answered, record, identity, reply, countedWithheld, reason)
		m.framesMu.Unlock()
		return
	}
	if sent.withheld {
		if counts {
			m.replyCountedLocked(answered, record, identity, reply, live, edge, countedWithheld, reason)
		}
		if !edge {
			m.hostAfterWithheldLocked(answered, reply)
		}
		m.framesMu.Unlock()
		return
	}
	switch {
	case edge:
	case live:
		frame.heard = true
	default:
		answered.sending.heard = true
	}
	var completed session.ExpiryKey
	switch {
	case live:
		completed = frame.expiryKey()
	case identity != nil:
		completed = session.ExpiryKey{StreamID: identity.key.streamID, Sequence: identity.key.seq}
	}
	var word *session.ExpiryDelivery
	if withheld {
		word = &sent.delivery
	}
	var write *answerWrite
	recordedFirst, takenSince := false, reply == bus.RelayReplyDone && !architectWithheld && !m.expiryAnsweredLocked(record, completed, word)
	switch {
	case architectWithheld:
	case countedWithheld && takenSince:
		m.edgeRefusedLocked(answered, record, identity, reply, countedWithheld, reason)
	default:
		m.replyCountedLocked(answered, record, identity, reply, live, edge, countedWithheld, reason)
	}
	if reply == bus.RelayReplyDone && !takenSince && !architectWithheld {
		if m.expiryAnswerCountsLocked(sessionID, completed) || m.markedElsewhere(sent) {
			recordedFirst = live && m.reserveAnswerLocked(frame) != nil
			write = m.writeAnswerLocked(sessionID, completed, word)
		}
		if withheld {
			m.keepWithheldLocked(answered, sessionID, record, identity, sent)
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
	acts := reply == bus.RelayReplyReceived || reply == bus.RelayReplyDone || (inBound && !frame.run.disowned)
	frame.answered = true
	m.gaps.topicGapLeaves(sessionID, frame, !edge && reply != bus.RelayReplyNak)
	var (
		takenLine    bool
		takenKey     relayRefusal
		takenRefused relayRefused
		takenAt      time.Time
		evicted      relayEvictedLine
		notedAt      time.Time
		owed         *relayRoleReceipt
	)
	if acts {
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
			frame.wholeDone = !notice && !withheld
			frame.architectTaken = !notice && !withheld && frame.architectID != ""
			frame.architectHeld = architectWithheld
			frame.releaseTaken = !notice && !withheld && frame.releasePermit != ""
			if signedFeed {
				frame.feedProof = feedProof
			}
			if !frame.probed {
				owed = m.receiptInFrameLocked(frame)
				m.lines.Add()
			}
		}
	}
	if acts && reply == bus.RelayReplyNak && (!withheld || notice && countedWithheld) {
		m.nextFollowsNakLocked(frame)
	}
	if acts && (reply == bus.RelayReplyDone || reply == bus.RelayReplyNak) {
		m.dropTokensLocked(awaited, frame)
		m.retiredLocked(frame, notice, edge)
		delete(frame.run.outstanding, awaited)
	}
	frame.run.answered.Store(true)
	probed, reMark := frame.probed, false
	if probed {
		frame.probeReply = reply
		frame.probeFeedTaken = feedTaken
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
	if !acts {
		return
	}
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
		case feedTaken:
			go func() {
				defer m.lines.Done()
				m.settleControllerFeedReceipt(context.Background(), frame)
			}()
		case frame.architectTaken:
			go func() {
				defer m.lines.Done()
				m.settleArchitectAcceptance(context.Background(), frame)
			}()
		case frame.architectHeld:
			go func() {
				defer m.lines.Done()
				m.settleArchitectWithheld(context.Background(), frame)
			}()
		case frame.releaseTaken:
			go func() {
				defer m.lines.Done()
				m.settleHistoricalMailTaken(context.Background(), frame)
			}()
		case owed != nil:
			go func() {
				defer m.lines.Done()
				m.settleOwedReceipt(context.Background(), frame.run.sessionID, frame.relay, frame.identity, owed, frame)
			}()
		case write != nil:
			go func() {
				defer m.lines.Done()
				m.acknowledgeAnswered(frame)
			}()
		default:
			m.acknowledgeAnswered(frame)
			m.lines.Done()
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

func (m *sessionRelays) settleArchitectAcceptance(parent context.Context, frame *relayFrame) time.Time {
	ctx, cancel := clock.WithShownTimeout(m.clk(), parent, relayReceiptPublishBound)
	defer cancel()
	request := bus.ControllerArchitectReturnRequest{
		SessionID: frame.run.sessionID, StreamID: frame.streamID, Sequence: frame.streamSeq, MessageID: frame.architectID,
	}
	answer, err := callArchitectDelivery[bus.ControllerArchitectReturnAnswer](ctx, m.cfg.client, m.machineID, m.cfg.edge != nil,
		bus.ControllerDeliveryAcceptArchitectOperation, request)
	if err == nil && !answer.Recorded {
		err = errors.New("Dispatch did not record architect acceptance")
	}
	if err != nil {
		m.logger.Warn("could not record an architect notice accepted by its session",
			slog.String("session_id", request.SessionID), slog.Uint64("sequence", request.Sequence), slog.Any("error", err))
		delay := relayNakDelayFor(m.nakDelay, frame.delivered)
		m.answerConsumer(frame, bus.RelayReplyNak, frame.acker.NakWithDelay(delay))
		return m.clk().Now().Add(delay)
	}
	m.acknowledgeAnswered(frame)
	return time.Time{}
}

func (m *sessionRelays) settleHistoricalMailTaken(parent context.Context, frame *relayFrame) time.Time {
	ctx, cancel := clock.WithShownTimeout(m.clk(), parent, relayReceiptPublishBound)
	defer cancel()
	request := bus.ControllerArchitectReturnRequest{
		SessionID: frame.run.sessionID, StreamID: frame.streamID, Sequence: frame.streamSeq, MessageID: frame.releasePermit,
	}
	answer, err := callArchitectDelivery[bus.ControllerArchitectReturnAnswer](ctx, m.cfg.client, m.machineID, m.cfg.edge != nil,
		bus.ControllerHistoricalMailTakenOperation, request)
	if err != nil {
		m.logger.Warn("could not record that a session took a copy released from historical Dispatch mail custody",
			slog.String("session_id", request.SessionID), slog.Uint64("sequence", request.Sequence), slog.Any("error", err))
		delay := relayNakDelayFor(m.nakDelay, frame.delivered)
		m.answerConsumer(frame, bus.RelayReplyNak, frame.acker.NakWithDelay(delay))
		return m.clk().Now().Add(delay)
	}
	if !answer.Recorded {
		m.logger.Warn("Dispatch holds no release from historical mail custody for a copy its session took",
			slog.String("session_id", request.SessionID), slog.Uint64("sequence", request.Sequence), slog.String("permit", request.MessageID))
	}
	m.acknowledgeAnswered(frame)
	return time.Time{}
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
		if err := m.keepDirectSendRecord(directSendAcceptTime, func(ctx context.Context) error {
			return m.cfg.client.RecordDirectSendHandling(ctx, attempt, publication, requestKey, token, at)
		}); err != nil && !errors.Is(err, bus.ErrCursorMoved) {
			m.logger.Warn("session relay could not record first handling", slog.String("session_id", attempt.Session), slog.String("event_id", publication.EventID), slog.String("error", err.Error()))
		}
	}()
}

func (m *sessionRelays) recordDirectSendOrigin(attempt bus.DirectSendAttempt, publication bus.DirectSendPublication) <-chan struct{} {
	ended := make(chan struct{})
	m.lines.Add()
	go func() {
		defer m.lines.Done()
		defer close(ended)
		if err := m.keepDirectSendRecord(directSendUnprovenTime, func(ctx context.Context) error {
			return m.cfg.client.RecordDirectSendOrigin(ctx, attempt, publication)
		}); err != nil {
			m.logger.Warn("listener could not record a direct Send's origin", slog.String("session_id", attempt.Session), slog.String("event_id", publication.EventID), slog.String("error", err.Error()))
		}
	}()
	return ended
}

func (m *sessionRelays) keepDirectSendRecord(within time.Duration, write func(context.Context) error) error {
	clk := m.cfg.clk()
	lasting, cancel := clk.WithTimeout(m.ctx, within)
	defer cancel()
	for pause := directSendRecordPause; ; pause = min(2*pause, time.Second) {
		ctx, cancel := clock.WithShownTimeout(clk, context.Background(), directSendProofWriteBudget)
		err := write(ctx)
		cancel()
		if err == nil || errors.Is(err, bus.ErrCursorMoved) || errors.Is(err, bus.ErrInvalidSubject) {
			return err
		}
		if clk.Sleep(lasting, pause) != nil {
			return err
		}
	}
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
