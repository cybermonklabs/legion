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

func timedCommentAttempt(ctx context.Context, q queryer, attempt model.CommentDelivery) (model.CommentDelivery, error) {
	attempts := []model.CommentDelivery{attempt}
	err := loadCommentAttemptTimes(ctx, q, appendFailedCommentAttempts(nil, attempts))
	return attempts[0], err
}

// firstTryThatSentSQL leaves out a first try that an intent's claim wrote and no send followed. The
// reason alone does not tell: an older build also ends a mention that it tried, and whose Retry the
// session then took, "not sent:", but each failed try counts in attempt_count.
const firstTryThatSentSQL = `case when last_error like 'not sent:%' and attempt_count = 0 then null else first_tried_at end`

type failedAttemptTimes struct{ firstTriedAt, stoppedAt *time.Time }

// loadCommentAttemptTimes reads when each failed attempt was first tried and when Dispatch gave it
// up from the intents that name it: its own, or a message's or a broadcast copy's of the release
// before this one, or one of each, of which the first committed alone sent.
func loadCommentAttemptTimes(ctx context.Context, q queryer, failed []failedAttempt) error {
	if len(failed) == 0 {
		return nil
	}
	posts := make([]string, len(failed))
	for index, attempt := range failed {
		posts[index] = attempt.postID
	}
	statement, arguments := failedAttemptTimesQuery(ctx, posts)
	rows, err := q.Query(ctx, statement, arguments...)
	if err != nil {
		return fmt.Errorf("read when the failed delivery attempts were tried and stopped: %w", err)
	}
	ended, err := scanFailedAttemptTimes(rows)
	if err != nil {
		return err
	}
	applyFailedAttemptTimes(failed, ended)
	return nil
}

func queueCommentAttemptTimes(ctx context.Context, b *pgx.Batch, comments []model.Comment) func() {
	ids := make([]string, len(comments))
	for index := range comments {
		ids[index] = comments[index].ID
	}
	statement, arguments := failedAttemptTimesQuery(ctx, ids)
	var ended map[failedAttemptKey]failedAttemptTimes
	b.Queue(statement, arguments...).Query(func(rows pgx.Rows) error {
		var err error
		ended, err = scanFailedAttemptTimes(rows)
		return err
	})
	return func() { applyFailedAttemptTimes(failedCommentAttempts(comments), ended) }
}

func failedCommentAttempts(comments []model.Comment) []failedAttempt {
	var failed []failedAttempt
	for index := range comments {
		failed = appendFailedCommentAttempts(failed, comments[index].Deliveries)
	}
	return failed
}

const failedAttemptTimesSQL = `
		select post_id::text, target, attempt, min(` + firstTryThatSentSQL + `), max(settled_at)
		from delivery_intents
		where post_kind = any($1::text[]) and post_id = any($2::uuid[]) and state = any($3::text[])
		  and ($4::timestamptz is null or settled_at <= $4)
		group by post_id, target, attempt
	`

func failedAttemptTimesQuery(ctx context.Context, posts []string) (string, []any) {
	return failedAttemptTimesSQL,
		[]any{model.IntentPostKinds, posts, []string{model.IntentFailed, model.IntentRefused}, mentionCut(ctx)}
}

func scanFailedAttemptTimes(rows pgx.Rows) (map[failedAttemptKey]failedAttemptTimes, error) {
	ended := map[failedAttemptKey]failedAttemptTimes{}
	var key failedAttemptKey
	var read failedAttemptTimes
	if _, err := pgx.ForEachRow(rows, []any{&key.postID, &key.target, &key.attempt, &read.firstTriedAt, &read.stoppedAt}, func() error {
		ended[key] = read
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read when the failed delivery attempts were tried and stopped: %w", err)
	}
	return ended, nil
}

func applyFailedAttemptTimes(failed []failedAttempt, ended map[failedAttemptKey]failedAttemptTimes) {
	for _, attempt := range failed {
		found := ended[attempt.failedAttemptKey]
		*attempt.firstTriedAt, *attempt.stoppedAt = found.firstTriedAt, found.stoppedAt
	}
}
