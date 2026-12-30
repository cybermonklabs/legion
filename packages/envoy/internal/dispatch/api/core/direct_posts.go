package core

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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
			settled, err := LoadCommentDelivery(ctx, s.Deps.Store.Pool, comment.ID, opened.Target, opened.Attempt)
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

func SpokeInDirectConversation(ctx context.Context, q Queryer, owner, head, session string) (bool, error) {
	if owner == session {
		return true, nil
	}
	var wrote bool
	err := q.QueryRow(ctx, `
		select exists (
			select 1 from comments
			where (id = $1 or reply_to = $1) and author->>'kind' = 'session' and author->>'id' = $2
		)`, head, session).Scan(&wrote)
	return wrote, err
}

func (s *Server) InDirectConversation(r *http.Request, owner, head, session string) (in, successor bool, err error) {
	if spoke, err := SpokeInDirectConversation(r.Context(), s.Database(), owner, head, session); err != nil || spoke {
		return spoke, false, err
	}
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
	if owner.SessionID == nil {
		DropKeyedAnswer(r.Context())
	}
	return replyOutsideOwnerRefusal(owner, actor, id, func() (bool, error) {
		return s.sessionReadsDirectPost(r, id, actor.ID)
	})
}

// judgedReplyOutsideOwner is replyOutsideOwner for a check. A check asks no listener, so a session that
// only the listener names as the conversation's successor is not told how to answer the post.
func judgedReplyOutsideOwner(ctx context.Context, q Queryer, caller RuleCaller, owner Owner, actor model.Actor, id string) error {
	return replyOutsideOwnerRefusal(owner, actor, id, func() (bool, error) {
		direct, session, head, _, err := DirectPostOwner(ctx, q, id)
		if err != nil || !direct {
			return false, err
		}
		if spoke, err := SpokeInDirectConversation(ctx, q, session, head, actor.ID); err != nil || !spoke {
			return false, err
		}
		return SeesDirectPost(ctx, q, id, caller.Viewer)
	})
}

func replyOutsideOwnerRefusal(owner Owner, actor model.Actor, id string, readsDirectPost func() (bool, error)) error {
	if owner.SessionID != nil || actor.Kind != "session" {
		return errReplyOutsideOwner
	}
	reads, err := readsDirectPost()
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
	if in, _, err := s.InDirectConversation(r, owner, head, session); err != nil || !in {
		return false, err
	}
	_, viewer, resolved, err := s.RequestViewerOf(r)
	if err != nil || !resolved {
		return err == nil, err
	}
	return SeesDirectPost(r.Context(), s.Database(), id, viewer)
}

// loadNamedPost loads the post of the owner that a reply names. A direct post that the request's caller
// does not read answers as an id that no post holds.
func (s *Server) loadNamedPost(ctx context.Context, q Queryer, owner Owner, id string) (model.Comment, error) {
	post, err := s.loadOwnedComment(ctx, q, owner, id)
	if err != nil || owner.SessionID == nil {
		return post, err
	}
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return model.Comment{}, ViewerReadRefusal(err)
	}
	sees, err := SeesDirectPost(ctx, q, id, viewer)
	if err != nil {
		return model.Comment{}, err
	}
	if !sees {
		return model.Comment{}, errReplyOutsideOwner
	}
	return post, nil
}

func SeesDirectPost(ctx context.Context, q Queryer, id string, viewer model.Viewer) (bool, error) {
	if access.SeesEveryRow(viewer) {
		return true, nil
	}
	var sees bool
	err := q.QueryRow(ctx, sightCommentStatement, id, access.VisibilityArgument(viewer)).Scan(&sees)
	return sees, err
}
