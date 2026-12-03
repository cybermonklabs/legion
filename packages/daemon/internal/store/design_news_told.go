package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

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
// Standing credits live on the confirmed delivery and its inherited copies. A take-back
// ends both; a turn that ran folds both into the respective agent records.
//
// The confirmation is the machine's, and a turn the agent started by itself confirms a task that
// carries news only where a prompt of that task was acknowledged (supervise.Delivery.Carried):
// after a restart, the question whether the agent's turn is the task's is never asked of a task no
// acknowledged prompt carried (supervise's askFirstNeverTakes), so an Envoy message's turn records
// no news the agent never read, a prompt whose adoption or identity mint failed among them. A
// task sent twice, its acknowledgement lost to a crash before the copy was written, is the fault
// left, and it loses nothing.
//
// The SQL below reads the JSON names record.DeliveryNews writes. Each credit is fenced by
// the issue and gate generations and by the issue's current gate root.

// GateRoots reads, in tx, the gate root each of issues stands under on the Dispatch chain, by
// issue: the daemon's own reading of the chain (record.Chains.StateTree), which this package does
// not import.
type GateRoots func(ctx context.Context, tx pgx.Tx, issues []string) (map[string]string, error)

// ReadGateRootsWith wires the reader the fold of a delivery's final credit asks which gate root
// each item's issue stands under now (settleDesignNews). Until it is called a write that folds a
// final credit fails (carriedUnder): the daemon wires it before any claim runs, and a daemon with
// no workflow, which does not wire it, renders no news for a delivery to carry.
func (s *Store) ReadGateRootsWith(read GateRoots) {
	s.gateRoots.Store(&read)
}

// gateRootsOf is the wired reader, nil where none is.
func (s *Store) gateRootsOf() GateRoots {
	if read := s.gateRoots.Load(); read != nil {
		return *read
	}
	return nil
}

// settleDesignNews folds a ran delivery's own and inherited credits into the agent records.
func settleDesignNews(ctx context.Context, tx pgx.Tx, token claim.Token, d supervise.Delivery, carried []byte, mark int64, roots GateRoots) error {
	if d.ConfirmedAt.IsZero() || !d.Ran || len(carried) == 0 {
		return nil
	}
	under, err := carriedUnder(ctx, tx, carried, roots)
	if err != nil {
		return fmt.Errorf("read gate roots for delivery %s on %s: %w", d.ID, token, err)
	}
	// An inherited credit belongs to a different agent; it must not stamp the source session.
	const copies = `with copies as (
		select $1::jsonb as carried, coalesce((select session from claims where token = $3), '') as session
		union all
		select inherited.carried, '' from design_news_inherited inherited
		where inherited.claim_token = $3 and inherited.confirmed_at = $2::timestamptz)`
	if _, err := tx.Exec(ctx, copies+`
		select design_news_folded(item.issue, item.audience, coalesce(item.agent, ''), copies.session,
			jsonb_agg(jsonb_build_object('step', item.step, 'from', item."from", 'to', item."to")), $2::timestamptz)
		from copies cross join jsonb_to_recordset(coalesce(copies.carried -> 'items', '[]'::jsonb))
			as item (issue text, audience text, agent text, step text, "from" int, "to" int, generation bigint, root text, tree_generation bigint)
		where item.root = $4::jsonb ->> item.issue
			and design_news_counts(item.issue, item.generation, item.root, item.tree_generation)
		group by item.issue, item.audience, item.agent, copies.session`, carried, d.ConfirmedAt, string(token), under); err != nil {
		return fmt.Errorf("fold what delivery %s on %s told: %w", d.ID, token, err)
	}
	if _, err := tx.Exec(ctx, copies+`
		select design_news_opening_told(opened.issue, opened.audience, coalesce(opened.agent, ''), opened.seq, $5::bigint)
		from copies cross join jsonb_to_recordset(coalesce(copies.carried -> 'openings', '[]'::jsonb))
			as opened (issue text, audience text, agent text, seq int, closed boolean, generation bigint, root text, tree_generation bigint)
		where opened.root = $4::jsonb ->> opened.issue and not coalesce(opened.closed, false)
			and design_news_counts(opened.issue, opened.generation, opened.root, opened.tree_generation)`,
		carried, d.ConfirmedAt, string(token), under, mark); err != nil {
		return fmt.Errorf("clear what delivery %s on %s told of the opening: %w", d.ID, token, err)
	}
	if _, err := tx.Exec(ctx, `delete from design_news_inherited where claim_token = $1 and confirmed_at = $2`,
		string(token), d.ConfirmedAt); err != nil {
		return fmt.Errorf("clear inherited copies of delivery %s on %s: %w", d.ID, token, err)
	}
	return nil
}

// carriedUnder reads the gate root of each credited issue on the current Dispatch chain.
func carriedUnder(ctx context.Context, tx pgx.Tx, carried []byte, roots GateRoots) ([]byte, error) {
	if roots == nil {
		return nil, errors.New("no reader of the gate roots is wired (ReadGateRootsWith)")
	}
	var told struct {
		Items []struct {
			Issue string `json:"issue"`
		} `json:"items"`
		Openings []struct {
			Issue string `json:"issue"`
		} `json:"openings"`
	}
	if err := json.Unmarshal(carried, &told); err != nil {
		return nil, err
	}
	issues := make([]string, 0, len(told.Items)+len(told.Openings))
	for _, item := range told.Items {
		issues = append(issues, item.Issue)
	}
	for _, opening := range told.Openings {
		issues = append(issues, opening.Issue)
	}
	under, err := roots(ctx, tx, issues)
	if err != nil {
		return nil, err
	}
	return json.Marshal(under)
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
