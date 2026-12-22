package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// What a task tells of news of the approved design (record.DeliveryNews, carried as
// supervise.Delivery.News and persisted as pending_task_deliveries.design_news) is taken by the
// audience it speaks to only when the turn that carries it starts, and only as the prompt that
// turn answers carried it. The send renders the news again before each prompt, so a later prompt
// can carry more than an earlier one, and the turn that starts can be the earlier one's: a
// restart's turn of a prompt an earlier daemon sent, or the late turn of a prompt whose wait ran
// out while a later send was answered busy. So the machine keeps, beside the news, the copy the
// prompt whose turn its confirmation takes carried (supervise.Delivery.Carried, persisted as
// pending_task_deliveries.carried_news), written when a prompt is acknowledged, after its
// working-copy adoption and identity mint went through.
//
// That copy, on a confirmed delivery, is the delivery's credit, and it is held nowhere else but in
// the copies a fresh agent's record inherited of it, each bound to its confirmation
// (design_news_inherited, record.Postgres.BaselineAgentTold): the record of what each audience took
// (design_news_told, 20261119203047_design_news) is read as a function of the told rows and of
// every credit that stands (the SQL function design_news_told_in), so no write raises or puts back
// a told version for a confirmation. The write that records the confirmation makes the credit by
// writing the delivery; the write that takes it back, a second confirmation that replaces its copy,
// and the retirement of the delivery end it, and every copy bound to it, by writing or deleting the
// delivery, and touch no credit of any other delivery, whatever has been credited since. A write
// that fails leaves the row, and with it the credit, as the last write that landed left it, which
// the machine's next write of the same delivery finishes or undoes. Once the turn's result says the
// turn ran (supervise.Delivery.Ran), the write that records it folds the copy, and each copy bound
// to it, into the told rows (settleDesignNews), so the credit is final and outlives the delivery's
// row. The machine records that result (pending_task_deliveries.carried_ran) at every clean result
// of a task, news or none, by the mark's own write, fenced on the delivery's id
// (Store.MarkDeliveryRan), since a machine built from the store reads it as the result that backs
// the delivery's confirmation; the column keeps the name of the news it was first written for, and
// only a delivery with a copy has anything for that write to fold.
//
// The confirmation is the machine's, and a turn the agent started by itself confirms a task that
// carries news only where a prompt of that task was acknowledged (supervise.Delivery.Carried):
// after a restart, the question whether the agent's turn is the task's is never asked of a task no
// acknowledged prompt carried (supervise's askFirstNeverTakes), so an Envoy message's turn records
// no news the agent never read, a prompt whose adoption or identity mint failed among them. A
// task sent twice, its acknowledgement lost to a crash before the copy was written, is the fault
// left, and it loses nothing.
//
// The payload is read in SQL, by its JSON names, as the kept decisions are read beside it
// (kept_decisions.go): this package imports no record, whose own tests read the claim store, so
// the shape is the one record.DeliveryNews writes and its doc names these readers. The copy is read
// as credits by two SQL functions alone, design_news_credits for its items and design_news_openings
// for the openings it says opened, which the read of a standing credit (design_news_told_in) and
// the fold here both call. Each counts an item or an opening only while the record still holds the
// run it was rendered in (design_news_current: record.DeliveryNewsItem.Generation and
// TreeGeneration), so a copy of a run that a clear of a generation ended tells the next run
// nothing. Each item and opening names the agent whose record it raises (record.DeliveryNewsItem.Agent,
// record.DeliveryOpening.Agent), so a credit, standing or final, raises that agent's record and no
// other (store migration 20261201070351_design_news_agents). A final credit is folded through the
// SQL function design_news_folded, the one write record.Postgres.RaiseTold makes too, and its
// openings through design_news_opening_told, the delivery's settlement of the owed opening.

// settleDesignNews folds a delivery's final credit into the told rows: on a write of a confirmed
// delivery whose turn's result said the turn ran (supervise.Delivery.Ran) — the mark's own write
// (Store.MarkDeliveryRan), with the row's confirmation and copy, or a write of the whole delivery
// (putDelivery) — what its copy carried (carried, the write's own, whose rendering holds mark,
// deliveryMarks) is folded (foldDesignNews), and so is each copy of that credit a fresh agent's
// record inherited, bound to the same confirmation, at the same mark (foldInheritedNews). Every
// other write folds nothing, since a standing credit is the delivery's own row and is read from it
// (design_news_told_in), and an inherited copy is read beside it while the confirmation it is
// bound to stands. So does a write of a delivery whose turn ran but that holds no copy, which the
// machine makes for a task that carried no news, or whose news no acknowledged prompt carried: no
// credit stands on it, and no inherited copy is bound to its confirmation, since a record inherits
// only a standing credit, which needs a copy (design_news_standing), and every confirmation is
// written at a time of its own. Folding the same copy again changes nothing, so a final delivery
// written again — the repair of a write that failed, a mark made twice, or any later write of it
// before its retirement — needs no reading of the row it replaces.
func settleDesignNews(ctx context.Context, tx pgx.Tx, token claim.Token, d supervise.Delivery, carried []byte, mark int64) error {
	if d.ConfirmedAt.IsZero() || !d.Ran || len(carried) == 0 {
		return nil
	}
	// A placement clears the old projection under a write lock on these same issue rows.
	// Lock before evaluating eligibility so an old fold cannot repopulate it after the clear.
	if _, err := tx.Exec(ctx, `select key from issues where key in (
		select item ->> 'issue' from jsonb_array_elements(coalesce($1::jsonb -> 'items', '[]'::jsonb)) item
		union
		select opened ->> 'issue' from jsonb_array_elements(coalesce($1::jsonb -> 'openings', '[]'::jsonb)) opened
	) order by key for share`, carried); err != nil {
		return fmt.Errorf("lock the issues named by delivery %s's design news: %w", d.ID, err)
	}
	if err := foldDesignNews(ctx, tx, token, d.ID, carried, d.ConfirmedAt, mark); err != nil {
		return err
	}
	return foldInheritedNews(ctx, tx, token, d, mark)
}

// foldInheritedNews folds each copy a fresh agent's record inherited of the credit of d, a delivery
// on token whose turn ran, into that record, as foldDesignNews folds the credit itself, each
// opening at mark, the delivery's mark of the copy its prompt carried, and deletes the copies: the
// credit is final on both records. A copy's record names no session by it, since the turn was
// another agent's.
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

// foldDesignNews folds what carried told into the told rows: the credits of each audience and agent
// it spoke to (design_news_credits), each counted from its item's From on that agent's record
// (design_news_folded, which writes the record where there is none and names the session token's
// claim records on a record written before its agent's session was known), and each opening it
// said opened (design_news_openings) as owed no longer where that agent's record still owes that
// same opening (its Seq, design_news_opening_told), at mark, the mark of the rendering carried
// copies, which the standing credit held. An opening it said closed clears nothing, an item or an
// opening of a run the record no longer holds (design_news_current) folds nothing, and a copy that
// carried no news folds nothing.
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

// deliveryMarks is the mark of a delivery's news and of the copy its prompt carried, for a write
// of the delivery on token: a write of the same news keeps its mark, so each rendering is marked
// once, when it is first written. News or a copy that is none holds 0.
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

// designNews is a delivery's news as the column holds it and as the delivery carries it: a task
// that carries none holds no bytes at all, which the column holds as null, so a restored delivery
// equals the one that was written. The copy a prompt carried (carried_news) is held the same way.
func designNews(news []byte) []byte {
	if len(news) == 0 || string(news) == "null" {
		return nil
	}
	return news
}
