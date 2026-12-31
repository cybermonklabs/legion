package conversations

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func (s *Server) projectThreadMark(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, comment model.Comment, actor model.Actor) error {
	marked := comment
	if marked.Anchor == nil {
		if comment.ReplyTo == nil {
			return nil
		}
		root, err := s.LoadComment(ctx, tx, *comment.ReplyTo)
		if err != nil {
			return err
		}
		if root.Anchor == nil {
			return nil
		}
		marked = root
	} else {
		s.RegisterCommentAnchor(ledger, comment, actor)
	}
	replies, err := s.LoadReplyChain(ctx, tx, core.EveryReader, "reply_to", marked.ID)
	if err != nil {
		return err
	}
	replies = withWrittenReply(replies, comment)
	projectionKind := ""
	kind, kindErr := s.CommentProjectionKind(ctx, marked)
	if kindErr != nil && !errors.Is(kindErr, docs.ErrAnchorMissing) {
		return kindErr
	}
	if kindErr == nil {
		projectionKind = kind
	}
	return s.Deps.Docs.ProjectMark(ctx, marked.Anchor.ArtifactID, marked.Anchor.MarkID,
		core.CommentMarkRecord(marked, replies, projectionKind), actor)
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
	var thread core.CommentEventThread
	if comment.ReplyTo != nil {
		thread.ThreadRootID = *comment.ReplyTo
	}
	payload, err := s.CommentEventPayload(ctx, tx, ledger, comment, artifactName, thread, changes)
	if err != nil {
		return model.CommentEventPayload{}, nil, err
	}
	if comment.DeletedAt != nil {
		payload.ReplyBlock = core.DeleteEventReplyBlock(payload.ReplyBlock)
	}
	return payload, events.ThreadLoginsOf(core.CommentThread(*comment)), nil
}
