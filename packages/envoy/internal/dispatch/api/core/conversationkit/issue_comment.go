package conversationkit

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/threads"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type PreparedIssueComment struct {
	comment model.Comment
	reads   core.CommentReads
	index   writequeue.Step
	changes model.ReferenceChanges
	people  []string
	attempt core.AttemptDelivery
}

// DeliverTo adds a mention that delivers the prepared comment to target in mode.
// The attempt applies to every delivery of the comment, and is made when the comment is, unless it
// says otherwise. A system author can use this delivery.
func (prepared *PreparedIssueComment) DeliverTo(target, mode string, attempt core.AttemptDelivery) {
	prepared.comment.Mentions = append(prepared.comment.Mentions, MentionForTarget(target, mode))
	if attempt.CreatedAt == nil {
		createdAt := prepared.comment.CreatedAt
		attempt.CreatedAt = &createdAt
	}
	prepared.attempt = attempt
}

func (prepared *PreparedIssueComment) mention() threads.Write {
	comment := prepared.comment
	return threads.Write{
		ThreadID: comment.ID, Kind: "comment", ItemKind: "comment", IssueKey: comment.IssueKey, ArtifactID: comment.ArtifactID,
		ID: comment.ID, At: comment.CreatedAt, Author: comment.Author,
	}
}

func (s *Server) QueueIssueComment(
	ctx context.Context, tx pgx.Tx, queue core.WriteQueue, owner core.Owner, author model.Actor, body string,
) (*model.Event, string, error) {
	return s.QueueIssueCommentAs(ctx, tx, queue, CommentRowID(), owner, author, body)
}

func (s *Server) QueueIssueCommentAs(
	ctx context.Context, tx pgx.Tx, queue core.WriteQueue, id string, owner core.Owner, author model.Actor, body string,
) (*model.Event, string, error) {
	prepared, err := s.prepareIssueCommentAs(queue.ReadContext(ctx), tx, id, owner, author, body)
	if err != nil {
		return nil, "", err
	}
	return s.QueuePreparedIssueComment(ctx, tx, queue, prepared)
}

func (s *Server) PrepareIssueComment(
	ctx context.Context, tx pgx.Tx, owner core.Owner, author model.Actor, body string,
) (*PreparedIssueComment, error) {
	return s.prepareIssueCommentAs(ctx, tx, CommentRowID(), owner, author, body)
}

// PrepareStateReason prepares the comment that the reason author gives for an issue's new state is
// stored as. The people whom its text names are recorded as those of a posted comment are.
func (s *Server) PrepareStateReason(
	ctx context.Context, tx pgx.Tx, key string, author model.Actor, body string,
) (*PreparedIssueComment, error) {
	prepared, err := s.PrepareIssueComment(ctx, tx, core.IssueOwner(key), author, body)
	if err != nil {
		return nil, err
	}
	prepared.comment.Note = author.Kind == "session"
	prepared.people, err = core.VisiblePersonMentions(ctx, tx, prepared.mention(), threads.PeopleIn(prepared.comment.Body, s.Deps.Origins), nil)
	if err != nil {
		return nil, err
	}
	return prepared, nil
}

func (s *Server) prepareIssueCommentAs(
	ctx context.Context, tx pgx.Tx, id string, owner core.Owner, author model.Actor, body string,
) (*PreparedIssueComment, error) {
	body = lineending.ToLF(body)
	if strings.TrimSpace(body) == "" {
		return nil, fmt.Errorf("the comment that %s leaves on %s%s has no body", author.ID, core.Deref(owner.IssueKey), core.Deref(owner.ArtifactID))
	}
	if err := core.BlockBoundError(itemblocks.Check("body", body)); err != nil {
		return nil, err
	}
	comment := model.Comment{
		ID: id, IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID, Author: author, Body: body,
		Mentions: []model.Mention{}, Deliveries: []model.CommentDelivery{},
	}
	reads, err := ReadNewComment(ctx, tx, comment)
	if err != nil {
		return nil, err
	}
	comment.CreatedAt = reads.CreatedAt
	changes, index, err := s.PlanPendingItem(ctx, tx, author, refs.ItemComment, comment.ID, body,
		refs.PendingSource{IssueKey: comment.IssueKey, ArtifactID: comment.ArtifactID}, comment.CreatedAt, true, &reads.Item)
	if err != nil {
		return nil, err
	}
	return &PreparedIssueComment{comment: comment, reads: reads, index: index, changes: changes}, nil
}

func (s *Server) QueuePreparedIssueComment(
	ctx context.Context, tx pgx.Tx, queue core.WriteQueue, prepared *PreparedIssueComment,
) (*model.Event, string, error) {
	comment := prepared.comment
	stored, err := QueueCommentRow(ctx, tx, queue, &comment, graphstore.VisibilityProject, "", prepared.reads)
	if err != nil {
		return nil, "", err
	}
	if err := queue.Queue(func(b *store.WriteBatch) error {
		threads.Record(b, prepared.mention(), prepared.people, nil, mentionedPeople(&prepared.people))
		return nil
	}); err != nil {
		return nil, "", err
	}
	if err := queue.Queue(prepared.index); err != nil {
		return nil, "", err
	}
	for _, mention := range comment.Mentions {
		if err := core.QueueExec(queue, `
			insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
			values ($1, $2, $3, $4)`, comment.ID, mention.Target, mention.Delivery, mention.SessionID); err != nil {
			return nil, "", err
		}
		var attempt model.CommentDelivery
		if err := QueueMentionAttempt(queue, comment.ID, mention, prepared.attempt, &attempt); err != nil {
			return nil, "", err
		}
	}
	created, err := s.QueueCommentCreated(ctx, tx, queue, core.OwnerOf(comment.IssueKey, comment.ArtifactID), &comment, "",
		CommentThreadTarget{}, "", prepared.changes, CommentResolution{Mentions: comment.Mentions}, stored, prepared.reads)
	if err != nil {
		return nil, "", err
	}
	if len(comment.Mentions) > 0 {
		var intents []string
		if err := QueueMentionIntents(queue, comment, comment.Mentions, prepared.attempt, &intents); err != nil {
			return nil, "", err
		}
	}
	return created, comment.Body, nil
}
