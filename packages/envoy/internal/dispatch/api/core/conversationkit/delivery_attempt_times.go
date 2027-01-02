package conversationkit

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type failedAttemptKey struct {
	postID  string
	target  string
	attempt int
}

type FailedAttempt struct {
	failedAttemptKey
	firstTriedAt, stoppedAt **time.Time
}

func AppendFailedCommentAttempts(failed []FailedAttempt, attempts []model.CommentDelivery) []FailedAttempt {
	for index := range attempts {
		if attempt := &attempts[index]; attempt.State == model.DeliveryStateFailed {
			failed = append(failed, FailedAttempt{
				failedAttemptKey: failedAttemptKey{postID: attempt.CommentID, target: attempt.Target, attempt: attempt.Attempt},
				firstTriedAt:     &attempt.FirstTriedAt, stoppedAt: &attempt.StoppedAt,
			})
		}
	}
	return failed
}

func TimedCommentAttempt(ctx context.Context, q core.Queryer, attempt model.CommentDelivery) (model.CommentDelivery, error) {
	attempts := []model.CommentDelivery{attempt}
	err := LoadCommentAttemptTimes(ctx, q, AppendFailedCommentAttempts(nil, attempts))
	return attempts[0], err
}

// firstTryThatSentSQL leaves out a first try that an intent's claim wrote and no send followed. The
// reason alone does not tell: an older build also ends a mention that it tried, and whose Retry the
// session then took, "not sent:", but each failed try counts in send_tries.
const firstTryThatSentSQL = `case when send_last_error like 'not sent:%' and send_tries = 0 then null else send_first_tried_at end`

type failedAttemptTimes struct{ firstTriedAt, stoppedAt *time.Time }

func LoadCommentAttemptTimes(ctx context.Context, q core.Queryer, failed []FailedAttempt) error {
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

func failedCommentAttempts(comments []model.Comment) []FailedAttempt {
	var failed []FailedAttempt
	for index := range comments {
		failed = AppendFailedCommentAttempts(failed, comments[index].Deliveries)
	}
	return failed
}

const failedAttemptTimesSQL = `
		select comment_id::text, target, attempt, ` + firstTryThatSentSQL + `, send_ended_at
		from public.comment_deliveries
		where comment_id = any($1::uuid[]) and send_outcome = any($2::text[])
		  and ($3::timestamptz is null or send_ended_at <= $3)
	`

func failedAttemptTimesQuery(ctx context.Context, posts []string) (string, []any) {
	return failedAttemptTimesSQL, []any{posts, []string{model.IntentFailed, model.IntentRefused}, MentionCut(ctx)}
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

func applyFailedAttemptTimes(failed []FailedAttempt, ended map[failedAttemptKey]failedAttemptTimes) {
	for _, attempt := range failed {
		found := ended[attempt.failedAttemptKey]
		*attempt.firstTriedAt, *attempt.stoppedAt = found.firstTriedAt, found.stoppedAt
	}
}
