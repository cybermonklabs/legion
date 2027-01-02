package conversations

import (
	"context"

	"errors"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func CommittedIntentNamesSession(ctx context.Context, q core.Queryer, attempt model.CommentDelivery, session string) (bool, error) {
	if attempt.SessionID != nil || attempt.State != model.DeliveryStatePending || attempt.Target != "session:"+session {
		return false, nil
	}
	var named bool
	err := q.QueryRow(ctx, `
		select exists (
			select 1 from delivery_intents
			where post_kind = any($1) and post_id = $2 and target = $3 and attempt = $4 and addressee = $5
		)
	`, model.IntentPostKinds, attempt.CommentID, attempt.Target, attempt.Attempt, session).Scan(&named)
	return named, err
}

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

type retryOrigin struct {
	eventID  *int64
	eventSeq int64
}

func loadFindingOrigin(ctx context.Context, q core.Queryer, comment model.Comment, target string) (string, retryOrigin, error) {
	var key string
	var origin retryOrigin
	if comment.Author.Kind != "system" || comment.Author.ID != "dispatch-task-workflow" {
		return key, origin, nil
	}
	err := q.QueryRow(ctx, `
		select dedupe_id, event_id, coalesce(event_seq, 0) from delivery_intents
		where post_kind = any($1) and post_id = $2 and target = $3 and attempt = 1
			and (starts_with(dedupe_id, $4) or starts_with(dedupe_id, $5))
		order by created_at, id
		limit 1
	`, model.IntentPostKinds, comment.ID, target, legionkit.TaskFixFindingIntentPrefix, core.CheckDefectNoticeKeyPrefix).Scan(&key, &origin.eventID, &origin.eventSeq)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", retryOrigin{}, nil
	}
	return key, origin, err
}

func (s *Server) loadRetryOrigin(ctx context.Context, q core.Queryer, comment model.Comment, target string) (retryOrigin, error) {
	finding, origin, err := loadFindingOrigin(ctx, q, comment, target)
	if err != nil || finding != "" {
		return origin, err
	}
	created, err := s.loadCommentCreatedEvent(ctx, q, comment)
	if err == nil {
		return retryOrigin{eventID: &created.ID, eventSeq: int64(created.Seq)}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return retryOrigin{}, err
	}
	err = q.QueryRow(ctx, `
		select event_id, coalesce(event_seq, 0) from delivery_intents
		where post_kind = any($1) and post_id = $2 and target = $3 and attempt = 1 and event_id is not null
		order by created_at, id
		limit 1
	`, model.IntentPostKinds, comment.ID, target).Scan(&origin.eventID, &origin.eventSeq)
	if errors.Is(err, pgx.ErrNoRows) {
		origin.eventID, origin.eventSeq, err = loadMessageFirstEvent(ctx, q, comment.ID)
	}
	return origin, err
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
