package record

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// HeldReview is one review of a pull request of Issue that arrived while the issue was held for its
// plan's unrecorded needs (HoldPlanSinks), kept in sinks_held_reviews for the version that ends the
// hold (workflow's keepHeldReview, giveHeldReviews). Key is the workflow core's event key of the
// review as it arrived and Entry the entry the daemon's record of its submission names (0 for a
// review the daemon did not submit): the exact review and entry, so a review kept already is kept
// once. Review is the review's fact as JSON, and KeptAt the engine's clock when it was kept.
type HeldReview struct {
	Issue      string
	Generation uint64
	Key        string
	Entry      int64
	Review     []byte
	KeptAt     time.Time
}

// KeepHeldReview writes r and answers whether it was written: a review kept already for the same
// issue's generation, key and entry writes nothing and answers false.
func KeepHeldReview(ctx context.Context, tx pgx.Tx, r HeldReview) (bool, error) {
	tag, err := tx.Exec(ctx, `insert into sinks_held_reviews (issue, generation, review_key, entry, review, kept_at)
		values ($1, $2, $3, $4, $5, $6) on conflict (issue, generation, review_key, entry) do nothing`,
		r.Issue, int64(r.Generation), r.Key, r.Entry, r.Review, r.KeptAt)
	if err != nil {
		return false, fmt.Errorf("keep the review %s of %s held for its plan's unrecorded needs: %w", r.Key, r.Issue, err)
	}
	return tag.RowsAffected() == 1, nil
}

// TakeHeldReviews deletes and answers each review kept for issue at generation (KeepHeldReview),
// in the order they were kept, so each is taken once.
func TakeHeldReviews(ctx context.Context, tx pgx.Tx, issue string, generation uint64) ([]HeldReview, error) {
	rows, err := tx.Query(ctx, `with taken as (
			delete from sinks_held_reviews where issue = $1 and generation = $2
			returning id, issue, generation, review_key, entry, review, kept_at)
		select issue, generation, review_key, entry, review, kept_at from taken order by id`, issue, int64(generation))
	if err != nil {
		return nil, fmt.Errorf("take the reviews of %s held for its plan's unrecorded needs: %w", issue, err)
	}
	taken, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (HeldReview, error) {
		var r HeldReview
		var generation int64
		if err := row.Scan(&r.Issue, &generation, &r.Key, &r.Entry, &r.Review, &r.KeptAt); err != nil {
			return HeldReview{}, err
		}
		r.Generation = uint64(generation)
		return r, nil
	})
	if err != nil {
		return nil, fmt.Errorf("take the reviews of %s held for its plan's unrecorded needs: %w", issue, err)
	}
	return taken, nil
}
