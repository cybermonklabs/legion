package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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

// intentPastBoundText and intentPastBoundUnpublishedText are why the relay settles failed an
// intent the intent pass read past its bound (model.IntentMaxRetryAge from its commit) that it
// had never tried: the first in general - it waited behind an earlier intent of its lane that
// could not be sent - and the second where the intent is its event's first attempt and that
// event is not published, so the batch that would have sent it never ran (settlePastBoundIntent).
var (
	intentPastBoundText = fmt.Sprintf("not sent: the relay could not send it within %d hours of its write",
		int(model.IntentMaxRetryAge/time.Hour))
	intentPastBoundUnpublishedText = intentPastBoundText + ", as its event was not published"
)

// relayIntent relays one delivery intent (model.DeliveryIntent) committed by any of the six
// delivery writers (comment create, comment edit, message create, broadcast create, and the two
// Retries) or adopted by the outbox: one function for both post kinds (dispatch://INFRA-7343,
// plan v9 W4, F-dispatch-server-318).
//
// fence is the outbox's lock of its publisher hold, which the settle transaction calls before it
// writes, after the listener has answered; a process that lost the hold settles nothing and its
// error returns from relayIntent.
//
// Every listener call runs with no transaction or pooled connection held (envoy_resolve.go).
//
// It marks its context for the delivery relay's pool (store.OnRelayPool), so every statement of
// this relay - its reads, its claim transactions, its settle and the outbox's fence inside that
// settle - runs there rather than on the shared pool the API's requests read through. Under load
// those requests hold every shared connection and grow the pool one dial at a time, and a relay
// queued behind them keeps the request waiting for its outcome waiting (store.relayPoolSize).
//
// The outbox relays several intents of one chain at once, each with its turn on its context
// (model.SendTurn): the relay waits for that turn right before its listener send, with no
// transaction held, and hands it on once the listener answered a send it will not try again,
// before its settle, so the chain's sends go one after another while the rest of each relay
// overlaps them: its claim, its post's load, its resolve and its prepare before its turn, and its
// settle after it. Every other release is the outbox's, once relayIntent returns (relayWithTurn
// in internal/dispatch/outbox): settled with no send of its own (a deleted post, an attempt
// already settled, a superseded mode, a lost claim), the turn is handed on; retried, failed or
// left to another sender, it stops every turn behind it, as the outbox holds the rest of a chain
// behind a send that did not settle. A relay its turn stops takes back the session its prepare
// pinned or the resolution it recorded on the attempt (unpinStoppedMessageIntent,
// undoStoppedMentionResolution) and keeps its claim and the intent's first-try stamp, so its next
// try reaches whom it would have reached had it never started.
//
// An intent the pass read past its bound (model.DeliveryIntent.PastBound: its commit lies
// model.IntentMaxRetryAge or more behind the database's clock) that the relay never tried
// (model.DeliveryIntent.GivesUpUntried) is settled failed at once, with no resolve and no send,
// once the attempt's inspection has re-taken its claim, so the attempt's guards hold as on every
// try: a settled attempt stays as it is, and a claim another sender holds live is left to it
// (settlePastBoundIntent). Settled, it hands its turn on as sent, and the intents behind it on its
// lane go on, in their order. One past its bound that the relay did try is tried once more, and
// its answer settles it: a transport failure is not tried again past the bound
// (intentShouldRetry), so it settles failed with the listener's answer, its receipt naming what
// that try resolved.
func (s *server) relayIntent(
	ctx context.Context,
	intent model.DeliveryIntent,
	fence func(context.Context, pgx.Tx) error,
) (model.IntentOutcome, error) {
	ctx = store.OnRelayPool(ctx)
	var outcome model.IntentOutcome
	var err error
	if intent.PostKind == model.IntentPostComment {
		outcome, err = s.relayCommentIntent(ctx, intent, fence)
	} else {
		outcome, err = s.relayMessageIntent(ctx, intent, fence)
	}
	// CONTROL (never merged): a try that did not settle gives the attempt's claim back, as the
	// base's sender stood down; the claim checks of the exit-cutoff tests and row (8c) must fail.
	if err != nil || outcome.Retry {
		_, _ = s.deps.Store.Pool.Exec(context.Background(),
			`update comment_deliveries set claimed_at = null where comment_id = $1 and target = $2 and attempt = $3 and state = 'pending'`,
			intent.PostID, intent.Target, intent.Attempt)
		_, _ = s.deps.Store.Pool.Exec(context.Background(),
			`update message_deliveries set claimed_at = null where message_id = $1 and attempt = $2 and state = 'pending'`,
			intent.PostID, intent.Attempt)
	}
	return outcome, err
}

// relayAttemptState is what a relay's pre-send inspection of the post and its attempt row found.
type relayAttemptState struct {
	// done is true when the attempt is already settled (by a reply, a delete, or an old sweep),
	// so the intent simply records the attempt's state with no send and no second receipt.
	done bool
	// doneState is the intent state matching the already-settled attempt row.
	doneState string
	// heldByOther is true when another sender currently holds the attempt's claim (claimed_at
	// differs from the intent's): the relay leaves the attempt to that sender and does not send.
	heldByOther bool
	// refuseReason is non-empty when the attempt cannot be sent and must be settled failed with
	// this error text and receipt, and the intent settled refused (post deleted, mention removed,
	// document gone, or superseded by a later delivered mention attempt).
	refuseReason string
	// superseded is true when refuseReason is mentionSupersededError: the settle gives back
	// claimed_at = null, as supersedeCommentDelivery does.
	superseded bool
	// claim is the renewed claim taken for this send (written to both the attempt row and the
	// intent row).
	claim attemptClaim
}

// relaySettleInput is what settleRelayIntent writes in one fenced transaction for either post kind.
type relaySettleInput struct {
	intent       model.DeliveryIntent
	claim        attemptClaim
	intentState  string
	attemptState string
	envelopeID   *string
	duplicate    bool
	failure      *string
	// clearClaim sets claimed_at = null on comment_deliveries (supersedeCommentDelivery).
	clearClaim bool
	// updateAttempt is false when the attempt row was already settled by another sender (only
	// delivery_intents is updated, with no second receipt).
	updateAttempt bool
	// answeredOnly, on a message's settle, writes no outcome of the relay's own: the process's exit
	// cut its queue publish short (queueForUnknownSession), so the stream may hold the copy or may
	// not. The settle reads the attempt under its owner's lock and settles the intent only where the
	// attempt is no longer pending - a reply answered it while the publish ran - as that answer left
	// it, with the receipt the reply owes under this relay's claim, as the base's sender settled
	// such an attempt. An attempt still pending is left with its intent, which a later try resumes
	// under the same key.
	answeredOnly bool
	// The post the receipt is built from, its actor and, for a message, the resolution's title:
	// what commentDeliveryReceipt and messageDeliveryReceipt take. Every updateAttempt input
	// names one of the two posts; a settle that writes no attempt row names neither and appends
	// no receipt.
	comment *model.Comment
	message *model.Message
	actor   model.Actor
	title   string
	// answered, set on the settle of a send the listener answered, is the session and, for a
	// mention, the resolve error the attempt records: what the relay's resolution pinned, or the
	// listener's own answer in its place, as the base's sender recorded it - the session a role
	// publish reached (sendOutcome.reached), and the listener's own session and answer for a send
	// to a redirected session it refused (sendOutcome.refused). Nil keeps the row's.
	answered *listenerAnswered
}

// listenerAnswered is relaySettleInput.answered: the session an attempt records and, for a
// mention, its resolve error.
type listenerAnswered struct {
	sessionID    *string
	resolveError *string
}

// ownerEvent is the event whose owner the settle locks before it writes (events.Broker.LockOwners
// reads an event's owner and nothing else): the post's own, built with an empty attempt, since
// the receipt the settle appends is built from the row it wrote and not from this one.
func (in relaySettleInput) ownerEvent() model.Event {
	if in.message != nil {
		return messageDeliveryReceipt(*in.message, in.actor, model.MessageDelivery{}, "")
	}
	return commentDeliveryReceipt(*in.comment, in.actor, model.CommentDelivery{})
}

// settleRelayIntent is the one settle transaction for both post kinds (F-dispatch-server-318,
// plan v9 W4): it locks the post's event owner (events.Broker.LockOwners), updates the attempt
// row (state-guarded on state = 'pending' and claimed_at = claim.claimedAt), updates
// delivery_intents, appends the receipt and graphstore.QueueReached in one WriteBatch, notifies
// dispatch_delivery_settled with the intent's id, calls fence (the outbox's lockPublisherHold)
// as its last statement before the commit, commits, and publishes the receipt on the in-process
// broker. A fence that refuses rolls the whole transaction back, so a process past its hold
// settles nothing; it is taken last because the lock it takes is then held only across the
// commit, never while a write of this transaction waits on a row another sender holds, which
// would hold up the hold's own renewal (lockPublisherHold and inHolderTransaction in
// internal/dispatch/outbox).
//
// When updateAttempt is false (the attempt was already settled by another sender), it locks no
// owner, writes no attempt row and appends no second receipt: the batch marks delivery_intents
// settled with intentState and notifies, and the fence and the commit follow as they do for
// every other settle.
//
// A store-writer call site (store/storetest/lockstep/sites.go): LockOwners runs before the
// attempt update, the receipt append and QueueReached run in one WriteBatch, the lock order the
// base's sender's settle took.
func (s *server) settleRelayIntent(
	ctx context.Context,
	in relaySettleInput,
	fence func(context.Context, pgx.Tx) error,
) (model.IntentOutcome, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	defer tx.Rollback(ctx)

	var wrote bool
	var receipt model.Event
	var appendReceipt bool
	var reachedState, reachedSession string
	var reachedAt time.Time
	intentState := in.intentState
	lastError := in.failure

	if in.updateAttempt {
		if err := s.deps.Events.LockOwners(ctx, tx, in.ownerEvent()); err != nil {
			return model.IntentOutcome{}, err
		}
		if !in.clearClaim && !in.answeredOnly {
			// A copy the listener kept for a role whose end the outbox has already read settles
			// failed rather than queued, read under the owner lock the outbox records that end
			// under (keptDeliveryExpired), as the base's sender settled it.
			post := listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: in.intent.PostID}
			if in.intent.PostKind == model.IntentPostComment {
				post.Kind = listenerwire.DispatchPostComment
			}
			state, failure, envelopeID, err := keptDeliveryExpired(ctx, tx, post, in.intent.Target, in.attemptState, in.failure, in.envelopeID)
			if err != nil {
				return model.IntentOutcome{}, err
			}
			if state != in.attemptState {
				in.attemptState, in.failure, in.envelopeID = state, failure, envelopeID
				intentState, lastError = model.IntentFailed, failure
			}
		}
		if in.intent.PostKind == model.IntentPostComment {
			var settled model.CommentDelivery
			if in.clearClaim {
				settled, err = scanCommentDelivery(tx.QueryRow(ctx, `
				update comment_deliveries d
				set state = $5, error = $6, claimed_at = null,
				    session_id = `+model.MentionSessionSQL("d")+`
				from delivery_intents i
				where i.id = $7 and i.state = 'pending'
				  and d.comment_id = $1 and d.target = $2 and d.attempt = $3
				  and d.state = 'pending'
				  and (d.claimed_at = $4 or d.claimed_at = i.claimed_at)
				returning d.comment_id::text, d.target, d.attempt, d.delivery, d.session_id, d.envelope_id, d.duplicate, d.state, d.error, d.resolve_error, d.reply_id::text, d.created_at`,
					in.intent.PostID, in.intent.Target, in.claim.attempt, in.claim.claimedAt,
					in.attemptState, in.failure, in.intent.ID,
				))
			} else {
				answered := in.answered != nil
				var sessionID, resolveError *string
				if answered {
					sessionID, resolveError = in.answered.sessionID, in.answered.resolveError
				}
				settled, err = scanCommentDelivery(tx.QueryRow(ctx, `
				update comment_deliveries d
				set envelope_id = $5, state = $6, error = $7, duplicate = $8,
				    session_id = case when $10::boolean then $11::text else d.session_id end,
				    resolve_error = case when $10::boolean then $12::text else d.resolve_error end
				from delivery_intents i
				where i.id = $9 and i.state = 'pending'
				  and d.comment_id = $1 and d.target = $2 and d.attempt = $3
				  and d.state = 'pending'
				  and (d.claimed_at = $4 or d.claimed_at = i.claimed_at)
				returning d.comment_id::text, d.target, d.attempt, d.delivery, d.session_id, d.envelope_id, d.duplicate, d.state, d.error, d.resolve_error, d.reply_id::text, d.created_at`,
					in.intent.PostID, in.intent.Target, in.claim.attempt, in.claim.claimedAt,
					in.envelopeID, in.attemptState, in.failure, in.duplicate, in.intent.ID,
					answered, sessionID, resolveError,
				))
			}
			switch {
			case err == nil:
				wrote = true
				appendReceipt = true
				receipt = commentDeliveryReceipt(*in.comment, in.actor, settled)
				reachedState = settled.State
				if settled.SessionID != nil {
					reachedSession = *settled.SessionID
				}
				reachedAt = settled.CreatedAt
			case errors.Is(err, pgx.ErrNoRows):
				var mine bool
				existing, readErr := scanCommentDelivery(tx.QueryRow(ctx, `
				select `+commentDeliveryColumns+`, claimed_at is not distinct from $4
				from comment_deliveries
				where comment_id = $1 and target = $2 and attempt = $3
			`, in.intent.PostID, in.intent.Target, in.claim.attempt, in.claim.claimedAt), &mine)
				if readErr != nil {
					return model.IntentOutcome{}, readErr
				}
				if existing.State == model.DeliveryStatePending {
					// Another sender took the attempt's claim after a lapse; leave the intent pending
					// for that sender to finish.
					return model.IntentOutcome{}, nil
				}
				intentState = attemptStateToIntentState(existing.State)
				lastError = existing.Error
				if mine && existing.ReplyID != nil {
					appendReceipt = true
					receipt = commentDeliveryReceipt(*in.comment, in.actor, existing)
				}
			default:
				return model.IntentOutcome{}, err
			}
		} else {
			answered := in.answered != nil
			var sessionID *string
			if answered {
				sessionID = in.answered.sessionID
			}
			// A settle answeredOnly writes no outcome and goes straight to the read of the row as
			// it stands, as one whose write matched no pending row does.
			var settled model.MessageDelivery
			var err error = pgx.ErrNoRows
			if !in.answeredOnly {
				settled, err = scanMessageDelivery(tx.QueryRow(ctx, `
				update message_deliveries d
				set envelope_id = $4, state = $5, error = $6, duplicate = $7,
				    session_id = case when $9::boolean then $10::text else d.session_id end
				from delivery_intents i
				where i.id = $8 and i.state = 'pending'
				  and d.message_id = $1 and d.attempt = $2
				  and d.state = 'pending'
				  and (d.claimed_at = $3 or d.claimed_at = i.claimed_at)
				returning d.message_id::text, d.attempt, d.delivery, d.session_id, d.envelope_id, d.duplicate, d.state, d.error, d.reply_id::text, d.created_at, d.requested_by, d.accepted_at, d.accepted_as, d.withdrawn_at`,
					in.intent.PostID, in.claim.attempt, in.claim.claimedAt,
					in.envelopeID, in.attemptState, in.failure, in.duplicate, in.intent.ID,
					answered, sessionID,
				))
			}
			switch {
			case err == nil:
				wrote = true
				appendReceipt = true
				receipt = messageDeliveryReceipt(*in.message, in.actor, settled, in.title)
				reachedState = settled.State
				reachedSession = settled.SessionID
				reachedAt = settled.CreatedAt
			case errors.Is(err, pgx.ErrNoRows):
				var mine bool
				existing, readErr := scanMessageDelivery(tx.QueryRow(ctx, `
				select `+messageDeliveryColumns+`, claimed_at is not distinct from $3
				from message_deliveries
				where message_id = $1 and attempt = $2
			`, in.intent.PostID, in.claim.attempt, in.claim.claimedAt), &mine)
				if readErr != nil {
					return model.IntentOutcome{}, readErr
				}
				if existing.State == model.DeliveryStatePending {
					return model.IntentOutcome{}, nil
				}
				intentState = attemptStateToIntentState(existing.State)
				lastError = existing.Error
				if mine && existing.ReplyID != nil {
					appendReceipt = true
					receipt = messageDeliveryReceipt(*in.message, in.actor, existing, in.title)
				}
			default:
				return model.IntentOutcome{}, err
			}
		}
	}

	var event model.Event
	if appendReceipt {
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			if err := s.deps.Events.QueueAppend(b, receipt, func(written model.Event) { event = written }); err != nil {
				return err
			}
			if wrote && !in.clearClaim {
				if err := graphstore.QueueReached(b, reachedState, reachedSession, in.actor, reachedAt, graphstore.LatestEvent); err != nil {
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
	// (awaitRelayOutcome), as the base's request named the receipt its own send wrote.
	var receiptID *int64
	if appendReceipt {
		receiptID = &event.ID
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		b.Queue("settle delivery intent", settleIntentSQL, in.intent.ID, intentState, lastError, receiptID)
		b.Queue("notify delivery intent settled", `select pg_notify($1, $2)`,
			model.DeliverySettledChannel, in.intent.ID)
		return nil
	}); err != nil {
		return model.IntentOutcome{}, err
	}
	if fence != nil {
		if err := fence(ctx, tx); err != nil {
			return model.IntentOutcome{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return model.IntentOutcome{}, err
	}
	if appendReceipt {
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
	case model.DeliveryStateFailed:
		return model.IntentFailed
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
//     retried while the next try still starts within model.IntentMaxRetryAge (24 h) of
//     intent.CreatedAt, the intent's own commit;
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
	return now.Sub(intent.CreatedAt)+nextDelay <= model.IntentMaxRetryAge
}

// intentMayRetry reports whether outcome is one intentShouldRetry may retry, and so the one kind
// it reads now for: a send the listener refused for a role no session holds live
// (sendOutcome.roleNotKept), or a failure a try may outlast (retryableDeliveryFailure). A send
// that landed, and every failure the listener answered, settles at once, and the relay reads no
// clock for it: in production relayNow is a round trip to the database.
func intentMayRetry(outcome sendOutcome) bool {
	return outcome.failure != "" && (outcome.roleNotKept || retryableDeliveryFailure(outcome.failure))
}

// settlePastBoundIntent settles in.intent, which the intent pass read past its bound and the
// relay never tried (model.DeliveryIntent.GivesUpUntried), failed with no send, through the one
// settle (settleRelayIntent): the intent failed, its attempt row failed with the same reason, and
// the failed attempt's receipt. in carries the claim the attempt's inspection re-took, and the post
// and actor its receipt is built from; the settle's own guards hold - an attempt another sender
// settled meanwhile stays as it is, and one another sender's claim took meanwhile is left to it.
// Nothing resolved the intent's route, so a message's receipt names no session title.
//
// The reason is intentPastBoundUnpublishedText for its event's first attempt whose event is not
// published, and intentPastBoundText for any other: one held behind an earlier intent of its lane.
func (s *server) settlePastBoundIntent(
	ctx context.Context, in relaySettleInput, fence func(context.Context, pgx.Tx) error,
) (model.IntentOutcome, error) {
	failure := intentPastBoundText
	if intent := in.intent; intent.Attempt == 1 && intent.EventID != nil {
		var unpublished bool
		if err := s.deps.Store.Pool.QueryRow(ctx, `
			select exists (select 1 from events where id = $1 and published_at is null)
		`, *intent.EventID).Scan(&unpublished); err != nil {
			return model.IntentOutcome{}, err
		}
		if unpublished {
			failure = intentPastBoundUnpublishedText
		}
	}
	in.intentState, in.attemptState, in.failure, in.updateAttempt =
		model.IntentFailed, model.DeliveryStateFailed, &failure, true
	return s.settleRelayIntent(ctx, in, fence)
}

// recordIntentRetry records a retryable failure on delivery_intents (attempt_count, last_error,
// next_attempt_at by retry.Delay) and returns a retryable IntentOutcome. The outbox's event batch
// or intent pass sees Outcome.Retry == true and backs off its event or moves on to the next key.
// It is fenced like every other write of the relay: a process past its hold writes no further
// try, and its error comes back as the fence's (errIntentFenced in internal/dispatch/outbox).
func (s *server) recordIntentRetry(
	ctx context.Context, intent model.DeliveryIntent, failure string, fence func(context.Context, pgx.Tx) error,
) (model.IntentOutcome, error) {
	delay := retry.Delay(intent.AttemptCount + 1)
	tx, err := s.begin(ctx)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	defer tx.Rollback(ctx)
	if fence != nil {
		if err := fence(ctx, tx); err != nil {
			return model.IntentOutcome{}, err
		}
	}
	if _, err := tx.Exec(ctx, `
		update delivery_intents
		set attempt_count = attempt_count + 1,
		    last_error = $2,
		    next_attempt_at = now() + make_interval(secs => $3)
		where id = $1 and state = 'pending'
	`, intent.ID, failure, delay.Seconds()); err != nil {
		return model.IntentOutcome{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return model.IntentOutcome{}, err
	}
	return model.IntentOutcome{Retry: true, Error: failure}, nil
}

// relayCommentIntent relays one comment mention intent.
func (s *server) relayCommentIntent(
	ctx context.Context,
	intent model.DeliveryIntent,
	fence func(context.Context, pgx.Tx) error,
) (model.IntentOutcome, error) {
	comment, err := s.loadComment(ctx, s.deps.Store.Pool, intent.PostID)
	if errors.Is(err, pgx.ErrNoRows) {
		return s.settleRelayIntent(ctx, relaySettleInput{
			intent:      intent,
			intentState: model.IntentRefused,
			failure:     new(deletedPostDeliveryError),
		}, fence)
	}
	if err != nil {
		return model.IntentOutcome{}, err
	}
	created, err := s.loadCommentCreatedEvent(ctx, s.deps.Store.Pool, comment)
	if err != nil {
		return model.IntentOutcome{}, err
	}

	state, attempt, err := s.inspectAndClaimCommentIntent(ctx, intent, comment)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	switch {
	case state.heldByOther:
		return model.IntentOutcome{}, nil
	case state.done:
		return s.settleRelayIntent(ctx, relaySettleInput{
			intent:      intent,
			intentState: state.doneState,
			failure:     attempt.Error,
		}, fence)
	case state.refuseReason != "":
		failure := state.refuseReason
		return s.settleRelayIntent(ctx, relaySettleInput{
			intent:        intent,
			claim:         state.claim,
			intentState:   model.IntentRefused,
			attemptState:  model.DeliveryStateFailed,
			failure:       &failure,
			clearClaim:    state.superseded,
			updateAttempt: true,
			comment:       &comment,
			actor:         comment.Author,
		}, fence)
	case intent.GivesUpUntried():
		return s.settlePastBoundIntent(ctx, relaySettleInput{
			intent: intent, claim: state.claim, comment: &comment, actor: comment.Author,
		}, fence)
	}

	// Re-read the comment's latest body after taking the claim so an edit committed before the
	// send is carried in the frame and body.
	comment, err = s.loadComment(ctx, s.deps.Store.Pool, intent.PostID)
	if err != nil {
		return model.IntentOutcome{}, err
	}

	// Resolve target through the listener with no transaction held. On a retry (AttemptCount > 0),
	// pass only a pinned session (if any) so an earlier resolve_error does not short-circuit
	// re-resolution, as the base's sender re-resolved on a take-over's retry. A mention of an
	// unheld Legion role of the comment's own issue resolves to the kept form, as the base's
	// sender resolves it (commentMentionResolution, keptForIssueRole).
	target := ResolvedMention{Target: intent.Target, Delivery: attempt.Delivery}
	resolveFrom := &attempt
	if intent.AttemptCount > 0 && attempt.SessionID == nil {
		resolveFrom = nil
	}
	target, resolveError := s.commentMentionResolution(ctx, target, resolveFrom, comment.IssueKey)
	recorded, renewed, held, err := s.recordCommentIntentResolution(ctx, intent, comment, target, state.claim, resolveError)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	if !held {
		// Another sender or delete moved the claim while resolving: check the row in settle.
		return s.settleRelayIntent(ctx, relaySettleInput{
			intent:        intent,
			claim:         state.claim,
			intentState:   model.IntentFailed,
			attemptState:  model.DeliveryStateFailed,
			updateAttempt: true,
			comment:       &comment,
			actor:         comment.Author,
		}, fence)
	}

	frame, err := json.Marshal(struct {
		Event    model.Event `json:"event"`
		Delivery any         `json:"delivery"`
	}{
		Event: mentionFrameEvent(created, comment),
		Delivery: map[string]any{
			"attempt":    renewed.attempt,
			"mode":       target.Delivery,
			"comment_id": comment.ID,
			"target":     target.Target,
		},
	})
	if err != nil {
		return model.IntentOutcome{}, fmt.Errorf("encode comment mention delivery frame: %w", err)
	}
	wanted := commentExpectsReply(comment)
	// Wait for this intent's turn on its chain (model.SendTurn), with no transaction held: each
	// intent before it has handed its turn on. A relay its turn stops puts back the resolution it
	// recorded above, so its next try resolves the mention as if it had never started.
	switch err := model.SendTurnOf(ctx).Await(ctx); {
	case errors.Is(err, model.ErrSendTurnStopped):
		if undoErr := s.undoStoppedMentionResolution(ctx, intent, attempt, recorded); undoErr != nil {
			return model.IntentOutcome{}, undoErr
		}
		return model.IntentOutcome{}, err
	case err != nil:
		return model.IntentOutcome{}, err
	}
	outcome := s.sendResolvedDelivery(ctx, resolvedDelivery{
		target: target, route: target.Target,
		post: listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: comment.ID},
		body: comment.Body, idempotencyKey: intent.DedupeID, wanted: wanted, frame: frame,
	})
	// The listener has answered: from here the outbox's fence fires its afterIntentSend seam
	// (model.WithIntentSendAnswered), whichever of the writes below calls it.
	ctx = model.WithIntentSendAnswered(ctx)

	// The clock is read only where the outcome may be retried (intentMayRetry): intentShouldRetry
	// answers no for every other, and in production relayNow is a round trip to the database.
	if intentMayRetry(outcome) {
		now, err := s.relayNow(ctx)
		if err != nil {
			return model.IntentOutcome{}, err
		}
		if s.intentShouldRetry(intent, recorded.CreatedAt, outcome, now) {
			return s.recordIntentRetry(ctx, intent, outcome.failure, fence)
		}
	}

	// The attempt records the session and resolve error the listener's own answer names where it
	// names one, as the base's sender recorded them: a send to a
	// redirected session the listener refused records the listener's own session for the route
	// and that answer as its resolve error and failure (refusedMentionAnswer), and a role publish
	// records the session it reached - the role's stopped agent or a live holder - whose reply
	// answers it.
	answered := listenerAnswered{sessionID: recorded.SessionID, resolveError: recorded.ResolveError}
	if answer := refusedMentionAnswer(target, &attempt, outcome.refused); answer != nil {
		answered.sessionID, answered.resolveError = answer.SessionID, &answer.ResolveError
		outcome.failure = answer.ResolveError
	}
	if outcome.reached != "" {
		answered.sessionID = &outcome.reached
	}

	// The send is answered and not tried again: hand the turn on, so the next intent's send goes
	// while this one settles.
	model.SendTurnOf(ctx).Release(true)
	attemptState, failure := deliveryOutcome(outcome.failure, outcome.queued)
	return s.settleRelayIntent(ctx, relaySettleInput{
		intent:        intent,
		claim:         renewed,
		intentState:   intentStateForOutcome(outcome),
		attemptState:  attemptState,
		envelopeID:    outcome.envelopeID,
		duplicate:     outcome.duplicate,
		failure:       failure,
		updateAttempt: true,
		comment:       &comment,
		actor:         comment.Author,
		answered:      &answered,
	}, fence)
}

// intentClaimMirrorSQL composes the one statement every re-take of a delivery intent's claim
// runs (Decision 1): it writes now() on the attempt row of table under where - setMore is what
// the caller writes beside the claim, "" for a claim alone - mirrors that same value onto the
// intent (intentParam holds its id), stamps first_tried_at on the intent's first try, and
// answers columns from the attempt row, claimed_at among them. A statement whose where matches
// no row - the claim is another sender's now, or the attempt was settled meanwhile - answers no
// row and writes neither, so the attempt's claim and the intent's never differ.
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
		select ` + columns + ` from att`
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

// inspectAndClaimCommentIntent checks the comment mention attempt row and re-takes the relay's
// claim in one short transaction (Decision 1):
//   - if the attempt is already settled, reports done with its state;
//   - if the claim on it is another sender's and still live, reports heldByOther
//     (intentClaimHeldHere);
//   - if the comment was deleted, the mention removed, the document gone, or a later attempt
//     delivered the mention, re-takes the claim and reports refuseReason, in the order the
//     delivery sweep settles those causes in (settleUndeliverableMention: the mention gone
//     before the document gone);
//   - otherwise renews claimed_at on both comment_deliveries and delivery_intents to the same
//     now() value and stamps the intent's first try.
func (s *server) inspectAndClaimCommentIntent(
	ctx context.Context, intent model.DeliveryIntent, comment model.Comment,
) (relayAttemptState, model.CommentDelivery, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return relayAttemptState{}, model.CommentDelivery{}, err
	}
	defer tx.Rollback(ctx)

	// The row lock is a statement over comment_deliveries alone, as the base's
	// claimCommentDeliveryAttempt takes it: a `for update` whose from-list named comments or
	// artifacts would lock an owner row, which the owner lock's rule refuses
	// (TestNoForUpdateOnOwnerTables). The facts that decide a refusal are read plainly in the
	// statement after it, inside the same transaction, so they are read under that lock.
	attempt, err := scanCommentDelivery(tx.QueryRow(ctx, `
		select `+commentDeliveryColumns+`
		from comment_deliveries d
		where d.comment_id = $1 and d.target = $2 and d.attempt = $3
		for update
	`, intent.PostID, intent.Target, intent.Attempt))
	if errors.Is(err, pgx.ErrNoRows) {
		return relayAttemptState{done: true, doneState: model.IntentRefused}, model.CommentDelivery{}, nil
	}
	if err != nil {
		return relayAttemptState{}, model.CommentDelivery{}, err
	}

	if attempt.State != model.DeliveryStatePending {
		return relayAttemptState{
			done:      true,
			doneState: attemptStateToIntentState(attempt.State),
		}, attempt, nil
	}

	var deliveredLater, mentionGone, documentGone, commentDeleted bool
	if err := tx.QueryRow(ctx, `
		select `+model.MentionAttemptDeliveredLaterSQL("d")+`,
		       `+commentAttemptMentionGone+`,
		       `+commentAttemptDocumentGone+`,
		       coalesce((select c.deleted_at is not null from comments c where c.id = d.comment_id), true)
		from comment_deliveries d
		where d.comment_id = $1 and d.target = $2 and d.attempt = $3
	`, intent.PostID, intent.Target, intent.Attempt).Scan(
		&deliveredLater, &mentionGone, &documentGone, &commentDeleted,
	); err != nil {
		return relayAttemptState{}, model.CommentDelivery{}, err
	}

	// The attempt row is locked by the read above, so the claim this statement reads on the
	// intent and the one it writes on both rows are one act.
	var renewed time.Time
	if err := tx.QueryRow(ctx, intentClaimMirrorSQL("comment_deliveries", "",
		`comment_id = $1 and target = $2 and attempt = $3 and state = 'pending'
			  and `+intentClaimHeldHere("$4"), "claimed_at", "$4"),
		intent.PostID, intent.Target, intent.Attempt, intent.ID).Scan(&renewed); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return relayAttemptState{heldByOther: true}, attempt, nil
		}
		return relayAttemptState{}, model.CommentDelivery{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return relayAttemptState{}, model.CommentDelivery{}, err
	}

	state := relayAttemptState{claim: attemptClaim{attempt: attempt.Attempt, claimedAt: renewed}}
	switch {
	case commentDeleted:
		state.refuseReason = deletedPostDeliveryError
	case mentionGone:
		state.refuseReason = undeliverableMentionGone
	case documentGone:
		state.refuseReason = undeliverableDocumentGone
	case deliveredLater:
		state.refuseReason = mentionSupersededError
		state.superseded = true
	}
	return state, attempt, nil
}

// recordCommentIntentResolution records the listener resolution on comment_deliveries and renews
// claimed_at on both comment_deliveries and delivery_intents in one statement so the claim stays
// mirrored while the send runs (Decision 1). It takes the attempt while it carries the intent's
// own claim, renewed by the outbox since the relay's claim or not, or a claim no sender holds
// (intentClaimHeldHere), as the relay's first claim does, and reads that claim under the attempt
// row's lock (lockCommentAttemptTx). Another sender's live claim, or a settled attempt, leaves
// held false, and the settle that follows reads which.
func (s *server) recordCommentIntentResolution(
	ctx context.Context,
	intent model.DeliveryIntent,
	comment model.Comment,
	target ResolvedMention,
	claim attemptClaim,
	resolveError *string,
) (model.CommentDelivery, attemptClaim, bool, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return model.CommentDelivery{}, claim, false, err
	}
	defer tx.Rollback(ctx)
	if err := lockCommentAttemptTx(ctx, tx, comment.ID, target.Target, claim.attempt); err != nil {
		return model.CommentDelivery{}, claim, false, err
	}
	renewed := claim
	recorded, err := scanCommentDelivery(tx.QueryRow(ctx, intentClaimMirrorSQL("comment_deliveries",
		`,
			    delivery = $4,
			    session_id = coalesce(session_id, $5),
			    resolve_error = $6`,
		`comment_id = $1 and target = $2 and attempt = $3 and state = 'pending' and `+intentClaimHeldHere("$7"),
		commentDeliveryColumns+", claimed_at", "$7"),
		comment.ID, target.Target, claim.attempt, target.Delivery, target.SessionID, resolveError, intent.ID),
		&renewed.claimedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.CommentDelivery{
			CommentID: comment.ID, Target: target.Target, Attempt: claim.attempt,
			Delivery: target.Delivery, SessionID: target.SessionID,
		}, claim, false, nil
	}
	if err != nil {
		return model.CommentDelivery{}, claim, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return model.CommentDelivery{}, claim, false, err
	}
	return recorded, renewed, true, nil
}

// lockCommentAttemptTx locks the mention attempt's row for the rest of tx, as
// inspectAndClaimCommentIntent's read does, before a write that compares the attempt's claim with
// the intent's (intentClaimHeldHere). That write then reads both claims after the lock: a renewal
// by the outbox (renewPendingIntentClaims in internal/dispatch/outbox), which writes the attempt
// row and then the intent in one statement, has committed before it or waits for tx. Without the
// lock, a write that waited on the row a renewal held would compare the renewed attempt with the
// intent's claim as it stood before that renewal, and miss.
func lockCommentAttemptTx(ctx context.Context, tx pgx.Tx, commentID, target string, attempt int) error {
	_, err := tx.Exec(ctx, `
		select 1 from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3 for update
	`, commentID, target, attempt)
	return err
}

// undoStoppedMentionResolution puts back, on a mention's attempt, what
// recordCommentIntentResolution wrote there (recorded) - the mode, the session and the resolve
// error - to what the relay's claim read (read), once the relay's turn stopped it
// (model.ErrSendTurnStopped). The relay sends nothing, and its next try, behind the intent before
// it on its chain, resolves the mention as if this one had never started: a role's holder at
// that try, not the holder this one found. The claim and the intent's first-try stamp stay: the
// relay held the attempt, and the listener take-over window counts from that first try.
//
// It writes only while the attempt is pending, still holds what the record wrote and carries the
// intent's own claim - the one the record left, or the outbox's renewal of it while the relay
// waited for its turn (intentClaimHeldHere) - read under the row's lock (lockCommentAttemptTx);
// an attempt another sender took or settled meanwhile is left as it is. A record that wrote back
// what the claim read - a resumed attempt's, resolved from what its row holds - leaves nothing to
// put back, and the undo writes nothing, as unpinStoppedMessageIntent writes nothing for an
// attempt pinned before its relay. A failure is logged and returned as the relay's error, the
// turn having stopped the intents behind it already.
func (s *server) undoStoppedMentionResolution(
	ctx context.Context, intent model.DeliveryIntent, read, recorded model.CommentDelivery,
) error {
	if read.Delivery == recorded.Delivery && equalStringPointers(read.SessionID, recorded.SessionID) &&
		equalStringPointers(read.ResolveError, recorded.ResolveError) {
		return nil
	}
	err := func() error {
		tx, err := s.begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		if err := lockCommentAttemptTx(ctx, tx, intent.PostID, intent.Target, intent.Attempt); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			update comment_deliveries
			set delivery = $4, session_id = $5, resolve_error = $6
			where comment_id = $1 and target = $2 and attempt = $3 and state = 'pending'
			  and delivery = $7 and session_id is not distinct from $8 and resolve_error is not distinct from $9
			  and `+intentClaimHeldHere("$10"),
			intent.PostID, intent.Target, intent.Attempt, read.Delivery, read.SessionID, read.ResolveError,
			recorded.Delivery, recorded.SessionID, recorded.ResolveError, intent.ID,
		); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}()
	if err != nil {
		slog.Error("dispatch: put back the resolution of a mention whose relay its turn stopped",
			"intent", intent.ID, "comment", intent.PostID, "target", intent.Target, "attempt", intent.Attempt, "error", err)
		return fmt.Errorf("put back the resolution of a mention whose relay its turn stopped: %w", err)
	}
	return nil
}

// relayMessageIntent relays one direct message or broadcast copy intent.
func (s *server) relayMessageIntent(
	ctx context.Context,
	intent model.DeliveryIntent,
	fence func(context.Context, pgx.Tx) error,
) (model.IntentOutcome, error) {
	message, err := s.loadMessage(ctx, s.deps.Store.Pool, "", intent.PostID)
	if errors.Is(err, pgx.ErrNoRows) {
		return s.settleRelayIntent(ctx, relaySettleInput{
			intent:      intent,
			intentState: model.IntentRefused,
			failure:     new(deletedPostDeliveryError),
		}, fence)
	}
	if err != nil {
		return model.IntentOutcome{}, err
	}

	state, attempt, urgency, connectedOnly, err := s.inspectAndClaimMessageIntent(ctx, intent)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	actor := message.Author
	if attempt.RequestedBy != nil {
		actor = *attempt.RequestedBy
	}
	switch {
	case state.heldByOther:
		return model.IntentOutcome{}, nil
	case state.done:
		return s.settleRelayIntent(ctx, relaySettleInput{
			intent:      intent,
			intentState: state.doneState,
			failure:     attempt.Error,
		}, fence)
	case state.refuseReason != "":
		failure := state.refuseReason
		return s.settleRelayIntent(ctx, relaySettleInput{
			intent:        intent,
			claim:         state.claim,
			intentState:   model.IntentRefused,
			attemptState:  model.DeliveryStateFailed,
			failure:       &failure,
			updateAttempt: true,
			message:       &message,
			actor:         actor,
		}, fence)
	case intent.GivesUpUntried():
		return s.settlePastBoundIntent(ctx, relaySettleInput{
			intent: intent, claim: state.claim, message: &message, actor: actor,
		}, fence)
	}

	// Resolve the route with no transaction held: pinned session if the attempt already carries
	// one, otherwise the message's target.
	route := messageTarget(message.Target)
	if attempt.SessionID != "" {
		route = "session:" + attempt.SessionID
	}
	resolved := s.resolveMentionTarget(ctx, route, attempt.Delivery, 0)

	// A newer attempt of this message, in another mode, stands: a human's mode change from the
	// agent card opened it while this send was at the listener. The supersede that change makes
	// takes a claim-free attempt alone (recordPendingMessageDelivery, model.DeliveryClaimFreeSQL),
	// so an attempt this relay holds is left to it - and its frame would go under its own mode's
	// key and hand the recipient a second copy of the message. It is settled instead, exactly as
	// the base's broadcast worker left the attempt it skipped (api/broadcasts.go,
	// deliverBroadcast): failed with supersededByModeChangeText, carrying the receipt its row
	// owes, and nothing sent (dispatch://INFRA-7343). A newer attempt of this very mode is no
	// such case: it carries this attempt's key, so this send follows it and is answered as the
	// duplicate it is. A mention needs no such read at all: every attempt of one mention goes
	// under that mention's one key (D2), so a second frame of it is the repeat its recipient's
	// host drops.
	stands, err := s.newerMessageAttemptInAnotherModeStands(ctx, intent, attempt.Delivery)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	if stands {
		failure := supersededByModeChangeText
		return s.settleRelayIntent(ctx, relaySettleInput{
			intent:        intent,
			claim:         state.claim,
			intentState:   model.IntentRefused,
			attemptState:  model.DeliveryStateFailed,
			failure:       &failure,
			updateAttempt: true,
			message:       &message,
			actor:         actor,
		}, fence)
	}

	// Re-check claim, pin session_id if unpinned, hydrate reply thread, and build the delivery
	// frame, all in one short transaction without holding any listener call.
	pending, held, err := s.prepareMessageIntentSend(ctx, intent, message, resolved, state.claim, urgency, connectedOnly)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	if !held {
		return s.settleRelayIntent(ctx, relaySettleInput{
			intent:        intent,
			claim:         state.claim,
			intentState:   model.IntentFailed,
			attemptState:  model.DeliveryStateFailed,
			updateAttempt: true,
			message:       &message,
			actor:         actor,
			title:         resolved.title,
		}, fence)
	}
	message = pending.message
	isConnectedOnly := pending.connectedOnly || isSessionSwitch(message, pending.resolved.Delivery)
	wanted := contracts.ExpectsReplyOptional
	// Wait for this intent's turn on its chain (model.SendTurn), with no transaction held: each
	// intent before it has handed its turn on. A relay its turn stops takes back the session its
	// prepare pinned, so its next try reaches whom it would have reached had it never started: a
	// role's holder at that try, not the holder this one found.
	switch err := model.SendTurnOf(ctx).Await(ctx); {
	case errors.Is(err, model.ErrSendTurnStopped):
		if undoErr := s.unpinStoppedMessageIntent(ctx, intent, attempt.SessionID, pending); undoErr != nil {
			return model.IntentOutcome{}, undoErr
		}
		return model.IntentOutcome{}, err
	case err != nil:
		return model.IntentOutcome{}, err
	}
	outcome := s.sendResolvedDelivery(ctx, resolvedDelivery{
		target: pending.resolved, route: messageTarget(message.Target),
		post: listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: message.ID},
		body: message.Body, idempotencyKey: intent.DedupeID, urgency: pending.urgency,
		wanted: wanted, frame: pending.frame, connectedOnly: isConnectedOnly,
	})
	// The listener has answered: from here the outbox's fence fires its afterIntentSend seam
	// (model.WithIntentSendAnswered), whichever of the writes below calls it.
	ctx = model.WithIntentSendAnswered(ctx)

	// The clock is read only where the outcome may be retried (relayCommentIntent says why).
	if intentMayRetry(outcome) {
		now, err := s.relayNow(ctx)
		if err != nil {
			return model.IntentOutcome{}, err
		}
		if s.intentShouldRetry(intent, attempt.CreatedAt, outcome, now) {
			return s.recordIntentRetry(ctx, intent, outcome.failure, fence)
		}
	}

	// The attempt records the session and title the listener's own answer names where it names
	// one, as the base's sender recorded them: a send to a redirected
	// session the listener refused, or only stored with no daemon taking it, records the session
	// that answer gave - none for a role, the requested id for a session - and a role publish
	// records the session it reached, the role's stopped agent or a live holder, whose reply
	// answers it, under the title Dispatch's own read gives it.
	if refused := outcome.refused; refused != nil {
		pending.resolved.attemptSessionID, pending.resolved.title = refused.attemptSessionID, refused.title
	}
	if outcome.reached != "" {
		pending.resolved.attemptSessionID, pending.resolved.title = outcome.reached, s.storedSessionTitle(ctx, outcome.reached)
	}

	// A message to a session the listener has no record of, past the listener's take-over
	// window, is queued by Dispatch itself through Deps.AgentPublisher, after re-checking the
	// claim (Decision 1, queueForUnknownSession).
	claimLost := false
	if s.mayQueueForUnknownSession(message, pending, isConnectedOnly, outcome.failure) {
		renewed, stillHeld, err := s.renewMessageIntentClaim(ctx, message, pending, intent.ID)
		if err != nil {
			return model.IntentOutcome{}, err
		}
		if stillHeld {
			pending = renewed
			var cutoff error
			if outcome, cutoff = s.queueForUnknownSession(ctx, message, pending, intent.DedupeID, wanted, outcome.failure); cutoff != nil {
				// The process's exit cut the publish short: an attempt a reply answered meanwhile is
				// settled as the reply left it, with the receipt the reply owes, and one still
				// pending is left with its intent for a later try (relaySettleInput.answeredOnly).
				settled, err := s.settleRelayIntent(ctx, relaySettleInput{
					intent: intent, claim: pending.attemptClaim, updateAttempt: true, answeredOnly: true,
					message: &message, actor: actor, title: pending.resolved.title,
				}, fence)
				if err != nil || settled.Settled {
					return settled, err
				}
				return model.IntentOutcome{}, cutoff
			}
		}
		claimLost = !stillHeld
	}

	// The send, or the queue for a session the listener has no record of, is answered and not
	// tried again: hand the turn on, so the next intent's send goes while this one settles. A
	// queue the lost claim skipped reached nobody, and the message is another sender's to deliver
	// now: handing the turn on here would let the next intent's send reach the session before it.
	// Its turn is left to the outbox's release once the relay returns (relayWithTurn in
	// internal/dispatch/outbox), as sent only where the settle below settled the intent.
	if !claimLost {
		model.SendTurnOf(ctx).Release(true)
	}
	attemptState, failure := deliveryOutcome(outcome.failure, outcome.queued)
	return s.settleRelayIntent(ctx, relaySettleInput{
		intent:        intent,
		claim:         pending.attemptClaim,
		intentState:   intentStateForOutcome(outcome),
		attemptState:  attemptState,
		envelopeID:    outcome.envelopeID,
		duplicate:     outcome.duplicate,
		failure:       failure,
		updateAttempt: true,
		message:       &message,
		actor:         actor,
		title:         pending.resolved.title,
		answered:      &listenerAnswered{sessionID: &pending.resolved.attemptSessionID},
	}, fence)
}

// inspectAndClaimMessageIntent checks the message or broadcast copy's attempt row and re-takes
// the relay's claim in one short transaction, as inspectAndClaimCommentIntent does for a mention
// (Decision 1): a settled attempt is done, a claim another sender holds live leaves the attempt
// to that sender (intentClaimHeldHere), a deleted message is refused, and otherwise both rows
// carry the claim this try renewed.
func (s *server) inspectAndClaimMessageIntent(
	ctx context.Context, intent model.DeliveryIntent,
) (relayAttemptState, model.MessageDelivery, *string, bool, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return relayAttemptState{}, model.MessageDelivery{}, nil, false, err
	}
	defer tx.Rollback(ctx)

	var urgency *string
	var connectedOnly, deleted bool
	attempt, err := scanMessageDelivery(tx.QueryRow(ctx, `
		select `+messageDeliveryColumns+`,
		       d.urgency, `+model.ConnectedOnlySQL+`,
		       coalesce((select m.deleted_at is not null from messages m where m.id = d.message_id), true)
		from message_deliveries d
		where d.message_id = $1 and d.attempt = $2
		for update
	`, intent.PostID, intent.Attempt), &urgency, &connectedOnly, &deleted)
	if errors.Is(err, pgx.ErrNoRows) {
		return relayAttemptState{done: true, doneState: model.IntentRefused}, model.MessageDelivery{}, nil, false, nil
	}
	if err != nil {
		return relayAttemptState{}, model.MessageDelivery{}, nil, false, err
	}

	if attempt.State != model.DeliveryStatePending {
		return relayAttemptState{
			done:      true,
			doneState: attemptStateToIntentState(attempt.State),
		}, attempt, urgency, connectedOnly, nil
	}

	// The attempt row is locked by the read above, so the claim this statement reads on the
	// intent and the one it writes on both rows are one act.
	var renewed time.Time
	if err := tx.QueryRow(ctx, intentClaimMirrorSQL("message_deliveries", "",
		`message_id = $1 and attempt = $2 and state = 'pending'
			  and `+intentClaimHeldHere("$3"), "claimed_at", "$3"),
		intent.PostID, intent.Attempt, intent.ID).Scan(&renewed); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return relayAttemptState{heldByOther: true}, attempt, urgency, connectedOnly, nil
		}
		return relayAttemptState{}, model.MessageDelivery{}, nil, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return relayAttemptState{}, model.MessageDelivery{}, nil, false, err
	}

	state := relayAttemptState{claim: attemptClaim{attempt: attempt.Attempt, claimedAt: renewed}}
	if deleted {
		state.refuseReason = deletedPostDeliveryError
	}
	return state, attempt, urgency, connectedOnly, nil
}

// prepareMessageIntentSend pins session_id on message_deliveries (if unpinned), renews claimed_at
// on both message_deliveries and delivery_intents, reloads the message body for an issue message,
// and builds the delivery frame with finishPendingMessageDelivery.
func (s *server) prepareMessageIntentSend(
	ctx context.Context,
	intent model.DeliveryIntent,
	message model.Message,
	resolved ResolvedMention,
	claim attemptClaim,
	urgency *string,
	connectedOnly bool,
) (pendingMessageDelivery, bool, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return pendingMessageDelivery{}, false, err
	}
	defer tx.Rollback(ctx)

	if message.IssueKey != nil {
		var deleted bool
		if err := tx.QueryRow(ctx, `
			select body, edited_at, deleted_at is not null from messages where id = $1
		`, message.ID).Scan(&message.Body, &message.EditedAt, &deleted); err != nil {
			return pendingMessageDelivery{}, false, err
		}
		if deleted {
			return pendingMessageDelivery{}, false, nil
		}
	}

	pending := pendingMessageDelivery{
		attemptClaim:  claim,
		resolved:      resolved,
		urgency:       urgency,
		connectedOnly: connectedOnly,
	}
	held, err := renewMessageIntentClaimTx(ctx, tx, message.ID, intent.ID, &pending)
	if err != nil {
		return pendingMessageDelivery{}, false, err
	}
	if !held {
		return pendingMessageDelivery{}, false, nil
	}
	if err := finishPendingMessageDelivery(ctx, tx, s, message, nil, &pending); err != nil {
		return pendingMessageDelivery{}, false, err
	}
	return pending, true, nil
}

// messageIntentClaimSQL is the statement each of the relay's two later writes of a message
// attempt's claim runs - the prepare's, and the re-check before a queue for a session the listener
// has no record of (intentClaimMirrorSQL, Decision 1): it renews claimed_at on message_deliveries,
// pins a row still unpinned to $3, mirrors that same claim onto the delivery intent $4 names and
// stamps its first try, and answers the row's claim and session. $1 is the message and $2 the
// attempt. The re-check comes after the relay's wait for its turn (model.SendTurn) and its send,
// which together can last longer than the age at which the outbox renews a pending intent's claim
// (renewPendingIntentClaims in internal/dispatch/outbox), so it takes the attempt while it carries
// the intent's own claim, renewed or not, or a claim no sender holds (intentClaimHeldHere), as the
// relay's first claim does. Another sender's live claim, or a settled attempt, matches no row.
var messageIntentClaimSQL = intentClaimMirrorSQL("message_deliveries",
	`,
			    session_id = coalesce(nullif(session_id, ''), $3)`,
	`message_id = $1 and attempt = $2 and state = 'pending' and `+intentClaimHeldHere("$4"),
	"claimed_at, session_id", "$4")

// renewMessageIntentClaimTx runs messageIntentClaimSQL on tx for pending's attempt of messageID,
// under the attempt row's lock (lockMessageAttemptTx), writing the renewed claim and the session
// the row names onto pending. held is true while the attempt carries the intent's own claim,
// renewed by the outbox or not, or a claim no sender holds; it is false, with pending untouched,
// when another sender holds the attempt's claim live or the attempt was answered or settled by its
// post's delete meanwhile, and the settle that follows reads which.
func renewMessageIntentClaimTx(
	ctx context.Context, tx pgx.Tx, messageID, intentID string, pending *pendingMessageDelivery,
) (held bool, err error) {
	if err := lockMessageAttemptTx(ctx, tx, messageID, pending.attempt); err != nil {
		return false, err
	}
	var claimedAt time.Time
	var sessionID string
	err = tx.QueryRow(ctx, messageIntentClaimSQL,
		messageID, pending.attempt, pending.resolved.attemptSessionID, intentID,
	).Scan(&claimedAt, &sessionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	pending.claimedAt, pending.resolved.attemptSessionID = claimedAt, sessionID
	return true, nil
}

// renewMessageIntentClaim is renewMessageIntentClaimTx in a transaction of its own, for the
// relay's re-check of its claim before it queues a message for a session the listener has no
// record of (queueForUnknownSession). It answers pending unchanged, and held = false, where the
// claim is no longer this relay's.
func (s *server) renewMessageIntentClaim(
	ctx context.Context, message model.Message, pending pendingMessageDelivery, intentID string,
) (pendingMessageDelivery, bool, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return pending, false, err
	}
	defer tx.Rollback(ctx)
	next := pending
	held, err := renewMessageIntentClaimTx(ctx, tx, message.ID, intentID, &next)
	if err != nil || !held {
		return pending, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return pending, false, err
	}
	return next, true, nil
}

// lockMessageAttemptTx locks the message attempt's row for the rest of tx, as
// inspectAndClaimMessageIntent's read does, before a write that compares the attempt's claim with
// the intent's (intentClaimHeldHere): lockCommentAttemptTx says why.
func lockMessageAttemptTx(ctx context.Context, tx pgx.Tx, messageID string, attempt int) error {
	_, err := tx.Exec(ctx, `
		select 1 from message_deliveries where message_id = $1 and attempt = $2 for update
	`, messageID, attempt)
	return err
}

// unpinStoppedMessageIntent takes back the session the relay's prepare pinned on a message's
// attempt (pending.resolved.attemptSessionID) once the relay's turn stopped it
// (model.ErrSendTurnStopped), where the attempt named no session when the relay's claim read it
// (pinnedBefore is ""). The relay sends nothing, and its next try, behind the intent before it on
// its chain, routes the message as if this one had never started: to a role's holder at that try,
// not the holder this one found (route in relayMessageIntent). An attempt pinned before this relay
// keeps its pin. The claim and the intent's first-try stamp stay: the relay held the attempt, and
// the listener take-over window counts from that first try.
//
// It writes only while the attempt is pending, still names the session the prepare pinned and
// carries the intent's own claim - the one the prepare left, or the outbox's renewal of it while
// the relay waited for its turn (intentClaimHeldHere) - read under the row's lock
// (lockMessageAttemptTx); an attempt another sender took or settled meanwhile is left as it is. A
// failure is logged and returned as the relay's error, the turn having stopped the intents behind
// it already.
func (s *server) unpinStoppedMessageIntent(
	ctx context.Context, intent model.DeliveryIntent, pinnedBefore string, pending pendingMessageDelivery,
) error {
	pinned := pending.resolved.attemptSessionID
	if pinnedBefore != "" || pinned == "" {
		return nil
	}
	err := func() error {
		tx, err := s.begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		if err := lockMessageAttemptTx(ctx, tx, intent.PostID, pending.attempt); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			update message_deliveries set session_id = ''
			where message_id = $1 and attempt = $2 and state = 'pending' and session_id = $3
			  and `+intentClaimHeldHere("$4"),
			intent.PostID, pending.attempt, pinned, intent.ID,
		); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}()
	if err != nil {
		slog.Error("dispatch: take back the session a message's relay pinned before its turn stopped it",
			"intent", intent.ID, "message", intent.PostID, "attempt", pending.attempt, "error", err)
		return fmt.Errorf("take back the session a message's relay pinned before its turn stopped it: %w", err)
	}
	return nil
}

// newerMessageAttemptInAnotherModeStands reports whether an attempt of the message later than
// the intent's, in a mode other than this attempt's, stands in its place: the one a human's mode
// change from the agent card opens. A failed later attempt leaves this one standing, as a
// mention's later failed attempt leaves its own standing (model.MentionAttemptStandsSQL), and a
// later attempt of this very mode leaves it standing too: that one carries this attempt's own
// key, so the older send goes after it and is answered as the duplicate it is (the outcome
// table's row for an older message intent beside a newer one of the same key). It is one read of
// message_deliveries on the pool, taking no lock and opening no transaction, made with no
// listener call in flight.
func (s *server) newerMessageAttemptInAnotherModeStands(
	ctx context.Context, intent model.DeliveryIntent, mode string,
) (bool, error) {
	var stands bool
	if err := s.deps.Store.Pool.QueryRow(ctx, `
		select exists (
			select 1 from message_deliveries
			where message_id = $1::uuid and attempt > $2 and state <> 'failed' and delivery <> $3
		)
	`, intent.PostID, intent.Attempt, mode).Scan(&stands); err != nil {
		return false, fmt.Errorf("read whether a newer attempt of message %s stands in another mode: %w",
			intent.PostID, err)
	}
	return stands, nil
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
