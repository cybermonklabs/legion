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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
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

const unsentTryCleanup = time.Second

func (s *Server) RelayIntent(
	ctx context.Context, intent model.DeliveryIntent, turn *model.SendTurn, fence model.Fence,
) (relayed model.IntentOutcome, err error) {
	sendMade := false
<<<<<<< HEAD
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
	earlier := intent.LastRetryFailure()
	outcome, err := s.tryIntent(ctx, intent, turn, fence, false, &sendMade)
	_, refuse := errors.AsType[*unreadableFirstSend](err)
	if !refuse && isUndecodable(err) && !intent.GivesUp() {
=======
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
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
		now, clockErr := s.relayNow(ctx)
		if clockErr != nil || now.Before(intent.DayEnd()) {
			return outcome, errors.Join(err, clockErr)
		}
		intent.PastBound = true
		if earlier == "" {
			intent.LastError = new(err.Error())
		}
<<<<<<< HEAD
		outcome, err = s.tryIntent(ctx, intent, turn, fence, true, &sendMade)
		_, refuse = errors.AsType[*unreadableFirstSend](err)
=======
		outcome, err = s.tryIntent(ctx, intent, turn, fence, true, sendMade)
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
	}
	if !isUndecodable(err) {
		return outcome, err
	}
	failure := err.Error()
	if earlier != "" {
		failure = earlier + "; " + failure
	}
<<<<<<< HEAD
	if refuse {
		failure = unreadableIntentRefusal(intent, err)
	}
	outcome, settleErr := s.endUnreadableIntent(ctx, intent, failure, refuse, fence)
	if settleErr == nil && outcome.LeftToLaterRelease {
		return outcome, nil
	}
=======
	outcome, settleErr := s.endUnreadableIntent(ctx, intent, failure, fence)
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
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

type unreadableFirstSend struct{ error }

func (e *unreadableFirstSend) Unwrap() error { return e.error }

func unreadableIntentRefusal(intent model.DeliveryIntent, err error) string {
	outcome := "not sent"
	if intent.FirstTriedAt != nil {
		outcome = "earlier delivery unconfirmed"
	}
	return fmt.Sprintf("%s: Dispatch could not decode %s %s attempt %d for %s: %v",
		outcome, intent.PostKind, intent.PostID, intent.Attempt, intent.Target, err)
}

func readBeforeIntentSend[T any](
	ctx context.Context, s *Server, intent model.DeliveryIntent, read func(context.Context) (T, error),
) (T, error) {
	value, err := read(ctx)
	if !isUndecodable(err) || intent.GivesUp() || intent.ControllerDelivery != contracts.ControllerDeliveryDeliberate ||
		intent.AttemptCount != 0 || core.Deref(intent.LastError) != "" {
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
	settle *RelaySettle
}

func (s *Server) tryIntent(
	ctx context.Context, intent model.DeliveryIntent, turn *model.SendTurn, fence model.Fence, endUnreadable bool,
	sendMade *bool,
) (model.IntentOutcome, error) {
	attempt := s.relayedAttemptOf(intent)
	settle := func(in RelaySettle) (model.IntentOutcome, error) {
		return s.SettleRelayIntent(ctx, intent, attempt, in, fence)
	}

	found, err := readBeforeIntentSend(ctx, s, intent, attempt.load)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	if !found {
		return settle(RelaySettle{intentState: model.IntentRefused, failure: new(deletedPostDeliveryError)})
	}
	state, err := readBeforeIntentSend(ctx, s, intent, attempt.inspectAndClaim)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	if !state.done && state.firstOfPair == "" {
		intent.FirstTriedAt, intent.HolderAtSend, intent.HolderEpochAtSend = state.firstTried, state.holderAtSend, state.holderEpochAtSend
		// RelayIntent gives an unreadable intent its cause, which no row holds.
		if !endUnreadable {
			intent.LastError = state.lastError
		}
	}
	switch {
	case state.firstOfPair != "":
		return s.relayFirstOfPair(ctx, intent, state.firstOfPair, turn, fence, sendMade)
	case state.heldByOther:
		return s.deferHeldIntent(ctx, intent, state.heldUntil, fence)
	case state.missing:
		return settle(RelaySettle{intentState: model.IntentRefused})
	case state.done && intent.FirstTriedAt == nil:
		return settle(RelaySettle{intentState: state.doneState, failure: state.doneError})
	case state.done:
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
	intent.FirstTriedAt = state.firstTried
	intent.ConnectedOnly = state.connectedOnly

	resolved, err := readBeforeIntentSend(ctx, s, intent, func(ctx context.Context) (preparedIntent, error) {
		send, instead, err := attempt.prepare(ctx, state)
		return preparedIntent{send: send, settle: instead}, err
	})
	if err != nil {
		if _, refuse := errors.AsType[*unreadableFirstSend](err); refuse {
			return settle(RelaySettle{
				claim: state.claim, intentState: model.IntentRefused, attemptState: model.DeliveryStateFailed,
				failure: new(unreadableIntentRefusal(intent, err)), updateAttempt: true,
			})
		}
		return model.IntentOutcome{}, err
	}
	if resolved.settle != nil {
		return settle(*resolved.settle)
	}
	send := resolved.send
	intent.ControllerDelivery = send.controllerDelivery
	mayWaitForRole := !send.checked && intent.MayWaitForRole(intent.ControllerDelivery)
	message, isMessage := attempt.(*MessageRelay)
	if mayWaitForRole && !send.throughRoleService {
		var pinnedSession string
		switch attempt := attempt.(type) {
		case *MessageRelay:
			pinnedSession = attempt.read.SessionID
		case *CommentRelay:
			pinnedSession = core.Deref(attempt.read.SessionID)
		}
		if intent.WaitingForRole(intent.ControllerDelivery) ||
			(send.route == intent.Target && send.target.attemptSessionID == pinnedSession && refusedClasslessSend(intent, pinnedSession)) {
			send.target = send.target.markedRoleRetryTarget()
		}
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
	prepared, outcome := s.prepareDeliveryAudience(ctx, send)
<<<<<<< HEAD
	if isMessage && outcome.failure == "" {
		err := message.checkFixFinding(ctx, prepared.target)
		if errors.Is(err, errStaleFixFinding) {
			return settle(RelaySettle{
				claim: message.pending.AttemptClaim, intentState: model.IntentRefused, attemptState: model.DeliveryStateFailed,
				failure: new(err.Error()), updateAttempt: true,
			})
		}
=======
	if outcome.failure == "" {
		instead, err := attempt.refuseStale(ctx, prepared.target)
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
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
	if prepared.private, _, err = core.ProjectVisibility(ctx, s.Deps.Store.Pool, prepared.project); err != nil {
		if undoErr := attempt.undoStopped(ctx, fence); undoErr != nil {
			return model.IntentOutcome{}, undoErr
		}
		return model.IntentOutcome{}, err
	}
	beforeClock := time.Now()
	now, err := s.relayNow(ctx)
	if err != nil {
		if undoErr := attempt.undoStopped(ctx, fence); undoErr != nil {
			return model.IntentOutcome{}, undoErr
		}
		return model.IntentOutcome{}, err
	}
	created := attempt.createdAt()
	limit := state.deadline(intent, created, now)
	reconciling := state.hasUnconfirmedSend(intent, created)
	if reconciling && !now.Add(dispatchenvoy.CallWindow).Before(limit) {
		return s.deferUnconfirmedSend(ctx, intent, now, limit, fence)
	}
	if !now.Before(limit) {
		return s.settlePastBoundIntent(ctx, intent, attempt, state, now, fence)
	}
<<<<<<< HEAD
	sendBy := beforeClock.Add(limit.Sub(now))
	try, err := s.stampTry(ctx, intent, send, outcome, mayWaitForRole, reconciling)
=======
	untried, sendBy := state, beforeClock.Add(limit.Sub(now))
	try, err := attempt.stampTry(ctx, outcome, fence)
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
	if err != nil || try == nil {
		if undoErr := attempt.undoStopped(ctx, fence); undoErr != nil {
			return model.IntentOutcome{}, undoErr
		}
		return model.IntentOutcome{}, err
	}
	// intent keeps what the tries before this one left, which rolesend.EarlierCause reads from it.
	state.firstTried = try.firstTried
	if refused, stopped, err := s.searchIntakePrecheck(ctx, intent, send, attempt, state.claim, fence); stopped {
		return refused, err
	}
	now, err = s.relayNow(ctx)
	if err != nil {
		_, cleanupErr := s.endUnsentTry(ctx, intent, attempt, untried, *try, limit, sendBy, fence)
		if errors.Is(cleanupErr, model.ErrFencePassed) {
			return model.IntentOutcome{}, err
		}
		return model.IntentOutcome{}, errors.Join(err, cleanupErr)
	}
<<<<<<< HEAD
	if !now.Before(limit) || (reconciling && !now.Add(dispatchenvoy.CallWindow).Before(limit)) {
		return s.endUnsentTry(ctx, intent, attempt, state, *try, limit, sendBy, fence)
=======
	if !now.Before(limit) {
		return s.endUnsentTry(ctx, intent, attempt, untried, *try, limit, sendBy, fence)
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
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
		if errors.Is(outcome.beforeSendErr, errSearchIntakeController) {
			return s.settleSearchIntakeRefusal(ctx, intent, attempt, state.claim, fence)
		}
		if outcome.beforeSendErr != nil {
			return model.IntentOutcome{}, outcome.beforeSendErr
		}
		outcome.observeDelivered(fence)
	}
	if outcome.vacantRole && mayWaitForRole {
		outcome.roleNotKept = true
	}
	fence.RunAfterAnswered()

	if intentMayRetry(outcome) {
		now, err := s.relayNow(ctx)
		if err != nil {
			return model.IntentOutcome{}, err
		}
		if reconciling {
			delay := retry.Delay(intent.AttemptCount + 1)
			if _, err := s.deferHeldIntent(ctx, intent, now.Add(delay), fence); err != nil {
				return model.IntentOutcome{}, err
			}
			return model.IntentOutcome{Retry: true, Error: outcome.failure, AwaitsRoleService: outcome.answer != nil}, nil
		}
		roleRefusal := outcome.roleNotKept && mayWaitForRole
		if roleRefusal {
			intent.LastError = new(model.RoleVacancyRetryPrefix + intentFailure(intent, outcome))
		}
		tried := intent
		tried.FirstTriedAt = state.firstTried
		attempted := tried
		attempted.AttemptCount++
		deadline := state.deadline(attempted, created, now)
		if roleRefusal {
			if now.Before(deadline) {
				return s.recordIntentRetry(ctx, intent, attempt, outcome, fence)
			}
			return s.settlePastBoundIntent(ctx, attempted, attempt, state, now, fence)
		}
		if !state.connectedOnly && !attempted.RetryAgeApplies(attempted.ControllerDelivery, created) && waitsForItsLimit(outcome) {
			return s.recordIntentRetry(ctx, intent, attempt, outcome, fence)
		}
		if s.intentShouldRetry(tried, created, deadline, outcome, now) {
			return s.recordIntentRetry(ctx, intent, attempt, outcome, fence)
		}
	}

	answer, err := attempt.answer(ctx, outcome, state)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	*sendMade = *sendMade || answer.outcome.sendMade
	if answer.retry && !answer.outcome.queueUnanswered {
		return s.recordIntentRetry(ctx, intent, attempt, answer.outcome, fence)
	}
	if answer.secondarySend {
		answer.outcome.observeDelivered(fence)
	}
	again := answer.retry
	if answer.outcome.queueUnanswered && !again {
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
		if failure := intentFailure(intent, outcome); failure != "" {
			if err := s.recordCutoffAnswer(ctx, intent.ID, failure, fence); err != nil {
				return model.IntentOutcome{}, errors.Join(answer.cutoff, err)
			}
		}
		return model.IntentOutcome{}, answer.cutoff
	}
	if answer.handOn {
		turn.Release(true)
		fence.RunAfterHandedOn()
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
	})
}

func (s *Server) relayFirstOfPair(
	ctx context.Context, intent model.DeliveryIntent, firstID string, turn *model.SendTurn, fence model.Fence,
	sendMade *bool,
) (model.IntentOutcome, error) {
	first, waiting, err := loadPendingIntent(ctx, s.Deps.Store.Pool, firstID)
	if errors.Is(err, pgx.ErrNoRows) {
		return s.relayPendingIntent(ctx, intent, turn, fence, sendMade)
	}
	if err != nil {
		return model.IntentOutcome{}, err
	}
	if waiting {
		return s.deferHeldIntent(ctx, intent, *first.NextAttemptAt, fence)
	}
	release, taken := fence.Take(first)
	if !taken {
		return model.IntentOutcome{}, nil
	}
	outcome, err := s.relayPendingIntent(ctx, first, turn, fence, sendMade)
	release()
	if err != nil || !outcome.Settled {
		return outcome, err
	}
	return s.relayPendingIntent(ctx, intent, turn, fence, sendMade)
}

func loadPendingIntent(ctx context.Context, q core.Queryer, id string) (model.DeliveryIntent, bool, error) {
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

func (s *Server) endUnsentTry(
	ctx context.Context, intent model.DeliveryIntent, attempt RelayedAttempt, untried relayAttemptState,
	try stampedTry, limit, sendBy time.Time, fence model.Fence,
) (model.IntentOutcome, error) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), unsentTryCleanup)
	defer cancel()
<<<<<<< HEAD
	if try.changed {
		if err := s.undoStamp(cleanup, intent, try.firstTried, attempt.preparedClaimAt(), fence); err != nil {
			return model.IntentOutcome{}, err
		}
=======
	if err := attempt.undoStamp(cleanup, try, fence); err != nil {
		return model.IntentOutcome{}, err
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
	}
	if err := attempt.undoStopped(cleanup, fence); err != nil {
		return model.IntentOutcome{}, err
	}
	now, err := s.relayNow(cleanup)
	if err != nil {
		return model.IntentOutcome{}, err
	}
<<<<<<< HEAD
	deadline := state.deadline(intent, attempt.createdAt(), now)
	if state.hasUnconfirmedSend(intent, attempt.createdAt()) && !now.Add(dispatchenvoy.CallWindow).Before(deadline) {
		return s.deferUnconfirmedSend(cleanup, intent, now, deadline, fence)
	}
	if !now.Before(deadline) {
		return s.settlePastBoundIntent(ctx, intent, attempt, state, now, fence)
=======
	if !now.Before(untried.deadline(intent, attempt.createdAt(), now)) {
		return s.settlePastBoundIntent(ctx, intent, attempt, untried, now, fence)
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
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
	prepare(ctx context.Context, state relayAttemptState) (send resolvedDelivery, instead *RelaySettle, err error)
	undoStopped(ctx context.Context, fence model.Fence) error
	refuseStale(ctx context.Context, target ResolvedMention) (instead *RelaySettle, err error)
	stampTry(ctx context.Context, outcome SendOutcome, fence model.Fence) (*stampedTry, error)
	undoStamp(ctx context.Context, try stampedTry, fence model.Fence) error
	// nameHolder has an attempt that names nobody name the holder that Dispatch read before its send.
	nameHolder(ctx context.Context, tx pgx.Tx) error
	endUnreadable(ctx context.Context, tx pgx.Tx, failure string) (state string, lastError *string, err error)
	createdAt() time.Time
	preparedClaimAt() time.Time
	answer(ctx context.Context, outcome SendOutcome, state relayAttemptState) (relayAnswer, error)
	post() listenerwire.DispatchPost
	ownerEvents() []model.Event
	settleRow(ctx context.Context, tx pgx.Tx, in RelaySettle) (settledAttempt, error)
	readRow(ctx context.Context, tx pgx.Tx) (row settledAttempt, mine bool, err error)
}

func (s *Server) relayedAttemptOf(intent model.DeliveryIntent) RelayedAttempt {
	return &CommentRelay{S: s.Server, Intent: intent}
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
	missing           bool
	done              bool
	doneState         string
	doneError         *string
	heldByOther       bool
	heldUntil         time.Time
	firstOfPair       string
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

<<<<<<< HEAD
func (s relayAttemptState) hasUnconfirmedSend(intent model.DeliveryIntent, attemptCreatedAt time.Time) bool {
	intent.FirstTriedAt = s.firstTried
	return !s.connectedOnly && intent.HasUnconfirmedFirstTry(attemptCreatedAt)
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

=======
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
type relayAnswer struct {
	outcome       SendOutcome
	claim         AttemptClaim
	answered      listenerAnswered
	handOn        bool
	cutoff        error
	secondarySend bool
	retry         bool
}

type RelaySettle struct {
	claim         AttemptClaim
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
		return s.Deps.Events.LockOwners(ctx, tx, attempt.ownerEvents()...)
	})
	if err != nil {
		return model.IntentOutcome{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockIntentAttemptTx(ctx, tx, intent); err != nil {
		return model.IntentOutcome{}, err
	}

	var receipt *settledAttempt
	var wrote bool
	intentState, lastError := in.intentState, in.failure
	if in.updateAttempt {
		if in, err = keptDeliveryExpired(ctx, tx, attempt.post(), intent, in); err != nil {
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

func (s *Server) endUnreadableIntent(
	ctx context.Context, intent model.DeliveryIntent, failure string, refuse bool, fence model.Fence,
) (model.IntentOutcome, error) {
	tx, err := s.Begin(ctx)
	if err != nil {
		return model.IntentOutcome{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockIntentAttemptTx(ctx, tx, intent); err != nil {
		return model.IntentOutcome{}, err
	}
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
	if refuse && state == model.DeliveryStateFailed && core.Deref(lastError) == failure {
		intentState = model.IntentRefused
	}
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
		if attemptEnded && state == model.IntentFailed {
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

func keptDeliveryExpired(
	ctx context.Context, tx pgx.Tx, post listenerwire.DispatchPost, intent model.DeliveryIntent, in RelaySettle,
) (RelaySettle, error) {
	role := routeRole(intent.Target)
	sent := in.attemptState == model.DeliveryStateSent
	if role == "" || in.envelopeID == nil || !sent && in.attemptState != model.DeliveryStateQueued {
		return in, nil
	}
	forwardUnconfirmed, found, err := store.ReadKeptDeliveryExpiry(ctx, tx,
		store.KeptDeliveryExpiry{EnvelopeID: *in.envelopeID, Role: role, PostKind: post.Kind, PostID: post.ID})
	if err != nil || !found {
		return in, err
	}
	in.intentState, in.attemptState, in.envelopeID = model.IntentFailed, model.DeliveryStateFailed, nil
	kept, end := rolesend.EarlierCause(intent), rolesend.KeptEnd{Sent: sent, ForwardUnconfirmed: forwardUnconfirmed}
	in.failure = new(cmp.Or(rolesend.LastingCause(kept), end.Failure()))
	in.undelivered = new(end.Tell(kept))
	return in, nil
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
	firstTried *time.Time
	// changed is whether the stamp changed the intent's row.
	changed bool
}

<<<<<<< HEAD
var stampTrySQL = `
		/* stamp dispatch intent first try */
		update delivery_intents
		set first_tried_at = case when $6 and attempt_count > 0 then first_tried_at
		                          else coalesce(first_tried_at, now()) end,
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
	ctx context.Context, intent model.DeliveryIntent, send resolvedDelivery, outcome SendOutcome, mayWaitForRole, reconciling bool,
) (*stampedTry, error) {
	cause, holder, epoch := intent.LastError, intent.HolderAtSend, intent.HolderEpochAtSend
	if routeRole(intent.Target) != "" {
		if rolesend.LastingCause(rolesend.EarlierCause(intent)) == "" {
			holder, epoch = send.target.holderRead()
		}
		switch {
		case outcome.failure != "" && !reconciling:
			failure := intentFailure(intent, outcome)
			if mayWaitForRole && (outcome.vacantRole || intent.WaitingForRole(intent.ControllerDelivery)) {
				failure = model.RoleVacancyRetryPrefix + failure
			}
			cause = &failure
		case rolesend.LastingCause(intent.LastRetryFailure()) == "":
			cause = nil
		case send.throughRoleService:
			cause = new(rolesend.UnconfirmedCause)
			if mayWaitForRole && intent.WaitingForRole(intent.ControllerDelivery) {
				cause = new(model.RoleVacancyRetryPrefix + rolesend.UnconfirmedCause)
			}
		}
	}
	try := stampedTry{changed: intent.FirstTriedAt == nil || !same(cause, intent.LastError) ||
		!same(holder, intent.HolderAtSend) || !same(epoch, intent.HolderEpochAtSend)}
	err := s.Deps.Store.Pool.QueryRow(ctx, stampTrySQL, intent.ID, intent.FirstTriedAt, cause, holder, epoch, mayWaitForRole).Scan(&try.firstTried)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &try, err
}

func same[T comparable](a, b *T) bool { return a == b || a != nil && b != nil && *a == *b }

// undoStamp makes the row of intent, which is as it was before the try that began at stampedAt, that again.
func (s *Server) undoStamp(ctx context.Context, intent model.DeliveryIntent, stampedAt *time.Time, claim time.Time, fence model.Fence) error {
	tx, err := s.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `
		update delivery_intents
		set first_tried_at = $3, last_error = $4, holder_at_send = $5, holder_epoch_at_send = $6
		where id = $1 and state = 'pending' and first_tried_at is not distinct from $2::timestamptz
		  and ($8::boolean or claimed_at = $7)
	`, intent.ID, stampedAt, intent.FirstTriedAt, intent.LastError, intent.HolderAtSend, intent.HolderEpochAtSend, claim, fence.Hold != nil); err != nil {
		return err
	}
	if err := fence.Lock(ctx, tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Server) recordCutoffAnswer(ctx context.Context, intentID, failure string, fence model.Fence) error {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), unsentTryCleanup)
	defer cancel()
	tx, err := s.Begin(cleanup)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(cleanup) }()
	if _, err := tx.Exec(cleanup, `
		update delivery_intents set last_error = $2
		where id = $1 and state = 'pending' and first_tried_at is not null and attempt_count = 0
		  and nullif(last_error, '') is null
	`, intentID, failure); err != nil {
		return err
	}
	if err := fence.Lock(cleanup, tx); err != nil {
		return err
	}
	return tx.Commit(cleanup)
}

=======
const stampTrySQL = `
		update delivery_intents d
		set first_tried_at = coalesce(d.first_tried_at, now()),
		    comment_relay_first_tried_at = coalesce(d.comment_relay_first_tried_at, now()),
		    last_error = $3, holder_at_send = $4, holder_epoch_at_send = $5
		where d.id = $1 and d.state = 'pending' and d.first_tried_at is not distinct from $2::timestamptz
		  and exists (
		      select 1 from comment_deliveries held
		      where held.comment_id = d.post_id and held.target = d.target and held.attempt = d.attempt
		        and held.state = 'pending'
		  )
		returning d.first_tried_at`

func same[T comparable](a, b *T) bool { return a == b || a != nil && b != nil && *a == *b }

>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
const markCommentListSQL = `
		select comment_list_mark(issue_key, artifact_id, id) from comments where id = $1`

func queueIntentReceipt(b *store.WriteBatch, attempt model.CommentDelivery) {
	b.Queue("name the receipt on the attempt's pending intents", `
		update delivery_intents i set receipt_event_id = `+store.LatestEventID+`
		from comment_deliveries answered
		where answered.comment_id = $1 and answered.target = $2 and answered.attempt = $3
		  and `+model.IntentAttemptSQL("i", "answered")+`
		  and i.state = 'pending' and i.receipt_event_id is null`,
		attempt.CommentID, attempt.Target, attempt.Attempt)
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
	attempted := intent
	attempted.AttemptCount++
	deadline := state.deadline(attempted, attempt.createdAt(), now)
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
	if err := lockIntentAttemptTx(ctx, tx, intent); err != nil {
		return model.IntentOutcome{}, err
	}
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

func (s *Server) deferUnconfirmedSend(ctx context.Context, intent model.DeliveryIntent, now, deadline time.Time, fence model.Fence) (model.IntentOutcome, error) {
	outcome, err := s.deferHeldIntent(ctx, intent, now.Add(retry.MaxDelay), fence)
	outcome.SendWindowClosed = err == nil && !now.Before(deadline)
	return outcome, err
}

func (s *Server) settlePastBoundIntent(
	ctx context.Context, intent model.DeliveryIntent, attempt RelayedAttempt, state relayAttemptState, now time.Time,
	fence model.Fence,
) (model.IntentOutcome, error) {
	created := attempt.createdAt()
	deadline := state.deadline(intent, created, now)
	if state.hasUnconfirmedSend(intent, created) {
		return s.deferUnconfirmedSend(ctx, intent, now, deadline, fence)
	}
	var failure string
	var known rolesend.Account
<<<<<<< HEAD
	intent.FirstTriedAt = state.firstTried
	priorFailure := intent.LastRetryFailure()
	waitsForRole := !state.connectedOnly && intent.WaitingForRole(intent.ControllerDelivery)
	endWithPriorFailure := state.connectedOnly || intent.OutsideControllerWait(intent.ControllerDelivery) ||
		intent.RetryAgeApplies(intent.ControllerDelivery, created)
	if priorFailure != "" && (endWithPriorFailure || waitsForRole) {
		if message, ok := attempt.(*MessageRelay); ok && message.title == "" {
			found, err := message.resolve(ctx, state.protected)
			if err != nil {
				return model.IntentOutcome{}, err
			}
			message.title = found.title
		}
	}
	if priorFailure != "" && endWithPriorFailure {
		failure = priorFailure
=======
	if intent.LastError != nil && *intent.LastError != "" {
		failure = *intent.LastError
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
		known = rolesend.Tell("", failure)
	} else {
		bound := model.IntentSendWindow
		if deadline.Before(intent.WindowBound(created)) {
			bound = model.IntentMaxRetryAge
		}
		triedBefore := state.firstTried != nil
		hours := int(bound / time.Hour)
		failure = fmt.Sprintf(intentPastBoundFormat, hours)
		known = rolesend.Account{Arrival: rolesend.NotDelivered, Why: fmt.Sprintf(neverSentWhyFormat, hours), Own: true}
		if waitsForRole && priorFailure != "" {
			prior := rolesend.Tell("", priorFailure)
			if prior.Arrival == rolesend.NotDelivered {
				failure = fmt.Sprintf("%s. The relay stopped after %d hours", strings.TrimSuffix(priorFailure, "."), hours)
			} else {
				failure, known = prior.Failure, prior
				known.Why = fmt.Sprintf("%s. The relay stopped after %d hours", strings.TrimSuffix(prior.Why, "."), hours)
			}
		} else if triedBefore {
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
				if known.Failure != "" {
					known.Why += " and its event was not published"
				} else if triedBefore {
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
	if err := lockIntentAttemptTx(ctx, tx, intent); err != nil {
		return model.IntentOutcome{}, err
	}
	if outcome.answerLost() {
		if err := attempt.nameHolder(ctx, tx); err != nil {
			return model.IntentOutcome{}, err
		}
	}
	failure := intentFailure(intent, outcome)
	if intent.WaitingForRole(intent.ControllerDelivery) {
		failure = model.RoleVacancyRetryPrefix + failure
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
	if err := fence.Lock(ctx, tx); err != nil {
		return model.IntentOutcome{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return model.IntentOutcome{}, err
	}
	return model.IntentOutcome{Retry: true, Error: outcome.failure, AwaitsRoleService: outcome.answer != nil}, nil
}

func intentClaimMirrorSQL(table, setMore, where, columns, intentParam string) string {
	return intentClaimSQL(table, setMore, where, columns, intentParam) + `
		select att.*, upd.first_tried_at, upd.last_error, upd.holder_at_send, upd.holder_epoch_at_send from att left join upd on true`
}

func intentSendClaimSQL(table, setMore, where, columns, intentParam string) string {
	return intentClaimSQL(table, setMore, where, columns, intentParam) + `
		select att.*, tried.comment_relay_first_tried_at is null
		from att, (select comment_relay_first_tried_at from delivery_intents where id = ` + intentParam + `) tried`
}

func intentClaimSQL(table, setMore, where, columns, intentParam string) string {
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
		)`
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
