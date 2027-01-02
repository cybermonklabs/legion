package conversations

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/attempts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func attemptKey(attempt model.CommentDelivery) attempts.Key {
	return attempts.Key{PostID: attempt.CommentID, Target: attempt.Target, Number: attempt.Attempt}
}

func CommittedIntentNamesSession(ctx context.Context, q core.Queryer, attempt model.CommentDelivery, session string) (bool, error) {
	if attempt.SessionID != nil || attempt.State != model.DeliveryStatePending || attempt.Target != "session:"+session {
		return false, nil
	}
	var queued bool
	err := q.QueryRow(ctx, `
		select exists (
			select 1 from comment_deliveries
			where comment_id = $1 and target = $2 and attempt = $3 and send_key is not null
		)
	`, attempt.CommentID, attempt.Target, attempt.Attempt).Scan(&queued)
	return queued, err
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
		select send_key, send_event_id, coalesce(send_event_seq, 0) from comment_deliveries
		where comment_id = $1 and target = $2 and attempt = 1
			and (starts_with(send_key, $3) or starts_with(send_key, $4))
	`, comment.ID, target, legionkit.TaskFixFindingIntentPrefix, core.CheckDefectNoticeKeyPrefix).Scan(&key, &origin.eventID, &origin.eventSeq)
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
		select send_event_id, coalesce(send_event_seq, 0) from comment_deliveries
		where comment_id = $1 and target = $2 and attempt = 1 and send_event_id is not null
	`, comment.ID, target).Scan(&origin.eventID, &origin.eventSeq)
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
