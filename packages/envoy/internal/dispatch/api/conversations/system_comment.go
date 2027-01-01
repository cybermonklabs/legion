package conversations

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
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
	return func(ctx context.Context, last func(context.Context, pgx.Tx) error) error {
		defer ledger.Discard()
		if err := ledger.CommitReading(ctx, last); err != nil {
			return err
		}
		s.Publish(ctx, *event)
		if payload := event.Payload.(model.CommentEventPayload); payload.BodyTruncated {
			conversationkit.Of(s.Server).StoreBodyDisplayTrees(ctx, payload.ID, body)
		}
		return nil
	}, nil
}
