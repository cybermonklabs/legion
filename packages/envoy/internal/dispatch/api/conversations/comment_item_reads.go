package conversations

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func queueWordsRevisions(ctx context.Context, b *pgx.Batch, comments []model.Comment, at func(int) string, revisions map[string]string) {
	if _, past := asof.CutFrom(ctx); past {
		for index := range comments {
			asof.LeaveOut(ctx, at(index)+"/words_revision")
		}
		return
	}
	ids := make([]string, len(comments))
	for index := range comments {
		ids[index] = comments[index].ID
	}
	b.Queue(wordsRevisionsQuery, ids).Query(func(rows pgx.Rows) error {
		var id, revision string
		_, err := pgx.ForEachRow(rows, []any{&id, &revision}, func() error {
			revisions[id] = revision
			return nil
		})
		if err != nil {
			return fmt.Errorf("read the revisions of the words of %d comments: %w", len(ids), err)
		}
		return nil
	})
}

var wordsRevisionsQuery = `select c.id::text, ` + refs.WordsRevisionSQL(refs.ItemComment, "c.id") + ` from unnest($1::uuid[]) as c(id)`

var undatedAttemptMembers = asof.UndatedCommentItemAttempt()

func leaveOutGroupedAttempts(ctx context.Context, place string, attempts []model.CommentDelivery) {
	deliveryAt := asof.ElementsOf(place + "/deliveries")
	for index, delivery := range displaymodel.DeliveriesOf("", attempts) {
		attemptAt := asof.ElementsOf(deliveryAt(index) + "/attempts")
		for number, attempt := range delivery.Attempts {
			if attempt.State != "" {
				continue
			}
			for _, member := range undatedAttemptMembers {
				asof.LeaveOut(ctx, attemptAt(number)+"/"+member)
			}
		}
	}
}
