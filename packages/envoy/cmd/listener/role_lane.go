package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roles"
)

// roleForwardWaitLimit bounds the role messages the role lane holds at once: queued behind their
// holder's earlier forwards, waiting for their outcome, or held for another delivery attempt. When
// it is reached the role lane's handler waits for one to end, which only holds role messages in
// the lane's subscription, whose pending limits are far above any backlog that wait can build
// (bus.ConnectRoleLane).
const roleForwardWaitLimit = 4096

// roleHoldFirst and roleHoldMax bound the wait before a held role message's next delivery attempt
// (roleForwarder.hold): it doubles from the first to the max. The first is short because the most
// common hold is a forward whose window a busy process or a reconnect spent, which the next attempt
// usually finishes; the max keeps a listener whose NATS stays down to one attempt per held message
// every 5 s.
const (
	roleHoldFirst = 100 * time.Millisecond
	roleHoldMax   = 5 * time.Second
)

// roleHeldLine is the line of a role message the lane holds for another delivery attempt, and
// roleHeldDeliveryStatus its delivery_status: a NATS step of its delivery failed and the listener
// does not know that the stream holds a copy (roleForwarder.hold). A message's first hold logs it
// at ERROR, once, since the lane could not store the message when it took it; every later attempt
// logs it at DEBUG, so a message held for hours is one ERROR line and not one line per attempt.
// The message's end is its own line: forwarded, kept, or a refusal with its exception.
const (
	roleHeldLine           = "listener role message held for another delivery attempt"
	roleHeldDeliveryStatus = "held"
)

// roleLaneFullLine and roleLaneRoomLine are the two ERROR lines of a role lane whose forward slots
// are all held (roleForwarder.acquire): the first when the handler first has to wait for a slot,
// the second when at most half the slots are held again (roleForwarder.release), with how long the
// lane was full. While the slots are full the handler takes nothing from the lane's subscription,
// and its role messages wait there. The gauge envoy_role_forwards_outstanding, on the listener's
// /metrics, reads the slots held, which are at the limit (roleForwardWaitLimit, 4,096) while the
// lane is full; no alert in this repository reads it, so these two lines are the lane's report.
const (
	roleLaneFullLine = "role lane forward slots are all held; the role lane takes no more role messages until one ends"
	roleLaneRoomLine = "role lane forward slots have room again"
)

// roleParkedLine is the line of a held message the listener's stop parked until the lane's own
// client has drained (roleForwarder.keepWhenTheLaneHasDrained). It then ends forwarded, kept, or
// under the stop rule with its ERROR line and count.
const roleParkedLine = "listener role message parked until the role lane drains"

// rolePinDroppedLine is the INFO line of a held message whose pinned holder's session has no record
// any more (pinnedHolderStands), and whose copy on that holder's subject no takeover copies, its
// withdrawal mark landing first (settleBeforeTheDrop): the message's holder is resolved again
// (deliverRoleMessage).
const rolePinDroppedLine = "listener role message's pinned holder has no session record; its holder is resolved again"

// roleHeldUnkeptLine is the ERROR line of a role message the listener's stop could neither forward
// nor keep on its role's kept lane, or ended with no keep since a forward of it may be stored: the
// stop rule's one line of the message (roleForwarder.endUnderTheStopRule), with the message's role
// and message id, and the rule's count, stop_unstored or stop_unknown, as its delivery_status. A
// message at its hold bound whose keep fails on NATS, or whose forward once more there has an
// unknown outcome, is held for that end again rather than ended (roleForwarder.keepHeld).
const roleHeldUnkeptLine = "listener role message the lane stopped holding was not kept"

// roleStopWait is how long the role lane's drain waits, once the lane's own client has drained,
// for every role message handed over to end (roleLane.drain): forwarded, kept, or ended under the
// stop rule with its ERROR line and count. The stop cuts ordinary forwards in flight and the NATS
// step a delivery off the lane's handler is in (roleForwarder.stopCtx). A forward whose outcome
// comes after the stop makes no read of the stream (roleForwarder.finish), so its message holds
// and parks. Every parked message then ends under one deadline inside the wait
// (roleForwarder.keepHeldNow), which may settle a pinned forward once more before keeping it.
// None of those steps outlasts that deadline. A
// forward left to run out its own window would park after that deadline, its keep given no time,
// and every forward queued behind it on its holder's worker with it. It is the second of
// the two waits stopLaneGrace adds (main.go), so a change here moves every pod's grace.
const roleStopWait = roleForwardTimeout

// roleStopLineReserve is the end of roleStopWait no held message's step at the stop runs into
// (roleForwarder.keepHeldNow): the time its last line and the release of its slot take once its
// last step has ended, so the drain's wait sees it end, and the main client's drain, after which
// the process exits, cuts no message short of its line.
const roleStopLineReserve = 250 * time.Millisecond

// roleStopForwardMin is the least time a pinned message's forward once more at the stop is made
// in (reforwardShare): a round trip of a connection that answers takes milliseconds, and a share
// shorter than this would mostly spend the end's time on a forward that cannot finish, so no
// forward once more is made, and the message, whose last forward's outcome stays unknown, ends at
// once under the stop rule (keepHeld).
const roleStopForwardMin = 100 * time.Millisecond

// roleLaneSlowConsumerInterval is how often the role lane's slow-consumer count is read for a change
// to log (watchRoleLaneSlowConsumers).
const roleLaneSlowConsumerInterval = 5 * time.Second

// roleForward is one role message the role lane resolved to its holder, every guard passed: item is
// the message as it arrived, sessionID its holder and held the attempts it has been held through.
// resolvedAt is when the resolution that chose that holder started, on the listener's clock, which
// the forward is judged by when its publish starts and when the stream acknowledges it
// (roleForwarder.publish, roles.ForwardFenceAge, forwardStoredLate); the kept lane's walk, which
// reads the role's claim before each copy, leaves it zero. A held message's forward pinned to its
// holder (roleHeld.pinned) is the same forward again and makes no resolution: it carries the
// resolution of the forward that set its pin (roleHeld.resolvedAt), and is judged by it as that
// first forward was.
type roleForward struct {
	item       contracts.Envelope
	sessionID  string
	resolvedAt time.Time
	held       roleHeld
}

func (cfg listenerDeliveryHandlerConfig) holdBoundOf(held roleHeld) holdBound {
	return holdBound{since: held.since, now: cfg.now}
}

// roleHeld is one role message's place among the messages the role lane holds. attempts counts the
// delivery attempts that ended on a transport failure, a NATS step after which the listener does
// not know that the stream holds a copy; since is when the lane took the message, by the
// listener's clock (cfg.now), which roleHoldBound counts from; and slot says the message holds one
// of the forwarder's slots, which is what envoy_role_forwards_outstanding counts. The zero value
// is a message the lane just took: it takes a slot when it is queued (roleForwarder.enqueue) or
// when a failed resolution holds it (roleForwarder.hold), and keeps that slot through every
// attempt until its delivery ends, when the slot is freed exactly once (releaseHeld).
//
// pinned is the holder a forward of the message was made to whose outcome the listener did not
// learn: the stream may hold that forward's copy. Every later attempt is that same forward again -
// the same holder, its agent subject and the same Nats-Msg-Id (roleForward.msgID) - with no new
// resolution of the role's holder, so the stream drops the repeat when the first was stored and
// the message is stored once, for that holder, as it would have been had the acknowledgement come.
// A resolution that picked another holder after a move of the role would forward under another
// subject and another id, which the stream stores beside the first. resolvedAt is when the
// resolution of the forward that set the pin started, which every pinned attempt carries
// (roleForward.resolvedAt), and its acknowledgement is judged by the time the stream stored its
// copy against that resolution's fence (judgeStoredForward): a copy stored past it is withdrawn as
// a late one, since the takeover record that would copy it to the role's next holder may have
// ended. frameUnsettled says the pin was set on a forward the stream answered as the duplicate of
// a frame it already held under the forward's id - another listener's forward of the message, or
// one the lane withdrew - whose withdrawal the lane could not read (roleForwarder.finishStored):
// every forward of the pin judges its duplicate as that first one is judged, by the frame's
// withdrawal (forwardPastLateFrame), rather than take the frame for its own. A pin drops only once
// the outcome is known, and drops all three (unpin).
//
// mayBeStored says an answer to a forward or a keep of the message, the stream's acknowledgement
// of a forward among them, did not prove that the stream stored no copy of it (forwardProvesNoCopy,
// keepProvesNoCopy). Each step that ends on such an answer and holds the message records it here
// (forwardAnswered, keepAnswered), and it is never cleared: a pin that drops leaves the answer
// that set it standing. It is what the stop rule reads, with no read of its own, of every answer
// the message had before its end at the stop (roleForwarder.endUnderTheStopRule), and what a later
// refusal under a rule reads before it reports the message lost (copyPossible).
//
// keepPendingMsgID is the message id of a keep of the message whose answer left a stored copy
// possible (keepAnswered, keepPendingError): bus.KeptMsgID, or the :after: link that keep had
// reached, and keepPendingReason the reason it was made for. Monotonic mayBeStored says only that
// a copy may stand; this says which keep owns the message's delivery. Every later attempt makes
// that keep again under that id before it resolves a holder, forwards or keeps anew
// (roleForwarder.resumePendingKeep, roleForwarder.keepHeld): a copy that stands or has ended is
// the message's delivery, and a forward to a live holder, or a keep under the next :after: id,
// would go beside a copy a handover may yet hand out or already handed out. A message with a keep
// pending makes no forward, so it is never pinned too. A later failure does not clear it, a
// refusal under a rule included, since it proves nothing of the earlier keep's copy.
//
// errorLogged says the message's hold has logged its one ERROR (roleHeldLine, roleForwarder.hold):
// every later hold logs at DEBUG, however many attempts the lane makes. atBound says the message
// reached roleHoldBound: every attempt after it is its end at the bound (roleForwarder.keepHeld) on
// the hold's backoff, never a resolution or a forward to another holder. A pinned forward once
// more is allowed only through the bound itself; past it the unresolved message stays held.
type roleHeld struct {
	attempts          int
	since             time.Time
	slot              bool
	pinned            string
	resolvedAt        time.Time
	frameUnsettled    bool
	mayBeStored       bool
	keepPendingMsgID  string
	keepPendingReason roleKeepReason
	errorLogged       bool
	atBound           bool
}

// unpin drops the message's pin, once the outcome of the forward that set it is known: the copy it
// stored was withdrawn, or the pinned holder's copy reaches nobody and was withdrawn first.
func (h *roleHeld) unpin() {
	h.pinned, h.resolvedAt, h.frameUnsettled = "", time.Time{}, false
}

// pin pins the message to forward's holder, with the resolution of that forward, once the outcome
// of forward is unknown and it may be stored: every later attempt is that forward again
// (pinnedForward), until unpin.
func (h *roleHeld) pin(forward roleForward) {
	h.pinned, h.resolvedAt = forward.sessionID, forward.resolvedAt
}

// pinnedForward is item's forward to the holder the message is pinned to (pinned), carrying the
// resolution of the forward that set the pin (resolvedAt) and the message's place among the
// messages the lane holds: the same forward again, under the same Nats-Msg-Id (roleForward.msgID).
func (h roleHeld) pinnedForward(item contracts.Envelope) roleForward {
	return roleForward{item: item, sessionID: h.pinned, resolvedAt: h.resolvedAt, held: h}
}

// copyPossible reports whether an earlier answer to a forward or a keep of the message left a
// stored copy of it possible (mayBeStored, or a pin standing): a later refusal under a rule then
// proves nothing of that copy, so the message is not reported lost.
func (h roleHeld) copyPossible() bool {
	return h.pinned != "" || h.mayBeStored
}

// forwardAnswered records err, the answer to a forward of the message that holds it, on the
// message (mayBeStored).
func (h *roleHeld) forwardAnswered(err error) {
	h.mayBeStored = h.mayBeStored || !forwardProvesNoCopy(err)
}

// keepAnswered records err, the answer to a keep of the message that holds it, on the message
// (mayBeStored), with the message id of the keep it leaves pending (keepPendingError).
func (h *roleHeld) keepAnswered(err error) {
	h.mayBeStored = h.mayBeStored || !keepProvesNoCopy(err)
	var pending *keepPendingError
	if errors.As(err, &pending) {
		h.keepPendingMsgID, h.keepPendingReason = pending.msgID, pending.reason
	}
}

// pastBound reports whether an attempt starting at now, by the listener's clock, starts at or past
// roleHoldBound from when the lane took the message (since): the check each attempt makes where it
// starts, so a wait that ended late, or a forward that queued behind its holder's earlier ones,
// makes no attempt past the bound. A message with no since has no bound.
func (h roleHeld) pastBound(now time.Time) bool {
	return !h.since.IsZero() && !now.Before(h.since.Add(roleHoldBound))
}

// pastBoundStrictly differs from pastBound only at the bound itself, which it allows.
func (h roleHeld) pastBoundStrictly(now time.Time) bool {
	return pastHoldBound(h.since, now)
}

// pastDuplicateWindow reports whether a forward once more of the message, starting at now and
// taking window, could end past the stream's duplicate window (contracts.DeliveryDuplicateWindow)
// counted from when the lane took the message (since): the stream may then store it a second time
// rather than answer it as the duplicate of a copy an earlier attempt stored, which was stored
// after since. A message with no since has no window.
func (h roleHeld) pastDuplicateWindow(now time.Time, window time.Duration) bool {
	return !h.since.IsZero() && !now.Add(window).Before(h.since.Add(contracts.DeliveryDuplicateWindow))
}

// roleForwarder runs the role lane's forwards off its NATS handler, so a forward the stream is slow
// to acknowledge holds up no other role message. A holder's forwards are published in the order
// they were queued, by a worker per holder with forwards queued; a message's first forward is
// queued as the handler hands it over, and a later attempt of a held message, a forward whose
// resolution was too old to forward on (publish), or a message whose stored copy was withdrawn
// (finishStored), is queued again behind whatever came meanwhile, so under a failure one holder's
// messages can reach it out of the order they arrived in. Each forward's wait for its outcome runs
// on a goroutine of its own, and the outcome becomes the forward's delivery status and exception
// (finishRoleForward); a copy the stream stored past its resolution's fence, and one stored on the
// subject of a pinned holder whose session has no record, are judged by their withdrawal, as the
// publish route judges a late one (judgeStoredForward), before either counts as delivered. A
// forward, a read or a keep that fails on NATS leaves the message held for another delivery
// attempt (hold), so the forwarder holds a role message the lane takes until the stream holds a
// copy of it, a rule refuses it, or the stop ends it under the stop rule (endUnderTheStopRule).
// Messages queued, waiting and held together are bounded by the forwarder's slots,
// roleForwardWaitLimit in the listener: at that bound the lane's handler waits for a slot, which
// leaves the role messages NATS delivers after it in the lane's own subscription
// (bus.ConnectRoleLane) and drops none.
type roleForwarder struct {
	// cfg is the delivery configuration the forwards are published (forwardRole) and reported
	// through, and a held message delivered again (deliverRoleMessage); its roleForwards is this
	// forwarder.
	cfg   listenerDeliveryHandlerConfig
	slots chan struct{}
	// pending counts the messages that hold a slot, for wait.
	pending inflight
	// stopCtx is done once the listener stops (stopHolding): no further slot is given out, a
	// message the lane takes from then on is kept at once, and a held message waiting for its
	// next attempt parks until keepHeldNow. A forward in flight then - its publish, or its wait for
	// the stream's acknowledgement - takes it (forwardRole), and so does a delivery off the lane's
	// handler that is running then - a held message's retry, a queued forward resolved again
	// (deliverRoleMessage's callers) - for its NATS steps: a pinned holder's session read, the
	// claim and session reads of a resolution, and the resolution's keep. So the stop cuts the step,
	// which holds the message (a forward published before the cut pinned to its holder, since the
	// stream may have stored it), and the message parks and ends under keepBy like every other.
	// Its cause is errRoleLaneStopped, which a step the stop cut reads with context.Cause.
	stopCtx    context.Context
	cancelStop context.CancelCauseFunc
	// Handler-side keeps survive stopCtx, but end at keepBy, on the listener's clock (keepHeldNow).
	handlerCtx    context.Context
	cancelHandler context.CancelFunc
	// keepNow is closed once the lane's own client has drained (keepHeldNow), and only then does
	// each parked held message make its keep: the keeps of up to roleForwardWaitLimit held
	// messages and the lane handler's own keeps of the messages its subscription still holds share
	// the main connection, and held messages that start first spend the window the handler's need
	// to be kept at all.
	keepNow     chan struct{}
	keepNowOnce sync.Once
	// keepBy is the deadline, on the listener's clock (listenerDeliveryHandlerConfig.clk), every
	// parked message's end runs under once keepNow is closed (keepHeldNow), set before the close, so
	// a message that reads it after the close reads it set.
	keepBy time.Time
	// full is set while the handler has had to wait for a slot and the slots have not fallen to
	// half since, fullSince when it was set (acquire, release): the pair of ERROR lines that report
	// a full lane are written once each per spell.
	full      atomic.Bool
	fullSince atomic.Int64
	fullLock  chan struct{}

	mu sync.Mutex
	// queues holds each holder's forwards not yet published, in arrival order. A holder has a key
	// exactly while its worker runs.
	queues map[string][]roleForward
}

func newRoleForwarder(cfg listenerDeliveryHandlerConfig) *roleForwarder {
	return newRoleForwarderLimited(cfg, roleForwardWaitLimit)
}

// newRoleForwarderLimited is newRoleForwarder with limit slots, the bound on the role messages it
// holds at once; a test that fills the bound passes a small one.
func newRoleForwarderLimited(cfg listenerDeliveryHandlerConfig, limit int) *roleForwarder {
	f := &roleForwarder{slots: make(chan struct{}, limit), keepNow: make(chan struct{}), fullLock: make(chan struct{}, 1), queues: map[string][]roleForward{}}
	f.stopCtx, f.cancelStop = context.WithCancelCause(context.Background())
	f.handlerCtx, f.cancelHandler = context.WithCancel(context.Background())
	cfg.roleForwards = f
	f.cfg = cfg
	return f
}

// forwarded is the envelope published on the holder's agent subject: the message under the key
// contracts.RoleForwardDedupeKey names for this holder, which the durable path recognises and
// acknowledges. That is the role-forward dedupe key for every key but the holder's own agent
// send key, which the forward carries as it is: Dispatch's outbox keys the copy of a comment by
// the failed mention of the session that mention names, and the host of that session, which
// claimed the key when the mention's send landed, drops the copy rather than showing the comment
// twice. A copy kept for a role nobody held carries each mentioned session's own settled
// mention's key instead (contracts.Envelope.MentionDedupeKeys) - a mention delivered as much as
// one that failed, since a delivered mention's key is claimed at that session's host too - the
// holder it would reach being unknown when it was kept, and the forward to a holder that map
// names goes under that session's key alone, so whichever of the comment's mentioned sessions
// claims the role is the one whose host drops the copy. Dispatch's outbox keys its own forwards
// by the same rule
// (internal/dispatch/outbox/role.go, roleForward.forward), so the two writers of a role's kept
// lane forward one copy under one key, and so under one msgID.
func (f roleForward) forwarded() contracts.Envelope {
	forwarded := f.item
	forwarded.DedupeKey = contracts.RoleForwardDedupeKey(f.item, f.sessionID)
	return forwarded
}

// msgID is the forward's Nats-Msg-Id on subject: the name under which the stream keeps one copy
// of this message for this holder, however often it is forwarded - by a retry, or by each
// listener of the machine groups an older grant leaves the lane in, which all forward the same
// message. A forward whose envelope's own key names its event
// (contracts.DedupeKeyNamesTheUpstreamEvent, asked of the message as it arrived: the forward's
// prefix hides a webhook key's shape) is named by the forward's dedupe key and the subject, as
// the publish route's forwards are (bus.ForwardMsgID); a takeover's copy carries such a key
// (takenFrameDedupeKey). Any other key is its sender's choice and two distinct envelopes can share
// one, so such a forward is named by its event id and the subject instead: a repeat of one message
// is still stored once, and two messages under one key are two messages, which the stream stores
// both of.
func (f roleForward) msgID(subject string) string {
	if contracts.DedupeKeyNamesTheUpstreamEvent(f.item) {
		return bus.ForwardMsgID(f.forwarded().DedupeKey, subject)
	}
	return bus.ForwardMsgID(f.item.EventID, subject)
}

// enqueue queues forward behind its holder's earlier forwards, starting the holder's worker when it
// has none. A message that holds no slot yet waits for one and records it (roleHeld.slot); a held
// one carries its own. A listener that stops while the message waits for a slot keeps it on its
// role's kept lane at once instead (keepHeld), and clears the attempt its delivery recorded, since
// no forward is made.
func (f *roleForwarder) enqueue(forward roleForward) {
	if !forward.held.slot {
		if !f.acquire() {
			f.cfg.attemptCache.Clear(forward.item.DedupeKey, forward.sessionID)
			f.keepHeld(f.handlerCtx, forward.item, forward.held, roleKeptAtShutdown, nil, time.Time{})
			return
		}
		forward.held.slot = true
	}
	f.mu.Lock()
	queue, running := f.queues[forward.sessionID]
	f.queues[forward.sessionID] = append(queue, forward)
	f.mu.Unlock()
	if !running {
		go f.publish(forward.sessionID)
	}
}

// acquire takes a slot for one role message, waiting while every slot is taken, and reports whether
// it took one; its caller records that on the message (roleHeld.slot). It takes none once the
// listener stops (stopHolding): the role lane's handler, blocked here with every slot held, must go
// on taking the messages its subscription holds, or the lane's drain runs out and closes the
// connection under them. The first wait of a spell in which every slot is held logs
// roleLaneFullLine at ERROR (laneFull).
func (f *roleForwarder) acquire() bool {
	if f.stopped() {
		return false
	}
	select {
	case f.slots <- struct{}{}:
		f.pending.Add()
		return true
	default:
	}
	f.laneFull()
	select {
	case f.slots <- struct{}{}:
		f.pending.Add()
		return true
	case <-f.stopCtx.Done():
		return false
	}
}

// laneFull logs roleLaneFullLine at ERROR when a spell of full slots begins: once, until release
// logs the lane has room again.
func (f *roleForwarder) laneFull() {
	f.fullLock <- struct{}{}
	defer func() { <-f.fullLock }()
	if !f.full.CompareAndSwap(false, true) {
		return
	}
	f.fullSince.Store(f.cfg.now().UnixNano())
	f.cfg.logger.Error(roleLaneFullLine,
		slog.Int("slots", cap(f.slots)),
		slog.Int("outstanding", f.outstanding()))
	f.laneRoom()
}

// stopped reports whether the listener has stopped the forwarder's attempts (stopHolding).
func (f *roleForwarder) stopped() bool {
	return f.stopCtx.Err() != nil
}

// release frees the slot of one role message that has ended. A lane whose slots were full logs
// roleLaneRoomLine at ERROR once at most half its slots are held again, with how long it was full:
// half, rather than the first free slot, so a lane that stays at its bound logs one pair of lines
// for the spell and not one for each slot that frees and is taken again at once. The message counts
// as ended (pending) only after that line, as every line of a message's end comes before its count:
// the drain's wait returns at that count (wait), and the process may exit before a later line.
func (f *roleForwarder) release() {
	<-f.slots
	f.fullLock <- struct{}{}
	f.laneRoom()
	<-f.fullLock
	f.pending.Done()
}

// laneRoom runs with fullLock held, including the re-check after a full line.
func (f *roleForwarder) laneRoom() {
	if f.full.Load() && f.outstanding() <= cap(f.slots)/2 && f.full.CompareAndSwap(true, false) {
		f.cfg.logger.Error(roleLaneRoomLine,
			slog.Int("slots", cap(f.slots)),
			slog.Int("outstanding", f.outstanding()),
			slog.Duration("full_for", f.cfg.now().Sub(time.Unix(0, f.fullSince.Load()))))
	}
}

// releaseHeld frees the slot a message's delivery holds, when it holds one (roleHeld.slot).
func (f *roleForwarder) releaseHeld(held roleHeld) {
	if held.slot {
		f.release()
	}
}

// publish is sessionID's worker: it publishes the holder's queued forwards in order, hands each
// one's wait to a goroutine of its own, and ends once the queue is empty. A forward it takes from
// the queue once the listener has stopped (stopHolding) is not made: it parks with its slot, as a
// held message does, and is kept once the lane's own client has drained
// (keepWhenTheLaneHasDrained), its attempt record cleared since no forward goes out. So every
// message the lane took ends forwarded, kept, or refused under a rule, and none is left queued
// behind a worker when the forwarder's wait runs out. A forward it takes from the queue at or past
// the message's hold bound (roleHeld.pastBound) is not made either: the message is kept on its
// role's kept lane instead (keepHeld, under roleKeptPastHoldBound), since a forward that queued
// that long behind its holder's earlier ones would start past the stream's duplicate window.
//
// A forward whose resolution is roles.ForwardFenceAge old or older when its publish starts - one
// that waited that long behind its holder's earlier forwards - is not made either: its message is
// delivered again (deliverRoleMessage), with its slot and its place among the held messages,
// which resolves the role's holder again and forwards to the holder that resolution finds, or
// keeps, holds or refuses the message as the lane does on that resolution: a takeover's copy
// reads the previous holder's subject for its record's life, and a forward started on a fresher
// resolution is stored where that copy reads it. A pinned forward (roleHeld.pinned) past that
// fence is the same forward again, which may already be stored on its holder's subject after the
// takeover record that would copy it has ended, so it is made once more - its answer gives the
// frame's sequence - and never queued pinned again. Every forward's acknowledgement is then judged
// once (finishStored, judgeStoredForward): a copy stored inside its resolution's fence and wait is
// the message's delivery, and one stored past them is withdrawn as the publish route withdraws a
// late one.
func (f *roleForwarder) publish(sessionID string) {
	for {
		f.mu.Lock()
		queue := f.queues[sessionID]
		if len(queue) == 0 {
			delete(f.queues, sessionID)
			f.mu.Unlock()
			return
		}
		forward := queue[0]
		queue[0] = roleForward{}
		f.queues[sessionID] = queue[1:]
		f.mu.Unlock()

		if f.stopped() {
			f.cfg.attemptCache.Clear(forward.item.DedupeKey, forward.sessionID)
			f.keepWhenTheLaneHasDrained(forward.item, forward.sessionID, forward.held, nil)
			continue
		}
		if forward.held.pastBound(f.cfg.now()) {
			f.cfg.attemptCache.Clear(forward.item.DedupeKey, forward.sessionID)
			f.keepHeld(f.handlerCtx, forward.item, forward.held, roleKeptPastHoldBound, nil, time.Time{})
			continue
		}
		if forward.held.pinned == "" && roles.ResolutionTooOld(forward.resolvedAt, f.cfg.now()) {
			f.cfg.attemptCache.Clear(forward.item.DedupeKey, forward.sessionID)
			f.cfg.logger.LogEvent(slog.LevelInfo, "listener role forward resolves its role's holder again: its resolution is too old to forward on",
				slog.String("event_id", forward.item.EventID),
				slog.String("session_id", forward.sessionID),
				slog.String("topic", forward.item.Topic),
				slog.Duration("age", f.cfg.now().Sub(forward.resolvedAt)))
			deliverRoleMessage(f.stopCtx, f.cfg, forward.item, forward.held)
			continue
		}
		subject := contracts.LegacyAgentSubject(forward.sessionID)
		wait, err := f.cfg.forwardRole(f.stopCtx, subject, forward.forwarded(), forward.msgID(subject), listenerLaneForwardTimeout, bus.Keep{}, f.cfg.holdBoundOf(forward.held))
		if err != nil {
			f.finish(forward, err)
			continue
		}
		go func() {
			ack, err := wait()
			if err != nil {
				f.finish(forward, err)
				return
			}
			f.finishStored(forward, ack)
		}()
	}
}

// forwardStoredLate reports whether a copy of forward the stream stored at or before now is late
// for its resolution's fence and the wait the lane's forward runs under (roles.ForwardStoredTooLate,
// listenerLaneForwardTimeout): a forward whose process was held between the fence check and the
// acknowledgement, or a pinned forward made once more past the fence. Its holder may have lost the
// role, and the takeover record that would copy the message to the next holder may have ended
// (takeoverRecordLife). It is the first test of judgeStoredForward, which a copy stored in time
// passes with no read. A forward whose resolution is zero - the kept lane's walk, which reads the
// claim before each copy - is never late.
func forwardStoredLate(cfg listenerDeliveryHandlerConfig, forward roleForward) bool {
	return roles.ForwardStoredTooLate(forward.resolvedAt, cfg.now(), listenerLaneForwardTimeout)
}

// storedVerdict is how a role lane forward whose copy the stream acknowledged storing ends
// (judgeStoredForward).
type storedVerdict int

const (
	// storedDelivered: the copy is the message's delivery - its holder reads it from its own
	// subject, or a takeover pass or the former holder's relay copies it to the role's kept lane,
	// whose handover reaches the role's holder - so the message ends forwarded.
	storedDelivered storedVerdict = iota
	// storedWithdrawn: the copy's withdrawal mark landed first, so no takeover copy of it can follow
	// and nobody reads it: the message reaches the role's holder by another forward or a keep.
	storedWithdrawn
)

// roleStoredCopyLine is the INFO line of a role lane forward whose stored copy its withdrawal
// judged (judgeStoredForward): its reason, whether the mark landed, and the copy's lateness.
const roleStoredCopyLine = "listener judged a role forward's stored copy by its withdrawal"

// judgeStoredForward is the one rule every acknowledgement of a role lane forward meets, on every
// path that makes one - a message's first forward, its pinned forward again (publish), its forward
// once more before the pin drops (settleBeforeTheDrop) and at its end at the stop or the bound
// (forwardPinnedOnceMore): the stream stored forward's copy on its holder's own subject, at
// ack.Sequence, now or, for a duplicate, when the earlier forward under its id was stored.
// holderGone says the holder's session has no record: a relay may outlive that record, but the
// listener cannot rely on the holder receiving the copy.
//
// A forward that meets, as a duplicate, a frame that may not be its own (meetsEarlierFrame) - the
// message's first forward, which no earlier forward of the lane made under its id, or a pin set on
// such a duplicate (roleHeld.frameUnsettled) - is judged by that frame's withdrawal, as the kept
// lane's walk judges one (forwardPastLateFrame): a frame the lane or the publish route withdrew
// from a holder that has the role back is forwarded past, and every other one is the message's
// delivery. Such a duplicate is rare - another listener's forward of the message under the same
// id, or the lane's own withdrawn frame - so it costs its reads. A holder with no record is judged
// as below instead, whoever stored the frame.
//
// A pinned forward made again that meets a duplicate (pinnedDuplicate) repeats an earlier
// attempt whose outcome the lane did not learn, so nothing proves the frame it meets is that
// attempt's: another writer's frame of the message, which a mark withdrew, can stand there under
// the same id. So does one whose pinned holder has no record. Each keeps the judgement below, its
// withdrawal of a copy stored past the fence and its claim rule for a holder with no record
// included, and only where that judgement counts the duplicate delivered does it first make the
// duplicate check a first forward makes, whoever the claim names (forwardPastLateFrame, with the
// frame the judgement read): a frame a mark withdrew is forwarded past, since neither the holder's
// relay (sessionRelays.takeOverFrame) nor a takeover pass (takenRoleFrameOutcome) sends it on, and
// every other one is the message's delivery. A late frame that no mark withdrew is copied to the
// kept lane by that check, so the holder the claim names can receive the message a second time
// under its event id, the spec's known limit of one copy.
//
// A copy stored inside its resolution's fence and wait is the message's delivery: a holder with a
// session record reads it from its own subject, and should the role have moved, the takeover
// record the claim wrote copies it to the role's kept lane, since it is stored inside the hour its
// passes read from the claim on (roles.ForwardFenceAge), or the former holder's relay does. A copy
// stored past them goes through main's late-forward rule (withdrawLateForward): a mark stored
// first withdraws it, and the message must reach the role's holder again; a takeover copy stored
// first, or a claim that still names the holder, leaves it standing as the delivery. The copy's
// store time is the lane's clock for a copy this forward stored, and for a duplicate the stream's
// own, read back (readStoredFrame) only when the lane's clock says the copy may be late, and a
// late one passes frameStoredLate too, so every frame this rule withdraws is one a duplicate's
// reader looks for a mark of (lateFrameWithdrawn).
//
// A relay can outlive the loss of its session record, but the listener cannot rely on that holder
// receiving the copy. Settlement and the claim and withdrawal checks decide whether the pin can
// drop. A claim that still names the holder leaves the copy neither withdrawn nor counted delivered
// (errPinnedHolderClaims): the holder can read its own subject once its record is back, and a mark
// under its own claim would
// strand the copy, so a frame is withdrawn only while the role's claim names another session or
// none: the message stays held, pinned to it, with no keep and no forward to another holder while
// the claim names it. While the claim names another session and an unfinished takeover record of
// the role from that holder stands (takeoverCopiesFrom), a copy stored in time is that takeover's
// to copy and the message's delivery, a duplicate once the duplicate check above has found its
// frame standing. Main's takeover delivers
// none otherwise - with the claim naming none no record exists, and with no unfinished record no
// pass copies anything - and a successor's later claim writes a record whose passes would copy the
// copy beside the message's keep. So the copy is withdrawn first, and the keep, or the forward to
// the role's holder, is then the only copy; a takeover copy that landed first leaves it standing.
// The withdrawal judges the actual record the acknowledgement names, read back with the stream's
// own store time (readStoredFrame), never the pending envelope, which can lack the KeptAt a
// duplicate's stored frame carries (withdrawPinnedCopy): a kept copy's forward is never withdrawn
// and stands as the delivery, a late frame takes main's mark on the kept lane
// (publishWithdrawalMark), and a prompt frame takes its exact index fact (publishPromptWithdrawal).
// A later forward of the message to that holder, once it is back, meets the withdrawn frame as a
// duplicate and finds its withdrawal (forwardPastLateFrame), so it forwards past it rather than
// count the duplicate delivered, and the holder's relay recovers a prompt frame for the role's
// holder rather than send it (sessionRelays.takeOverFrame).
//
// An error is a read or a withdrawal that settled nothing, or a claim that still names a holder
// with no record, which leaves the message's end unknown: every caller holds the message pinned,
// or at the stop ends it under the stop rule. ctx bounds every step, each of which has a bound of
// its own as well: the forwarder's stop context while the listener runs, so the stop cuts a
// judgement under way and the message parks for the stop's end, and the share of the stop's
// deadline at that end (forwardPinnedOnceMore), so no step of it outlives that share.
func judgeStoredForward(ctx context.Context, cfg listenerDeliveryHandlerConfig, forward roleForward, ack bus.StoredAck, holderGone bool) (storedVerdict, error) {
	meets := forward.meetsEarlierFrame(ack, holderGone)
	pinned := forward.pinnedDuplicate(ack, holderGone)
	var late bool
	if !meets {
		if late = forwardStoredLate(cfg, forward); !late && !holderGone && !pinned {
			return storedDelivered, nil
		}
	}
	forwarded := forward.forwarded()
	role, _ := roleOfLaneTopic(forward.item.Topic)
	msgID := forward.msgID(contracts.LegacyAgentSubject(forward.sessionID))
	if meets {
		read, err := readLaneDuplicate(ctx, cfg, forward.sessionID, forwarded, ack.Sequence)
		if err != nil {
			return storedDelivered, err
		}
		return forwardPastLateFrame(ctx, cfg, role, forward, forwarded, msgID, ack.Sequence, &read, cfg.holdBoundOf(forward.held))
	}
	forward.item = forwarded
	verdict, read, err := judgeStoredCopy(ctx, cfg, forward, ack, holderGone, late, bus.Keep{})
	if err != nil || verdict != storedDelivered || !ack.Duplicate {
		return verdict, err
	}
	return forwardPastLateFrame(ctx, cfg, role, forward, forwarded, msgID, ack.Sequence, read, cfg.holdBoundOf(forward.held))
}

// readLaneDuplicate reads back the frame that a duplicate acknowledgement of a lane forward to
// sessionID names, at seq. Its roleForwardTimeout is armed on the listener's clock (cfg.clk()),
// ending by ctx where that is sooner, so a loaded machine's wall clock cannot end a read that the
// clock a test holds lets finish.
func readLaneDuplicate(ctx context.Context, cfg listenerDeliveryHandlerConfig, sessionID string, item contracts.Envelope, seq uint64) (roleStoredFrame, error) {
	readCtx, cancel := clock.WithShownTimeout(cfg.clk(), ctx, roleForwardTimeout)
	defer cancel()
	return readStoredFrame(readCtx, cfg.client, cfg.takeoverFaults, contracts.LegacyAgentSubject(sessionID), item, seq)
}

// judgeStoredCopy settles a forward's own acknowledged copy once its resolution may be late or
// its holder has no session record. forward.item is the envelope already forwarded, including
// its forward mark, and keep the keep headers it was forwarded with: none for the lane's own
// forward, the frame's for a forward past a mark. A withdrawal mark carries the keep headers of
// the frame it withdraws and stands on that keep time's lane, where every reader of the frame
// looks for it (withdrawalMarkAfter): keep for a copy this forward stored, and for a duplicate,
// which names a frame any writer of the message may have stored, the headers read back with that
// frame. Both the first forward (judgeStoredForward) and a forward past a withdrawal mark
// (forwardPastLateFrame) use the same claim and withdrawal rules. It returns the frame a
// duplicate's judgement read back, or nil where it read none, so a duplicate check after it reads
// that frame no second time.
func judgeStoredCopy(ctx context.Context, cfg listenerDeliveryHandlerConfig, forward roleForward, ack bus.StoredAck, holderGone, late bool, keep bus.Keep) (storedVerdict, *roleStoredFrame, error) {
	role, _ := roleOfLaneTopic(forward.item.Topic)
	subject := contracts.LegacyAgentSubject(forward.sessionID)
	var read *roleStoredFrame
	if late && ack.Duplicate {
		stored, err := readLaneDuplicate(ctx, cfg, forward.sessionID, forward.item, ack.Sequence)
		if err != nil {
			return storedDelivered, nil, fmt.Errorf("read back the copy its forward met at sequence %d on %s: %w", ack.Sequence, subject, err)
		}
		read = &stored
		late = roles.ForwardStoredTooLate(forward.resolvedAt, stored.stored.Time, listenerLaneForwardTimeout) && frameStoredLate(stored.frame, stored.stored.Time)
		keep = stored.stored.Keep
	}
	var why error
	var withdrawn, keptForward bool
	var err error
	switch {
	case holderGone:
		why = errors.New("its pinned holder has no session record")
		current, readErr := readRoleClaimHolder(ctx, cfg, role)
		switch {
		case readErr != nil:
			return storedDelivered, read, fmt.Errorf("%w; role %s's claim was not read: %w", why, role, readErr)
		case current == forward.sessionID:
			return storedDelivered, read, fmt.Errorf("%w: %w", why, errPinnedHolderClaims)
		}
		if !late && current != "" {
			copies, readErr := takeoverCopiesFrom(ctx, cfg, role, forward.sessionID)
			if readErr != nil {
				return storedDelivered, read, fmt.Errorf("%w; whether a takeover copies it was not read: %w", why, readErr)
			}
			if copies {
				return storedDelivered, read, nil
			}
		}
		if read == nil {
			stored, readErr := readLaneDuplicate(ctx, cfg, forward.sessionID, forward.item, ack.Sequence)
			if readErr != nil {
				return storedDelivered, nil, fmt.Errorf("%w; the copy at sequence %d on %s was not read back: %w", why, ack.Sequence, subject, readErr)
			}
			read = &stored
		}
		keptForward = read.frame.KeptAt != nil
		withdrawn, err = withdrawPinnedCopy(ctx, cfg, role, *read)
	case late:
		why = fmt.Errorf("%w: resolved %s ago, the fence is %s and the wait %s",
			roles.ErrForwardStoredTooLate, cfg.now().Sub(forward.resolvedAt), roles.ForwardFenceAge, listenerLaneForwardTimeout)
		withdrawn, err = withdrawLateForward(ctx, cfg, role, forward.sessionID, forward.item, ack.Sequence, keep)
	default:
		return storedDelivered, read, nil
	}
	attrs := []slog.Attr{slog.Uint64("forward_sequence", ack.Sequence), slog.Bool("stored_past_fence", late),
		slog.Bool("pinned_holder_gone", holderGone), slog.Bool("withdrawn", withdrawn), slog.Bool("kept_copy_forward", keptForward),
		slog.String("error", why.Error())}
	if err != nil {
		err = fmt.Errorf("%w: %w, and it could not be withdrawn: %w", errStoredWithdrawalUnsettled, why, err)
		attrs = append(attrs, slog.String("withdrawal_error", err.Error()))
	}
	cfg.logger.DeliveryLog(slog.LevelInfo, roleStoredCopyLine, forward.sessionID, forward.item.Topic, forward.item.EventID, roleHeldDeliveryStatus, attrs...)
	switch {
	case err != nil:
		return storedDelivered, read, err
	case withdrawn:
		return storedWithdrawn, read, nil
	}
	return storedDelivered, read, nil
}

// errPinnedHolderClaims is the judgement of a copy on the subject of a pinned holder whose session
// has no record while the role's claim still names it (judgeStoredForward): neither withdrawn nor
// delivered, so the message stays held, pinned to that holder.
var errPinnedHolderClaims = errors.New("the role's claim still names it, so its copy is neither withdrawn nor counted delivered until its record is back or the claim moves")

// A withdrawal may have stored its mark even though its publish or read failed.
// Every hold site retains frame-level recovery ownership until it is settled.
var errStoredWithdrawalUnsettled = errors.New("the stored copy's withdrawal is unsettled")

// meetsEarlierFrame reports whether ack, a duplicate the stream answered forward with, names a
// frame that may not be the lane's own copy of this forward, which its withdrawal judges
// (judgeStoredForward): the message's first forward, which no earlier forward of the lane made
// under its id, or a forward pinned on such a duplicate (roleHeld.frameUnsettled). A holder with no
// record is judged by its claim instead, whoever stored the frame.
func (f roleForward) meetsEarlierFrame(ack bus.StoredAck, holderGone bool) bool {
	return ack.Duplicate && !holderGone && (f.held.pinned == "" || f.held.frameUnsettled)
}

// pinnedDuplicate reports whether ack, a duplicate the stream answered forward with, answers a
// forward pinned to its holder (roleHeld.pinned) that meetsEarlierFrame leaves to the copy's own
// judgement: a frame of the pin not marked unsettled, on the subject of a holder with a session
// record, whose duplicate check judgeStoredForward makes once that judgement counts it delivered.
func (f roleForward) pinnedDuplicate(ack bus.StoredAck, holderGone bool) bool {
	return ack.Duplicate && !holderGone && f.held.pinned != "" && !f.held.frameUnsettled
}

// takeoverCopiesFrom reports whether a takeover's passes copy a role message stored now on
// previous's own subject to role's kept lane, once role's claim names a session other than
// previous (judgeStoredForward read it): the stream holds an unfinished takeover record of role
// from previous, which the claim route wrote before that claim (takeoverTries.beforeTry) and
// whose passes copy what previous's subject holds while the claim names another session, until the
// record finishes (runTakeoverPass). The read ends by ctx or roleForwardTimeout, whichever comes
// first.
func takeoverCopiesFrom(ctx context.Context, cfg listenerDeliveryHandlerConfig, role, previous string) (bool, error) {
	readCtx, cancelRead := context.WithTimeout(ctx, roleForwardTimeout)
	defer cancelRead()
	records, err := cfg.client.TakeoverRecords(readCtx, role)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(records, func(stored bus.StoredTakeoverRecord) bool {
		return stored.Record.Role == role && stored.Record.Previous == previous && !stored.Record.Finished
	}), nil
}

// finishStored ends forward, whose copy the stream acknowledged storing (ack) on its holder's own
// subject, by the one judgement of every stored copy (judgeStoredForward), run under the
// forwarder's stop context. A copy that is the message's delivery is reported
// (finishRoleForward) and frees the slot. A withdrawn one can reach no holder, so the pin drops and
// the message's holder is resolved again (deliverRoleMessage), under the forwarder's stop context
// and with its slot: the role's holder now is forwarded it, or the lane keeps, holds or refuses it
// on that resolution. A judgement that settled nothing - a read or a withdrawal that failed, one
// the stop cut, a claim that still names a holder with no record - holds the message for another
// attempt (hold), pinned to this holder with the same resolution, since a copy stands on its
// subject, and marked to judge its duplicates by their frame's withdrawal when this one was such a
// duplicate (roleHeld.frameUnsettled): that attempt makes the forward once more and judges it
// again, and at the stop the hold parks it for the stop's end. None of them publishes a delivery
// exception: the message is not given up. Each records on the message that the stream stored a copy
// of it (roleHeld.mayBeStored), a withdrawn one too, so its end at the stop is never counted
// unstored.
func (f *roleForwarder) finishStored(forward roleForward, ack bus.StoredAck) {
	held := forward.held
	held.mayBeStored = true
	verdict, err := judgeStoredForward(f.stopCtx, f.cfg, forward, ack, false)
	switch {
	case err != nil:
		f.cfg.attemptCache.Clear(forward.item.DedupeKey, forward.sessionID)
		held.frameUnsettled = held.frameUnsettled || forward.meetsEarlierFrame(ack, false) || errors.Is(err, errStoredWithdrawalUnsettled)
		held.pin(forward)
		f.hold(forward.item, forward.sessionID, held, err)
	case verdict == storedWithdrawn:
		f.cfg.attemptCache.Clear(forward.item.DedupeKey, forward.sessionID)
		held.unpin()
		deliverRoleMessage(f.stopCtx, f.cfg, forward.item, held)
	default:
		finishRoleForward(f.cfg, forward, nil)
		f.release()
	}
}

// finish ends forward with its outcome: a forward the stream acknowledged, or one an error ends
// for good (roleForwardEnded), is reported and frees its slot (endForward). Any other error
// leaves the listener not knowing whether the stream holds a copy, so the message is held for
// another delivery attempt with its slot, and its attempt record is cleared so that attempt is not
// taken for a repeat of it. The message is pinned to this holder (roleHeld.pinned), with the
// forward's resolution (roleHeld.resolvedAt), only when this forward may have been stored
// (forwardMayBeStored): a forward that left nothing on the wire, or that the stream answered it
// did not store, leaves the holder to be resolved again. The answer is recorded on the message for
// the stop rule either way (roleHeld.forwardAnswered). A forward the stream acknowledged ends in
// finishStored.
//
// The read of the deployed stream that can end a forward for good (roleForwardEnded) takes its own
// roleForwardTimeout while the listener runs, under the stop context, so a stop cuts a read that is
// running. Once it has stopped (stopHolding) no read is made: the message is held, parks, and ends
// under the stop's deadline (keepHeldNow), as every held message does. The forward itself took the
// stop context too (forwardRole), so its publish or its wait ended at the stop with an error that
// holds the message, pinned to this holder when it was published (forwardMayBeStored): nothing of
// a forward runs past the stop, and its message parks at once, with all of keepBy's share for its
// end.
func (f *roleForwarder) finish(forward roleForward, err error) {
	if err != nil && !roleForwardEnded(f.stopCtx, f.cfg.readStreamCaptures, contracts.LegacyAgentSubject(forward.sessionID), err, f.streamReadWindow()) {
		f.cfg.attemptCache.Clear(forward.item.DedupeKey, forward.sessionID)
		held := forward.held
		held.forwardAnswered(err)
		if forwardMayBeStored(err) {
			held.pin(forward)
		}
		f.hold(forward.item, forward.sessionID, held, err)
		return
	}
	f.endForward(forward, err)
	f.release()
}

// streamReadWindow is the window of the read of the deployed stream that can end a forward for good
// (roleForwardEnded): roleForwardTimeout while the listener runs, and none once it has stopped
// (stopHolding), so no read is made after the stop and the message holds and parks.
func (f *roleForwarder) streamReadWindow() time.Duration {
	if f.stopped() {
		return 0
	}
	return roleForwardTimeout
}

// endForward reports forward's end, err from its publish or its wait, as finishRoleForward does,
// for a forward the stream acknowledged or one an error ends for good (roleForwardEnded). A
// refusal under a rule proves that this forward stored nothing, and nothing of an earlier one: a
// message an earlier answer of which left a stored copy possible (roleHeld.copyPossible) is not
// reported lost, so a possibly stored copy is never reported unstored. While the listener runs it
// ends as a failed forward
// with no exception (finishRoleForward), and at the stop under the stop rule, as stop_unknown with
// its one ERROR line (endUnderTheStopRule). Every other refusal is the delivery_failed a stale
// holder is answered with.
func (f *roleForwarder) endForward(forward roleForward, err error) {
	if err != nil && f.stopped() && forward.held.copyPossible() {
		f.endRefusedAtTheStop(forward.item, forward.held, err)
		return
	}
	finishRoleForward(f.cfg, forward, err)
}

// endRefused ends item, which a rule refused on its way to a holder - a keep a rule refuses, or a
// holder that does not take its delivery mode - with outcome, its end and the exception that tells
// its sender, as endForward ends a forward's refusal: a message an earlier answer of which left a
// stored copy possible (roleHeld.copyPossible) publishes no delivery-failed exception, since the
// refusal proves nothing of that copy, which its holder may
// read. While the listener runs it ends as outcome says with no exception, and at the stop under
// the stop rule as stop_unknown, with cause, the refusal, on its line. An outcome with no
// exception - an echo, a repeat - ends as it is.
func (f *roleForwarder) endRefused(item contracts.Envelope, held roleHeld, cause error, outcome deliveryOutcome) {
	if outcome.exceptionReason != "" && held.copyPossible() {
		if f.stopped() {
			f.endRefusedAtTheStop(item, held, cause)
			return
		}
		outcome.exceptionReason = ""
	}
	applyDeliveryOutcome(f.cfg, item, outcome)
}

// endRefusedAtTheStop ends item, refused under a rule at the stop with cause while a stored copy
// of it may stand, under the stop rule (endUnderTheStopRule), as stop_unknown.
func (f *roleForwarder) endRefusedAtTheStop(item contracts.Envelope, held roleHeld, cause error) {
	attrs := []slog.Attr{slog.String("reason", string(roleKeptAtShutdown)), slog.Int("attempts", held.attempts)}
	if cause != nil {
		attrs = append(attrs, slog.String("error", cause.Error()))
	}
	f.endUnderTheStopRule(item, held, cause, attrs)
}

// forwardMayBeStored reports whether a forward that ended on err, which no rule ends
// (roleForwardEnded), may have been stored by the stream: whether a later attempt to another
// holder could leave a second copy of the message. A forward that met an earlier publish of the
// same Nats-Msg-Id still in process - the stream's answer that it is (bus.ErrDuplicateInProcess),
// or a wait that ended after that answer (earlierAttemptInProcess, startRoleForward's
// publishPastInProcess) - may be stored by that publish, whatever ended this one after it; and so
// may one a send of which went out unanswered (mayHaveStored). A forward that left nothing on the
// wire otherwise (bus.ErrNotSent: the window spent before the publish, the connection not back,
// the connection lost between the forward's wait for it and its publish, the reply inbox not
// subscribed, nats.go's refusal to write it) was not stored. Nor was one the
// stream answered with its error, or one the server answered no responders: the server writes
// that 503 only when no subscription took the publish (nats-server v2.15.1, server/client.go,
// processInboundClientMsg, under !didDeliver), so no stream stored it, and nats.go's JetStream
// publish retries that status alone before it answers nats.ErrNoStreamResponse (nats.go v1.55.0,
// js.go, PublishMsg) - the rule the stop rule reads too (forwardProvesNoCopy). Every other error
// - a flush that failed or ran out after the publish, a publish not known to have been accepted,
// an acknowledgement that did not come, a reply read that failed - leaves it unknown, so the
// forward may have been stored.
func forwardMayBeStored(err error) bool {
	if errors.Is(err, bus.ErrDuplicateInProcess) || earlierAttemptInProcess(err) || mayHaveStored(err) {
		return true
	}
	if errors.Is(err, bus.ErrNotSent) {
		return false
	}
	var answered *nats.APIError
	return !errors.As(err, &answered) && !errors.Is(err, nats.ErrNoResponders)
}

// pinnedHolderStands reports whether the session a held message is pinned to still has a session
// record, read within ctx and roleHolderReadTimeout, timed on the configuration's clock (cfg.clk),
// from the leader of the session bucket's stream (bucketSessionEntry,
// session.SessionRegistry.RefreshFromLeader), never from this listener's cache of it, which
// trails a deletion, nor from whichever copy of the bucket a direct get reaches, which can answer
// a record it has not applied yet as missing. A relay can outlive the loss of its session record,
// but the listener cannot rely on that holder receiving the copy. A miss here starts settlement:
// the claim and withdrawal checks decide whether the pin can drop (judgeStoredForward). A stale
// miss must not give the role's new holder another copy before those checks. nats.ErrKeyNotFound
// is the registry's word that no record stands; any other error is a read that did not answer.
func pinnedHolderStands(ctx context.Context, cfg listenerDeliveryHandlerConfig, sessionID string) (bool, error) {
	_, err := bucketSessionEntry(ctx, cfg.clk(), cfg.sessions, sessionID, roleHolderReadTimeout)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, nats.ErrKeyNotFound):
		return false, nil
	default:
		return false, err
	}
}

// roleForwardEnded reports whether err ends a role forward to subject for good, under a rule no
// other attempt changes, rather than leaving unknown whether the stream will ever hold a copy. Its
// errors are every one bus.Client.StartRequestStoredTo and PendingForward.Wait return:
//   - Ended: NATS refuses the publish under a rule another attempt repeats (busRefusesForGood, the
//     one list a keep ends on too): it refuses the envelope or the subject however often it is
//     sent (bus.ErrRefused: no message id, a subject NATS does not accept, a message past the
//     server's max payload), the listener's grant denies the subject (bus.ErrPublishDenied), or the
//     stream refuses the message itself (bus.StreamRefusesMessage: a message or headers past the
//     stream's maxima, a store that refuses it as too large, a sealed stream) and no send of it
//     may have stored it (mayHaveStored).
//   - Ended: no acknowledgement came, or the server answered no responders, for a publish the
//     server took, and a read of the deployed stream made now with read, within readWindow and
//     ctx, says it does not capture subject (bus.Client.ReadDeployedStreamCaptures, through
//     listenerDeliveryHandlerConfig.readStreamCaptures), so no acknowledgement will come. A
//     readWindow already spent makes no read, and settles nothing.
//
// Every other error ends nothing, and the message is held for another attempt:
//   - the window spent before the publish, a connection not back in time, a reply subscription or
//     a flush that failed or ran out, a publish not known to have been accepted
//     (bus.ErrPublishUnconfirmed), a reply read that failed: the forward may never have left;
//   - any other answer of the stream, which can change with the stream's state: a full stream
//     (bus.ErrStreamFull) or any other store failure, an id still in process under an earlier
//     publish (bus.ErrDuplicateInProcess), insufficient resources, a clustered stream's sequence
//     mismatch or offline replica;
//   - no responders, or no acknowledgement, for a subject the stream captures or whose capture no
//     read could settle: a clustered stream changing its leader answers no responders for a subject
//     it captures, and an acknowledgement may have been lost after the stream stored the forward,
//     which the next attempt, under the same Nats-Msg-Id, finds as the duplicate it then is.
func roleForwardEnded(ctx context.Context, read streamCapturesRead, subject string, err error, readWindow time.Duration) bool {
	var answered *nats.APIError
	switch {
	case busRefusesForGood(err):
		return true
	case mayHaveStored(err), earlierAttemptInProcess(err), !errors.Is(err, bus.ErrForwardNotStored), errors.As(err, &answered), errors.Is(err, bus.ErrPublishUnconfirmed), readWindow <= 0:
		return false
	}
	captures, answeredRead := read(ctx, subject, readWindow)
	return answeredRead && !captures
}

// streamCapturesRead reads now, within window and ctx, whether the deployed stream captures
// subject, and whether the read answered (bus.Client.ReadDeployedStreamCaptures).
type streamCapturesRead func(ctx context.Context, subject string, window time.Duration) (captures, read bool)

// hold holds item for another delivery attempt after cause, a NATS step of its delivery that
// failed without the listener knowing that the stream holds a copy: a forward (finish), a read of
// the role's claim or of its holder's session, or a keep (deliverRoleMessage). The message takes a
// slot if it holds none (roleHeld.slot) and keeps it until its delivery ends, so
// envoy_role_forwards_outstanding counts it while it waits. It publishes no delivery exception,
// since the message is not given up, and logs roleHeldLine, naming holder when one was resolved:
// at ERROR on the message's first hold that logs it and at DEBUG on every later one
// (roleHeld.errorLogged), so a message held on its forwards or on its keeps logs one ERROR,
// however many attempts the lane makes. A cause whose window ended
// before its publish was made (bus.ErrWindowEndedBeforePublish) says so on the line,
// "window_ended_before_publish":true: nothing was sent, and the window runs on this process's own
// wall clock, which a loaded machine spends without the listener running. After a wait that starts
// at roleHoldFirst and doubles to roleHoldMax, on the configuration's clock (cfg.clk), which a test
// moves with a clocktest.Fake, the delivery runs again (deliverRoleMessage). A message no forward
// of which has been made resolves its holder again, so a holder that changed gets it and a role
// that lost its holder keeps it on its kept lane. A message a forward of which has been made
// (roleHeld.pinned) is forwarded again to that holder under the same Nats-Msg-Id, so the stream
// stores it once, and that forward is judged by the resolution of the forward that set the pin
// (roleHeld.resolvedAt): a copy stored past its fence is withdrawn as a late one (finishStored). A
// message whose next attempt would start past roleHoldBound, counted from when the lane took it
// (roleHeld.since), goes to its end at the bound now instead (keepHeld), and so does one whose wait
// ends past it: a wait can end later than it was set for - a process paused, a clock that moved -
// so the bound is judged again where the attempt starts. A message held again at that end
// (roleHeld.atBound) - its keep failed on NATS, or its forward once more had an unknown outcome
// again - waits the hold's delay like any other, and its next attempt is that end again, never a
// resolution or a forward to another holder. No pinned forward starts strictly past the bound.
//
// A pinned message whose outcome no attempt can learn is held this way while the listener runs,
// keeping its slot, which the lane's slots count as they count every held message
// (roleLaneFullLine): one past its hold bound (errPastHoldBound), or whose forward once more would
// end past the stream's duplicate window (errPastDuplicateWindow), held until the stop without
// another forward; and one pinned to a holder whose session has no record while the role's claim
// still names it, whose copy is neither withdrawn nor counted delivered (errPinnedHolderClaims),
// held until the holder's record is back, the claim
// moves, or the stop. At the stop each ends under the stop rule as stop_unknown. No keep or forward
// to another holder is made while its last forward's outcome is unknown, at the cost of a slot
// held that long.
//
// A listener that stops parks the message until the lane's own client has drained (keepHeldNow),
// so the handler's keeps of the messages the subscription still holds go first. Each parked
// message then ends forwarded, kept, or under the stop rule with its ERROR line and count. The
// drain waits for every message handed over within roleStopWait, and then goes on (roleLane.drain).
func (f *roleForwarder) hold(item contracts.Envelope, holder string, held roleHeld, cause error) {
	if !held.slot {
		if !f.acquire() {
			f.keepHeld(f.handlerCtx, item, held, roleKeptAtShutdown, cause, time.Time{})
			return
		}
		held.slot = true
	}
	if held.since.IsZero() {
		held.since = f.cfg.now()
	}
	held.attempts++
	if f.stopped() {
		f.keepWhenTheLaneHasDrained(item, holder, held, cause)
		return
	}
	delay := roleHoldDelay(held.attempts)
	if !held.atBound && held.pastBound(f.cfg.now().Add(delay)) {
		f.keepHeld(f.handlerCtx, item, held, roleKeptPastHoldBound, cause, time.Time{})
		return
	}
	level := slog.LevelDebug
	if !held.errorLogged {
		level, held.errorLogged = slog.LevelError, true
	}
	attrs := []slog.Attr{
		slog.Int("attempt", held.attempts),
		slog.Duration("next_attempt_in", delay),
		slog.String("error", cause.Error()),
	}
	if errors.Is(cause, bus.ErrWindowEndedBeforePublish) {
		attrs = append(attrs, slog.Bool("window_ended_before_publish", true))
	}
	f.cfg.logger.DeliveryLog(level, roleHeldLine, holder, item.Topic, item.EventID, roleHeldDeliveryStatus, attrs...)
	go func() {
		timer := f.cfg.clk().NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C():
		case <-f.stopCtx.Done():
		}
		// A stop that came with the timer still wins: park the message for settlement under the
		// stop rule, which ends it forwarded, kept, or with its ERROR line and count.
		select {
		case <-f.stopCtx.Done():
			f.keepWhenTheLaneHasDrained(item, holder, held, cause)
		default:
			if held.atBound || held.pastBound(f.cfg.now()) {
				f.keepHeld(f.handlerCtx, item, held, roleKeptPastHoldBound, cause, time.Time{})
				return
			}
			deliverRoleMessage(f.stopCtx, f.cfg, item, held)
		}
	}()
}

// keepWhenTheLaneHasDrained parks a held message until the lane's own client has drained
// (keepHeldNow), logging roleParkedLine with holder when one was resolved. Within the stop's
// deadline (roleForwarder.keepBy), the message then ends forwarded, kept under roleKeptAtShutdown,
// or under the stop rule with its ERROR line and count. The handler keeps each message the
// subscription still holds while the drain runs, on the same main connection: a held message
// that kept at the stop instead would spend the window those need.
func (f *roleForwarder) keepWhenTheLaneHasDrained(item contracts.Envelope, holder string, held roleHeld, cause error) {
	f.cfg.logger.DeliveryLog(slog.LevelInfo, roleParkedLine, holder, item.Topic, item.EventID, roleHeldDeliveryStatus,
		slog.Int("attempts", held.attempts))
	go func() {
		<-f.keepNow
		f.keepHeld(context.Background(), item, held, roleKeptAtShutdown, cause, f.keepBy)
	}()
}

// roleHoldDelay is the wait before a held message's next delivery attempt, after attempts holds:
// roleHoldFirst, doubled for each hold after the first, at most roleHoldMax.
func roleHoldDelay(attempts int) time.Duration {
	return kvwatch.Backoff{First: roleHoldFirst, Max: roleHoldMax}.Wait(attempts - 1)
}

// roleKeepRefusedLine is the WARN line of a role message the lane stopped holding, or took after
// the listener stopped, whose keep a rule refused (keepFailureHolds), and of a held message whose
// pending keep a rule refused when it was made again (resumePendingKeep): it is given up as
// delivery_failed, with the exception that tells its sender where no copy of it may stand.
const roleKeepRefusedLine = "listener role message refused by its keep"

// keepRefusedOutcome is the end of a held message whose keep a rule refused: roleKeepRefusedLine
// at WARN with attrs, counted failed, with the delivery_failed exception that endRefused withholds
// while a copy of the message may stand.
func keepRefusedOutcome(item contracts.Envelope, attrs []slog.Attr) deliveryOutcome {
	return deliveryOutcome{
		metricStatus: "failed",
		log: func(logger *logging.Logger) {
			logger.DeliveryLog(slog.LevelWarn, roleKeepRefusedLine, "", item.Topic, item.EventID, "failed", attrs...)
		},
		exceptionReason: "delivery_failed",
	}
}

// resumePendingKeep is the attempt of a held message a keep of which is pending
// (roleHeld.keepPendingMsgID), made before any resolution or forward (deliverRoleMessage): that keep
// again, under its own message id (keepRoleLaneMessageFrom). A copy it reads standing, or stores
// now, is the message's keep, and one that has ended already was its delivery: either ends the
// message. A failure that holds holds it again, with the id it leaves pending, and a refusal under
// a rule ends it as keepHeld ends one, with no exception while a copy may stand (endRefused).
func (f *roleForwarder) resumePendingKeep(ctx context.Context, item contracts.Envelope, held roleHeld) {
	role, _ := roleOfLaneTopic(item.Topic)
	err := keepRoleLaneMessageFrom(ctx, f.cfg, role, item, held.keepPendingReason, "", held.keepPendingMsgID, f.resolutionKeepLevel(held))
	switch {
	case err == nil:
		f.releaseHeld(held)
	case keepFailureHolds(err):
		held.keepAnswered(err)
		f.hold(item, "", held, err)
	default:
		f.endRefused(item, held, err, keepRefusedOutcome(item, []slog.Attr{slog.String("reason", string(held.keepPendingReason)),
			slog.Int("attempts", held.attempts), slog.String("error", err.Error())}))
		f.releaseHeld(held)
	}
}

// keepHeld is a held message's end when the lane stops holding it - the listener stops
// (roleKeptAtShutdown), or it reached roleHoldBound (roleKeptPastHoldBound, with cause, the failure
// that would have held it once more) - and the end of a message the lane takes once the listener
// stopped. Its slot is freed when it holds one and the message ends. by is the deadline the whole
// end runs under, on the listener's clock: the stop's (keepHeldNow) for a message parked at the
// stop, so its end, its own line included, comes before the drain's wait does; zero for every other
// end, each of whose steps takes its own window.
//
// A message a forward of which may already be stored (roleHeld.pinned) makes that forward once more
// first (forwardPinnedOnceMore), and is kept only once that forward's copy is withdrawn, which
// drops the pin: no path keeps a message, or forwards it to another holder, while the outcome of
// its last forward is unknown. A forward once more that ended the message ends it. One that leaves
// the outcome unknown again - an answer that settles nothing, a read of the pinned holder's record
// that failed, a stop that leaves no time for a forward, a
// hold bound already passed, or a duplicate window that would end before it - makes no keep: at
// the stop the message ends under the stop rule as stop_unknown (endUnderTheStopRule), with that
// forward's line, and otherwise it stays held at the bound (hold, roleHeld.atBound).
//
// Every other message is kept once on its role's kept lane (keepRoleLaneMessage), which the role's
// next live holder is handed by a handover of any listener; one a keep of which is pending
// (roleHeld.keepPendingMsgID) makes that keep again in place of a new one, under its own message
// id, whose copy read standing or ended ends the message. A message the stop can keep nowhere -
// its keep failed on NATS or ran out of by, or it is a message the lane held, or a forward of
// which the stream stored, whose keep a rule refused - ends under the stop rule
// (endUnderTheStopRule): one ERROR line and one count, and delivery_failed only where every
// answer it had proves no copy was stored; its keep's failure line is at DEBUG, so that line is the
// one ERROR of its end. Every other keep a rule refuses (keepFailureHolds: a role token no claim
// can name, a refused envelope, a denied subject, a stream that refuses the message itself) gives
// the message up as failed, as the lane gives up a message a rule refuses anywhere: a message the
// lane takes once the listener stopped, and one at its hold bound. It publishes delivery_failed
// only where no earlier answer left a stored copy of it possible (roleHeld.copyPossible). A keep at
// the hold bound that fails on NATS stored nothing the listener knows of and no rule ended it, so
// the message is held again for that keep (hold, roleHeld.atBound): after the hold's wait the keep
// is made again, and no forward, until it stores the message, a rule refuses it, or the listener
// stops and the stop rule ends it. Its keep's failure line is at DEBUG and the hold's line logs the
// message's one ERROR.
func (f *roleForwarder) keepHeld(ctx context.Context, item contracts.Envelope, held roleHeld, reason roleKeepReason, cause error, by time.Time) {
	if !by.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = f.cfg.clk().WithDeadline(ctx, by)
		defer cancel()
	}
	// The lane reads a message's role by the one rule the relay and a takeover pass read it by.
	role, _ := roleOfLaneTopic(item.Topic)
	if held.pinned != "" {
		switch end, attrs, unknown := f.forwardPinnedOnceMore(ctx, item, held, reason, by); end {
		case pinnedEnded:
			f.releaseHeld(held)
			return
		case pinnedUnknown:
			held.frameUnsettled = held.frameUnsettled || errors.Is(unknown, errStoredWithdrawalUnsettled)
			if reason == roleKeptAtShutdown {
				f.endUnderTheStopRule(item, held, unknown, attrs)
				f.releaseHeld(held)
				return
			}
			held.atBound = true
			f.hold(item, held.pinned, held, unknown)
			return
		}
		held.unpin()
	}
	// A message the lane held that the stop cannot keep ends under the stop rule whatever its keep
	// met, with the rule's line as its one ERROR.
	stopRuleEnds := reason == roleKeptAtShutdown && (held.attempts > 0 || held.mayBeStored)
	failed := laneKeepFailure
	if stopRuleEnds {
		failed = laneKeepFailureEndedAtError
	}
	err := keepRoleLaneMessageFrom(ctx, f.cfg, role, item, reason, "", held.keepPendingMsgID, failed)
	if err == nil {
		f.releaseHeld(held)
		return
	}
	attrs := []slog.Attr{slog.String("reason", string(reason)), slog.Int("attempts", held.attempts), slog.String("error", err.Error())}
	if cause != nil {
		attrs = append(attrs, slog.String("last_attempt_error", cause.Error()))
	}
	switch {
	case reason == roleKeptAtShutdown && (keepFailureHolds(err) || stopRuleEnds):
		f.endUnderTheStopRule(item, held, err, attrs)
		f.releaseHeld(held)
	case !keepFailureHolds(err):
		f.endRefused(item, held, err, keepRefusedOutcome(item, attrs))
		f.releaseHeld(held)
	default:
		held.keepAnswered(err)
		held.atBound = true
		f.hold(item, held.pinned, held, err)
	}
}

// pinnedEnd is what a pinned message's forward once more at its end (forwardPinnedOnceMore) left of
// it.
type pinnedEnd int

const (
	// pinnedEnded: the forward ended the message - its copy is the message's delivery, or a rule
	// refused it (roleForwarder.endForward).
	pinnedEnded pinnedEnd = iota
	// pinnedWithdrawn: its copy was withdrawn first, so no takeover copy of it can follow and the
	// keep, whose handover reaches the role's holder, is the message's only copy.
	pinnedWithdrawn
	// pinnedUnknown: whether a copy of it stands is still unknown.
	pinnedUnknown
)

// These errors explain why a pinned message's end made no forward once more
// (forwardPinnedOnceMore): each leaves the outcome of the forward that set the pin unknown.
var (
	errStopLeftNoForward   = errors.New("the stop left too little time for a forward once more")
	errPastDuplicateWindow = errors.New("the stream's duplicate window for the message would end before a forward once more")
)

// forwardPinnedOnceMore makes a pinned message's forward once more at its end (keepHeld), and
// reports what that left of the message. The forward goes to the pinned holder under the same
// Nats-Msg-Id once that holder's session record has been read (pinnedHolderStands), standing or
// gone, while the forward still ends inside the stream's duplicate window counted from when the
// lane took the message (roleHeld.pastDuplicateWindow), so it is the first forward's duplicate if
// that was stored. The hold bound itself allows one final pinned forward; strictly past it no
// forward starts, even when the holder read began before it. The forward carries the resolution
// of the forward that set the pin (roleHeld.resolvedAt), and its acknowledgement, a duplicate's
// included, is judged as every forward's is (judgeStoredForward):
// a copy that is the message's delivery ends it forwarded, and a withdrawn one, which no takeover
// copy can follow, leaves the message to the keep, whose handover reaches the role's holder, as
// the only copy. A refusal under a rule ends the message as a later refusal of a message whose
// copy may be stored ends (endForward). Under the stop's deadline by the read, the forward and
// its judgement share the part of by's time reforwardShare leaves before the end's own line, on
// the listener's clock, each step ending by that part's end, and none is made when that part
// cannot fit a forward. Every other way leaves the outcome unknown, returned as its cause with the
// attributes of the message's end line: why no forward was made where none was (no_forward), and
// whether the pinned holder's record stands. A pinned holder whose record could not be read gets
// no forward.
func (f *roleForwarder) forwardPinnedOnceMore(ctx context.Context, item contracts.Envelope, held roleHeld, reason roleKeepReason, by time.Time) (pinnedEnd, []slog.Attr, error) {
	attrs := []slog.Attr{slog.String("reason", string(reason)), slog.Int("attempts", held.attempts)}
	share, cancel, shareEnds, fits := reforwardShare(ctx, f.cfg.clk(), by)
	defer cancel()
	// Inside the stop's share a forward waits at most what is left of the share on the listener's
	// clock: a fake clock's share context reports no deadline for forwardWindow to read.
	shareWindow := func() time.Duration {
		if shareEnds.IsZero() {
			return forwardWindow(share, f.cfg.client)
		}
		return min(cmp.Or(f.cfg.client.RequestWait(), roleForwardTimeout), shareEnds.Sub(f.cfg.clk().Now()))
	}
	var stands bool
	var err error
	switch {
	case !fits:
		err = errStopLeftNoForward
	case held.pastDuplicateWindow(f.cfg.now(), shareWindow()):
		err = errPastDuplicateWindow
	default:
		stands, err = pinnedHolderStands(share, f.cfg, held.pinned)
	}
	// The holder read can block across the bound. Equality still allows the final pinned attempt.
	if err == nil && held.pastBoundStrictly(f.cfg.now()) {
		err = errPastHoldBound
	}
	if err == nil {
		forward := held.pinnedForward(item)
		subject := contracts.LegacyAgentSubject(held.pinned)
		window := shareWindow()
		var ack bus.StoredAck
		ack, err = f.cfg.forwardAndWait(share, subject, forward.forwarded(), forward.msgID(subject), window, bus.Keep{}, f.cfg.holdBoundOf(held))
		switch {
		case err == nil:
			var verdict storedVerdict
			if verdict, err = judgeStoredForward(share, f.cfg, forward, ack, !stands); err == nil {
				if verdict == storedWithdrawn {
					return pinnedWithdrawn, nil, nil
				}
				finishRoleForward(f.cfg, forward, nil)
				return pinnedEnded, nil, nil
			}
		case roleForwardEnded(share, f.cfg.readStreamCaptures, subject, err, window):
			f.endForward(forward, err)
			return pinnedEnded, nil, nil
		}
	}
	if errors.Is(err, errStopLeftNoForward) || errors.Is(err, errPastHoldBound) || errors.Is(err, errPastDuplicateWindow) {
		attrs = append(attrs, slog.String("no_forward", err.Error()))
	}
	attrs = append(attrs, slog.Bool("pinned_holder_stands", stands), slog.String("error", err.Error()))
	return pinnedUnknown, attrs, err
}

// settleBeforeTheDrop makes a pinned message's forward once more to its pinned holder, whose
// session has no record any more, before the pin drops and the message's holder is resolved again
// (deliverRoleMessage), and reports whether the message goes on to that resolution. The forward
// goes under the same Nats-Msg-Id to the pinned holder's subject, within ctx and the lane's forward
// window, so the stream answers it as the duplicate of a copy the first forward stored, or stores
// the one copy a forward to that holder leaves, and its acknowledgement is judged as every
// forward's is (judgeStoredForward): a copy a takeover copies to the role's holder is the
// message's delivery, which ends it forwarded with no forward to another holder; a withdrawn one
// sends the message on to the resolution, whose forward or keep is then its only copy. A refusal
// under a rule (roleForwardEnded) proves nothing of the first forward's copy, so the message ends
// as a later refusal of a message whose copy may be stored ends (endForward) rather than go to
// another holder. Any other outcome leaves it unknown - a claim that still names the pinned holder
// among them (errPinnedHolderClaims) - so the message is held again, pin and all (hold), and no
// forward goes to another holder while the last one's outcome is unknown. The holder read in
// deliverRoleMessage can cross the hold bound too: a forward that would start strictly past it
// is refused and the message stays held at its bound. A forward's answer is recorded on the
// message held again (roleHeld.forwardAnswered; roleHeld.mayBeStored for a copy the stream stored).
func (f *roleForwarder) settleBeforeTheDrop(ctx context.Context, item contracts.Envelope, held roleHeld) bool {
	if held.pastBoundStrictly(f.cfg.now()) {
		held.atBound = true
		f.hold(item, held.pinned, held, errPastHoldBound)
		return false
	}
	forward := held.pinnedForward(item)
	subject := contracts.LegacyAgentSubject(held.pinned)
	ack, err := f.cfg.forwardAndWait(ctx, subject, forward.forwarded(), forward.msgID(subject), listenerLaneForwardTimeout, bus.Keep{}, f.cfg.holdBoundOf(held))
	if err != nil {
		if roleForwardEnded(ctx, f.cfg.readStreamCaptures, subject, err, f.streamReadWindow()) {
			f.endForward(forward, err)
			f.releaseHeld(held)
			return false
		}
		held.forwardAnswered(err)
		f.hold(item, held.pinned, held, err)
		return false
	}
	verdict, err := judgeStoredForward(ctx, f.cfg, forward, ack, true)
	switch {
	case err != nil:
		held.mayBeStored = true
		held.frameUnsettled = held.frameUnsettled || errors.Is(err, errStoredWithdrawalUnsettled)
		f.hold(item, held.pinned, held, err)
		return false
	case verdict == storedDelivered:
		finishRoleForward(f.cfg, forward, nil)
		f.releaseHeld(held)
		return false
	}
	return true
}

// reforwardShare is the part of the stop's deadline by a pinned message's forward once more may
// take at its end (forwardPinnedOnceMore), on clk, the listener's clock: what is left before by
// less the keep's share, which is half of it and at most roleKeepPublishWindow, so a keep after a
// forward once more whose copy was withdrawn still has time to store the message. It returns the
// part's end with it, which a fake clock's context keeps to itself (clock.WithShownTimeout), and
// reports false, and no forward once more is made, when that part is shorter than
// roleStopForwardMin. A zero by - every end but the stop's - shares nothing: the read and the
// forward take their own windows.
func reforwardShare(ctx context.Context, clk clock.Clock, by time.Time) (context.Context, context.CancelFunc, time.Time, bool) {
	if by.IsZero() {
		return ctx, func() {}, time.Time{}, true
	}
	now := clk.Now()
	left := by.Sub(now)
	share := left - min(roleKeepPublishWindow, left/2)
	if share < roleStopForwardMin {
		return ctx, func() {}, time.Time{}, false
	}
	shared, cancel := clock.WithShownTimeout(clk, ctx, share)
	return shared, cancel, now.Add(share), true
}

// stopHolding ends the forwarder's further delivery attempts: no slot is given out from now on, a
// message the lane's handler takes from now on, or is waiting for a slot for, is kept on its
// role's kept lane at once (keepHeld), a message the lane holds parks until keepHeldNow, and a
// delivery off the lane's handler (a held message's retry, a queued forward resolved again) that is
// running has the NATS step it is in cut (stopCtx), so it holds and parks too. It runs once however
// often it is called.
func (f *roleForwarder) stopHolding() {
	f.cancelStop(errRoleLaneStopped)
}

// errRoleLaneStopped is the cause of the role lane's stop context (roleForwarder.stopCtx): a step
// the stop cut reads it with context.Cause, which tells that cut from the step's own window ending.
var errRoleLaneStopped = errors.New("the role lane stopped")

// keepHeldNow keeps every message parked by the stop, and every one parked after it
// (keepWhenTheLaneHasDrained), and returns when the drain's wait for them ends: roleStopWait from
// now on the listener's clock (listenerDeliveryHandlerConfig.clk), which is the wall clock in
// production. Each of those ends runs under one deadline, keepBy, roleStopLineReserve before that,
// so every step of it - a pinned message's read and forward once more, then its keep - ends in
// time for its own line before the wait does (keepHeld). The shutdown runs it once the lane's own
// client has drained, so the handler's keeps of the messages the subscription still held are
// already made: both sets of keeps go over the main connection, and a listener holding its bound
// has up to roleForwardWaitLimit held messages against a handful the handler still holds. It runs
// once however often it is called, each call returning the same end, and a forwarder no shutdown
// drains keeps nothing.
func (f *roleForwarder) keepHeldNow() time.Time {
	f.keepNowOnce.Do(func() {
		clk := f.cfg.clk()
		f.keepBy = clk.Now().Add(roleStopWait - roleStopLineReserve)
		clk.AfterFunc(roleStopWait-roleStopLineReserve, f.cancelHandler)
		close(f.keepNow)
	})
	return f.keepBy.Add(roleStopLineReserve)
}

// outstanding is how many role messages are queued, waiting for their outcome, or held for another
// delivery attempt.
func (f *roleForwarder) outstanding() int {
	return len(f.slots)
}

// wait waits, within ctx, for every message handed over to end. The shutdown runs it once the
// forwarder stopped holding (stopHolding), the role lane drained, and the held messages were
// released to keep (keepHeldNow), so no message takes a slot meanwhile and every held one is being
// kept, and before the main client drains, since the forwards, the keeps and their exceptions are
// published through it. It reports whether all ended.
func (f *roleForwarder) wait(ctx context.Context) bool {
	return f.pending.wait(ctx)
}

// startRoleForward is forwardRole over client: every forward is stored-only
// (bus.Client.StartRequestStoredWithin), so it counts as delivered once the stream acknowledges
// storing it. No session holds a core subscription any more, so no holder answers a receipt: the
// stream's copy on the holder's agent subject is how the forward reaches it, from its session
// consumer, with acknowledgement and redelivery (roleForwardCopyDelivery). msgID is the forward's
// Nats-Msg-Id when it is not empty, which is what keeps the stream to one copy per message and
// holder however many attempts a send makes (roleForward.msgID).
// A positive keep time writes the frame's keep headers, which a takeover copies.
//
// Each forward's window, timeout from the call, is armed on clk, and the publish, its
// confirmation and the read of the stream's acknowledgement all end with it: the real clock in
// production (main passes clock.Real()), and a clock a test holds, on which no loaded machine
// ends the window.
//
// The wait answers a clustered stream's refusal of the forward as still in process under an
// earlier forward under msgID through publishPastInProcess, inside the forward's own window: it
// sends the forward again until the stream acknowledges it as that earlier forward's duplicate,
// so every caller - a role send, a role-lane delivery and a kept-lane walk - takes that refusal
// one way, as one forward, and none counts it a forward that failed. The pause between those sends
// is waited on the real clock (clock.Real), whatever clk is: it delays a send and decides nothing,
// and a forward whose window a test holds on a fake clock is still sent again between the stream's
// refusals until the test ends it.
//
// bound limits each native start on the application clock, after the window is built and again
// before a send after an in-process answer. A start at the bound itself is allowed.
//
// ctx bounds the forward with its timeout: the publish, the wait for the stream's acknowledgement
// and every send again for the refusal above take it, so a cancel of ctx ends the forward where it
// is (the role lane's stop, roleForwarder.stopCtx). The wait still releases the reply subscription
// of each forward it was handed.
func startRoleForward(client *bus.Client, clk clock.Timeouts) roleForwardStart {
	return func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep, bound holdBound) (func() (bus.StoredAck, error), error) {
		window, cancel := clock.WithShownTimeout(clk, ctx, timeout)
		if bound.passed() {
			cancel()
			return nil, fmt.Errorf("%w: %w", bus.ErrNotSent, errPastHoldBound)
		}
		forward, err := client.StartRequestStoredWithin(window, subject, item, msgID, keep)
		if err != nil {
			cancel()
			return nil, err
		}
		return func() (bus.StoredAck, error) {
			defer cancel()
			return publishPastInProcess(window, clock.Real(), func() (bus.StoredAck, error) {
				if forward == nil {
					if bound.passed() {
						return bus.StoredAck{}, errPastHoldBound
					}
					var err error
					if forward, err = client.StartRequestStoredWithin(window, subject, item, msgID, keep); err != nil {
						return bus.StoredAck{}, err
					}
				}
				// Every forward StartRequestStoredWithin returned is waited for, which releases
				// its reply subscription, and the next send is a forward of its own.
				ack, err := forward.Wait()
				forward = nil
				return ack, err
			})
		}, nil
	}
}

// roleForwardStart publishes a frame and returns its acknowledgement wait.
type roleForwardStart func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep, bound holdBound) (func() (bus.StoredAck, error), error)

// roleLane is the listener's role lane at shutdown: its own client (bus.ConnectRoleLane), the
// forwards its handler hands over, and stopWatch, which ends watchRoleLaneSlowConsumers. An edge
// listener subscribes no role lane, so its roleLane holds the forwards alone.
type roleLane struct {
	client    *bus.Client
	forwards  *roleForwarder
	stopWatch func()
}

// roleLaneUndrainedLine is the ERROR line of accepted role messages left untaken in the lane's
// owned channel and FIFO when its drain reaches its terminal cut (bus.RoleLaneDrain.Untaken,
// excluding any worker-owned running callback). It is the stop rule's one line for them, giving
// their exact memoized count, and the delivery outcome counter counts roleStopUntakenStatus by
// that count, with no exception (roleLane.drain).
const roleLaneUndrainedLine = "role lane drain ended before its handler finished the role messages it holds; those not taken are lost"

// startRoleLane opens the listener's role lane: a core-NATS queue subscription on a connection of
// its own with finite pending limits (bus.RoleLanePendingMsgs, bus.RoleLanePendingBytes;
// bus.ConnectRoleLane), in the queue group every listener shares, or this machine's group on a hub
// whose grant predates it, whose messages handler takes. During a rolling deploy the task being
// replaced is a member too, and NATS hands each role message to one member of a group, so opening
// the lane before the durable binds forwards no message twice. It counts the lane's slow-consumer
// errors on met and watches them (watchRoleLaneSlowConsumers) until the lane's drain.
//
// It is a connect of the listener's start (natsStart): behind a hub whose servers reload a new
// nkey one at a time, the main client can get in through the one server that has reloaded while
// the lane's connect meets one that has not, so it waits out a refusal of the credential under
// the start's bound (natsStart.options), which /healthz reports while it lasts and forgets once the
// lane's connect gets in (natsStart.admitted), before its subscribe and flush. A failure still ends
// the start, as main ends it, and names the credential only when the connect did not get in.
//
// An edge listener (edge) opens none: its grant subscribes no role lane (natsgrant.Edge), so it
// takes no share of any project's role messages. A shared listener resolves a role's holder, an
// edge session's among them, and forwards the message to the holder's agent subject, which the
// holder's session consumer delivers. Its lane holds the forwards alone.
func startRoleLane(cfg config.Service, edge *edgeGrant, handler nats.MsgHandler, forwards *roleForwarder, met *metrics.Registry, logger *logging.Logger, start *natsStart) (roleLane, error) {
	if edge != nil {
		logger.Info("role lane not subscribed: an edge listener takes no role message; a shared listener forwards each to its holder's agent subject")
		return roleLane{forwards: forwards}, nil
	}
	refusals := met.NewCounter("envoy_role_lane_queue_refused_total", "Exact owned role-queue refusals, separate from native slow-consumer incidents and stop_untaken")
	var enter, leave func()
	if forwards != nil {
		enter, leave = forwards.pending.Add, forwards.pending.Done
	}
	options := append(start.options(), bus.WithRoleLaneCallbacks(enter, leave, roleLaneRefusal(logger, refusals)))
	client, queue, err := bus.ConnectRoleLane(cfg.NATSURLs, cfg.MachineID, handler, options...)
	if err != nil {
		return roleLane{}, err
	}
	logger.Info("role lane subscribed", slog.String("subject", contracts.RoleTopicPrefix+">"), slog.String("queue", queue))
	met.NewGaugeFunc("envoy_role_lane_slow_consumers", "Pre-cut native role-channel slow-consumer episodes; frozen at the terminal cut", func() int64 {
		return int64(client.SlowConsumers())
	})
	watchCtx, stopWatch := context.WithCancel(context.Background())
	go watchRoleLaneSlowConsumers(watchCtx, client, logger, roleLaneSlowConsumerInterval)
	return roleLane{client: client, forwards: forwards, stopWatch: stopWatch}, nil
}

// drain waits only for the local CountReady barrier before reporting untaken work
// and releasing parked keeps. Native cleanup may still be blocked. The outer
// callback owns its message through leave, so it never enters the aggregate and
// its own keep survives until keepBy. An edge lane has no measured queue.
func (l roleLane) drain(logger *logging.Logger, timeout time.Duration) {
	if l.stopWatch != nil {
		l.stopWatch()
	}
	l.forwards.stopHolding()
	if l.client != nil {
		drain := l.client.BeginRoleLaneDrain(timeout)
		<-drain.CountReady
		if drain.ReportOnce() {
			untaken, measured := drain.Untaken()
			if measured && untaken > 0 {
				logger.Error(roleLaneUndrainedLine, slog.Int("pending", untaken), slog.String("delivery_status", roleStopUntakenStatus))
				l.forwards.cfg.messagesDelivered.Add(int64(untaken), [2]string{"delivery_status", roleStopUntakenStatus})
			} else if err := drain.Err(); err != nil {
				logger.Warn("role lane drain error", slog.String("error", err.Error()))
			}
		}
	}
	ctx, cancel := l.forwards.cfg.clk().WithDeadline(context.Background(), l.forwards.keepHeldNow())
	defer cancel()
	if !l.forwards.wait(ctx) {
		logger.Warn("role forwards still waiting at shutdown", slog.Int("outstanding", l.forwards.outstanding()))
	}
}

// watchRoleLaneSlowConsumers reports pre-cut native slow-consumer episodes.
// Owned FIFO refusals have their own exact counter and identifying ERROR.
func watchRoleLaneSlowConsumers(ctx context.Context, lane *bus.Client, logger *logging.Logger, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	var seen uint64
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if count := lane.SlowConsumers(); count != seen {
			logger.Warn("role lane slow consumers", slog.Uint64("total", count), slog.Uint64("new", count-seen))
			seen = count
		}
	}
}

const roleLaneQueueRefusedLine = "role lane refused a message beyond its owned queue limit"

func roleLaneRefusal(logger *logging.Logger, counter *metrics.Counter) func(*nats.Msg, string) {
	return func(msg *nats.Msg, limit string) {
		counter.Inc([2]string{"limit", limit})
		var item contracts.Envelope
		err := decodeStoredEnvelope(msg.Data, &item)
		attrs := []slog.Attr{slog.String("event_id", item.EventID), slog.String("message_id", item.DedupeKey),
			slog.String("topic", item.Topic), slog.String("limit", limit)}
		if err != nil {
			attrs = append(attrs, slog.String("decode_error", err.Error()))
		}
		logger.Error(roleLaneQueueRefusedLine, attrs...)
	}
}
