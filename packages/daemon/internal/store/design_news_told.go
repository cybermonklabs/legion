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
// An agent can take news again when its claim leaves a state that is gone, when its stop is lifted, and when
// the untaken message an earlier release left for it is gone. The write that brings that about queues the look in its own transaction.
func (s *Store) QueueNewsLooks(queue func(ctx context.Context, tx pgx.Tx, tree string) error) {
	s.newsLooks.Store(&queue)
}

// newsLookOf is how the write of c queues the look at the news of its tree when it brings c back, or nil where the
// write cannot bring it back. Under a stop the look does no harm: a start of news lifts no stop (newsOnlyRefusal).
func (s *Store) newsLookOf(c supervise.Claim) func(ctx context.Context, tx pgx.Tx, tree string) error {
	queue := s.newsLooks.Load()
	if queue == nil || c.Tree == "" || supervise.IsGone(c.State) {
		return nil
	}
	return *queue
}

// TellDesignNews keeps what a message of the daemon tells of the approved design. It names no session, because the message goes to
// the one that runs when it is sent. An opening of the gate that came after news was written stays owed.
func TellDesignNews(ctx context.Context, tx pgx.Tx, message string, news []byte, at time.Time) error {
	var mark int64
	if err := tx.QueryRow(ctx, `select nextval('design_news_opening_marks')`).Scan(&mark); err != nil {
		return fmt.Errorf("mark what %s told of the approved design: %w", message, err)
	}
	return foldDesignNews(ctx, tx, message, news, at, mark)
}

func foldDesignNews(ctx context.Context, tx pgx.Tx, message string, carried []byte, at time.Time, mark int64) error {
	if _, err := tx.Exec(ctx, `select design_news_folded(credit.issue, credit.audience, credit.agent, '', jsonb_agg(credit.link), $2::timestamptz)
		from design_news_credits($1::jsonb) credit
		group by credit.issue, credit.audience, credit.agent`, carried, at); err != nil {
		return fmt.Errorf("fold what %s told of the approved design: %w", message, err)
	}
	if _, err := tx.Exec(ctx, `select design_news_opening_told(opened.issue, opened.audience, opened.agent, opened.seq, $2::bigint)
		from design_news_openings($1::jsonb) opened`, carried, mark); err != nil {
		return fmt.Errorf("clear the opening %s carried: %w", message, err)
	}
	return nil
}
