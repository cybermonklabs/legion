package api

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type failedAttemptKey struct {
	postID  string
	target  string
	attempt int
}

type failedAttempt struct {
	failedAttemptKey
	firstTriedAt, stoppedAt **time.Time
}

func appendFailedCommentAttempts(failed []failedAttempt, attempts []model.CommentDelivery) []failedAttempt {
	for index := range attempts {
		if attempt := &attempts[index]; attempt.State == model.DeliveryStateFailed {
			failed = append(failed, failedAttempt{
				failedAttemptKey: failedAttemptKey{postID: attempt.CommentID, target: attempt.Target, attempt: attempt.Attempt},
				firstTriedAt:     &attempt.FirstTriedAt, stoppedAt: &attempt.StoppedAt,
			})
		}
	}
	return failed
}

func appendFailedMessageAttempts(failed []failedAttempt, attempts []model.MessageDelivery) []failedAttempt {
	for index := range attempts {
		if attempt := &attempts[index]; attempt.State == model.DeliveryStateFailed {
			failed = append(failed, failedAttempt{
				failedAttemptKey: failedAttemptKey{postID: attempt.MessageID, attempt: attempt.Attempt},
				firstTriedAt:     &attempt.FirstTriedAt, stoppedAt: &attempt.StoppedAt,
			})
		}
	}
	return failed
}

func timedCommentAttempt(ctx context.Context, q queryer, attempt model.CommentDelivery) (model.CommentDelivery, error) {
	attempts := []model.CommentDelivery{attempt}
	err := loadCommentAttemptTimes(ctx, q, appendFailedCommentAttempts(nil, attempts))
	return attempts[0], err
}

func timedMessageAttempt(ctx context.Context, q queryer, attempt model.MessageDelivery) (model.MessageDelivery, error) {
	attempts := []model.MessageDelivery{attempt}
	err := loadMessageAttemptTimes(ctx, q, appendFailedMessageAttempts(nil, attempts))
	return attempts[0], err
}

func loadCommentAttemptTimes(ctx context.Context, q queryer, failed []failedAttempt) error {
	return loadFailedAttemptTimes(ctx, q, failed, `target`, model.IntentPostComment)
}

func loadMessageAttemptTimes(ctx context.Context, q queryer, failed []failedAttempt) error {
	return loadFailedAttemptTimes(ctx, q, failed, `''`, model.IntentPostMessage, model.IntentPostBroadcast)
}

func loadFailedAttemptTimes(ctx context.Context, q queryer, failed []failedAttempt, targetSQL string, postKinds ...string) error {
	if len(failed) == 0 {
		return nil
	}
	posts := make([]string, len(failed))
	for index, attempt := range failed {
		posts[index] = attempt.postID
	}
	rows, err := q.Query(ctx, `
		select post_id::text, `+targetSQL+`, attempt, first_tried_at, settled_at
		from delivery_intents
		where post_kind = any($1::text[]) and post_id = any($2::uuid[]) and state = any($3::text[])
		  and ($4::timestamptz is null or settled_at <= $4)
	`, postKinds, posts, []string{model.IntentFailed, model.IntentRefused}, mentionCut(ctx))
	if err != nil {
		return fmt.Errorf("read when the failed delivery attempts were tried and stopped: %w", err)
	}
	type times struct{ firstTriedAt, stoppedAt *time.Time }
	ended := make(map[failedAttemptKey]times, len(failed))
	var key failedAttemptKey
	var read times
	if _, err := pgx.ForEachRow(rows, []any{&key.postID, &key.target, &key.attempt, &read.firstTriedAt, &read.stoppedAt}, func() error {
		ended[key] = read
		return nil
	}); err != nil {
		return fmt.Errorf("read when the failed delivery attempts were tried and stopped: %w", err)
	}
	for _, attempt := range failed {
		found := ended[attempt.failedAttemptKey]
		*attempt.firstTriedAt, *attempt.stoppedAt = found.firstTriedAt, found.stoppedAt
	}
	return nil
}
