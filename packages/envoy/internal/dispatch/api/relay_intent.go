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

var (
	intentPastBoundText = fmt.Sprintf("not sent: the relay could not send it within %d hours of its write",
		int(model.IntentMaxRetryAge/time.Hour))
	intentPastBoundUnpublishedText = intentPastBoundText + ", as its event was not published"
	intentPastBoundTriedText       = fmt.Sprintf("delivery may already have been delivered; the relay could not settle it within %d hours of its write",
		int(model.IntentMaxRetryAge/time.Hour))
)

func (s *server) relayIntent(
	ctx context.Context, intent model.DeliveryIntent, turn *model.SendTurn, fence model.Fence,
) (model.IntentOutcome, error) {
	ctx = store.OnRelayPool(store.WithSystemWork(ctx))
	outcome, err := s.tryIntent(ctx, intent, turn, fence)
	if err == nil || !intent.GivesUp() || !isUndecodable(err) {
		return outcome, err
	}
	failure := err.Error()
	if earlier := deref(intent.LastError); earlier != "" {
		failure = earlier + "; " + failure
	}
	outcome, settleErr := s.endUnreadableIntent(ctx, intent, failure, fence)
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
	if intent.RetryAge(now) >= model.IntentMaxRetryAge {
		return s.settlePastBoundIntent(ctx, intent, attempt, state.claim, fence)
	}
	outcome := s.sendResolvedDelivery(ctx, send)
	fence.Answered()

	if intentMayRetry(outcome) {
		now, err := s.relayNow(ctx)
		if err != nil {
			return model.IntentOutcome{}, err
		}
		if s.intentShouldRetry(intent, attempt.createdAt(), outcome, now) {
			return s.recordIntentRetry(ctx, intent, outcome, fence)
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
	undoStopped(ctx context.Context) error
	endUnreadable(ctx context.Context, tx pgx.Tx, failure string) (state string, lastError *string, err error)
	createdAt() time.Time
	answer(ctx context.Context, outcome sendOutcome) (relayAnswer, error)
	post() listenerwire.DispatchPost
	ownerEvent() model.Event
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
	// refuseReason is non-empty when the attempt cannot be sent and must be settled failed with
	refuseReason string
	claim        attemptClaim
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
		state, failure, envelopeID, err := keptDeliveryExpired(ctx, tx, attempt.post(), intent.Target, in.attemptState, in.failure, in.envelopeID)
		if err != nil {
			return model.IntentOutcome{}, err
		}
		if state != in.attemptState {
			in.attemptState, in.failure, in.envelopeID = state, failure, envelopeID
			intentState, lastError = model.IntentFailed, failure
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
	if err := commitSettledIntent(ctx, tx, intent, intentState, lastError, receiptID, fence); err != nil {
		return model.IntentOutcome{}, err
	}
	if receipt != nil {
		s.publish(ctx, event)
	}
	return model.IntentOutcome{Settled: true, State: intentState}, nil
}

func (s *server) endUnreadableIntent(
	ctx context.Context, intent model.DeliveryIntent, failure string, fence model.Fence,
) (model.IntentOutcome, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	state, lastError, err := s.relayedAttemptOf(intent).endUnreadable(ctx, tx, failure)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		state, lastError = model.DeliveryStateFailed, &failure
	case err != nil:
		return model.IntentOutcome{}, err
	case state == model.DeliveryStatePending:
		return model.IntentOutcome{}, nil
	}
	intentState := attemptStateToIntentState(state)
	if err := commitSettledIntent(ctx, tx, intent, intentState, lastError, nil, fence); err != nil {
		return model.IntentOutcome{}, err
	}
	return model.IntentOutcome{Settled: true, State: intentState}, nil
}

func commitSettledIntent(
	ctx context.Context, tx pgx.Tx, intent model.DeliveryIntent, state string, lastError *string, receiptID *int64, fence model.Fence,
) error {
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		if intent.PausesLane() {
			b.Queue("resume the intents behind the delivery intent", resumeIntentLaneSQL, intent.ID, intent.Target, intent.EventOwner)
		}
		b.Queue("settle delivery intent", settleIntentSQL, intent.ID, state, lastError, receiptID)
		b.Queue("notify delivery intent settled", `select pg_notify($1, $2)`,
			model.DeliverySettledChannel, intent.ID)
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
	intent model.DeliveryIntent, attemptCreatedAt time.Time, outcome sendOutcome, now time.Time,
) bool {
	if !intentMayRetry(outcome) {
		return false
	}
	if outcome.unanswered {
		return true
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
	return intent.RetryAge(now)+nextDelay <= model.IntentMaxRetryAge
}

func intentMayRetry(outcome sendOutcome) bool {
	return outcome.failure != "" && (outcome.roleNotKept || retryableDeliveryFailure(outcome.failure))
}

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
		set next_attempt_at = case when unanswered_since is null
			then least($2, coalesce(retry_from, created_at) + make_interval(secs => $3)) else $2 end
		where id = $1 and state = 'pending' and (next_attempt_at is null or next_attempt_at <= now())
	`, intent.ID, until, model.IntentMaxRetryAge.Seconds()); err != nil {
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
	ctx context.Context, intent model.DeliveryIntent, attempt relayedAttempt, claim attemptClaim, fence model.Fence,
) (model.IntentOutcome, error) {
	failure := intentPastBoundText
	if intent.LastError != nil && *intent.LastError != "" {
		failure = *intent.LastError
		if message, ok := attempt.(*messageRelay); ok {
			message.title = message.resolve(ctx).title
		}
	} else {
		if intent.FirstTriedAt != nil {
			failure = intentPastBoundTriedText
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
					failure = intentPastBoundUnpublishedText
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

// pauseIntentLaneSQL and resumeIntentLaneSQL keep the intents that wait behind intent $1, of its target $2 and owner $3,
// from using up their own RetryAge while it waits for a missing answer: no pass reads them before it. A row that another
// relay holds is skipped, so two relays of a lane cannot lock each other out, and the next try of $1 takes it. The wait of
// an undecided intent is its own, so neither statement takes one.
const (
	pauseIntentLaneSQL = `
		update delivery_intents d
		set unanswered_since = greatest(coalesce(d.retry_from, d.created_at),
			(select head.unanswered_since from delivery_intents head where head.id = $1))
		where d.id in (
			select behind.id from delivery_intents behind
			where behind.id <> $1 and behind.state = 'pending' and behind.unanswered_since is null
			  and behind.target = $2 and coalesce(behind.event_owner, '') = $3
			for update skip locked)`
	resumeIntentLaneSQL = `
		update delivery_intents d
		set retry_from = coalesce(d.retry_from, d.created_at) + (now() - d.unanswered_since), unanswered_since = null
		where d.id in (
			select behind.id from delivery_intents behind
			where behind.id <> $1 and behind.state = 'pending' and behind.unanswered_since is not null
			  and behind.undecided is not true
			  and behind.target = $2 and coalesce(behind.event_owner, '') = $3
			for update skip locked)`
)

func (s *server) recordIntentRetry(
	ctx context.Context, intent model.DeliveryIntent, outcome sendOutcome, fence model.Fence,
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
		    next_attempt_at = now() + make_interval(secs => $3),
		    retry_from = case when $4 or unanswered_since is null then retry_from
		        else coalesce(retry_from, created_at) + (now() - unanswered_since) end,
		    unanswered_since = case when $4 then coalesce(unanswered_since, now()) end,
		    undecided = $5
		where id = $1 and state = 'pending'
	`, intent.ID, outcome.failure, delay.Seconds(), outcome.unanswered, outcome.undecided); err != nil {
		return model.IntentOutcome{}, err
	}
	lane := ""
	switch {
	case outcome.unanswered && !outcome.undecided:
		lane = pauseIntentLaneSQL
	case intent.PausesLane():
		lane = resumeIntentLaneSQL
	}
	if lane != "" {
		if _, err := tx.Exec(ctx, lane, intent.ID, intent.Target, intent.EventOwner); err != nil {
			return model.IntentOutcome{}, err
		}
	}
	if err := fence.Lock(ctx, tx); err != nil {
		return model.IntentOutcome{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return model.IntentOutcome{}, err
	}
	return model.IntentOutcome{Retry: true, Error: outcome.failure, Undecided: outcome.undecided}, nil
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
		)
		select ` + columns + ` from att`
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
