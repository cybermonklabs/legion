package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

func assertAsksNameTheirNodes(t *testing.T, run *seedRun) {
	t.Helper()
	ctx := context.Background()
	pool := run.database.Pool
	type askRead struct {
		id, state, closed, nodeKind, nodeAddress string
		nodeHeld, answered, delivered            bool
		followers                                []string
	}
	rows, err := pool.Query(ctx, `
		select k.id::text, k.state, coalesce(v.resolution->>'kind', ''), coalesce(k.node_kind, ''), coalesce(k.node_address, ''),
		       exists (select 1 from graph_nodes n where n.kind = k.node_kind and n.id = k.node_address),
		       v.answer is not null,
		       exists (select 1 from events e where e.type in ('ask.answered', 'ask.resolved') and e.payload->>'id' = k.id::text),
		       array(select f.session_id from ask_follows f join graph_nodes n on n.kind = $1 and n.id = f.session_id
		             where f.ask_id = k.id order by f.session_id)
		from asks k join ask_answers v on v.ask_id = k.id`, graphstore.KindSession)
	if err != nil {
		t.Fatalf("read the asks: %v", err)
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (askRead, error) {
		var ask askRead
		err := row.Scan(&ask.id, &ask.state, &ask.closed, &ask.nodeKind, &ask.nodeAddress, &ask.nodeHeld,
			&ask.answered, &ask.delivered, &ask.followers)
		return ask, err
	})
	if err != nil {
		t.Fatalf("read the asks: %v", err)
	}
	stored := map[string]askRead{}
	for _, ask := range read {
		stored[ask.id] = ask
	}
	seen := map[string]int{}
	var wrong []string
	for index, planned := range run.plan.asks {
		ask, held := stored[planned.ID]
		if !held {
			wrong = append(wrong, fmt.Sprintf("ask %s is not in ask_answers", planned.ID))
			continue
		}
		seen[strings.TrimSpace(ask.state+" "+ask.closed)]++
		if ask.nodeKind != graphstore.KindAsk || ask.nodeAddress != ask.id || !ask.nodeHeld {
			wrong = append(wrong, fmt.Sprintf("ask %s names node %q/%q (held %t), not its own", ask.id,
				ask.nodeKind, ask.nodeAddress, ask.nodeHeld))
			continue
		}
		state, held, err := graphstoretest.CurrentValue(ctx, pool, graphstore.KindAsk, ask.id, graphstore.TupleAnswerState)
		if err != nil {
			t.Fatalf("read the answer state of ask %s: %v", ask.id, err)
		}
		if !held {
			state = asks.StateOpen
		}
		if state != ask.state {
			wrong = append(wrong, fmt.Sprintf("ask %s is %s on its row and %s on its node", ask.id, ask.state, state))
		}
		if !ask.delivered && (ask.state != planned.State || (ask.closed == model.AskResolutionWithdrawn) != planned.Withdrawn) {
			wrong = append(wrong, fmt.Sprintf("ask %s is %s %s, and the plan has it %s (withdrawn %t)",
				ask.id, ask.state, ask.closed, planned.State, planned.Withdrawn))
		}
		if ask.answered != (ask.state == asks.StateAnswered) || (ask.closed != "") != (ask.state == asks.StateResolved) {
			wrong = append(wrong, fmt.Sprintf("ask %s is %s, and the graph gives it an answer (%t) and the resolution %q", ask.id, ask.state, ask.answered, ask.closed))
		}
		var followers []string
		if index < run.sizes.AskFollowers {
			followers = []string{planned.Follower}
		}
		if !slices.Equal(ask.followers, followers) {
			wrong = append(wrong, fmt.Sprintf("ask %s is followed by the sessions %v that have a node, want %v", ask.id, ask.followers, followers))
		}
	}
	if len(wrong) > 0 {
		t.Errorf("%d of %d seeded asks differ from their plan or their node, the first few: %v",
			len(wrong), len(read), wrong[:min(5, len(wrong))])
	}
	for _, shape := range []string{
		asks.StateOpen, asks.StateAnswered, asks.StateResolved + " resolved",
		asks.StateResolved + " " + model.AskResolutionWithdrawn,
		asks.StateResolved + " " + model.AskResolutionDeclined,
	} {
		if seen[shape] == 0 {
			t.Errorf("the seed wrote no ask %s, so this check proves nothing of it; it wrote %v", shape, seen)
		}
	}
}

func assertNoClosedIssueHoldsAnOpenAsk(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	closedWithOpen, openWithWithdrawn, err := issueAsksOwed(ctx, database)
	if err != nil {
		t.Fatalf("ask issueAsksOwed over the seeded database: %v", err)
	}
	if closedWithOpen != 0 || openWithWithdrawn != 0 {
		t.Errorf("issueAsksOwed counts %d closed issues holding an open ask and %d open issues holding a withdrawn ask over the seeded database, so a server's ask repair (usecases.RunIssueAskRepair) acts on them",
			closedWithOpen, openWithWithdrawn)
	}

	rows, err := database.Pool.Query(ctx, `
		select a.state || coalesce(' ' || (v.resolution->>'kind'), ''), count(*)
		from asks a join ask_answers v on v.ask_id = a.id join issues i on i.key = a.issue_key
		where i.closed_at is not null
		group by 1`)
	if err != nil {
		t.Fatalf("read the asks of the closed issues: %v", err)
	}
	seen := map[string]int{}
	var shape string
	var count int
	if _, err := pgx.ForEachRow(rows, []any{&shape, &count}, func() error {
		seen[shape] = count
		return nil
	}); err != nil {
		t.Fatalf("read the asks of the closed issues: %v", err)
	}
	for _, shape := range []string{
		asks.StateAnswered, asks.StateResolved + " resolved",
		asks.StateResolved + " " + model.AskResolutionWithdrawn,
	} {
		if seen[shape] == 0 {
			t.Errorf("the seed wrote no ask %s on a closed issue, so this check proves nothing of it; the closed issues hold %v", shape, seen)
		}
	}

	withdrawn, err := database.Pool.Query(ctx, `
		select a.id::text, coalesce(a.issue_key, ''), coalesce(i.closed_at is not null, false),
		       coalesce(v.resolution->>'reason', '')
		from asks a join ask_answers v on v.ask_id = a.id left join issues i on i.key = a.issue_key
		where a.state = $1 and v.resolution->>'kind' = $2
		order by a.id`, asks.StateResolved, model.AskResolutionWithdrawn)
	if err != nil {
		t.Fatalf("read the withdrawn asks: %v", err)
	}
	var id, issueKey, reason string
	var closed bool
	var wrong []string
	if _, err := pgx.ForEachRow(withdrawn, []any{&id, &issueKey, &closed, &reason}, func() error {
		switch {
		case !closed:
			wrong = append(wrong, fmt.Sprintf("ask %s is withdrawn on %q, which is no closed issue", id, issueKey))
		case reason != asking.WithdrawnReason(issueKey):
			wrong = append(wrong, fmt.Sprintf("ask %s is withdrawn by the close of %s with the reason %q, not %q",
				id, issueKey, reason, asking.WithdrawnReason(issueKey)))
		}
		return nil
	}); err != nil {
		t.Fatalf("read the withdrawn asks: %v", err)
	}
	if len(wrong) > 0 {
		t.Errorf("%d seeded asks are withdrawn as no close withdraws one, the first few: %v",
			len(wrong), wrong[:min(5, len(wrong))])
	}
}

func assertSettleRefusesAnAskTheRepairOwes(t *testing.T, run *seedRun) {
	t.Helper()
	ctx := context.Background()
	pool := run.database.Pool
	if err := run.settleOwedWork(ctx); err != nil {
		t.Fatalf("the settle step refuses the data set the seed left: %v", err)
	}
	refuses := func(made string, restore func() error) {
		t.Helper()
		err := run.settleOwedWork(ctx)
		if restored := restore(); restored != nil {
			t.Fatalf("put back the row changed to make %s: %v", made, restored)
		}
		if err == nil {
			t.Errorf("the settle step passed a data set holding %s", made)
			return
		}
		if !strings.Contains(err.Error(), "issueAsksOwed") {
			t.Errorf("the settle step refused the data set holding %s without naming issueAsksOwed: %v", made, err)
		}
	}
	indexed := func(askID string) error {
		_, err := pool.Exec(ctx, `update ask_block_state set owed_at = null, windows_owed_at = null where ask_id = $1::uuid`, askID)
		return err
	}

	var askID, resolution string
	if err := pool.QueryRow(ctx, `
		with withdrawn as (
			select a.id, v.resolution from asks a join ask_answers v on v.ask_id = a.id
			where a.state = $1 and v.resolution->>'kind' = $2
			order by a.id limit 1
		)
		select withdrawn.id::text, withdrawn.resolution::text
		from withdrawn cross join lateral by_hand.settle(withdrawn.id, $3)
	`, asks.StateResolved, model.AskResolutionWithdrawn, asks.StateOpen).Scan(&askID, &resolution); err != nil {
		t.Fatalf("set a withdrawn ask of a closed issue open: %v", err)
	}
	if err := indexed(askID); err != nil {
		t.Fatalf("take the mark for the index, which the settle step names first: %v", err)
	}
	refuses(fmt.Sprintf("a closed issue whose ask %s is open", askID), func() error {
		_, err := pool.Exec(ctx, `select by_hand.settle($1, $2, null, $3)`, askID, asks.StateResolved, resolution)
		return errors.Join(err, indexed(askID))
	})

	var issueKey string
	var closedAt time.Time
	if err := pool.QueryRow(ctx, `
		with closed as (
			select key, closed_at from issues
			where key = (
				select a.issue_key from asks a join ask_answers v on v.ask_id = a.id
				where a.state = $1 and v.resolution->>'kind' = $2
				order by a.id limit 1
			)
		)
		update issues i set closed_at = null
		from closed where i.key = closed.key
		returning i.key, closed.closed_at
	`, asks.StateResolved, model.AskResolutionWithdrawn).Scan(&issueKey, &closedAt); err != nil {
		t.Fatalf("open a closed issue holding a withdrawn ask: %v", err)
	}
	refuses(fmt.Sprintf("an open issue, %s, holding a withdrawn ask", issueKey), func() error {
		_, err := pool.Exec(ctx, `update issues set closed_at = $2 where key = $1`, issueKey, closedAt)
		return err
	})
}
