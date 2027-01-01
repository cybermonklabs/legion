package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/threads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type DirectPost struct {
	Actor          model.Actor `json:"-" dispatch:"private"`
	Session        string      `json:"-" dispatch:"private"`
	SendRequestKey *string     `json:"-" dispatch:"private"`
	Urgency        *string     `json:"-" dispatch:"private"`
	ConnectedOnly  bool        `json:"-" dispatch:"private"`
	LiveView       bool        `json:"-" dispatch:"private"`
	ReturnPending  bool        `json:"-" dispatch:"private"`
}

func (direct *DirectPost) mentions(input CommentInput) (string, threads.Parties, error) {
	target := "session:" + direct.Session
	if err := checkMentionRoute(target); err != nil {
		return "", threads.Parties{}, err
	}
	if len(input.Mentions) > 0 {
		return "", threads.Parties{}, Errorf(apicode.MentionInput,
			"a direct post goes to its session alone (%s) and takes no mentions, and this one names %s: leave mentions out, or post on an issue to reach another party",
			target, input.Mentions[0].Target)
	}
	delivery := "steer"
	if input.Delivery != nil {
		delivery = *input.Delivery
		if !ValidDelivery(delivery) {
			return "", threads.Parties{}, Errorf(apicode.MentionInput, "delivery must be one of btw, aside, steer")
		}
	}
	return delivery, threads.Parties{Targets: []string{target}, Named: true}, nil
}

func (direct *DirectPost) author() model.Actor {
	if direct == nil {
		return model.Actor{}
	}
	return direct.Actor
}

func (direct *DirectPost) attempt() AttemptDelivery {
	if direct == nil {
		return AttemptDelivery{}
	}
	return AttemptDelivery{urgency: direct.Urgency, connectedOnly: direct.ConnectedOnly, RequestedBy: &direct.Actor}
}

func (direct *DirectPost) noted(ctx context.Context, comment model.Comment) {
	accesslog.NoteDirectMessage(ctx, comment.ID, direct.LiveView)
	for _, attempt := range comment.Deliveries {
		if attempt.Attempt == 1 && model.DeliveryTaken(attempt.State) && attempt.EnvelopeID != nil {
			accesslog.NoteDirectSend(ctx, comment.ID, *attempt.EnvelopeID)
			return
		}
	}
	accesslog.NoteDirectSend(ctx, comment.ID, "")
}

func (s *Server) awaitOneAttemptSettled(ctx context.Context, comment *model.Comment, intents []string) {
	if len(comment.Deliveries) != 1 {
		return
	}
	opened := comment.Deliveries[0]
	s.AwaitRelayOutcome(ctx, DeliveryWrite{PostKind: model.IntentPostComment, PostID: comment.ID, IntentIDs: intents}, intents,
		func(ctx context.Context) (bool, error) {
			settled, err := LoadReadersAttempt(ctx, s.Deps.Store.Pool, comment.ID, opened.Target, opened.Attempt)
			if err != nil {
				return false, err
			}
			comment.Deliveries = []model.CommentDelivery{settled}
			return settled.State != model.DeliveryStatePending, nil
		})
}

type OwnDirectPost struct {
	Session, Body, Delivery string          `json:"-" dispatch:"private"`
	Author                  model.Actor     `json:"-" dispatch:"private"`
	BroadcastID             *string         `json:"-" dispatch:"private"`
	BroadcastPosition       *int            `json:"-" dispatch:"private"`
	CreatedAt               time.Time       `json:"-" dispatch:"private"`
	Attempt                 AttemptDelivery `json:"-" dispatch:"private"`
}

func (s *Server) QueueDirectPost(
	ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, post OwnDirectPost, attempt *model.CommentDelivery, intents *[]string,
) (model.Comment, *model.Event, error) {
	mentions := []model.Mention{MentionForTarget("session:"+post.Session, post.Delivery)}
	comment := model.Comment{
		ID: CommentRowID(), DirectSessionID: &post.Session, BroadcastID: post.BroadcastID, BroadcastPosition: post.BroadcastPosition,
		Author: post.Author, Body: post.Body, Mentions: mentions, Deliveries: []model.CommentDelivery{},
	}
	reads, err := ReadNewComment(ctx, tx, comment)
	if err != nil {
		return model.Comment{}, nil, err
	}
	if !post.CreatedAt.IsZero() {
		reads.CreatedAt = post.CreatedAt
	}
	reads.Project, reads.Parties = graphstore.CommentScope("", "", post.Session, post.Author)
	stored, err := QueueCommentRow(ctx, tx, ledger, &comment, graphstore.VisibilityProject, "", reads)
	if err != nil {
		return model.Comment{}, nil, err
	}
	if err := QueueExec(ledger, `
		insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
		values ($1, $2, $3, $4)
	`, comment.ID, mentions[0].Target, mentions[0].Delivery, mentions[0].SessionID); err != nil {
		return model.Comment{}, nil, err
	}
	if err := QueueMentionAttempt(ledger, comment.ID, mentions[0], post.Attempt, attempt); err != nil {
		return model.Comment{}, nil, err
	}
	references, err := s.QueueCommentReferences(ctx, tx, ledger, comment, reads)
	if err != nil {
		return model.Comment{}, nil, err
	}
	event, err := s.QueueCommentCreated(ctx, tx, ledger, SessionOwner(post.Session), &comment, "", CommentThreadTarget{}, "",
		references, CommentResolution{Mentions: mentions}, stored, reads)
	if err != nil {
		return model.Comment{}, nil, err
	}
	if err := QueueMentionIntents(ledger, comment, mentions, post.Attempt, intents); err != nil {
		return model.Comment{}, nil, err
	}
	return comment, event, nil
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

func (s *Server) replyOutsideOwner(r *http.Request, owner Owner, actor model.Actor, id string) error {
	if owner.SessionID != nil {
		return errReplyOutsideOwner
	}
	DropKeyedAnswer(r.Context())
	if actor.Kind != "session" {
		return errReplyOutsideOwner
	}
	reads, err := s.sessionReadsDirectPost(r, id, actor.ID)
	if err != nil {
		slog.Warn("dispatch: read whether a comment's reply_to names a direct post of its session; the refusal leaves out how to answer one",
			"post", id, "error", err)
	}
	if !reads {
		return errReplyOutsideOwner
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

// seesNamedDirectPost says whether the request's caller reads the direct post that a reply names. One
// that the caller does not read answers as an id that no post holds.
func (s *Server) seesNamedDirectPost(ctx context.Context, q Queryer, id string) (bool, error) {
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
	err := q.QueryRow(ctx, sightCommentStatement, id, access.VisibilityArgument(viewer)).Scan(&sees)
	return sees, err
}

// RefuseUnreadDirectPost answers missing where the request's caller may not read the direct post id.
func (s *Server) RefuseUnreadDirectPost(ctx context.Context, q Queryer, id string, missing error) error {
	sees, err := s.seesNamedDirectPost(ctx, q, id)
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

var withheldAttemptsQuery = hiddenDirectPostsQuery(access.ConversationClause("c", "$2"))

var hiddenOfAttemptsQuery = withheldAttemptsQuery + `
	union all
	select c.id::text from comment_deliveries d join comments c on c.id = d.reply_id
	where d.comment_id = any($1::uuid[]) and c.issue_key is null and c.artifact_id is null and not ` + access.PostClause("c", "$2")

// LoadReadersAttempt is LoadCommentDelivery for the request's viewer, and gives an attempt whose reply they may not read as an
// unanswered one. A write of Dispatch's own has no viewer and gets the attempt whole.
func LoadReadersAttempt(ctx context.Context, q Queryer, commentID, target string, attempt int) (model.CommentDelivery, error) {
	read, err := LoadCommentDelivery(ctx, q, commentID, target, attempt)
	if err != nil {
		return model.CommentDelivery{}, err
	}
	return withoutUnreadReply(ctx, q, read)
}

func withoutUnreadReply(ctx context.Context, q Queryer, attempt model.CommentDelivery) (model.CommentDelivery, error) {
	if attempt.ReplyID == nil {
		return attempt, nil
	}
	hidden, err := hiddenDirectPosts(ctx, q, unreadPostsQuery, []string{*attempt.ReplyID})
	if err != nil {
		return model.CommentDelivery{}, err
	}
	if hidden[*attempt.ReplyID] {
		attempt.ReplyID = nil
	}
	return attempt, nil
}

// withholdAttempts gives a reader who may not read what the session of a direct conversation answers (access.ConversationClause) the
// attempts to deliver a post of it as they were committed. The agent that wrote the post reads the post all the same. Any other
// reader gets an attempt whose reply they may not read as an unanswered one. The posts and the replies are one set, as an attempt and
// its reply are of one conversation.
func withholdAttempts(ctx context.Context, q Queryer, posts []model.Comment) error {
	hidden, err := hiddenDirectPosts(ctx, q, hiddenOfAttemptsQuery, directPostIDs(posts))
	cutAttempts(posts, hidden)
	return err
}

// queueWithheldAttempts queues in b what withholdAttempts reads, and answers what cuts the attempts once b is sent and the posts hold
// their attempts.
func queueWithheldAttempts(ctx context.Context, b *pgx.Batch, posts []model.Comment) func() {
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
	return func() { cutAttempts(posts, hidden) }
}

func cutAttempts(posts []model.Comment, hidden map[string]bool) {
	if len(hidden) == 0 {
		return
	}
	for index := range posts {
		attempts := posts[index].Deliveries
		if hidden[posts[index].ID] {
			posts[index].Deliveries = AttemptsAsCommitted(attempts)
			continue
		}
		for attempt := range attempts {
			if reply := attempts[attempt].ReplyID; reply != nil && hidden[*reply] {
				attempts[attempt].ReplyID = nil
			}
		}
	}
}

// AttemptsWithheld tells whether the request's viewer gets the attempts to deliver the post id only as they were committed
// (access.ConversationClause).
func AttemptsWithheld(ctx context.Context, q Queryer, id string) (bool, error) {
	withheld, err := hiddenDirectPosts(ctx, q, withheldAttemptsQuery, []string{id})
	return len(withheld) != 0, err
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

// ProjectKeptAttempt is the kept answer of one more attempt to deliver a post, on a comment route or on a message route. A caller who
// may not read what became of it (AttemptsWithheld) gets the attempt as it was committed, with no recipient, as their first answer
// would be now. An agent goes on reading the post that it wrote once the session that it wrote to is hidden, so its repeat reaches
// the answer that was kept before. A reply that the caller may not read is left out of it.
func ProjectKeptAttempt(ctx context.Context, q Queryer, stored []byte) ([]byte, error) {
	var kept struct {
		model.CommentDelivery
		MessageID string `json:"message_id"`
	}
	if err := json.Unmarshal(stored, &kept); err != nil {
		return nil, fmt.Errorf("decode a kept attempt: %w", err)
	}
	withheld, err := AttemptsWithheld(ctx, q, cmp.Or(kept.CommentID, kept.MessageID))
	if err != nil {
		return nil, err
	}
	if !withheld {
		read, err := withoutUnreadReply(ctx, q, kept.CommentDelivery)
		if err != nil || read.ReplyID == kept.ReplyID {
			return stored, err
		}
		var members map[string]json.RawMessage
		if err := json.Unmarshal(stored, &members); err != nil {
			return nil, fmt.Errorf("decode a kept attempt: %w", err)
		}
		members["reply_id"] = json.RawMessage("null")
		return contracts.EncodeInStoredOrder(stored, members)
	}
	attempt := AttemptsAsCommitted([]model.CommentDelivery{kept.CommentDelivery})[0]
	var committed any = attempt
	if kept.MessageID != "" {
		attempt.CommentID = kept.MessageID
		committed = messageDeliveryOf(attempt)
	}
	body, err := json.Marshal(committed)
	if err != nil {
		return nil, err
	}
	return json.Marshal(RecipientJSON{Body: body, Recipients: &model.WriteRecipients{Items: []model.WriteRecipient{}, EventIDs: []int64{}}})
}

func AnswersSideQuestion(route ApiRoute) bool {
	return route.Caller.Refusal == apicode.ReplyForbidden
}
