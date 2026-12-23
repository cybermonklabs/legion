package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// the machine's next write of the same delivery finishes or undoes. Once the taken task's
// turn ends with work done (supervise.Delivery.Ran), the write folds the copy, and each copy bound
// row. Store.MarkDeliveryRan records that end under the delivery's own id, with the same
// `pending_task_deliveries.carried_ran` flag a restart reads back.
// Only a delivery with a copy has anything for that write to fold.
// Only the card naming the stored publication confirms its delivery. A turn without that card
// cannot credit news, even if the daemon restarts with the task still pending.
func settleDesignNews(ctx context.Context, tx pgx.Tx, token claim.Token, d supervise.Delivery, carried []byte, mark int64) error {
	if d.ConfirmedAt.IsZero() || !d.Ran || len(carried) == 0 {
		return nil
	}
	if err := foldDesignNews(ctx, tx, token, d.ID, carried, d.ConfirmedAt, mark); err != nil {
		return err
	}
	return foldInheritedNews(ctx, tx, token, d, mark)
}

func foldInheritedNews(ctx context.Context, tx pgx.Tx, token claim.Token, d supervise.Delivery, mark int64) error {
	if _, err := tx.Exec(ctx, `select design_news_folded(credit.issue, credit.audience, credit.agent, '', jsonb_agg(credit.link),
			$2::timestamptz)
		from design_news_inherited inherited cross join design_news_credits(inherited.carried) credit
		where inherited.claim_token = $1 and inherited.confirmed_at = $2::timestamptz
		group by credit.issue, credit.audience, credit.agent`, string(token), d.ConfirmedAt); err != nil {
		return fmt.Errorf("fold what the records that inherited the delivery %s on %s took of the approved design: %w", d.ID, token, err)
	}
	if _, err := tx.Exec(ctx, `select design_news_opening_told(opened.issue, opened.audience, opened.agent, opened.seq, $3::bigint)
		from design_news_inherited inherited cross join design_news_openings(inherited.carried) opened
		where inherited.claim_token = $1 and inherited.confirmed_at = $2::timestamptz`, string(token), d.ConfirmedAt, mark); err != nil {
		return fmt.Errorf("clear the opening the records that inherited the delivery %s on %s took: %w", d.ID, token, err)
	}
	if _, err := tx.Exec(ctx, `delete from design_news_inherited where claim_token = $1 and confirmed_at = $2::timestamptz`,
		string(token), d.ConfirmedAt); err != nil {
		return fmt.Errorf("delete what the records that inherited the delivery %s on %s took: %w", d.ID, token, err)
	}
	return nil
}

func foldDesignNews(ctx context.Context, tx pgx.Tx, token claim.Token, delivery string, carried []byte, at time.Time, mark int64) error {
	if _, err := tx.Exec(ctx, `select design_news_folded(credit.issue, credit.audience, credit.agent,
			coalesce((select held.session from claims held where held.token = $3), ''), jsonb_agg(credit.link), $2::timestamptz)
		from design_news_credits($1::jsonb) credit
		group by credit.issue, credit.audience, credit.agent`, carried, at, string(token)); err != nil {
		return fmt.Errorf("fold what the delivery %s on %s told of the approved design: %w", delivery, token, err)
	}
	if _, err := tx.Exec(ctx, `select design_news_opening_told(opened.issue, opened.audience, opened.agent, opened.seq, $2::bigint)
		from design_news_openings($1::jsonb) opened`, carried, mark); err != nil {
		return fmt.Errorf("clear the opening the delivery %s on %s carried: %w", delivery, token, err)
	}
	return nil
}

func deliveryMarks(ctx context.Context, tx pgx.Tx, token claim.Token, news, carried []byte) (newsMark, carriedMark int64, err error) {
	if news == nil && carried == nil {
		return 0, 0, nil
	}
	err = tx.QueryRow(ctx, `select rendered.mark, case when $3::jsonb is null then 0
			when stored.carried_news = $3::jsonb then stored.carried_mark
			when $3::jsonb = $2::jsonb then rendered.mark
			when stored.design_news = $3::jsonb then stored.news_mark
			else nextval('design_news_opening_marks') end
		from (select 1) one
		left join pending_task_deliveries stored on stored.claim_token = $1
		cross join lateral (select case when $2::jsonb is null then 0
			when stored.design_news = $2::jsonb then stored.news_mark
			else nextval('design_news_opening_marks') end as mark) rendered`,
		string(token), news, carried).Scan(&newsMark, &carriedMark)
	return newsMark, carriedMark, err
}

func designNews(news []byte) []byte {
	if len(news) == 0 || string(news) == "null" {
		return nil
	}
	return news
}
