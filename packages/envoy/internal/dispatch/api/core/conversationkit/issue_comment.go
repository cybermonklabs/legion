package conversationkit

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchbody/lineending"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/itemblocks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/writequeue"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

type PreparedIssueComment struct {
	comment model.Comment
	reads   commentReads
	index   writequeue.Step
	changes model.ReferenceChanges
}

func (s *Server) QueueIssueComment(
	ctx context.Context, tx pgx.Tx, queue core.WriteQueue, owner core.Owner, author model.Actor, body string,
) (*model.Event, string, error) {
	prepared, err := s.PrepareIssueComment(queue.ReadContext(ctx), tx, owner, author, body)
	if err != nil {
		return nil, "", err
	}
	return s.QueuePreparedIssueComment(ctx, tx, queue, prepared)
}

func (s *Server) PrepareIssueComment(
	ctx context.Context, tx pgx.Tx, owner core.Owner, author model.Actor, body string,
) (*PreparedIssueComment, error) {
	body = lineending.ToLF(body)
	if strings.TrimSpace(body) == "" {
		return nil, fmt.Errorf("the comment that %s leaves on %s%s has no body", author.ID, core.Deref(owner.IssueKey), core.Deref(owner.ArtifactID))
	}
	if err := core.BlockBoundError(itemblocks.Check("body", body)); err != nil {
		return nil, err
	}
	comment := model.Comment{
		ID: CommentRowID(), IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID, Author: author, Body: body,
		Mentions: []model.Mention{}, Deliveries: []model.CommentDelivery{},
	}
	reads, err := ReadNewComment(ctx, tx, comment)
	if err != nil {
		return nil, err
	}
	comment.CreatedAt = reads.createdAt
	changes, index, err := s.PlanPendingItem(ctx, tx, author, refs.ItemComment, comment.ID, body,
		refs.PendingSource{IssueKey: comment.IssueKey, ArtifactID: comment.ArtifactID}, comment.CreatedAt, true, &reads.item)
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
	if err := queue.Queue(prepared.index); err != nil {
		return nil, "", err
	}
	created, err := s.QueueCommentCreated(ctx, tx, queue, core.OwnerOf(comment.IssueKey, comment.ArtifactID), &comment, "",
		CommentThreadTarget{}, "", prepared.changes, CommentResolution{}, stored, prepared.reads)
	return created, comment.Body, err
}
