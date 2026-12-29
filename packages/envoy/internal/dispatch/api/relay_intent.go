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
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire"
)

var (
	intentPastBoundText = fmt.Sprintf("not sent: the relay could not send it within %d hours of its write",
		int(model.IntentMaxRetryAge/time.Hour))
	intentPastBoundUnpublishedText = intentPastBoundText + ", as its event was not published"
	intentPastBoundTriedText       = fmt.Sprintf("delivery may already have been delivered; the relay could not settle it within %d hours of its write",
		int(model.IntentMaxRetryAge/time.Hour))
	neverSentWhy     = fmt.Sprintf("it could not be sent within %d hours of its write", int(model.IntentMaxRetryAge/time.Hour))
	neverAnsweredWhy = fmt.Sprintf("no try was answered within %d hours of its write", int(model.IntentMaxRetryAge/time.Hour))
)

func (s *server) relayIntent(
	ctx context.Context, intent model.DeliveryIntent, turn *model.SendTurn, fence model.Fence,
) (model.IntentOutcome, error) {
	ctx = store.OnRelayPool(ctx)
	outcome, err := s.tryIntent(ctx, intent, turn, fence)
	_, refuse := errors.AsType[*unreadableFirstSend](err)
	if err == nil || (!refuse && (!intent.GivesUp() || !isUndecodable(err))) {
		return outcome, err
	}
	failure := err.Error()
	if earlier := deref(intent.LastError); earlier != "" {
		failure = earlier + "; " + failure
	}
	if refuse {
		failure = unreadableIntentRefusal(intent, err)
	}
	outcome, settleErr := s.endUnreadableIntent(ctx, intent, failure, refuse, fence)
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

type unreadableFirstSend struct{ error }

func (e *unreadableFirstSend) Unwrap() error { return e.error }

func unreadableIntentRefusal(intent model.DeliveryIntent, err error) string {
	return fmt.Sprintf("not sent: Dispatch could not decode %s %s attempt %d for %s: %v",
		intent.PostKind, intent.PostID, intent.Attempt, intent.Target, err)
}

func readBeforeIntentSend[T any](
	ctx context.Context, s *server, intent model.DeliveryIntent, read func(context.Context) (T, error),
) (T, error) {
	value, err := read(ctx)
	if !isUndecodable(err) || intent.GivesUp() || intent.ControllerDelivery != contracts.ControllerDeliveryDeliberate ||
		intent.FirstTriedAt != nil || intent.AttemptCount != 0 {
		return value, err
	}
	now, clockErr := s.relayNow(ctx)
	if clockErr != nil {
		return value, errors.Join(err, clockErr)
	}
	if now.Before(intent.CreatedAt.Add(model.IntentMaxRetryAge)) {
		return value, err
	}
	value, err = read(ctx)
	if isUndecodable(err) {
		return value, &unreadableFirstSend{err}
	}
	return value, err
}

type preparedIntent struct {
	send   resolvedDelivery
	settle *relaySettle
}

func (s *server) tryIntent(
	ctx context.Context, intent model.DeliveryIntent, turn *model.SendTurn, fence model.Fence,
) (model.IntentOutcome, error) {
	attempt := s.relayedAttemptOf(intent)
	settle := func(in relaySettle) (model.IntentOutcome, error) {
		return s.settleRelayIntent(ctx, intent, attempt, in, fence)
	}

	found, err := readBeforeIntentSend(ctx, s, intent, attempt.load)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	if !found {
		return settle(relaySettle{intentState: model.IntentRefused, failure: new(deletedPostDeliveryError)})
	}
	state, err := readBeforeIntentSend(ctx, s, intent, attempt.inspectAndClaim)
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

	prepared, err := readBeforeIntentSend(ctx, s, intent, func(ctx context.Context) (preparedIntent, error) {
		send, instead, err := attempt.prepare(ctx, state.claim)
		return preparedIntent{send: send, settle: instead}, err
	})
	if err != nil {
		if _, refuse := errors.AsType[*unreadableFirstSend](err); refuse {
			return settle(relaySettle{
				claim: state.claim, intentState: model.IntentRefused, attemptState: model.DeliveryStateFailed,
				failure: new(unreadableIntentRefusal(intent, err)), updateAttempt: true,
			})
		}
		return model.IntentOutcome{}, err
	}
	if prepared.settle != nil {
		return settle(*prepared.settle)
	}
	send := prepared.send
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
	if intent.PastRetryBound(now, send.controllerDelivery, attempt.createdAt()) {
		return s.settlePastBoundIntent(ctx, intent, attempt, state.claim, fence)
	}
	var firstTry *time.Time
	stampFirstTry := func(ctx context.Context) error {
		if intent.FirstTriedAt != nil {
			return nil
		}
		err := s.deps.Store.Pool.QueryRow(ctx, stampFirstTrySQL, intent.ID, attempt.preparedClaimAt(), fence.Hold != nil).Scan(&firstTry)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			if undoErr := attempt.undoStopped(ctx); undoErr != nil {
				return undoErr
			}
			return err
		}
		return nil
	}
	message, taskFinding := attempt.(*messageRelay)
	if taskFinding && strings.HasPrefix(intent.DedupeID, taskFixFindingIntentPrefix) {
		send.beforeSend = func(ctx context.Context, target ResolvedMention) error {
			if err := message.validateFixFinding(ctx, target); err != nil {
				return err
			}
			return stampFirstTry(ctx)
		}
	} else if err := stampFirstTry(ctx); err != nil {
		return model.IntentOutcome{}, err
	}
	if outcome, stopped, err := s.searchIntakePrecheck(ctx, intent, send, attempt, state.claim, fence); stopped {
		return outcome, err
	}
	send.deadline = fence.Deadline
	outcome := s.sendResolvedDelivery(ctx, send)
	if outcome.leftUnsent() {
		if firstTry != nil {
			if err := s.clearUnsentFirstTry(ctx, intent.ID, *firstTry, attempt.preparedClaimAt(), fence); err != nil {
				return model.IntentOutcome{}, err
			}
		}
		if undoErr := attempt.undoStopped(ctx); undoErr != nil {
			return model.IntentOutcome{}, undoErr
		}
		return model.IntentOutcome{}, model.ErrFencePassed
	}
	if errors.Is(outcome.beforeSendErr, errSearchIntakeController) {
		return s.settleSearchIntakeRefusal(ctx, intent, attempt, state.claim, fence)
	}
	if errors.Is(outcome.beforeSendErr, errStaleFixFinding) {
		return settle(relaySettle{
			claim: message.pending.attemptClaim, intentState: model.IntentRefused, attemptState: model.DeliveryStateFailed,
			failure: new(errStaleFixFinding.Error()), updateAttempt: true,
		})
	}
	if outcome.beforeSendErr != nil {
		return model.IntentOutcome{}, outcome.beforeSendErr
	}
	outcome.observeDelivered(fence)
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
	if answer.retry {
		return s.recordIntentRetry(ctx, intent, answer.outcome, fence)
	}
	if answer.secondarySend {
		answer.outcome.observeDelivered(fence)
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
	attemptState, failure := deliveryOutcome(intentFailure(intent, answer.outcome), answer.outcome.queued)
	return settle(relaySettle{
		claim:         answer.claim,
		intentState:   intentStateForOutcome(answer.outcome),
		attemptState:  attemptState,
		envelopeID:    answer.outcome.envelopeID,
		duplicate:     answer.outcome.duplicate,
		failure:       failure,
		updateAttempt: true,
		answered:      &answer.answered,
		undelivered:   undeliveredOnAnswer(intent, answer.outcome),
	})
}

type relayedAttempt interface {
	load(ctx context.Context) (found bool, err error)
	inspectAndClaim(ctx context.Context) (relayAttemptState, error)
	prepare(ctx context.Context, claim attemptClaim) (send resolvedDelivery, instead *relaySettle, err error)
	undoStopped(ctx context.Context) error
	endUnreadable(ctx context.Context, tx pgx.Tx, failure string) (state string, lastError *string, err error)
	createdAt() time.Time
	preparedClaimAt() time.Time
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
	outcome       sendOutcome
	claim         attemptClaim
	answered      listenerAnswered
	handOn        bool
	cutoff        error
	secondarySend bool
	retry         bool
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
	undelivered   *rolesend.Account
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
		if in, err = keptDeliveryExpired(ctx, tx, attempt.post(), intent.Target, in); err != nil {
			return model.IntentOutcome{}, err
		}
		intentState, lastError = in.intentState, in.failure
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
	var comment model.CommitComment
	if wrote && in.undelivered != nil {
		if comment, err = s.queueUndelivered(ctx, tx, rolesend.End{
			Role: routeRole(intent.Target), Known: *in.undelivered, Post: attempt.post(), Attempts: []int{intent.Attempt},
		}); err != nil {
			return model.IntentOutcome{}, err
		}
	}
	if err := commitSettledIntent(ctx, tx, intent, intentState, lastError, receiptID, !wrote, fence, comment); err != nil {
		return model.IntentOutcome{}, err
	}
	if receipt != nil {
		s.publish(ctx, event)
	}
	return model.IntentOutcome{Settled: true, State: intentState}, nil
}

func (s *server) endUnreadableIntent(
	ctx context.Context, intent model.DeliveryIntent, failure string, refuse bool, fence model.Fence,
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
	if refuse && state == model.DeliveryStateFailed && deref(lastError) == failure {
		intentState = model.IntentRefused
	}
	if err := commitSettledIntent(ctx, tx, intent, intentState, lastError, nil, true, fence, nil); err != nil {
		return model.IntentOutcome{}, err
	}
	return model.IntentOutcome{Settled: true, State: intentState}, nil
}

// commitSettledIntent ends an intent and commits. An attempt that failed before its intent did shows
// its times from this moment, so attemptEnded asks for the mark that the attempt's own write gives
// the comment list.
func commitSettledIntent(
	ctx context.Context, tx pgx.Tx, intent model.DeliveryIntent, state string, lastError *string, receiptID *int64,
	attemptEnded bool, fence model.Fence, comment model.CommitComment,
) error {
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		b.Queue("settle delivery intent", settleIntentSQL, intent.ID, state, lastError, receiptID)
		b.Queue("notify delivery intent settled", `select pg_notify($1, $2)`,
			model.DeliverySettledChannel, intent.ID)
		if attemptEnded && intent.PostKind == model.IntentPostComment && state == model.IntentFailed {
			b.Queue("mark the comment whose attempt failed before its intent ended", markCommentListSQL, intent.PostID)
		}
		return nil
	}); err != nil {
		return err
	}
	if comment != nil {
		return comment(ctx, fence.Lock)
	}
	if err := fence.Lock(ctx, tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func keptDeliveryExpired(
	ctx context.Context, tx pgx.Tx, post listenerwire.DispatchPost, target string, in relaySettle,
) (relaySettle, error) {
	role := routeRole(target)
	if role == "" || in.attemptState != model.DeliveryStateQueued || in.envelopeID == nil {
		return in, nil
	}
	forwardUnconfirmed, found, err := store.ReadKeptDeliveryExpiry(ctx, tx,
		store.KeptDeliveryExpiry{EnvelopeID: *in.envelopeID, Role: role, PostKind: post.Kind, PostID: post.ID})
	if err != nil || !found {
		return in, err
	}
	in.intentState, in.attemptState, in.envelopeID = model.IntentFailed, model.DeliveryStateFailed, nil
	in.failure, in.undelivered = new(model.KeptDeliveryExpiredError(forwardUnconfirmed)), new(rolesend.TellExpiry(forwardUnconfirmed))
	return in, nil
}

const settleIntentSQL = `
		update delivery_intents
		set state = $2,
		    last_error = $3,
		    settled_at = now(),
		    next_attempt_at = null,
		    receipt_event_id = $4
		where id = $1 and state = 'pending'`

const stampFirstTrySQL = `
		update delivery_intents set first_tried_at = now()
		where id = $1 and state = 'pending' and first_tried_at is null
		returning case when $3::boolean or claimed_at = $2 then first_tried_at end`

const clearUnsentFirstTrySQL = `
		update delivery_intents set first_tried_at = null
		where id = $1 and state = 'pending' and first_tried_at = $2
		  and ($4::boolean or claimed_at = $3)`

const unsentFirstTryCleanupTimeout = time.Second

func (s *server) clearUnsentFirstTry(
	ctx context.Context, intentID string, firstTry, claim time.Time, fence model.Fence,
) error {
	if fence.Hold != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), unsentFirstTryCleanupTimeout)
		defer cancel()
		ctx = cleanup
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, clearUnsentFirstTrySQL, intentID, firstTry, claim, fence.Hold != nil); err != nil {
		return err
	}
	if err := fence.Lock(ctx, tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

const markCommentListSQL = `
		select comment_list_mark(issue_key, artifact_id, id) from comments where id = $1`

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
	if outcome.roleNotKept {
		return now.Sub(attemptCreatedAt) < roleHolderWait
	}
	nextDelay := retry.Delay(intent.AttemptCount + 1)
	if !waitsForItsLimit(outcome) {
		window := cmp.Or(s.deps.ListenerTakeoverWindow, listenerTakeoverWindow)
		firstTried := now
		if intent.FirstTriedAt != nil {
			firstTried = *intent.FirstTriedAt
		}
		return now.Sub(firstTried)+nextDelay <= window
	}
	return now.Sub(intent.CreatedAt)+nextDelay <= model.IntentMaxRetryAge
}

func waitsForItsLimit(outcome sendOutcome) bool {
	return intentMayRetry(outcome) && !outcome.roleNotKept && !strings.HasPrefix(outcome.failure, contracts.NoLiveSession)
}

func intentMayRetry(outcome sendOutcome) bool {
	if outcome.answer != nil {
		return rolesend.DecidePost(*outcome.answer) == rolesend.TryAgain
	}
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
		set next_attempt_at = least($2, created_at + make_interval(secs => $3))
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
	known := rolesend.Account{Arrival: rolesend.NotDelivered, Why: neverSentWhy, Own: true}
	if intent.LastError != nil && *intent.LastError != "" {
		failure = *intent.LastError
		known = rolesend.Tell("", failure)
		if message, ok := attempt.(*messageRelay); ok {
			message.title = message.resolve(ctx).title
		}
	} else {
		if intent.FirstTriedAt != nil {
			failure = intentPastBoundTriedText
			known = rolesend.Account{Arrival: rolesend.MayHaveArrived, Why: neverAnsweredWhy, Own: true}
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
					known.Why += ", as its event was not published"
				} else {
					failure += "; its event was not published"
				}
			}
		}
	}
	return s.settleRelayIntent(ctx, intent, attempt, relaySettle{
		claim: claim, intentState: model.IntentFailed, attemptState: model.DeliveryStateFailed,
		failure: &failure, updateAttempt: true, undelivered: undeliveredToRole(intent, known),
	}, fence)
}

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
		    next_attempt_at = now() + make_interval(secs => $3)
		where id = $1 and state = 'pending'
	`, intent.ID, intentFailure(intent, outcome), delay.Seconds()); err != nil {
		return model.IntentOutcome{}, err
	}
	if err := fence.Lock(ctx, tx); err != nil {
		return model.IntentOutcome{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return model.IntentOutcome{}, err
	}
	return model.IntentOutcome{Retry: true, Error: outcome.failure, AwaitsRoleService: outcome.answer != nil}, nil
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
			set claimed_at = (select claimed_at from att)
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
