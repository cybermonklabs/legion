package main

// The receive term a relay set serves and the fence each act on a session's consumer follows
// under it (termContext's rule): how the term is set and cleared (setOwned, clearOwned), how long
// a stopped run may still give back what it held (handOverLeft), and what a run does once its
// term is over (pastTerm).

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
)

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
// child of that term's context, and keeps it across each term that replaces another; clearOwned
// ends it, and so does the end of the context of a term that replaced the gained one.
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

// setOwned records term as the receive term of its machine this task serves; clearOwned clears it.
// Gaining one starts the relay of every session the cache holds for this machine, each restarted at
// its ack floor. A term that replaces another, as a lease that joins takes the term over
// (durableReceiver.joinTerm, durableReceiver.adopt), starts and stops nothing, and each relay goes
// on pulling. It keeps the fence each act a relay starts on a session's consumer follows
// (termContext): a term gained makes it, a replace keeps it, and a clear ends it. The consumer
// sweep hears of each gain and loss (sweep), before the loop does, so its next pass after a gain
// waits for the list the loop makes for it; a replace is neither.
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
	if term.ctx.Err() != nil {
		m.eventsMu.Unlock()
		return
	}
	changed := m.followLocked(term)
	m.eventsMu.Unlock()
	if changed {
		m.ownershipMoved(true)
	}
}

// clearOwned clears the receive term this task serves, which stops every relay and ends the fence
// (setOwned). It keeps the term it cleared, which the settle and the hand-back of each run it stops
// are held to (handOverLeft), with handedOver as that term's hand-over bound where it names one:
// the standby decision of a pod that received without a lease names the successor's settle wait
// counted from the decision (lease.handOverWait, durableReceiver.joinTerm), which its term, one no
// lease bounds, has none of; a term's end names none and keeps the term's own
// (durableReceiver.end). A term whose context has ended keeps its own bound, as setOwned takes no
// such term in its place. A clear of relays that serve no term keeps the term cleared last.
func (m *sessionRelays) clearOwned(handedOver func() time.Duration) {
	if m == nil {
		return
	}
	m.eventsMu.Lock()
	switch {
	case m.term != nil && handedOver != nil && m.term.ctx.Err() == nil:
		cleared := *m.term
		cleared.handedOver = handedOver
		m.cleared = &cleared
	case m.term != nil:
		m.cleared = m.term
	}
	changed := m.followLocked(nil)
	m.eventsMu.Unlock()
	if changed {
		m.ownershipMoved(false)
	}
}

// followLocked sets term as the term this task serves, nil for none, and its fence
// (fenceLocked), under eventsMu, and reports whether that gained or lost the relays a term.
func (m *sessionRelays) followLocked(term *relayTerm) bool {
	m.term = term
	m.fenceLocked(term)
	owned := term != nil
	return m.owned.Swap(owned) != owned
}

// ownershipMoved tells the consumer sweep and the relay loop that the relays gained a term (owned)
// or lost the one they served (setOwned, clearOwned).
func (m *sessionRelays) ownershipMoved(owned bool) {
	if owned {
		m.sweep.termGained()
	} else {
		m.delivery.registrations.clear()
		m.sweep.termLost()
	}
	m.logger.Info("session relays follow the receive term", slog.Bool("relaying", owned))
	m.eventsMu.Lock()
	m.ownershipChanged = true
	m.eventsMu.Unlock()
	m.signal()
}

// fenceLocked makes the fence follow term, nil for none, under eventsMu (setOwned, clearOwned): a
// clear ends it, a term gained makes a new one, a child of that term's context, and a term that
// replaces another keeps it, and the end of the new term's context ends it too. A fence whose
// term's context ended with no clear after it is not kept: the next term is a gain.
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

// termFence holds an act on a session's consumer to a receive term: it answers ctx bounded by the
// term and true, or false and no context once the term is over or its loss deadline has passed
// (sessionRelays.termContext, whose doc has the rule). A nil fence is an act no term bounds
// (hold): the claim route's takeover passes and an edge listener's retry by name.
type termFence func(context.Context) (context.Context, context.CancelFunc, bool)

// hold is f(ctx), or, for a nil fence, ctx itself with a stop that does nothing and true.
func (f termFence) hold(ctx context.Context) (context.Context, context.CancelFunc, bool) {
	if f == nil {
		return ctx, func() {}, true
	}
	return f(ctx)
}

// cutByTerm reports whether err, the answer of a call made on termCtx, the context a termFence
// held parent to, is the term's end rather than the call's own failure: termCtx has ended while
// parent lives on.
func cutByTerm(err error, termCtx, parent context.Context) bool {
	return err != nil && termCtx.Err() != nil && parent.Err() == nil
}

// termContext is ctx bounded by the receive term this task serves (setOwned), for a restart of a
// session's consumer and the floor write that follows it (restart, recordLastFloor), for the
// delete of one by the sweep's pass, the session reaper or the retry by name
// (sessionDelivery.tryDelete), for the sweep's delete of a session's retired consumers
// (sessionConsumerSweep.cleanRetired), for each write of the kept-lane sweep's takeover passes
// (takeoverTerm, keptSweepConfig), and for the relay's judgement of a role message it pulled,
// whose claim read and copy run under it and whose ack or give-back acts on the consumer
// (takeOverFrame).
//
// This is the rule of every act this task starts on a session's consumer under a term - a relay's
// restart, pull, frame publish and judgement of a role message, and the sweep's, the reaper's or
// the retry's delete - which the other docs cite: it ends when ctx does, when the term's fence
// does, or at the lease's loss deadline (lease.UntilLoss), whichever comes first: the deadline as
// it stood at the check for a call this bounds, and as each read of pullBound finds it for a pull
// or a publish. The fence (relayFence) ends when clearOwned clears the term, as a term's end
// clears it (durableReceiver.end) and as the standby decision of a pod that received without a
// lease does (durableReceiver.joinTerm), and when the context of the term it serves ends. A term
// that replaces another keeps the fence, so an act begun under the term a lease takes over goes on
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
// budget (relayRestartCallBudget). The session's progress and nak (onReply) and a hand-over's naks
// (release, bus.SessionPull.Release) follow handOverLeft's bound instead, which the term's end does
// not end: until another pod may act on the consumer. The session's done, which a stopped relay's
// settle waits for (settleStoppedFrames), is acked whatever either bound says (onReply). A
// too-large message's ack (passTooLarge) and the edge's ack or give-back of a withheld event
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

// pullBound is how long a pull of this task's relays may still take messages
// (bus.ConsumerBound): how long its term may still act on a session's consumer (currentTerm). So
// no pull request is sent once the term is cleared, its context or its fence has ended, or the
// lease's loss deadline has passed, and a message that arrives after that is neither forwarded nor
// answered (relayNATS).
func (m *sessionRelays) pullBound() time.Duration {
	_, left := m.currentTerm()
	return left
}

// handOverLeft is how long this task's relays may still nak or extend a frame on a session's
// consumer once a run lost it: pass on the session's progress and nak (onReply), and nak what a
// hand-over gives back (handOver). The term's end ends every other act at once (termContext), and
// a graceful stop's end comes before its relays settle, its term's context already ended by the
// shutdown, so these are held instead to how long it is before another pod may act on the
// consumer: the hand-over bound of the term the relays serve, or of the one clearOwned cleared last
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
// A flush the bound ran out under answers bus.ErrSessionConsumerBound: the hand-back was not
// confirmed while no other pod could act on the consumer.
func (m *sessionRelays) confirmGiveBack() error {
	left := m.handOverLeft()
	if left <= 0 {
		return fmt.Errorf("%w: its hand-over bound ran out before the server confirmed its naks", bus.ErrSessionConsumerBound)
	}
	ctx, cancel := context.WithTimeout(m.handOverCtx, min(left, m.replyReadWait))
	defer cancel()
	err := m.delivery.consumers.Flush(ctx)
	if err != nil && m.handOverLeft() <= 0 {
		return fmt.Errorf("%w: its hand-over bound ran out before the server confirmed its naks: %w", bus.ErrSessionConsumerBound, err)
	}
	return err
}

// pastTerm is the run of sessionID, whose pull is pull, once its term is over, or another pod may
// hold the lease, as its pull or a frame's publish found (relayNATS): nothing more is forwarded,
// and while the pull's connection is connected its inbox is unsubscribed at once, so the server
// hands the pull nothing more. While that connection is not connected it stays subscribed for the
// restart's or the hand-over's detach, as relayNATS leaves a kept pull. The detach waits for its
// drain within the run's context, so the loop's cancel ends that wait too, and the hand-over's
// detach resumes it (bus.SessionPull.Detach). The run waits for the loop to cancel it once the
// term is cleared (stopAll), so its frames settle, the one whose publish the bound refused among
// them (endFrames). It writes one line as it begins, since the wait itself writes nothing and a
// registration's wake does not end it: without the line, a relay that went quiet past its term
// reads like one that stalled. It answers relayEnded once ctx ends, and relayReconnected once this
// task serves a term again, when the run starts again at the ack floor with a new pull and keeps
// this one as a pull that ended (relayNATS's endedByPull).
func (m *sessionRelays) pastTerm(ctx context.Context, sessionID string, pull *bus.SessionPull) relayOutcome {
	m.logger.Info("session relay sends nothing more: its pull or a frame's publish found this pod's receive term over, or another pod may hold the machine's lease; it waits for the term's end or a new term",
		slog.String("session_id", sessionID))
	if pull.Connected() {
		_ = pull.Detach(ctx)
	}
	for m.pullBound() <= 0 {
		if clock.Real().Sleep(ctx, relayTermPoll) != nil {
			return relayEnded
		}
	}
	m.logger.Info("session relay starts again at the ack floor with a new pull: the term its pull was held to ended, and this task serves a term again",
		slog.String("session_id", sessionID))
	return relayReconnected
}
