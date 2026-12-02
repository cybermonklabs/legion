package api

import (
	"cmp"
	"context"
	"encoding/json"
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
)

// intentMaxRetryAge is how long, from an intent's creation, the relay keeps retrying transport
// failures before giving up and settling failed with the last error (dispatch://INFRA-7343, plan
// v9 outcome table).
const intentMaxRetryAge = 24 * time.Hour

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
func (s *server) relayIntent(
	ctx context.Context,
	intent model.DeliveryIntent,
	fence func(context.Context, pgx.Tx) error,
) (model.IntentOutcome, error) {
	if intent.PostKind == model.IntentPostComment {
		return s.relayCommentIntent(ctx, intent, fence)
	}
	return s.relayMessageIntent(ctx, intent, fence)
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
	// receipt is the comment.delivery or message.delivery event to append when updateAttempt
	// writes the attempt row.
	receipt model.Event
	// answeredReceipt builds the owed receipt when updateAttempt finds the attempt was answered
	// by a session reply under this sender's claim (settleDeliveryAttempt's answered branch).
	answeredComment *model.Comment
	answeredMessage *model.Message
	answeredActor   model.Actor
	answeredTitle   string
}

// settleRelayIntent is the one settle transaction for both post kinds (F-dispatch-server-318,
// plan v9 W4): it locks the post's event owner (events.Broker.LockOwners), calls fence (the
// outbox's lockPublisherHold), updates the attempt row (state-guarded on state = 'pending' and
// claimed_at = claim.claimedAt), updates delivery_intents, appends the receipt and
// graphstore.QueueReached in one WriteBatch, notifies dispatch_delivery_settled with the intent's
// id, commits, and publishes the receipt on the in-process broker.
//
// When updateAttempt is false (the attempt was already settled by another sender), it calls fence,
// marks delivery_intents settled with intentState, notifies dispatch_delivery_settled, and appends
// no second receipt.
//
// A store-writer call site (store/storetest/lockstep/sites.go): LockOwners runs before the
// attempt update, the receipt append and QueueReached run in one WriteBatch, matching the lock
// order of completeCommentDelivery and completeMessageDelivery.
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

	if !in.updateAttempt {
		if fence != nil {
			if err := fence(ctx, tx); err != nil {
				return model.IntentOutcome{}, err
			}
		}
		if err := markIntentSettledTx(ctx, tx, in.intent.ID, in.intentState, in.failure); err != nil {
			return model.IntentOutcome{}, err
		}
		if err := notifyIntentSettledTx(ctx, tx, in.intent.ID); err != nil {
			return model.IntentOutcome{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return model.IntentOutcome{}, err
		}
		return model.IntentOutcome{Settled: true, State: in.intentState}, nil
	}

	if err := s.deps.Events.LockOwners(ctx, tx, in.receipt); err != nil {
		return model.IntentOutcome{}, err
	}
	if fence != nil {
		if err := fence(ctx, tx); err != nil {
			return model.IntentOutcome{}, err
		}
	}

	var wrote bool
	var receipt model.Event
	var appendReceipt bool
	var reachedState, reachedSession string
	var reachedAt time.Time
	intentState := in.intentState
	lastError := in.failure

	if in.intent.PostKind == model.IntentPostComment {
		var settled model.CommentDelivery
		if in.clearClaim {
			settled, err = scanCommentDelivery(tx.QueryRow(ctx, `
				update comment_deliveries d
				set state = $5, error = $6, claimed_at = null,
				    session_id = coalesce(d.session_id, case when d.target like 'session:%' then substring(d.target from 9) end)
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
			settled, err = scanCommentDelivery(tx.QueryRow(ctx, `
				update comment_deliveries d
				set envelope_id = $5, state = $6, error = $7, duplicate = $8
				from delivery_intents i
				where i.id = $9 and i.state = 'pending'
				  and d.comment_id = $1 and d.target = $2 and d.attempt = $3
				  and d.state = 'pending'
				  and (d.claimed_at = $4 or d.claimed_at = i.claimed_at)
				returning d.comment_id::text, d.target, d.attempt, d.delivery, d.session_id, d.envelope_id, d.duplicate, d.state, d.error, d.resolve_error, d.reply_id::text, d.created_at`,
				in.intent.PostID, in.intent.Target, in.claim.attempt, in.claim.claimedAt,
				in.envelopeID, in.attemptState, in.failure, in.duplicate, in.intent.ID,
			))
		}
		switch {
		case err == nil:
			wrote = true
			appendReceipt = true
			receipt = commentDeliveryReceipt(*in.answeredComment, in.answeredActor, settled)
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
				receipt = commentDeliveryReceipt(*in.answeredComment, in.answeredActor, existing)
			}
		default:
			return model.IntentOutcome{}, err
		}
	} else {
		settled, err := scanMessageDelivery(tx.QueryRow(ctx, `
			update message_deliveries d
			set envelope_id = $4, state = $5, error = $6, duplicate = $7
			from delivery_intents i
			where i.id = $8 and i.state = 'pending'
			  and d.message_id = $1 and d.attempt = $2
			  and d.state = 'pending'
			  and (d.claimed_at = $3 or d.claimed_at = i.claimed_at)
			returning d.message_id::text, d.attempt, d.delivery, d.session_id, d.envelope_id, d.duplicate, d.state, d.error, d.reply_id::text, d.created_at, d.requested_by, d.accepted_at, d.accepted_as`,
			in.intent.PostID, in.claim.attempt, in.claim.claimedAt,
			in.envelopeID, in.attemptState, in.failure, in.duplicate, in.intent.ID,
		))
		switch {
		case err == nil:
			wrote = true
			appendReceipt = true
			receipt = messageDeliveryReceipt(*in.answeredMessage, in.answeredActor, settled, in.answeredTitle)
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
				receipt = messageDeliveryReceipt(*in.answeredMessage, in.answeredActor, existing, in.answeredTitle)
			}
		default:
			return model.IntentOutcome{}, err
		}
	}

	var event model.Event
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		if appendReceipt {
			if err := s.deps.Events.QueueAppend(b, receipt, func(written model.Event) { event = written }); err != nil {
				return err
			}
			if wrote && !in.clearClaim {
				if err := graphstore.QueueReached(b, reachedState, reachedSession, in.answeredActor, reachedAt, graphstore.LatestEvent); err != nil {
					return err
				}
			}
		}
		b.Queue("settle delivery intent", `
			update delivery_intents
			set state = $2,
			    last_error = $3,
			    settled_at = now(),
			    next_attempt_at = null
			where id = $1 and state = 'pending'
		`, in.intent.ID, intentState, lastError)
		b.Queue("notify delivery intent settled", `select pg_notify($1, $2)`,
			model.DeliverySettledChannel, in.intent.ID)
		return nil
	}); err != nil {
		return model.IntentOutcome{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return model.IntentOutcome{}, err
	}
	if appendReceipt {
		s.publish(ctx, event)
	}
	return model.IntentOutcome{Settled: true, State: intentState}, nil
}

func markIntentSettledTx(ctx context.Context, tx pgx.Tx, intentID, state string, lastError *string) error {
	_, err := tx.Exec(ctx, `
		update delivery_intents
		set state = $2,
		    last_error = $3,
		    settled_at = now(),
		    next_attempt_at = null
		where id = $1 and state = 'pending'
	`, intentID, state, lastError)
	return err
}

func notifyIntentSettledTx(ctx context.Context, tx pgx.Tx, intentID string) error {
	_, err := tx.Exec(ctx, `select pg_notify($1, $2)`, model.DeliverySettledChannel, intentID)
	return err
}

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

// intentRetryBound decides whether a failed relay try of intent should be retried on the outbox's
// back-off rather than settled now, by the outcome table (plan v9 W4):
//   - role_not_kept: retried while the attempt is within roleHolderWait (bus.KeptRoleWindow, 1 h)
//     of attemptCreatedAt;
//   - no live session: retried while the next try (at retry.Delay(nextAttemptCount)) still starts
//     inside the listener take-over window (listenerTakeoverWindow or Deps.ListenerTakeoverWindow),
//     counted from the intent's first try (intent.CreatedAt on the server's clock);
//   - transport failure (unreachable / outage, receipt timeout, maybe_stored, account token):
//     retried while the next try still starts within intentMaxRetryAge (24 h) of intent.CreatedAt;
//   - any other failure (listener not configured, 403 mode refused, does not advertise, 409 stopped,
//     400, etc.): settled at once.
func (s *server) intentShouldRetry(
	intent model.DeliveryIntent, attemptCreatedAt time.Time, outcome sendOutcome, now time.Time,
) bool {
	if outcome.failure == "" {
		return false
	}
	nextDelay := retry.Delay(intent.AttemptCount + 1)
	if outcome.roleNotKept {
		return now.Sub(attemptCreatedAt) < roleHolderWait
	}
	if !retryableDeliveryFailure(outcome.failure) {
		return false
	}
	if strings.HasPrefix(outcome.failure, noLiveSessionPrefix) {
		window := cmp.Or(s.deps.ListenerTakeoverWindow, listenerTakeoverWindow)
		return now.Sub(intent.CreatedAt)+nextDelay <= window
	}
	// Transport failure: unreachable/outage, receipt timeout, maybe_stored, account token.
	return now.Sub(intent.CreatedAt)+nextDelay <= intentMaxRetryAge
}

// recordIntentRetry records a retryable failure on delivery_intents (attempt_count, last_error,
// next_attempt_at by retry.Delay) and returns a retryable IntentOutcome. The outbox's event batch
// or intent pass sees Outcome.Retry == true and backs off its event or moves on to the next key.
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
			intent:          intent,
			claim:           state.claim,
			intentState:     model.IntentRefused,
			attemptState:    model.DeliveryStateFailed,
			failure:         &failure,
			clearClaim:      state.superseded,
			updateAttempt:   true,
			receipt:         commentDeliveryReceipt(comment, comment.Author, attempt),
			answeredComment: &comment,
			answeredActor:   comment.Author,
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
	// re-resolution, matching deliverResolvedCommentMention's takeover retry.
	target := ResolvedMention{Target: intent.Target, Delivery: attempt.Delivery}
	resolveFrom := &attempt
	if intent.AttemptCount > 0 && attempt.SessionID == nil {
		resolveFrom = nil
	}
	target, resolveError := s.mentionResolutionFor(ctx, target, resolveFrom)
	recorded, renewed, held, err := s.recordCommentIntentResolution(ctx, intent, comment, target, state.claim, resolveError)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	if !held {
		// Another sender or delete moved the claim while resolving: check the row in settle.
		return s.settleRelayIntent(ctx, relaySettleInput{
			intent:          intent,
			claim:           state.claim,
			intentState:     model.IntentFailed,
			attemptState:    model.DeliveryStateFailed,
			updateAttempt:   true,
			receipt:         commentDeliveryReceipt(comment, comment.Author, recorded),
			answeredComment: &comment,
			answeredActor:   comment.Author,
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
	outcome := s.sendResolvedDelivery(ctx, target, target.Target, comment.Body, intent.DedupeID, nil, wanted, frame, false)

	now, err := s.relayNow(ctx)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	if s.intentShouldRetry(intent, recorded.CreatedAt, outcome, now) {
		return s.recordIntentRetry(ctx, intent, outcome.failure, nil)
	}

	attemptState, failure := deliveryOutcome(outcome.failure, outcome.queued)
	return s.settleRelayIntent(ctx, relaySettleInput{
		intent:          intent,
		claim:           renewed,
		intentState:     intentStateForOutcome(outcome),
		attemptState:    attemptState,
		envelopeID:      outcome.envelopeID,
		duplicate:       outcome.duplicate,
		failure:         failure,
		updateAttempt:   true,
		receipt:         commentDeliveryReceipt(comment, comment.Author, recorded),
		answeredComment: &comment,
		answeredActor:   comment.Author,
	}, fence)
}

// inspectAndClaimCommentIntent checks the comment mention attempt row and re-takes the relay's
// claim in one short transaction (Decision 1):
//   - if the attempt is already settled, reports done with its state;
//   - if another sender holds the claim (claimed_at != intent.ClaimedAt), reports heldByOther;
//   - if the comment was deleted, the mention removed, the document gone, or a later attempt
//     delivered the mention, re-takes the claim and reports refuseReason;
//   - otherwise renews claimed_at on both comment_deliveries and delivery_intents to the same
//     now() value.
func (s *server) inspectAndClaimCommentIntent(
	ctx context.Context, intent model.DeliveryIntent, comment model.Comment,
) (relayAttemptState, model.CommentDelivery, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return relayAttemptState{}, model.CommentDelivery{}, err
	}
	defer tx.Rollback(ctx)

	var claimedAt *time.Time
	var deliveredLater, mentionExists, documentLive bool
	var commentDeleted bool
	attempt, err := scanCommentDelivery(tx.QueryRow(ctx, `
		select `+commentDeliveryColumns+`,
		       d.claimed_at,
		       `+model.MentionAttemptDeliveredLaterSQL("d")+`,
		       exists (select 1 from comment_mentions cm where cm.comment_id = d.comment_id and cm.target = d.target),
		       exists (
		           select 1 from comments c
		           where c.id = d.comment_id and (
		               c.issue_key is not null
		               or exists (select 1 from artifacts a where a.id = c.artifact_id and a.issue_key is null)
		           )
		       ),
		       coalesce((select c.deleted_at is not null from comments c where c.id = d.comment_id), true)
		from comment_deliveries d
		where d.comment_id = $1 and d.target = $2 and d.attempt = $3
		for update
	`, intent.PostID, intent.Target, intent.Attempt), &claimedAt, &deliveredLater, &mentionExists, &documentLive, &commentDeleted)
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

	if !sameClaim(claimedAt, intent.ClaimedAt) {
		return relayAttemptState{heldByOther: true}, attempt, nil
	}

	var renewed time.Time
	if err := tx.QueryRow(ctx, `
		with stamp as (select now() as at),
		att as (
			update comment_deliveries set claimed_at = (select at from stamp)
			where comment_id = $1 and target = $2 and attempt = $3 and state = 'pending'
			  and claimed_at is not distinct from $4
			returning claimed_at
		),
		upd as (
			update delivery_intents set claimed_at = (select claimed_at from att)
			where id = $5 and state = 'pending' and exists (select 1 from att)
		)
		select claimed_at from att
	`, intent.PostID, intent.Target, intent.Attempt, claimedAt, intent.ID).Scan(&renewed); err != nil {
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
	case !documentLive:
		state.refuseReason = undeliverableDocumentGone
	case !mentionExists:
		state.refuseReason = undeliverableMentionGone
	case deliveredLater:
		state.refuseReason = mentionSupersededError
		state.superseded = true
	}
	return state, attempt, nil
}

// recordCommentIntentResolution records the listener resolution on comment_deliveries and renews
// claimed_at on both comment_deliveries and delivery_intents in one statement so the claim stays
// mirrored while the send runs (Decision 1).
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
	renewed := claim
	recorded, err := scanCommentDelivery(tx.QueryRow(ctx, `
		with stamp as (select now() as at),
		att as (
			update comment_deliveries
			set claimed_at = (select at from stamp),
			    delivery = $5,
			    session_id = coalesce(session_id, $6),
			    resolve_error = $7
			where comment_id = $1 and target = $2 and attempt = $3
			  and state = 'pending' and claimed_at = $4
			returning `+commentDeliveryColumns+`, claimed_at
		),
		upd as (
			update delivery_intents set claimed_at = (select claimed_at from att)
			where id = $8 and state = 'pending' and exists (select 1 from att)
		)
		select `+commentDeliveryColumns+`, claimed_at from att
	`, comment.ID, target.Target, claim.attempt, claim.claimedAt, target.Delivery, target.SessionID, resolveError, intent.ID),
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
			intent:          intent,
			claim:           state.claim,
			intentState:     model.IntentRefused,
			attemptState:    model.DeliveryStateFailed,
			failure:         &failure,
			updateAttempt:   true,
			receipt:         messageDeliveryReceipt(message, actor, attempt, ""),
			answeredMessage: &message,
			answeredActor:   actor,
		}, fence)
	}

	// Resolve the route with no transaction held: pinned session if the attempt already carries
	// one, otherwise the message's target (messageDeliveryRoute).
	route := messageTarget(message.Target)
	if attempt.SessionID != "" {
		route = "session:" + attempt.SessionID
	}
	resolved := s.resolveMentionTarget(ctx, route, attempt.Delivery, 0)

	// Re-check claim, pin session_id if unpinned, hydrate reply thread, and build the delivery
	// frame, all in one short transaction without holding any listener call.
	pending, held, err := s.prepareMessageIntentSend(ctx, intent, message, resolved, state.claim, urgency, connectedOnly)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	if !held {
		return s.settleRelayIntent(ctx, relaySettleInput{
			intent:          intent,
			claim:           state.claim,
			intentState:     model.IntentFailed,
			attemptState:    model.DeliveryStateFailed,
			updateAttempt:   true,
			receipt:         messageDeliveryReceipt(message, actor, attempt, resolved.title),
			answeredMessage: &message,
			answeredActor:   actor,
			answeredTitle:   resolved.title,
		}, fence)
	}
	message = pending.message
	isConnectedOnly := pending.connectedOnly || isSessionSwitch(message, pending.resolved.Delivery)
	wanted := contracts.ExpectsReplyOptional
	outcome := s.sendResolvedDelivery(
		ctx, pending.resolved, messageTarget(message.Target), message.Body, intent.DedupeID,
		pending.urgency, wanted, pending.frame, isConnectedOnly,
	)

	now, err := s.relayNow(ctx)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	if s.intentShouldRetry(intent, attempt.CreatedAt, outcome, now) {
		return s.recordIntentRetry(ctx, intent, outcome.failure, nil)
	}
	// take-over window is queued by Dispatch itself through Deps.AgentPublisher, after re-checking
	// the claim (Decision 1, queueForUnknownSession).
	if s.mayQueueForUnknownSession(message, pending, isConnectedOnly, outcome.failure) {
		renewed, stillHeld, err := s.holdMessageIntentClaim(ctx, intent, message, pending)
		if err != nil {
			return model.IntentOutcome{}, err
		}
		if stillHeld {
			pending = renewed
			outcome = s.queueForUnknownSession(ctx, message, pending, intent.DedupeID, wanted, outcome.failure)
		}
	}

	attemptState, failure := deliveryOutcome(outcome.failure, outcome.queued)
	return s.settleRelayIntent(ctx, relaySettleInput{
		intent:          intent,
		claim:           pending.attemptClaim,
		intentState:     intentStateForOutcome(outcome),
		attemptState:    attemptState,
		envelopeID:      outcome.envelopeID,
		duplicate:       outcome.duplicate,
		failure:         failure,
		updateAttempt:   true,
		receipt:         messageDeliveryReceipt(message, actor, attempt, pending.resolved.title),
		answeredMessage: &message,
		answeredActor:   actor,
		answeredTitle:   pending.resolved.title,
	}, fence)
}

func (s *server) inspectAndClaimMessageIntent(
	ctx context.Context, intent model.DeliveryIntent,
) (relayAttemptState, model.MessageDelivery, *string, bool, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return relayAttemptState{}, model.MessageDelivery{}, nil, false, err
	}
	defer tx.Rollback(ctx)

	var claimedAt *time.Time
	var urgency *string
	var connectedOnly, deleted bool
	attempt, err := scanMessageDelivery(tx.QueryRow(ctx, `
		select `+messageDeliveryColumns+`,
		       d.claimed_at, d.urgency, `+model.ConnectedOnlySQL+`,
		       coalesce((select m.deleted_at is not null from messages m where m.id = d.message_id), true)
		from message_deliveries d
		where d.message_id = $1 and d.attempt = $2
		for update
	`, intent.PostID, intent.Attempt), &claimedAt, &urgency, &connectedOnly, &deleted)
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

	if !sameClaim(claimedAt, intent.ClaimedAt) {
		return relayAttemptState{heldByOther: true}, attempt, urgency, connectedOnly, nil
	}

	var renewed time.Time
	if err := tx.QueryRow(ctx, `
		with stamp as (select now() as at),
		att as (
			update message_deliveries set claimed_at = (select at from stamp)
			where message_id = $1 and attempt = $2 and state = 'pending'
			  and claimed_at is not distinct from $3
			returning claimed_at
		),
		upd as (
			update delivery_intents set claimed_at = (select claimed_at from att)
			where id = $4 and state = 'pending' and exists (select 1 from att)
		)
		select claimed_at from att
	`, intent.PostID, intent.Attempt, claimedAt, intent.ID).Scan(&renewed); err != nil {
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
	err = tx.QueryRow(ctx, `
		with stamp as (select now() as at),
		att as (
			update message_deliveries
			set claimed_at = (select at from stamp),
			    session_id = coalesce(nullif(session_id, ''), $4)
			where message_id = $1 and attempt = $2
			  and state = 'pending' and claimed_at = $3
			returning claimed_at, session_id
		),
		upd as (
			update delivery_intents set claimed_at = (select claimed_at from att)
			where id = $5 and state = 'pending' and exists (select 1 from att)
		)
		select claimed_at, session_id from att
	`, message.ID, claim.attempt, claim.claimedAt, resolved.attemptSessionID, intent.ID,
	).Scan(&pending.claimedAt, &pending.resolved.attemptSessionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return pendingMessageDelivery{}, false, nil
	}
	if err != nil {
		return pendingMessageDelivery{}, false, err
	}
	if err := finishPendingMessageDelivery(ctx, tx, s, message, nil, &pending); err != nil {
		return pendingMessageDelivery{}, false, err
	}
	return pending, true, nil
}

// holdMessageIntentClaim re-checks and renews the claim on both message_deliveries and
// delivery_intents immediately before queueForUnknownSession publishes a copy.
func (s *server) holdMessageIntentClaim(
	ctx context.Context, intent model.DeliveryIntent, message model.Message, pending pendingMessageDelivery,
) (pendingMessageDelivery, bool, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return pending, false, err
	}
	defer tx.Rollback(ctx)
	renewed := pending
	err = tx.QueryRow(ctx, `
		with stamp as (select now() as at),
		att as (
			update message_deliveries
			set claimed_at = (select at from stamp)
			where message_id = $1 and attempt = $2
			  and state = 'pending' and claimed_at = $3
			returning claimed_at
		),
		upd as (
			update delivery_intents set claimed_at = (select claimed_at from att)
			where id = $4 and state = 'pending' and exists (select 1 from att)
		)
		select claimed_at from att
	`, message.ID, pending.attempt, pending.claimedAt, intent.ID).Scan(&renewed.claimedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return pending, false, nil
	}
	if err != nil {
		return pending, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return pending, false, err
	}
	return renewed, true, nil
}

// sameClaim reports whether the attempt row's claimed_at matches the intent's claimed_at.
func sameClaim(attemptClaim, intentClaim *time.Time) bool {
	if attemptClaim == nil && intentClaim == nil {
		return true
	}
	if attemptClaim == nil || intentClaim == nil {
		return false
	}
	return attemptClaim.Equal(*intentClaim)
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
