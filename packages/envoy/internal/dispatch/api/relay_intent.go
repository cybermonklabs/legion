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

const (
	intentPastBoundFormat      = "not sent: the relay could not send it within %d hours of its write"
	intentPastBoundTriedFormat = "delivery may already have been delivered; the relay could not settle it within %d hours of its write"
)

func (s *server) relayIntent(
	ctx context.Context, intent model.DeliveryIntent, turn *model.SendTurn, fence model.Fence,
) (model.IntentOutcome, error) {
	ctx = store.OnRelayPool(ctx)
	outcome, err := s.tryIntent(ctx, intent, turn, fence)
	if err == nil || !intent.GivesUp() || !isUndecodable(err) {
		return outcome, err
	}
	failure := err.Error()
	if earlier := deref(intent.LastError); earlier != "" {
		failure = earlier + "; " + failure
	}
	outcome, passedOver, settleErr := s.endUnreadableIntent(ctx, intent, failure, fence)
	if passedOver {
		return model.IntentOutcome{}, nil
	}
	if settleErr != nil || !outcome.Settled {
		return model.IntentOutcome{}, errors.Join(err, settleErr)
	}
	slog.Error("dispatch: ended a delivery intent past its bound with no receipt, as its rows cannot be read",
		"intent_id", intent.ID, "post_kind", intent.PostKind, "post_id", intent.PostID, "target", intent.Target,
		"attempt", intent.Attempt, "error", err)
	return outcome, nil
}

func isUndecodable(err error) bool {
	var syntax *json.SyntaxError
	var mistyped *json.UnmarshalTypeError
	var unscannable pgx.ScanArgError
	return errors.As(err, &syntax) || errors.As(err, &mistyped) || errors.As(err, &unscannable)
}

func (s *server) tryIntent(
	ctx context.Context, intent model.DeliveryIntent, turn *model.SendTurn, fence model.Fence,
) (model.IntentOutcome, error) {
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
	case state.passedOver:
		return model.IntentOutcome{}, nil
	case state.heldByOther:
		return s.deferHeldIntent(ctx, intent, attempt.createdAt(), state.heldUntil, fence)
	case state.done:
		return settle(relaySettle{intentState: state.doneState, failure: state.doneError})
	case state.refuseReason != "":
		failure := state.refuseReason
		return settle(relaySettle{
			claim: state.claim, intentState: model.IntentRefused, attemptState: model.DeliveryStateFailed,
			failure: &failure, updateAttempt: true,
		})
	case intent.GivesUp():
		return s.settlePastBoundIntent(ctx, intent, attempt, state, fence)
	}

	send, instead, err := attempt.prepare(ctx, state.claim)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	if instead != nil {
		return settle(*instead)
	}
	switch err := turn.Await(ctx); {
	case errors.Is(err, model.ErrSendTurnStopped):
		if undoErr := attempt.undoStopped(ctx); undoErr != nil {
			return model.IntentOutcome{}, undoErr
		}
		return model.IntentOutcome{}, err
	case err != nil:
		return model.IntentOutcome{}, err
	}
	filtered, outcome := s.prepareDeliveryAudience(ctx, send)
	now, err := s.relayNow(ctx)
	if err != nil {
		if undoErr := attempt.undoStopped(ctx); undoErr != nil {
			return model.IntentOutcome{}, undoErr
		}
		return model.IntentOutcome{}, err
	}
	if !now.Before(state.deadline(intent, attempt.createdAt(), now)) {
		return s.settlePastBoundIntent(ctx, intent, attempt, state, fence)
	}
	if outcome.failure == "" {
		outcome = s.sendResolvedDelivery(ctx, filtered)
		again, err := attempt.numbered(ctx, send, outcome)
		if err != nil {
			return model.IntentOutcome{}, err
		}
		if again != nil {
			if filtered, outcome = s.prepareDeliveryAudience(ctx, *again); outcome.failure == "" {
				outcome = s.sendResolvedDelivery(ctx, filtered)
			}
		}
	}
	fence.Answered()
	if outcome.unknown {
		if err := attempt.recordUnknownResult(ctx); err != nil {
			return model.IntentOutcome{}, err
		}
	}

	if intentMayRetry(outcome) {
		now, err := s.relayNow(ctx)
		if err != nil {
			return model.IntentOutcome{}, err
		}
		deadline := state.deadline(intent, attempt.createdAt(), now)
		if s.intentShouldRetry(intent, attempt.createdAt(), deadline, outcome, now) {
			return s.recordIntentRetry(ctx, intent, outcome.failure, fence)
		}
	}

	answer, err := attempt.answer(ctx, outcome)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	if answer.cutoff != nil {
		settled, err := settle(relaySettle{claim: answer.claim, updateAttempt: true, answeredOnly: true})
		if err != nil || settled.Settled {
			return settled, err
		}
		return model.IntentOutcome{}, answer.cutoff
	}
	if answer.handOn {
		turn.Release(true)
	}
	attemptState, failure := deliveryOutcome(answer.outcome.failure, answer.outcome.queued)
	return settle(relaySettle{
		claim:         answer.claim,
		intentState:   intentStateForOutcome(answer.outcome),
		attemptState:  attemptState,
		envelopeID:    answer.outcome.envelopeID,
		keptSequence:  answer.outcome.keptSequence,
		heldEventID:   answer.outcome.heldEventID,
		duplicate:     answer.outcome.duplicate,
		failure:       failure,
		updateAttempt: true,
		answered:      &answer.answered,
	})
}

type relayedAttempt interface {
	load(ctx context.Context) (found bool, err error)
	inspectAndClaim(ctx context.Context) (relayAttemptState, error)
	prepare(ctx context.Context, claim attemptClaim) (send resolvedDelivery, instead *relaySettle, err error)
	numbered(ctx context.Context, send resolvedDelivery, outcome sendOutcome) (again *resolvedDelivery, err error)
	recordUnknownResult(ctx context.Context) error
	undoStopped(ctx context.Context) error
	endUnreadable(ctx context.Context, tx pgx.Tx, schema sendSchema, failure string) (state string, lastError *string, err error)
	createdAt() time.Time
	answer(ctx context.Context, outcome sendOutcome) (relayAnswer, error)
	post() listenerwire.DispatchPost
	ownerEvent() model.Event
	lockRow(ctx context.Context, tx pgx.Tx) error
	settleRow(ctx context.Context, tx pgx.Tx, in relaySettle) (settledAttempt, error)
	readRow(ctx context.Context, tx pgx.Tx, claim attemptClaim) (row settledAttempt, mine bool, err error)
}

func (s *server) relayedAttemptOf(intent model.DeliveryIntent) relayedAttempt {
	if intent.PostKind == model.IntentPostComment {
		return &commentRelay{s: s, intent: intent}
	}
	return &messageRelay{s: s, intent: intent}
}

type relayAttemptState struct {
	done        bool
	doneState   string
	doneError   *string
	heldByOther bool
	heldUntil   time.Time
	passedOver  bool
	// refuseReason is non-empty when the attempt cannot be sent and must be settled failed with
	refuseReason string
	claim        attemptClaim
	firstTried   *time.Time
}

func (s relayAttemptState) deadline(intent model.DeliveryIntent, attemptCreatedAt, now time.Time) time.Time {
	intent.FirstTriedAt = cmp.Or(s.firstTried, intent.FirstTriedAt)
	return intent.RetryDeadline(attemptCreatedAt, now)
}

func passedOverThenDone(
	ctx context.Context, tx pgx.Tx, read string, args []any, state string, failure *string,
) (relayAttemptState, bool, error) {
	var left, waits bool
	if err := tx.QueryRow(ctx, read, args...).Scan(&left, &waits); err != nil {
		return relayAttemptState{}, false, err
	}
	switch {
	case left:
		return relayAttemptState{passedOver: true}, true, nil
	case state != model.DeliveryStatePending:
		return relayAttemptState{done: true, doneState: attemptStateToIntentState(state), doneError: failure}, true, nil
	case waits:
		return relayAttemptState{passedOver: true}, true, nil
	}
	return relayAttemptState{}, false, nil
}

type relayAnswer struct {
	outcome  sendOutcome
	claim    attemptClaim
	answered listenerAnswered
	handOn   bool
	cutoff   error
}

type relaySettle struct {
	claim         attemptClaim
	intentState   string
	attemptState  string
	envelopeID    *string
	keptSequence  uint64
	heldEventID   string
	shown         bool
	duplicate     bool
	failure       *string
	updateAttempt bool
	answeredOnly  bool
	answered      *listenerAnswered
}

type listenerAnswered struct {
	sessionID    *string
	resolveError *string
}

type settledAttempt struct {
	state     string
	error     *string
	replied   bool
	sessionID string
	createdAt time.Time
	receipt   model.Event
	reached   bool
}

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
		if err := s.deps.Events.LockOwners(ctx, tx, attempt.ownerEvent()); err != nil {
			return model.IntentOutcome{}, err
		}
		if _, err := store.EnterPostAttemptWrite(ctx, tx, nil); err != nil {
			return model.IntentOutcome{}, err
		}
		expired, err := keptDeliveryExpired(ctx, tx, attempt.post(), intent.Target, in)
		if err != nil {
			return model.IntentOutcome{}, err
		}
		if expired != nil {
			in.attemptState, in.failure, in.envelopeID, in.keptSequence = model.DeliveryStateFailed, expired, nil, 0
			intentState, lastError = model.IntentFailed, expired
		}
		if in.heldEventID != "" {
			if err := attempt.lockRow(ctx, tx); err != nil {
				return model.IntentOutcome{}, err
			}
			reported, err := store.ReadDeliveryFrameReport(ctx, tx, attempt.post().ID, in.heldEventID)
			if err != nil {
				return model.IntentOutcome{}, err
			}
			in.shown = reported.ShownAsComment
			if reported.WithheldReason != "" {
				in.attemptState, in.failure, in.envelopeID, in.keptSequence = model.DeliveryStateFailed, &reported.WithheldReason, nil, 0
				intentState, lastError = model.IntentFailed, in.failure
			}
		}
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
	var receiptID *int64
	if receipt != nil {
		receiptID = &event.ID
	}
	if err := commitSettledIntent(ctx, tx, intent.ID, intentState, lastError, receiptID, fence); err != nil {
		return model.IntentOutcome{}, err
	}
	if receipt != nil {
		s.publish(ctx, event)
	}
	return model.IntentOutcome{Settled: true, State: intentState}, nil
}

func (s *server) endUnreadableIntent(
	ctx context.Context, intent model.DeliveryIntent, failure string, fence model.Fence,
) (outcome model.IntentOutcome, passedOver bool, err error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return model.IntentOutcome{}, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	_, schema, err := s.enterAttemptWrite(ctx, tx)
	if err != nil {
		return model.IntentOutcome{}, false, err
	}
	if err := tx.QueryRow(ctx, `
		select exists (select 1 from delivery_intents i where i.id = $1 and `+model.IntentPassedOverSQL(schema.witness, "i")+`)
	`, intent.ID).Scan(&passedOver); err != nil || passedOver {
		return model.IntentOutcome{}, passedOver, err
	}
	state, lastError, err := s.relayedAttemptOf(intent).endUnreadable(ctx, tx, schema, failure)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		state, lastError = model.DeliveryStateFailed, &failure
	case err != nil:
		return model.IntentOutcome{}, false, err
	case state == model.DeliveryStatePending:
		return model.IntentOutcome{}, false, nil
	}
	intentState := attemptStateToIntentState(state)
	if err := commitSettledIntent(ctx, tx, intent.ID, intentState, lastError, nil, fence); err != nil {
		return model.IntentOutcome{}, false, err
	}
	return model.IntentOutcome{Settled: true, State: intentState}, false, nil
}

func commitSettledIntent(
	ctx context.Context, tx pgx.Tx, intentID, state string, lastError *string, receiptID *int64, fence model.Fence,
) error {
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		b.Queue("settle delivery intent", settleIntentSQL, intentID, state, lastError, receiptID)
		b.Queue("notify delivery intent settled", `select pg_notify($1, $2)`,
			model.DeliverySettledChannel, intentID)
		return nil
	}); err != nil {
		return err
	}
	if err := fence.Lock(ctx, tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func keptDeliveryExpired(
	ctx context.Context, tx pgx.Tx, post listenerwire.DispatchPost, target string, in relaySettle,
) (*string, error) {
	role := routeRole(target)
	if role == "" || in.attemptState != model.DeliveryStateQueued || in.envelopeID == nil {
		return nil, nil
	}
	end := store.KeptDeliveryExpiry{EnvelopeID: *in.envelopeID, Role: role, PostKind: post.Kind, PostID: post.ID}
	var forwardUnconfirmed, found bool
	var err error
	if in.keptSequence != 0 {
		forwardUnconfirmed, found, err = store.ReadKeptDeliveryCopyExpiry(ctx, tx, end, in.keptSequence)
	} else {
		forwardUnconfirmed, found, err = store.ReadKeptDeliveryExpiry(ctx, tx, end)
	}
	if err != nil || !found {
		return nil, err
	}
	return new(model.KeptDeliveryExpiredError(forwardUnconfirmed)), nil
}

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

func (s *server) intentShouldRetry(
	intent model.DeliveryIntent, attemptCreatedAt, deadline time.Time, outcome sendOutcome, now time.Time,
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
	return !now.Add(nextDelay).After(deadline)
}

func intentMayRetry(outcome sendOutcome) bool {
	return outcome.failure != "" && (outcome.roleNotKept || retryableDeliveryFailure(outcome.failure))
}

func (s *server) deferHeldIntent(
	ctx context.Context, intent model.DeliveryIntent, attemptCreatedAt, until time.Time, fence model.Fence,
) (model.IntentOutcome, error) {
	now, err := s.relayNow(ctx)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	wake := until
	if bound := intent.RetryDeadline(attemptCreatedAt, now); bound.After(now) && bound.Before(wake) {
		wake = bound
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `
		update delivery_intents
		set next_attempt_at = $2
		where id = $1 and state = 'pending' and (next_attempt_at is null or next_attempt_at <= now())
	`, intent.ID, wake); err != nil {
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

func (s *server) settlePastBoundIntent(
	ctx context.Context, intent model.DeliveryIntent, attempt relayedAttempt, state relayAttemptState, fence model.Fence,
) (model.IntentOutcome, error) {
	var failure string
	if intent.LastError != nil && *intent.LastError != "" {
		failure = *intent.LastError
		if message, ok := attempt.(*messageRelay); ok {
			message.title = message.resolve(ctx).title
		}
	} else {
		created := attempt.createdAt()
		bound := model.IntentSendWindow
		if state.deadline(intent, created, state.claim.claimedAt).Before(intent.WindowBound(created)) {
			bound = model.IntentMaxRetryAge
		}
		first := cmp.Or(state.firstTried, intent.FirstTriedAt)
		triedBefore := first != nil && first.Before(state.claim.claimedAt)
		failure = fmt.Sprintf(intentPastBoundFormat, int(bound/time.Hour))
		if triedBefore {
			failure = fmt.Sprintf(intentPastBoundTriedFormat, int(bound/time.Hour))
		}
		if intent.Attempt == 1 && intent.EventID != nil {
			var unpublished bool
			if err := s.deps.Store.Pool.QueryRow(ctx, `
				select exists (select 1 from events where id = $1 and published_at is null)
			`, *intent.EventID).Scan(&unpublished); err != nil {
				return model.IntentOutcome{}, err
			}
			if unpublished {
				if triedBefore {
					failure += "; its event was not published"
				} else {
					failure += ", as its event was not published"
				}
			}
		}
	}
	return s.settleRelayIntent(ctx, intent, attempt, relaySettle{
		claim: state.claim, intentState: model.IntentFailed, attemptState: model.DeliveryStateFailed,
		failure: &failure, updateAttempt: true,
	}, fence)
}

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
			returning first_tried_at
		)
		select ` + columns + `, (select first_tried_at from upd) from att`
}

func intentClaimHeldHere(intentParam string) string {
	return `(claimed_at is not distinct from (select claimed_at from delivery_intents where id = ` +
		intentParam + `) or ` + model.DeliveryClaimFreeSQL + `)`
}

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
