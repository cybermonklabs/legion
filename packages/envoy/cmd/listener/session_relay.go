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
	"math"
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
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/natsgrant"
)

// The headers of a relay frame, the core message the listener publishes on a session's relay
// subject (bus.DeliverSubject) for each message of its consumer. The frame's data is the stored
// message's bytes, unchanged.
const (
	// relayHeaderSubject is the subject the stream stored the message on.
	relayHeaderSubject = "Envoy-Subject"
	// relayHeaderStreamSeq is the message's stream sequence, in decimal.
	relayHeaderStreamSeq = "Envoy-Stream-Seq"
	// relayHeaderStreamID is the stream's identity (bus.StreamIDMetadataKey).
	relayHeaderStreamID = "Envoy-Stream-Id"
	// relayHeaderDelivered is how many times the consumer has delivered the message, 1 the first.
	relayHeaderDelivered = "Envoy-Delivered"
	// relayHeaderStoredAt is when the stream stored the message, RFC 3339 with nanoseconds, UTC.
	relayHeaderStoredAt = "Envoy-Stored-At"
	// relayHeaderGap is "true" on the first frame after a restart of the consumer that started below
	// the stream's first sequence: messages the session had not taken are gone. An edge listener
	// sets it too on the first frame after GitHub events it withheld while it could read no fresh
	// repository answer for the session's projects, and names that gap in relayHeaderGapReason.
	relayHeaderGap = "Envoy-Gap"
	// relayHeaderGapReason names a gap that is not the stream's own loss, beside relayHeaderGap:
	// relayGapRepositoryWithheld for the edge's withheld GitHub events (sessionRelays.edgeWithholds).
	// A gap mark with no reason is the stream's retention gap.
	relayHeaderGapReason = "Envoy-Gap-Reason"
	// relayGapRepositoryWithheld is relayHeaderGapReason's value for a gap of GitHub events the
	// edge withheld because no fresh repository answer could say they were the session's.
	relayGapRepositoryWithheld = "repository_withheld"
)

// The replies a session sends on a frame's reply subject, each exactly one ASCII word, beside the
// two that are no word, a refusal's class (parseRelayRefusedClass) and a refusal summary
// (parseRelayRefusalSummary).
const (
	// relayReplyReceived: the frame decoded, before any host work. The receipt.
	relayReplyReceived = "received"
	// relayReplyProgress: the frame is held unwritten; its ack wait starts again.
	relayReplyProgress = "progress"
	// relayReplyDone: the frame is written (or skipped); the message is acked. Also a receipt.
	relayReplyDone = "done"
	// relayReplyNak: the session cannot take the frame; the server delivers it again after the
	// delay the message's own delivery count earns (relayNakDelayFor).
	relayReplyNak = "nak"
	// relayReplyUndeliverable: the session's host refused the frame's message for longer than its
	// client waits, and the client gives the host the next message instead. The relay ends the
	// frame, tells the session that sent the message and acks it (markUndeliverable). The client
	// sends done right after, for a relay of a build that does not know this word, and this relay
	// passes over that done.
	relayReplyUndeliverable = "undeliverable"
)

// A session's client may send two more replies on a frame's reply subject, each a measurement of
// how long its host could not take frames. The client knows why each refusal happened and the relay
// does not, and the logs of a client in a Legion pod stay in the pod, so the relay keeps and writes
// them to the listener's log for it (onReply).
//
// refused:<class>, one of relayRefusalClasses and no other byte, comes at each refusal of the
// client's host, and names why its host refused the frame; the relay keeps the class on the frame's
// stored message (sessionRelays.refusals). A client that holds the refused frame and gives it to
// its host again sends no nak after it, so a class is a refusal of the message whether or not a nak
// follows. An episode the client ends with no frame held sends no summary, so the stored message's
// own line carries the classes.
//
// A summary, refusal:<end>:<refused_ms>:<last_refusal_ms>:<refusals>:<classes>, measures a refusal
// episode. end is taken, at the host's next accepted frame, closed, at the client's close, or
// undeliverable, when the client gave up on the frame (relayReplyUndeliverable); refused_ms and
// last_refusal_ms are whole milliseconds from the episode's first refusal to its end and to its
// last refusal; refusals counts the refusals; classes names each kind the episode held, once each,
// in relayRefusalClasses' order, joined by +.
const (
	relayRefusedClassPrefix   = "refused:"
	relayRefusalSummaryPrefix = "refusal:"
	// relayRefusalSummaryMax bounds a summary's body. The longest one that parses, end
	// undeliverable, every class named and every count at relayRefusalCountDigits, is 112 bytes.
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
	return strings.Join(relayRefusalClassList(classes), "+")
}

// relayRefusalClassList is the classes set in classes, one bit for each place of
// relayRefusalClasses, in that order, as the refusal ledger's record lists them.
func relayRefusalClassList(classes uint8) []string {
	var names []string
	for at, class := range relayRefusalClasses {
		if classes&(1<<at) != 0 {
			names = append(names, class)
		}
	}
	return names
}

// relayRefusalClassBits is the set of bits of names, a list of classes, one bit for each place of
// relayRefusalClasses; a word that is no class sets none.
func relayRefusalClassBits(names []string) uint8 {
	var classes uint8
	for _, name := range names {
		if at := relayRefusalClassIndex(name); at >= 0 {
			classes |= 1 << at
		}
	}
	return classes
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
// byte around it, at most relayRefusalSummaryMax bytes, an end of taken, closed or undeliverable,
// each count one to relayRefusalCountDigits decimal digits, last_refusal_ms no more than
// refused_ms, at least one refusal and at least one class. A body that breaks any of it is no
// summary. onReply and the relay socket (relayReceiptBody) read a body by this one function, so a
// socket forwards exactly the summaries the owning relay reads.
func parseRelayRefusalSummary(data []byte) (relayRefusalSummary, bool) {
	if len(data) > relayRefusalSummaryMax {
		return relayRefusalSummary{}, false
	}
	rest, ok := bytes.CutPrefix(data, []byte(relayRefusalSummaryPrefix))
	if !ok {
		return relayRefusalSummary{}, false
	}
	fields := strings.Split(string(rest), ":")
	if len(fields) != 5 || !relayRefusalSummaryEnd(fields[0]) || !relayRefusalClassesValid(fields[4]) {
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

// relayRefusalSummaryEnd reports whether end is one a summary may name: taken, closed or
// undeliverable.
func relayRefusalSummaryEnd(end string) bool {
	switch end {
	case "taken", "closed", relayReplyUndeliverable:
		return true
	}
	return false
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
	// relayReplyReadWait bounds the read of the replies already delivered to the session-consumer
	// connection that a relay makes before it pauses on its receipt wait or hands its frames back
	// (readReplies): a flush's round trip and the reply handler's work on what it had queued. It
	// is the relays' replyReadWait outside tests.
	relayReplyReadWait = 2 * time.Second
	// relayPauseFirst and relayPauseMax bound the wait before a paused relay restarts at the ack
	// floor and sends the session its unanswered messages again; it doubles from the first to the
	// max while the session answers none of them, and a frame the session answers puts it back to
	// the first (sessionRelays.relay).
	//
	// The first wait is a little under the receipt wait, so a session that was merely slow -- on the
	// 2-CPU load-test box a receipt took 2.1 s at the 99th percentile, late but alive -- has its
	// messages again about 5 s after the frame it missed, and a session that is truly gone costs one
	// restart of its consumer every 5 s at first. The max is relayRetryMax, so a relay's longest
	// idle wait is the same whatever stopped it, and it is three times under the 90 s heartbeat
	// whose registration used to be the only resume: a session that comes back has its messages
	// within 33 s of the probe that found it silent, against 85 s measured before (the waits run
	// 2, 4, 8, 16, then 30 s, each after a 3 s receipt wait, so the fifth probe is 42 s in). A
	// registration of the session does not wait for the backoff: one heard after the frame the
	// relay paused on went out ends that pause at once, and one heard while a probe waits for its
	// receipt ends the pause after that probe (relayRun.waitPause), so a session that registers once
	// its relay subject is open has its messages within a receipt wait of that registration.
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
	// relayTermPoll is how often a relay whose pull is past its bound (pullBound) reads the bound
	// again while it waits for the term's clear to cancel it (relayNATS). The bound comes back above
	// zero within the same term only when a renewal that started inside the lease's validity
	// lands after it, which the lease's renewal interval (leaseRenewEvery) paces.
	relayTermPoll = 100 * time.Millisecond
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
	// relay that ended starts again, and one that waits to retry, or paused on a frame sent before
	// the registration, starts again at once (relayRun.wake).
	relayResume relayEvent = 1 << iota
	// relayRestart: the session registered with a new epoch; its relay restarts at the ack floor.
	relayRestart
)

// relayNotice is what the relay loop has been told about a session since it last took its events:
// their flags; heard, the highest mark (sessionDelivery.mark) of the registrations with a new epoch
// among them, which decides a restart (relayRun.restartedBefore); and woke, the highest mark of
// every registration and role claim among them, which the wake of a running relay carries
// (relayRun.wake).
type relayNotice struct {
	event relayEvent
	heard uint64
	woke  uint64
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
	// (relayRun.lost), as does one whose frame publish failed on its connection
	// (bus.ErrReconnecting or nats.ErrConnectionClosed), and a restart that failed keeps those of
	// a pull that ended before it. A relayRetry because the stream's identity was unread, a frame
	// publish failed for any reason but a connection error, or a message too large to relay could
	// not be acknowledged forgets the frames and stops the pull (relayNATS).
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
	// relayPaused: the session answered no frame within relayReceiptWait; the relay restarts at the
	// ack floor after the pause backoff, or at a registration of the session, or, at the edge, a
	// role claim, heard after the frame it paused on went out (relayRun.waitPause), whichever is
	// first.
	relayPaused
)

// sessionRelays relays the session consumers this listener owns (sessionRelays.wanted): one relay
// per session, which restarts the session's consumer at its ack floor whenever it starts, then pulls
// it and hands each message on in stream order, as a core frame on the session's relay subject,
// answered on a reply subject of its own under the listener's one reply inbox, which names the
// session the frame was sent to (bus.SessionReplySubject).
//
// Among the tasks of one machine id, only the one serving the machine's receive term relays
// (setOwned), so a rolling deploy's second task relays nothing until the first lets go. The relay
// set follows the watched session cache (session.SessionRegistry.OnChange), so a session that
// moves to another machine id stops being relayed here at once, and a listener that starts relays
// every session the cache holds for it with no registration. A relay cancelled that way gives back
// nothing it holds, since the session's consumer is no longer this listener's to act on: the
// listener the session moved to restarts that consumer at its ack floor and sends each message
// once more, and the stopped relay writes one line saying so (sessionRelays.handOver). A relay
// that loses its session any other way gives back what it holds, while no other pod may act on
// the consumer yet (handOverLeft).
//
// The relay judges no frame by the listener's caches, with one exception: a frame that is a role
// message is read against the role's claim, and one whose role another session holds, or none
// does, is copied to the role's kept lane and acknowledged rather than delivered (takeOverFrame).
// Every other frame it pulls is published whatever the caches hold.
//
// One loop goroutine owns the set of relays (relays) and applies the events it is sent in order;
// each relay runs on a goroutine of its own.
type sessionRelays struct {
	delivery *sessionDelivery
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
	// oldest unanswered frame may wait before it pauses; replyReadWait bounds its read of the
	// replies its connection holds before it pauses or hands back (readReplies), which a test
	// lengthens so a row that holds a reply until the read waits for it does not turn on how fast
	// the machine is. Set before the first relay starts and read-only after.
	pauseFirst    time.Duration
	pauseMax      time.Duration
	receiptWait   time.Duration
	replyReadWait time.Duration
	// formerSettle is how long a former holder that released the lease may still be settling the
	// frames it had unanswered, counted from this pod's acquisition (lease.FormerSettleWait): a
	// relay waits it out before it restarts a session's consumer at its ack floor, so the acks
	// the stopping pod is still writing have moved that floor as far as it will go before the
	// restart reads it. A restart sends again every frame left above the floor (the README's
	// "When a session can see a message twice"). It also holds the wait of a term that subscribed
	// beside a binding for the standby mark of a pod that delivered without a lease there
	// (lease.BesideWait), which a mark read during the wait can shorten or lengthen, so the relay
	// reads it again every settlePoll until it is zero. main reads it from the pod's lease, which
	// answers zero while the pod has none and follows a lease it joins later; nil in a rig that
	// takes nothing over, which waits for nothing.
	formerSettle func() time.Duration
	// clock times the consumer list and restart budgets, retry and pause waits, frame receipts,
	// gap-mark writes and refused-reply log throttle; nil is the wall clock.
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
	// turn on how fast the machine is, sets handOverBegins, which a hand-over calls once it knows
	// its reason and before it waits, and sets beforeGiveBack, which runs before each message a
	// hand-over gives back reads its bound for it (giveBackLeft), so a row can hold a hand-back
	// there; both are nil in production. All are set before the first relay starts and read-only
	// after.
	handOverWait   time.Duration
	handOverCtx    context.Context
	handOverEnd    context.CancelCauseFunc
	handOverBegins func(sessionID string, reason relayCancelReason)
	beforeGiveBack func()
	// repositories is the edge listener's repository reader (edge_repositories.go), which holds
	// each GitHub frame to its session's projects (relayNATS); nil on every listener but an edge
	// one, which relays every frame as it always has. Set before the first relay starts and
	// read-only after.
	repositories *edgeRepositories
	// repositoryGapsMu guards repositoryGaps: each session owed the gap mark of GitHub events
	// the edge withheld while no fresh repository answer stood (relayNATS), as this process noted
	// it, with the mark this process wrote on the session's entry (noteRepositoryGap). It is kept
	// across the session's relay runs, so a run that restarts before the session's next frame - a
	// new delivery epoch, a pull or a frame-publish error, a receipt pause - still marks that
	// frame, and the session's entry carries the same mark for the next listener to relay it
	// (session.SessionEntry.RepositoryGap). It is cleared once a frame carrying the mark is
	// published (repositoryGapSent), or once the session is no longer this listener's to relay
	// (forgetRepositoryGap, and stopAll for every session when the machine's receive term ends),
	// which leaves the entry's mark to the next owner.
	repositoryGapsMu sync.Mutex
	repositoryGaps   map[string]string
	// givenBack counts, for each session whose entry could not record the gap mark of a withheld
	// GitHub event, the events given back since (giveBackWithheld), until a mark write of the
	// session lands (noteRepositoryGap), a GitHub event of the session is decided by a fresh
	// repository answer (endGiveBacks), or the session is no longer this listener's to relay
	// (apply, and stopAll for every session when the machine's receive term ends): a run of
	// give-backs is logged when it starts and when it ends, however often the server delivers an
	// event again meanwhile. repositoryGapsMu guards it too.
	givenBack map[string]int
	// reMark re-marks a session whose nak'd frame carried a gap mark, off the receipt callback
	// (onReply, reMarkWithheldGap). startSessionRelays sets it; onReply runs it in a goroutine so
	// the KV read and write it makes never stalls the receipts the one callback carries. A test
	// sets it to hold the write, so it can show onReply does not wait on it.
	reMark func(sessionID string)
	// frameBound is pullBound as one value, which startSessionRelays sets once and each frame's
	// publish passes (publishFrame): a method value made at each frame escapes to the heap.
	// giveBackBound is giveBackLeft as one value, which each hand-over passes to the naks it sends
	// (release, bus.SessionPull.Release), for the same reason.
	frameBound    bus.PullBound
	giveBackBound bus.PullBound
	// publish, when a test sets it before the first relay starts, sends each relay frame in place
	// of delivery.consumers.Publish (publishFrame), with the frame's bound, so a row can fail a
	// frame's publish on a connection error without racing the pull's own connection watch, or hold
	// it before the real publish. Nil sends on delivery.consumers, the session-consumer connection.
	publish func(ctx context.Context, msg *nats.Msg, bound bus.PullBound) error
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
	// owned is whether this task serves its machine's receive term (setOwned), for the readers
	// that take no lock; it is written under eventsMu, with term.
	owned atomic.Bool
	// stopChange unregisters the session cache's change callback.
	stopChange func()
	// runs counts the relay goroutines; loopDone is closed once the loop has returned.
	runs     inflight
	loopDone chan struct{}

	// eventsMu guards events and ownershipChanged, which the loop takes each time wake fires, and
	// term, the receive term this task serves, nil while it serves none, with fence, what each act
	// a relay starts on a session's consumer under it follows: setOwned changes both under
	// eventsMu, and a restart reads them there just before it acts on a session's consumer
	// (termContext). cleared is the term setOwned cleared last, which a stopped run's settle and
	// hand-back are held to once no term is set (handOverLeft).
	eventsMu         sync.Mutex
	events           map[string]relayNotice
	ownershipChanged bool
	term             *relayTerm
	cleared          *relayTerm
	fence            *relayFence
	wake             chan struct{}

	// relays is each session's current relay; only the loop reads or writes it.
	relays map[string]*relayRun
	// stopped is, for each session whose relay the loop cancelled and took out of relays with
	// no run put in its place (stopAll, apply), that run's done: the session's next run waits for
	// it before it pulls (start), as a run that replaces a live one waits for that one. Until it
	// returns, the stopped run may still be handing its frames back, and its naks name the
	// session's consumer, which a restart at the ack floor creates again under the same name in
	// the fixed naming mode: a nak that reached the new consumer after it had delivered that
	// message to the next run would have it delivered once more. Only the loop reads or writes it,
	// and its prune tick drops the entries of runs that have returned.
	stopped map[string]<-chan struct{}
	// listed holds, by session id, the consumers listed for the relays that the receive term
	// starts together (listConsumers), until the loop has applied the events of that gain;
	// nil otherwise. Fixed-mode cleanup shares this map, so nothing writes it after listing.
	// Fresh-mode cleanup needs full consumer sets and lists independently. listedAt is the mark
	// taken before that list. listRefusedLogged is set once a list refused for want of the grant
	// is logged. Only the loop reads or writes the fields.
	listed            map[string]*jetstream.ConsumerInfo
	listedAt          uint64
	listRefusedLogged bool
	// sweep receives each binding gain and loss and the list made at a gain. Fixed-mode cleanup
	// reuses the list to avoid a second one; fresh-mode cleanup needs sets not held here.
	// It must be set before the first binding gain and stay read-only afterwards; nil on an edge
	// listener, which runs no sweep pass.
	sweep *sessionConsumerSweep

	// restarts holds a token for each relay restarting its consumer, relayRestartLimit at most.
	restarts chan struct{}

	// framesMu guards frames, each relay's outstanding and unanswered frames, refusedLoggedAt
	// and refusedHeld: when onReply last wrote its line for a reply naming another session than
	// its frame's, and how many such replies it has held back since (relayRefusedReplyLogEvery),
	// and refusals with each run's returned (relayRun.returned), and ended.
	framesMu sync.Mutex
	// frames maps the token of every frame awaiting done or nak to it: the random last token of
	// its reply subject, 128 random bits (publishFrame, bus.SessionReplySubject), so a session that
	// reads its own frames learns nothing of another frame's. Among sessions on per-session
	// credentials (the NATS auth service's grant, which subscribes a session's own relay subject
	// alone) only the session the frame was sent to can read that subject. A holder of the shared
	// session user or of a host user reads every session's relay subject, frames' reply subjects
	// with them, and may publish to each, so neither the token nor onReply's check of the session
	// the subject names stops it.
	frames          map[string]*relayFrame
	refusedLoggedAt time.Time
	refusedHeld     int
	// refusals holds, by session, each stored message of the session's consumer that the session
	// refused, by a nak or a refusal's class, and of which no frame has been answered done or
	// undeliverable since (relayRefused). A redelivery is another frame with another token, so the
	// stored message is the key (relayRefusal, which each frame carries). The session's client
	// measures the refusals it makes, but a client of an older build gives up on a frame after a
	// few, so how long a message stays refused past that is the relay's to see. Each entry ends with
	// one line (reportDelivery, refusedFrameEndedEvent): when a later frame of the message is
	// answered done or undeliverable (onReply), when the relay ends the message itself
	// (endRefusal), or when the session leaves this listener's relay, moved, gone, this machine's
	// receive term ended or the listener stopping (settleRefusals, endReturnedRefusals), a term's
	// end after the settle it gives the run's last frames (endFrames). A pause, a restart at the
	// ack floor and a new epoch keep the session and end nothing: the message is still pending, and
	// comes back to the same session. An entry a restart finds its consumer no longer holds
	// unacknowledged ends with no line (pruneRefusals). So it holds only refused messages still
	// awaiting an ack, of sessions this listener relays, and at most relayRefusalsMax of each.
	refusals map[string]map[relayRefusal]relayRefused
	// ended holds, by session, the stored messages this listener has ended, a done, an
	// undeliverable's final result or an end the relay made (relayEndedSet,
	// claimMessageEndLocked), so of two copies of one message that end here, a live copy or the
	// copy a restart sends again, only the end decided first asks the refusal ledger to emit the
	// message's refused_message_end event (endMessage): at most relayRefusalsMax of each session,
	// the oldest dropped first. A restart at the ack floor drops those its consumer no longer
	// holds (pruneRefusals), and the session's leaving drops its set (forgetMessageEnds).
	ended map[string]*relayEndedSet
	// lines counts the measurement lines onReply writes off its own goroutine (the refused frame's
	// end and the refusal summary), with the event an end emits through the refusal ledger: the
	// callback carries every session's receipts on the relay's connection, one at a time, so a log
	// write or a ledger call that stalls must hold up none of them. A stop waits for them. onReply
	// counts each line (Add) inside the critical section of framesMu in which it decides to write
	// it, before it releases the lock, so no line is decided and yet uncounted once the lock is
	// free: a stop's wait that reads the count after a reply's decision counts its line. A reply
	// whose decision comes after the stop's read is one heard after the stop, which no wait can
	// cover. No test can stop onReply between its unlock and a later Add, which is why the Add is
	// inside the lock rather than after it.
	lines inflight
	// undeliverables counts the messages onReply marked undeliverable whose dead letter, ack and line
	// run off its goroutine (markUndeliverable), counted as lines is and for the same reason, and
	// waited for by a stop. Each ends once it has acked its message, or once its run's context ends.
	undeliverables inflight
	// refusalWrites counts the writers of refusals to the refusal ledger that run off onReply's
	// goroutine (recordRefusal), counted as lines is and for the same reason, and waited for by a
	// stop, so the pod a session moves to finds each refusal this one heard.
	refusalWrites inflight
	// pendingRefusals holds, for each message whose ledger writer runs (recordRefusal), the
	// refusals heard since that writer took the last ones (queueRefusalLocked): one writer per
	// message, so a client stuck in a reply loop costs the ledger's bucket one write in flight per
	// message, whatever number of replies it sends. Under framesMu.
	pendingRefusals map[dedupe.RefusalKey]*relayPendingRefusal
	// runStarts numbers the runs start makes (relayRun.startID). Only the loop reads or writes it.
	runStarts uint64

	// passed is the stored messages each relay acknowledged without a frame because the frame was
	// too large to relay (passTooLarge), which each get one WARN (relayPassedSet).
	passed relayPassedSet
	// beforeReconnectWait, when not nil, runs on a relay run's goroutine right before it waits for
	// a lost connection to come back (relay, bus.Reconnected), once relayNATS has returned.
	// Nothing outside a test sets it.
	beforeReconnectWait func(sessionID string)
	// beforeReply, when not nil, runs at the start of onReply, on the reply subscription's
	// goroutine, before the reply is read. Nothing outside a test sets it.
	beforeReply func()
	// deliveryEvents, when not nil, receives each delivery event once reportDelivery has written
	// it. Nothing outside a test sets it.
	deliveryEvents func(relayDeliveryEvent)
	// stalls watches, on the wall clock, for stretches the listener process was not scheduled
	// (relayStallWatch); the receipt wait does not count one against a frame (relayNATS).
	stalls relayStallWatch
}

// relayPassedSet is the stored messages the relays acknowledged without a frame, because the frame
// was too large to relay (sessionRelays.passTooLarge), by session, then by stream and sequence.
// The WARN for such a message is written once per listener process, also when a restart at the
// ack floor hands it back: the relay acknowledges it out of order, so while an earlier frame is
// unanswered it is above the floor, and a restart there delivers it again. The session is the
// first key because one stored message on a followed topic reaches the consumer of each session
// that follows it, and each such session gets its own WARN.
//
// Each start of a session's relay drops the entries its consumer can no longer hand back
// (prune): those at or below the ack floor the start read, and those of another stream. So the
// set holds, for each session, only the messages above the floor its relay last started from,
// and the ones passed since. A session whose relay never starts here again keeps its few
// entries. Such messages are rare: only a stored message within the frame's few hundred header
// bytes of the server's max payload is one.
type relayPassedSet struct {
	mu        sync.Mutex
	bySession map[string]map[relayPassed]struct{}
}

// relayPassed names, within one session's entries of relayPassedSet, a stored message a relay
// acknowledged without a frame: the stream's identity and the message's stream sequence.
type relayPassed struct {
	streamID string
	seq      uint64
}

// first records that sessionID's relay passed the message at seq on the stream streamID, and
// reports whether it was not recorded yet, which is when the caller writes the WARN.
func (s *relayPassedSet) first(sessionID, streamID string, seq uint64) bool {
	key := relayPassed{streamID: streamID, seq: seq}
	s.mu.Lock()
	defer s.mu.Unlock()
	passed, ok := s.bySession[sessionID]
	if !ok {
		if s.bySession == nil {
			s.bySession = map[string]map[relayPassed]struct{}{}
		}
		passed = map[relayPassed]struct{}{}
		s.bySession[sessionID] = passed
	}
	if _, logged := passed[key]; logged {
		return false
	}
	passed[key] = struct{}{}
	return true
}

// prune drops sessionID's entries that its consumer, started at start, can no longer hand back:
// those of another stream than start.StreamID, and those at or below start.AckFloor, which the
// consumer has every message acknowledged through.
func (s *relayPassedSet) prune(sessionID string, start bus.SessionConsumerStart) {
	s.mu.Lock()
	defer s.mu.Unlock()
	passed := s.bySession[sessionID]
	for key := range passed {
		if key.streamID != start.StreamID || key.seq <= start.AckFloor {
			delete(passed, key)
		}
	}
	if len(passed) == 0 {
		delete(s.bySession, sessionID)
	}
}

// relayTerm is the receive term a relay set serves (sessionRelays.setOwned), as the receive loop
// hands it over when the term begins (durableReceiver.begin), when the lease a pod joined while it
// received without one takes it (durableReceiver.joinTerm), and again at that term's adopt
// (durableReceiver.adopt). ctx ends when the term does, which the receive loop hears from the
// lease a moment after the lease itself ends the term. The term of a pod that receives without a
// lease, and the one joinTerm hands over until the adopt, carry the receive loop's own context,
// which only a shutdown ends. untilLoss is how long is left before another pod may hold the
// machine's lease (lease.UntilLoss), and nil for a term no lease bounds. handedOver is how long
// this pod's relays may still give back what they held under the term once it ends, and pass on a
// session's nak or progress, before another pod may act on a session's consumer
// (lease.UntilHandedOver): the loss deadline while the lease holds the term, and the successor's
// settle wait after this pod's own release of it. The term the standby decision of a pod that
// received without a lease clears carries one too, that same wait counted from the decision
// (lease.handOverWait, durableReceiver.joinTerm); any other term no lease bounds has none. What
// ends an act on a session's consumer under a term is termContext's rule; what ends a stopped
// run's hand-back is handOverLeft's.
type relayTerm struct {
	ctx        context.Context
	untilLoss  func() time.Duration
	handedOver func() time.Duration
}

// handOverLeft is how long a stopped run may still give back, with a nak, what it held under t
// (sessionRelays.handOverLeft): t's hand-over bound; for a term with a loss deadline and no
// hand-over bound of its own, that deadline; for a term no lease bounds, as long as its context
// lives; and nothing for no term at all.
func (t *relayTerm) handOverLeft() time.Duration {
	switch {
	case t == nil:
		return 0
	case t.handedOver != nil:
		return t.handedOver()
	case t.untilLoss != nil:
		return t.untilLoss()
	case t.ctx.Err() != nil:
		return 0
	}
	return math.MaxInt64
}

// relayFence is what each act on a session's consumer that sessionRelays.termContext's rule lists
// follows under the term a relay set serves. setOwned makes one when the relays gain a term, a
// child of that term's context, keeps it across each term that replaces another, and ends it when
// it clears the term or when the context of a term that replaced the gained one ends.
type relayFence struct {
	ctx context.Context
	end context.CancelFunc
	// term is the term the fence serves now, the one setOwned set last. A term set any other way, as
	// a test sets one, has no fence, and its acts follow its own context.
	term *relayTerm
	// unwatch stops the end of term's context from ending the fence, nil until a term replaces the
	// one the fence was made for, whose context is its parent.
	unwatch func() bool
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
// yet; how many naks its frames drew; how many refusals' classes the client sent for it (refusals),
// each a refusal whether or not a nak followed it; the delivery count of the last frame the session
// answered nak (relayFrame.delivered); the classes the client named for it, one bit for each place
// of relayRefusalClasses; when its last nak or class came (lastActive); the wall-clock times of its
// first and last refusal, nak or class, which its refused_message_end event names; and the
// Dispatch delivery the message is, if it is one (relayDispatchDeliveryOf), read at its first
// refusal.
//
// The owner is what lets a run end only what it holds: a run that leaves its session ends the
// entries it owns, or that a run which has returned owns (takeOwnedRefusalsLocked), so a run that
// settles after its replacement restarted the session's consumer, which adopts every entry
// (pruneRefusals), ends nothing its replacement relays. An entry moves only to a run at least as new
// as its owner (relayRunAtLeastAsNew): a late nak or class on a frame the old run still holds would
// otherwise hand the entry back to the run that leaves. Under sessionRelays.framesMu.
type relayRefused struct {
	owner          *relayRun
	firstNak       time.Time
	naks           int
	refusals       int
	delivered      uint64
	classes        uint8
	lastActive     time.Time
	firstRefusalAt time.Time
	lastRefusalAt  time.Time
	dispatch       relayDispatchDelivery
}

// heard stamps a refusal of frame's stored message, heard at wall on the wall clock, on r, an entry
// the relay held before when held: wall as the last refusal's time, and, at the first, as the
// first's, with the Dispatch delivery the message is. The message is read once, at its first
// refusal, which is rare, so its refused_message_end event names the delivery at an end the relay
// makes itself (endRefusal), where no frame of the message is at hand.
func (r *relayRefused) heard(frame *relayFrame, held bool, wall time.Time) {
	if !held {
		r.firstRefusalAt = wall
		r.dispatch = relayDispatchDeliveryOf(frame.data)
	}
	r.lastRefusalAt = wall
}

// The ends a refused message's line names when the relay ends the message itself (endRefusal):
// a role message copied to its role's kept lane and acknowledged (takeOverFrame), an edge frame
// acknowledged undelivered (acknowledgeWithheld), a frame too large to relay, acknowledged
// (passTooLarge); and the end of a message whose entry a refusal past the cap dropped
// (makeRefusalRoom), whose measurement is cut short there.
const (
	relayRefusalEndKeptLane     = "role_kept_lane"
	relayRefusalEndEdgeWithheld = "edge_withheld"
	relayRefusalEndTooLarge     = "too_large"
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

// noteRefusalLocked records that the session answered frame nak at now, wall on the wall clock
// (sessionRelays.refusals), and hands the entry to frame's run when that run is at least as new as
// its owner. The first nak sets the first nak's time, also over that of a class that came before
// it. It returns the entry a new message took the place of past the cap (makeRefusalRoom), if any.
// The caller holds framesMu.
func (m *sessionRelays) noteRefusalLocked(frame *relayFrame, now, wall time.Time) (relayRefusal, relayRefused, bool) {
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
	refused.heard(frame, noted, wall)
	refused.delivered = frame.delivered
	refused.lastActive = now
	if relayRunAtLeastAsNew(frame.run, refused.owner) {
		refused.owner = frame.run
	}
	refusals[key] = refused
	return evictedKey, evicted, dropped
}

// noteRefusalClassLocked records class, a place of relayRefusalClasses, on the stored message frame
// carries, counts it among the message's refusals, and hands the entry to frame's run when that run
// is at least as new as its owner: the client names the class at each refusal of its host, with a
// nak after it or none when it holds the frame and gives it to its host again. An entry made here
// takes now as its first refusal's time, until a nak, if one comes, takes it; wall is now on the
// wall clock. It returns the entry a new message took the place of past the cap (makeRefusalRoom),
// if any. The caller holds framesMu.
func (m *sessionRelays) noteRefusalClassLocked(frame *relayFrame, class int, now, wall time.Time) (relayRefusal, relayRefused, bool) {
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
	refused.refusals++
	refused.heard(frame, noted, wall)
	refused.lastActive = now
	if relayRunAtLeastAsNew(frame.run, refused.owner) {
		refused.owner = frame.run
	}
	refusals[key] = refused
	return evictedKey, evicted, dropped
}

// takeRefusalLocked removes the stored message frame carries from its session's refused messages,
// frame having been answered done or undeliverable, and returns the message's key and what the
// relay kept of it, if it kept anything. The caller holds framesMu.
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
		delete(refusals, key)
		if taken == nil {
			taken = map[relayRefusal]relayRefused{}
		}
		taken[key] = refused
	}
	if len(refusals) == 0 {
		delete(m.refusals, run.sessionID)
	}
	return taken
}

// endRefusal ends the refused message of sessionID at seq on the stream streamID, which the relay
// ended itself rather than send the session a frame of it: no answer of the session's can end it
// now. When this pod holds the message's entry, its line names how (relayRefusalEndKeptLane,
// relayRefusalEndEdgeWithheld, relayRefusalEndTooLarge), and the end emits the message's
// refused_message_end event through the refusal ledger. When it holds none and the message comes
// again (delivered, its delivery count, at least 2), the session may have refused it under
// another pod, or here before an eviction dropped its entry, so the end reads the ledger as a done
// of such a message does (relayUnheldMessageEnded), naming the Dispatch delivery data is, and
// emits for a record a refusal made. It runs on the relay's own goroutine, which writes its other
// lines too: the ledger's read and write delays only this session's run, and only for a message
// that comes again or that the session refused.
func (m *sessionRelays) endRefusal(sessionID, streamID string, seq, delivered uint64, data []byte, end string) {
	key := relayRefusal{streamID: streamID, seq: seq}
	m.framesMu.Lock()
	refusals := m.refusals[sessionID]
	refused, held := refusals[key]
	emit := (held || delivered >= 2) && m.claimMessageEndLocked(sessionID, key)
	delete(refusals, key)
	if len(refusals) == 0 {
		delete(m.refusals, sessionID)
	}
	m.framesMu.Unlock()
	switch {
	case held:
		m.reportDelivery(refusedFrameEndedEvent(sessionID, key, refused, refused.delivered, end, m.clk().Now(), emit))
	case emit:
		m.reportDelivery(unheldMessageEndedEvent(sessionID, key, relayDispatchDeliveryOf(data), end, relayHeardRefusals{}))
	}
}

// pruneRefusals drops the refused messages of run's session that its consumer, started at start,
// no longer holds unacknowledged: those of another stream than start.StreamID, and those at or
// below start.AckFloor, which the consumer has every message acknowledged through, by a path this
// relay did not see. No answer of the session's can end them, so each would otherwise wait for the
// session to leave the relay and then be logged with the whole time since its first nak. They are
// dropped with no line, since the relay did not see how they ended. run, whose restart started the
// consumer and whose pull delivers every message left, adopts each entry left whose owner is no
// newer than run (relayRefused.owner, relayRunAtLeastAsNew). The session's ended messages its
// consumer no longer holds are dropped by the same rule (relayEndedSet.prune): no copy of them comes.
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
	if ended := m.ended[sessionID]; ended != nil && ended.prune(start) {
		delete(m.ended, sessionID)
	}
}

// settleRefusals settles the refused messages of run's session as the run returns, after anything
// it handed over (handOver): a run whose session left this listener's relay ends those it owns, or
// that a returned run owns (takeOwnedRefusalsLocked), naming why, and one that returned with the
// session still this listener's leaves them for the session's next run. The session left when the
// run was cancelled for any reason but a new epoch (relayCancelledFor), or when the run's own lookup
// found it no longer this listener's, which lost reports with that lookup's reason. A new epoch
// replaces the run with one of the same session, which the message the run hands back goes to, so
// it ends nothing. A refused message's line ends on every path the session leaves by, a paused
// run's among them, which holds no pull and hands nothing over. A leave is no end of the message,
// which goes on under the next pod, so it emits no refused_message_end event, and a session that
// left drops the messages it ended (forgetMessageEnds). It marks the run returned under the same
// lock, for the loop (endReturnedRefusals).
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
	if lost {
		m.forgetMessageEnds(run.sessionID)
	}
}

// endReturnedRefusals ends the refused messages of run's session that run owns, or that a returned
// run owns, for reason, once the loop has cancelled run because the session left the relay, when
// run had already returned (relayRun.returned): it returned with the session still this
// listener's and left them, and nothing else ends them now. A run still going ends them itself as
// it returns (settleRefusals), and the cancellation hands it the same reason.
func (m *sessionRelays) endReturnedRefusals(run *relayRun, reason relayCancelReason) {
	m.framesMu.Lock()
	returned := run.returned
	var refusals map[relayRefusal]relayRefused
	if returned {
		refusals = m.takeOwnedRefusalsLocked(run)
	}
	m.framesMu.Unlock()
	m.logRefusalsEnded(run.sessionID, refusals, reason)
	if returned {
		m.forgetMessageEnds(run.sessionID)
	}
}

// logRefusalsEnded writes the line of each refused message of sessionID, in stream order, ended
// because the relay lost the session for reason. Each names the delivery count of the message's
// last frame the session answered nak. It emits no refused_message_end event: the message goes on
// under the relay the session moves to, which ends it.
func (m *sessionRelays) logRefusalsEnded(sessionID string, refusals map[relayRefusal]relayRefused, reason relayCancelReason) {
	if len(refusals) == 0 {
		return
	}
	now := m.clk().Now()
	inOrder := slices.SortedFunc(maps.Keys(refusals), func(a, b relayRefusal) int {
		return cmp.Or(strings.Compare(a.streamID, b.streamID), cmp.Compare(a.seq, b.seq))
	})
	for _, key := range inOrder {
		refused := refusals[key]
		m.reportDelivery(refusedFrameEndedEvent(sessionID, key, refused, refused.delivered, reason.String(), now, false))
	}
}

// relayCancelReason is why the loop cancelled a run. It is the cause the cancellation carries
// (context.WithCancelCause), which sets it atomically with the cancellation and propagates the
// set's own cause to every run under it, so the run's goroutine reads the reason from its context
// once it has returned, the line it writes then names it, and a person reading that line needs no
// source to hand. A run that finds its session no longer this listener's before the loop cancels
// it takes the reason from that lookup instead (sessionRelays.wanted, sessionRelays.relay). It is
// an unsigned integer over named constants rather than a distinct error per reason because this
// file already names its small sets that way (relayEvent, relayOutcome) and the zero value is a
// constant of the set.
type relayCancelReason uint32

const (
	// relayCancelUnknown: the context carries no cause of this set, which no cancellation of a
	// run or of the set leaves behind; the word keeps the log field readable rather than empty.
	relayCancelUnknown relayCancelReason = iota
	// relayCancelNotOurs: the session is no longer this listener's to relay, because it
	// registered again through another listener or its entry left consumer delivery; the end of
	// this machine's receive term is relayCancelTermEnded. Its consumer is no longer this
	// listener's to act on either, so the run gives back nothing it held, and passes on no nak or
	// progress of the session's from the moment this listener found the session gone elsewhere
	// (relayRun.disowned): the relay that takes the session next, another machine's or this one's at
	// the session's next registration on consumer delivery, restarts the consumer at its ack floor
	// and sends each message once more (sessionRelays.handOver, sessionRelays.onReply).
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
	// relayCancelTermEnded: this machine's receive term ended, so this task relays nothing until
	// it serves a term again.
	relayCancelTermEnded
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
	case relayCancelTermEnded:
		return "term_ended"
	default:
		return "unknown"
	}
}

// Error is the same word as String, so a reason is usable as the cause of a cancellation
// (context.WithCancelCause), which takes an error.
func (r relayCancelReason) Error() string { return r.String() }

// relayHandOverLines is what the one hand-over line of a run that lost its session says for the
// reason it lost it (relayCancelReason): whole once it has given the server back every message it
// held and the server confirmed it, failed when a nak of one of them, the drain of its pull or
// that confirmation did not reach the server (sessionRelays.release, bus.SessionPull.Release,
// sessionRelays.confirmGiveBack). A hand-over whose bound ran out first writes
// relayHandOverPastBoundLine instead, whatever the reason.
//
// A session whose record is gone gets lines of its own because no listener relays it
// (sessionRelays.wanted), so the messages the run gives back wait on its consumer instead of
// going to a next owner. What becomes of them turns on how the record went: a stop or a reap
// took the consumer with the record and the server drops the naks, while a record that lapsed
// leaves the consumer standing and the session is delivered those messages when it registers
// again (relayCancelSessionGone). The line names both, since the run has nothing to tell the
// two apart by and a sleeping laptop's line reads as loss otherwise. A session that is no longer
// this listener's to relay (relayCancelNotOurs) is given nothing back, and its lines say so: whole
// once the server confirmed its pull's end, failed when it did not. The other reasons leave the
// session's record and its consumer where they are, so the naks have the server deliver those
// messages to that consumer's next pull at once.
func relayHandOverLines(reason relayCancelReason) (whole, failed string) {
	switch reason {
	case relayCancelSessionGone:
		return "session relay stopped; the session has no record, so nothing relays it; the messages it held stand on the session's consumer, which delivers them when the session registers again, and nobody is delivered them where a stop or a reap deleted that consumer with the record",
			"session relay stopped; it could not give the server back every message it held, and the session has no record, so nothing relays it; the messages it held stand on the session's consumer, those it could not give back only once their ack wait passes, and nobody is delivered them where a stop or a reap deleted that consumer with the record"
	case relayCancelNotOurs:
		return "session relay stopped; the session is no longer this listener's to relay, so it gave the server back nothing: the relay that takes the session next restarts its consumer at the ack floor and sends each message this run held once more",
			"session relay stopped; the session is no longer this listener's to relay, so it gave the server back nothing, and the server did not confirm the end of its pull: the relay that takes the session next restarts its consumer at the ack floor and sends each message this run held once more"
	}
	return "session relay stopped; it gave the server back the messages it held, so they are delivered again at once rather than after the consumer's ack wait",
		"session relay stopped; it could not give the server back every message it held, and each one it did not is delivered again only after the consumer's ack wait"
}

// relayHandOverPastBoundLine is the one hand-over line of a run whose hand-over bound ran out
// before it had given the server back, and had the server confirm, every message it held
// (sessionRelays.handOverLeft): another pod may act on the session's consumer by then, so the run
// gave back no more, and the pod that relays the session next sends each message it did not give
// back once more, at its restart at the ack floor. Its returned counts the messages the run gave
// back before then, which the server may not have read before the bound.
const relayHandOverPastBoundLine = "session relay stopped; its hand-over bound ran out: another pod may act on the session's consumer by now, so it gave the server back no more of the messages it held, and the pod that relays the session next sends each one it did not give back once more"

// relayCancelledFor is why the run on ctx was cancelled, as the line a stopped run writes names
// it. A stop cancels the whole set's context (sessionRelays.stop), whose cause every run's
// context carries, so a run that returned before the loop reached stopAll still says that the
// listener is stopping.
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
	cancel    context.CancelCauseFunc
	// ctx is the run's context, which cancel ends when the run is stopped or replaced, and which
	// ends as well when the run returns on its own (start): the dead letter of a message the
	// session answered undeliverable is tried again only while it lasts (storeUndeliverableLetter).
	// Set by start before the run's goroutine starts, and read-only after.
	ctx context.Context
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
	// registration that takes that lock after the restart (relayRun.restartedBefore).
	restartedAt atomic.Uint64
	// resume carries, at most one at a time, the wakes the loop sent for the session's registrations
	// and edge role claims, as the highest of their marks (sessionDelivery.mark) not taken yet
	// (relayRun.wake): a run waiting to retry takes any instead of waiting its backoff out, and a
	// paused run one above the mark of the frame it paused on (sessionRelays.apply,
	// relayRun.waitRetry, relayRun.waitPause).
	resume chan uint64
	// pausedOn is the mark (relayFrame.sentMark) of the frame the run last paused on: the oldest
	// one the session had not answered when its receipt wait passed (relayNATS). Only the run's own
	// goroutine reads or writes it.
	pausedOn uint64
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
	// order they were sent, its frames the session may not have answered yet. disowned is set once
	// this listener found the run's session no longer its own because it moved to another listener
	// or left consumer delivery (relayCancelNotOurs), at the loop's stop of the run (stopRun) or at
	// the run's hand-over for that reason (handOver): from then a reply to one of its frames is
	// passed on to the consumer only as a done (onReply). All three under sessionRelays.framesMu.
	outstanding map[string]*relayFrame
	unanswered  []*relayFrame
	disowned    bool
	// lost is the last pull the run started, once that pull itself ended (pullEnded), lost with
	// its connection (relayReconnected) or failed (relayRetry), or a frame publish on its
	// connection failed (bus.ErrReconnecting or nats.ErrConnectionClosed), or it or a frame's
	// publish was ended by the term it was held to, at its bound, past which another pod may hold
	// the lease (bus.ErrSessionPullBound), or at the term's end (relayNATS): kept with the run's
	// frames until the run's next restart starts a pull, which forgets those frames and stops it
	// (relayNATS), or until the run returns, which hands them over when the run lost its session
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

// wake has a run waiting to retry, or one paused on a frame sent before heard, restart at once: the
// session registered, or at the edge claimed a role, at heard, that registration's or claim's mark
// (sessionDelivery.mark). The run holds the highest mark of the wakes it has not taken yet
// (relayRun.resume), and its pause takes a wake only for a registration heard after the frame it
// paused on went out (waitPause), so a wake sent while the run relays ends the next pause only
// when the frame that pause is about went out before it. A wake sent before a restart that starts
// the run's pull is dropped (dropWake); one sent after that restart is kept, and ends the retry
// wait of a failure after it at once (waitRetry). It reports false, sending nothing, once the run
// is returning: the caller then starts a run in its place.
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

// exit marks the run as returning, and reports the wake waiting for it, by its mark, if one is: a
// registration, or at the edge a role claim, the loop heard since the run last took a wake or its
// last restart started its pull (dropWake), for which no run would start otherwise.
func (r *relayRun) exit() (uint64, bool) {
	r.exitMu.Lock()
	defer r.exitMu.Unlock()
	r.exiting = true
	select {
	case heard := <-r.resume:
		return heard, true
	default:
		return 0, false
	}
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
// frame the run paused on (relayRun.pausedOn), or the end of the run. It reports whether the run
// goes on, and whether a wake ended the wait.
//
// A wake above from ends the pause at once, whether the loop sent it before the pause began, while
// the probe that paused waited for its receipt, or during the pause: the registration, or at the
// edge the role claim, came after that frame went out, which may have been before the session
// opened the relay subject the registration holds. A wake at or below from is taken and dropped:
// its registration came before the frame went out, so the frame went to the relay subject that
// registration holds and the session left it unanswered. That registration has had its probe, and a
// session that registers and never answers costs no restart of its consumer every receipt wait.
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
		case <-timer.C():
			return true, false
		}
	}
}

// waitRetry waits out a run's retry backoff after a failed call or pull, d, a wake, or the end of
// the run, and reports whether the run goes on. It takes any wake sent since the run's last restart
// started its pull, one sent before the wait began included: a registration, or at the edge a role
// claim, heard while the failed call or pull ran restarts the run at once. A wake from before that
// restart is gone (dropWake), so it costs the run no step of its backoff. A pause takes only a wake
// heard after the frame it paused on (waitPause).
func (r *relayRun) waitRetry(ctx context.Context, c clock.Clock, d time.Duration) bool {
	timer := c.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-r.resume:
	case <-timer.C():
	}
	return true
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

// relayFrame is a frame a NATS relay sent and the session has not answered with done, nak or
// undeliverable.
type relayFrame struct {
	run    *relayRun
	acker  bus.SessionAcker
	sentAt time.Time
	// sentWall is when the frame was published on the stall watch's wall clock
	// (relayStallWatch.now), which tells whether the process stopped after it went out.
	sentWall time.Duration
	// sentSeq orders frames of the run stamped with the same sentAt.
	sentSeq uint64
	// subject, streamSeq and data are the stored message the frame carries, kept for the one
	// line a frame the settle grace cut earns (settleStoppedFrames) and for the dead letter of one
	// the session answers undeliverable (markUndeliverable); streamSeq also names the message among
	// its stream's (streamID). data is the message's own bytes, which the frame was published from;
	// nothing on the relay's hot path reads it back. storedAt is when the stream stored the message.
	subject   string
	streamSeq uint64
	data      []byte
	storedAt  time.Time
	// sentMark is the mark (sessionDelivery.mark) the frame took just before it was published
	// (publishFrame). A registration whose mark is above it may have opened the session's relay
	// subject only after the frame went out, so a pause on this frame ends at that registration's
	// wake (relayRun.waitPause).
	sentMark uint64
	// delivered is the message's delivery count, 1 the first, as the consumer reported it to the
	// pull that published the frame (bus.SessionMessage.Delivered, relayHeaderDelivered). The
	// count is the message's and not the reply's, so the frame carries it from publishFrame to
	// the nak onReply sends (relayNakDelayFor).
	delivered uint64
	// answered is set once the session sent any reply word for the frame (a refusal's class or
	// summary is none), or once NATS refused the frame as too large to relay (publishFrame), under
	// framesMu.
	answered bool
	// streamID is the stream the frame's stored message is on (publishFrame). With streamSeq it
	// names the message: a redelivery of it is another frame with another token, so the message's
	// refusals are kept by these (sessionRelays.refusals).
	streamID string
	// summaryHeard is set, under framesMu, once onReply has logged a refusal summary sent on the
	// frame's reply subject, so a frame has one summary logged whatever is sent after it.
	summaryHeard bool
	// heard is what the client's refusal replies on the frame's reply subject said, under framesMu:
	// the classes of each refused:<class> and of a refusal summary, and the wall-clock times of the
	// first and last refusal they name (relayHeardRefusals). A done of the frame whose message the
	// relay holds no entry of reads the refusal ledger when it heard any, so a message whose entry
	// a refusal past the cap dropped (makeRefusalRoom) still ends with its history: a client that
	// gives a refused frame to its host again answers that same frame, on its first delivery. With
	// the ledger down, the end emits what the frame heard; and a dead letter says the session
	// refused the message only when the frame, or the message's entry, heard a refusal.
	heard relayHeardRefusals
	// gapMark is the repository gap mark the frame carried (the owed mark publishFrame was given),
	// "" for a frame that carried none and for a stream retention gap. The relay clears the mark
	// when it publishes the frame; a nak means the session did not take it (a slow consumer, or the
	// socket withholding it on a replica with no fresh answer), so onReply re-marks the session by
	// this, and the mark is not lost to a frame that never reached the client.
	gapMark string
}

// envelope is the stored message a frame carries, decoded for the one line a frame in doubt
// earns; an envelope that will not decode is the zero one, which names no event.
func (f *relayFrame) envelope() contracts.Envelope {
	var item contracts.Envelope
	_ = decodeStoredEnvelope(f.data, &item)
	return item
}

// relayEdgeInFlight is how many of a session's frames an edge listener's relay holds in flight,
// awaiting done or nak: its session consumers' MaxAckPending (bus.SessionConsumers.SetMaxAckPending),
// in place of bus.SessionConsumerMaxAckPending. A relay socket buffers what a client has not read
// yet (relaySocketPendingMsgs, relaySocketPendingBytes), so a restart at the ack floor sends a
// prompt client no more than its socket holds, however large the session's backlog.
const relayEdgeInFlight = 16

// startSessionRelays starts the relay of delivery's session consumers and makes it delivery's
// relay (sessionDelivery.relay). It relays nothing until a receive term is set (setOwned). A reply
// subscription the server refuses, under the NATS grant or otherwise, is its error, and it starts
// nothing then: main closes delivery and tries both again (openStartConnection).
//
// An edge listener's relay (cfg.edge set) takes its receipts under its own machine's receipt
// family (natsgrant.EdgeRelayReplyPrefix) and a nuid of its own rather than under a reply inbox:
// the session of an edge listener answers its frames over its relay socket, whose replica may be
// another machine's, and the edge's grant publishes every machine's receipts and subscribes only
// its own machine's, and no reply inbox (natsgrant.Edge). So the replica serving the socket
// publishes the client's receipt on the owner's subject, which the owner alone reads. Its
// consumers hold at most relayEdgeInFlight frames in flight; it is started before /v1 opens, so
// before any consumer is created, and each start try sets that bound on its own connection's
// consumers. Relays built without a refusal ledger (cfg.refusals) panic, as a delivery handler
// built without its deferral set does: main always gives one, and a test that builds a config sets
// its own.
func startSessionRelays(delivery *sessionDelivery, cfg listenerDeliveryHandlerConfig) (*sessionRelays, error) {
	if cfg.refusals == nil {
		panic("session relays built without their refusal ledger (refusals)")
	}
	inbox := delivery.consumers.NewInbox()
	if cfg.edge != nil {
		inbox = natsgrant.EdgeRelayReplyPrefix(cfg.machineID) + "." + nuid.Next()
		delivery.consumers.SetMaxAckPending(relayEdgeInFlight)
	}
	m := &sessionRelays{
		delivery:      delivery,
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
		replyReadWait: relayReplyReadWait,
		handOverWait:  bus.SessionPullDrainWait,
		loopDone:      make(chan struct{}),
		events:        map[string]relayNotice{},
		wake:          make(chan struct{}, 1),
		relays:        map[string]*relayRun{},
		stopped:       map[string]<-chan struct{}{},
		restarts:      make(chan struct{}, relayRestartLimit),
		frames:        map[string]*relayFrame{},
	}
	m.reMark = m.reMarkWithheldGap
	m.frameBound = m.pullBound
	m.giveBackBound = m.giveBackLeft
	if err := delivery.consumers.SubscribeReplies(inbox+".>", m.onReply); err != nil {
		return nil, err
	}
	m.ctx, m.cancel = context.WithCancelCause(context.Background())
	m.handOverCtx, m.handOverEnd = context.WithCancelCause(context.Background())
	m.stopChange = cfg.sessions.OnChange(m.onChange)
	delivery.relay = m
	m.stalls.start(m.ctx)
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

// setOwned records which receive term of its machine this task serves: term, or none when term is
// nil. Gaining one starts the relay of every session the cache holds for this machine, each
// restarted at its ack floor; losing it stops every relay. A term that replaces another, as a
// lease that joins takes the term over (durableReceiver.joinTerm, durableReceiver.adopt), starts and
// stops nothing, and each relay goes on pulling. It keeps the fence each act a relay starts on a
// session's consumer follows (termContext): a term gained makes it, a replace keeps it, and a
// clear ends it. A clear keeps the term it cleared, which the settle and the hand-back of each run
// it stops are held to (handOverLeft). The consumer sweep hears of each gain and loss (sweep),
// before the loop does, so its next pass after a gain waits for the list the loop makes for it; a
// replace is neither.
//
// A term whose context has already ended is not taken and changes nothing: one that ended after
// the receive loop prepared the durable and before its receiving began (durableReceiver.begin), so
// this task relays nothing for it and starts no relay, or the term an adopt hands over once a
// shutdown has come (durableReceiver.run, durableReceiver.adopt) or once its lease lost the term
// between the join and the adopt (durableReceiver.serveTerm), so the relays keep the term they
// had. The check is made under eventsMu, where the term is set and where every restart reads it
// (termContext). A term that ends just after the check is taken all the same: each restart under
// it finds its context ended and acts on no consumer, and the term's end then stops every relay
// (durableReceiver.end).
func (m *sessionRelays) setOwned(term *relayTerm) {
	if m == nil {
		return
	}
	m.eventsMu.Lock()
	if term != nil && term.ctx.Err() != nil {
		m.eventsMu.Unlock()
		return
	}
	if term == nil && m.term != nil {
		m.cleared = m.term
	}
	m.term = term
	m.fenceLocked(term)
	owned := term != nil
	changed := m.owned.Swap(owned) != owned
	m.eventsMu.Unlock()
	if !changed {
		return
	}
	if owned {
		m.sweep.bindingGained()
	} else {
		m.sweep.bindingLost()
	}
	m.logger.Info("session relays follow the receive term", slog.Bool("relaying", owned))
	m.eventsMu.Lock()
	m.ownershipChanged = true
	m.eventsMu.Unlock()
	m.signal()
}

// fenceLocked makes the fence follow term, which setOwned sets, under eventsMu: a clear ends it, a
// term gained makes a new one, a child of that term's context, and a term that replaces another
// keeps it, and the end of the new term's context ends it too. A fence whose term's context ended
// with no clear after it is not kept: the next term is a gain.
func (m *sessionRelays) fenceLocked(term *relayTerm) {
	f := m.fence
	if f != nil && f.unwatch != nil {
		f.unwatch()
		f.unwatch = nil
	}
	switch {
	case term == nil:
		if f != nil {
			f.end()
		}
		m.fence = nil
	case f == nil || f.ctx.Err() != nil:
		if f != nil {
			f.end()
		}
		ctx, end := context.WithCancel(term.ctx)
		m.fence = &relayFence{ctx: ctx, end: end, term: term}
	default:
		f.term = term
		f.unwatch = context.AfterFunc(term.ctx, f.end)
	}
}

// registered implements sessionRelay: the session registered, or at the edge claimed a role through
// this listener, at heard, that registration's or claim's mark (sessionDelivery.mark). A relay that
// ended starts again; one that waits to retry, or paused on a frame sent before heard, starts again
// at once (relayRun.wake); and a new epoch restarts it at the ack floor, unless it restarted after
// heard (relayRun.restartedBefore).
func (m *sessionRelays) registered(sessionID string, epochChanged bool, heard uint64) {
	event := relayResume
	if epochChanged {
		event |= relayRestart
	}
	m.enqueue(sessionID, event, heard)
}

// onChange hears every change to a session's cached entry.
func (m *sessionRelays) onChange(sessionID string) {
	if m.owned.Load() {
		m.enqueue(sessionID, relayCheck, 0)
	}
}

// enqueue tells the loop event about sessionID, with heard, the mark of the registration or role
// claim it is for, or 0. The flags merge with those the loop has not taken yet, and the highest mark
// stays: a resume's as woke, a restart's as heard (relayNotice).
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

// stop stops every relay and waits, within ctx, for the relay loop and every run to return, for
// every line onReply started off its callback (lines) to be written, for every undeliverable
// message's dead letter and ack (undeliverables), which the runs' end stops retrying, and for every
// refusal onReply heard to be written to the refusal ledger (refusalWrites); a run stopped while it
// pulls returns the messages it holds with a nak before it ends, while no other pod may act on the
// session's consumer yet (release, handOverLeft). The hand-overs' one wait ends handOverWait after
// the stop began, or when stop returns, so a stop on a hub that answers nothing spends no longer on
// them than that. When ctx ends first, stop warns and returns while that work still runs, so a run
// still going may then publish a frame, have one acked on the session's done reply (onReply) or
// nak what it holds while its hand-over bound lasts. The session-consumer connection is drained
// after it (sessionDelivery.drain).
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
	if !m.undeliverables.wait(ctx) {
		m.logger.Warn("session relay dead letters of undeliverable messages still being sent at shutdown")
	}
	if !m.refusalWrites.wait(ctx) {
		m.logger.Warn("session relay refusals still being written to the refusal ledger at shutdown")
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
			m.pruneStopped()
			continue
		case <-m.wake:
		}
		m.eventsMu.Lock()
		events, ownershipChanged := m.events, m.ownershipChanged
		m.ownershipChanged = false
		if events == nil {
			// stop has begun; the cancellation it makes next ends the loop.
			m.eventsMu.Unlock()
			continue
		}
		m.events = map[string]relayNotice{}
		m.eventsMu.Unlock()
		if ownershipChanged {
			if !m.owned.Load() {
				m.stopAll(relayCancelTermEnded)
				continue
			}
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
			var complete bool
			m.listed, complete = m.listConsumers()
			m.sweep.bindingListed(m.listed, complete)
		}
		for sessionID, notice := range events {
			m.apply(sessionID, notice)
		}
		m.listed = nil
	}
}

// apply makes sessionID's relay match its entry and notice: started when the session is this
// listener's to relay, stopped when it is not, started again when it registered or, at the edge, claimed a role
// here and the run ended or is returning on its own (relayRun.wake), restarted at the ack floor on
// a new epoch registered after the run's last restart (relayRun.restartedBefore), and otherwise
// woken with the mark of that registration or claim (relayNotice.woke), which restarts at once a
// run waiting out a retry, or a pause on a frame sent before that mark (relayRun.waitPause).
func (m *sessionRelays) apply(sessionID string, notice relayNotice) {
	event := notice.event
	run := m.relays[sessionID]
	if ours, why := m.wanted(sessionID); !ours {
		if run != nil {
			m.stopRun(sessionID, run, why)
			m.endReturnedRefusals(run, why)
		}
		m.forgetRepositoryGap(sessionID)
		// A run of give-backs of a session that leaves ends unlogged: no mark write of it lands here.
		m.repositoryGapsMu.Lock()
		delete(m.givenBack, sessionID)
		m.repositoryGapsMu.Unlock()
		return
	}
	switch {
	case run == nil:
		m.start(sessionID, nil)
	case run.ended():
		if event&relayResume != 0 {
			m.start(sessionID, run.done)
		}
	case event&relayRestart != 0 && run.restartedBefore(notice.heard):
		run.cancel(relayCancelNewEpoch)
		m.start(sessionID, run.done)
	case event&relayResume != 0:
		if !run.wake(notice.woke) {
			// The run is returning on its own: a run in its place takes the registration.
			m.start(sessionID, run.done)
		}
	}
}

// pruneAdmissions forgets, as of now, the admission of each session the cache holds no entry of
// (session.SessionRegistry.Get) that this replica admitted more than edgeAdmissionGrace ago
// (edgeAdmissions.prune): a session that deregistered, or whose entry lapsed, keeps no list here.
// Every listener that is no edge records no admission, and this forgets nothing there.
func (m *sessionRelays) pruneAdmissions(now time.Time) {
	m.delivery.admissions.prune(now.Add(-edgeAdmissionGrace), func(sessionID string) bool {
		_, err := m.sessions.Get(sessionID)
		return err != nil
	})
}

// stopAll stops every relay, each cancelled for reason: the listener is stopping, or the
// machine's receive term ended. Each caller names its own, so the line a stopped run writes says
// which happened. No session is this listener's to relay after it, so every gap mark this process
// noted is forgotten (forgetRepositoryGap's rule): the entries keep theirs for the pod that relays
// the sessions next, and this one reads them again from the entries if its term comes back. Every
// run of give-backs ends with it too, unlogged, as apply ends the run of a session that leaves
// (givenBack): a give-back under a later term starts a run of its own and logs it. It cancels the
// runs and waits for none of them, so a run its term's end cancelled during a repository gap
// write (noteRepositoryGap) may still note that mark, or count the give-back that follows a failed
// write (giveBackWithheld), here after the clear. The session's entry carries the same mark,
// written before it, so nothing acts on the noted one that would not act on the entry's. A re-mark
// after a nak (reMarkWithheldGap) runs on no term and is not waited for either, and one whose
// write fails notes a fresh mark the entry does not carry, after the clear too: where this
// listener's term comes back and it relays the session again, the run sends that mark from this
// process (owedRepositoryGap), and no other listener learns of it. A term that comes back starts
// each session's next run, which waits for the run this stopped (stopped, start).
func (m *sessionRelays) stopAll(reason relayCancelReason) {
	for sessionID, run := range m.relays {
		m.stopRun(sessionID, run, reason)
		m.endReturnedRefusals(run, reason)
	}
	m.repositoryGapsMu.Lock()
	defer m.repositoryGapsMu.Unlock()
	clear(m.repositoryGaps)
	// Without this clear a give-back under a later term would count on as a later give-back of a
	// run this term began: giveBackWithheld would log no line for it, and the next mark write or
	// fresh repository answer would log an end that counts this term's give-backs as well.
	clear(m.givenBack)
}

// stopRun cancels sessionID's run for reason and takes it out of relays with no run in its place,
// keeping its done for the session's next run to wait for (stopped). A run stopped because its
// session is no longer this listener's (relayCancelNotOurs) is disowned before it is cancelled, so
// no nak or progress of the session's reaches the consumer from this stop on, though the run's own
// hand-over comes only once it has seen the cancellation (disown).
func (m *sessionRelays) stopRun(sessionID string, run *relayRun, reason relayCancelReason) {
	if reason == relayCancelNotOurs {
		m.disown(run)
	}
	run.cancel(reason)
	delete(m.relays, sessionID)
	m.stopped[sessionID] = run.done
}

// disown marks run as one whose session this listener no longer holds (relayRun.disowned): from
// here a reply to any of its frames passes on a done alone (onReply).
func (m *sessionRelays) disown(run *relayRun) {
	m.framesMu.Lock()
	run.disowned = true
	m.framesMu.Unlock()
}

// pruneStopped forgets each stopped run that has returned (stopped): a session's next run has
// nothing of it to wait for.
func (m *sessionRelays) pruneStopped() {
	for sessionID, done := range m.stopped {
		select {
		case <-done:
			delete(m.stopped, sessionID)
		default:
		}
	}
}

// wanted reports whether this listener relays sessionID: it serves its machine's receive term,
// and the session's entry records consumer delivery and names this machine. The reason it
// answers beside that is why the relay of a session it does not want is cancelled, taken from
// the very lookup that decided it rather than from a second one, which the session could have
// changed under; it is relayCancelUnknown for a session this listener does relay.
func (m *sessionRelays) wanted(sessionID string) (bool, relayCancelReason) {
	if !m.owned.Load() {
		return false, relayCancelTermEnded
	}
	// Get answers nats.ErrKeyNotFound and nothing else: the cache holds no record of the
	// session, or holds one the bucket's maximum age has passed (session.SessionRegistry.Get).
	entry, err := m.sessions.Get(sessionID)
	if err != nil {
		return false, relayCancelSessionGone
	}
	if entry.Delivery != session.DeliveryConsumer || entry.MachineID != m.machineID {
		return false, relayCancelNotOurs
	}
	return true, relayCancelUnknown
}

// listConsumers reads every session consumer at once (bus.SessionConsumers.ListSessionConsumers)
// for the relays that gaining the receive term starts together, so a relay whose consumer a
// restart would keep unchanged starts pulling with no call of its own (sessionRelays.restart). It
// returns nil when the list fails, and each relay then reads its own consumer; a list the NATS
// user may not make is logged once. Usable entries of an incomplete list still let relays keep
// their consumers, but cannot settle the sweep's causes. A list whose connection was lost
// (bus.ErrRequestLostWithConnection) is made again once the connection is back, inside the list's
// budget (bus.Reconnected): it holds nothing while it waits, and the session consumers' client
// answers a list made while its connection is down with that error at once.
func (m *sessionRelays) listConsumers() (map[string]*jetstream.ConsumerInfo, bool) {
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

// start starts a run of sessionID's relay, once the run it replaces, previous, has returned, or,
// with no run to replace, the run of the session the loop last stopped (stopped). A run started by
// the burst of gaining the receive term takes the session's listed consumer.
func (m *sessionRelays) start(sessionID string, previous <-chan struct{}) {
	if previous == nil {
		previous = m.stopped[sessionID]
	}
	delete(m.stopped, sessionID)
	ctx, cancel := context.WithCancelCause(m.ctx)
	m.runStarts++
	run := &relayRun{sessionID: sessionID, cancel: cancel, ctx: ctx, done: make(chan struct{}), resume: make(chan uint64, 1), listed: m.listed[sessionID], listedAt: m.listedAt, startID: m.runStarts}
	m.relays[sessionID] = run
	m.runs.Go(func() {
		defer close(run.done)
		// A run that returns on its own ends its context too, after the check below reads it, so
		// what lasts only while the run does, the dead-letter tries of the messages its session
		// answered undeliverable (storeUndeliverableLetter), ends however the run ends.
		defer cancel(nil)
		// A run replaced or stopped is always cancelled first, so it returns once it has handed
		// its frames back; the wait keeps two pulls of one consumer from overlapping, and the
		// stopped run's naks from reaching the consumer this run's restart creates again.
		if previous != nil {
			<-previous
		}
		m.relay(ctx, run)
		if heard, woken := run.exit(); woken && ctx.Err() == nil {
			// The loop heard a registration while the run returned on its own.
			m.enqueue(sessionID, relayResume, heard)
		}
	})
}

// relay runs one session's relay until it stops or loses ownership. It restarts at the ack
// floor after a failed call or pull, with a wait that doubles from relayRetryFirst to relayRetryMax.
// A registration or an edge role claim through this listener can cut that wait short.
// After a pause, the wait doubles from pauseFirst to pauseMax. Only a registration or claim heard
// after the frame it paused on went out can cut that wait short (relayRun.waitPause).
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
// doubling from relayRetryFirst to relayRetryMax, so repeated quick losses do not spin: a probe's
// false "down" on a box loaded past the bus's ConnLockWait, or a link that flaps faster than a
// restart, loses every restart at once though the connection reads back. The time a restart waited
// in line for its turn or the session's lock is no part of how quickly it was lost. The main and
// session-consumer connections reconnect apart (relayRun.connLostOnMain), so a loss of one after
// the other came back starts no such wait.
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
// cut short is logged once an episode too, with the backoff it cut short.
func (m *sessionRelays) relay(ctx context.Context, run *relayRun) {
	// sessionLost is set, with the reason, once the run's own lookup finds its session no longer
	// this listener's (wanted, below). The deferred settle runs after the hand-over deferred below
	// it.
	sessionLost, sessionLostFor := false, relayCancelUnknown
	defer func() { m.settleRefusals(ctx, run, sessionLost, sessionLostFor) }()
	defer func() {
		if run.lost == nil {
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
	if wait := m.formerSettleWait(); wait > 0 {
		// A pod that released this machine's lease has its stopped relays settling the frames
		// they had unanswered (settleStoppedFrames); restarting the session's consumer at its
		// ack floor before that is over would publish a frame it is still acking a second time.
		// A pod that delivered without a lease beside this term's subscription may still be
		// relaying the session until its standby mark is read (lease.BesideWait), so the wait is
		// read again every settlePoll.
		m.logger.LogEvent(slog.LevelDebug, "session relay waits out the former holder's settle bound before it restarts the session's consumer",
			slog.String("session_id", run.sessionID), slog.String("wait", wait.String()))
		for ; wait > 0; wait = m.formerSettleWait() {
			if waitUnlessDone(ctx, min(wait, settlePoll)) != nil {
				return
			}
		}
	}
	retry, pause, paused, resumed := relayRetryFirst, m.pauseFirst, false, false
	// A quick second loss waits out the retry backoff only when it is a loss of the same
	// connection as the first: the main and session-consumer connections reconnect apart, so moving
	// from one outage to the other starts no failure backoff.
	afterLoss, lastLossOnMain := false, false
	for {
		run.heardAt = time.Time{}
		outcome := m.relayNATS(ctx, run)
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
			return
		case relayReconnected:
			if m.beforeReconnectWait != nil {
				m.beforeReconnectWait(run.sessionID)
			}
			// The wait holds nothing; however it ends - the connection back, its client stopped, a
			// dial of a replacement that failed, or a loss that names no client to wait for - the
			// relay restarts as after any loss, and the restart says which.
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
				return
			}
			if woken && !resumed {
				resumed = true
				m.logger.Info("session relay resumed: the session registered, or at the edge claimed a role, after the frame the relay paused on went out, so it sends again at once rather than after the pause backoff",
					slog.String("session_id", run.sessionID),
					slog.String("backoff", pause.String()))
			}
			pause = min(pause*2, m.pauseMax)
		case relayRetry:
			if !run.waitRetry(ctx, m.clk(), retry) {
				return
			}
			retry = min(retry*2, relayRetryMax)
		}
		afterLoss = reconnected
		if ours, why := m.wanted(run.sessionID); !ours {
			sessionLost, sessionLostFor = true, why
			// A run that holds a lost pull here has lost its session as surely as a cancelled
			// one: the loop cancels it for the same reason a moment later (apply, stopAll), and a
			// run that returned with no hand-over would leave every message it holds to its ack
			// wait. So it hands them over now, naming the reason the lookup gave.
			if run.lost != nil && ctx.Err() == nil {
				m.handOver(run, run.lost, why)
				run.lost = nil
			}
			return
		}
	}
}

// formerSettleWait is how long a former holder that released this machine's lease may still be
// settling the frames it had unanswered (lease.FormerSettleWait), zero for a listener with no
// lease and once the wait has passed.
func (m *sessionRelays) formerSettleWait() time.Duration {
	if m.formerSettle == nil {
		return 0
	}
	return m.formerSettle()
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
// the session's lock.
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
			var pull *bus.SessionPull
			if pull, err = m.delivery.consumers.Pull(callCtx, sessionID, start.Name, m.pullBound); err == nil {
				m.recordLastFloor(callCtx, sessionID, start)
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
	// The restart's own calls are held to the term (termContext), on the context marked as made
	// under the lock and the turn.
	restartCtx, stopRestart, current := m.termContext(locked)
	if !current {
		unlock()
		m.logger.Info("session relay did not restart the session's consumer: this pod's receive term is over, or another pod may hold the machine's lease; it tries again after its retry wait while the session is still this listener's",
			slog.String("session_id", sessionID))
		return bus.SessionConsumerStart{}, nil, relayRetry
	}
	defer stopRestart()
	var start bus.SessionConsumerStart
	if run.lost != nil {
		start, err = m.delivery.consumers.RestartAtFloorDroppingRequests(restartCtx, sessionID, filter)
	} else {
		start, err = m.delivery.consumers.RestartAtFloor(restartCtx, sessionID, filter)
	}
	if err != nil && restartCtx.Err() != nil && callCtx.Err() == nil {
		unlock()
		m.logger.Info("session relay restart cut off: this pod's receive term ended, or another pod may hold the machine's lease, before the restart was over; a call it had already sent can still land, and it tries again after its retry wait while the session is still this listener's",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
		return bus.SessionConsumerStart{}, nil, relayRetry
	}
	// A restart the server answered with a refusal left no filter of this row on the consumer; a
	// restart whose answer did not come back may have created it on that filter, so it is settled
	// against the bucket's newest row like one that answered (consumerCallAnswered).
	var settleLost error
	if err == nil || !consumerCallAnswered(err) {
		settleLost = m.settleFilter(restartCtx, sessionID, revision)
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
		var pull *bus.SessionPull
		if pull, err = m.delivery.consumers.Pull(callCtx, sessionID, start.Name, m.pullBound); err == nil {
			m.recordLastFloor(callCtx, sessionID, start)
			// Once the pull has started, an earlier registration is already reflected, as after
			// the keep above, so its wake is dropped.
			run.dropWake()
			return start, pull, relayRetry
		}
	}
	return m.restartFailed(ctx, run, err)
}

// termContext is ctx bounded by the receive term this task serves (setOwned), for a restart of a
// session's consumer and the floor write that follows it (restart, recordLastFloor), for the
// delete of one by the sweep's pass, the session reaper or
// the retry by name (sessionDelivery.tryDelete), for the sweep's delete of a session's retired
// consumers (sessionConsumerSweep.cleanRetired), for each write of the kept-lane sweep's takeover
// passes (takeoverTerm, keptSweepConfig), and for the relay's judgement of a role message it
// pulled, whose claim read and copy run under it and whose ack or give-back acts on the consumer
// (takeOverFrame).
//
// This is the rule of every act this task starts on a session's consumer under a term - a relay's
// restart, pull, frame publish and judgement of a role message, and the sweep's, the reaper's or
// the retry's delete - which the other docs cite: it ends when ctx does, when the term's fence
// does, or at the lease's loss deadline (lease.UntilLoss), whichever comes first: the deadline as
// it stood at the check for a call this bounds, and as each read of pullBound finds it for a pull
// or a publish. The fence (relayFence) ends when setOwned clears the term, as a term's end clears it
// (durableReceiver.end) and as the standby decision of a pod that received without a lease does
// (durableReceiver.joinTerm), and when the context of the term it serves ends. A term that
// replaces another keeps the fence, so an act begun under the term a lease takes over goes on
// (durableReceiver.adopt); one that passed its check under the unbounded term of a pod without a
// lease, before the join, has no loss deadline and ends at the clear, at the end of the context of
// the term the adopt gives (a moment after that lease's loss), or at its own call timeout. The
// clear ends the fence itself, not through the relay loop, which cancels the runs (stopAll) only
// once it hears of the change: so an act that passed this check before the clear sends nothing
// after it, though the term's context lives on, as a pod without a lease's does. The same fence
// ends each pull's waits and a frame publish's wait for its connection (relayNATS). So no act
// checked under a lease's term acts past that lease's loss deadline, as each step of a dispatch
// intake's take-over ends at its hold's loss deadline (heldDurable.retryHeld). Where the lease's
// own loop releases the record (a receive connection that is down, lease.releaseReceiveLost), it
// clears its hold before it writes the release, so each pull, publish and role message's ack that
// reads the term after that sends nothing. One whose read came just before, and a restart or a
// delete that passed its check, goes on until the deadline it read at its check or until the
// term's context ends, whichever is first; the receive loop ends that context once the release's
// write returns, which takes up to listenerStateRequestWait (2 s) when its reply is slow, so the
// successor's relayFormerSettle wait (below) covers its restarts only when that reply is prompt. A
// graceful stop clears the term before it releases the record (durableReceiver.end, handBack); the
// standby decision releases no record, and clears the term relayFormerSettle before the durable's
// subscription goes, whose end is what lets a holder that waits that binding out start, with a
// hand-over bound that ends before then (durableReceiver.joinTerm). The deadline at the check is 3
// to 4 s ahead on a holder whose renewals land, so it can also come before the restart's call
// budget (relayRestartCallBudget). Each try of the dead letter of a message the session answered
// undeliverable starts under the term too (storeUndeliverableLetter), so a pod past its term stores
// none and leaves the message for the next pod. The session's progress and nak (onReply), the
// progress that keeps an undeliverable message's ack wait while its dead letter is tried again
// (storeUndeliverableLetter), and a hand-over's naks (release, bus.SessionPull.Release) follow
// handOverLeft's bound instead, which the term's end does not end: until another pod may act on the
// consumer. The session's done, which a stopped relay's settle waits for (settleStoppedFrames), is
// acked whatever either bound says (onReply), and so is a message the session answered
// undeliverable once its dead letter is stored or owed none (markUndeliverable). A too-large
// message's ack (passTooLarge) and the edge's ack or give-back of a withheld event
// (acknowledgeWithheld, giveBackWithheld), which answer a message the pull handed out under the
// term, follow no term.
//
// It answers false, and no context, when no term is current: this task serves none, the term's
// context or its fence has ended, or the loss deadline has passed. The lease ends a term
// (stepDown, a release, a lapse) a moment before the receive loop hears it and stops
// this task's relays (durableReceiver.end), and a session event in that moment starts a relay all
// the same (apply), which this check stops at its restart. The caller calls the returned stop once
// the restart, the delete or the judgement is over.
//
// What this leaves is a call the restart or the delete had already sent when its context ended:
// the server can still apply it, since the end of a context stops only what is not sent yet. The
// pod that takes the lease next is what bounds it, by when it may act on the same consumer. A pod
// that takes a record this pod released (a graceful stop, a give-up, a receive connection lost)
// finds this boot released in the record's former_boots, and waits relayFormerSettle (1 s) from
// its own term's start before any of its relays restarts a session's consumer
// (lease.FormerSettleWait, relay). A pod that takes the record over by force waits for nothing,
// but it takes the record no earlier than a full ttl after this pod's last landed renewal, which
// is leaseMargin (1 s) after the loss deadline that cut the call (lease.poll), while the two pods'
// clock rates differ by less than 20 %. So a call still in flight lands within about a second of
// the cut, or races the next holder's own calls for that consumer: nothing at the server holds it
// back, since a consumer call carries no term.
func (m *sessionRelays) termContext(ctx context.Context) (context.Context, context.CancelFunc, bool) {
	term, fence, left := m.fencedTerm()
	if left <= 0 {
		return nil, nil, false
	}
	var bounded context.Context
	var cancel context.CancelFunc
	if term.untilLoss == nil {
		bounded, cancel = context.WithCancel(ctx)
	} else {
		bounded, cancel = context.WithTimeout(ctx, left)
	}
	unwatch := context.AfterFunc(fence, cancel)
	return bounded, func() {
		unwatch()
		cancel()
	}, true
}

// currentTerm is the receive term this task serves (setOwned) and how long that term may still act
// on a session's consumer: what is left before the lease's loss deadline (lease.UntilLoss), the
// longest duration there is for a term no lease bounds, and zero, with no term, when none is
// current, because this task serves none or the term's context or its fence has ended.
func (m *sessionRelays) currentTerm() (*relayTerm, time.Duration) {
	term, _, left := m.fencedTerm()
	return term, left
}

// fencedTerm is currentTerm with the context an act under the term follows (termContext): the
// term's fence, or, for a term that setOwned did not set, the term's own context.
func (m *sessionRelays) fencedTerm() (*relayTerm, context.Context, time.Duration) {
	m.eventsMu.Lock()
	term := m.term
	var follows context.Context
	if term != nil {
		follows = term.ctx
		if f := m.fence; f != nil && f.term == term {
			follows = f.ctx
		}
	}
	m.eventsMu.Unlock()
	if term == nil || term.ctx.Err() != nil || follows.Err() != nil {
		return nil, nil, 0
	}
	if term.untilLoss == nil {
		return term, follows, math.MaxInt64
	}
	return term, follows, term.untilLoss()
}

// pullBound is how long a pull of this task's relays may still take messages (bus.PullBound): how
// long its term may still act on a session's consumer (currentTerm). So no pull request is sent
// once the term is cleared, its context or its fence has ended, or the lease's loss deadline has
// passed, and a message that arrives after that is neither forwarded nor answered (relayNATS).
func (m *sessionRelays) pullBound() time.Duration {
	_, left := m.currentTerm()
	return left
}

// handOverLeft is how long this task's relays may still nak or extend a frame on a session's
// consumer once a run lost it: pass on the session's progress and nak (onReply), and nak what a
// hand-over gives back (handOver). The term's end ends every other act at once (termContext), and
// a graceful stop's end comes before its relays settle, its term's context already ended by the
// shutdown, so these are held instead to how long it is before another pod may act on the
// consumer: the hand-over bound of the term the relays serve, or of the one setOwned cleared last
// (relayTerm.handOverLeft, lease.UntilHandedOver). That is the lease's loss deadline, and after
// this pod's own release the settle wait the pod that takes the released record keeps before it
// restarts a session's consumer; after the standby decision of a pod that received without a
// lease, that wait from the decision, which ends before the pod's subscription goes and so before
// a holder that waits that binding out restarts a consumer (durableReceiver.joinTerm); and the
// pod's own context alone for any other term no lease bounds. A nak past it can reach a consumer
// the pod that holds the lease next has created again under the same name in the fixed naming
// mode, which counts its deliveries from 1 again: a nak of the deleted consumer's delivery then
// names that pod's own delivery of the message (nats-server v2.15.1 server/consumer.go:3254-3261,
// processNak) and has it sent to the session again, behind later messages. So no nak or progress
// goes out past it: the frames are left to the pod that relays the session next, whose restart at
// the ack floor sends each once more. The session's done is acked past it all the same (onReply):
// the server acks by stream sequence and ignores an ack above the delivery pointer, so such an ack
// can only drop a redelivery of a message the session took.
func (m *sessionRelays) handOverLeft() time.Duration {
	m.eventsMu.Lock()
	term := m.term
	if term == nil {
		term = m.cleared
	}
	m.eventsMu.Unlock()
	return term.handOverLeft()
}

// giveBackLeft is handOverLeft as each message a hand-over gives back reads it before its nak
// (bus.ReturnMessages, bus.SessionPull.Release), after a test's hold there (beforeGiveBack): the
// bound is read at each nak, never once for the whole hand-back.
func (m *sessionRelays) giveBackLeft() time.Duration {
	if m.beforeGiveBack != nil {
		m.beforeGiveBack()
	}
	return m.handOverLeft()
}

// confirmGiveBack waits for the server's answer to a flush of the session-consumer connection,
// which every nak of a hand-back went out on, so the server has read each of them
// (bus.SessionConsumers.Flush), within the hand-over bound (handOverLeft) and the relays' reply
// read wait (replyReadWait), since a flush needs a deadline. A nak only buffers in nats.go, so one
// sent just inside the bound can reach the server after it, and only this answer says none did.
// A flush the bound ran out under answers bus.ErrSessionPullBound: the hand-back was not
// confirmed while no other pod could act on the consumer.
func (m *sessionRelays) confirmGiveBack() error {
	left := m.handOverLeft()
	if left <= 0 {
		return fmt.Errorf("%w: its hand-over bound ran out before the server confirmed its naks", bus.ErrSessionPullBound)
	}
	ctx, cancel := context.WithTimeout(m.handOverCtx, min(left, m.replyReadWait))
	defer cancel()
	err := m.delivery.consumers.Flush(ctx)
	if err != nil && m.handOverLeft() <= 0 {
		return fmt.Errorf("%w: its hand-over bound ran out before the server confirmed its naks: %w", bus.ErrSessionPullBound, err)
	}
	return err
}

// recordLastFloor writes, in the fresh mode, the floor of the consumer a restart kept as the
// session's last floor in its selection record (bus.SessionConsumers.RecordLastFloor), at each
// run of the relay: a current the server later removes is then created again after that floor,
// rather than at the start it was created at, by a registration that brings no resume point (one
// that brings one comes back after its resume point). A consumer the restart created has
// delivered nothing, and its record's start is its floor already. A write that fails is logged
// and changes nothing else: the record's start still stands.
//
// The write is part of the restart, so it is held to this task's receive term as the restart's
// calls are (termContext): one reached once the term is over, or once another pod may hold the
// lease, writes nothing and logs nothing, since a stale pod's floor would steer the create the
// next owner's registration makes. A write already sent when the term ends can still land, as
// termContext's doc says of every call it bounds.
func (m *sessionRelays) recordLastFloor(ctx context.Context, sessionID string, start bus.SessionConsumerStart) {
	if start.Created || start.StartSeq == 0 {
		return
	}
	termCtx, stop, current := m.termContext(ctx)
	if !current {
		return
	}
	defer stop()
	err := m.delivery.consumers.RecordLastFloor(termCtx, sessionID, start.Name, start.StartSeq-1, start.StreamID)
	if err != nil && (termCtx.Err() == nil || ctx.Err() != nil) {
		m.logger.Warn("session relay could not record the consumer's last floor; its record's start stands",
			slog.String("session_id", sessionID), slog.String("consumer", start.Name), slog.String("error", err.Error()))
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
	end := fenceFilterWrite(ctx, m.logger, m.registry, sessionID, filterAfterRestart, func() (uint64, filterWriteOutcome) {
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
	case errors.Is(err, bus.ErrSessionPullBound):
		m.logger.Info("session relay started no pull of the session's consumer: this pod's receive term is over, or another pod may hold the machine's lease; it tries again after its retry wait while the session is still this listener's",
			slog.String("session_id", sessionID))
		return bus.SessionConsumerStart{}, nil, relayRetry
	case errors.Is(err, bus.ErrSessionConsumerNotFound) || errors.Is(err, bus.ErrNoSessionConsumerName):
		m.logger.Info("session relay paused: the session has no consumer; its next registration creates one", slog.String("session_id", sessionID))
		return bus.SessionConsumerStart{}, nil, relayEnded
	case errors.Is(err, bus.ErrRequestLostWithConnection):
		return bus.SessionConsumerStart{}, nil, m.connectionLost(run, "restart the session's consumer", err, false)
	case consumerGrantRefused(err):
		m.delivery.refused(sessionID, err)
		return bus.SessionConsumerStart{}, nil, relayEnded
	default:
		m.logger.Warn("session relay could not restart the session's consumer; retrying", slog.String("session_id", sessionID), slog.String("error", err.Error()))
		return bus.SessionConsumerStart{}, nil, relayRetry
	}
}

// relayNATS restarts a NATS session's consumer at its ack floor and publishes each message it pulls
// as a frame on the session's relay subject, in stream order, with up to the consumer's
// MaxAckPending in flight. It pauses, sending nothing more, once the oldest frame the session has
// not answered, after a read of the replies its connection holds (readReplies), has waited the
// receipt wait (receiptWait), and records that frame's mark as the one
// the run paused on (relayRun.pausedOn): the frames in flight are left to their ack wait, and the
// relay starts again at the ack floor after its pause backoff, or at a registration of the session
// heard after that frame went out, whichever comes first (sessionRelays.relay, relayRun.waitPause),
// so the messages it was sending reach a session that was only slow without waiting for a
// registration.
//
// A pull lost with its connection (bus.ErrSessionPullReconnected) ends at that connection event,
// without waiting for a pull stall, and returns relayReconnected, after which the relay waits for
// that connection holding nothing (pullEnded).
//
// A frame NATS refuses as past the server's max payload (bus.ErrTooLarge) is refused again at
// every send: the frame adds its headers to a stored message that fits the limit alone. The
// relay acknowledges that message, logs one WARN and goes on to the next message, which carries
// the Envoy-Gap header, and the Envoy-Gap-Reason header, the refused frame carried, if any
// (passTooLarge). A restart at the ack floor would only meet the same refusal and hold back every
// later message of the session. A publish the pull's bound or the term's fence refused sends
// nothing more until this task serves a term again (pastTerm, below); one the run's end cut ends
// the run, which hands its frames over (handOver); any other failed publish restarts at the ack
// floor after the relay's retry wait (relayRetry).
//
// The pull is held to this task's receive term (pullBound). Its requests wait the pull's own 30 s
// at the server, but once the term is cleared, its context has ended or the lease's loss deadline
// has passed, it sends no request and hands out no message, and the run unsubscribes its inbox at
// once (bus.SessionPull.Detach): its waits end with the term's fence (termContext), and the pull
// wakes at the loss deadline. The server drops a waiting request whose inbox has no subscriber, at
// the next message it would deliver to it or the next time it reads its waiting requests, without
// handing it that message (nats-server v2.15.1 server/consumer.go:4519-4559, nextWaiting, and
// :5143-5157, processWaiting). Measured on the in-process server, a message stored right after the
// unsubscribe reached no one until the next holder's pull took it, and the consumer counted no
// waiting request 1.5 ms after the unsubscribe began. The next holder's restart at the ack floor
// ends this pod's waiting request only where it deletes the consumer, since a message awaits an
// ack (releaseAnyPendingRequests, :3231-3247, answers it 409 Consumer Deleted). Where nothing awaits
// one, the restart updates the consumer in place (updateConfig, :2607, keeps every waiting request)
// and the server goes on sharing messages between that request and the next holder's: measured,
// each got every other message. So the unsubscribe is what leaves the next holder the only puller.
//
// Three limits of that unsubscribe, and what holds each. First, on a clustered hub the unsubscribe
// crosses the routes before the server that holds the consumer sees it, and that delay was not
// measured. Second, a pod cut off from the server whose connection the server still holds cannot
// unsubscribe at all, so its waiting request stays until the server drops the connection or the
// request's 30 s expire. In both cases the drop on arrival below keeps a message the server hands
// this pod from being forwarded, so the session never gets it twice, and the message reaches the
// next holder after the session consumer's ack wait (60 s) or at that holder's next restart of the
// consumer at its ack floor, whichever comes first. Third, the drop of a request with no subscriber
// holds only on a server with neither leaf nodes nor gateways enabled: with either on, the server
// goes on handing messages to a request it took less than 2 s before whose inbox has no local
// subscriber left, since a leaf node or a gateway may carry that interest
// (defaultGatewayRecentSubExpiration, consumer.go:4522 and :5145-5149). A message it hands such a
// request reaches no reader and comes to the next holder in the same two ways. No hub envoy-infra
// renders enables either: the production render (infra/gcp/testdata/production-render.golden) sets
// no leafnodes or gateway block, so the chart's defaults, off, stand, and its Service opens neither
// port (clusteredhub_kube.go).
//
// A message the pull receives once the term is over, before that unsubscribe lands, is not
// forwarded to the session and is not answered, with no done, nak or progress. The server
// delivers it again once the session consumer's ack wait has passed, 60 s
// (bus.SessionConsumerAckWait, which bus.SessionConsumers.applySettings sets as the AckWait of
// every session consumer). The next holder's restart of the consumer at its ack floor delivers it
// sooner, since a message that awaits an ack makes that restart a delete and a create
// (bus.SessionConsumers.KeepListed keeps no consumer whose NumAckPending is not zero).
//
// The pull reads its bound as each message arrives and again as Next hands it out. A frame is a
// message handed out during the term; its publish reads the bound again once the session-consumer
// connection is usable (bus.SessionConsumers.Publish). A frame whose publish waited past the
// term's clear, its end or its loss deadline is not sent, and stays one of the run's unanswered
// frames for settlement and hand-over. A role message is judged within the term as well
// (takeOverFrame): one the term was over before, or under the read of its role's claim or its copy,
// is left at the consumer, neither sent nor answered. A message that arrives after the term is
// over is dropped where it arrives, and one that arrived before and is not handed out stays in the
// pull. The frames keep the settle a stopped relay gives them (endFrames, settleStoppedFrames): a
// run whose pull or frame publish is past its bound waits for the loop to cancel it once the term
// is cleared (stopAll), reading the bound again every relayTermPoll. Its cancellation settles its
// frames and returns what the pull got during the term and did not hand out
// (bus.SessionPull.Release), only while no other pod may act on the session's consumer yet
// (handOverLeft): a run whose lease passed its loss deadline settles and returns nothing, and the
// pod that holds the lease next sends those messages once more. A run whose term is current again,
// as after a renewal that landed late or a term gained again, starts again at the ack floor with a
// new pull (relayReconnected).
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
			m.logger.Info("edge relay holds the session's messages in its consumer until the session registers or claims a role through this listener",
				slog.String("session_id", sessionID))
			return relayEnded
		}
	}
	start, pull, outcome := m.restart(ctx, run)
	if pull == nil {
		return outcome
	}
	// A pull that itself ended (relayRun.lost) is given up once a restart has started this one:
	// this pull has published nothing yet, so every frame the run holds is the ended pull's, and
	// the restart at the ack floor delivers their messages again. A restart that failed, and the
	// retry wait after it, kept them, so a run that lost its session meanwhile handed them over
	// (sessionRelays.relay).
	if run.lost != nil {
		m.forget(run)
		run.lost.Stop()
		run.lost = nil
	}
	// A run whose context was cancelled lost its session: the session was deregistered or
	// reaped, it moved to another listener, the machine's receive term ended, the listener is
	// stopping, or a new epoch replaced the run. Such a run returns everything it holds
	// (handOver). One whose pull itself ended (endedByPull), lost with its connection or failed,
	// whose frame publish failed on its connection (bus.ErrReconnecting or
	// nats.ErrConnectionClosed), or whose pull or frame publish was ended by the term it was held
	// to (its bound or its end), keeps the pull and its frames, since the run can still lose its
	// session before its next restart starts a pull (relayRun.lost, sessionRelays.relay); one that
	// ended for any other reason of its own - a pause, the session having answered no frame within
	// the receipt wait, the stream's identity unread, a frame publish that failed for any other
	// reason, a message too large to relay that it could not acknowledge - leaves them where they
	// are.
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
				// The restart that starts the next pull then stops it (run.lost.Stop above). A
				// pull the term it was held to ended follows the same rule where it ends (below):
				// detached at once while its connection is connected, and otherwise kept
				// subscribed for the restart's or the hand-over's detach.
				if pull.Connected() {
					_ = pull.Detach(m.handOverCtx)
				}
				run.lost = pull
				return
			}
			m.forget(run)
			pull.Stop()
			return
		}
		m.handOver(run, pull, relayCancelledFor(ctx))
	}()
	if start.StreamID == "" {
		m.logger.Warn("session relay could not read the stream's identity; retrying", slog.String("session_id", sessionID), slog.String("error", bus.ErrNoStreamID.Error()))
		return relayRetry
	}
	// gapReason names the gap the next frame marks, "" for the stream's retention gap
	// (relayHeaderGapReason). owed is the mark the next frame carries for GitHub events withheld
	// with no frame sent after them, which the frame clears once it is published
	// (repositoryGapSent), "" for none: the events are acknowledged, so the stream's start says
	// nothing of them. It is the mark this run noted for an event it withheld, and before each
	// frame that owes none, the mark this listener's copy of the session's entry carries
	// (owedRepositoryGap): one an earlier run of the session wrote and sent no frame after, or one
	// another relay of the session wrote while this run is live, as two relays of one session run
	// while it moves, which rides the first frame after the copy shows it. carried is the last
	// mark a frame of this run carried, which the run does not take from the copy again: the copy
	// can trail the clear, and the session would be sent the same gap notice twice.
	streamID, gap, gapReason, owed, carried := start.StreamID, start.Gap, "", "", ""
	// The start read the consumer's ack floor, so the passed and refused messages the consumer
	// cannot hand back any more leave their sets here (relayPassedSet.prune, pruneRefusals).
	m.passed.prune(sessionID, start)
	m.pruneRefusals(run, start)
	// The pull's waits, and a frame's wait for its connection, end with the term's fence as well as
	// the run's context (termContext), so a term that is cleared or ends wakes the run at once; the
	// pull itself wakes at the loss deadline (bus.PullBound), and a frame's publish reads that bound
	// once its connection is usable.
	pullCtx, cancelPull := context.WithCancel(ctx)
	defer cancelPull()
	if _, fence, left := m.fencedTerm(); left > 0 {
		unwatch := context.AfterFunc(fence, cancelPull)
		defer unwatch()
	}
	// pastTerm is the run once its term is over, or another pod may hold the lease, as its pull or a
	// frame's publish found: nothing more is forwarded, and while the pull's connection is connected
	// its inbox is unsubscribed at once, so the server hands the pull nothing more. While that
	// connection is not connected it stays subscribed for the restart's or the hand-over's detach, as
	// the deferred function above leaves a kept pull. The detach waits for its drain within the
	// run's context, so the loop's cancel ends that wait too, and the hand-over's detach resumes it
	// (bus.SessionPull.Detach). The run waits for the loop to cancel it once the term is cleared
	// (stopAll), so its frames settle, the one whose publish the bound refused among them
	// (endFrames). It writes one line as it begins, since the wait itself writes nothing and a
	// registration's wake does not end it: without the line, a relay that went quiet past its term
	// reads like one that stalled.
	pastTerm := func() relayOutcome {
		m.logger.Info("session relay sends nothing more: its pull or a frame's publish found this pod's receive term over, or another pod may hold the machine's lease; it waits for the term's end or a new term",
			slog.String("session_id", sessionID))
		if pull.Connected() {
			_ = pull.Detach(ctx)
		}
		for m.pullBound() <= 0 {
			if waitUnlessDone(ctx, relayTermPoll) != nil {
				return relayEnded
			}
		}
		m.logger.Info("session relay starts again at the ack floor with a new pull: the term its pull was held to ended, and this task serves a term again",
			slog.String("session_id", sessionID))
		endedByPull = true
		return relayReconnected
	}
	for {
		next := pullCtx
		cancelNext := context.CancelFunc(func() {})
		if deadline, sent, waiting := m.receiptDeadline(run); waiting {
			c := m.clk()
			if !c.Now().Before(deadline) {
				// The session is judged silent only on the replies its connection holds: an
				// answer that reached the connection while the relay was not scheduled is read
				// first (readReplies), and the oldest frame it leaves unanswered decides.
				m.readReplies(ctx)
				if deadline, sent, waiting = m.receiptDeadline(run); waiting && !c.Now().Before(deadline) {
					// A process that was not scheduled after the oldest unanswered frame went out
					// may have written that frame, and every one behind it, only once it ran
					// again: they are given a full receipt wait from now rather than paused on.
					if m.restampAfterStall(run, c.Now()) {
						continue
					}
					run.pausedOn = sent
					return relayPaused
				}
				continue
			}
			next, cancelNext = c.WithDeadline(pullCtx, deadline)
		}
		msg, err := pull.Next(next)
		cancelNext()
		if err != nil {
			if ctx.Err() != nil {
				return relayEnded
			}
			if errors.Is(err, bus.ErrSessionPullBound) || pullCtx.Err() != nil {
				return pastTerm()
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
		verdict := m.edgeWithholds(sessionID, msg)
		switch verdict.action {
		case frameHold:
			// A frame of a session this replica admitted no registration of is left
			// unacknowledged, for the consumer to deliver it again once the session registers
			// here; never acknowledged away.
			continue
		case frameAnswerUnknown:
			mark, err := m.noteRepositoryGap(ctx, sessionID)
			if err != nil {
				m.giveBackWithheld(sessionID, msg, err)
				continue
			}
			if !gap {
				gapReason = relayGapRepositoryWithheld
			}
			gap, owed = true, mark
			m.acknowledgeWithheld(sessionID, streamID, msg, verdict.reason)
			continue
		case frameDrop:
			m.endGiveBacks(sessionID, verdict)
			m.acknowledgeWithheld(sessionID, streamID, msg, verdict.reason)
			continue
		}
		// A role message whose role another session holds, or none does, is copied to the role's
		// kept lane rather than sent, under this task's term (takeOverFrame, which bounds itself by
		// sessionRelays.termContext); a gap the restart named stays on the next frame this run sends.
		// A message it ended, copied and acknowledged, was not sent to the session, so a refusal of it
		// the relay holds ends with its line there (endRefusal); one it gave back for a retry, left to
		// the session's next relay past its term, or whose acknowledgement failed, comes back and keeps
		// its refusals.
		if taken, ended := m.takeOverFrame(ctx, sessionID, msg); taken {
			if ended {
				m.endRefusal(sessionID, streamID, msg.StreamSeq, msg.Delivered, msg.Data, relayRefusalEndKeptLane)
			}
			continue
		}
		if owed == "" {
			if mark := m.owedRepositoryGap(sessionID); mark != "" && mark != carried {
				owed = mark
				if !gap {
					gap, gapReason = true, relayGapRepositoryWithheld
				}
			}
		}
		m.endGiveBacks(sessionID, verdict)
		// The publish waits for its connection within pullCtx, and reads the pull's bound once that
		// connection is usable, so a frame whose term was cleared or ended, or whose loss deadline
		// passed, while it waited is not sent from this pod: it stays one of the run's unanswered
		// frames.
		if err := m.publishFrame(pullCtx, run, msg, streamID, gap, gapReason, owed); err != nil {
			// A frame too large to relay is passed even when the run is ending, so its message is
			// acknowledged and not left unsettled.
			if errors.Is(err, bus.ErrTooLarge) {
				if !m.passTooLarge(run, msg, streamID, err) {
					return relayRetry
				}
				// No frame went out, so the gap, if any, goes on the next one, with its reason
				// and the repository gap mark it owes.
				continue
			}
			if ctx.Err() != nil {
				return relayEnded
			}
			if errors.Is(err, bus.ErrSessionPullBound) || pullCtx.Err() != nil {
				return pastTerm()
			}
			if errors.Is(err, bus.ErrReconnecting) || errors.Is(err, nats.ErrConnectionClosed) {
				endedByPull = true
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
		gap, gapReason, owed = false, "", ""
	}
}

// handOver gives back to the server every message run holds, the frames it published and what
// pull holds that it had not read, once run lost its session for reason, as long as no other pod
// may act on the session's consumer yet (handOverLeft, read before each nak), has the server
// confirm the naks inside that bound (confirmGiveBack), and writes the run's one hand-over line,
// which names reason and says whether every message reached the server (relayHandOverLines) or
// the bound ran out first (relayHandOverPastBoundLine). pull is the run's current pull
// (relayNATS) or the one that itself ended (relayRun.lost). A run the term's end stopped settles
// its frames first and hands back what the settle leaves unanswered (endFrames,
// settleStoppedFrames); any other loss returns them at once.
func (m *sessionRelays) handOver(run *relayRun, pull *bus.SessionPull, reason relayCancelReason) {
	sessionID := run.sessionID
	// A run whose own lookup found its session gone to another listener reaches here with no stop
	// of the loop's before it (relay), so it is disowned here too, before it reads the replies its
	// connection holds (readReplies): no nak or progress of the session's passes from here.
	if reason == relayCancelNotOurs {
		m.disown(run)
	}
	if m.handOverBegins != nil {
		m.handOverBegins(sessionID, reason)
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
	// new name and those naks then name a consumer the server no longer has. A next owner of this
	// machine restarts the consumer only once it holds the lease, after this pod's loss deadline,
	// or after the settle wait it keeps when this pod released the lease, so the naks that bound
	// lets out reach the consumer before that restart, and a hand-over past it gives back nothing
	// (handOverLeft). Where the run gives something back, the detach's error is not read here:
	// Release calls Detach again, which answers the same result, and joins it into the error it
	// returns.
	// Every hand-over waits under the one context a stop ends (handOverCtx), whatever cancelled
	// its run, so a stop also ends one already under way. A hand-over that wait ended is written
	// as failed, naming what the server had not confirmed.
	detached := pull.Detach(m.handOverCtx)
	// A frame whose answer already reached the connection is acked rather than given back: the
	// replies the connection holds are read first (readReplies), so only the frames they leave
	// unanswered go on to the settle and the naks.
	m.readReplies(m.handOverCtx)
	// What ending the run's frames leaves is returned to the server: a term's end settles them
	// first and hands back what the settle left unanswered, any other loss forgets them at once
	// (endFrames, settleStoppedFrames). Every frame the run published was read from the pull's
	// queue before anything still in it, so the frames are naked first and the queue after, each
	// in the order it was sent or queued, and each only while the hand-over bound holds
	// (giveBackBound): past it no nak is sent, the frames are forgotten as they stand, and what the
	// pull holds stays unanswered. A hand-back that sent naks is confirmed by the server inside the
	// bound (confirmGiveBack).
	//
	// A session that is no longer this listener's to relay (relayCancelNotOurs) is given nothing
	// back at all: its frames are forgotten and what the pull holds stays unanswered, so the relay
	// that takes the session next sends each once more at its restart at the ack floor. That relay
	// may be another machine's, whose restart can have created the consumer again under the same
	// name before a nak of this run's would land, and the nak would then name its own delivery of
	// the message, as above. The run is disowned (relayRun.disowned), so the replies read above
	// passed on the session's done alone, not its nak or progress.
	dropped := m.endFrames(run)
	var returned int
	var err error
	if reason == relayCancelNotOurs {
		err = detached
	} else {
		returned, err = m.release(sessionID, dropped)
		fromPull, pullErr := pull.Release(m.handOverCtx, m.giveBackBound)
		returned += fromPull
		err = errors.Join(err, pullErr)
		if err == nil && returned > 0 {
			err = m.confirmGiveBack()
		}
	}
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
	fields := []slog.Attr{
		slog.String("session_id", sessionID),
		slog.String("relay_machine_id", m.machineID),
		slog.String("reason", reason.String()),
		slog.Int("returned", returned),
	}
	switch {
	case errors.Is(err, bus.ErrSessionPullBound):
		m.logger.Info(relayHandOverPastBoundLine, append(fields, slog.String("error", err.Error()))...)
	case err != nil:
		m.logger.Warn(failed, append(fields, slog.String("error", err.Error()))...)
	default:
		m.logger.Info(whole, fields...)
	}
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
	if err := m.sessions.SetRepositoryGap(writeCtx, sessionID, mark); err != nil {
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
	if err := m.sessions.ClearRepositoryGap(writeCtx, sessionID, mark); err != nil {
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

// edgeWithholds reports whether an edge listener withholds msg from sessionID, and why: a frame
// reaches the session only for a project of the token it was admitted on, as its own message, or
// as a GitHub event whose own repository a fresh answer of its token's projects names
// (edgeFrameVerdict). The projects are the token's this replica admitted the session's
// registration on (edgeAdmissions), never the session's stored record, so no record the bus can
// forge widens them; a session this replica admitted no registration of withholds every frame
// unacknowledged (withheldNotAdmitted). Every other listener withholds nothing. A withheld message
// is acknowledged (acknowledgeWithheld) or given back (giveBackWithheld) by the relay loop, which
// decides which. Both answer the message with no check of the receive term, which takeOverFrame
// holds every answer of a frame to, because an edge listener holds no lease and runs one pod: an
// edge standby would need that withhold fenced by the lease, with the change to the edge's grant
// that its owner approves.
func (m *sessionRelays) edgeWithholds(sessionID string, msg bus.SessionMessage) frameVerdict {
	if m.repositories == nil {
		return framePasses()
	}
	projects, admitted := m.delivery.admissions.of(sessionID)
	if !admitted {
		return frameHolds()
	}
	return edgeFrameVerdict(m.repositories, sessionID, projects, msg.Subject, msg.Data)
}

// acknowledgeWithheld acknowledges msg, a frame the edge withholds from sessionID for
// reason, undelivered, counts it and logs it: the consumer holds it no longer, and nothing else is
// ever sent for it, so a refusal of it the relay holds ends there, with its line naming
// edge_withheld (endRefusal; streamID is the stream msg was pulled from). One whose
// acknowledgement failed keeps that refusal, since the consumer delivers it again.
func (m *sessionRelays) acknowledgeWithheld(sessionID, streamID string, msg bus.SessionMessage, reason string) {
	m.repositories.withheld.Inc([2]string{"reason", reason})
	if err := msg.Ack(); err != nil {
		m.logger.Warn("edge listener could not acknowledge a frame it withholds; the consumer delivers it again",
			slog.String("session_id", sessionID), slog.String("subject", msg.Subject), slog.String("error", err.Error()))
		return
	}
	m.endRefusal(sessionID, streamID, msg.StreamSeq, msg.Delivered, msg.Data, relayRefusalEndEdgeWithheld)
	m.logger.Info("edge listener withheld a frame from a session",
		slog.String("session_id", sessionID), slog.String("subject", msg.Subject), slog.String("reason", reason))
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
// the publish always holds a higher one. The run awaits the frame from before its publish, and the
// publish sends it only while the pull's bound holds (pullBound, bus.SessionConsumers.Publish): a
// frame the bound refuses stays awaited, unsent, until the run's end hands it back, settled first
// where the run lost its session to the term's clear (endFrames), or the run's next restart forgets
// it and delivers its message again (relayNATS).
//
// A frame NATS refuses as past the server's max payload (bus.ErrTooLarge) never went out, so no
// reply can name it: it is dropped from the frames the relay awaits and marked answered, so the
// receipt wait passes over it (receiptDeadline), and the error is returned for the caller to
// acknowledge the message (passTooLarge).
func (m *sessionRelays) publishFrame(ctx context.Context, run *relayRun, msg bus.SessionMessage, streamID string, gap bool, gapReason, owed string) error {
	reply := bus.SessionReplySubject(m.inbox, run.sessionID)
	token := reply[strings.LastIndexByte(reply, '.')+1:]
	frame := &relayFrame{run: run, acker: msg.SessionAcker, sentAt: m.clk().Now(), sentWall: m.stalls.now(), subject: msg.Subject, streamSeq: msg.StreamSeq, data: msg.Data, storedAt: msg.StoredAt, sentMark: m.delivery.mark(), delivered: msg.Delivered, gapMark: owed, streamID: streamID}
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
	header := nats.Header{}
	header.Set(relayHeaderSubject, msg.Subject)
	header.Set(relayHeaderStreamSeq, strconv.FormatUint(msg.StreamSeq, 10))
	header.Set(relayHeaderStreamID, streamID)
	header.Set(relayHeaderDelivered, strconv.FormatUint(msg.Delivered, 10))
	header.Set(relayHeaderStoredAt, msg.StoredAt.UTC().Format(time.RFC3339Nano))
	if gap {
		header.Set(relayHeaderGap, "true")
		if gapReason != "" {
			header.Set(relayHeaderGapReason, gapReason)
		}
	}
	publish := m.delivery.consumers.Publish
	if m.publish != nil {
		publish = m.publish
	}
	err := publish(ctx, &nats.Msg{
		Subject: bus.DeliverSubject(run.sessionID),
		Reply:   reply,
		Header:  header,
		Data:    msg.Data,
	}, m.frameBound)
	if errors.Is(err, bus.ErrTooLarge) {
		m.framesMu.Lock()
		frame.answered = true
		delete(m.frames, token)
		delete(run.outstanding, token)
		m.framesMu.Unlock()
	}
	return err
}

// passTooLarge acknowledges msg, whose frame NATS refused as past the server's max payload
// (refusal, bus.ErrTooLarge), so the relay goes on to the session's next message. It writes one
// WARN for the message and the session in this listener process (sessionRelays.passed). The
// session does not receive the message, and nothing tells it: no delivery_failed notice is
// published. The WARN names the event by the stored message's event_id field alone, and by an
// empty event_id when that field does not decode. A refusal of the message the relay holds ends
// with the acknowledgement, its line naming too_large (endRefusal); streamID is the stream msg was
// pulled from.
//
// It reports false when the acknowledgement could not be sent, which it logs: the caller then
// restarts at the ack floor, which hands the message back, and the next pass writes the WARN.
func (m *sessionRelays) passTooLarge(run *relayRun, msg bus.SessionMessage, streamID string, refusal error) bool {
	if err := msg.Ack(); err != nil {
		m.logger.Warn("session relay could not acknowledge a message too large to relay; restarting at the ack floor",
			slog.String("session_id", run.sessionID),
			slog.Uint64("stream_seq", msg.StreamSeq),
			slog.String("error", err.Error()))
		return false
	}
	m.endRefusal(run.sessionID, streamID, msg.StreamSeq, msg.Delivered, msg.Data, relayRefusalEndTooLarge)
	if !m.passed.first(run.sessionID, streamID, msg.StreamSeq) {
		return true
	}
	var stored struct {
		EventID string `json:"event_id"`
	}
	if json.Unmarshal(msg.Data, &stored) != nil {
		stored.EventID = ""
	}
	m.logger.Warn("session relay acknowledged a message too large to relay; the session does not receive it",
		slog.String("session_id", run.sessionID),
		slog.String("event_id", stored.EventID),
		slog.String("subject", msg.Subject),
		slog.Uint64("stream_seq", msg.StreamSeq),
		slog.Int("size", len(msg.Data)),
		slog.String("error", refusal.Error()))
	return true
}

// readReplies returns once every reply the server had delivered to the session-consumer
// connection when it was called has been handled (onReply), so a frame whose answer had reached
// the connection unread is answered, and acked on a done, or once replyReadWait has passed, or ctx
// has ended (bus.SessionConsumers.ReadDelivered, which answers at that bound however long nats.go
// holds its connection lock). A relay judges its frames on its own clock: a process that was not
// scheduled for longer than the receipt wait finds that wait, and its lease's validity, run out at
// once, with the session's answers waiting unread on its connection, and whichever of its relay
// and its reply handler ran first would decide whether the session is sent an answered message
// again. A read cut short leaves what it did not reach unread, and the relay goes on with the
// frames as they stand. The bound is on the wall clock, not the relay's: it bounds a round trip to
// the server and the reply handler's work, and no wait the relay's clock times.
func (m *sessionRelays) readReplies(ctx context.Context) {
	readCtx, cancel := context.WithTimeout(ctx, m.replyReadWait)
	defer cancel()
	_ = m.delivery.consumers.ReadDelivered(readCtx)
}

// relayStallTick is how often the stall watch ticks; relayStallGap is how far apart two of its
// ticks may come before it takes the process for not scheduled in between (relayStallWatch).
const (
	relayStallTick = 100 * time.Millisecond
	relayStallGap  = time.Second
)

// relayStallWatch tells whether the listener process went unscheduled - stopped, or starved by a
// loaded box - for longer than relayStallGap after a given moment. It ticks on the wall clock, and
// a gap between two ticks past relayStallGap is such a stretch; so is the stretch since its last
// tick, when that is past relayStallGap, which a relay that runs again before the watch does
// reads. A frame published before such a stretch may have been written to the connection only
// after it, since a publish only buffers, so its receipt wait counted time the session could not
// have answered in (sessionRelays.restampAfterStall). Its moments are offsets from its first
// reading, so they carry the monotonic clock.
type relayStallWatch struct {
	once     sync.Once
	base     time.Time
	lastTick atomic.Int64
	gapEnd   atomic.Int64
}

// now is the watch's present, as an offset from its first reading.
func (w *relayStallWatch) now() time.Duration {
	w.once.Do(func() { w.base = time.Now() })
	return time.Since(w.base)
}

// start ticks the watch until ctx ends.
func (w *relayStallWatch) start(ctx context.Context) {
	w.lastTick.Store(int64(w.now()))
	go func() {
		ticker := time.NewTicker(relayStallTick)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			now := w.now()
			if now-time.Duration(w.lastTick.Load()) > relayStallGap {
				w.gapEnd.Store(int64(now))
			}
			w.lastTick.Store(int64(now))
		}
	}()
}

// stalledSince reports whether the process went unscheduled for longer than relayStallGap after
// at, one of the watch's moments: a gap the watch has seen end since, which began after at since
// the process ran at at, or the stretch since its last tick.
func (w *relayStallWatch) stalledSince(at time.Duration) bool {
	return time.Duration(w.gapEnd.Load()) > at || w.now()-time.Duration(w.lastTick.Load()) > relayStallGap
}

// restampAfterStall gives every frame run has unanswered a receipt wait from now, on the relay's
// clock, when the process went unscheduled after the oldest of them was published
// (relayStallWatch), and reports whether it did: such a frame may have reached the session only
// once the process ran again, so the time the receipt wait counted says nothing of the session.
// The frames keep their order (release sorts by sentAt and then sentSeq).
func (m *sessionRelays) restampAfterStall(run *relayRun, now time.Time) bool {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	if len(run.unanswered) == 0 || !m.stalls.stalledSince(run.unanswered[0].sentWall) {
		return false
	}
	wall := m.stalls.now()
	for _, frame := range run.unanswered {
		frame.sentAt, frame.sentWall = now, wall
	}
	return true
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

// forget drops every frame of run still awaiting an answer and returns them: a reply to one is
// ignored from here on. It answers nothing to the server, so each dropped frame's message is
// delivered again only once its ack wait has passed, or at the next restart at the ack floor.
// That is right for a pull that ended for a reason of the run's own (relayNATS), for the frames
// of a pull that itself ended, lost with its connection or failed, once a restart has started
// the next pull, or once the run
// returns still holding the session (relayRun.lost, sessionRelays.relay), and wrong for a run
// that lost its session, which hands its frames over instead (handOver): it returns them to the
// server, a term's end settling them first (release, settleStoppedFrames).
//
// A frame leaves the run here or at the done or nak that ends it (onReply), under framesMu and
// once, so a frame this returns has not been acked and will not be.
//
// The frames come back in no order, since they are the run's outstanding map: a caller that
// sends them anywhere puts them in order itself (release).
func (m *sessionRelays) forget(run *relayRun) []*relayFrame {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	dropped := make([]*relayFrame, 0, len(run.outstanding))
	for token, frame := range run.outstanding {
		delete(m.frames, token)
		dropped = append(dropped, frame)
	}
	run.outstanding = nil
	run.unanswered = nil
	return dropped
}

// outstanding is how many frames of run the session has not answered done or nak.
func (m *sessionRelays) outstanding(run *relayRun) int {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	return len(run.outstanding)
}

// release returns the message of every frame in dropped to the server, so the session's next
// owner is delivered them at once rather than after their ack wait (bus.SessionConsumerAckWait).
// dropped is what ending the run's frames left (endFrames): everything the run had out, or, on a
// term's end, what the settle left unanswered (settleStoppedFrames, whose doc has that rule). A
// session whose record is gone has no owner at all, since no listener relays a session with no
// record: the naks of such a hand-over reach the consumer a lapsed record leaves standing, which
// holds those messages for the session's next registration, and are publishes the server drops
// where a stop or a reap took the consumer with the record; the run's line says both
// (relayCancelSessionGone, relayHandOverLines). A nak is safe to repeat as far as the server
// goes, since the session consumer sets MaxDeliver = -1 (internal/bus/session_consumers.go,
// applySettings): a message returned here spends no server redelivery budget. Each delivery
// still raises the message's delivery count, which the nak ladder climbs by (relayNakDelayFor),
// so a message handed over to a next owner whose pull waits on the same consumer is naked a rung
// higher the next time the session refuses it. A next owner that starts through restart
// recreates the consumer, so where every hand-over nak reaches the consumer before the restarted
// next owner's pull request does, the count and the ladder start again at 1; handOver says when a
// later nak brings the message back as delivery 2. Each nak is sent only while the hand-over bound
// holds, read just before it (giveBackBound, handOverLeft): past it the frames left are not naked
// and the error says so (bus.ErrSessionPullBound). It returns how many messages it returned, and
// the naks that failed or the bound refused as one error, so that the run's one hand-over line can
// say whether the hand-over was whole rather than claiming it was.
func (m *sessionRelays) release(sessionID string, dropped []*relayFrame) (int, error) {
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
	return bus.ReturnMessages("the relay of session "+sessionID, held, m.giveBackBound)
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
// its ack wait, done acks it, nak has the server deliver it again after the delay the message's
// delivery count earns (relayNakDelayFor), and undeliverable has the relay tell the message's
// sender and ack it, off this callback (markUndeliverable); done, nak and undeliverable end the
// frame, so the done a client sends after its undeliverable finds no frame. Any of them is the
// session answering, which puts the run's pause backoff back to its first wait. A reply to a token
// no frame awaits, or with any other body, is ignored.
//
// A nak notes the frame's stored message as refused, before the nak goes to the server, and a done
// of a later frame of that message writes its refused-frame line (sessionRelays.refusals), with end
// done; an undeliverable's mark writes it, with end undeliverable, at its final result
// (markUndeliverable). The two replies that are no word move nothing of the frame and do not mark
// it answered, since the client sends each before the answer that ends the frame: a refusal's
// class (parseRelayRefusedClass) notes the frame's stored message as refused and adds the class to
// it, and a refusal summary (parseRelayRefusalSummary) is logged once per frame. Both lines a reply
// causes are written off this callback (sessionRelays.lines).
//
// Each refusal heard, a nak or a class, is written to the refusal ledger too, off this callback
// (recordRefusal), so the pod the session moves to ends the message with this pod's history. A done
// that ends a message this relay ended first (claimMessageEndLocked) emits its refused_message_end
// event through that ledger (endMessage): one with an entry here, and one with none whose message
// may have been refused here or under another pod, its frame on a redelivery (delivered at least
// 2) or having heard a refusal (relayFrame.heardRefusal). A done of a message on its first delivery
// that heard no refusal reads nothing, which is every message a session takes at once.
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
//
// A progress or a nak is passed on only while no other pod may act on the session's consumer
// (handOverLeft), and only while the session is still this listener's: a frame of a run whose
// session moved to another listener (relayRun.disowned) passes on neither, since that listener's
// relay may already have restarted the consumer. Past either the reply sends the server nothing and
// the frame stays awaited, so the run's settle leaves it in doubt and its hand-over gives it back no
// more, and the pod that relays the session next sends it once more. A nak past the bound could
// reach a consumer that pod created again under the same name and redeliver the message behind
// later ones (processNak, see handOverLeft), and a progress would hold back that pod's own
// redelivery of it. A done is acked whatever the bound and whoever holds the session: the session
// holds that message, and the server acks by stream sequence only and ignores an ack above the
// consumer's delivery pointer (nats-server v2.15.1 server/consumer.go:3759-3803,
// processAckMsgLocked), so on a consumer created again the ack can only drop a redelivery of a
// message the session already took; it cannot lose, repeat or reorder one. A received sends the
// server nothing, so it too marks the frame answered whatever the bound. An undeliverable ends the
// frame whatever the bound and whoever holds the session, so the done the client sends after it
// acks nothing: its mark acks the message only once the dead letter is stored, each try of which
// starts under the term and while the run lasts (markUndeliverable, storeUndeliverableLetter), so
// past the term, or once the run is cancelled, as every disowned run is (stopRun, handOver), the
// message stays for the next pod; the progress that keeps its ack wait between tries follows the
// bound and the run's ownership as the session's own progress does. The measurement and the refusal
// ledger hear every reply, inside the bound or past it.
func (m *sessionRelays) onReply(msg *nats.Msg) {
	if m.beforeReply != nil {
		m.beforeReply()
	}
	rest, ok := strings.CutPrefix(msg.Subject, m.replyPrefix)
	if !ok {
		return
	}
	// A session id holds no dot (bus.SessionConsumerName), so the session is the first token and
	// the token the rest; a rest with a dot of its own is a token no frame holds.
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
	case relayReplyReceived, relayReplyProgress, relayReplyDone, relayReplyNak, relayReplyUndeliverable:
	default:
		if summary, isSummary = parseRelayRefusalSummary(msg.Data); !isSummary {
			if class, isClass = parseRelayRefusedClass(msg.Data); !isClass {
				return
			}
		}
	}
	inBound := m.handOverLeft() > 0
	m.framesMu.Lock()
	frame := m.frames[token]
	if frame == nil {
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
		now, wall := m.clk().Now(), time.Now()
		evicted := m.evictedLineLocked(m.noteRefusalClassLocked(frame, class, now, wall))
		frame.heard.add(1<<class, wall, wall)
		writer := m.queueRefusalLocked(sessionID, frame, 1<<class, wall)
		m.framesMu.Unlock()
		evicted.write(m, sessionID, now)
		if writer {
			go m.recordRefusal(relayRefusalKey(sessionID, frame))
		}
		return
	}
	if isSummary {
		first := !frame.summaryHeard
		frame.summaryHeard = true
		frame.heard.addSummary(summary, time.Now())
		if first {
			// Counted while framesMu is held, where the line is decided (sessionRelays.lines).
			m.lines.Add()
		}
		m.framesMu.Unlock()
		if first {
			go func() {
				defer m.lines.Done()
				m.reportDelivery(refusalHeardEvent(sessionID, summary))
			}()
		}
		return
	}
	acts := reply == relayReplyReceived || reply == relayReplyDone || reply == relayReplyUndeliverable || (inBound && !frame.run.disowned)
	frame.answered = true
	// takenLine is set when a done takes a message the session refused, whose line is then
	// written, and takenEmit when that end is the message's first here, which emits its event;
	// unheldEnd is set when a done of a message with no entry here is that first end, and reads the
	// refusal ledger. An undeliverable leaves the message's entry to its mark's final result
	// (markUndeliverable), which a run that ends before the dead letter is stored does not reach.
	// A nak past the hand-over bound is a refusal all the same, noted and written to the ledger,
	// though the server is told nothing.
	var (
		takenLine    bool
		takenEmit    bool
		unheldEnd    bool
		takenKey     relayRefusal
		takenRefused relayRefused
		takenAt      time.Time
		evicted      relayEvictedLine
		notedAt      time.Time
		notedWall    time.Time
		nakWriter    bool
		unheldHeard  relayHeardRefusals
		markRefused  bool
	)
	switch reply {
	case relayReplyNak:
		notedAt, notedWall = m.clk().Now(), time.Now()
		evicted = m.evictedLineLocked(m.noteRefusalLocked(frame, notedAt, notedWall))
		nakWriter = m.queueRefusalLocked(sessionID, frame, 0, notedWall)
	case relayReplyDone:
		if takenKey, takenRefused, takenLine = m.takeRefusalLocked(frame); takenLine {
			takenAt = m.clk().Now()
			takenEmit = m.claimMessageEndLocked(sessionID, takenKey)
			// Counted while framesMu is held, where the line is decided (sessionRelays.lines).
			m.lines.Add()
		} else if frame.delivered >= 2 || frame.heard.any() {
			if unheldEnd = m.claimMessageEndLocked(sessionID, takenKey); unheldEnd {
				unheldHeard = frame.heard
				m.lines.Add()
			}
		}
	case relayReplyUndeliverable:
		// Whether the session refused the message, which the dead letter says, or gave it up
		// unrefused because it came after a later message (relayUndeliverableLetter).
		_, markRefused = m.refusals[sessionID][relayRefusal{streamID: frame.streamID, seq: frame.streamSeq}]
		markRefused = markRefused || frame.heard.any()
		// Counted while framesMu is held, as each line is, so a stop that reads the count after
		// this decision waits for it (sessionRelays.undeliverables).
		m.undeliverables.Add()
	}
	if acts && (reply == relayReplyDone || reply == relayReplyNak || reply == relayReplyUndeliverable) {
		delete(m.frames, token)
		delete(frame.run.outstanding, token)
	}
	frame.run.answered.Store(true)
	m.framesMu.Unlock()
	if acts {
		var err error
		switch reply {
		case relayReplyProgress:
			err = frame.acker.InProgress()
		case relayReplyDone:
			err = frame.acker.Ack()
		case relayReplyNak:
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
		case relayReplyUndeliverable:
			// The dead letter is a publish to the stream, which can be slow or be tried again for
			// seconds, so it runs off this callback, which carries every session's receipts.
			go m.markUndeliverable(frame, markRefused)
		}
		if err != nil {
			m.logger.Warn("session relay could not answer the consumer for a frame", slog.String("session_id", frame.run.sessionID), slog.String("reply", reply), slog.String("error", err.Error()))
		}
	}
	evicted.write(m, sessionID, notedAt)
	if nakWriter {
		go m.recordRefusal(relayRefusalKey(sessionID, frame))
	}
	if takenLine {
		go func() {
			defer m.lines.Done()
			m.reportDelivery(refusedFrameEndedEvent(sessionID, takenKey, takenRefused, frame.delivered, reply, takenAt, takenEmit))
		}()
	}
	if unheldEnd {
		go func() {
			defer m.lines.Done()
			m.reportDelivery(unheldMessageEndedEvent(sessionID, takenKey, relayDispatchDeliveryOf(frame.data), relayReplyDone, unheldHeard))
		}()
	}
}

// relayEvictedLine is the line owed to a refused message a refusal past the cap dropped
// (makeRefusalRoom), decided under framesMu and written after it (evictedLineLocked, write).
type relayEvictedLine struct {
	owed    bool
	key     relayRefusal
	refused relayRefused
}

// evictedLineLocked answers the line owed to the entry a note dropped past the cap, if a note
// dropped one, and counts it for the listener's stop where it is decided (sessionRelays.lines).
// The caller holds framesMu.
func (m *sessionRelays) evictedLineLocked(key relayRefusal, refused relayRefused, dropped bool) relayEvictedLine {
	if !dropped {
		return relayEvictedLine{}
	}
	m.lines.Add()
	return relayEvictedLine{owed: true, key: key, refused: refused}
}

// write writes the line, if one is owed, off the reply callback, ended at now with end evicted. It
// emits no refused_message_end event: the message's refusals are in the refusal ledger, and the
// end of a frame that heard one reads them there (relayFrame.heardRefusal).
func (l relayEvictedLine) write(m *sessionRelays, sessionID string, now time.Time) {
	if !l.owed {
		return
	}
	go func() {
		defer m.lines.Done()
		m.reportDelivery(refusedFrameEndedEvent(sessionID, l.key, l.refused, l.refused.delivered, relayRefusalEndEvicted, now, false))
	}()
}

// reMarkWithheldGap re-marks sessionID's entry with a fresh repository gap mark, a frame that carried
// a mark having been answered nak (onReply): the frame did not reach the client, so the mark is not
// lost to it. It writes a fresh id, never the frame's own mark, since noteRepositoryGap mints a new
// id for every mark, so the relay loop's clear of that mark as sent (repositoryGapSent) can never
// take the re-mark's. Where its write lands, the worst case is then one redundant notice at a later
// run, never a lost one.
// While its write is in flight the mark this process noted, if any, stands, and the relay loop's
// owedRepositoryGap reads it rather than this listener's copy of the entry, which can trail the
// write: a mark noteRepositoryGap noted is on the entry too, since it writes the entry before it
// notes the mark, while one a failed re-mark noted (below) is in this process alone. It runs off
// onReply's callback, in its own goroutine, within sendRequestBudget, since the write is a KV read
// and write that must not stall the other sessions' receipts that one callback carries. A write
// that fails notes a fresh id in this process alone (the loop may have cleared the frame's own mark
// as sent, and noteRepositoryGap notes nothing when its write fails), so this listener's next relay
// run still sends it (owedRepositoryGap); a move to another listener, or the end of this
// listener's receive term (stopAll's clear), between the note and that run loses it, since the
// entry carries no mark.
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
