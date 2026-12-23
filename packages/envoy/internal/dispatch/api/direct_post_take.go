package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// commentTakeInput is the body of PUT /comments/{id}/deliveries/{attempt}/state: the state
// accepted, the session in actor, and the plugin's timing fields, left unparsed so a bad sample
// refuses no take, as the message accept takes them (acceptDeliveryInput).
type commentTakeInput struct {
	State                   string          `json:"state"`
	Actor                   *model.Actor    `json:"actor"`
	EnvoyStoredAt           json.RawMessage `json:"envoy_stored_at,omitempty"`
	PluginReceiptToAcceptMS json.RawMessage `json:"plugin_receipt_to_accept_ms,omitempty"`
}

// acceptedCommentDelivery is the take's answer: the attempt it accepted and the post's body as
// Dispatch stored it.
type acceptedCommentDelivery struct {
	model.CommentDelivery
	Body string `json:"body"`
}

// acceptDirectComment is the take's check that the post is the one kind a session takes as its
// turn: a post of a direct conversation written to that session ($3) itself - on no issue and no
// document, neither a broadcast's copy nor in a broadcast copy's thread, its one mention and its
// thread head's one mention session:<id> - so a post to a role is never taken, though the session
// owns it now. $1 is the post.
const acceptDirectComment = `coalesce((
	select c.issue_key is null and c.artifact_id is null and c.broadcast_id is null and head.broadcast_id is null
	       and (select array_agg(m.target) from comment_mentions m where m.comment_id = c.id) = array['session:' || $3::text]
	       and (select array_agg(m.target) from comment_mentions m where m.comment_id = head.id) = array['session:' || $3::text]
	from comments c join comments head on head.id = coalesce(c.reply_to, c.id)
	where c.id = $1
), false)`

// acceptCommentByAuthor is the take's check that the person who asked for the attempt is the
// person who wrote post $1, compared as model.CanonicalLogin compares people.
const acceptCommentByAuthor = `coalesce(
	lower(requested_by ->> 'id') = (select lower(author ->> 'id') from comments where id = $1),
	false)`

// takeCommentDelivery is PUT /comments/{id}/deliveries/{attempt}/state at both versions: the
// session an attempt of a direct post went to records that it took the post as its user's own
// turn, and is answered the post's stored body. It keeps each check the take of a message made,
// in its order and with its code, holding the take to a post written to the session
// (acceptDirectComment); a post no session owns is 409 COMMENT_HAS_NO_OWNER. The attempt it
// already accepted for the same session answers the attempt
// and writes nothing. An attempt the post does not have is 404 COMMENT_NOT_FOUND at /api/v1 and
// DELIVERY_NOT_FOUND at /api/v2. It writes accepted_at as the transaction's now(), the time its
// comment.accepted event takes, so a read at a cut dates both alike.
func (s *server) takeCommentDelivery(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) ||
		!requireBearerCaller(w, r, apicode.AcceptForbidden, "a take requires an agent bearer token") {
		return
	}
	s.takeCommentDeliveryOf(w, r, v2Body[commentTakeInput](r))
}

// takeCommentDeliveryOf is the take input asks of the attempt the path names, by a caller already
// held to a bearer credential: the work of the take at both versions and of the message accept
// routes.
func (s *server) takeCommentDeliveryOf(w http.ResponseWriter, r *http.Request, input commentTakeInput) {
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	storedAt, elapsedMs := (&acceptDeliveryInput{EnvoyStoredAt: input.EnvoyStoredAt, PluginReceiptToAcceptMS: input.PluginReceiptToAcceptMS}).logTiming()
	id := r.PathValue("id")
	missing := func() {
		if strings.HasPrefix(r.URL.Path, "/api/v1/") {
			writeError(w, r, apicode.CommentNotFound, fmt.Sprintf("comment %s has no delivery attempt %s", id, r.PathValue("attempt")))
			return
		}
		writeError(w, r, apicode.DeliveryNotFound, fmt.Sprintf("comment %s has no delivery attempt %s", id, r.PathValue("attempt")))
	}
	number, err := strconv.Atoi(r.PathValue("attempt"))
	if err != nil || number < 1 || !fitsIntegerColumn(number) {
		missing()
		return
	}
	ctx := r.Context()
	comment, err := s.loadComment(ctx, s.deps.Store.Pool, id)
	if err != nil {
		if unaddressed(err) {
			writeError(w, r, apicode.CommentNotFound, "comment not found")
			return
		}
		s.writeHandlerError(w, r, err)
		return
	}
	if comment.IssueKey == nil && comment.ArtifactID == nil && comment.DirectSessionID == nil {
		writeError(w, r, apicode.CommentHasNoOwner,
			"this post to a role has reached no session yet, so no session takes it as its turn")
		return
	}
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	if _, err := s.lockOwnerOfComment(ctx, tx, comment.ID); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var direct, byPerson, byAgent, latest, byAuthor, fresh bool
	var taken *int
	var requester *string
	attempt, err := scanCommentDelivery(tx.QueryRow(ctx, `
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
		where comment_id = $1 and attempt = $2
		order by target = 'session:' || $3::text desc, target
		limit 1
		for update
	`, comment.ID, number, actor.ID),
		&direct, &byPerson, &byAgent, &latest, &taken, &requester, &byAuthor, &fresh)
	if errors.Is(err, pgx.ErrNoRows) {
		missing()
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	session := deref(attempt.SessionID)
	intentNamesActor, err := committedIntentNamesSession(ctx, tx, attempt, actor.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// A repeat of the take is answered the attempt and writes nothing, but at the message accept of
	// /api/v1, which refuses it 409 ACCEPT_ALREADY_ACCEPTED, as it did.
	_, messageRoute := messageRouteOf(r)
	repeatRefused := messageRoute && requestAPIVersion(r) == apiV1
	if !repeatRefused && attempt.AcceptedAt != nil && deref(attempt.AcceptedAs) == acceptedAsUserTurn && attemptIsFor(session, actor.ID) {
		if err := tx.Commit(ctx); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		answerPost(w, r, http.StatusOK, acceptedCommentDelivery{CommentDelivery: attempt, Body: comment.Body})
		return
	}
	ownsAttempt := attemptIsFor(session, actor.ID) || intentNamesActor
	switch {
	case !ownsAttempt:
		writeError(w, r, apicode.AcceptForbidden, "session may accept only its own delivery")
		return
	case !direct:
		writeError(w, r, apicode.AcceptNotDirect,
			"only a direct post written to this session, on no issue and from no broadcast, is taken as its turn")
		return
	case !byPerson:
		writeError(w, r, apicode.AcceptNotWrittenByPerson, "only a post a person wrote is taken as the session's turn")
		return
	case byAgent:
		writeError(w, r, apicode.AcceptWrittenByAgent,
			"this post was written by an agent acting for the person, so it is shown as a card rather than taken as the session's turn")
		return
	case attempt.Delivery != "aside" && attempt.Delivery != "steer":
		writeError(w, r, apicode.AcceptNotAsideOrSteer,
			fmt.Sprintf("attempt %d is a %s, and only a Send or an Aside is taken as the session's turn", number, attempt.Delivery))
		return
	case taken != nil:
		writeError(w, r, apicode.AcceptAlreadyAccepted, fmt.Sprintf("attempt %d of this post was already accepted", *taken))
		return
	case !latest:
		writeError(w, r, apicode.AcceptSuperseded, fmt.Sprintf("attempt %d is not this post's latest attempt", number))
		return
	case requester == nil || *requester != "user":
		writeError(w, r, apicode.AcceptNotRequestedByPerson, fmt.Sprintf("no person requested attempt %d", number))
		return
	case !byAuthor:
		writeError(w, r, apicode.AcceptNotRequestedByAuthor,
			fmt.Sprintf("attempt %d was requested by someone other than the person who wrote the post", number))
		return
	case attempt.State != model.DeliveryStatePending && !model.DeliveryTaken(attempt.State):
		writeError(w, r, apicode.AcceptFailed,
			fmt.Sprintf("attempt %d failed, and only a pending, sent or queued attempt is taken as the session's turn", number))
		return
	case !fresh:
		writeError(w, r, apicode.AcceptStale, fmt.Sprintf("attempt %d was requested more than a minute ago", number))
		return
	}
	// The release before takes a moved post on its message, under the message's lock and not this
	// comment's, and the mirror carries that take here, so it can commit after the check above read
	// the attempts: the key of comment_acceptances refuses this take then.
	acceptance, err := tx.Exec(ctx, `insert into comment_acceptances (comment_id) values ($1) on conflict (comment_id) do nothing`, comment.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if acceptance.RowsAffected() == 0 {
		writeError(w, r, apicode.AcceptAlreadyAccepted, "this post was already accepted")
		return
	}
	accepted, err := scanCommentDelivery(tx.QueryRow(ctx, `
		update comment_deliveries set accepted_at = now(), accepted_as = $4, session_id = $5
		where comment_id = $1 and target = $2 and attempt = $3
		returning `+inboxsql.CommentDeliveryColumns,
		comment.ID, attempt.Target, number, acceptedAsUserTurn, actor.ID,
	))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	appended, err := s.appendEvent(ctx, tx, commentOwner(comment).event("comment.accepted", actor, model.CommentAcceptedEventPayload{
		CommentID: comment.ID, Attempt: number, SessionID: actor.ID, AcceptedAs: acceptedAsUserTurn,
		Target: attempt.Target, DirectSessionID: deref(comment.DirectSessionID),
	}))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	accesslog.NoteDeliveryAccept(ctx, comment.ID, storedAt, elapsedMs)
	if s.deliveryAcceptLatency != nil && accepted.AcceptedAt != nil {
		if elapsed := accepted.AcceptedAt.Sub(accepted.CreatedAt); elapsed >= 0 {
			s.deliveryAcceptLatency.Observe(elapsed.Seconds())
		}
	}
	s.publish(ctx, appended)
	answerPost(w, r, http.StatusOK, acceptedCommentDelivery{CommentDelivery: accepted, Body: comment.Body})
}
