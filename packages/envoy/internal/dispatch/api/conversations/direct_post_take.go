package conversations

import (
	"context"
	"errors"
	"fmt"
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

func receiptEnd(r *http.Request) (end time.Time, said bool) {
	arrived, known := accesslog.Arrived(r.Context())
	if !known {
		return time.Time{}, false
	}
	for _, value := range r.Header.Values("Prefer") {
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
	promise    *string
	token      string
	receivedAt time.Time
	eventID    string
	acceptBy   time.Time
}

type commentTake struct {
	actor     model.Actor
	comment   model.Comment
	target    *string
	number    int
	storedAt  time.Time
	elapsedMs float64
	missing   func()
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

type CommentTakeInput struct {
	AcceptDeliveryStateInput
	WriteReceipt *string `json:"write_receipt,omitempty" enum:"required" nullable:"true"`
}

type CommentWriteReceiptInput struct {
	State string       `json:"state"`
	Actor *model.Actor `json:"actor"`
}

func (s *Server) takeCommentDelivery(w http.ResponseWriter, r *http.Request) {
	switch arm := core.V2BodyArm(r).(type) {
	case CommentWriteReceiptInput:
		s.recordCommentWriteReceipt(w, r, arm)
	case CommentTakeInput:
		s.takeCommentDeliveryPromising(w, r, arm.AcceptDeliveryStateInput, arm.WriteReceipt)
	default:
		s.takeCommentDeliveryOf(w, r, core.V2Body[AcceptDeliveryStateInput](r))
	}
}

func (s *Server) takeCommentDeliveryOf(w http.ResponseWriter, r *http.Request, input AcceptDeliveryStateInput) {
	s.takeCommentDeliveryPromising(w, r, input, nil)
}

func (s *Server) takeCommentDeliveryPromising(w http.ResponseWriter, r *http.Request, input AcceptDeliveryStateInput, promise *string) {
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	storedAt, elapsedMs := acceptTimingOf(input.EnvoyStoredAt, input.PluginReceiptToAcceptMS)
	id := r.PathValue("id")
	missing := func() {
		if strings.HasPrefix(r.URL.Path, "/api/v1/") {
			core.WriteError(w, r, apicode.CommentNotFound, fmt.Sprintf("comment %s has no delivery attempt %s", id, r.PathValue("attempt")))
			return
		}
		core.WriteError(w, r, apicode.DeliveryNotFound, fmt.Sprintf("comment %s has no delivery attempt %s", id, r.PathValue("attempt")))
	}
	number, err := strconv.Atoi(r.PathValue("attempt"))
	if err != nil || number < 1 || !core.FitsIntegerColumn(number) {
		missing()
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
			missing()
			return
		}
	}
	s.takeCommentDeliveryLocked(w, r, commentTake{
		actor: actor, comment: comment, target: target, number: number, storedAt: storedAt, elapsedMs: elapsedMs, missing: missing,
	}, acceptReceipt{saved: input.State == "saved", promise: promise, token: input.FirstHandling})
}

func (s *Server) takeCommentDeliveryLocked(w http.ResponseWriter, r *http.Request, take commentTake, receipt acceptReceipt) {
	actor, number, missing := take.actor, take.number, take.missing
	ctx := r.Context()
	tx, comment, _, err := s.beginStoredCommentWrite(ctx, take.comment.ID, nil)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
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
		missing()
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	session := core.Deref(attempt.SessionID)
	intentNamesActor, err := CommittedIntentNamesSession(ctx, tx, attempt, actor.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	_, messageRoute := core.MessageRouteOf(r)
	repeatAnswered := messageRoute && core.RequestAPIVersion(r) == core.ApiV2
	if repeatAnswered && attempt.AcceptedAt != nil && core.Deref(attempt.AcceptedAs) == AcceptedAsUserTurn && conversationkit.AttemptIsFor(session, actor.ID) {
		if err := tx.Rollback(ctx); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		core.WriteJSON(w, http.StatusOK, AcceptedMessageDeliveryV2{
			AcceptedDelivery: core.AcceptedMessageOf(core.AcceptedCommentDelivery{CommentDelivery: attempt, Body: comment.Body}),
			AlreadyAccepted:  true,
		})
		return
	}
	ownsAttempt := conversationkit.AttemptIsFor(session, actor.ID) || intentNamesActor
	switch {
	case !ownsAttempt:
		dropDirectRefusal(ctx, comment)
		shown, err := ShowsAttempt(ctx, tx, attempt)
		switch {
		case err != nil:
			s.WriteHandlerError(w, r, err)
		case !shown:
			missing()
		default:
			core.WriteError(w, r, apicode.AcceptForbidden, acceptForbiddenSession)
		}
		return
	case !direct:
		core.WriteError(w, r, apicode.AcceptNotDirect,
			"only a direct post written to this session, on no issue and from no broadcast, is taken as its turn")
		return
	case !byPerson:
		core.WriteError(w, r, apicode.AcceptNotWrittenByPerson, "only a post a person wrote is taken as the session's turn")
		return
	case byAgent:
		core.WriteError(w, r, apicode.AcceptWrittenByAgent,
			"this post was written by an agent acting for the person, so it is shown as a card rather than taken as the session's turn")
		return
	case attempt.Delivery != "aside" && attempt.Delivery != "steer":
		core.WriteError(w, r, apicode.AcceptNotAsideOrSteer,
			fmt.Sprintf("attempt %d is a %s, and only a Send or an Aside is taken as the session's turn", number, attempt.Delivery))
		return
	case taken != nil:
		core.WriteError(w, r, apicode.AcceptAlreadyAccepted, fmt.Sprintf("attempt %d of this post was already accepted", *taken))
		return
	case !latest:
		core.WriteError(w, r, apicode.AcceptSuperseded, fmt.Sprintf("attempt %d is not this post's latest attempt", number))
		return
	case requester == nil || *requester != "user":
		core.WriteError(w, r, apicode.AcceptNotRequestedByPerson, fmt.Sprintf("no person requested attempt %d", number))
		return
	case !byAuthor:
		core.WriteError(w, r, apicode.AcceptNotRequestedByAuthor,
			fmt.Sprintf("attempt %d was requested by someone other than the person who wrote the post", number))
		return
	case attempt.State != model.DeliveryStatePending && !model.DeliveryTaken(attempt.State):
		core.WriteError(w, r, apicode.AcceptFailed,
			fmt.Sprintf("attempt %d failed, and only a pending, sent or queued attempt is taken as the session's turn", number))
		return
	}
	stale := func() {
		core.WriteError(w, r, apicode.AcceptStale, fmt.Sprintf("attempt %d was requested more than a minute ago", number))
	}
	fresh = fresh || receipt.saved
	if !fresh {
		if attempt.ConnectedOnly || isSessionSwitchComment(comment, attempt.Delivery) {
			stale()
			return
		}
		if receipt.receivedAt.IsZero() {
			claim, keyed := ctx.Value(core.RequestKeyClaimKey{}).(core.RequestKeyClaim)
			reader, ok := s.Deps.AgentPublisher.(directSendReceiptReader)
			if !ok || !keyed || receipt.token == "" {
				stale()
				return
			}
			if err := tx.Rollback(ctx); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			end, said := receiptEnd(r)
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
				stale()
				return
			}
			s.takeCommentDeliveryLocked(w, r, take, acceptReceipt{receivedAt: at, eventID: eventID, acceptBy: end, promise: receipt.promise})
			return
		}
		if attempt.EnvelopeID != nil && *attempt.EnvelopeID != receipt.eventID ||
			!receipt.acceptBy.IsZero() && !s.Clock().Now().Before(receipt.acceptBy) {
			stale()
			return
		}
	}
	if attempt.WithdrawnAt != nil {
		core.WriteError(w, r, apicode.AcceptWithdrawn,
			fmt.Sprintf("a Stop of this session withdrew attempt %d, so the session dropped the post and does not take it", number))
		return
	}
	acceptance, err := tx.Exec(ctx, `insert into comment_acceptances (comment_id) values ($1) on conflict (comment_id) do nothing`, comment.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if acceptance.RowsAffected() == 0 {
		core.WriteError(w, r, apicode.AcceptAlreadyAccepted, "this post was already accepted")
		return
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
		stale()
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	appended, err := s.AppendEvent(ctx, tx, model.CommentAccepted.New(core.CommentOwner(comment).Event(actor), actor, model.CommentAcceptedEventPayload{
		CommentID: comment.ID, Attempt: number, SessionID: actor.ID, AcceptedAs: AcceptedAsUserTurn,
		Target: attempt.Target, DirectSessionID: core.Deref(comment.DirectSessionID),
	}))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	published := []model.Event{appended}
	if receipt.saved {
		written, events, err := conversationkit.Of(s.Server).RecordWriteReceipt(ctx, tx, comment, number, actor, model.WriteReceiptWritten)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		accepted, published = written, append(published, events...)
	} else {
		try := conversationkit.ReceiptTry{PostID: comment.ID, Target: attempt.Target, Attempt: number}
		promised, err := conversationkit.PromiseWriteReceipt(ctx, tx, try, actor.ID, receipt.promise)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if promised != nil {
			accepted = *promised
		}
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	committed := s.Deps.Events.CommitReturned()
	accesslog.NoteDeliveryAccept(ctx, comment.ID, take.storedAt, take.elapsedMs)
	if s.DeliveryAcceptLatency != nil && accepted.AcceptedAt != nil && !receipt.saved {
		if elapsed := accepted.AcceptedAt.Sub(accepted.CreatedAt); elapsed >= 0 {
			s.DeliveryAcceptLatency.Observe(elapsed.Seconds())
		}
	}
	s.PublishAt(ctx, committed, published...)
	conversationkit.AnswerPost(w, r, http.StatusOK, core.AcceptedCommentDelivery{CommentDelivery: accepted, Body: comment.Body})
}

func (s *Server) recordCommentWriteReceipt(w http.ResponseWriter, r *http.Request, input CommentWriteReceiptInput) {
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	id := r.PathValue("id")
	number, err := strconv.Atoi(r.PathValue("attempt"))
	if err != nil || number < 1 || !core.FitsIntegerColumn(number) {
		core.WriteError(w, r, apicode.DeliveryNotFound, fmt.Sprintf("comment %s has no delivery attempt %s", id, r.PathValue("attempt")))
		return
	}
	ctx := r.Context()
	if _, err := conversationkit.Of(s.Server).LoadComment(ctx, s.Deps.Store.Pool, id); err != nil {
		if core.Unaddressed(err) {
			core.WriteError(w, r, apicode.CommentNotFound, "comment not found")
			return
		}
		s.WriteHandlerError(w, r, err)
		return
	}
	tx, comment, _, err := s.beginStoredCommentWrite(ctx, id, nil)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	stored, appended, err := conversationkit.Of(s.Server).RecordWriteReceipt(ctx, tx, comment, number, actor, input.State)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer, err := conversationkit.TimedCommentAttempt(ctx, tx, stored)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.PublishAt(ctx, s.Deps.Events.CommitReturned(), appended...)
	conversationkit.AnswerPost(w, r, http.StatusOK, core.AcceptedCommentDelivery{CommentDelivery: answer, Body: comment.Body})
}
