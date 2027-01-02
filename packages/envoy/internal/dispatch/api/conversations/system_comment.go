package conversations

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *Server) queueSystemComment(ctx context.Context, tx pgx.Tx, actor model.Actor, comment model.SystemComment) (model.CommitComment, error) {
	if actor.Kind != "system" || actor.ID == "" {
		return nil, fmt.Errorf("a system comment's author must be a system actor, not %q %q", actor.Kind, actor.ID)
	}
	owner := core.OwnerOf(comment.IssueKey, comment.ArtifactID)
	if _, err := s.LockOwnerForWrite(ctx, tx, owner, core.TakenWhenClosed); err != nil {
		var deleted *core.ArtifactDeletedRefusal
		if errors.As(err, &deleted) {
			return nil, model.ErrCommentDocumentDeleted
		}
		return nil, err
	}
	_, ledger := s.Deps.Docs.Join(ctx, tx)
	event, body, err := conversationkit.Of(s.Server).QueueIssueComment(ctx, tx, ledger, owner, actor, comment.Body)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, last func(context.Context, pgx.Tx) error) (time.Time, error) {
		defer ledger.Discard()
		if err := ledger.CommitReading(ctx, func(ctx context.Context, tx pgx.Tx, _ []model.Event) error { return last(ctx, tx) }); err != nil {
			return time.Time{}, err
		}
		s.PublishAt(ctx, ledger.CommittedAt(), *event)
		if payload := event.Payload.(model.CommentEventPayload); payload.BodyTruncated {
			conversationkit.Of(s.Server).StoreBodyDisplayTrees(ctx, payload.ID, body)
		}
		return ledger.CommittedAt(), nil
	}, nil
}
