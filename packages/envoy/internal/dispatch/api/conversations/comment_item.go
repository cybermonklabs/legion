package conversations

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func (s *Server) standingCommentItem(ctx context.Context, id string, trees bool) (displaymodel.CommentItem, error) {
	reader, _, ok := core.AdmittedCallerIn(ctx)
	if !ok {
		return displaymodel.CommentItem{}, core.ErrNoAdmittedCaller
	}
	var comment model.Comment
	var revision string
	if err := s.Deps.Store.Pool.InSnapshot(ctx, func(tx pgx.Tx) (err error) {
		if revision, err = refs.WordsRevision(ctx, tx, refs.ItemComment, id); err != nil {
			return err
		}
		comment, err = conversationkit.Of(s.Server).FreshComment(ctx, tx, reader, id)
		return err
	}); err != nil {
		return displaymodel.CommentItem{}, err
	}
	return commentItemOf(comment, revision, trees), nil
}

func commentItemOf(comment model.Comment, revision string, trees bool) displaymodel.CommentItem {
	item := displaymodel.NewCommentItem(texttrees.NewShapedComment(comment, trees), revision)
	item.Deliveries = displaymodel.DeliveriesOf(comment.ID, comment.Deliveries)
	return item
}

func queueWordsRevision(ledger *docs.Ledger, id string, revision *string) error {
	if revision == nil {
		return nil
	}
	return ledger.Queue(func(b *store.WriteBatch) error {
		refs.QueueWordsRevision(b, refs.ItemComment, id, revision)
		return nil
	})
}
