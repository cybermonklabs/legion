package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// QueueNewsLooks sets how a write of a claim queues the look at the news of the claim's tree (record.QueueDesignNews).
// An agent can take news again when its claim leaves a state that is gone, when its stop is lifted, and when it holds no
// untaken typed task any more. The write that brings that about queues the look in its own transaction.
func (s *Store) QueueNewsLooks(queue func(ctx context.Context, tx pgx.Tx, tree string) error) {
	s.newsLooks.Store(&queue)
}

// newsLookOf is how the write of c queues the look at the news of its tree when it brings c back, or nil where the
// write cannot bring it back. A stop takes a failed claim out of its state too, and a start of news would lift that
// stop, so there the look waits for the lift (LiftClaimStop).
func (s *Store) newsLookOf(c supervise.Claim) func(ctx context.Context, tx pgx.Tx, tree string) error {
	queue := s.newsLooks.Load()
	if queue == nil || c.Tree == "" || supervise.IsGone(c.State) || c.StopHolds() {
		return nil
	}
	return *queue
}

// lookOnceTaken queues the look at the news of a claim's tree in the write of d that marks its typed task as taken. A
// look leaves an agent to a typed task that it has not taken, and that task may have been written before the news. Under
// a stop (supervise.Claim.StopHolds) the look waits for the lift.
func (s *Store) lookOnceTaken(ctx context.Context, tx pgx.Tx, token claim.Token, d supervise.Delivery) error {
	queue := s.newsLooks.Load()
	if queue == nil || d.ConfirmedAt.IsZero() {
		return nil
	}
	var tree string
	err := tx.QueryRow(ctx, `select held.tree from claims held join pending_task_deliveries task on task.claim_token = held.token
		where held.token = $1 and task.confirmed_at is null
			and (held.stopped_start_row = 0 or held.last_start_row > greatest(held.stopped_start_row, 0))`, string(token)).Scan(&tree)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read whether %s takes its task %s with this write: %w", token, d.ID, err)
	}
	if err := (*queue)(ctx, tx, tree); err != nil {
		return fmt.Errorf("queue the look at the news of tree %s, since %s took its task %s: %w", tree, token, d.ID, err)
	}
	return nil
}

func settleDesignNews(ctx context.Context, tx pgx.Tx, token claim.Token, d supervise.Delivery, carried []byte, mark int64) error {
	if d.ConfirmedAt.IsZero() || !d.Ran || len(carried) == 0 {
		return nil
	}
	if err := foldDesignNews(ctx, tx, token, d.ID, carried, d.ConfirmedAt, mark); err != nil {
		return err
	}
	return foldInheritedNews(ctx, tx, token, d, mark)
}

// TellDesignNews keeps what a message of the daemon tells of the approved design, as the final turn of a
// delivery keeps what its prompt told. It names no session, because the message goes to the one that runs
// when it is sent. An opening of the gate that came after news was written stays owed.
func TellDesignNews(ctx context.Context, tx pgx.Tx, message string, news []byte, at time.Time) error {
	var mark int64
	if err := tx.QueryRow(ctx, `select nextval('design_news_opening_marks')`).Scan(&mark); err != nil {
		return fmt.Errorf("mark what %s told of the approved design: %w", message, err)
	}
	return foldDesignNews(ctx, tx, "", message, news, at, mark)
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
