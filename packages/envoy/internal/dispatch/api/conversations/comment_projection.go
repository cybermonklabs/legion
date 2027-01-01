package conversations

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func (s *Server) markedComment(ctx context.Context, tx pgx.Tx, comment model.Comment) (model.Comment, error) {
	if comment.Anchor != nil || comment.ReplyTo == nil {
		return comment, nil
	}
	return conversationkit.Of(s.Server).LoadComment(ctx, tx, *comment.ReplyTo)
}

func (s *Server) claimMarked(ctx context.Context, tx pgx.Tx, comment model.Comment) error {
	marked, err := s.markedComment(ctx, tx, comment)
	if err != nil {
		return err
	}
	return core.ClaimCommented(tx, marked)
}

func (s *Server) projectThreadMark(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, comment model.Comment, actor model.Actor) error {
	marked, err := s.markedComment(ctx, tx, comment)
	if err != nil {
		return err
	}
	if marked.Anchor == nil {
		return nil
	}
	if marked.ID == comment.ID {
		conversationkit.Of(s.Server).RegisterCommentAnchor(ledger, comment, actor)
	}
	replies, err := conversationkit.Of(s.Server).LoadReplyChain(ctx, tx, core.EveryReader, "reply_to", marked.ID)
	if err != nil {
		return err
	}
	replies = withWrittenReply(replies, comment)
	projectionKind := ""
	kind, kindErr := conversationkit.Of(s.Server).CommentProjectionKind(ctx, marked)
	if kindErr != nil && !errors.Is(kindErr, docs.ErrAnchorMissing) {
		return kindErr
	}
	if kindErr == nil {
		projectionKind = kind
	}
	return s.Deps.Docs.ProjectMark(ctx, marked.Anchor.ArtifactID, marked.Anchor.MarkID,
		conversationkit.CommentMarkRecord(marked, replies, projectionKind), actor)
}

func withWrittenReply(replies []model.Comment, written model.Comment) []model.Comment {
	for index := range replies {
		if replies[index].ID == written.ID {
			replies[index] = written
			break
		}
	}
	return replies
}

func (s *Server) commentCorrectionPayload(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, comment *model.Comment, artifactName string, changes model.ReferenceChanges) (model.CommentEventPayload, *events.Logins, error) {
	var thread conversationkit.CommentEventThread
	if comment.ReplyTo != nil {
		thread.ThreadRootID = *comment.ReplyTo
	}
	payload, err := conversationkit.Of(s.Server).CommentEventPayload(ctx, tx, ledger, comment, artifactName, thread, changes)
	if err != nil {
		return model.CommentEventPayload{}, nil, err
	}
	if comment.DeletedAt != nil {
		payload.ReplyBlock = conversationkit.DeleteEventReplyBlock(payload.ReplyBlock)
	}
	return payload, events.ThreadLoginsOf(core.CommentThread(*comment)), nil
}
