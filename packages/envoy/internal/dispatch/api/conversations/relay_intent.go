package conversations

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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/attempts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	intentPastBoundFormat      = "not sent: the relay could not send it within %d hours of its write"
	intentPastBoundTriedFormat = "delivery " + rolesend.PossiblyDeliveredWords + "; the relay could not settle it within %d hours of its write"
	neverSentWhyFormat         = "it could not be sent within %d hours of its write"
	neverAnsweredWhyFormat     = "no try was answered within %d hours of its write"
)

const unsentTryCleanup = 5 * time.Second

func (s *Server) RelayIntent(
	ctx context.Context, intent model.DeliveryIntent, turn *model.SendTurn, fence model.Fence,
) (relayed model.IntentOutcome, err error) {
	sendMade := false
	relayed, err = s.relayPendingIntent(store.OnRelayPool(ctx), intent, turn, fence, &sendMade)
	switch {
	case sendMade:
	case err != nil:
		err = model.RelayUnsent(err)
	default:
		relayed.Unsent = true
	}
	return relayed, err
}

func (s *Server) relayPendingIntent(
	ctx context.Context, intent model.DeliveryIntent, turn *model.SendTurn, fence model.Fence, sendMade *bool,
) (model.IntentOutcome, error) {
	earlier := core.Deref(intent.LastError)
	outcome, err := s.tryIntent(ctx, intent, turn, fence, false, sendMade)
	if isUndecodable(err) && !intent.GivesUp() {
		now, clockErr := s.relayNow(ctx)
		if clockErr != nil || now.Before(intent.DayEnd()) {
			return outcome, errors.Join(err, clockErr)
		}
		intent.PastBound = true
		if earlier == "" {
			intent.LastError = new(err.Error())
		}
		outcome, err = s.tryIntent(ctx, intent, turn, fence, true, sendMade)
	}
	if !isUndecodable(err) {
		return outcome, err
	}
	failure := err.Error()
	if earlier != "" {
		failure = earlier + "; " + failure
	}
	outcome, settleErr := s.endUnreadableIntent(ctx, intent, failure, fence)
	if settleErr != nil || !outcome.Settled {
		return model.IntentOutcome{}, errors.Join(err, settleErr)
	}
	slog.Error("dispatch: ended a delivery intent with no receipt, as its rows cannot be read",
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

func (s *Server) tryIntent(
	ctx context.Context, intent model.DeliveryIntent, turn *model.SendTurn, fence model.Fence, endUnreadable bool,
	sendMade *bool,
) (model.IntentOutcome, error) {
	attempt := &CommentRelay{S: s.Server, Intent: intent}
	settle := func(in RelaySettle) (model.IntentOutcome, error) {
		return s.SettleRelayIntent(ctx, intent, attempt, in, fence)
	}

	found, err := attempt.load(ctx)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	if !found {
		return settle(RelaySettle{intentState: model.IntentRefused, failure: new(deletedPostDeliveryError)})
	}
	state, err := attempt.inspectAndClaim(ctx)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	if !state.done {
		intent.FirstTriedAt, intent.HolderAtSend, intent.HolderEpochAtSend = state.tried.FirstTriedAt, state.tried.Holder, state.tried.HolderEpoch
		// RelayIntent gives an unreadable intent its cause, which no row holds.
		if !endUnreadable {
			intent.LastError = state.tried.LastError
		}
	}
	switch {
	case state.sendingEnded:
		return model.IntentOutcome{}, nil
	case state.missing:
		return settle(RelaySettle{intentState: model.IntentRefused})
	case state.done && intent.FirstTriedAt == nil:
		return settle(RelaySettle{intentState: state.doneState, failure: state.doneError})
	case state.done:
		return settle(RelaySettle{updateAttempt: true, answeredOnly: true})
	case state.refuseReason != "":
		failure := state.refuseReason
		return settle(RelaySettle{
			intentState: model.IntentRefused, attemptState: model.DeliveryStateFailed, failure: &failure, updateAttempt: true,
		})
	case endUnreadable:
		return s.settlePastBoundIntent(ctx, intent, attempt, state, state.claimedAt, fence)
	case intent.GivesUp():
		now, err := s.relayNow(ctx)
		if err != nil {
			return model.IntentOutcome{}, err
		}
		if now.Before(state.deadline(intent, attempt.read.CreatedAt, now)) {
			return model.IntentOutcome{}, nil
		}
		return s.settlePastBoundIntent(ctx, intent, attempt, state, now, fence)
	}

	send, instead, err := attempt.prepare(ctx, state)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	if instead != nil {
		return settle(*instead)
	}
	switch err := turn.Await(ctx); {
	case errors.Is(err, model.ErrSendTurnStopped):
		if undoErr := attempt.undoStopped(ctx, fence); undoErr != nil {
			return model.IntentOutcome{}, undoErr
		}
		return model.IntentOutcome{}, err
	case err != nil:
		return model.IntentOutcome{}, err
	}
	prepared, outcome := s.PrepareDeliveryAudience(ctx, send)
	if outcome.failure == "" {
		instead, err := attempt.refuseStale(ctx, prepared.target)
		if err != nil {
			if undoErr := attempt.undoStopped(ctx, fence); undoErr != nil {
				return model.IntentOutcome{}, undoErr
			}
			return model.IntentOutcome{}, err
		}
		if instead != nil {
			return settle(*instead)
		}
	}
	beforeClock := time.Now()
	now, err := s.relayNow(ctx)
	if err != nil {
		if undoErr := attempt.undoStopped(ctx, fence); undoErr != nil {
			return model.IntentOutcome{}, undoErr
		}
		return model.IntentOutcome{}, err
	}
	limit := state.deadline(intent, attempt.read.CreatedAt, now)
	if !now.Before(limit) {
		return s.settlePastBoundIntent(ctx, intent, attempt, state, now, fence)
	}
	untried, sendBy := state, beforeClock.Add(limit.Sub(now))
	try, err := attempt.stampTry(ctx, outcome, fence)
	if err != nil || try == nil {
		if undoErr := attempt.undoStopped(ctx, fence); undoErr != nil {
			return model.IntentOutcome{}, undoErr
		}
		return model.IntentOutcome{}, err
	}
	// intent keeps what the tries before this one left, which rolesend.EarlierCause reads from it.
	state.tried.FirstTriedAt = &try.FirstTriedAt
	now, err = s.relayNow(ctx)
	if err != nil {
		_, cleanupErr := s.endUnsentTry(ctx, intent, attempt, untried, *try, limit, sendBy, fence)
		if errors.Is(cleanupErr, model.ErrFencePassed) {
			return model.IntentOutcome{}, err
		}
		return model.IntentOutcome{}, errors.Join(err, cleanupErr)
	}
	if !now.Before(limit) {
		return s.endUnsentTry(ctx, intent, attempt, untried, *try, limit, sendBy, fence)
	}
	if outcome.failure == "" {
		prepared.deadline = func() time.Time {
			if fence.Deadline != nil {
				if hold := fence.Deadline(); hold.Before(sendBy) {
					return hold
				}
			}
			return sendBy
		}
		outcome = s.SendResolvedDelivery(ctx, prepared)
		*sendMade = *sendMade || outcome.sendMade
		if outcome.notSent {
			return s.endUnsentTry(ctx, intent, attempt, untried, *try, limit, sendBy, fence)
		}
		outcome.observeDelivered(fence)
	}
	fence.RunAfterAnswered()

	again, err := s.retries(ctx, intent, attempt, state, outcome)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	if again {
		return s.recordIntentRetry(ctx, intent, attempt, outcome, fence)
	}

	answer, err := attempt.answer(ctx, outcome, state)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	*sendMade = *sendMade || answer.outcome.sendMade
	if answer.secondarySend {
		answer.outcome.observeDelivered(fence)
	}
	if answer.outcome.queueUnanswered {
		again, err = s.retries(ctx, intent, attempt, state, answer.outcome)
		if err != nil {
			return model.IntentOutcome{}, err
		}
	}
	if again || answer.cutoff != nil {
		settled, err := settle(RelaySettle{updateAttempt: true, answeredOnly: true})
		if err != nil || settled.Settled {
			return settled, err
		}
		if again {
			return s.recordIntentRetry(ctx, intent, attempt, answer.outcome, fence)
		}
		return model.IntentOutcome{}, answer.cutoff
	}
	if answer.handOn {
		turn.Release(true)
	}
	attemptState, failure := deliveryOutcome(intentFailure(intent, answer.outcome), answer.outcome.queued)
	return settle(RelaySettle{
		intentState:   intentStateForOutcome(answer.outcome),
		attemptState:  attemptState,
		envelopeID:    answer.outcome.envelopeID,
		duplicate:     answer.outcome.duplicate,
		failure:       failure,
		updateAttempt: true,
		answered:      &answer.answered,
		undelivered:   undeliveredOnAnswer(intent, answer.outcome),
		deferredBy:    answer.outcome.deferredBy(),
	})
}

func (s *Server) endUnsentTry(
	ctx context.Context, intent model.DeliveryIntent, attempt *CommentRelay, untried relayAttemptState,
	try attempts.Try, limit, sendBy time.Time, fence model.Fence,
) (model.IntentOutcome, error) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), unsentTryCleanup)
	defer cancel()
	if err := attempt.undoStamp(cleanup, try, fence); err != nil {
		return model.IntentOutcome{}, err
	}
	if err := attempt.undoStopped(cleanup, fence); err != nil {
		return model.IntentOutcome{}, err
	}
	now, err := s.relayNow(cleanup)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	if !now.Before(untried.deadline(intent, attempt.read.CreatedAt, now)) {
		return s.settlePastBoundIntent(ctx, intent, attempt, untried, now, fence)
	}
	processNow := time.Now()
	if (!now.Before(limit) || !processNow.Before(sendBy)) &&
		(fence.Deadline == nil || processNow.Before(fence.Deadline())) {
		return model.IntentOutcome{Retry: true, SendWindowPassed: true, Error: "the post's send window is being decided again after an unsent try"}, nil
	}
	return model.IntentOutcome{}, model.ErrFencePassed
}

func postWriterJoin(postID string) string {
	writes := func(kind string) string {
		return `select e.id, e.actor, e.caused_by from events e
				where exists (select from limited_people)
				  and e.type in ('` + kind + `.created', '` + kind + `.answered', '` + kind + `.edited') and e.payload ->> 'id' = ` + postID + `::text`
	}
	return `left join lateral (
			select write.actor, write.caused_by from (
				` + writes("comment") + `
				union all
				` + writes("message") + `
			) write
			order by write.id desc limit 1
		) wrote on true`
}

// postLoginsSQL is three columns of a post that author, a stored model.Actor, wrote in project: those of access.LoginsSQL,
// and whether a limited member is among the people who wrote it last. Its statement holds postWriterJoin and
// access.ShownJoin.
func postLoginsSQL(author, project string) string {
	writers := access.WriterLoginsSQL("coalesce(wrote.actor, "+author+")", "wrote.caused_by")
	return access.LoginsSQL(writers, "'{}'::text[]", project) + `,
		       exists (select from limited_people writer where writer.email = any(` + writers + `))`
}

type relayAttemptState struct {
	missing       bool
	sendingEnded  bool
	done          bool
	doneState     string
	doneError     *string
	refuseReason  string
	claimedAt     time.Time
	tried         attempts.Tried
	connectedOnly bool
	anyPrivate    bool
	protected     access.ProtectedProjects
	byLimited     bool
}

// mayHaveArrived is whether a session may have intent's post by a try before this one.
func (s relayAttemptState) mayHaveArrived(intent model.DeliveryIntent) bool {
	intent.FirstTriedAt = s.tried.FirstTriedAt
	return rolesend.LastingCause(rolesend.EarlierCause(intent)) != ""
}

func (s relayAttemptState) deadline(intent model.DeliveryIntent, attemptCreatedAt, now time.Time) time.Time {
	intent.FirstTriedAt = s.tried.FirstTriedAt
	bound := intent.RetryDeadline(attemptCreatedAt, now)
	if day := intent.DayEnd(); s.connectedOnly && day.Before(bound) {
		return day
	}
	return bound
}

type relayAnswer struct {
	outcome       SendOutcome
	answered      attempts.OutcomeSession
	handOn        bool
	cutoff        error
	secondarySend bool
}

type RelaySettle struct {
	intentState          string
	attemptState         string
	envelopeID           *string
	duplicate            bool
	failure              *string
	updateAttempt        bool
	answeredOnly         bool
	answered             *attempts.OutcomeSession
	keptSession          string
	keptExpiryEnvelopeID *string
	undelivered          *rolesend.Account
	deferredBy           *string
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

func (s *Server) SettleRelayIntent(
	ctx context.Context, intent model.DeliveryIntent, attempt *CommentRelay, in RelaySettle, fence model.Fence,
) (model.IntentOutcome, error) {
	return docs.UnderTransactionSchema(ctx, func(ctx context.Context) (model.IntentOutcome, error) {
		return s.settleRelayIntentAttempt(ctx, intent, attempt, in, fence)
	})
}

func (s *Server) settleRelayIntentAttempt(
	ctx context.Context, intent model.DeliveryIntent, attempt *CommentRelay, in RelaySettle, fence model.Fence,
) (model.IntentOutcome, error) {
	tx, err := s.BeginInTurn(store.WithoutTurnRequest(ctx), func(ctx context.Context, tx pgx.Tx) error {
		if !in.updateAttempt {
			return nil
		}
		return s.Deps.Events.LockOwners(ctx, tx, commentDeliveryReceipt(attempt.Comment, attempt.Actor, model.CommentDelivery{}))
	})
	if err != nil {
		return model.IntentOutcome{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := attempts.Lock(ctx, tx, attempts.KeyOf(intent)); err != nil {
		return model.IntentOutcome{}, err
	}

	var receipt *settledAttempt
	var wrote bool
	intentState, lastError := in.intentState, in.failure
	if in.updateAttempt {
		ended, err := keptDeliveryEnded(ctx, tx, intent, in.attemptState, in.failure, in.envelopeID, in.deferredBy)
		if err != nil {
			return model.IntentOutcome{}, err
		}
		if ended.state != in.attemptState {
			in.attemptState, in.failure, in.envelopeID = ended.state, ended.failure, ended.envelopeID
			in.keptSession, in.keptExpiryEnvelopeID, in.undelivered = ended.session, ended.expiryEnvelopeID, ended.undelivered
			intentState, lastError = attemptStateToIntentState(ended.state), ended.failure
		}
		row, err := settledAttempt{}, pgx.ErrNoRows
		if !in.answeredOnly {
			row, err = attempt.settleRow(ctx, tx, in)
		}
		switch {
		case err == nil:
			wrote, receipt = true, &row
		case errors.Is(err, pgx.ErrNoRows):
			existing, mine, readErr := attempt.readRow(ctx, tx)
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
			if err := s.Deps.Events.QueueAppend(b, receipt.receipt, func(written model.Event) { event = written }); err != nil {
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
		if comment, err = s.QueueUndelivered(ctx, tx, rolesend.End{
			Role: routeRole(intent.Target), Known: *in.undelivered, Post: postOf(intent), Attempts: []int{intent.Attempt},
		}); err != nil {
			return model.IntentOutcome{}, err
		}
	}
	// The failure of an answer has weighed the earlier tries already, and an answer by which Envoy ended the post
	// says what became of them (intentFailure). That holds where the answer ended the attempt: what another
	// writer ended it with knows of no try.
	if !wrote || in.answered == nil || lastError == nil {
		lastError = lastingError(intent, lastError)
	}
	committed, err := commitEndedSending(ctx, tx, intent, attempts.Ending{
		Outcome: intentState, LastError: lastError, ReceiptID: receiptID, EndedBefore: !wrote,
	}, fence, comment)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	if receipt != nil {
		s.PublishAt(ctx, committed, event)
	}
	return model.IntentOutcome{Settled: true, State: intentState}, nil
}

func (s *Server) endUnreadableIntent(
	ctx context.Context, intent model.DeliveryIntent, failure string, fence model.Fence,
) (model.IntentOutcome, error) {
	tx, err := s.Begin(ctx)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	state, lastError, err := attempts.FailUnreadable(ctx, tx, attempts.KeyOf(intent), failure)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		state, lastError = model.DeliveryStateFailed, &failure
	case err != nil:
		return model.IntentOutcome{}, err
	case state == model.DeliveryStatePending:
		return model.IntentOutcome{}, nil
	}
	intentState := attemptStateToIntentState(state)
	if _, err := commitEndedSending(ctx, tx, intent, attempts.Ending{
		Outcome: intentState, LastError: lastingError(intent, lastError), EndedBefore: true,
	}, fence, nil); err != nil {
		return model.IntentOutcome{}, err
	}
	return model.IntentOutcome{Settled: true, State: intentState}, nil
}

// lastingError is what intent keeps as its last error where it ends with lastError. The intent of a role's
// post remembers that an earlier try may have arrived, whatever its attempt says of the end: each other
// copy of the comment goes out under the mention's key for it.
func lastingError(intent model.DeliveryIntent, lastError *string) *string {
	if cause := rolesend.LastingCause(rolesend.EarlierCause(intent)); cause != "" && routeRole(intent.Target) != "" {
		return &cause
	}
	return lastError
}

func commitEndedSending(
	ctx context.Context, tx pgx.Tx, intent model.DeliveryIntent, end attempts.Ending, fence model.Fence, comment model.CommitComment,
) (committed time.Time, err error) {
	if _, err := attempts.End(ctx, tx, attempts.KeyOf(intent), end); err != nil {
		return time.Time{}, err
	}
	if comment != nil {
		return comment(ctx, fence.Lock)
	}
	if err := fence.Lock(ctx, tx); err != nil {
		return time.Time{}, err
	}
	return time.Time{}, tx.Commit(ctx)
}

func postOf(intent model.DeliveryIntent) listenerwire.DispatchPost {
	kind := listenerwire.DispatchPostComment
	if intent.DedupeID == model.MessageIdempotencyKey(intent.PostID, intent.Delivery) {
		kind = listenerwire.DispatchPostMessage
	}
	return listenerwire.DispatchPost{Kind: kind, ID: intent.PostID}
}

type keptDeliveryEnd struct {
	state            string
	failure          *string
	envelopeID       *string
	expiryEnvelopeID *string
	session          string
	undelivered      *rolesend.Account
}

func keptDeliveryEnded(
	ctx context.Context, tx pgx.Tx, intent model.DeliveryIntent, state string, failure, envelopeID, deferredBy *string,
) (keptDeliveryEnd, error) {
	reported := keptDeliveryEnd{state: state, failure: failure, envelopeID: envelopeID}
	role := routeRole(intent.Target)
	sent := state == model.DeliveryStateSent
	if role == "" || envelopeID == nil || !sent && state != model.DeliveryStateQueued {
		return reported, nil
	}
	kept, err := attempts.ReadKeptCopy(ctx, tx, attempts.KeptCopy{PostID: intent.PostID, Role: role, EnvelopeID: *envelopeID})
	if err != nil {
		return keptDeliveryEnd{}, err
	}
	if forwarded {
		if sent {
			return reported, nil
		}
		return keptDeliveryEnd{state: model.DeliveryStateSent, envelopeID: envelopeID, session: session}, nil
	}
	end, expired, err := store.ReadKeptDeliveryExpiry(ctx, tx, kept)
	if err != nil {
		return keptDeliveryEnd{}, err
	}
	if !expired {
		return reported, nil
	}
	mode := end.Mode
	if mode == "" {
		mode = intent.Delivery
	}
	keptFor, _ := bus.ParseKeepFor(end.KeepFor)
	by := core.Deref(deferredBy)
	if by == "" && end.KeepFor == model.RoleServiceKeepFor.String() {
		by = model.DeferredByRoleService
	}
	earlier := rolesend.EarlierCause(intent)
	told := rolesend.KeptEnd{
		Sent: sent, Role: role, KeptFor: keptFor, ForwardUnconfirmed: end.ForwardUnconfirmed, Cause: end.Cause, Mode: mode,
		By: by,
	}
	failed := cmp.Or(rolesend.LastingCause(earlier), told.Failure())
	return keptDeliveryEnd{
		state: model.DeliveryStateFailed, failure: &failed, expiryEnvelopeID: envelopeID,
		undelivered: new(told.Tell(earlier)),
	}, nil
}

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

func intentStateForOutcome(outcome SendOutcome) string {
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

func (s *Server) retries(
	ctx context.Context, intent model.DeliveryIntent, attempt *CommentRelay, state relayAttemptState, outcome SendOutcome,
) (bool, error) {
	if !intentMayRetry(outcome) {
		return false, nil
	}
	now, err := s.relayNow(ctx)
	if err != nil {
		return false, err
	}
	intent.FirstTriedAt = state.tried.FirstTriedAt
	deadline := state.deadline(intent, attempt.read.CreatedAt, now)
	return s.intentShouldRetry(intent, attempt.read.CreatedAt, deadline, outcome, now), nil
}

func (s *Server) intentShouldRetry(
	intent model.DeliveryIntent, attemptCreatedAt, deadline time.Time, outcome SendOutcome, now time.Time,
) bool {
	if outcome.roleNotKept {
		return now.Sub(attemptCreatedAt) < roleHolderWait
	}
	nextDelay := retry.Delay(intent.AttemptCount + 1)
	if !waitsForItsLimit(outcome) {
		window := cmp.Or(s.Deps.ListenerTakeoverWindow, listenerTakeoverWindow)
		firstTried := now
		if intent.FirstTriedAt != nil {
			firstTried = *intent.FirstTriedAt
		}
		return now.Sub(firstTried)+nextDelay <= window
	}
	return !now.Add(nextDelay).After(deadline)
}

func waitsForItsLimit(outcome SendOutcome) bool {
	return intentMayRetry(outcome) && !outcome.roleNotKept &&
		(outcome.queueUnanswered || !strings.HasPrefix(outcome.failure, contracts.NoLiveSession))
}

func intentMayRetry(outcome SendOutcome) bool {
	if outcome.answer != nil {
		return rolesend.DecidePost(*outcome.answer) == rolesend.TryAgain
	}
	return outcome.failure != "" && (outcome.roleNotKept || retryableDeliveryFailure(outcome.failure))
}

func (s *Server) settlePastBoundIntent(
	ctx context.Context, intent model.DeliveryIntent, attempt *CommentRelay, state relayAttemptState, now time.Time,
	fence model.Fence,
) (model.IntentOutcome, error) {
	var failure string
	var known rolesend.Account
	if intent.LastError != nil && *intent.LastError != "" {
		failure = *intent.LastError
		known = rolesend.Tell("", failure)
	} else {
		created := attempt.read.CreatedAt
		bound := model.IntentSendWindow
		if state.deadline(intent, created, now).Before(intent.WindowBound(created)) {
			bound = model.IntentMaxRetryAge
		}
		triedBefore := state.tried.FirstTriedAt != nil
		hours := int(bound / time.Hour)
		failure = fmt.Sprintf(intentPastBoundFormat, hours)
		known = rolesend.Account{Arrival: rolesend.NotDelivered, Why: fmt.Sprintf(neverSentWhyFormat, hours), Own: true}
		if triedBefore {
			failure = fmt.Sprintf(intentPastBoundTriedFormat, hours)
			known = rolesend.Account{Arrival: rolesend.MayHaveArrived, Why: fmt.Sprintf(neverAnsweredWhyFormat, hours), Own: true}
			if routeRole(intent.Target) != "" && !state.connectedOnly {
				hours = int(contracts.DeliveryDuplicateWindow / time.Hour)
				failure = fmt.Sprintf("delivery "+rolesend.PossiblyDeliveredWords+"; the relay could not settle it within %d hours of its first try", hours)
				known.Why = fmt.Sprintf("no try was answered within %d hours of its first try", hours)
			}
		}
		if intent.Attempt == 1 && intent.EventID != nil {
			var unpublished bool
			if err := s.Deps.Store.Pool.QueryRow(ctx, `
				select exists (select 1 from event_delivery where id = $1 and published_at is null)
			`, *intent.EventID).Scan(&unpublished); err != nil {
				return model.IntentOutcome{}, err
			}
			if unpublished {
				if triedBefore {
					failure += "; its event was not published"
				} else {
					failure += ", as its event was not published"
					known.Why += ", as its event was not published"
				}
			}
		}
	}
	return s.SettleRelayIntent(ctx, intent, attempt, RelaySettle{
		intentState: model.IntentFailed, attemptState: model.DeliveryStateFailed,
		failure: &failure, updateAttempt: true, undelivered: undeliveredToRole(intent, known),
	}, fence)
}

func (s *Server) recordIntentRetry(
	ctx context.Context, intent model.DeliveryIntent, attempt *CommentRelay, outcome SendOutcome, fence model.Fence,
) (model.IntentOutcome, error) {
	delay := retry.Delay(intent.AttemptCount + 1)
	tx, err := s.Begin(ctx)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if outcome.answerLost() {
		if err := attempts.NameHolder(ctx, tx, attempts.KeyOf(intent), attempt.target.holder()); err != nil {
			return model.IntentOutcome{}, err
		}
	}
	if err := attempts.NextTry(ctx, tx, attempts.KeyOf(intent), intentFailure(intent, outcome), delay); err != nil {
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

func (s *Server) relayNow(ctx context.Context) (time.Time, error) {
	if s.Deps.Clock != nil {
		return s.Deps.Clock.Now(), nil
	}
	var now time.Time
	if err := s.Deps.Store.Pool.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
		return time.Time{}, err
	}
	return now, nil
}
