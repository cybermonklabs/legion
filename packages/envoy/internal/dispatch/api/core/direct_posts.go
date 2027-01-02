package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type OwnDirectPost struct {
	Session, Body, Delivery string          `json:"-" dispatch:"private"`
	Author                  model.Actor     `json:"-" dispatch:"private"`
	BroadcastID             *string         `json:"-" dispatch:"private"`
	BroadcastPosition       *int            `json:"-" dispatch:"private"`
	CreatedAt               time.Time       `json:"-" dispatch:"private"`
	Attempt                 AttemptDelivery `json:"-" dispatch:"private"`
}

func DirectPostOwner(ctx context.Context, q Queryer, id string) (direct bool, session, head string, found bool, err error) {
	whole, ok := access.CanonicalID(id)
	if !ok {
		return false, "", "", false, nil
	}
	err = q.QueryRow(ctx, `
		select issue_key is null and artifact_id is null, coalesce(direct_session_id, ''), coalesce(reply_to, id)::text
		from comments where id = $1`, whole).Scan(&direct, &session, &head)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, "", "", false, nil
	}
	return direct, session, head, err == nil, err
}

const wroteInDirectConversation = `exists (
			select 1 from comments
			where (id = $1 or reply_to = $1) and author->>'kind' = 'session' and author->>'id' = $2`

const spokeInDirectConversationStatement = `select ` + wroteInDirectConversation + `)`

const ownAttemptOfPost = `) or exists (
			select 1 from comment_deliveries
			where comment_id = $3 and attempt = $4 and (target = 'session:' || $2 or session_id = $2))`

const mayAnswerInDirectConversationStatement = `select ` + wroteInDirectConversation + ownAttemptOfPost

var seenToAnswerInDirectConversationStatement = `select ` + wroteInDirectConversation + `
			  and ` + access.PostClause("comments", "$5") + ownAttemptOfPost

func SpokeInDirectConversation(ctx context.Context, q Queryer, owner, head, session string) (bool, error) {
	if owner == session {
		return true, nil
	}
	var wrote bool
	err := q.QueryRow(ctx, spokeInDirectConversationStatement, head, session).Scan(&wrote)
	return wrote, err
}

// SeenToSpeakInDirectConversation is SpokeInDirectConversation by the posts that viewer may read. It
// also holds of the session that the attempt of post with that number is addressed to, or that took it.
// Attempt 0 is no attempt.
func SeenToSpeakInDirectConversation(
	ctx context.Context, q Queryer, owner, head, session, post string, attempt int, viewer model.Viewer,
) (bool, error) {
	if owner == session {
		return true, nil
	}
	statement, args := mayAnswerInDirectConversationStatement, []any{head, session, post, attempt}
	if !access.SeesEveryRow(viewer) {
		statement, args = seenToAnswerInDirectConversationStatement, append(args, access.VisibilityArgument(viewer))
	}
	var speaks bool
	err := q.QueryRow(ctx, statement, args...).Scan(&speaks)
	return speaks, err
}

func (s *Server) InDirectConversation(r *http.Request, owner, head, session string) (in, successor bool, err error) {
	defer AuthTimeOf(r.Context()).Span()()
	if spoke, err := SpokeInDirectConversation(r.Context(), s.Database(), owner, head, session); err != nil || spoke {
		return spoke, false, err
	}
	return s.succeedsInDirectConversation(r, owner, session)
}

// SeenInDirectConversation is InDirectConversation by what SeenToSpeakInDirectConversation answers for
// the request's viewer.
func (s *Server) SeenInDirectConversation(
	r *http.Request, owner, head, session, post string, attempt int,
) (in, successor bool, err error) {
	ctx := r.Context()
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return false, false, ViewerReadRefusal(err)
	}
	defer AuthTimeOf(ctx).Span()()
	if spoke, err := SeenToSpeakInDirectConversation(ctx, s.Database(), owner, head, session, post, attempt, viewer); err != nil || spoke {
		return spoke, false, err
	}
	return s.succeedsInDirectConversation(r, owner, session)
}

func (s *Server) succeedsInDirectConversation(r *http.Request, owner, session string) (in, successor bool, err error) {
	actor, _, ok := AdmittedCallerOf(r)
	if !ok {
		return false, false, ErrNoAdmittedCaller
	}
	if actor.Proven && (actor.Kind != "session" || actor.ID != session) {
		return false, false, nil
	}
	actor.Kind, actor.ID = "session", session
	principal, err := s.CallerPrincipal(r)
	if err != nil {
		return false, false, err
	}
	route := "session:" + owner
	resolution, err := s.LookUpRoleHolderReply(r.Context(), route, &owner, actor, principal)
	if err != nil {
		return false, false, err
	}
	allowed := resolution.Allows(route)
	return allowed, allowed, nil
}

func (s *Server) ReplyOutsideOwner(r *http.Request, owner Owner, actor model.Actor, id string) error {
	if owner.SessionID != nil {
		return ErrReplyOutsideOwner
	}
	DropKeyedAnswer(r.Context())
	if actor.Kind != "session" {
		return ErrReplyOutsideOwner
	}
	reads, err := s.sessionReadsDirectPost(r, id, actor.ID)
	if err != nil {
		slog.Warn("dispatch: read whether a comment's reply_to names a direct post of its session; the refusal leaves out how to answer one",
			"post", id, "error", err)
	}
	if !reads {
		return ErrReplyOutsideOwner
	}
	place := "issue"
	if owner.ArtifactID != nil {
		place = "document"
	}
	return Errorf(apicode.InvalidComment,
		"%[1]s is a direct post to your session, not a comment on this %[2]s: answer it with dispatch message --in-reply-to %[1]s --body ...", id, place)
}

func (s *Server) sessionReadsDirectPost(r *http.Request, id, session string) (bool, error) {
	direct, owner, head, _, err := DirectPostOwner(r.Context(), s.Database(), id)
	if err != nil || !direct {
		return false, err
	}
	if in, _, err := s.SeenInDirectConversation(r, owner, head, session, id, 0); err != nil || !in {
		return false, err
	}
	_, viewer, resolved, err := s.RequestViewerOf(r)
	if err != nil || !resolved {
		return err == nil, err
	}
	return SeesDirectPost(r.Context(), s.Database(), id, viewer)
}

// SeesNamedDirectPost says whether the request's caller reads the direct post that a reply names. One
// that the caller does not read answers as an id that no post holds.
func (s *Server) SeesNamedDirectPost(ctx context.Context, q Queryer, id string) (bool, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return false, ViewerReadRefusal(err)
	}
	return SeesDirectPost(ctx, q, id, viewer)
}

func SeesDirectPost(ctx context.Context, q Queryer, id string, viewer model.Viewer) (bool, error) {
	if access.SeesEveryRow(viewer) {
		return true, nil
	}
	defer AuthTimeOf(ctx).Span()()
	var sees bool
	err := q.QueryRow(ctx, sightkit.SightCommentStatement, id, access.VisibilityArgument(viewer)).Scan(&sees)
	return sees, err
}

// RefuseUnreadDirectPost answers missing where the request's caller may not read the direct post id.
func (s *Server) RefuseUnreadDirectPost(ctx context.Context, q Queryer, id string, missing error) error {
	sees, err := s.SeesNamedDirectPost(ctx, q, id)
	if err == nil && !sees {
		err = missing
	}
	return err
}

var unreadPostsQuery = hiddenDirectPostsQuery(access.PostClause("c", "$2"))

// ReadableReplies leaves out the replies of a direct conversation that the request's viewer may not read. A reader of the first post
// need not read each of them: an agent that the reader may not see can have written one.
func ReadableReplies(ctx context.Context, q Queryer, replies []model.Comment) ([]model.Comment, error) {
	hidden, err := hiddenDirectPosts(ctx, q, unreadPostsQuery, directPostIDs(replies))
	if err != nil || len(hidden) == 0 {
		return replies, err
	}
	return slices.DeleteFunc(replies, func(reply model.Comment) bool { return hidden[reply.ID] }), nil
}

func hiddenDirectPostsQuery(clause string) string {
	return `select c.id::text from comments c where c.id = any($1::uuid[]) and c.issue_key is null and c.artifact_id is null and not ` + clause
}

func directPostIDs(posts []model.Comment) []string {
	var ids []string
	for _, post := range posts {
		if post.DirectSessionID != nil {
			ids = append(ids, post.ID)
		}
	}
	return ids
}

// hiddenDirectPosts is the direct posts of ids that query answers for the request's viewer. It asks nothing for a viewer that no row
// is hidden from.
func hiddenDirectPosts(ctx context.Context, q Queryer, query string, ids []string) (map[string]bool, error) {
	viewer, held := ViewerFrom(ctx)
	if !held || access.SeesEveryRow(viewer) || len(ids) == 0 {
		return nil, nil
	}
	rows, err := q.Query(asof.WithoutCut(ctx), query, ids, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("read which direct posts are hidden from the caller: %w", err)
	}
	return scanHiddenDirectPosts(rows)
}

func scanHiddenDirectPosts(rows pgx.Rows) (map[string]bool, error) {
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which direct posts are hidden from the caller: %w", err)
	}
	hidden := make(map[string]bool, len(found))
	for _, id := range found {
		hidden[id] = true
	}
	return hidden, nil
}

var withheldAttemptsQuery = hiddenDirectPostsQuery(`(` + access.ConversationClause("c", "$2") + `
	and coalesce((select bool_or(` + access.ReceiptClause("true", "sent.target", "sent.session_id", "sent.state", "$2") + `)
		from comment_deliveries sent where sent.comment_id = c.id), true))`)

var hiddenOfAttemptsQuery = withheldAttemptsQuery + `
	union all
	select c.id::text from comment_deliveries d join comments c on c.id = d.reply_id
	where d.comment_id = any($1::uuid[]) and c.issue_key is null and c.artifact_id is null and not ` + access.PostClause("c", "$2") + `
	union all
	select d.comment_id::text || ' ' || d.target || ' ' || d.attempt::text from comment_deliveries d join comments c on c.id = d.comment_id
	where d.comment_id = any($1::uuid[]) and c.issue_key is null and c.artifact_id is null
	  and d.error_author->>'kind' = 'session' and not ` + access.SessionClause(`d.error_author->>'id'`, "$2")

func reasonKey(attempt model.CommentDelivery) string {
	return attempt.CommentID + " " + attempt.Target + " " + strconv.Itoa(attempt.Attempt)
}

func withoutHidden(attempt model.CommentDelivery, hidden map[string]bool) model.CommentDelivery {
	if attempt.ReplyID != nil && hidden[*attempt.ReplyID] {
		attempt.ReplyID = nil
	}
	if attempt.Error != nil && hidden[reasonKey(attempt)] {
		attempt.Error = new(contracts.HiddenDeliveryCause)
	}
	return attempt
}

// ReadersAttempt is an attempt less the reply and the reason of its failure that the request's viewer may not read, and whether they
// may not read at all what became of it (WithholdAttempts). The reason goes by the agent that gave it, also once an answer
// took it out of the stored attempt, since an attempt that was kept before still holds it. An attempt of a post on an issue or a
// document stays whole.
func ReadersAttempt(ctx context.Context, q Queryer, attempt model.CommentDelivery) (shown model.CommentDelivery, withheld bool, err error) {
	hidden, err := hiddenDirectPosts(ctx, q, hiddenOfAttemptsQuery, []string{attempt.CommentID})
	if err != nil {
		return model.CommentDelivery{}, false, err
	}
	return withoutHidden(attempt, hidden), hidden[attempt.CommentID], nil
}

// WithholdAttempts gives a reader who may not read what the session of a direct conversation answers (access.ConversationClause), or
// what became of any of the attempts to deliver a post of it (access.ReceiptClause), the attempts as they were committed. The agent
// that wrote the post reads the post all the same. Any other reader gets each attempt as ReadersAttempt shows it. The posts and the
// replies are one set, as an attempt and its reply are of one conversation. A read at a past time gives some members of an attempt
// only once something became of it, so there an attempt as it was committed has none of them.
func WithholdAttempts(ctx context.Context, q Queryer, posts []model.Comment) error {
	hidden, err := hiddenDirectPosts(ctx, q, hiddenOfAttemptsQuery, directPostIDs(posts))
	cutAttempts(ctx, posts, hidden)
	return err
}

// QueueWithheldAttempts queues in b what WithholdAttempts reads, and answers what cuts the attempts once b is sent and the posts hold
// their attempts.
func QueueWithheldAttempts(ctx context.Context, b *pgx.Batch, posts []model.Comment) func() {
	viewer, held := ViewerFrom(ctx)
	ids := directPostIDs(posts)
	if !held || access.SeesEveryRow(viewer) || len(ids) == 0 {
		return func() {}
	}
	var hidden map[string]bool
	b.Queue(hiddenOfAttemptsQuery, ids, json.RawMessage(access.VisibilityArgument(viewer))).Query(func(rows pgx.Rows) (err error) {
		hidden, err = scanHiddenDirectPosts(rows)
		return err
	})
	return func() { cutAttempts(ctx, posts, hidden) }
}

func cutAttempts(ctx context.Context, posts []model.Comment, hidden map[string]bool) {
	if len(hidden) == 0 {
		return
	}
	_, past := asof.CutFrom(ctx)
	for index := range posts {
		attempts := posts[index].Deliveries
		if !hidden[posts[index].ID] {
			for at := range attempts {
				attempts[at] = withoutHidden(attempts[at], hidden)
			}
			continue
		}
		attempts = AttemptsAsCommitted(attempts)
		if past && len(attempts) != 0 {
			attempts[0].Delivery, attempts[0].RequestedBy, attempts[0].Urgency, attempts[0].ConnectedOnly = "", nil, nil, false
		}
		posts[index].Deliveries = attempts
	}
}

// AttemptsWithheld tells whether the request's viewer gets the attempts to deliver one of the posts ids only as they were committed
// (WithholdAttempts).
func AttemptsWithheld(ctx context.Context, q Queryer, ids ...string) (bool, error) {
	withheld, err := hiddenDirectPosts(ctx, q, withheldAttemptsQuery, ids)
	return len(withheld) != 0, err
}

// SupersededText is what Dispatch itself says of an attempt to deliver a what, a mention or a post, once a later attempt superseded it.
func SupersededText(what string, untried bool) string {
	if untried {
		return "not sent: a later attempt of this " + what + " superseded it"
	}
	return "superseded by a later attempt of this " + what + "; it may already have been delivered"
}

// AttemptsAsCommitted is what the writer of a direct post knew of its attempts when the post was stored. It tells nothing of the
// session that it went to, not even whether there is one.
func AttemptsAsCommitted(deliveries []model.CommentDelivery) []model.CommentDelivery {
	if len(deliveries) == 0 {
		return deliveries
	}
	first := deliveries[0]
	return []model.CommentDelivery{{
		CommentID: first.CommentID, Target: first.Target, Attempt: first.Attempt, Delivery: first.Delivery, State: model.DeliveryStatePending,
		CreatedAt: first.CreatedAt, RequestedBy: first.RequestedBy, Urgency: first.Urgency, ConnectedOnly: first.ConnectedOnly,
	}}
}

func AnswersSideQuestion(route ApiRoute) bool {
	return route.Caller.Refusal == apicode.ReplyForbidden
}
