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
	relayHeaderFirstHandling      = bus.FirstHandlingHeader
	relayHeaderFirstHandlingReply = "Envoy-First-Handling-Reply"
	relayFirstHandlingPrefix      = "first:v1:"
	directSendProofWriteBudget    = 500 * time.Millisecond
)

// The headers of a listener's answer on a relay frame's receipt subject, not of a relay frame
// (bus.RelayFrameHeader).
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

// A session's client may send two more replies on a frame's reply subject, each a measurement of
// how long its host could not take frames. The client knows why each refusal happened and the relay
// does not, and the logs of a client in a Legion pod stay in the pod, so the relay keeps and writes
// them to the listener's log for it (onReply).
//
// refused:<class>, one of relayRefusalClasses and no other byte, comes right before each nak the
// client sends as a refusal, and names why its host refused the frame; the relay keeps the class on
// the frame's stored message (sessionRelays.refusals). An episode the client ends with no frame held
// sends no summary, so the stored message's own line carries the classes.
//
// A summary, refusal:<end>:<refused_ms>:<last_refusal_ms>:<refusals>:<classes>, measures a refusal
// episode. end is taken, at the host's next accepted frame, or closed, at the client's close;
// refused_ms and last_refusal_ms are whole milliseconds from the episode's first refusal to its end
// and to its last refusal; refusals counts the refusals; classes names each kind the episode held,
// once each, in relayRefusalClasses' order, joined by +.
const (
	relayRefusedClassPrefix   = "refused:"
	relayRefusalSummaryPrefix = "refusal:"
	// relayRefusalSummaryMax bounds a summary's body. The longest one that parses, every class
	// named and every count at relayRefusalCountDigits, is 105 bytes.
	relayRefusalSummaryMax = 128
	// relayRefusalCountDigits bounds each count of a summary.
	relayRefusalCountDigits = 10
)

// relayRefusalClasses is every kind of refusal a client may name, in the order a summary and a
// refused message's line name them: the host's deliver threw (busy), the host is no longer on the
// session (switch), its process is shutting down (shutdown), it released the frame's delivery claim
// (claim_release), it held a person's request back during its startup turn (startup_deferral), and
// any other refusal (other). A refused message keeps its classes as a set of bits, one for each
// place here (relayRefused.classes).
var relayRefusalClasses = []string{"busy", "switch", "shutdown", "claim_release", "startup_deferral", "other"}

// relayRefusalClassIndex is class's place in relayRefusalClasses, -1 for a word that is none. A
// refused:<class> reply and a summary's classes both read a class by it.
func relayRefusalClassIndex(class string) int {
	return slices.Index(relayRefusalClasses, class)
}

// relayRefusalClassNames names the classes set in classes, one bit for each place of
// relayRefusalClasses, in that order joined by +, "" for none.
func relayRefusalClassNames(classes uint8) string {
	var names []string
	for at, class := range relayRefusalClasses {
		if classes&(1<<at) != 0 {
			names = append(names, class)
		}
	}
	return strings.Join(names, "+")
}

// parseRelayRefusedClass reads data, a reply's whole body, as a refusal's class, strictly: the
// prefix and one class, no byte around them, and answers the class's place in relayRefusalClasses.
// onReply and the relay socket (relayReceiptBody) read a body by this one function, so a socket
// forwards exactly the classes the owning relay reads.
func parseRelayRefusedClass(data []byte) (int, bool) {
	class, ok := bytes.CutPrefix(data, []byte(relayRefusedClassPrefix))
	if !ok {
		return 0, false
	}
	at := relayRefusalClassIndex(string(class))
	return at, at >= 0
}

// relayRefusalSummary is a refusal summary that parsed (parseRelayRefusalSummary).
type relayRefusalSummary struct {
	end                                string
	refusedMS, lastRefusalMS, refusals uint64
	classes                            string
}

// parseRelayRefusalSummary reads data, a reply's whole body, as a refusal summary, strictly: no
// byte around it, at most relayRefusalSummaryMax bytes, each count one to relayRefusalCountDigits
// decimal digits, last_refusal_ms no more than refused_ms, at least one refusal and at least one
// class. A body that breaks any of it is no summary. onReply and the relay socket
// (relayReceiptBody) read a body by this one function, so a socket forwards exactly the summaries
// the owning relay reads.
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
		// ParseUint takes no sign, and in base 10 no underscore, so the length is the one
		// bound left to hold it to.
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

// relayRefusalClassesValid reports whether field names one or more of relayRefusalClasses, each
// once and in their order, joined by +.
func relayRefusalClassesValid(field string) bool {
	next := 0
	for class := range strings.SplitSeq(field, "+") {
		// A class that is none reads -1, below every place, so it fails as one out of order does.
		at := relayRefusalClassIndex(class)
		if at < next {
			return false
		}
		next = at + 1
	}
	return true
}

const (
	// relayReceiptWait is how long the oldest frame a session has not answered may wait before the
	// relay takes the session for unreachable and pauses: it sends nothing more until it probes the
	// session again after relayPauseFirst, or until a registration of the session heard after that
	// frame went out ends the pause (relayRun.waitPause).
	relayReceiptWait = 3 * time.Second
	// relayPauseFirst and relayPauseMax bound the wait before a paused relay probes its oldest
	// unanswered frame. The wait doubles while the session stays silent and resets after a reply.
	// A probe neither pulls later messages nor restarts the consumer, and a registration heard
	// after that frame went out sends it at once rather than after the wait. A reply to the probe
	// restarts at the ack floor before later delivery.
	relayPauseFirst = 2 * time.Second
	relayPauseMax   = 30 * time.Second
	// relayNakDelay is how long the server waits to deliver a message a session refused (nak)
	// again on that message's first delivery. The wait doubles with the message's delivery count
	// and stops at relayNakDelayMax, so one frame the session goes on refusing comes back 1, 2, 4,
	// 8, 16 s and then 30 s apart (relayNakDelayFor), while a session that is merely busy sees its
	// first retry a second after it refused, as before.
	//
	// The ladder is the whole bound on a frame nobody can take -- a host that is gone, a frame the
	// session refuses every time: the session consumer carries MaxDeliver -1
	// (internal/bus/session_consumers.go, applySettings), so the server delivers such a frame for
	// as long as the stream holds it, and over the stream's 72-hour retention the ladder leaves
	// room for at most 8,644 relays of it to one consumer, about two a minute, against the 259,201
	// a flat second costs (TestARefusedFrameIsRelayedAtMost8644TimesOverTheStreamsRetention). A
	// relay restart recreates a consumer whose frame still awaits an ack, so the frame comes back
	// as delivery 1 and the ladder climbs again: each restart adds the five relays of its first
	// rungs.
	relayNakDelay = time.Second
	// relayNakDelayMax is the ladder's ceiling. In production it applies from a message's sixth
	// delivery on. It is separate from the pause backoff ceiling, relayPauseMax.
	relayNakDelayMax = 30 * time.Second
	// relayRetryFirst and relayRetryMax bound the wait before a relay whose consumer call or pull
	// failed restarts at the ack floor; it doubles from the first to the max.
	relayRetryFirst = time.Second
	relayRetryMax   = 30 * time.Second
	// relayPruneInterval is how often the relay drops lapsed session entries from the cache
	// (session.SessionRegistry.PruneLapsed), so a session that stopped registering stops being
	// relayed: a lapse has no watch event.
	relayPruneInterval = 30 * time.Second
	// relayRestartLimit is how many relays of one listener may restart their consumer at once
	// (sessionRelays.restart); the others wait their turn. A listener that starts relays every
	// session it owns at once, and a thousand restarts sent together made the server answer none
	// within the call timeout: on the 2-CPU load-test box most of the 1,000 timed out on their info
	// or delete. Restarting 1,000 consumers on the in-process server of that box, each by a delete
	// and a create (a message awaiting an ack; a restart with none sends neither), 1,000 at once took
	// 4.6 s with every call waiting 3.7 s at the median and 4.5 s at worst; 8 at a time took 4.6 s
	// too, at 33 ms a restart; 32 took 4.0 s, the most restarts a second (250), at 126 ms a restart
	// (190 ms p99); 64 took 4.2 s at 257 ms. So the server's throughput is reached from about 8 on,
	// and more only lengthens each call's wait at the server, which a registration's consumer calls
	// wait behind too. 32 keeps that wait near 200 ms on a saturated server, 25 times under
	// sessionConsumerCallTimeout, and leaves room for a hub across the network, where a restart is
	// about ten round trips and the round trip, not the server, bounds a restart: 32 at once still
	// restart 1,000 sessions in about 10 s at a 30 ms round trip, where 8 would take 40 s.
	relayRestartLimit = 32
	// relayRefusedReplyLogEvery is how often the relay writes its line for a reply that names
	// another session than its frame's (sessionRelays.onReply): the first such reply, then at most
	// one a minute, each saying how many it held back since the line before. Any publisher on the
	// listener's reply inbox can send such a reply. A session on its own grant (natsgrant.Session)
	// publishes bus.SessionReplies alone, so its reply names that session, and is refused only for
	// a token of another session's frame, which the session cannot read. A holder of the shared
	// session user or of a host user can send any. The line names the frame's session and the
	// session the reply names, never the sender, which the relay cannot see. A sender can send such
	// replies as fast as it likes, so the line must not grow with them; one a minute still tells an
	// operator it is going on, as admissionWarnEvery does for the listener's shared-token admissions.
	relayRefusedReplyLogEvery = time.Minute
)

// relayEvent is what the relay loop is told about a session; the flags of the events it has not
// handled yet merge.
type relayEvent uint8

const (
	// relayCheck: the session's entry changed; start or stop its relay to match it.
	relayCheck relayEvent = 0
	// relayResume: the session registered, or at the edge claimed a role through this listener; a
	// relay that ended starts again, one that waits to retry starts again at once, and one paused
	// on a frame sent before the registration probes that frame at once (relayRun.wake).
	relayResume relayEvent = 1 << iota
	// relayRestart: the session registered with a new epoch; its relay restarts at the ack floor.
	relayRestart
)

// relayNotice is what the relay loop has been told about a session since it last took its events:
// their flags; heard, the highest mark (sessionDelivery.mark) of the registrations with a new epoch
// among them, which decides a restart (relayRun.restartedBefore); woke, the highest mark of
// every registration and role claim among them, which the wake of a running relay carries
// (relayRun.wake); and floor, the latest floor of the session's consumer a registration among them
// handed on (relayConsumerFloor), which a running relay takes (sessionRelays.floorOffered). A
// notice that carries no floor leaves it. Two registrations of one session can hand theirs on in
// another order than they read them, since each lets the session's lock go before it tells the
// relay. The order does not matter: the relay takes a floor only of the consumer its latest start
// left standing, and every floor that consumer reported stays true.
type relayNotice struct {
	event relayEvent
	heard uint64
	woke  uint64
	floor relayConsumerFloor
}

// relayOutcome tells the relay whether to stop or how to wait before restarting at the ack floor.
type relayOutcome uint8

const (
	// relayEnded: the relay was stopped, or it may start again only at the session's next
	// registration, or, at the edge, a role claim.
	relayEnded relayOutcome = iota
	// relayRetry: a consumer call or the pull failed; the relay restarts at the ack floor after a
	// wait while it is still this listener's. A run whose pull itself failed (pullEnded) keeps
	// that pull and its frames, as one whose pull ended with relayReconnected does
	// (relayRun.lost), and a restart that failed keeps those of a pull that ended before it. A
	// relayRetry because the stream's identity was unread or a frame could not be published
	// forgets the frames and stops the pull (relayNATS).
	relayRetry
	// relayReconnected: the pull's request was lost with its connection
	// (bus.ErrSessionPullReconnected), or a request of the restart before it was - its read of the
	// session's interests, its consumer call, its settle of the filter, the start of its pull
	// (bus.ErrRequestLostWithConnection) - which is no failure of the session's or of its
	// consumer's. The restart has released the session's lock and its turn by then, and the error
	// is in relayRun.connLost: the relay waits for that connection holding nothing
	// (bus.Reconnected), and restarts at the ack floor once it is back, with its retry backoff
	// started again from relayRetryFirst: the failures before this reconnect say nothing about the
	// calls and the pull the new connection makes (sessionRelays.relay). A second loss of the same
	// connection in a row within relayRetryFirst of the restart taking the session's lock, with no
	// frame sent since, waits out the retry backoff once the connection is back instead, so
	// repeated quick losses do not spin. A run whose pull ended so keeps that pull and its frames
	// until a restart starts its next pull or the run returns (relayRun.lost), so a run that loses
	// its session meanwhile still hands them over.
	relayReconnected
	// relayPaused: the oldest unanswered frame reached its receipt wait, or a probe could not read
	// whether its delivery still stands (probeUnknown, or its stored filter unread). The relay
	// probes only that frame after the backoff, or at once at a later registration or role claim.
	relayPaused
	// relayRewind: a paused session answered, its remembered delivery is no longer valid, or the
	// filter changed since the run last restarted. The normal restart must precede every further
	// pull, including unseen prefetched messages.
	relayRewind
)

// relayRewindCause is why a paused run leaves its probe for the full restart at the ack floor
// (relayRewind). The one line the run writes for it names the cause (sessionRelays.logRewind),
// so a reader counts those restarts by cause. It is an unsigned integer over named constants, as
// this file names its other small sets (relayCancelReason).
type relayRewindCause uint8

const (
	// relayRewindReply: the session answered the frame the run paused on.
	relayRewindReply relayRewindCause = iota
	// relayRewindMismatch: a read answered that the consumer, the stream or the stored message is
	// gone or another than the one the probe's frame was pulled from (probeMismatch).
	relayRewindMismatch
	// relayRewindFilterChanged: the stored filter, or the consumer's, is no longer the filter the
	// run last restarted on (relayRun.filter), found by a probe the backoff sent.
	relayRewindFilterChanged
	// relayRewindWakeFilterChanged: the same, found by a probe that a registration or role claim
	// heard after the paused frame went out sent at once.
	relayRewindWakeFilterChanged
	// relayRewindEdgeWithheld: the edge, or on any other listener the private-project rule,
	// withholds or gives back the probe's message now.
	relayRewindEdgeWithheld
	// relayRewindRoleTakenOver: the probe's message is a role message another session, or none,
	// holds the role of, which the relay copied or gave back rather than sent (takeOverFrame).
	relayRewindRoleTakenOver
	// relayRewindSendFailed: the probe's frame could not be published.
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

// sessionRelays relays the session consumers this listener owns (sessionRelays.wanted): one relay
// per session, which restarts the session's consumer at its ack floor whenever it starts, then pulls
// it and hands each message on in stream order, as a core frame on the session's relay subject,
// answered on a reply subject of its own under the listener's one reply inbox, which names the
// session the frame was sent to (bus.SessionReplySubject).
//
// Among the tasks of one machine id, only the one holding the machine's durable binding relays
// (setOwned), so a rolling deploy's second task relays nothing until the first lets go. The relay
// set follows the watched session cache (session.SessionRegistry.OnChange), so a session that
// moves to another machine id stops being relayed here at once, and a listener that starts relays
// every session the cache holds for it with no registration. A relay cancelled that way returns
// every message it still holds to the server before its run ends (sessionRelays.release), so the
// listener the session moved to is delivered them at once rather than after the consumer's ack
// wait, and writes one line saying it has.
//
// Each paused probe rechecks the stored filter, stream, consumer, ownership and edge permissions.
// A role message whose role another session holds, or none does, is copied to the role's kept
// lane and acknowledged rather than delivered (takeOverFrame).
//
// One loop goroutine owns the set of relays (relays) and applies the events it is sent in order;
// each relay runs on a goroutine of its own.
type sessionRelays struct {
	delivery *sessionDelivery
	// checkCounters holds this listener's production-check series for the edge entry writes the
	// relays send, the gap marks they set and clear (noteRepositoryGap, repositoryGapSent):
	// startSessionRelays takes the delivery's.
	checkCounters productionCheckCounters
	// cfg is the delivery configuration a role message whose role another session holds is
	// copied through (takeOverFrame): the role's claim read, the copy to its kept lane and the
	// handover after it.
	cfg      listenerDeliveryHandlerConfig
	registry *store.Registry
	// sessions is the session cache this relay reads its entries from; it is the same registry
	// the durable path's fan-out judges a followed topic against (judgeFollowedTopic).
	sessions  *session.SessionRegistry
	machineID string
	logger    *logging.Logger
	// inbox is the listener's reply inbox, or an edge listener's receipt subject under its
	// machine's family (natsgrant.EdgeRelayReplyPrefix; startSessionRelays), and replyPrefix it and
	// a dot: a frame's reply subject is replyPrefix<session id>.<token> (bus.SessionReplySubject),
	// and one subscription to the inbox's wildcard hears every reply.
	inbox       string
	replyPrefix string
	// pauseFirst and pauseMax bound a paused relay's backoff; receiptWait bounds how long its
	// oldest unanswered frame may wait before it pauses. Set before the first relay starts
	// and read-only after.
	pauseFirst  time.Duration
	pauseMax    time.Duration
	receiptWait time.Duration
	// doneRangesBound and floorReadInterval are when a relay reads its own consumer for a floor to
	// prune its record to (relayDoneRangesBound, relayFloorReadInterval, floorReadDueLocked); a
	// bound of 0, a relay a test builds by hand, reads none. Set before the first relay starts and
	// read-only after.
	doneRangesBound   int
	floorReadInterval time.Duration
	// clock times the consumer list and restart budgets, retry and pause waits, frame receipts,
	// gap-mark writes, refused-reply log throttle and the relays' reads of their own consumers; nil
	// is the wall clock.
	// nakDelay is the first rung of the nak ladder.
	// Set before use and read-only after.
	clock    clock.Clock
	nakDelay time.Duration
	// handOverCtx is the context every run's hand-over waits under, whatever cancelled the run,
	// and handOverEnd ends it: stop does, handOverWait (bus.SessionPullDrainWait) after the stop
	// began, so a hand-over still waiting then on a hub that answers nothing, one the stop
	// cancelled or one already under way for another reason, ends at once, and the stop spends
	// no longer on them. Until a stop, a hand-over waits as long as nats.go makes the drain take.
	// A test lengthens handOverWait, so a row about a hand-over that a live hub confirms does not
	// turn on how fast the machine is, and sets handOverBegins, which a hand-over calls once it
	// knows its reason and before it waits (nil in production). Both are set before the first
	// relay starts and read-only after.
	handOverWait   time.Duration
	handOverCtx    context.Context
	handOverEnd    context.CancelCauseFunc
	handOverBegins func(sessionID string, reason relayCancelReason)
	// repositories is the edge listener's repository reader (edge_repositories.go), which holds
	// each GitHub frame to its session's projects (relayNATS); nil on every listener but an edge
	// one. Set before the first relay starts and read-only after.
	repositories *edgeRepositories
	// private is, on every listener but an edge one, the copy of the private projects the relay
	// holds each frame of a private project to (privateWithholds), and privateWithheld counts the
	// frames it drops; nil relays every frame. Set before the first relay starts and read-only
	// after.
	private         *privateProjects
	privateWithheld *metrics.Counter
	// repositoryGapsMu guards repositoryGaps: each session owed the gap mark of GitHub events
	// the edge withheld while no fresh repository answer stood (relayNATS), as this process noted
	// it, with the mark this process wrote on the session's entry (noteRepositoryGap). It is kept
	// across the session's relay runs, so a run that restarts before the session's next frame - a
	// new delivery epoch, a pull or a frame-publish error, a receipt pause - still marks that
	// frame, and the session's entry carries the same mark for the next listener to relay it
	// (session.SessionEntry.RepositoryGap). It is cleared once a frame carrying the mark is
	// published (repositoryGapSent), or once the session is no longer this listener's to relay
	// (forgetRepositoryGap), which leaves the entry's mark to the next owner.
	repositoryGapsMu sync.Mutex
	repositoryGaps   map[string]string
	// givenBack counts, for each session whose entry could not record the gap mark of a withheld
	// GitHub event, the events given back since (giveBackWithheld), until a mark write of the
	// session lands (noteRepositoryGap), a GitHub event of the session is decided by a fresh
	// repository answer (endGiveBacks), or the session is no longer this listener's to relay
	// (apply): a run of give-backs is logged when it starts and when it ends, however often the
	// server delivers an event again meanwhile. repositoryGapsMu guards it too.
	givenBack map[string]int
	// reMark re-marks a session whose nak'd frame carried a gap mark, off the receipt callback
	// (onReply, reMarkWithheldGap). startSessionRelays sets it; onReply runs it in a goroutine so
	// the KV read and write it makes never stalls the receipts the one callback carries. A test
	// sets it to hold the write, so it can show onReply does not wait on it.
	reMark func(sessionID string)
	// reMarkMu guards reMarking and reMarkAgain, which hold one re-mark in flight per session:
	// onReply runs each nak'd gap-marked frame's re-mark off its callback (scheduleReMark), and a
	// re-mark asked while one runs for the session is folded into a single further run after it, so
	// two naks cannot run noteRepositoryGap's read and write at once and leave the in-memory mark
	// and the entry's mark diverged, which would send the session one redundant gap notice.
	reMarkMu    sync.Mutex
	reMarking   map[string]bool
	reMarkAgain map[string]bool

	ctx    context.Context
	cancel context.CancelCauseFunc
	owned  atomic.Bool
	// stopChange unregisters the session cache's change callback.
	stopChange func()
	// runs counts the relay goroutines and their reads of their own consumers (readFloor);
	// loopDone is closed once the loop has returned.
	runs     inflight
	loopDone chan struct{}

	// eventsMu guards events, ownershipChanged and ownershipLost, which the loop takes each time
	// wake fires, and the ownership transition setOwned makes beside them. ownershipLost is the
	// loss latch: set by a change from owned to not owned, and kept until the loop drains it with
	// stopAll, whatever ownership reads by then (loop). It comes before framesMu (setOwned).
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

	// relays is each session's current relay; only the loop reads or writes it.
	relays map[string]*relayRun
	// listed holds, by session id, the consumers listed for the relays that gaining the durable
	// binding starts together (listConsumers), until the loop has applied the events of that gain;
	// nil otherwise. Fixed-mode cleanup shares this map, so nothing writes it after listing.
	// Fresh-mode cleanup needs full consumer sets and lists independently. listedAt is the mark
	// taken before that list. gain is the evidence of the bind whose gain the loop applies
	// (bindings), which each relay that gain starts keeps (relayRecord.gain); nil otherwise.
	// gaining is set while the loop applies a gain, which makes each relay it starts one the gain
	// made, and registering holds the sessions a registration was under way for since the pass
	// took its notices (relayRegistrations.take), whose relays a pass starts are ones a
	// registration made (startCauseOf). listRefusedLogged is set once a list refused for want of
	// the grant is logged. Only the loop reads or writes the fields.
	listed            map[string]*jetstream.ConsumerInfo
	listedAt          uint64
	gain              *bindEvidence
	gaining           bool
	registering       map[string]struct{}
	listRefusedLogged bool
	// sweep receives each binding gain and loss and the list made at a gain. Fixed-mode cleanup
	// reuses the list to avoid a second one; fresh-mode cleanup needs sets not held here.
	// It must be set before the first binding gain and stay read-only afterwards; nil on an edge
	// listener, which runs no sweep pass.
	sweep *sessionConsumerSweep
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

	// restarts holds a token for each relay restarting its consumer, relayRestartLimit at most.
	restarts chan struct{}

	// framesMu guards frames, noticeFrames, each relay's outstanding and unanswered frames,
	// refusedLoggedAt and refusedHeld: when onReply last wrote its line for a reply naming another
	// session than its frame's, and how many such replies it has held back since
	// (relayRefusedReplyLogEvery); refusals (relayRefused); each session's first-handling proofs
	// (proofs, receiptBinding); and each relay's identity record (delivery_identity.go): records,
	// forgotten, the relays' totals openReceipts and awaitingReceipts, and each run's relay and
	// returned (relayRun.returned). It comes after eventsMu: setOwned takes it while it holds
	// eventsMu, so no holder of framesMu takes eventsMu.
	framesMu sync.Mutex
	// frames maps the token of every frame awaiting done or nak to it: the random last token of
	// its reply subject, 128 random bits (publishFrame, bus.SessionReplySubject), so a session that
	// reads its own frames learns nothing of another frame's. Among sessions on per-session
	// credentials (the NATS auth service's grant, which subscribes a session's own relay subject
	// alone) only the session the frame was sent to can read that subject. A holder of the shared
	// session user or of a host user reads every session's relay subject, frames' reply subjects
	// with them, and may publish to each, so neither the token nor onReply's check of the session
	// the subject names stops it.
	frames map[string]*relayFrame
	// noticeFrames maps the token of each frame's notice reply subject (relayFrame.noticeReply) to
	// the token the frame is awaited under in frames: an answer under a notice token is the
	// session's answer to that frame's notice, which settles the frame as an answer to the frame
	// does and owes no receipt (settleOwedReceipt). A frame is reached only through frames, so a
	// notice token of a frame frames no longer holds settles nothing; every step that drops a
	// frame's token from frames drops its notice token here too.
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
	proofs                         map[string]*relaySessionProofs
	receiptBinding                 uint64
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

	// gaps is each session's gap mark between a registration's answer and the session's next
	// frame (gapNotices), which counts each gap notice once; the registrations reach it through
	// the delivery (sessionDelivery.gaps), publishFrame tells it of each frame, and a pass that
	// finds the session not this listener's to relay settles it (apply).
	gaps gapNotices
	// beforeReconnectWait, when not nil, runs on a relay run's goroutine right before it waits for
	// a lost connection to come back (relay, bus.Reconnected), once relayNATS has returned.
	// Nothing outside a test sets it.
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

// relayRefusal names, within one session's entries of sessionRelays.refusals, a stored message the
// session refused: the stream's identity and the message's stream sequence.
type relayRefusal struct {
	streamID string
	seq      uint64
}

// relayRefused is what the relay keeps of a stored message the session refused: the run whose frame
// of it the session refused last, or which adopted it at its restart (owner); when the first nak of a
// frame of it came, on the relay's clock, or when the first refusal's class came while no nak has
// yet; how many naks its frames drew; the delivery count of the last frame the session answered nak
// (relayFrame.delivered); the classes the client named for it, one bit for each place of
// relayRefusalClasses; and when its last nak or class came (lastActive).
//
// The owner is what lets a run end only what it holds: a run that leaves its session ends the
// entries it owns, or that a run which has returned owns (takeOwnedRefusalsLocked), so a run that
// settles after its replacement restarted the session's consumer, which adopts every entry
// (pruneRefusals), ends nothing its replacement relays. An entry moves only to a run at least as new
// as its owner (relayRunAtLeastAsNew): a late nak or class on a frame the old run still holds would
// otherwise hand the entry back to the run that leaves. Under sessionRelays.framesMu.
type relayRefused struct {
	owner      *relayRun
	firstNak   time.Time
	naks       int
	delivered  uint64
	classes    uint8
	lastActive time.Time
}

// The ends a refused message's line names when the relay ends the message itself (endRefusal):
// a role message copied to its role's kept lane and acknowledged (takeOverFrame), an edge frame
// acknowledged undelivered (acknowledgeWithheld); and the end of a message whose entry a refusal
// past the cap dropped (makeRefusalRoom), whose measurement is cut short there. A frame too large
// to relay is no such end: the session gets a notice in its place, and its answer to that notice
// settles the message (publishTooLargeNotice), as any other answer does.
const (
	relayRefusalEndKeptLane     = "role_kept_lane"
	relayRefusalEndEdgeWithheld = "edge_withheld"
	relayRefusalEndEvicted      = "evicted"
)

// relayRunAtLeastAsNew reports whether run may take over an entry owner holds: owner is nil, or run
// started no earlier (relayRun.startID).
func relayRunAtLeastAsNew(run, owner *relayRun) bool {
	return owner == nil || run.startID >= owner.startID
}

// relayRefusalsMax bounds the refused messages the relay keeps for one session: its consumer can
// hold no more delivered and unacknowledged (bus.SessionConsumerMaxAckPending), so an entry past it
// is of a message the relay did not see end. A refusal of a further message drops the entry whose
// last refusal is the oldest (makeRefusalRoom): a refusal still going is refused again at each
// delivery, while an entry no frame refuses any more is one whose end the relay did not see. The
// last refusal does not prove the message is no longer pending (a live refusal may wait out its
// redelivery's delay), so the dropped entry's line is written with end evicted rather than
// dropped unseen: a reading of the lines counts those measurements as cut short.
const relayRefusalsMax = bus.SessionConsumerMaxAckPending

// sessionRefusalsLocked answers sessionID's refused messages, an empty set made for it when it has
// none. The caller holds framesMu.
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

// makeRefusalRoom removes the entry of refusals whose last refusal is the oldest
// (relayRefused.lastActive), the lower sequence first among equals, when the set holds
// relayRefusalsMax, so one more fits, and returns it for its evicted line. It finds that entry in
// one pass, holding no copy of the keys.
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

// noteRefusalLocked records that the session answered frame nak at now (sessionRelays.refusals),
// and hands the entry to frame's run when that run is at least as new as its owner. The first nak
// sets the first nak's time, also over that of a class that came before it. It returns the entry a
// new message took the place of past the cap (makeRefusalRoom), if any. The caller holds framesMu.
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

// noteRefusalClassLocked records class, a place of relayRefusalClasses, on the stored message frame
// carries, and hands the entry to frame's run when that run is at least as new as its owner: the
// client names the class right before the nak it refuses frame with. An entry made here takes now
// as its first refusal's time until that nak. It returns the entry a new message took the place of
// past the cap (makeRefusalRoom), if any. The caller holds framesMu.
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

// takeRefusalLocked removes the stored message frame carries from its session's refused messages,
// frame having been answered done, and returns what the relay kept of it, if it kept anything.
// The caller holds framesMu.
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

// takeOwnedRefusalsLocked removes the refused messages of run's session that run owns, or that a
// run which has returned and started no later than run owns (relayRefused.owner,
// relayRunAtLeastAsNew), and returns them: a returned run settles nothing more, so what it owns is
// the next run's to end, and an older run's late settle leaves what a newer run, returned or not,
// took over. The caller holds framesMu.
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

// endRefusal ends the refused message of sessionID at seq on the stream streamID, which the relay
// ended itself rather than send the session a frame of it, and writes its line with end naming how
// (relayRefusalEndKeptLane, relayRefusalEndEdgeWithheld), unless the
// session never naked it: no answer of the session's can end it now. It runs on the relay's own
// goroutine, which writes its other lines too.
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

// pruneRefusals drops the refused messages of run's session that its consumer, started at start,
// no longer holds unacknowledged: those of another stream than start.StreamID, and those at or
// below start.AckFloor, which the consumer has every message acknowledged through, by a path this
// relay did not see. No answer of the session's can end them, so each would otherwise wait for the
// session to leave the relay and then be logged with the whole time since its first nak. They are
// dropped with no line, since the relay did not see how they ended. run, whose restart started the
// consumer and whose pull delivers every message left, adopts each entry left whose owner is no
// newer than run (relayRefused.owner, relayRunAtLeastAsNew).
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

// settleRefusals settles the refused messages of run's session as the run returns, after anything
// it handed over (handOver): a run whose session left this listener's relay ends those it owns, or
// that a returned run owns (takeOwnedRefusalsLocked), naming why, and one that returned with the
// session still this listener's leaves them for the session's next run. The session left when the
// run was cancelled for any reason but a new epoch (relayRun.endCause), or when the run's own lookup
// found it no longer this listener's and the cause that decided the run's end ends its relay
// (relayRun.decideEnd, relayEndedBy), which lost reports with that cause. A new epoch
// replaces the run with one of the same session, which the message the run hands back goes to, so
// it ends nothing. A refused message ends on every path the session leaves by, a paused run's among
// them, which holds no pull and hands nothing over. It marks the run returned under the same lock,
// for the loop (endReturnedRefusals).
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

// endReturnedRefusals ends the refused messages of run's session that run owns, or that a returned
// run owns, for reason, once the loop has cancelled run because the session left the relay, when
// run had already returned (relayRun.returned): it returned with the session still this
// listener's and left them, and nothing else ends them now. A run still going ends them itself as
// it returns (settleRefusals), and the cancellation hands it the same reason.
func (m *sessionRelays) endReturnedRefusals(run *relayRun, reason relayCancelReason) {
	m.framesMu.Lock()
	var refusals map[relayRefusal]relayRefused
	if run.returned {
		refusals = m.takeOwnedRefusalsLocked(run)
	}
	m.framesMu.Unlock()
	m.logRefusalsEnded(run.sessionID, refusals, reason)
}

// logRefusalsEnded writes the line of each refused message of sessionID, in stream order, ended
// because the relay lost the session for reason. Each names the delivery count of the message's
// last frame the session answered nak.
func (m *sessionRelays) logRefusalsEnded(sessionID string, refusals map[relayRefusal]relayRefused, reason relayCancelReason) {
	if len(refusals) == 0 {
		return
	}
	now := m.clk().Now()
	inOrder := slices.SortedFunc(maps.Keys(refusals), func(a, b relayRefusal) int {
		return cmp.Or(strings.Compare(a.streamID, b.streamID), cmp.Compare(a.seq, b.seq))
	})
	for _, key := range inOrder {
		// An entry that holds only a class drew no nak the relay saw, and ends with no line.
		if refused := refusals[key]; refused.naks > 0 {
			m.logRefusedFrameEnd(sessionID, key, refused, refused.delivered, reason.String(), now)
		}
	}
}

// logRefusedFrameEnd writes the one line of key, a stored message of sessionID the session
// refused, ended at now: end is done when a later frame of it was answered done, and otherwise the
// reason the relay lost the session (relayCancelReason). delivered is the delivery count of the
// message's last frame the session answered. refused_ms runs from the first refusal to now on the
// relay's clock, and classes names the classes the client sent for the message
// (relayRefusalClassNames), "" for none. relay_machine_id is the relay set's own, as on the
// hand-over line (handOver).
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

// relayCancelReason is why a run ends: the cause whose decision the run recorded first, a stop of
// the run by the loop or the listener's stop, or the run's own lookup of its session
// (sessionRelays.wanted, relayRun.decideEnd). A stop cancels the run's context with it
// (context.WithCancelCause), which sets it atomically with the cancellation and propagates the
// set's own cause to every run under it, so the line the run writes on its way out names it
// (relayRun.endCause), and a person reading that line needs no source to hand. It is an unsigned
// integer over named constants rather than a distinct error per reason because this file already
// names its small sets that way (relayEvent, relayOutcome) and the zero value is a constant of the
// set.
type relayCancelReason uint32

const (
	// relayCancelUnknown: the context carries no cause of this set, which no cancellation of a
	// run or of the set leaves behind; the word keeps the log field readable rather than empty.
	relayCancelUnknown relayCancelReason = iota
	// relayCancelNotOurs: the session is no longer this listener's to relay, because it
	// registered again through another listener or its entry left consumer delivery. Its record
	// stands and so does its consumer, so the messages the run gives back go to that consumer's
	// next pull at once rather than after its ack wait.
	relayCancelNotOurs
	// relayCancelSessionGone: the session has no record in the cache, so no listener relays it
	// (sessionRelays.wanted). A clean stop (sessionDelivery.deleteAfterAnswer,
	// session_consumer_delete.go) and the session reaper (session.SessionReaper.DeleteConsumer)
	// each delete the session's consumer with the record they delete, which is where most relays
	// end, a clean stop being where most sessions end; the messages the run gives back are naked
	// into a consumer the server no longer holds, which drops them, and nothing reports that, a
	// nak being a publish the server answers nothing to. A record that lapsed out of the bucket
	// instead leaves the consumer standing with those messages on it for as long as it stands:
	// the reaper judges the records the cache holds, and a record whose bucket age is under the
	// gone horizon leaves that cache before a pass of it judges the session gone. A bucket
	// `envoy-infra buckets` creates keeps a record for 2 hours (session.BucketMaxAge), past the
	// default horizon (session.GoneHorizon), but one an older build created keeps a record five
	// minutes until ENVOY_SESSION_MAX_AGE raises it.
	// The sweep is what ends such a consumer, one pass after the record left the bucket
	// (sessionConsumerSweep), and the stream's inactive threshold
	// (bus.SessionConsumerInactiveThreshold) is the backstop behind the sweep; until one of them
	// takes it, the session is delivered those messages when it registers again, which is what a
	// laptop that slept through its heartbeats does. The cache reports a record deleted and one
	// lapsed the same way, so the hand-over line names both (relayHandOverLines).
	relayCancelSessionGone
	// relayCancelNewEpoch: the session registered with a new epoch, so a run starting at the ack
	// floor replaced this one.
	relayCancelNewEpoch
	// relayCancelListenerStopping: this listener is stopping, so every relay stops with it.
	relayCancelListenerStopping
	// relayCancelBindingLost: this task lost its machine's durable binding, so it relays nothing
	// until it holds the binding again.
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

// relayHandOverLines is what the one hand-over line of a run that lost its session says for the
// reason it lost it (relayCancelReason): whole once it has given the server back every message it
// held, failed when a nak of one of them, or the drain of its pull, did not reach the server
// (sessionRelays.release, bus.SessionPull.Release).
//
// A session whose record is gone gets lines of its own because no listener relays it
// (sessionRelays.wanted), so the messages the run gives back wait on its consumer instead of
// going to a next owner. What becomes of them turns on how the record went: a stop or a reap
// took the consumer with the record and the server drops the naks, while a record that lapsed
// leaves the consumer standing and the session is delivered those messages when it registers
// again (relayCancelSessionGone). The line names both, since the run has nothing to tell the
// two apart by and a sleeping laptop's line reads as loss otherwise. The other reasons leave
// the session's record and its consumer where they are, so the naks have the server deliver
// those messages to that consumer's next pull at once.
func relayHandOverLines(reason relayCancelReason) (whole, failed string) {
	if reason == relayCancelSessionGone {
		return "session relay stopped; the session has no record, so nothing relays it; the messages it held stand on the session's consumer, which delivers them when the session registers again, and nobody is delivered them where a stop or a reap deleted that consumer with the record",
			"session relay stopped; it could not give the server back every message it held, and the session has no record, so nothing relays it; the messages it held stand on the session's consumer, those it could not give back only once their ack wait passes, and nobody is delivered them where a stop or a reap deleted that consumer with the record"
	}
	return "session relay stopped; it gave the server back the messages it held, so they are delivered again at once rather than after the consumer's ack wait",
		"session relay stopped; it could not give the server back every message it held, and each one it did not is delivered again only after the consumer's ack wait"
}

// relayCancelledFor is why the run on ctx was cancelled, the cause the run's first look at that
// cancel decides where nothing decided its end first (relayRun.endCause). A stop cancels the whole
// set's context (sessionRelays.stop), whose cause every run's context carries, so a run that
// returned before the loop reached stopAll still says that the listener is stopping.
func relayCancelledFor(ctx context.Context) relayCancelReason {
	reason, ok := context.Cause(ctx).(relayCancelReason)
	if !ok {
		return relayCancelUnknown
	}
	return reason
}

// relayRun is one start of a session's relay: it runs until it is stopped or replaced. A run whose
// session stops answering pauses (relayPaused) and goes on probing it.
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
	relay    *relayRecord
	returned bool
	// done is closed once the run's goroutine has returned.
	done chan struct{}
	// lockedAt is when the run's last restart took the session's lock, on the relay's clock, after
	// its waits for a restart turn and for that lock, so time spent in line is no part of how long
	// the run served. heardAt is when the pull that restart started last heard the server, on the
	// same clock, as relayNATS read it before it detached or stopped that pull; zero when that pull
	// heard nothing from the server. The relay clears heardAt before each relayNATS, so a call that
	// starts no pull leaves it zero. The run served from lockedAt to heardAt (sessionRelays.relay).
	// sentFrame is whether the run has sent a frame since lockedAt. Only the run's own goroutine
	// reads or writes them.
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
	// listedAt is the mark taken before that list. gain is the evidence of the bind whose gain
	// started the run (sessionRelays.gain), which its relay keeps, nil for a run no gain started.
	listed   *jetstream.ConsumerInfo
	listedAt uint64
	gain     *bindEvidence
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
	// exitMu orders the run's return against the loop's wakes. exiting is set under it once the
	// run returns, and a wake the loop sends after that is refused (relayRun.wake), so the loop starts
	// a run in its place; a wake sent before it is taken by the exit (relayRun.exit), which asks the
	// loop for that run. A registration heard while the run was returning is never lost.
	exitMu  sync.Mutex
	exiting bool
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

// wake has a run waiting to retry restart at once, and one paused on a frame sent before heard
// probe that frame at once (sessionRelays.relay): the session registered, or at the edge claimed
// a role, at heard, that registration's or claim's mark (sessionDelivery.mark). The run holds the
// highest mark of the wakes it has not taken yet (relayRun.resume), and its pause takes a wake
// only for a registration heard after the frame it paused on went out (waitPause), so a wake sent
// while the run relays ends the next pause only when the frame that pause is about went out
// before it. A wake sent before a restart that starts the run's pull is dropped (dropWake); one
// sent after that restart is kept, and ends the retry wait of a failure after it at once when its
// registration came after that restart (waitRetry). It reports false, sending nothing, once the
// run is returning: the caller then starts a run in its place.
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
	// wake alone sends on resume, and only under exitMu, so once the waiting mark is taken the
	// buffer has room for the higher of the two.
	r.resume <- heard
	return true
}

// exit marks the run as returning, and reports the wake waiting for it, by its mark, if one is and
// the run owes it a restart (relayRun.owes): a registration, or at the edge a role claim, the loop
// heard since the run last took a wake or its last restart started its pull (dropWake), for which
// no run would start otherwise. A wake its last restart already read is dropped here, as the retry
// wait drops it (waitRetry): a run in its place would restart the consumer for nothing new.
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

// owes reports whether a wake of mark heard (sessionDelivery.mark) is owed a restart: the
// registration, or at the edge the role claim, it is for came after the run's last restart took
// its mark (relayRun.restartedAt), so that restart did not read it. One at or below that mark took
// the session's lock before that restart did, which then read its row, so it is owed nothing. The
// loop sends such a wake whenever it takes a registration's own entry write alone, starts the run
// on it, and hears the registration only after that run restarted
// (TestSessionConsumerNewEpochHeardAfterTheRunRestartedRestartsNothing).
func (r *relayRun) owes(heard uint64) bool {
	return heard > r.restartedAt.Load()
}

// restartedBefore reports whether the run's last restart at the ack floor took its mark before
// heard, a registration's (sessionDelivery.mark), so the registration's new epoch restarts it: that
// restart may have read the session's topics and consumer, and the run sent frames, before the
// plugin subscribed the connection the registration names. A run that has not restarted yet reads
// both after, and so does one whose restart took its mark after heard, which every run that
// registration's own entry write started does: the loop can hear the registration only after such
// a run has restarted and sent frames, and a second restart would send the session every unacked
// message again and forget the frames it is answering. A run with no mark recorded when the loop
// reads it had not restarted when the registration took the session's lock: a restart records its
// mark before it releases that lock, and the registration took heard under it
// (sessionRelays.restart).
func (r *relayRun) restartedBefore(heard uint64) bool {
	at := r.restartedAt.Load()
	return at != 0 && at < heard
}

// dropWake drops a wake that is waiting for the run, if one is. Its callers are the two pull
// restarts (sessionRelays.restart), each of which states why the wake it drops is owed nothing.
// A pause drops no wake as it begins: it weighs each wake by its mark (waitPause).
func (r *relayRun) dropWake() {
	select {
	case <-r.resume:
	default:
	}
}

// waitPause waits out a paused run's backoff, d, a wake whose mark is above from, the mark of the
// frame the run paused on (relayRun.pausedOn), a reply to its retained probe, or the end of the run.
// It reports whether the run goes on, and whether a registration or claim ended the wait.
//
// A wake above from ends the pause at once, whether the loop sent it before the pause began, while
// the probe that paused waited for its receipt, or during the pause: the registration, or at the
// edge the role claim, came after that frame went out, which may have been before the session
// opened the relay subject the registration holds, so the relay sends that frame again at once
// (sessionRelays.relay). A wake at or below from is taken and dropped: its registration came
// before the frame went out, so the frame went to the relay subject that registration holds and
// the session left it unanswered. That registration has had its probe, and a session that
// registers and never answers is sent its oldest frame once per registration, not every receipt
// wait.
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

// waitRetry waits out a run's retry backoff after a failed call or pull, d, a wake the run owes a
// restart (relayRun.owes), or the end of the run, and reports whether the run goes on. It takes
// every wake sent since the run's last restart started its pull, one sent before the wait began
// included: a registration, or at the edge a role claim, heard while the failed call or pull ran
// restarts the run at once. A wake for one that restart already read is dropped, and the wait goes
// on: such a wake can come after the restart started its pull, past dropWake. Taken, it ended the
// retry wait of the run's next failure at once, so a run whose pull a next owner's restart ended
// (409 Consumer Deleted) restarted beside that next owner rather than after its backoff, and
// pulled the consumer the next owner had just created again. A pause takes only a wake heard
// after the frame it paused on (waitPause).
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

// relayFrame is a frame a NATS relay sent and the session has not answered with done or nak.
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
	answered   bool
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
	// probed marks a frame retained across a pause (rememberProbe), under framesMu:
	// onReply never calls its acker directly; settleProbeBeforeRewind fences Ack and honors
	// nakUntil before the full rewind.
	probed       bool
	probeReply   string
	probeReceipt bool
	nakUntil     time.Time
	// noticeReply is the reply subject the frame's notices go under, a token of its own that maps
	// to the frame's token (sessionRelays.noticeFrames), "" until the bus first refuses the frame
	// for its size (sendFrame). A session's answer under it is to a notice, under reply to the
	// whole frame, so the relay can tell which form a done settles, though a probe may send either
	// form under the frame's one token.
	noticeReply string
	// A frame that owes no receipt needs no envelope decode at publish.
	receipt bus.KeptReceipt
	item    contracts.Envelope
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

// startSessionRelays starts the relay of delivery's session consumers and makes it delivery's
// relay (sessionDelivery.relay). It relays nothing until setOwned(true).
// bindings is the listener's holder of its binds' evidence, nil for a test that keeps none.
//
// An edge listener's relay (cfg.edge set) takes its receipts under its own machine's receipt
// family (natsgrant.EdgeRelayReplyPrefix) and a nuid of its own rather than under a reply inbox:
// the session of an edge listener answers its frames over its relay socket, whose replica may be
// another machine's, and the edge's grant publishes every machine's receipts and subscribes only
// its own machine's, and no reply inbox (natsgrant.Edge). So the replica serving the socket
// publishes the client's receipt on the owner's subject, which the owner alone reads. Its
// consumers hold at most relayEdgeInFlight frames in flight; it is started before /v1 opens, so
// before any consumer is created.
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

// clk returns the relay's clock, or the wall clock if none was set.
func (m *sessionRelays) clk() clock.Clock {
	if m.clock == nil {
		return clock.Real()
	}
	return m.clock
}

// setOwned records whether this task holds its machine's durable binding. Gaining it starts the
// relay of every session the cache holds for this machine, each restarted at its ack floor; losing
// it stops every relay. The consumer sweep hears of each gain and loss (sweep), so that its next
// pass after a gain waits for the list the loop makes for it.
//
// The change and its notice to the loop are made together under eventsMu, so the loop never reads
// one without the other, and the sweep hears of the change under that lock too, so it hears of a
// gain before the loop can make that gain's list. A change from owned to not owned also sets the
// loss latch (ownershipLost), which a later true leaves set and a repeated false sets no second
// time: the loop drains it with stopAll before it reads ownership again or starts a gain's relays,
// so a loss and a gain that reach the loop together still end every relay of the binding that was
// lost. Neither transition changes the marks' epoch: each actual holder read does (bindEpoch).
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

// registered implements sessionRelay: the session registered, or at the edge claimed a role through
// this listener, at heard, that registration's or claim's mark (sessionDelivery.mark). A relay that
// ended starts again; one that waits to retry starts again at once, and one paused on a frame sent
// before heard probes that frame at once (relayRun.wake); and a new epoch restarts it at the ack
// floor, unless it restarted after heard (relayRun.restartedBefore). floor is what the
// registration read of the session's consumer where it found it standing, the zero floor
// otherwise (relayConsumerFloor), which a relay that goes on takes (apply).
func (m *sessionRelays) registered(sessionID string, epochChanged bool, heard uint64, floor relayConsumerFloor) {
	event := relayResume
	if epochChanged {
		event |= relayRestart
	}
	m.enqueue(sessionID, event, heard, floor)
}

// onChange hears every change to a session's cached entry, bound or not. A session the cache then
// holds no record of has departed, which drops its stamped machine mark (relayMoveMarks.departed);
// a change whose previous entry names consumer delivery on another machine id and whose new entry
// names this one has moved the session here, which sets a stamped mark, as this process's own
// registration would (relayMoveMarks.cacheChanged), whichever process of the machine served the
// registration. An entry the cache first loads, with no previous entry, sets none. While this
// process holds the binding, the loop is told of the change.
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

// enqueue tells the loop event about sessionID, with heard, the mark of the registration or role
// claim it is for, or 0, and floor, what a registration read of the session's consumer, or the zero
// floor. The flags merge with those the loop has not taken yet, the highest mark stays: a resume's
// as woke, a restart's as heard; and a floor replaces the one the loop has not taken yet, which
// the zero floor leaves (relayNotice).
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

// stop stops every relay and waits, within ctx, for the relay loop and every run to return, and for
// every line onReply started off its callback (lines) to be written; a run
// stopped while it pulls returns the messages it holds with a nak before it ends (release). The
// hand-overs' one wait ends handOverWait after the stop began, or when stop returns, so a stop on a
// hub that answers nothing spends no longer on them than that. When ctx ends first, stop warns and
// returns while that work still runs, so a run still going may then publish a frame, have one acked
// on the session's done reply (onReply) or nak what it holds. The session-consumer connection is
// drained after it (sessionDelivery.drain).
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

// loop applies the relay's events in order until the relay stops, and prunes the lapsed entries of
// the session cache every relayPruneInterval.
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
			// Each lapse it finds is a change, which onChange hears.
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
			// stop has begun; the cancellation it makes next ends the loop, whose stopAll names
			// the listener's stop as every relay's cause.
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
			// A session whose entry is not on consumer delivery and that has no relay to stop needs
			// nothing (wanted).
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

// apply makes sessionID's relay match its entry and notice: started when the session is this
// listener's to relay, stopped when it is not, started again when it registered or, at the edge, claimed a role
// here and the run ended or is returning on its own (relayRun.wake), restarted at the ack floor on
// a new epoch registered after the run's last restart (relayRun.restartedBefore), and otherwise
// woken with the mark of that registration or claim (relayNotice.woke), which restarts at once a
// run waiting out a retry, and has a run paused on a frame sent before that mark probe that frame
// at once (relayRun.waitPause). A run that ended or is returning is started again only for a
// registration or claim its last restart did not read (relayRun.owes).
func (m *sessionRelays) apply(sessionID string, notice relayNotice) {
	event := notice.event
	run := m.relays[sessionID]
	if ours, why, revision := m.wanted(sessionID); !ours {
		var ended relayCancelReason
		m.framesMu.Lock()
		if run != nil {
			ended = run.stop(m.ctx, why)
		}
		// The stop and the delete share one hold of framesMu, so no reply settles a proof of the
		// stopped run between them (settleProofLocked).
		delete(m.proofs, sessionID)
		m.framesMu.Unlock()
		if run != nil {
			delete(m.relays, sessionID)
			m.endReturnedRefusals(run, ended)
			// The session is no longer this listener's to relay, so its relay ends: at once where
			// its run returned already, and at the run's exit otherwise (endRelayOf).
			m.endRelayOf(run, ended)
		}
		m.consumerCounts().left(sessionID)
		m.forgetRepositoryGap(sessionID)
		// A run of give-backs of a session that leaves ends unlogged: no mark write of it lands here.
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
	if event&relayRestart != 0 {
		m.framesMu.Lock()
		if proofs := m.proofs[sessionID]; proofs != nil && proofs.receiver != m.receiptReceiver(sessionID) {
			delete(m.proofs, sessionID)
		}
		m.framesMu.Unlock()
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
			// The run is returning on its own: a run in its place takes the registration.
			m.start(sessionID, run, cause, runReplacedReturning)
		}
	}
}

// pruneAdmissions forgets, as of now, the edge admission of each session the cache holds no entry
// of (session.SessionRegistry.Get) that this replica admitted more than edgeAdmissionGrace ago
// (edgeAdmissions.prune): a session that deregistered, or whose entry lapsed, keeps no admission
// here.
func (m *sessionRelays) pruneAdmissions(now time.Time) {
	gone := func(sessionID string) bool {
		_, err := m.sessions.Get(sessionID)
		return err != nil
	}
	m.delivery.admissions.prune(now.Add(-edgeAdmissionGrace), gone)
}

// stopAll stops every relay for reason: the listener is stopping, or the machine's durable binding
// went. Each caller names its own, so the line a stopped run writes says which happened, unless
// the run's own lookup, or the listener's stop that cancelled every run, decided its end first
// (relayRun.stop). Each relay ends once (endRelayOf): at once where its run returned already, and
// at its run's exit otherwise.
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

// wanted reports whether this listener relays sessionID: it holds its machine's durable binding,
// and the session's entry records consumer delivery and names this machine. The reason it
// answers beside that is the cause its caller offers for the run's end (relayRun.decideEnd),
// taken from the very lookup that judged the session rather than from a second one, which the
// session could have changed under; it is relayCancelUnknown for a session this listener does
// relay. The revision is that of the session's newest record the lookup read
// (session.SessionRegistry.GetRevision), 0 where it read none, as for a listener that does not
// hold the binding.
func (m *sessionRelays) wanted(sessionID string) (bool, relayCancelReason, uint64) {
	if !m.owned.Load() {
		return false, relayCancelBindingLost, 0
	}
	// GetRevision answers nats.ErrKeyNotFound and nothing else: the cache holds no record of the
	// session, or holds one the bucket's maximum age has passed (session.SessionRegistry.Get).
	entry, revision, err := m.sessions.GetRevision(sessionID)
	if err != nil {
		return false, relayCancelSessionGone, revision
	}
	if entry.Delivery != session.DeliveryConsumer || entry.MachineID != m.machineID {
		return false, relayCancelNotOurs, revision
	}
	return true, relayCancelUnknown, revision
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

// start starts a run of sessionID's relay, once the run it replaces, previous, has returned. A run
// started by the burst of gaining the durable binding takes the session's listed consumer and the
// evidence of the bind that gain came with (sessionRelays.gain).
//
// The run joins previous's relay, unless the finisher ended that relay or is about to, or
// previous's end was decided for a cause that ends it, and writes its run_replaced record for
// replaced; otherwise, and where there is no previous run, it starts a new relay with a new id and
// identity record, which cause made and whose first successful start writes its relay_start record
// (relayFor, relayStarted). Each run has an id of its own, and its context carries both ids, and
// the id of the bind whose gain made the relay, to its pulls (bus.WithPullOrigin), which the
// observation build's pull observer reports. When the run returns, its exit calls the relay
// finisher with the cause it returned for (runExited), before it takes a wake the loop sent
// meanwhile, so a registration that starts a run in its place finds the relay ended where that
// cause ended it.
func (m *sessionRelays) start(sessionID string, previous *relayRun, cause relayStartCause, replaced runReplacedCause) {
	ctx, cancel := context.WithCancelCause(m.ctx)
	m.runStarts++
	run := &relayRun{sessionID: sessionID, id: nuid.Next(), cancel: cancel, done: make(chan struct{}), resume: make(chan uint64, 1), replied: make(chan struct{}, 1), listed: m.listed[sessionID], listedAt: m.listedAt, gain: m.gain, startID: m.runStarts}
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
	// The observation build records the run as its session's latest here, by the ids ctx carries;
	// every other build records nothing.
	observeRunStart(ctx, sessionID, run.done)
	m.relays[sessionID] = run
	m.runs.Go(func() {
		defer close(run.done)
		// A run replaced is always stopped first, so it returns promptly; the wait keeps two pulls
		// of one consumer from overlapping.
		if previous != nil {
			<-previous.done
		}
		cause := m.relay(ctx, run)
		if ended := run.endCause(ctx); ended != relayCancelUnknown {
			cause = ended
		}
		m.runExited(run, cause)
		if heard, woken := run.exit(); woken && ctx.Err() == nil {
			// The loop heard a registration while the run returned on its own.
			m.enqueue(sessionID, relayResume, heard, relayConsumerFloor{})
		}
		observeRunExit(ctx, cause)
	})
}

// relay runs one session's relay until it stops or loses ownership. It restarts at the ack
// floor after a failed call or pull, with a wait that doubles from relayRetryFirst to relayRetryMax.
// A registration or an edge role claim through this listener can cut that wait short.
// After a pause, the wait doubles from pauseFirst to pauseMax. Only a registration or claim heard
// after the frame it paused on went out can cut that wait short (relayRun.waitPause), and the
// relay then probes that frame at once, as the backoff would have: it keeps the consumer unless
// the probe finds the filter changed since the run's last restart (probeNATS).
//
// A run whose pull went on hearing the server, a message or a status such as a heartbeat
// (bus.SessionPull.HeardServer), until at least relayRetryMax after its restart took the session's
// lock ends that failure episode, so the next failure waits from relayRetryFirst again. The run is
// measured to the last moment its pull heard the server (relayRun.heardAt), not to the moment
// relayNATS returns: a pull that stalls (bus.ErrSessionPullStalled) has heard nothing for twice its
// heartbeat, as long as relayRetryMax, and a detach's drain comes after the run stopped serving, so
// neither counts as serving. A run whose pull never heard the server keeps the wait it had.
//
// A pull the connection's reconnect ended, or a restart's request lost with its connection
// (relayReconnected: pullEnded, storedFilterFailed, the settle, restartFailed), waits for that
// connection instead, holding nothing: the restart returned with the session's lock and its turn
// released, so a registration of the session, or another session's restart, takes either at once
// while this relay waits (bus.Reconnected, on relayRun.connLost). Once that wait ends the relay
// restarts at the session's ack floor at once and puts the retry backoff back to relayRetryFirst,
// since a single loss says nothing about the session or its consumer. A wait that ends with the
// connection still not back - its client stopped, its dial of a closed connection's replacement
// failed, or a loss that names no client to wait for - restarts at once as well, and the restart
// says which.
//
// When two losses of the same connection come in a row and the second ends within relayRetryFirst
// of its restart taking the session's lock (relayRun.lockedAt) with no frame sent since
// (relayRun.sentFrame), the relay waits out the retry backoff once the connection is back instead,
// doubling from relayRetryFirst to relayRetryMax, so repeated quick losses do not spin: a link that
// flaps faster than a restart, or a slow read of the connection's status while the bus is unsure
// of what nats.go last reported (a dropped status report), loses every restart at once though the
// connection reads back. The time a restart waited in line for its turn or the session's lock is
// no part of how quickly it was lost. The main and session-consumer connections reconnect apart
// (relayRun.connLostOnMain), so a loss of one after the other came back starts no such wait.
//
// A run that returns holding a pull that itself ended, lost with its connection or failed, with
// its frames (relayRun.lost), hands them over when it lost its session, as a run that loses its
// session while it pulls does (relayNATS, handOver): it was cancelled, or it found the session no
// longer this listener's. Any other return forgets the frames and stops the pull, which leaves
// their messages to their ack wait, as a pull that ends for a reason of the run's own does
// (forget).
//
// A run whose session left this listener's relay, by a cancellation for any reason but a new epoch
// or by its own lookup, ends the session's refused messages as it returns, after any hand-over
// (settleRefusals); one replaced for a new epoch, or that returns with the session still this
// listener's, leaves them for the session's next run.
//
// The pause is logged once an episode: the line is written for the first pause since the session
// last answered a frame, not for each probe that found it silent again. A pause a registration
// cut short is logged once an episode too, with the backoff it cut short. Each time a paused run
// leaves its probe for the full restart it writes one line naming why (logRewind).
//
// It answers the cause that decided the run's end when its own check of the session (wanted) ended
// it (relayRun.decideEnd), and relayCancelUnknown for every other return: the cause of a cancelled
// run is its end's (relayRun.endCause).
func (m *sessionRelays) relay(ctx context.Context, run *relayRun) relayCancelReason {
	// sessionLost is set, with the reason, once the run's own lookup finds its session no longer
	// this listener's (wanted, below) and the cause that decided the run's end ends its relay
	// (relayEndedBy): a run whose end a new epoch's stop decided first is replaced, and the session
	// stays. The deferred settle runs after the hand-over deferred below it.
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
	// A quick second loss waits out the retry backoff only when it is a loss of the same
	// connection as the first: the main and session-consumer connections reconnect apart, so moving
	// from one outage to the other starts no failure backoff.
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
			// The wait holds nothing; however it ends - the connection back, its client stopped, a
			// dial of a replacement that failed, or a loss that names no client to wait for - the
			// relay restarts as after any loss, and the restart says which.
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
				// The session answered a frame since the last pause: this one is a new episode.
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
			// A registration heard after the paused frame went out earns the probe at once, not
			// a restart: the restart would send the session the frames after the probe's again
			// before it answered any, and create the consumer again at its ack floor.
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
			// A run that holds a lost pull here is ending as surely as a cancelled one, and a run
			// that returned with no hand-over would leave every message it holds to its ack wait.
			// So it hands them over now, naming the cause that decided the run's end.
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
		// Every call made under the lock is made under a context marked so (bus.WithLockHeld): a
		// read made while the main connection is down answers the loss at once, unsent, and the
		// relay's loop waits for the connection holding nothing (storedFilterFailed).
		locked := bus.WithLockHeld(callCtx)
		filter, _, err := m.storedFilter(locked, sessionID)
		if err != nil {
			unlock()
			return m.storedFilterFailed(run, err)
		}
		// A keep sends no call at all (bus.SessionConsumers.KeepListed): nothing of this filter
		// lands on the server, so there is nothing for a fence to hold. A restart the row moved
		// under is the one below.
		start, kept, err := m.delivery.consumers.KeepListed(locked, sessionID, filter, listed)
		// Recorded before the unlock (relayRun.restartedAt).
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
				// Once the pull has started, an earlier registration is already reflected: it
				// wrote its row before this restart read the session's stored topics under the
				// session's lock, or made its own consumer calls under that lock after the
				// restart's. So its wake is dropped, and a retry after a later failure has nothing
				// to start at once for: kept, it ended the next failure's retry wait at once, and
				// the failure after that waited the doubled backoff in full.
				run.dropWake()
				return start, pull, relayRetry
			}
		}
		if err != nil {
			return m.restartFailed(ctx, run, err)
		}
	}
	// A pull of the run that itself ended and that the run keeps (relayRun.lost) is detached
	// here, on its connection once that is connected, before the restart reads the consumer. The
	// relay's loop waited for that connection to come back, holding nothing, before it called this
	// restart (relayReconnected), but the connection can drop and come back again before this
	// point, so the detach waits for it again (SessionPull.WaitConnected); that wait and the wait
	// for its drain, bounded as a restart's calls are (relayRestartCallBudget), hold neither the
	// session's lock nor the restart's turn. A reconnect subscribes the kept pull's inbox again on
	// the new connection, so a pull request of it the server still holds can take a message again,
	// into that subscription. Detached before the read, a message it took there is queued in the
	// pull and awaits an ack at the server when the restart reads the consumer, so the restart sees
	// it in NumAckPending and creates the consumer again at its floor, which delivers it again at
	// once; and at the read this connection's subscription reaches no request of the pull. The
	// detach takes away only that subscription, not the old connection's, so the restart below is
	// bus.SessionConsumers.RestartAtFloorDroppingRequests, as restart's doc says. A wait that gives
	// up while that connection is still reconnecting reads nothing: the restart returns
	// relayReconnected with the pull's loss (SessionPull.Lost), so the relay's loop waits for that
	// connection holding nothing and the next restart detaches the pull, rather than reading the
	// consumer on a connection that may come back between the wait and the read with the pull
	// subscribed there again. A pull whose connection was closed, or whose client stopped, is not
	// detached and is no reason to wait: no reconnect subscribes a closed connection's inbox again.
	// The detach's error is not read here: a hand-over's Release answers it. The keep of a listed
	// consumer above needs none of this: it is the run's first restart, before any pull of it ended.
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
	// The restart takes a turn (relayRestartLimit) first and its session's lock second, and only
	// then starts its calls' timeout, so the time it waited in line times nothing out. A
	// registration takes no turn, only the lock, so its consumer calls never wait behind the
	// restarts waiting for one.
	select {
	case m.restarts <- struct{}{}:
	case <-ctx.Done():
		return bus.SessionConsumerStart{}, nil, relayEnded
	}
	defer func() { <-m.restarts }()
	unlock := m.delivery.locks.lock(sessionID)
	run.lockedAt, run.sentFrame = m.clk().Now(), false
	// A create of the session's consumer in flight (consumerCreate) is the one create the session
	// gets: this restart would find no consumer, or create one beside it at a start a restart left
	// pending. The relay pauses, and the create's landing starts it (sessionDelivery.land).
	if m.delivery.inFlight(sessionID) != nil {
		unlock()
		m.logger.Info("session relay paused: the session's consumer create is in flight; its landing starts the relay", slog.String("session_id", sessionID))
		return bus.SessionConsumerStart{}, nil, relayEnded
	}
	at := m.delivery.mark()
	callCtx, cancel := clock.WithShownTimeout(m.clk(), ctx, relayRestartCallBudget())
	defer cancel()
	// Every call made under the lock and the turn is made under a context marked so
	// (bus.WithLockHeld): a read made while the main connection is down answers the loss at once,
	// unsent, rather than waiting for the connection with both held, and the relay's loop waits for
	// it holding neither (storedFilterFailed, relayReconnected).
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
	// A restart the server answered with a refusal left no filter of this row on the consumer; a
	// restart whose answer did not come back may have created it on that filter, so it is settled
	// against the bucket's newest row like one that answered (consumerCallAnswered).
	var settleLost error
	if err == nil || !consumerCallAnswered(err) {
		settleLost = m.settleFilter(locked, sessionID, revision)
	}
	// The mark is recorded before the unlock, as after the keep above, for a restart that goes on
	// to pull.
	if err == nil && settleLost == nil {
		run.restartedAt.Store(at)
	}
	unlock()
	// A landed restart whose settle lost its connection waits for that connection in the relay's
	// loop (relayReconnected) and restarts from the bucket's newest row once it is back, which
	// settles the filter again. It does not wait here: the restart's turn (m.restarts) is held
	// until this call returns, and a wait for the connection made with it held would keep the
	// restarts queued behind it waiting through the outage.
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
			// Once the pull has started, an earlier registration is already reflected, as after
			// the keep above, so its wake is dropped.
			run.dropWake()
			return start, pull, relayRetry
		}
	}
	return m.restartFailed(ctx, run, err)
}

// recordLastFloor writes, in the fresh mode, the floor of the consumer a restart kept as the
// session's last floor in its selection record (bus.SessionConsumers.RecordLastFloor), at each
// run of the relay: a current the server later removes is then created again after that floor,
// rather than at the start it was created at, by a registration that brings no resume point (one
// that brings one comes back after its resume point). A consumer the restart created has
// delivered nothing, and its record's start is its floor already. The relay writes it once its
// restart has returned (relayNATS), holding neither the session's lock nor a restart turn, so a
// write that lost the session consumers' connection waits for that connection and is made again,
// within ctx (bus.Reconnected): left unwritten, the record's older start would stand until the
// relay's next restart, and a current the server removed meanwhile would be created again at that
// start and deliver again what the session had acknowledged. A write that fails otherwise, or
// whose wait ends without the connection, is logged and changes nothing else: the record's start
// still stands.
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

// relayRestartCallBudget bounds a relay restart's consumer calls: sessionConsumerCallTimeout, or
// storeRequestWait in a test build that set storeRequestWaitBuild (storeRequestWaitOr), the wait
// that build gives a registration's own consumer call too.
func relayRestartCallBudget() time.Duration {
	return storeRequestWaitOr(sessionConsumerCallTimeout)
}

// storedFilter is the filter of sessionID's consumer for its stored interest topics, with the KV
// revision of the interest row it was built from, read within ctx under the session's lock, which
// the caller holds; or the error of the read or of the judgement that failed, which it logs unless
// its connection was lost (storedFilterFailed).
//
// The row is read from the bucket and not from the watched cache (storedTopics): a registration
// on another listener may have added a topic this listener's watch has not delivered
// yet, and a restart filtering on the cached row would drop a topic that registration was
// answered 200 for while keeping the consumer's position, at the cost fenceFilterWrite's doc
// states. The revision is what the write of this filter is fenced on (settleFilter).
//
// The session-consumer connection reconnects on its own, so the restart its reconnect starts can
// come while the main connection is still reconnecting. The restart marks ctx as made under the
// session's lock (bus.WithLockHeld), so a read made then sends nothing and answers the loss at once
// (bus.BoundedOn, through storedTopics' RefreshAt) rather than waiting for the main connection with
// the lock and the turn held, and the relay's loop waits for it holding neither
// (storedFilterFailed). A read whose reply the main connection's drop lost ends at the drop
// (bus.ErrRequestLostWithConnection).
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

// storedFilterFailed is the outcome of a restart whose read of the session's interests failed with
// err (storedFilter), once it has released the session's lock: relayReconnected when the read's
// connection was lost, and relayRetry, which storedFilter has logged, otherwise.
func (m *sessionRelays) storedFilterFailed(run *relayRun, err error) (bus.SessionConsumerStart, *bus.SessionPull, relayOutcome) {
	if errors.Is(err, bus.ErrRequestLostWithConnection) {
		return bus.SessionConsumerStart{}, nil, m.connectionLost(run, "read the session's interests", err, true)
	}
	return bus.SessionConsumerStart{}, nil, relayRetry
}

// connectionLost records err, a request of run whose connection was lost while it did what doing
// names, for the relay's wait for that connection (relayReconnected, relayRun.connLost), and logs
// it. onMain identifies the interests/settle connection rather than the session-consumer connection.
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
	// The restart's own write is this fence's first pass: it is made, or may have been made,
	// before the fence runs, so that pass answers it as the write it is (filterWriteLanded) and
	// sends nothing, and the passes after it correct it from the bucket's newest row.
	restart := true
	var lost error
	end := m.delivery.fenceFilterWrite(ctx, m.registry, sessionID, filterAfterRestart, func() (uint64, filterWriteOutcome) {
		if restart {
			restart = false
			return wrote, filterWriteLanded
		}
		// Each failure is logged where it is met; a relay restart has no client to answer.
		revision, outcome, err := m.delivery.storedFilterStep(ctx, m.registry, sessionID, filterAfterRestart)
		lost = cmp.Or(lost, lostConnection(err))
		return revision, outcome
	})
	return cmp.Or(lost, lostConnection(end))
}

// restartFailed is the outcome of a restart (sessionRelays.restart) whose call or pull failed
// with err. A call lost with its connection (bus.ErrRequestLostWithConnection) is relayReconnected,
// as a pull lost that way is (pullEnded): the relay waits for the connection holding nothing and
// sends the call again once it is back, and the backoff a failure of the session's own would earn
// says nothing about it. A second loss in a row within relayRetryFirst of taking the session's lock
// (relayRun.lockedAt), with no frame sent since (relayRun.sentFrame), waits out the retry backoff
// once the connection is back instead (sessionRelays.relay).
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

// rememberProbe orders the pause transition with replies. A reply that already answered the
// selected frame leaves the normal loop running; one after the transition wakes the pause. The
// run's other frames are forgotten as a pause forgets them: a late reply to one counts once in
// its relay's record and moves no acknowledgement (forgottenLocked), and the drop writes its
// forget record.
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

// retireProbe atomically retires the retained probe token and detaches run.probe under framesMu.
// A reply arriving after this commit point moves no acknowledgement: it counts once in its
// relay's record, as a reply to any frame a pause forgot does (forgottenLocked), and the retire
// writes its forget record.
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

// probeIncarnation is what a probe's reads say of the delivery its frame was pulled from
// (probeIncarnationMatches).
type probeIncarnation uint8

const (
	// probeMatches: the consumer, the stream and the stored message at the frame's sequence are
	// the ones the frame was pulled from, so the frame's acker still answers that delivery.
	probeMatches probeIncarnation = iota
	// probeMismatch: a read answered that one of them is gone or another: the consumer is not
	// found or has another name or creation time, the stream carries another identity or none,
	// or the message is not found or is another. Only a full restart delivers from there.
	probeMismatch
	// probeUnknown: a read failed without such an answer, as one the hub did not answer within
	// the call budget or one lost with its connection does. Nothing is known to have changed.
	probeUnknown
)

// probeIncarnationMatches reads whether the consumer incarnation, the stream identity and the
// exact stored message at frame's sequence still match what was originally pulled, and returns
// the consumer and the message it read when they do. A read that failed without answering is
// logged. Caller holds the session lock.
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

// logRewind writes the one line of a paused run of sessionID that leaves its probe for the full
// restart at the ack floor (relayRewind), naming why (relayRewindCause).
func (m *sessionRelays) logRewind(sessionID string, cause relayRewindCause) {
	m.logger.Info("session relay ends its pause probe and restarts at the ack floor",
		slog.String("session_id", sessionID),
		slog.String("cause", cause.String()))
}

// settleProbeBeforeRewind retires the probe, honors its NAK delay on the relay clock, and
// settles a done reply only when the consumer, stream and stored message still match.
// It reports whether the run goes on, and, where its own check finds the session no longer this
// listener's (wanted), the cause that decided the run's end (relayRun.decideEnd),
// relayCancelUnknown otherwise.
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

// reserveProbeTakeover and onReply compete for the retained frame's reply token. The reserve
// forgets the run's tokens as a pause forgets them: a late reply to the copy the session holds
// counts once in its relay's record and moves no acknowledgement (forgottenLocked), so onReply
// cannot settle the delivery the takeover settles, and the drop writes its forget record.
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
	// The reads below are made under the session's lock, so one made while its connection is down
	// answers the loss at once (bus.WithLockHeld), and the probe stays paused (probeUnknown).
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
	// A filter changed since the run's restart changes the messages between the ack floor and
	// the probe's: one the new filter adds below the probe's would reach the session after it.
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
	if err := m.sendFrame(callCtx, run, msg, frame); err != nil {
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
	// A registration heard during the receipt wait does not cut the wait short: once it passes,
	// the pause takes that registration's wake and probes again at once (waitPause).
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

// relayNATS restarts a session's consumer at its ack floor and sends its messages in stream
// order. At the oldest unanswered frame's receipt deadline it keeps that frame alone as a probe,
// drops the rest of the pull, and pauses. Silence then costs only a revalidated resend of that
// frame, and so does a later registration; a reply takes the normal full restart before any later
// delivery.
//
// A pull lost with its connection (bus.ErrSessionPullReconnected) ends at that connection event,
// without waiting for a pull stall, and returns relayReconnected, after which the relay waits for
// that connection holding nothing (pullEnded).
//
// A frame NATS refuses as past the server's max payload (bus.ErrTooLarge) is refused again at
// every send: the frame adds its headers to a stored message that fits the limit alone. The relay
// sends the session a notice in the frame's place, under the frame's headers and a reply subject
// of its own that maps to the frame (noticeReply), and goes on to the next message, and the
// session's answer to the notice settles the message (publishFrame). A notice that cannot be
// built or published fails the frame, and that failure restarts at the ack floor, as any other
// failed publish does.
func (m *sessionRelays) relayNATS(ctx context.Context, run *relayRun) relayOutcome {
	sessionID := run.sessionID
	// An edge listener relays a session only on the projects of the token it admitted the
	// session's registration or role claim on, which it holds in memory (edgeAdmissions) and never
	// reads back from the session's record. A session no registration or claim of reached this
	// listener since it started - one this replica's restart forgot, one whose record names this
	// machine and was written by neither here, or one whose admission was forgotten after its entry
	// left the cache (pruneAdmissions) - is relayed nothing, and its messages wait in its consumer
	// until it registers or claims a role through this listener, which records the admission and
	// starts the relay again (apply).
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
	// A pull that itself ended (relayRun.lost) is given up once a restart has started this one:
	// this pull has published nothing yet, so every frame the run holds is the ended pull's, and
	// the restart at the ack floor delivers their messages again. A restart that failed, and the
	// retry wait after it, kept them, so a run that lost its session meanwhile handed them over
	// (sessionRelays.relay).
	if run.lost != nil {
		m.forget(run, relayForgetPullEnd)
		run.lost.Stop()
		run.lost = nil
	}
	// A run whose context was cancelled lost its session: the session was deregistered or
	// reaped, it moved to another listener, the machine's durable binding was lost, the listener
	// is stopping, or a new epoch replaced the run. Such a run returns everything it holds
	// (handOver). One whose pull itself ended (endedByPull), lost with its connection or failed,
	// keeps the pull and its frames, since the run can still lose its session before its next
	// restart starts a pull (relayRun.lost, sessionRelays.relay). A pause keeps only its probe and
	// forgets the rest (rememberProbe); other failures of the run leave every message to its ack
	// wait, and their forget names other.
	endedByPull := false
	defer func() {
		// When the pull last heard the server is read before anything below detaches or stops
		// it: a detach's drain marks the pull heard as it hands over what nats.go still held,
		// though the run had stopped serving. The pull answers how long ago on its own clock
		// (bus.WithPullClock), and the relay subtracts that from its own clock's now, so no
		// moment of one clock is compared with a moment of the other. The relay's clock is read
		// first, so any time that passes between the two reads is taken off the run, never added
		// to it, and a stall's silence never counts as serving. The cost is one more doubled wait
		// for a run whose pull last heard the server less than that time past relayRetryMax after
		// the lock.
		now := m.clk().Now()
		if ago, heard := pull.HeardServer(); heard {
			run.heardAt = now.Add(-ago)
		}
		if ctx.Err() == nil {
			if endedByPull {
				// A kept pull whose connection is connected is detached at once
				// (bus.SessionPull.Detach), which takes its subscription on that connection away
				// as Stop would and keeps what nats.go held unread for a hand-over. A pull request
				// of this pull the server still holds could otherwise go on taking messages into
				// that subscription, where nothing reads them and each awaits an ack until the
				// next restart creates the consumer again at its floor: a reconnect in place
				// subscribes the pull's inbox again on the new connection, and a pull that stalled
				// can still have its request standing at the server. The detach takes away only
				// this connection's subscription; an earlier connection's stays at the server
				// until it reads that connection's close, so the next restart does not keep a
				// consumer the server still holds a waiting pull request for
				// (bus.SessionConsumers.RestartAtFloorDroppingRequests, sessionRelays.restart).
				// The detach's error is not read here: a hand-over's Release answers it.
				// It waits for the drain under the context the relays' hand-overs wait under
				// (handOverCtx), so a stop ends that wait as it ends theirs.
				//
				// A pull whose connection is not connected - its next pull request refused while
				// nats.go reconnects, a stall, or a connection event that left the connection
				// down - is kept subscribed instead. nats.go sends no unsubscribe while it
				// reconnects and keeps the subscription, which the reconnect subscribes again on
				// the new connection, and the drain then ends on the client alone (nats.go v1.55.0
				// nats.go:5626-5637, 6179-6212, 5539-5542). Detached there, the pull would leave
				// the server a subscription on an inbox nobody reads until that connection dropped
				// again, and the detach would fail across the reconnect (bus.SessionPull.Connected),
				// a failure Detach keeps, so a run that then lost its session would write the
				// failed hand-over line although it gave every message back. Kept
				// subscribed, the pull is detached on the connection that came back by the next
				// restart, before that restart reads the consumer (sessionRelays.restart), so a
				// message a pull request of it the server still holds took on that connection
				// awaits an ack at the read and is delivered again at once; or it is detached
				// there by a hand-over.
				// The restart that starts the next pull then stops it (run.lost.Stop above).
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
	// gapReason names the gap the next frame marks, bus.RelayGapRetention for the stream's
	// retention gap (bus.RelayHeaderGapReason). owed is the mark the next frame carries for GitHub
	// events withheld with no frame sent after them, which the frame clears once it is published
	// (repositoryGapSent), "" for none: the events are acknowledged, so the stream's start says
	// nothing of them. It is the mark this run noted for an event it withheld, and before each
	// frame that owes none, the mark this listener's copy of the session's entry carries
	// (owedRepositoryGap): one an earlier run of the session wrote and sent no frame after, or one
	// another relay of the session wrote while this run is live, as two relays of one session run
	// while it moves, which rides the first frame after the copy shows it. carried is the last
	// mark a frame of this run carried, which the run does not take from the copy again: the copy
	// can trail the clear, and the session would be sent the same gap notice twice.
	streamID, gap, gapReason, owed, carried := start.StreamID, start.Gap, bus.RelayGapRetention, "", ""
	// The start read the consumer's ack floor, so the refused messages the consumer cannot hand
	// back any more leave their set here (pruneRefusals).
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
		// At the edge a GitHub event reaches the session only while a fresh answer of its
		// token's projects names the repository the event itself names (relayVerdict). One that
		// does not is acknowledged undelivered and counted, and while no such answer can be read
		// the session's next frame carries the gap mark, since the events withheld then are ones
		// the session may have been owed, with the reason repository_withheld; a retention gap
		// the same frame already marks keeps no reason, since it lost more. Such an event is
		// acknowledged only once the session's entry carries the mark (noteRepositoryGap): an
		// entry that could not be marked has the event given back to the server, as takeOverFrame
		// gives back a frame whose copy did not store, so a redelivery marks the entry and a move
		// or a restart before the session's next frame still sends the mark.
		//
		// A role message whose role another session holds, or none does, is copied to the role's
		// kept lane rather than sent (takeOverFrame); a gap the restart named stays on the next
		// frame this run sends. A message it ended, copied and acknowledged, was not sent to the
		// session, so a refusal of it the relay holds ends with its line there (endRefusal); one it
		// gave back for a retry, or whose acknowledgement failed, comes back and keeps its refusals.
		verdict, taken := m.judgeFrame(ctx, sessionID, msg, nil)
		if taken.handled {
			if taken.ended {
				m.endRefusal(sessionID, streamID, msg.StreamSeq, relayRefusalEndKeptLane)
			}
			continue
		}
		switch verdict.action {
		case frameHold:
			// A frame of a session this replica admitted no registration of is left
			// unacknowledged, for the consumer to deliver it again once the session registers
			// here; never acknowledged away.
			continue
		case frameGiveBack:
			// A frame of a private project the listener cannot yet place for the session
			// (privateWithholds) is handed back with the relay's delay, uncounted, and judged
			// again at its redelivery.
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
			// owed is set only together with gap (the frameAnswerUnknown case and the
			// owedRepositoryGap adoption above), so a frame carrying a gap mark clears that mark as
			// sent and becomes the one carried onto the next frame that owes none.
			m.repositoryGapSent(ctx, sessionID, owed)
			carried = owed
		}
		gap, gapReason, owed = false, bus.RelayGapRetention, ""
	}
}

// handOver gives back to the server every message run holds, the frames it published and what
// pull holds that it had not read, once run lost its session for reason, and writes the run's one
// hand-over line, which names reason and says whether every message reached the server
// (relayHandOverLines). pull is the run's current pull (relayNATS) or the one that itself ended
// (relayRun.lost).
func (m *sessionRelays) handOver(run *relayRun, pull *bus.SessionPull, reason relayCancelReason) {
	if m.handOverBegins != nil {
		m.handOverBegins(run.sessionID, reason)
	}
	// The pull is detached before anything is naked. A pull the run gives up can still have a
	// pull request standing at the server, so a nak sent while that pull is subscribed can be
	// delivered straight back into the pull this run is giving up; its drain queues the message
	// and the Release below naks it again, so the next owner gets it once more, as a further
	// delivery and behind messages of higher sequences. Detached, the pull has no interest left
	// on its connection, and, unless an earlier connection's subscription still stands at the
	// server (bus.SessionPull.Detach), the frames reach the session's next owner, where it has
	// one, in stream order in either of two cases. In the first, an interested pull request of the
	// next owner waits at the server when the naks arrive, so the server delivers the messages
	// into it in the order release naks them, stream order but for a frame the relay sent again
	// (TestAHandOverReturnsFramesSentAtTheSameInstantInStreamOrder,
	// TestSessionConsumerRelayLosingItsSessionReturnsEveryMessageItHoldsInStreamOrder). In the
	// second, the next owner starts through restart, which recreates the consumer at its ack
	// floor, and every hand-over nak reaches the consumer before the restarted next owner's pull
	// request does: a nak the deleted consumer took goes with its state, and the recreated one
	// holds none of those messages pending and drops the naks it takes (nats-server's processNak),
	// so it delivers the messages again from its ack floor, in stream order and each as its first
	// delivery, and each message's delivery count, and with it relayNakDelayFor's step, starts
	// again at 1 (TestForcedOrderAHandOverBeforeTheRestartedNextOwnersPullReturnsFramesInStreamOrder,
	// which forces that order). A hand-over nak that reaches the recreated consumer after it
	// delivered that message to the restarted next owner is applied to that delivery when its
	// delivery sequence, the deleted consumer's, falls within the deliveries the recreated consumer
	// has made, so the next owner is sent the message again, as delivery 2, behind the messages of
	// higher sequences; otherwise the consumer drops it. Only the fixed naming mode lets such a
	// nak reach the recreated consumer: it keeps the deleted one's name and counts its deliveries
	// from 1 again, so an old relay's nak that arrives after the restarted next owner's deliveries
	// and whose delivery sequence is within them, as every one is where the deleted consumer had
	// delivered only those messages, each once, gives its message a second delivery, behind
	// higher sequences. The fresh naming mode removes this, since its restart gives the consumer a
	// new name and those naks then name a consumer the server no longer has. The detach's error
	// is not read here: Release calls Detach again, which answers the same result, and joins it
	// into the error it returns.
	// Every hand-over waits under the one context a stop ends (handOverCtx), whatever cancelled
	// its run, so a stop also ends one already under way. A hand-over that wait ended is written
	// as failed, naming what the server had not confirmed.
	_ = pull.Detach(m.handOverCtx)
	// Every frame the run published was read from the pull's queue before anything still in it,
	// so the frames are naked first and the queue after, each in the order it was sent or queued.
	returned, err := m.release(run)
	fromPull, pullErr := pull.Release(m.handOverCtx)
	returned += fromPull
	// What the line says depends on the reason, because a session with no record is delivered
	// these messages only when it registers again, and not at all where the delete that took the
	// record took its consumer: the line for every other reason promises the delivery of a next
	// pull that neither case makes (relayHandOverLines).
	whole, failed := relayHandOverLines(reason)
	// The run writes its hand-over line itself rather than the loop that cancels it: only once
	// the run's goroutine has given the messages back is it true that this listener relays the
	// session no more, so a reader, and a test waiting for the hand-over, can order on it. One
	// line per run that lost its session while it held a pull, the one it pulled or one that
	// itself ended (relayRun.lost), so a listener that stops writes one for each session it held a
	// pull for; a run that lost its session before its first pull opened, or while it waited out
	// a pause, or a retry with no ended pull, held nothing and writes none.
	//
	// The logger stamps every line with the machine id of the process it runs in; the
	// relay_machine_id field is the relay set's own, which a test rig names apart from its logger,
	// and a second machine_id key in one record would leave a reader to guess which won.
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

// noteRepositoryGap records that sessionID is owed the gap mark of a GitHub event the edge
// withholds while no fresh repository answer stands, until a frame carrying a gap mark is
// published (repositoryGapSent), and answers the mark: on the session's entry first, which the
// next listener to relay the session reads after a move or a restart
// (session.SessionEntry.RepositoryGap), then in this process. The mark is a new id for
// every withheld event, so the clear after a frame removes the mark that frame carried alone: a
// mark written since, by this relay or by another relay of the session, as two relays of one
// session run while it moves, stays on the entry for a later frame. A relay that adopted the
// entry's mark (owedRepositoryGap) and clears it after its frame therefore never clears the mark
// of an event another relay withheld later. The entry is read from the bucket for the write, within
// repositoryGapWriteTimeout of ctx (session.SessionRegistry.SetRepositoryGap), not judged from
// this listener's copy, which can trail a clear another listener made. A write that
// failed or did not answer in time, and an entry the bucket does not hold, are the error, and
// nothing is noted: the caller gives the event back (giveBackWithheld), since a mark this process
// alone kept would be lost with a move.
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

// repositoryGapWriteTimeout bounds each write on the relay's clock: the mark
// (noteRepositoryGap) and the clear after a frame (repositoryGapSent): a read and a write of the
// session's entry, each of which answers in milliseconds on a bus that answers at all. The relay
// run's own context has no deadline, and the session's frames wait behind the write, so a bucket
// that stops answering holds them this long at most: the event is then given back, or the clear
// logged and the mark sent again by the session's next run.
const repositoryGapWriteTimeout = 2 * time.Second

// owedRepositoryGap is the mark sessionID is owed, "" for none: the one this process noted, else
// the one the session's entry carries (noteRepositoryGap).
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

// repositoryGapSent clears mark, the one sessionID was owed, a frame carrying a gap mark having
// been published: in this process, and on the session's entry while the entry carries that mark
// (session.SessionRegistry.ClearRepositoryGap), within repositoryGapWriteTimeout of ctx. A mark
// written since, for an event withheld later, is a later frame's to clear. A write of the entry
// that fails or does not answer in time is logged; the entry then keeps the mark, and the
// session's next relay run sends it once more.
// mark is never empty: relayNATS calls this only for a frame that owed a mark (owed != "").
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

// forgetRepositoryGap clears what this process noted for sessionID and leaves the session's entry
// as it is: the session is no longer this listener's to relay, and the next listener that relays
// it reads the mark there.
func (m *sessionRelays) forgetRepositoryGap(sessionID string) {
	m.repositoryGapsMu.Lock()
	defer m.repositoryGapsMu.Unlock()
	delete(m.repositoryGaps, sessionID)
}

// judgeFrame is the relay's verdict on msg for sessionID (edgeWithholds), and the role takeover it
// made of the frame (takeOverFrame), whose handled frame the relay neither sends nor judges again.
// A frame the edge or the private rule withholds is judged before the takeover, so a withheld frame
// is never copied to a role's lane, with one exception: on a listener that holds private projects,
// a frame on an agent subject is judged after it. Such a frame may be a role message forwarded to
// the session while it held the role; one whose role another session holds now is moved to that
// holder rather than dropped, and the private rule judges a role message the session still holds
// by the list as it stands once the claim read has answered, so a project made private while that
// read waited holds the frame. reserve is takeOverFrame's: the probe's reservation of the frame's
// reply token, nil for a frame the relay loop pulled.
func (m *sessionRelays) judgeFrame(ctx context.Context, sessionID string, msg bus.SessionMessage, reserve func() bool) (frameVerdict, roleFrameResult) {
	afterTakeover := m.private != nil && strings.HasPrefix(msg.Subject, contracts.AgentTopicPrefix)
	// A passing verdict carries what the relay does beside sending the frame - an edge's answer
	// that ends a run of give-backs (frameVerdict.answered) - so it is the one returned.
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

// edgeWithholds reports whether an edge listener withholds msg from sessionID, and why: a frame
// reaches the session only for a project of the token it was admitted on, as its own message, or
// as a GitHub event whose own repository a fresh answer of its token's projects names
// (edgeFrameVerdict). The projects are the token's this replica admitted the session's
// registration on (edgeAdmissions), never the session's stored record, so no record the bus can
// forge widens them; a session this replica admitted no registration of withholds every frame
// unacknowledged (withheldNotAdmitted). Every other listener holds a frame of a private project
// alone (privateWithholds). A withheld message is acknowledged (acknowledgeWithheld) or given back
// (giveBackWithheld) by the relay loop, which decides which.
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

// acknowledgeWithheld acknowledges msg, a frame withheld from sessionID for reason, undelivered,
// counts it and logs it: the consumer holds it no longer, and nothing else is ever sent for it, so
// a refusal of it the relay holds ends there, with its line naming edge_withheld (endRefusal;
// streamID is the stream msg was pulled from). It reports whether the acknowledgement was sent;
// one that was not is logged and keeps that refusal, since the consumer delivers the message
// again. The count is the edge's (envoy_edge_github_withheld_total) at the edge and the private
// rule's (envoy_private_frames_withheld_total) on every other listener.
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

// giveBackWithheld hands msg, a GitHub event the edge withholds from sessionID while no fresh
// repository answer stands, back to the server with the delay its deliveries earn
// (relayNakDelayFor), neither acknowledged nor counted: the session's entry could not be given
// the gap mark the event owes (err, noteRepositoryGap), so the event stays the consumer's until a
// redelivery marks the entry. Only the first give-back of a run logs err (givenBack): the server
// delivers the event again within seconds, and each delivery is given back while the entry takes
// no mark, so a line at each would fill the log for as long as the bucket refuses the write. A nak
// that fails is logged at every give-back: the server then holds the event for the consumer's ack
// wait rather than the nak's delay, which is no repeat of the mark's failure.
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

// endGiveBacks ends sessionID's run of give-backs (givenBack) once a fresh repository answer decides
// a GitHub event of the session, verdict being the edge's decision on the event: an answer that
// relays it or drops it (frameVerdict.answered) means the session's GitHub events are no longer
// withheld for want of an answer, and a give-back in a later outage starts a run of its own and logs
// it. Any other verdict says nothing of the answer and ends no run: a frame that is no GitHub event,
// and a drop of an event that names no repository or whose envelope is no GitHub event's. A
// listener that is no edge gives nothing back and decides nothing so.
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

// pullEnded is what a relay does when its pull ended with err while the relay itself goes on: a
// pull lost with its connection starts again at the ack floor once that connection is back
// (relayReconnected, connectionLost), since the failures before the reconnect say nothing about
// the pull the new connection makes. A second loss in a row within relayRetryFirst of taking the
// session's lock (relayRun.lockedAt), with no frame sent since (relayRun.sentFrame), waits out the
// retry backoff once the connection is back instead (sessionRelays.relay). Any other end is retried
// after the relay's backoff (relayRetry). It logs the line that matches. Either way the run keeps
// the pull and its frames until its next restart starts a pull or the run returns (relayNATS,
// relayRun.lost).
func (m *sessionRelays) pullEnded(run *relayRun, err error) relayOutcome {
	if errors.Is(err, bus.ErrSessionPullReconnected) {
		return m.connectionLost(run, "pull the session's consumer", err, false)
	}
	m.logger.Warn("session relay pull ended; restarting at the ack floor", slog.String("session_id", run.sessionID), slog.String("error", err.Error()))
	return relayRetry
}

// publishFrame publishes msg as a frame on the session's relay subject. Its reply subject is one
// of its own under the listener's reply inbox, or an edge listener's receipt family
// (startSessionRelays), that names the session and ends in a token of 128 random bits from
// crypto/rand (bus.SessionReplySubject: crypto/rand.Text, 26 base32 characters, one NATS subject
// token). A token tells nothing of any other frame's token, so a session that reads only its own
// frames cannot name the reply subject of another session's frame (onReply). gap marks the frame
// as the first after a gap, and gapReason names that gap when it is not the stream's retention
// gap. owed is the repository gap mark the frame carries (relayFrame.gapMark), "" for none. The
// frame takes its mark (relayFrame.sentMark) before it is published, so a registration heard after
// the publish always holds a higher one.
//
// The frame is recorded in its relay's identity record before the publish, by the stream's
// identity streamID and msg's stream sequence, so a prompt reply finds it, and a publish that went
// out counts one copy sent, and a redelivery where it is one (frameRecordedLocked,
// framePublished), and tells the session's gap mark of the frame, which counts the gap it carries
// once with the registration answer that told the same gap (gapNotices.frameSent).
//
// A frame the bus refuses for its size - the stored message and the relay's headers past the
// server's max payload, which SessionConsumers.Publish answers as a *bus.MessageTooLargeError,
// from its own check or from nats.go's refusal (Client.refused) - goes out as a notice in its
// place (publishTooLargeNotice), under the same headers and a reply subject that maps to the
// frame (noticeReply), so the session's answer to the notice settles the message as its answer to
// the frame would have, with no receipt the frame owes (settleOwedReceipt): done acknowledges it,
// and nak has the server deliver it again, and so the notice again. Such a
// message never reaches the session whole, however often it is sent, and a failed publish of it
// would restart the relay at the ack floor, where it would come first again, so no later message
// of the session would ever be sent. A message the listener's own checks accept is held to the
// frame's room when it is stored (bus.RelayFrameHeaderBytes); the writes that keep the stream's
// bound alone, which RelayFrameHeaderBytes names, can still store one that meets this, and so can
// an older build, or a max payload the server has since lowered. The notice that went out is the
// copy sent and the relay's refusal of the message under too_large (sendFrame); the session's
// answers to it count no receipt or completion (onReply).
//
// The acknowledgement waits for the notice rather than preceding it. The frame stays awaited under
// its token while the notice goes out, and the notice carries a reply subject whose token maps to
// the frame (noticeReply), so the session's answer to the notice is the answer onReply settles the
// message by. An acknowledgement before the notice would leave, if the notice's publish failed, a
// message acknowledged and no notice: the session never told of a message it never receives,
// which is the fault the notice exists to end. And a frame whose token were dropped at the
// refusal would leave the session's answer to the notice nothing to settle.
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
	frame.relay = run.relay
	m.frameRecordedLocked(frame, msg)
	m.framesMu.Unlock()
	err := m.sendFrame(ctx, run, msg, frame)
	if err != nil {
		m.framePublishFailed(frame)
		return err
	}
	m.gaps.frameSent(run.sessionID, gap)
	m.framePublished(frame)
	return nil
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
	if err := m.publishTooLargeNotice(ctx, run.sessionID, out, msg, frame.streamID, tooLarge); err != nil {
		return err
	}
	// The notice that went out is the relay's own refusal of the message under too_large, counted
	// once for the message whether or not the session answers it (onReply).
	m.refuse(run, frame.streamID, msg, refusalTooLarge, false)
	return nil
}

// noticeReply is the reply subject the notice of the frame awaited under reply goes under: one
// subject per frame, made at its first notice (relayFrame.noticeReply), whose token maps to the
// token the frame is awaited under (noticeFrames). A frame no longer awaited keeps reply, whose
// answer settles nothing. The notice's size is unchanged by it: a reply subject is no part of the
// bytes the max payload holds (bus.MessageBytes).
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

// receiptDeadline is when the oldest frame of run the session has not answered reaches the
// receipt wait (receiptWait), the mark that frame took before it was sent (relayFrame.sentMark),
// and whether there is one.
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

// forget drops every frame of run still awaiting an answer and returns them by their tokens.
// Retained tokens still count receipts and completions, but their replies never ACK or NAK the
// message after the forget. It answers nothing to the server, so each dropped frame's message is
// delivered again only once its ack wait has passed, or at the next restart at the ack
// floor. That is right for a pull that ended for a reason of the run's own (relayNATS), for the
// frames of a pull that itself ended, lost with its connection or failed, once a restart has
// started the next pull, or once the run returns still holding the session (relayRun.lost,
// sessionRelays.relay), and wrong for a run that lost its session while it pulls, which hands its
// frames over through release instead (handOver). A paused run holds no pull to hand over: one
// that lost its session forgets its probe with cause pause (probeNATS, relay).
//
// The token of each dropped frame whose message its relay has not settled is kept (forgotten,
// forgottenLocked), so a receipt or a completion that arrives after the forget still counts once
// in the relay's record, and answers the server nothing (onReply). A forget that drops a frame
// writes its forget record for cause, after it lets framesMu go.
//
// It hands back the run's own map rather than a copy of it, since the map is the run's no longer:
// the common caller throws the result away.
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
	// The frames are naked in the order they were sent, which is stream order except for a
	// message the session naked and the relay sent again. The sequence breaks ties when the
	// clock has not moved. No nak is sent under framesMu: it is a publish, and the lock answers
	// every session's replies.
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

// relayNakDelayFor is how long the server waits before it delivers a frame the session refused
// (nak) again: first for a message on its first delivery, doubled for every delivery it
// has had before this one, up to relayNakDelayMax. With the production first rung, a frame
// the session goes on refusing comes back 1, 2, 4, 8, 16 s and then 30 s apart.
//
// delivered is the message's own delivery count, which the frame carried from the pull that
// published it (relayFrame.delivered); a pulled message is on its first delivery at 1. An
// unknown count (0) or a missing positive first rung takes the ceiling.
func relayNakDelayFor(first time.Duration, delivered uint64) time.Duration {
	if delivered == 0 || first <= 0 {
		return relayNakDelayMax
	}
	shift := delivered - 1
	// Compare against the ceiling shifted down, not the first rung shifted up: a large
	// shift makes the bound zero rather than overflowing the duration.
	if first > relayNakDelayMax>>shift {
		return relayNakDelayMax
	}
	return first << shift
}

// onReply hears a session's reply to a frame: received marks the frame answered, progress restarts
// its ack wait, done acks it and nak has the server deliver it again after the delay the message's
// delivery count earns (relayNakDelayFor); done and nak end the frame. Any of them is the session
// answering, which puts the run's pause backoff back to its first wait. A reply to a token neither
// a live frame nor the forgotten-token record holds, or with any other body, is ignored.
//
// Each reply counts in the identity record of the frame's relay (replyCountedLocked): the
// message's first receipt and its first completion count once in the relay, whichever whole copy
// the session answers, and an answer to a too-large notice counts neither. A reply to a frame a
// forget dropped (forgotten) counts there too, and moves nothing else: the frame is the run's no
// longer, and the server delivers its message again. A reply the socket bridge wrote itself for a
// frame the edge withholds (relayHeaderAnswer) counts as the relay's refusal of the message and as
// no receipt, completion or nak, and is acknowledged by its body as any reply is.
//
// A nak notes the frame's stored message as refused, before the nak goes to the server, and a done
// of a later frame of that message writes its refused-frame line (sessionRelays.refusals). The two
// replies that are no word move nothing of the frame and do not mark it answered, since the client
// sends each before the answer that ends the frame: a refusal's class (parseRelayRefusedClass) adds
// the class to the frame's stored message, and a refusal summary (parseRelayRefusalSummary) is
// logged once per frame. Both lines a reply causes are written off this callback
// (sessionRelays.lines).
//
// A reply names its frame only by the token of its subject, looked up exactly: NATS gives the
// handler no sender to check, so the token is the proof that the reply comes from a reader of
// that frame. That is why each token is random (publishFrame).
//
// A reply moves only the frame of the session its subject names, the session the frame was sent
// to: one whose subject names another session moves nothing, so a session that learned another's
// token cannot acknowledge that session's message away under its own reply prefix, the one its
// grant lets it publish to (natsgrant.Session publishes bus.SessionReplies in place of every
// _INBOX. subject). The first such reply is logged at WARN, then at most one every
// relayRefusedReplyLogEvery, each line counting the replies held back before it.
func (m *sessionRelays) onReply(msg *nats.Msg) {
	rest, ok := strings.CutPrefix(msg.Subject, m.replyPrefix)
	if !ok {
		return
	}
	// A transport reply names its live frame by its entire suffix after the session.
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
	case bus.RelayReplyReceived, bus.RelayReplyProgress, bus.RelayReplyDone, bus.RelayReplyNak:
	default:
		if summary, isSummary = parseRelayRefusalSummary(msg.Data); !isSummary {
			if class, isClass = parseRelayRefusedClass(msg.Data); !isClass {
				return
			}
		}
	}
	m.framesMu.Lock()
	// awaited is the token the frame is awaited under in frames: the reply's own, or for an answer
	// to the frame's notice the one its notice token maps to (relayFrame.noticeReply).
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
		if !isClass && !isSummary {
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
			// Counted while framesMu is held, where the line is decided (sessionRelays.lines).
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
	if frame.proofReply != "" {
		m.settleProofLocked(sessionID, replyLastToken(frame.proofReply))
	}
	frame.answered = true
	// takenLine is set when the done takes a message the session naked, whose line is then written.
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
		// An entry that holds only a class drew no nak the relay saw: it ends with no line.
		if takenKey, takenRefused, takenLine = m.takeRefusalLocked(frame); takenLine && takenRefused.naks > 0 {
			takenAt = m.clk().Now()
			// Counted while framesMu is held, where the line is decided (sessionRelays.lines).
			m.lines.Add()
		} else {
			takenLine = false
		}
		// A done for a frame an edge's relay socket withheld from its session acknowledges the
		// frame with no receipt: the session never received it (relayHeaderWithheld). Nor does a
		// done for the frame's notice, which stands for a message the session never receives;
		// a done for the whole frame owes it, whatever notice was sent under the frame before
		// or after (noticeReply).
		owesReceipt = !notice && frame.receipt.ID != "" && msg.Header.Get(relayHeaderWithheld) != "true"
		if owesReceipt && !frame.probed {
			// Counted here for the same reason: a stop waits for the receipt's send.
			m.lines.Add()
		}
	}
	if reply == bus.RelayReplyDone || reply == bus.RelayReplyNak {
		delete(m.frames, awaited)
		delete(frame.run.outstanding, awaited)
		delete(m.noticeFrames, frame.noticeToken())
	}
	frame.run.answered.Store(true)
	// A retained probe's acker is answered only by settleProbeBeforeRewind (relayFrame.probed):
	// the reply is recorded for it, and the refusal lines decided above are still written below.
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
			// The receipt's answer decides Ack or retry, off the reply callback.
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
			// onReply is the one callback for every session's receipts on this connection's core
			// subscription, run one at a time (nats.go), so the re-mark's KV read and write
			// (noteRepositoryGap, up to sendRequestBudget) runs off the callback: a slow write
			// stalls no other session's receipt. It runs with one re-mark in flight per session
			// (scheduleReMark), so two naks of one session cannot interleave that read and write.
			// The owed mark is on the frame already (gapMark), so the relay loop needs nothing back
			// from the write; a write that fails is logged, and the session's next relay run sends
			// the mark (owedRepositoryGap).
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

// evictedLineLocked answers the line owed to the entry a note dropped past the cap, if the session
// naked it (an entry that heard a class alone ends with no line, as at every end), and counts it
// for the listener's stop where it is decided (sessionRelays.lines). The caller holds framesMu.
func (m *sessionRelays) evictedLineLocked(key relayRefusal, refused relayRefused, dropped bool) relayEvictedLine {
	if !dropped || refused.naks == 0 {
		return relayEvictedLine{}
	}
	m.lines.Add()
	return relayEvictedLine{owed: true, key: key, refused: refused}
}

// write writes the line, if one is owed, off the reply callback, ended at now with end evicted.
func (l relayEvictedLine) write(m *sessionRelays, sessionID string, now time.Time) {
	if !l.owed {
		return
	}
	go func() {
		defer m.lines.Done()
		m.logRefusedFrameEnd(sessionID, l.key, l.refused, l.refused.delivered, relayRefusalEndEvicted, now)
	}()
}

// logRefusalSummary writes the line of summary, a refusal summary sessionID's client sent on a
// frame the relay awaits for it (onReply). relay_machine_id is the relay set's own, as on the
// hand-over line (handOver).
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

// reMarkWithheldGap re-marks sessionID's entry with a fresh repository gap mark, a frame that carried
// a mark having been answered nak (onReply): the frame did not reach the client, so the mark is not
// lost to it. It writes a fresh id, never the frame's own mark, since noteRepositoryGap mints a new
// id for every mark, so the relay loop's clear of that mark as sent (repositoryGapSent) can never
// take the re-mark's. The worst case is then one redundant notice at a later run, never a lost one.
// While its write is in flight the mark this process noted, if any, stands, and the relay loop's
// owedRepositoryGap reads it rather than this listener's copy of the entry, which can trail the
// write: a mark noteRepositoryGap noted is on the entry too, since it writes the entry before it
// notes the mark, while one a failed re-mark noted (below) is in this process alone. It runs off
// onReply's callback, in its own goroutine, within sendRequestBudget, since the write is a KV read
// and write that must not stall the other sessions' receipts that one callback carries. A write
// that fails notes a fresh id in this process alone (the loop may have cleared the frame's own mark
// as sent, and noteRepositoryGap notes nothing when its write fails), so this listener's next relay
// run still sends it (owedRepositoryGap); a move to another listener before that run loses it,
// since the entry carries no mark.
func (m *sessionRelays) reMarkWithheldGap(sessionID string) {
	ctx, cancel := context.WithTimeout(context.Background(), listenerSendRequestBudget)
	defer cancel()
	if _, err := m.noteRepositoryGap(ctx, sessionID); err != nil {
		// noteRepositoryGap notes nothing when its write fails, so this notes the fresh id itself,
		// as noteRepositoryGap's own tail does: the lazy-map create and the store.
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

// scheduleReMark runs sessionID's withheld-gap re-mark off onReply's callback (reMarkWithheldGap)
// with one in flight per session: a re-mark asked while one runs for the session is folded into a
// single further run after it. onReply's own goroutine let two naks of one session re-mark at once,
// so noteRepositoryGap's read and write could interleave and leave the in-memory mark and the
// entry's mark different, sending the session one redundant gap notice; holding one in flight keeps
// the re-marks of one session serialized against each other. Against the relay loop's own
// noteRepositoryGap they are not serialized, but a re-mark writes a fresh id (reMarkWithheldGap), so
// the worst their overlap can do is leave one redundant gap notice for a later run, never lose one.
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

// decodeStoredEnvelope decodes a stored message into item under the durable path's rules
// (listenerDeliveryHandler): JSON, the wire rules, then the envelope's own.
func decodeStoredEnvelope(data []byte, item *contracts.Envelope) error {
	if err := json.Unmarshal(data, item); err != nil {
		return err
	}
	if err := contracts.ValidateWire(data); err != nil {
		return err
	}
	return item.Validate()
}
