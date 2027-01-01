package conversations

import (
	"context"
	"errors"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type retriedIntent struct {
	intentID string
	write    core.DeliveryWrite
}

func (s *Server) commitRetryIntent(
	ctx context.Context, tx pgx.Tx, intent conversationkit.DeliveryIntentInsert, eventID *int64, eventSeq int64, claimedAt time.Time,
) (retriedIntent, error) {
	unread, err := conversationkit.CopyControllerBound(ctx, tx, &intent)
	if err != nil {
		return retriedIntent{}, err
	}
	id, inserted, err := conversationkit.InsertDeliveryIntentTx(ctx, tx, intent, eventID, eventSeq, claimedAt)
	if err != nil {
		return retriedIntent{}, err
	}
	if unread && inserted {
		conversationkit.LogUnreadControllerBound(id, intent)
	}
	committed := retriedIntent{intentID: id, write: core.DeliveryWrite{PostKind: intent.PostKind, PostID: intent.PostID}}
	if inserted {
		committed.write.IntentIDs = []string{id}
	}
	return committed, s.Hooks.RunBeforeDeliveryCommit(ctx, tx, committed.write)
}

func (s *Server) loadMentionRetryEvent(ctx context.Context, q core.Queryer, comment model.Comment, target string) (*int64, int64, error) {
	created, err := s.loadCommentCreatedEvent(ctx, q, comment)
	if err == nil {
		return &created.ID, int64(created.Seq), nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, err
	}
	var id *int64
	var seq int64
	if err := q.QueryRow(ctx, `
		select event_id, coalesce(event_seq, 0) from delivery_intents
		where post_kind = $1 and post_id = $2 and target = $3 and attempt = 1
	`, model.IntentPostComment, comment.ID, target).Scan(&id, &seq); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, err
	}
	return id, seq, nil
}

func loadMessageFirstEvent(ctx context.Context, q core.Queryer, messageID string) (*int64, int64, error) {
	var id, seq int64
	err := q.QueryRow(ctx, `
		select id, seq
		from events
		where type in ('message.created', 'message.answered')
		  and payload ->> 'id' = $1
		order by id
		limit 1
	`, messageID).Scan(&id, &seq)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	return &id, seq, nil
}
