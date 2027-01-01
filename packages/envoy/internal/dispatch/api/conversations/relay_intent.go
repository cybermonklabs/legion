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
	defer func() {
		switch {
		case sendMade:
		case err != nil:
			err = model.RelayUnsent(err)
		default:
			relayed.Unsent = true
		}
	}()
	ctx = store.OnRelayPool(ctx)
	earlier := core.Deref(intent.LastError)
	outcome, err := s.tryIntent(ctx, intent, turn, fence, false, &sendMade)
	if isUndecodable(err) && !intent.GivesUp() {
		now, clockErr := s.relayNow(ctx)
		if clockErr != nil || now.Before(intent.DayEnd()) {
			return outcome, errors.Join(err, clockErr)
		}
		intent.PastBound = true
		if earlier == "" {
			intent.LastError = new(err.Error())
		}
		outcome, err = s.tryIntent(ctx, intent, turn, fence, true, &sendMade)
	}
	if !isUndecodable(err) {
		return outcome, err
	}
	failure := err.Error()
	if earlier != "" {
		failure = earlier + "; " + failure
	}
	outcome, settleErr := s.endUnreadableIntent(ctx, intent, failure, fence)
	if settleErr == nil && outcome.LeftToLaterRelease {
		return outcome, nil
	}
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
	attempt := s.relayedAttemptOf(intent)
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
		intent.FirstTriedAt, intent.HolderAtSend, intent.HolderEpochAtSend = state.firstTried, state.holderAtSend, state.holderEpochAtSend
		// RelayIntent gives an unreadable intent its cause, which no row holds.
		if !endUnreadable {
			intent.LastError = state.lastError
		}
	}
	switch {
	case state.laterRelease:
		return model.IntentOutcome{LeftToLaterRelease: true}, nil
	case state.heldByOther:
		return s.deferHeldIntent(ctx, intent, state.heldUntil, fence)
	case state.missing:
		return settle(RelaySettle{intentState: model.IntentRefused})
	case state.done && intent.FirstTriedAt == nil:
		return settle(RelaySettle{intentState: state.doneState, failure: state.doneError})
	case state.done:
		if message, ok := attempt.(*MessageRelay); ok {
			message.title = s.storedSessionTitle(ctx, message.read.SessionID)
		}
		return settle(RelaySettle{updateAttempt: true, answeredOnly: true})
	case state.refuseReason != "":
		failure := state.refuseReason
		return settle(RelaySettle{
			claim: state.claim, intentState: model.IntentRefused, attemptState: model.DeliveryStateFailed,
			failure: &failure, updateAttempt: true,
		})
	case endUnreadable:
		return s.settlePastBoundIntent(ctx, intent, attempt, state, state.claim.claimedAt, fence)
	case intent.GivesUp():
		now, err := s.relayNow(ctx)
		if err != nil {
			return model.IntentOutcome{}, err
		}
		if now.Before(state.deadline(intent, attempt.createdAt(), now)) {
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
	if message, ok := attempt.(*MessageRelay); ok && outcome.failure == "" {
		err := message.checkFixFinding(ctx, prepared.target)
		if errors.Is(err, errStaleFixFinding) {
			return settle(RelaySettle{
				claim: message.pending.AttemptClaim, intentState: model.IntentRefused, attemptState: model.DeliveryStateFailed,
				failure: new(err.Error()), updateAttempt: true,
			})
		}
		if err != nil {
			if undoErr := attempt.undoStopped(ctx, fence); undoErr != nil {
				return model.IntentOutcome{}, undoErr
			}
			return model.IntentOutcome{}, err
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
	limit := state.deadline(intent, attempt.createdAt(), now)
	if !now.Before(limit) {
		return s.settlePastBoundIntent(ctx, intent, attempt, state, now, fence)
	}
	sendBy := beforeClock.Add(limit.Sub(now))
	try, err := s.stampTry(ctx, intent, send, outcome)
	if err != nil || try == nil {
		if undoErr := attempt.undoStopped(ctx, fence); undoErr != nil {
			return model.IntentOutcome{}, undoErr
		}
		return model.IntentOutcome{LeftToLaterRelease: err == nil}, err
	}
	// intent keeps what the tries before this one left, which rolesend.EarlierCause reads from it.
	state.firstTried = &try.firstTried
	now, err = s.relayNow(ctx)
	if err != nil {
		_, cleanupErr := s.endUnsentTry(ctx, intent, attempt, state, *try, limit, sendBy, fence)
		if cleanupErr == model.ErrFencePassed {
			return model.IntentOutcome{}, err
		}
		return model.IntentOutcome{}, errors.Join(err, cleanupErr)
	}
	if !now.Before(limit) {
		return s.endUnsentTry(ctx, intent, attempt, state, *try, limit, sendBy, fence)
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
			return s.endUnsentTry(ctx, intent, attempt, state, *try, limit, sendBy, fence)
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
		claim:         answer.claim,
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
	ctx context.Context, intent model.DeliveryIntent, attempt RelayedAttempt, state relayAttemptState,
	try stampedTry, limit, sendBy time.Time, fence model.Fence,
) (model.IntentOutcome, error) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), unsentTryCleanup)
	defer cancel()
	if try.changed {
		if err := s.undoStamp(cleanup, intent, try.firstTried, fence); err != nil {
			return model.IntentOutcome{}, err
		}
	}
	state.firstTried = intent.FirstTriedAt
	if err := attempt.undoStopped(cleanup, fence); err != nil {
		return model.IntentOutcome{}, err
	}
	now, err := s.relayNow(cleanup)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	if !now.Before(state.deadline(intent, attempt.createdAt(), now)) {
		return s.settlePastBoundIntent(ctx, intent, attempt, state, now, fence)
	}
	processNow := time.Now()
	if (!now.Before(limit) || !processNow.Before(sendBy)) &&
		(fence.Deadline == nil || processNow.Before(fence.Deadline())) {
		return model.IntentOutcome{Retry: true, SendWindowPassed: true, Error: "the post's send window is being decided again after an unsent try"}, nil
	}
	return model.IntentOutcome{}, model.ErrFencePassed
}

type RelayedAttempt interface {
	load(ctx context.Context) (found bool, err error)
	inspectAndClaim(ctx context.Context) (relayAttemptState, error)
	prepare(ctx context.Context, state relayAttemptState) (send ResolvedDelivery, instead *RelaySettle, err error)
	undoStopped(ctx context.Context, fence model.Fence) error
	// nameHolder has an attempt that names nobody name the holder that Dispatch read before its send.
	nameHolder(ctx context.Context, tx pgx.Tx) error
	endUnreadable(ctx context.Context, tx pgx.Tx, failure string) (state string, lastError *string, err error)
	createdAt() time.Time
	answer(ctx context.Context, outcome SendOutcome, state relayAttemptState) (relayAnswer, error)
	post() listenerwire.DispatchPost
	ownerEvent() model.Event
	settleRow(ctx context.Context, tx pgx.Tx, in RelaySettle) (settledAttempt, error)
	readRow(ctx context.Context, tx pgx.Tx) (row settledAttempt, mine bool, err error)
}

func (s *Server) relayedAttemptOf(intent model.DeliveryIntent) RelayedAttempt {
	if intent.PostKind == model.IntentPostComment {
		return &CommentRelay{S: s.Server, Intent: intent}
	}
	return &MessageRelay{S: s.Server, Intent: intent}
}

func postWriterJoin(postID, types string) string {
	return `left join lateral (
			select e.actor, e.caused_by from events e
			where exists (select from limited_people) and e.type in ` + types + ` and e.payload ->> 'id' = ` + postID + `::text
			order by e.id desc limit 1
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
	missing           bool
	done              bool
	doneState         string
	doneError         *string
	heldByOther       bool
	heldUntil         time.Time
	laterRelease      bool
	refuseReason      string
	claim             AttemptClaim
	firstTried        *time.Time
	lastError         *string
	holderAtSend      *string
	holderEpochAtSend *int64
	connectedOnly     bool
	anyPrivate        bool
	protected         access.ProtectedProjects
	byLimited         bool
}

// mayHaveArrived is whether a session may have intent's post by a try before this one.
func (s relayAttemptState) mayHaveArrived(intent model.DeliveryIntent) bool {
	intent.FirstTriedAt = s.firstTried
	return rolesend.LastingCause(rolesend.EarlierCause(intent)) != ""
}

func (s relayAttemptState) deadline(intent model.DeliveryIntent, attemptCreatedAt, now time.Time) time.Time {
	intent.FirstTriedAt = s.firstTried
	bound := intent.RetryDeadline(attemptCreatedAt, now)
	if day := intent.DayEnd(); s.connectedOnly && day.Before(bound) {
		return day
	}
	return bound
}

func laterReleaseThenDone(
	ctx context.Context, tx pgx.Tx, laterReleaseRead string, args []any, state string, failure *string,
) (relayAttemptState, bool, error) {
	var laterRelease bool
	if err := tx.QueryRow(ctx, laterReleaseRead, args...).Scan(&laterRelease); err != nil {
		return relayAttemptState{}, false, err
	}
	if laterRelease {
		return relayAttemptState{laterRelease: true}, true, nil
	}
	if state != model.DeliveryStatePending {
		return relayAttemptState{done: true, doneState: attemptStateToIntentState(state), doneError: failure}, true, nil
	}
	return relayAttemptState{}, false, nil
}

type relayAnswer struct {
	outcome       SendOutcome
	claim         AttemptClaim
	answered      listenerAnswered
	handOn        bool
	cutoff        error
	secondarySend bool
}

type RelaySettle struct {
	claim                AttemptClaim
	intentState          string
	attemptState         string
	envelopeID           *string
	duplicate            bool
	failure              *string
	updateAttempt        bool
	answeredOnly         bool
	answered             *listenerAnswered
	keptSession          string
	keptExpiryEnvelopeID *string
	undelivered          *rolesend.Account
	deferredBy           *string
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

func (s *Server) SettleRelayIntent(
	ctx context.Context, intent model.DeliveryIntent, attempt RelayedAttempt, in RelaySettle, fence model.Fence,
) (model.IntentOutcome, error) {
	return docs.UnderTransactionSchema(ctx, func(ctx context.Context) (model.IntentOutcome, error) {
		return s.settleRelayIntentAttempt(ctx, intent, attempt, in, fence)
	})
}

func (s *Server) settleRelayIntentAttempt(
	ctx context.Context, intent model.DeliveryIntent, attempt RelayedAttempt, in RelaySettle, fence model.Fence,
) (model.IntentOutcome, error) {
	tx, err := s.BeginInTurn(store.WithoutTurnRequest(ctx), func(ctx context.Context, tx pgx.Tx) error {
		if !in.updateAttempt {
			return nil
		}
		return s.Deps.Events.LockOwners(ctx, tx, attempt.ownerEvent())
	})
	if err != nil {
		return model.IntentOutcome{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var receipt *settledAttempt
	var wrote bool
	intentState, lastError := in.intentState, in.failure
	if in.updateAttempt {
		ended, err := keptDeliveryEnded(ctx, tx, attempt.post(), intent, in.attemptState, in.failure, in.envelopeID, in.deferredBy)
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
			Role: routeRole(intent.Target), Known: *in.undelivered, Post: attempt.post(), Attempts: []int{intent.Attempt},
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
	committed, err := commitSettledIntent(ctx, tx, intent, intentState, lastError, receiptID, !wrote, fence, comment)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	if receipt != nil {
		s.PublishAt(ctx, committed, event)
	}
	return model.IntentOutcome{Settled: true, State: intentState}, nil
}

var errLeftToLaterRelease = errors.New("a later release sends this attempt")

func (s *Server) endUnreadableIntent(
	ctx context.Context, intent model.DeliveryIntent, failure string, fence model.Fence,
) (model.IntentOutcome, error) {
	tx, err := s.Begin(ctx)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	state, lastError, err := s.relayedAttemptOf(intent).endUnreadable(ctx, tx, failure)
	switch {
	case errors.Is(err, errLeftToLaterRelease):
		return model.IntentOutcome{LeftToLaterRelease: true}, nil
	case errors.Is(err, pgx.ErrNoRows):
		state, lastError = model.DeliveryStateFailed, &failure
	case err != nil:
		return model.IntentOutcome{}, err
	case state == model.DeliveryStatePending:
		return model.IntentOutcome{}, nil
	}
	intentState := attemptStateToIntentState(state)
	if _, err := commitSettledIntent(ctx, tx, intent, intentState, lastingError(intent, lastError), nil, true, fence, nil); err != nil {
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

func commitSettledIntent(
	ctx context.Context, tx pgx.Tx, intent model.DeliveryIntent, state string, lastError *string, receiptID *int64,
	attemptEnded bool, fence model.Fence, comment model.CommitComment,
) (committed time.Time, err error) {
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		b.Queue("settle delivery intent", settleIntentSQL, intent.ID, state, lastError, receiptID)
		b.Queue("notify delivery intent settled", `select pg_notify($1, $2)`,
			model.DeliverySettledChannel, intent.ID)
		if attemptEnded && intent.PostKind == model.IntentPostComment && state == model.IntentFailed {
			b.Queue("mark the comment whose attempt failed before its intent ended", markCommentListSQL, intent.PostID)
		}
		return nil
	}); err != nil {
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

type keptDeliveryEnd struct {
	state            string
	failure          *string
	envelopeID       *string
	expiryEnvelopeID *string
	session          string
	undelivered      *rolesend.Account
}

func keptDeliveryEnded(
	ctx context.Context, tx pgx.Tx, post listenerwire.DispatchPost, intent model.DeliveryIntent, state string, failure, envelopeID, deferredBy *string,
) (keptDeliveryEnd, error) {
	reported := keptDeliveryEnd{state: state, failure: failure, envelopeID: envelopeID}
	role := routeRole(intent.Target)
	sent := state == model.DeliveryStateSent
	if role == "" || envelopeID == nil || !sent && state != model.DeliveryStateQueued {
		return reported, nil
	}
	kept := store.KeptDeliveryCopy{EnvelopeID: *envelopeID, Role: role, PostKind: post.Kind, PostID: post.ID}
	session, forwarded, err := store.ReadKeptDeliveryForward(ctx, tx, kept)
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
	// The keep time the outbox recorded with the end, as it words its own settle of the copy's
	// attempts (settleKeptDelivery in internal/dispatch/outbox): unknown for a row recorded before
	// keep times were, whose error then names none. An earlier try that may have arrived stays the
	// failure (rolesend.LastingCause).
	keptFor, _ := bus.ParseKeepFor(end.KeepFor)
	earlier := rolesend.EarlierCause(intent)
	told := rolesend.KeptEnd{
		Sent: sent, Role: role, KeptFor: keptFor, ForwardUnconfirmed: end.ForwardUnconfirmed, Cause: end.Cause, Mode: mode,
		By: core.Deref(deferredBy),
	}
	failed := cmp.Or(rolesend.LastingCause(earlier), told.Failure())
	return keptDeliveryEnd{
		state: model.DeliveryStateFailed, failure: &failed, expiryEnvelopeID: envelopeID,
		undelivered: new(told.Tell(earlier)),
	}, nil
}

const settleIntentSQL = `
		update delivery_intents
		set state = $2,
		    last_error = $3,
		    settled_at = now(),
		    next_attempt_at = null,
		    receipt_event_id = coalesce($4, receipt_event_id)
		where id = $1 and state = 'pending'`

type stampedTry struct {
	firstTried time.Time
	// changed is whether the stamp changed the intent's row.
	changed bool
}

var stampTrySQL = `
		update delivery_intents set first_tried_at = coalesce(first_tried_at, now()),
		    last_error = $3, holder_at_send = $4, holder_epoch_at_send = $5
		where id = $1 and state = 'pending' and first_tried_at is not distinct from $2::timestamptz
		  and not ` + model.LaterReleaseIntentSQL("delivery_intents") + `
		  and case when post_kind = '` + model.IntentPostComment + `' then exists (
		        select 1 from comment_deliveries d
		        where d.comment_id = delivery_intents.post_id and d.target = delivery_intents.target
		          and d.attempt = delivery_intents.attempt and d.state = 'pending')
		      else exists (
		        select 1 from message_deliveries d
		        where d.message_id = delivery_intents.post_id and d.attempt = delivery_intents.attempt and d.state = 'pending') end
		returning first_tried_at`

// stampTry marks a try of intent right before it. For a role's post it keeps the rule of rolesend.EarlierCause,
// by which a tried intent with no cause has a send that may have arrived.
//
// Where the try sends nothing, since outcome is a failure already, its cause goes in with its time, as the
// record of the try would write it.
//
// Where the try sends, it takes away the cause of an earlier try that did not arrive: if Dispatch stops before
// it records this try, that cause would speak for a message that the role's holder may have. A cause that says
// that an earlier try may have arrived stays, since another copy of the comment can read it meanwhile. A try of
// the role service puts its own in the place of one of the listener, which a stop then leaves
// (rolesend.UnconfirmedCause).
//
// With the time goes who held the role at the try, and under which epoch, unless an earlier try may have arrived: the
// session that may have the post is the one that held the role then (model.DeliveryIntent.HolderAtSend).
//
// An attempt that ended while the try waited for its turn, by the delete of its post among others, gets no stamp,
// and the try sends nothing.
func (s *Server) stampTry(
	ctx context.Context, intent model.DeliveryIntent, send ResolvedDelivery, outcome SendOutcome,
) (*stampedTry, error) {
	cause, holder, epoch := intent.LastError, intent.HolderAtSend, intent.HolderEpochAtSend
	if routeRole(intent.Target) != "" {
		if rolesend.LastingCause(rolesend.EarlierCause(intent)) == "" {
			holder, epoch = send.target.holderRead()
		}
		switch {
		case outcome.failure != "":
			cause = new(intentFailure(intent, outcome))
		case rolesend.LastingCause(core.Deref(cause)) == "":
			cause = nil
		case send.throughRoleService:
			cause = new(rolesend.UnconfirmedCause)
		}
	}
	try := stampedTry{changed: intent.FirstTriedAt == nil || !same(cause, intent.LastError) ||
		!same(holder, intent.HolderAtSend) || !same(epoch, intent.HolderEpochAtSend)}
	err := s.Deps.Store.Pool.QueryRow(ctx, stampTrySQL, intent.ID, intent.FirstTriedAt, cause, holder, epoch).Scan(&try.firstTried)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &try, err
}

func same[T comparable](a, b *T) bool { return a == b || a != nil && b != nil && *a == *b }

// undoStamp makes the row of intent, which is as it was before the try that began at stampedAt, that again.
func (s *Server) undoStamp(ctx context.Context, intent model.DeliveryIntent, stampedAt time.Time, fence model.Fence) error {
	tx, err := s.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `
		update delivery_intents
		set first_tried_at = $3, last_error = $4, holder_at_send = $5, holder_epoch_at_send = $6
		where id = $1 and state = 'pending' and first_tried_at = $2
	`, intent.ID, stampedAt, intent.FirstTriedAt, intent.LastError, intent.HolderAtSend, intent.HolderEpochAtSend); err != nil {
		return err
	}
	if err := fence.Lock(ctx, tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

const markCommentListSQL = `
		select comment_list_mark(issue_key, artifact_id, id) from comments where id = $1`

func queueIntentReceipt(b *store.WriteBatch, postKind, postID, target string, attempt int) {
	b.Queue("name the receipt on the attempt's pending intent", `
		update delivery_intents set receipt_event_id = `+store.LatestEventID+`
		where post_kind = $1 and post_id = $2 and target = $3 and attempt = $4
		  and state = 'pending' and receipt_event_id is null`,
		postKind, postID, target, attempt)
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
	ctx context.Context, intent model.DeliveryIntent, attempt RelayedAttempt, state relayAttemptState, outcome SendOutcome,
) (bool, error) {
	if !intentMayRetry(outcome) {
		return false, nil
	}
	now, err := s.relayNow(ctx)
	if err != nil {
		return false, err
	}
	intent.FirstTriedAt = state.firstTried
	deadline := state.deadline(intent, attempt.createdAt(), now)
	return s.intentShouldRetry(intent, attempt.createdAt(), deadline, outcome, now), nil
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

func (s *Server) deferHeldIntent(
	ctx context.Context, intent model.DeliveryIntent, until time.Time, fence model.Fence,
) (model.IntentOutcome, error) {
	tx, err := s.Begin(ctx)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `
		update delivery_intents
		set next_attempt_at = $2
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

func (s *Server) settlePastBoundIntent(
	ctx context.Context, intent model.DeliveryIntent, attempt RelayedAttempt, state relayAttemptState, now time.Time,
	fence model.Fence,
) (model.IntentOutcome, error) {
	var failure string
	var known rolesend.Account
	if intent.LastError != nil && *intent.LastError != "" {
		failure = *intent.LastError
		known = rolesend.Tell("", failure)
		if message, ok := attempt.(*MessageRelay); ok {
			found, err := message.resolve(ctx, state.protected)
			if err != nil {
				return model.IntentOutcome{}, err
			}
			message.title = found.title
		}
	} else {
		created := attempt.createdAt()
		bound := model.IntentSendWindow
		if state.deadline(intent, created, now).Before(intent.WindowBound(created)) {
			bound = model.IntentMaxRetryAge
		}
		triedBefore := state.firstTried != nil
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
		claim: state.claim, intentState: model.IntentFailed, attemptState: model.DeliveryStateFailed,
		failure: &failure, updateAttempt: true, undelivered: undeliveredToRole(intent, known),
	}, fence)
}

func (s *Server) recordIntentRetry(
	ctx context.Context, intent model.DeliveryIntent, attempt RelayedAttempt, outcome SendOutcome, fence model.Fence,
) (model.IntentOutcome, error) {
	delay := retry.Delay(intent.AttemptCount + 1)
	tx, err := s.Begin(ctx)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if outcome.answerLost() {
		if err := attempt.nameHolder(ctx, tx); err != nil {
			return model.IntentOutcome{}, err
		}
	}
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
			returning first_tried_at, last_error, holder_at_send, holder_epoch_at_send
		)
		select ` + columns + `, first_tried_at, last_error, holder_at_send, holder_epoch_at_send from att left join upd on true`
}

func intentClaimHeldHere(intentParam string) string {
	return `(claimed_at is not distinct from (select claimed_at from delivery_intents where id = ` +
		intentParam + `) or ` + model.DeliveryClaimFreeSQL + `)`
}

func pendingIntentHoldsClaim(attemptTable, intentParam string) string {
	return `exists (
		select 1 from delivery_intents i
		where i.id = ` + intentParam + ` and i.state = 'pending' and i.receipt_event_id is null
		  and i.claimed_at = ` + attemptTable + `.claimed_at
	)`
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
