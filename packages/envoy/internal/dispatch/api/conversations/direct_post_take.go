package conversations

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// DirectSendReceiptWait is how long the accept of a direct Send older than a minute waits for the
// listener's records of it, where the session does not say how long it waits for the answer
// (receiptEnd). It is exported because a test whose server runs on a held clock moves that clock
// past the wait to make an accept find no record.
const DirectSendReceiptWait = 750 * time.Millisecond

const receiptAnswerMargin = time.Second

const acceptWaitDescription = "The header Prefer: wait=N says that the session still waits N whole seconds for the answer. " +
	"Dispatch then waits for that record until one second before that time ends, counted from the request's arrival, " +
	"and accepts nothing by the record after it. "

func receiptEnd(ctx context.Context, prefer []string) (end time.Time, said bool) {
	arrived, known := accesslog.Arrived(ctx)
	if !known {
		return time.Time{}, false
	}
	for _, value := range prefer {
		for _, preference := range strings.Split(value, ",") {
			name, seconds, _ := strings.Cut(strings.TrimSpace(preference), "=")
			if !strings.EqualFold(strings.TrimSpace(name), "wait") {
				continue
			}
			wait, err := strconv.ParseUint(strings.TrimSpace(seconds), 10, 31)
			if err != nil {
				return time.Time{}, false
			}
			return arrived.Add(min(time.Duration(wait)*time.Second, contracts.UserTurnAcceptLongest) - receiptAnswerMargin), true
		}
	}
	return time.Time{}, false
}

const acceptForbiddenSession = "session may accept only its own delivery"

type directSendReceiptReader interface {
	DirectSendReceivedAt(context.Context, string, string, int, string, string) (time.Time, string, error)
}

type acceptReceipt struct {
	saved      bool
	token      string
	receivedAt time.Time
	eventID    string
	acceptBy   time.Time
}

type commentTake struct {
	actor     model.Actor
	comment   string
	target    *string
	number    int
	storedAt  time.Time
	elapsedMs float64
	prefer    []string
	repeats   bool
	missing   error
}

type takenComment struct {
	attempt model.CommentDelivery
	body    string
	already bool
}

const acceptDirectComment = `coalesce((
	select c.issue_key is null and c.artifact_id is null and c.broadcast_id is null and head.broadcast_id is null
	       and (select array_agg(m.target) from comment_mentions m where m.comment_id = c.id) = array['session:' || $3::text]
	       and (select array_agg(m.target) from comment_mentions m where m.comment_id = head.id) = array['session:' || $3::text]
	from comments c join comments head on head.id = case when c.reply_to is null then c.id else c.reply_to end
	where c.id = $1
), false)`

const acceptCommentByAuthor = `coalesce(
	lower(requested_by ->> 'id') = (select lower(author ->> 'id') from comments where id = $1),
	false)`

func (s *Server) takeCommentDelivery(w http.ResponseWriter, r *http.Request) {
	s.takeCommentDeliveryOf(w, r, core.V2Body[AcceptDeliveryStateInput](r))
}

func (s *Server) takeCommentDeliveryOf(w http.ResponseWriter, r *http.Request, input AcceptDeliveryStateInput) {
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	storedAt, elapsedMs := acceptTimingOf(input.EnvoyStoredAt, input.PluginReceiptToAcceptMS)
	id := r.PathValue("id")
	version2 := core.RequestAPIVersion(r) == core.ApiV2
	missingCode := apicode.DeliveryNotFound
	if !version2 {
		missingCode = apicode.CommentNotFound
	}
	missing := core.Errorf(missingCode, "comment %s has no delivery attempt %s", id, r.PathValue("attempt"))
	number, err := strconv.Atoi(r.PathValue("attempt"))
	if err != nil || number < 1 || !core.FitsIntegerColumn(number) {
		s.WriteHandlerError(w, r, missing)
		return
	}
	ctx := r.Context()
	comment, err := conversationkit.Of(s.Server).LoadComment(ctx, s.Deps.Store.Pool, id)
	if err != nil {
		if core.Unaddressed(err) {
			core.WriteError(w, r, apicode.CommentNotFound, "comment not found")
			return
		}
		s.WriteHandlerError(w, r, err)
		return
	}
	var target *string
	if conversationkit.OnMessageRoute(ctx) {
		if target, err = core.MessageMention(ctx, s.Deps.Store.Pool, comment.ID); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if target == nil {
			s.WriteHandlerError(w, r, missing)
			return
		}
	}
	messageRoute := conversationkit.OnMessageRoute(ctx)
	taken, err := s.takeCommentDeliveryLocked(ctx, commentTake{
		actor: actor, comment: comment.ID, target: target, number: number, storedAt: storedAt, elapsedMs: elapsedMs,
		prefer: r.Header.Values("Prefer"), repeats: messageRoute && version2, missing: missing,
	}, acceptReceipt{saved: input.State == "saved", token: input.FirstHandling})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	accepted := core.AcceptedCommentDelivery{CommentDelivery: taken.attempt, Body: taken.body}
	if taken.already {
		core.WriteJSON(w, http.StatusOK, AcceptedMessageDeliveryV2{AcceptedDelivery: core.AcceptedMessageOf(accepted), AlreadyAccepted: true})
		return
	}
	conversationkit.AnswerPost(w, r, http.StatusOK, accepted)
}

func (s *Server) takeCommentDeliveryLocked(ctx context.Context, take commentTake, receipt acceptReceipt) (takenComment, error) {
	actor, number := take.actor, take.number
	tx, comment, _, err := s.beginStoredCommentWrite(ctx, take.comment, nil)
	if err != nil {
		return takenComment{}, err
	}
	defer tx.Rollback(ctx)
	var direct, byPerson, byAgent, latest, byAuthor, fresh bool
	var taken *int
	var requester *string
	attempt, err := conversationkit.ScanCommentDelivery(tx.QueryRow(ctx, `
		select `+inboxsql.CommentDeliveryColumns+`,
		       `+acceptDirectComment+`,
		       (select author ->> 'kind' = 'user' from comments where id = $1),
		       (select author ? 'act' from comments where id = $1),
		       attempt = (select max(attempt) from comment_deliveries l where l.comment_id = $1 and l.target = d.target),
		       (select min(attempt) from comment_deliveries a where a.comment_id = $1 and a.accepted_at is not null),
		       requested_by ->> 'kind',
		       `+acceptCommentByAuthor+`,
		       `+acceptFresh+`
		from comment_deliveries d
		where comment_id = $1 and attempt = $2 and ($4::text is null or target = $4)
		order by target = 'session:' || $3::text desc, target
		limit 1
		for update
	`, comment.ID, number, actor.ID, take.target),
		&direct, &byPerson, &byAgent, &latest, &taken, &requester, &byAuthor, &fresh)
	if errors.Is(err, pgx.ErrNoRows) {
		return takenComment{}, take.missing
	}
	if err != nil {
		return takenComment{}, err
	}
	session := core.Deref(attempt.SessionID)
	intentNamesActor, err := CommittedIntentNamesSession(ctx, tx, attempt, actor.ID)
	if err != nil {
		return takenComment{}, err
	}
	if take.repeats && attempt.AcceptedAt != nil && core.Deref(attempt.AcceptedAs) == AcceptedAsUserTurn && AttemptIsFor(session, actor.ID) {
		if err := tx.Rollback(ctx); err != nil {
			return takenComment{}, err
		}
		return takenComment{attempt: attempt, body: comment.Body, already: true}, nil
	}
	ownsAttempt := AttemptIsFor(session, actor.ID) || intentNamesActor
	switch {
	case !ownsAttempt:
		dropDirectRefusal(ctx, comment)
		shown, err := ShowsAttempt(ctx, tx, attempt)
		switch {
		case err != nil:
			return takenComment{}, err
		case !shown:
			return takenComment{}, take.missing
		}
		return takenComment{}, core.Errorf(apicode.AcceptForbidden, "%s", acceptForbiddenSession)
	case !direct:
		return takenComment{}, core.Errorf(apicode.AcceptNotDirect, "only a direct post written to this session, on no issue and from no broadcast, is taken as its turn")
	case !byPerson:
		return takenComment{}, core.Errorf(apicode.AcceptNotWrittenByPerson, "only a post a person wrote is taken as the session's turn")
	case byAgent:
		return takenComment{}, core.Errorf(apicode.AcceptWrittenByAgent, "this post was written by an agent acting for the person, so it is shown as a card rather than taken as the session's turn")
	case attempt.Delivery != "aside" && attempt.Delivery != "steer":
		return takenComment{}, core.Errorf(apicode.AcceptNotAsideOrSteer, "attempt %d is a %s, and only a Send or an Aside is taken as the session's turn", number, attempt.Delivery)
	case taken != nil:
		return takenComment{}, core.Errorf(apicode.AcceptAlreadyAccepted, "attempt %d of this post was already accepted", *taken)
	case !latest:
		return takenComment{}, core.Errorf(apicode.AcceptSuperseded, "attempt %d is not this post's latest attempt", number)
	case requester == nil || *requester != "user":
		return takenComment{}, core.Errorf(apicode.AcceptNotRequestedByPerson, "no person requested attempt %d", number)
	case !byAuthor:
		return takenComment{}, core.Errorf(apicode.AcceptNotRequestedByAuthor, "attempt %d was requested by someone other than the person who wrote the post", number)
	case attempt.State != model.DeliveryStatePending && !model.DeliveryTaken(attempt.State):
		return takenComment{}, core.Errorf(apicode.AcceptFailed, "attempt %d failed, and only a pending, sent or queued attempt is taken as the session's turn", number)
	}
	stale := core.Errorf(apicode.AcceptStale, "attempt %d was requested more than a minute ago", number)
	fresh = fresh || receipt.saved
	if !fresh {
		if attempt.ConnectedOnly || isSessionSwitchComment(comment, attempt.Delivery) {
			return takenComment{}, stale
		}
		if receipt.receivedAt.IsZero() {
			claim, keyed := ctx.Value(core.RequestKeyClaimKey{}).(core.RequestKeyClaim)
			reader, ok := s.Deps.AgentPublisher.(directSendReceiptReader)
			if !ok || !keyed || receipt.token == "" {
				return takenComment{}, stale
			}
			if err := tx.Rollback(ctx); err != nil {
				return takenComment{}, err
			}
			end, said := receiptEnd(ctx, take.prefer)
			var proofCtx context.Context
			var cancel context.CancelFunc
			if said {
				proofCtx, cancel = s.Clock().WithDeadline(ctx, end)
			} else {
				proofCtx, cancel = s.Clock().WithTimeout(ctx, DirectSendReceiptWait)
			}
			at, eventID, err := reader.DirectSendReceivedAt(proofCtx, actor.ID, comment.ID, number, claim.Logical, receipt.token)
			cancel()
			if err != nil || at.IsZero() || eventID == "" {
				return takenComment{}, stale
			}
			return s.takeCommentDeliveryLocked(ctx, take, acceptReceipt{receivedAt: at, eventID: eventID, acceptBy: end})
		}
		if attempt.EnvelopeID != nil && *attempt.EnvelopeID != receipt.eventID ||
			!receipt.acceptBy.IsZero() && !s.Clock().Now().Before(receipt.acceptBy) {
			return takenComment{}, stale
		}
	}
	if attempt.WithdrawnAt != nil {
		return takenComment{}, core.Errorf(apicode.AcceptWithdrawn, "a Stop of this session withdrew attempt %d, so the session dropped the post and does not take it", number)
	}
	acceptance, err := tx.Exec(ctx, `insert into comment_acceptances (comment_id) values ($1) on conflict (comment_id) do nothing`, comment.ID)
	if err != nil {
		return takenComment{}, err
	}
	if acceptance.RowsAffected() == 0 {
		return takenComment{}, core.Errorf(apicode.AcceptAlreadyAccepted, "this post was already accepted")
	}
	var receivedAt *time.Time
	if !fresh {
		receivedAt = &receipt.receivedAt
	}
	accepted, err := conversationkit.ScanCommentDelivery(tx.QueryRow(ctx, `
		update comment_deliveries set accepted_at = now(), accepted_as = $4, session_id = $5
		where comment_id = $1 and target = $2 and attempt = $3
		  and ($6::timestamptz is null or $6::timestamptz between clock_timestamp() - interval '1 minute' and clock_timestamp())
		returning `+inboxsql.CommentDeliveryColumns,
		comment.ID, attempt.Target, number, AcceptedAsUserTurn, actor.ID, receivedAt,
	))
	if !fresh && errors.Is(err, pgx.ErrNoRows) {
		return takenComment{}, stale
	}
	if err != nil {
		return takenComment{}, err
	}
	appended, err := s.AppendEvent(ctx, tx, model.CommentAccepted.New(core.CommentOwner(comment).Event(actor), actor, model.CommentAcceptedEventPayload{
		CommentID: comment.ID, Attempt: number, SessionID: actor.ID, AcceptedAs: AcceptedAsUserTurn,
		Target: attempt.Target, DirectSessionID: core.Deref(comment.DirectSessionID),
	}))
	if err != nil {
		return takenComment{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return takenComment{}, err
	}
	committed := s.Deps.Events.CommitReturned()
	accesslog.NoteDeliveryAccept(ctx, comment.ID, take.storedAt, take.elapsedMs)
	if s.DeliveryAcceptLatency != nil && accepted.AcceptedAt != nil && !receipt.saved {
		if elapsed := accepted.AcceptedAt.Sub(accepted.CreatedAt); elapsed >= 0 {
			s.DeliveryAcceptLatency.Observe(elapsed.Seconds())
		}
	}
	s.PublishAt(ctx, committed, appended)
	return takenComment{attempt: accepted, body: comment.Body}, nil
}
