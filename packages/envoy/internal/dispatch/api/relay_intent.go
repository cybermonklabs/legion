package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire"
)

// The reasons an expired intent records, each naming the bound that applied (model.DeliveryIntent.
// Bound): 24 hours for an intent first tried within them of its write, 72 for any other. A prior
// try may have reached its target even when the relay did not record its answer.
func intentPastBoundText(bound time.Duration) string {
	return fmt.Sprintf("not sent: the relay could not send it within %d hours of its write", int(bound/time.Hour))
}

func intentPastBoundUnpublishedText(bound time.Duration) string {
	return intentPastBoundText(bound) + ", as its event was not published"
}

func intentPastBoundTriedText(bound time.Duration) string {
	return fmt.Sprintf("delivery may already have been delivered; the relay could not settle it within %d hours of its write",
		int(bound/time.Hour))
}

// relayIntent is the one relay of a delivery intent (model.DeliveryIntent, model.RelayFunc)
// committed by any of the delivery writers (comment create, comment edit, a direct post's create,
// broadcast create, the Retry) or adopted by the outbox: one flow for every post kind
// (dispatch://INFRA-7343, plan v9 W4, F-dispatch-server-318), over the attempt's comment
// (commentRelay), which a message-kind intent's post is too: a moved post, the comment of the
// message's id.
//
// The flow: load the post, which settles the intent refused with no send where it is gone; take
// the attempt's claim, and settle with no send an attempt already settled, refused or past its
// bound, or leave one another sender holds live to it; prepare the send under the claim;
// wait for turn, right before the listener send; send; read whether the answer is retried on the
// outbox's back-off (intentShouldRetry); and otherwise hand turn on and settle the attempt and the
// intent on the answer (settleRelayIntent). Every listener call runs with no transaction or
// pooled connection held (envoy_resolve.go).
//
// fence is the outbox's hold on the relay's writes: each write transaction locks the outbox's
// publisher hold as its last statement before its commit, so a process that lost the hold settles
// nothing and its error returns from relayIntent; and the relay calls fence.Answered once the
// listener has answered its send, before the write that records the answer.
//
// It marks its context for the delivery relay's pool (store.OnRelayPool), so every statement of
// this relay - its reads, its claim transactions, its settle and the fence inside that settle -
// runs there rather than on the shared pool the API's requests read through. Under load those
// requests hold every shared connection and grow the pool one dial at a time, and a relay queued
// behind them keeps the request waiting for its outcome waiting (store.relayPoolSize).
//
// The outbox relays several intents of one chain at once, each with its turn (model.SendTurn):
// the relay waits for that turn right before its listener send, with no transaction held, and
// hands it on once the listener answered a send it will not try again, before its settle, so the
// chain's sends go one after another while the rest of each relay overlaps them: its claim, its
// post's load, its resolve and its prepare before its turn, and its settle after it. Every other
// release is the outbox's, once relayIntent returns (relayWithTurn in internal/dispatch/outbox):
// settled with no send of its own (a deleted post, an attempt already settled, a superseded mode,
// a lost claim), the turn is handed on; retried, failed or left to another sender, it stops every
// turn behind it, as the outbox holds the rest of a chain behind a send that did not settle. A
// relay its turn stops puts back what its prepare wrote on the attempt (relayedAttempt.undoStopped)
// and keeps its claim and the intent's first-try stamp, so its next try reaches whom it would
// have reached had it never started.
//
// An intent past its bound settles failed without another send, once the attempt's inspection has
// re-taken its claim. A settled attempt stays as it is, and one another sender holds is left to
// that sender. The relay checks the database clock again after its turn opens, so an intent that
// crosses the bound while waiting is settled too. An attempt that holds an intent of each kind is
// published by the one committed first, whichever of the two the outbox relays
// (relayFirstOfPair).
func (s *server) relayIntent(
	ctx context.Context, intent model.DeliveryIntent, turn *model.SendTurn, fence model.Fence,
) (model.IntentOutcome, error) {
	ctx = store.OnRelayPool(ctx)
	attempt := s.relayedAttemptOf(intent)
	settle := func(in relaySettle) (model.IntentOutcome, error) {
		return s.settleRelayIntent(ctx, intent, attempt, in, fence)
	}

	found, err := attempt.load(ctx)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	if !found {
		return settle(relaySettle{intentState: model.IntentRefused, failure: new(deletedPostDeliveryError)})
	}
	state, err := attempt.inspectAndClaim(ctx)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	switch {
	case state.firstOfPair != "":
		return s.relayFirstOfPair(ctx, intent, state.firstOfPair, turn, fence)
	case state.heldByOther:
		return s.deferHeldIntent(ctx, intent, state.heldUntil, fence)
	case state.done:
		return settle(relaySettle{intentState: state.doneState, failure: state.doneError})
	case state.refuseReason != "":
		failure := state.refuseReason
		return settle(relaySettle{
			claim: state.claim, intentState: model.IntentRefused, attemptState: model.DeliveryStateFailed,
			failure: &failure, updateAttempt: true,
		})
	case intent.GivesUp():
		return s.settlePastBoundIntent(ctx, intent, attempt, state.claim, fence)
	}

	send, instead, err := attempt.prepare(ctx, state.claim)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	if instead != nil {
		return settle(*instead)
	}
	// Wait for this intent's turn on its chain, with no transaction held: each intent before it
	// has handed its turn on. A relay its turn stops puts back what its prepare wrote, so its next
	// try reaches whom it would have reached had it never started: a role's holder at that try,
	// not the holder this one found.
	switch err := turn.Await(ctx); {
	case errors.Is(err, model.ErrSendTurnStopped):
		if undoErr := attempt.undoStopped(ctx); undoErr != nil {
			return model.IntentOutcome{}, undoErr
		}
		return model.IntentOutcome{}, err
	case err != nil:
		return model.IntentOutcome{}, err
	}
	now, err := s.relayNow(ctx)
	if err != nil {
		if undoErr := attempt.undoStopped(ctx); undoErr != nil {
			return model.IntentOutcome{}, undoErr
		}
		return model.IntentOutcome{}, err
	}
	if bound, _ := intent.Bound(firstTry(intent, state.claim.claimedAt), attempt.createdAt()); !now.Before(bound) {
		return s.settlePastBoundIntent(ctx, intent, attempt, state.claim, fence)
	}
	outcome := s.sendResolvedDelivery(ctx, send)
	fence.Answered()

	// Retryable failures use the database's clock to decide whether another try fits the bound.
	if intentMayRetry(outcome) {
		now, err := s.relayNow(ctx)
		if err != nil {
			return model.IntentOutcome{}, err
		}
		if s.intentShouldRetry(intent, attempt.createdAt(), outcome, now) {
			return s.recordIntentRetry(ctx, intent, outcome.failure, fence)
		}
	}

	answer, err := attempt.answer(ctx, outcome)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	if answer.cutoff != nil {
		// The process's exit cut a publish of the answer short: an attempt a reply answered
		// meanwhile is settled as the reply left it, with the receipt the reply owes, and one
		// still pending is left with its intent for a later try (relaySettle.answeredOnly).
		settled, err := settle(relaySettle{claim: answer.claim, updateAttempt: true, answeredOnly: true})
		if err != nil || settled.Settled {
			return settled, err
		}
		return model.IntentOutcome{}, answer.cutoff
	}
	// The send is answered and not tried again: hand the turn on, so the next intent's send goes
	// while this one settles - unless the attempt is another sender's to deliver now
	// (relayAnswer.handOn).
	if answer.handOn {
		turn.Release(true)
	}
	attemptState, failure := deliveryOutcome(answer.outcome.failure, answer.outcome.queued)
	return settle(relaySettle{
		claim:         answer.claim,
		intentState:   intentStateForOutcome(answer.outcome),
		attemptState:  attemptState,
		envelopeID:    answer.outcome.envelopeID,
		duplicate:     answer.outcome.duplicate,
		failure:       failure,
		updateAttempt: true,
		answered:      &answer.answered,
	})
}

// relayFirstOfPair relays intent, whose attempt holds an intent of each kind, the other (firstID)
// committed first: a base message Retry that resumed an attempt release 1 opened, or a release-1
// Retry of a base attempt. A try of the first may already have gone out under its key, and a send
// under the other key falls outside that key's duplicate window, so the session would receive the
// post twice. So the first is relayed in intent's place, under its key and within its bound, and
// intent is relayed after it, which reads the attempt the first settled and settles with that
// outcome. While the first waits out a back-off, intent waits with it.
func (s *server) relayFirstOfPair(
	ctx context.Context, intent model.DeliveryIntent, firstID string, turn *model.SendTurn, fence model.Fence,
) (model.IntentOutcome, error) {
	first, waiting, err := loadPendingIntent(ctx, s.deps.Store.Pool, firstID)
	if errors.Is(err, pgx.ErrNoRows) {
		return s.relayIntent(ctx, intent, turn, fence)
	}
	if err != nil {
		return model.IntentOutcome{}, err
	}
	if waiting {
		return s.deferHeldIntent(ctx, intent, *first.NextAttemptAt, fence)
	}
	outcome, err := s.relayIntent(ctx, first, turn, fence)
	if err != nil || !outcome.Settled {
		return outcome, err
	}
	return s.relayIntent(ctx, intent, turn, fence)
}

// loadPendingIntent reads the pending delivery intent id as the outbox's pass reads an intent it
// hands the relay (intentSelectColumns in internal/dispatch/outbox), its bound on the database's
// clock (PastBound), and whether it waits out a back-off now inside that bound; pgx.ErrNoRows
// where it is settled.
func loadPendingIntent(ctx context.Context, q queryer, id string) (model.DeliveryIntent, bool, error) {
	var intent model.DeliveryIntent
	var waiting bool
	err := q.QueryRow(ctx, `
		select d.id::text, d.post_kind, d.post_id::text, d.target, d.attempt, d.event_id,
		       coalesce(d.event_owner, ''), coalesce(d.event_seq, 0), d.addressee, d.reason, d.delivery, d.connected_only,
		       d.dedupe_id, d.state, d.attempt_count, d.next_attempt_at, d.claimed_at, d.first_tried_at, d.last_error,
		       d.created_at, d.settled_at, bound.past, coalesce(d.next_attempt_at > now(), false) and not bound.past
		from delivery_intents d, lateral (select `+model.IntentBoundSQL("d")+` <= now() as past) bound
		where d.id = $1 and d.state = 'pending'`, id).Scan(
		&intent.ID, &intent.PostKind, &intent.PostID, &intent.Target, &intent.Attempt, &intent.EventID,
		&intent.EventOwner, &intent.EventSeq, &intent.Addressee, &intent.Reason, &intent.Delivery,
		&intent.ConnectedOnly, &intent.DedupeID, &intent.State, &intent.AttemptCount,
		&intent.NextAttemptAt, &intent.ClaimedAt, &intent.FirstTriedAt, &intent.LastError,
		&intent.CreatedAt, &intent.SettledAt, &intent.PastBound, &waiting,
	)
	return intent, waiting, err
}

// relayedAttempt is the attempt one delivery intent settles, as relayIntent drives it: the steps
// that differ by the intent's post kind, each implementation holding what its own steps read for
// the steps after them. commentRelay is the one implementation (comment_deliveries).
type relayedAttempt interface {
	// load reads the attempt's post; found is false where the post is gone.
	load(ctx context.Context) (found bool, err error)
	// inspectAndClaim reads the attempt row and re-takes the relay's claim on it in one short
	// transaction (Decision 1, relayAttemptState).
	inspectAndClaim(ctx context.Context) (relayAttemptState, error)
	// prepare resolves the attempt's route with no transaction held, records under claim what
	// the resolution pins on the attempt, and builds the send. A non-nil instead is the settle the
	// relay makes in place of a send: the claim moved while it resolved, or the attempt may not be
	// sent at all.
	prepare(ctx context.Context, claim attemptClaim) (send resolvedDelivery, instead *relaySettle, err error)
	// undoStopped puts back what prepare wrote on the attempt, once the relay's turn stopped it
	// (model.ErrSendTurnStopped).
	undoStopped(ctx context.Context) error
	// createdAt is the attempt's creation, which the role holder wait counts from
	// (intentShouldRetry).
	createdAt() time.Time
	// answer is what the attempt records of the listener's answer to its send (relayAnswer).
	answer(ctx context.Context, outcome sendOutcome) (relayAnswer, error)
	// post is the attempt's post as the listener names it (keptDeliveryExpired).
	post() listenerwire.DispatchPost
	// ownerEvents are the events whose owners the settle locks before it writes
	// (events.Broker.LockOwners reads an event's owner and nothing else): the post's own receipt,
	// built with an empty attempt, or none for a post that has no owner yet - a carried post to a
	// role that no attempt has brought to a session - whose events no lane orders.
	ownerEvents() []model.Event
	// settleRow writes in on the attempt row in tx, guarded on the row being pending under
	// in.claim or the intent's own claim, and answers the row it wrote; pgx.ErrNoRows where the
	// guard matched no row.
	settleRow(ctx context.Context, tx pgx.Tx, in relaySettle) (settledAttempt, error)
	// readRow reads the attempt row in tx as it stands, and mine: whether it carries claim.
	readRow(ctx context.Context, tx pgx.Tx, claim attemptClaim) (row settledAttempt, mine bool, err error)
}

// relayedAttemptOf is the attempt intent settles: its post's comment's, of every post kind.
func (s *server) relayedAttemptOf(intent model.DeliveryIntent) relayedAttempt {
	return &commentRelay{s: s, intent: intent}
}

// relayAttemptState is what a relay's pre-send inspection of the post and its attempt row found.
type relayAttemptState struct {
	// done is true when the attempt is already settled (by a reply, a delete, or an old sweep),
	// so the intent simply records the attempt's state (doneState) and error (doneError) with no
	// send and no second receipt.
	done      bool
	doneState string
	doneError *string
	// heldByOther is true when another sender currently holds the attempt's claim (claimed_at
	// differs from the intent's): the relay leaves the attempt to that sender and does not send.
	heldByOther bool
	heldUntil   time.Time
	// firstOfPair is the id of the attempt's other pending intent, of the other kind, where it was
	// committed before this one: the relay publishes that one in this one's place
	// (relayFirstOfPair).
	firstOfPair string
	// refuseReason is non-empty when the attempt cannot be sent and must be settled failed with
	// this error text and receipt, and the intent settled refused (post deleted, mention removed,
	// document gone, or superseded by a later delivered mention attempt).
	refuseReason string
	// claim is the renewed claim taken for this send (written to both the attempt row and the
	// intent row).
	claim attemptClaim
}

// relayAnswer is what an attempt records of the listener's answer to its send
// (relayedAttempt.answer): outcome, the answer as the attempt settles on it, which a refusal's own
// words or a queue Dispatch made itself may have replaced; claim, the claim the settle writes
// under; and answered, the session and resolve error the attempt records.
type relayAnswer struct {
	outcome  sendOutcome
	claim    attemptClaim
	answered listenerAnswered
	// handOn is whether the relay hands its turn on before its settle. It is false where the
	// claim was lost before a queue Dispatch would have made itself: that queue reached nobody,
	// and the message is another sender's to deliver now, so handing the turn on would let the
	// next intent's send reach the session before it. Its turn is left to the outbox's release
	// once the relay returns (relayWithTurn in internal/dispatch/outbox), as sent only where the
	// settle settled the intent.
	handOn bool
	// cutoff, where set, is the process's exit cutting short a queue Dispatch made itself
	// (queueForUnknownSession): the stream may hold the copy or may not, so the relay writes no
	// outcome of its own (relaySettle.answeredOnly).
	cutoff error
}

// relaySettle is what settleRelayIntent writes in one fenced transaction.
type relaySettle struct {
	claim        attemptClaim
	intentState  string
	attemptState string
	envelopeID   *string
	duplicate    bool
	failure      *string
	// updateAttempt is false when the attempt row was already settled by another sender, or is
	// gone with its post: only delivery_intents is updated, with no receipt.
	updateAttempt bool
	// answeredOnly writes no outcome of the relay's own: the settle reads the attempt under its
	// owner's lock and settles the intent only where the attempt is no longer pending - a reply
	// answered it while a cut-short publish ran - as that answer left it, with the receipt the
	// reply owes under this relay's claim. An attempt still pending is left with its intent,
	// which a later try resumes under the same key.
	answeredOnly bool
	// answered, set on the settle of a send the listener answered, is the session and, for a
	// mention, the resolve error the attempt records: what the relay's resolution pinned, or the
	// listener's own answer in its place - the session a role publish reached
	// (sendOutcome.reached), and the listener's own session and answer for a send to a redirected
	// session it refused (sendOutcome.refused). Nil keeps the row's.
	answered *listenerAnswered
}

// listenerAnswered is relaySettle.answered: the session an attempt records and, for a mention,
// its resolve error.
type listenerAnswered struct {
	sessionID    *string
	resolveError *string
}

// settledAttempt is an attempt row as a settle wrote or read it (relayedAttempt.settleRow,
// readRow): its state, error and session, whether a reply answered it, its creation, and the
// receipt read off it. reached is whether a write of it records the graph's reached tuple
// (graphstore.QueueReached): every one but a mention's supersede, which records none. unowned is
// that the post still has no owner once the row is written, so the settle appends no receipt
// and records no tuple: a carried post's attempt that reached no session appends no event.
type settledAttempt struct {
	state     string
	error     *string
	replied   bool
	sessionID string
	createdAt time.Time
	receipt   model.Event
	reached   bool
	unowned   bool
}

// settleRelayIntent is the one settle transaction of every relay (F-dispatch-server-318, plan v9
// W4): it locks the post's event owner (events.Broker.LockOwners), writes the attempt row
// (relayedAttempt.settleRow, guarded on state = 'pending' and the claim), updates
// delivery_intents, appends the receipt and graphstore.QueueReached in one WriteBatch, notifies
// dispatch_delivery_settled with the intent's id, locks the outbox's publisher hold (fence) as its
// last statement before the commit, commits, and publishes the receipt on the in-process broker.
// A fence that refuses rolls the whole transaction back, so a process past its hold settles
// nothing; it is taken last because the lock it takes is then held only across the commit, never
// while a write of this transaction waits on a row another sender holds, which would hold up the
// hold's own renewal (lockPublisherHold and inHolderTransaction in internal/dispatch/outbox).
//
// A write whose guard matches no row reads the row as it stands instead (relayedAttempt.readRow):
// one still pending is another sender's after a lapse, and the intent is left pending for that
// sender to finish; one settled settles the intent as it reads, with the receipt a reply owes
// under this relay's claim. A copy the listener kept for a role whose end the outbox has already
// read settles failed rather than queued, read under the owner lock the outbox records that end
// under (keptDeliveryExpired).
//
// When updateAttempt is false, it locks no owner, writes no attempt row and appends no receipt:
// the batch marks delivery_intents settled with intentState and notifies, and the fence and the
// commit follow as they do for every other settle.
//
// A store-writer call site (store/storetest/lockstep/sites.go): LockOwners runs before the
// attempt update, and the receipt append and QueueReached run in one WriteBatch.
func (s *server) settleRelayIntent(
	ctx context.Context, intent model.DeliveryIntent, attempt relayedAttempt, in relaySettle, fence model.Fence,
) (model.IntentOutcome, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var receipt *settledAttempt
	var wrote bool
	intentState, lastError := in.intentState, in.failure
	if in.updateAttempt {
		if err := s.deps.Events.LockOwners(ctx, tx, attempt.ownerEvents()...); err != nil {
			return model.IntentOutcome{}, err
		}
		state, failure, envelopeID, err := keptDeliveryExpired(ctx, tx, attempt.post(), intent.Target, in.attemptState, in.failure, in.envelopeID)
		if err != nil {
			return model.IntentOutcome{}, err
		}
		if state != in.attemptState {
			in.attemptState, in.failure, in.envelopeID = state, failure, envelopeID
			intentState, lastError = model.IntentFailed, failure
		}
		// A settle answeredOnly writes no outcome and goes straight to the read of the row as it
		// stands, as one whose write matched no pending row does.
		row, err := settledAttempt{}, pgx.ErrNoRows
		if !in.answeredOnly {
			row, err = attempt.settleRow(ctx, tx, in)
		}
		switch {
		case err == nil:
			wrote, receipt = true, &row
		case errors.Is(err, pgx.ErrNoRows):
			existing, mine, readErr := attempt.readRow(ctx, tx, in.claim)
			if readErr != nil {
				return model.IntentOutcome{}, readErr
			}
			if existing.state == model.DeliveryStatePending {
				return model.IntentOutcome{}, nil
			}
			intentState, lastError = attemptStateToIntentState(existing.state), existing.error
			if mine && existing.replied {
				receipt = &existing
			}
		default:
			return model.IntentOutcome{}, err
		}
	}
	if receipt != nil && receipt.unowned {
		receipt = nil
	}

	var event model.Event
	if receipt != nil {
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			if err := s.deps.Events.QueueAppend(b, receipt.receipt, func(written model.Event) { event = written }); err != nil {
				return err
			}
			if wrote && receipt.reached {
				if err := graphstore.QueueReached(b, receipt.state, receipt.sessionID, receipt.receipt.Actor, receipt.createdAt, graphstore.LatestEvent); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return model.IntentOutcome{}, err
		}
	}
	// The intent's settle names the receipt the batch above appended (receipt_event_id), whose id
	// that batch's run gives, so it is a batch of its own: the request waiting for this outcome
	// names that receipt among the events its write reached its audience through
	// (awaitRelayOutcome).
	var receiptID *int64
	if receipt != nil {
		receiptID = &event.ID
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		b.Queue("settle delivery intent", settleIntentSQL, intent.ID, intentState, lastError, receiptID)
		b.Queue("notify delivery intent settled", `select pg_notify($1, $2)`,
			model.DeliverySettledChannel, intent.ID)
		return nil
	}); err != nil {
		return model.IntentOutcome{}, err
	}
	if err := fence.Lock(ctx, tx); err != nil {
		return model.IntentOutcome{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return model.IntentOutcome{}, err
	}
	if receipt != nil {
		s.publish(ctx, event)
	}
	return model.IntentOutcome{Settled: true, State: intentState}, nil
}

// keptDeliveryExpired is the state, error and envelope an attempt of post records, given the ones
// its send reported: state, failure and envelopeID as they are, or, when the send reported the
// copy the listener kept for a role (target, "role:" and the role, routeRole) as queued under
// envelopeID and the outbox has already read the listener's notice that that copy ended with no
// session taking it (store.ReadKeptDeliveryExpiry, kept_delivery_expiries), failed, the failure
// that says whether the copy's forward may have reached the role's holder
// (model.KeptDeliveryExpiredError), and no envelope - what the outbox's own settle would have left
// had it found the attempt queued. It reads, in tx, under the post's owner lock, which is what
// orders it against the outbox's record of the notice, and answers any other attempt as reported
// without a read: one that is not queued, names no envelope, or is not to a role. The record names
// the role the attempt targets, so a notice stored for another role's copy is never found for it.
func keptDeliveryExpired(
	ctx context.Context, tx pgx.Tx, post listenerwire.DispatchPost, target, state string, failure, envelopeID *string,
) (string, *string, *string, error) {
	role := routeRole(target)
	if role == "" || state != model.DeliveryStateQueued || envelopeID == nil {
		return state, failure, envelopeID, nil
	}
	forwardUnconfirmed, found, err := store.ReadKeptDeliveryExpiry(ctx, tx,
		store.KeptDeliveryExpiry{EnvelopeID: *envelopeID, Role: role, PostKind: post.Kind, PostID: post.ID})
	if err != nil {
		return "", nil, nil, err
	}
	if !found {
		return state, failure, envelopeID, nil
	}
	expired := model.KeptDeliveryExpiredError(forwardUnconfirmed)
	return model.DeliveryStateFailed, &expired, nil, nil
}

// settleIntentSQL settles one delivery intent: its state, its last error, its settle time and the
// receipt its settle appended, with no further try, guarded on the intent still being pending. $1
// is the intent's id, $2 its state, $3 its last error and $4 the receipt's event id, null where
// the settle appended none. Every settle queues it, whether or not it also writes the attempt row
// and its receipt (settleRelayIntent).
const settleIntentSQL = `
		update delivery_intents
		set state = $2,
		    last_error = $3,
		    settled_at = now(),
		    next_attempt_at = null,
		    receipt_event_id = $4
		where id = $1 and state = 'pending'`

func attemptStateToIntentState(state string) string {
	switch state {
	case model.DeliveryStateSent:
		return model.IntentSent
	case model.DeliveryStateQueued:
		return model.IntentQueued
	default:
		return model.IntentFailed
	}
}

func intentStateForOutcome(outcome sendOutcome) string {
	switch {
	case outcome.failure != "":
		return model.IntentFailed
	case outcome.kept:
		return model.IntentKept
	case outcome.queued:
		return model.IntentQueued
	default:
		return model.IntentSent
	}
}

// intentShouldRetry decides whether a failed relay try of intent should be retried on the
// outbox's back-off rather than settled now, by the outcome table (plan v9 W4):
//   - role_not_kept: retried while the attempt is within roleHolderWait (bus.KeptRoleWindow, 1 h)
//     of attemptCreatedAt;
//   - no live session: retried while the next try (at retry.Delay(intent.AttemptCount+1)) still
//     starts inside the listener take-over window (listenerTakeoverWindow or
//     Deps.ListenerTakeoverWindow), counted from the relay's first try of the intent
//     (intent.FirstTriedAt, null on the first try itself, which starts the window now);
//   - transport failure (unreachable / outage, receipt timeout, maybe_stored, account token):
//     retried while the next try still starts within the intent's bound (model.DeliveryIntent.
//     Bound: 24 h from its commit for an intent first tried within them, else 72 h from the
//     earlier of its commit and its attempt's creation);
//   - any other failure (listener not configured, 403 mode refused, does not advertise, 409 stopped,
//     400, etc.): settled at once.
//
// now is the relay's clock (relayNow): the database's, which wrote first_tried_at and created_at,
// unless a test replaced the server's. It is read for no outcome but those intentMayRetry passes.
func (s *server) intentShouldRetry(
	intent model.DeliveryIntent, attemptCreatedAt time.Time, outcome sendOutcome, now time.Time,
) bool {
	if !intentMayRetry(outcome) {
		return false
	}
	if outcome.roleNotKept {
		return now.Sub(attemptCreatedAt) < roleHolderWait
	}
	nextDelay := retry.Delay(intent.AttemptCount + 1)
	if strings.HasPrefix(outcome.failure, contracts.NoLiveSession) {
		window := cmp.Or(s.deps.ListenerTakeoverWindow, listenerTakeoverWindow)
		firstTried := now
		if intent.FirstTriedAt != nil {
			firstTried = *intent.FirstTriedAt
		}
		return now.Sub(firstTried)+nextDelay <= window
	}
	// Transport failure: unreachable/outage, receipt timeout, maybe_stored, account token.
	bound, _ := intent.Bound(firstTry(intent, now), attemptCreatedAt)
	return !now.Add(nextDelay).After(bound)
}

// firstTry is intent's first try as the relay's bound reads it: the intent's own, or, where the
// intent records none, the moment of the try now running (its claim, which stamped first_tried_at,
// before any wait for its turn), since that try is its first.
func firstTry(intent model.DeliveryIntent, tryAt time.Time) *time.Time {
	if intent.FirstTriedAt != nil {
		return intent.FirstTriedAt
	}
	return &tryAt
}

// intentMayRetry reports whether outcome is one intentShouldRetry may retry: a send the listener
// refused for a role no session holds live, or a failure a try may outlast. Those outcomes need
// a fresh clock read to decide whether another try fits.
func intentMayRetry(outcome sendOutcome) bool {
	return outcome.failure != "" && (outcome.roleNotKept || retryableDeliveryFailure(outcome.failure))
}

// deferHeldIntent wakes the intent pass when the other sender's claim lapses. It does not
// count a try or alter the attempt. The publisher fence keeps a former holder from writing.
func (s *server) deferHeldIntent(
	ctx context.Context, intent model.DeliveryIntent, until time.Time, fence model.Fence,
) (model.IntentOutcome, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `
		update delivery_intents
		set next_attempt_at = least($2, `+model.IntentBoundSQL("delivery_intents")+`)
		where id = $1 and state = 'pending' and (next_attempt_at is null or next_attempt_at <= now())
	`, intent.ID, until); err != nil {
		return model.IntentOutcome{}, err
	}
	if err := fence.Lock(ctx, tx); err != nil {
		return model.IntentOutcome{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return model.IntentOutcome{}, err
	}
	return model.IntentOutcome{}, nil
}

// settlePastBoundIntent settles an expired intent and its attempt failed with the same reason and
// appends the failed receipt under the claim and fence. It records a previous failure verbatim;
// without an answer to a prior try, it reports that delivery may have occurred.
func (s *server) settlePastBoundIntent(
	ctx context.Context, intent model.DeliveryIntent, attempt relayedAttempt, claim attemptClaim, fence model.Fence,
) (model.IntentOutcome, error) {
	_, length := intent.Bound(intent.FirstTriedAt, time.Time{})
	failure := intentPastBoundText(length)
	if intent.LastError != nil && *intent.LastError != "" {
		failure = *intent.LastError
	} else {
		if intent.FirstTriedAt != nil {
			failure = intentPastBoundTriedText(length)
		}
		if intent.Attempt == 1 && intent.EventID != nil {
			var unpublished bool
			if err := s.deps.Store.Pool.QueryRow(ctx, `
				select exists (select 1 from events where id = $1 and published_at is null)
			`, *intent.EventID).Scan(&unpublished); err != nil {
				return model.IntentOutcome{}, err
			}
			if unpublished {
				if intent.FirstTriedAt == nil {
					failure = intentPastBoundUnpublishedText(length)
				} else {
					failure += "; its event was not published"
				}
			}
		}
	}
	return s.settleRelayIntent(ctx, intent, attempt, relaySettle{
		claim: claim, intentState: model.IntentFailed, attemptState: model.DeliveryStateFailed,
		failure: &failure, updateAttempt: true,
	}, fence)
}

// recordIntentRetry records a retryable failure on delivery_intents (attempt_count, last_error,
// next_attempt_at by retry.Delay) and returns a retryable IntentOutcome. The outbox's event batch
// or intent pass sees Outcome.Retry == true and backs off its event or moves on to the next key.
// It is fenced like every other write of the relay, the fence's lock its last statement before
// the commit (settleRelayIntent says why): a process past its hold writes no further try, and its
// error comes back as the fence's (errIntentFenced in internal/dispatch/outbox).
func (s *server) recordIntentRetry(
	ctx context.Context, intent model.DeliveryIntent, failure string, fence model.Fence,
) (model.IntentOutcome, error) {
	delay := retry.Delay(intent.AttemptCount + 1)
	tx, err := s.begin(ctx)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `
		update delivery_intents
		set attempt_count = attempt_count + 1,
		    last_error = $2,
		    next_attempt_at = now() + make_interval(secs => $3)
		where id = $1 and state = 'pending'
	`, intent.ID, failure, delay.Seconds()); err != nil {
		return model.IntentOutcome{}, err
	}
	if err := fence.Lock(ctx, tx); err != nil {
		return model.IntentOutcome{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return model.IntentOutcome{}, err
	}
	return model.IntentOutcome{Retry: true, Error: failure}, nil
}

// intentClaimMirrorSQL composes the one statement every re-take of a delivery intent's claim
// runs (Decision 1): it writes now() on the attempt row of table under where - setMore is what
// the caller writes beside the claim, "" for a claim alone - mirrors that same value onto the
// intent (intentParam holds its id), stamps first_tried_at on the intent's first try, and
// answers columns from the attempt row, claimed_at among them, as its update returned them, so a
// column that is an expression (connected_only is not null) reads as written. A statement whose
// where matches no row - the claim is another sender's now, or the attempt was settled meanwhile -
// answers no row and writes neither, so the attempt's claim and the intent's never differ.
func intentClaimMirrorSQL(table, setMore, where, columns, intentParam string) string {
	return `
		with stamp as (select now() as at),
		att as (
			update ` + table + `
			set claimed_at = (select at from stamp)` + setMore + `
			where ` + where + `
			returning ` + columns + `
		),
		upd as (
			update delivery_intents
			set claimed_at = (select claimed_at from att),
			    first_tried_at = coalesce(first_tried_at, (select claimed_at from att))
			where id = ` + intentParam + ` and state = 'pending' and exists (select 1 from att)
		)
		select * from att`
}

// intentClaimHeldHere is the claim condition of a relay's re-take (intentClaimMirrorSQL's where):
// the attempt carries the claim the intent carries now - read in this very statement, so a
// renewal (renewPendingIntentClaims in internal/dispatch/outbox) between the intent's load and
// this try leaves it the relay's - or carries a claim no sender holds any longer
// (model.DeliveryClaimFreeSQL): a claim another sender left behind when it died lapses like any
// other, and the relay takes the attempt back on both rows rather than leaving the intent
// pending for a sender that is gone. intentParam holds the intent's id.
func intentClaimHeldHere(intentParam string) string {
	return `(claimed_at is not distinct from (select claimed_at from delivery_intents where id = ` +
		intentParam + `) or ` + model.DeliveryClaimFreeSQL + `)`
}

// relayNow returns the current time for judging intent age bounds (24 h, take-over window, role
// holder wait): the server's fake clock when a test replaced s.deps.Clock, otherwise the database
// clock so moving delivery_intents.created_at or comment_deliveries.created_at in SQL matches now().
func (s *server) relayNow(ctx context.Context) (time.Time, error) {
	if s.deps.Clock != nil {
		return s.deps.Clock.Now(), nil
	}
	var now time.Time
	if err := s.deps.Store.Pool.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
		return time.Time{}, err
	}
	return now, nil
}
