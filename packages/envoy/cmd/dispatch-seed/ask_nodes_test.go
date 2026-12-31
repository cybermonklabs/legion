package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/usecases"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphcensus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/usecases/asking"
)

func assertAsksNameTheirNodes(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	// kept for one release: decisions-step
	owed, err := graphcensus.ObjectsOwed(ctx, database)
	if err != nil {
		t.Fatalf("ask graphcensus.ObjectsOwed over the seeded database: %v", err)
	}
	if owed {
		t.Error("graphcensus.ObjectsOwed answers true over the seeded database, so a server's boot runs the object backfill before it serves")
	}

	var followerRows, followersUnnamed int
	if err := database.Pool.QueryRow(ctx, `
		select count(*), count(*) filter (
			where f.node_kind is distinct from $1 or f.node_address is distinct from f.ask_id::text
			   or not exists (select 1 from graph_nodes n where n.kind = f.node_kind and n.id = f.node_address))
		from ask_followers f
	`, graphstore.KindAsk).Scan(&followerRows, &followersUnnamed); err != nil {
		t.Fatalf("read the ask followers' node columns: %v", err)
	}
	if followerRows == 0 {
		t.Error("the seed wrote no ask follower, so this check proves nothing of them")
	}
	if followersUnnamed != 0 {
		t.Errorf("%d of %d ask_followers rows name no node of their ask that graph_nodes holds", followersUnnamed, followerRows)
	}

	type askRead struct {
		id, state, nodeKind, nodeAddress string
		nodeHeld                         bool
		answer                           *model.AskAnswer
		resolution                       *model.AskResolution
		followers                        []string
	}
	rows, err := database.Pool.Query(ctx, `
		select k.id::text, k.state, coalesce(k.node_kind, ''), coalesce(k.node_address, ''),
		       exists (select 1 from graph_nodes n where n.kind = k.node_kind and n.id = k.node_address),
		       k.answer, k.resolution,
		       coalesce((select array_agg(f.session_id order by f.session_id)
		                 from ask_followers f where f.ask_id = k.id), '{}')
		from asks k
		order by k.id`)
	if err != nil {
		t.Fatalf("read the asks: %v", err)
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (askRead, error) {
		var ask askRead
		err := row.Scan(&ask.id, &ask.state, &ask.nodeKind, &ask.nodeAddress, &ask.nodeHeld,
			&ask.answer, &ask.resolution, &ask.followers)
		return ask, err
	})
	if err != nil {
		t.Fatalf("read the asks: %v", err)
	}
	seen := map[string]int{}
	var wrong []string
	for _, ask := range read {
		shape := ask.state
		if ask.resolution != nil {
			shape += " " + ask.resolution.Kind
		}
		seen[shape]++
		if ask.nodeKind != graphstore.KindAsk || ask.nodeAddress != ask.id || !ask.nodeHeld {
			wrong = append(wrong, fmt.Sprintf("ask %s names node %q/%q (held %t), not its own", ask.id,
				ask.nodeKind, ask.nodeAddress, ask.nodeHeld))
			continue
		}
		state, held, err := graphstoretest.CurrentValue(ctx, database.Pool, graphstore.KindAsk, ask.id, graphstore.TupleAnswerState)
		if err != nil {
			t.Fatalf("read the answer state of ask %s: %v", ask.id, err)
		}
		if !held {
			state = asks.StateOpen
		}
		if state != ask.state {
			wrong = append(wrong, fmt.Sprintf("ask %s is %s on its row and %s on its node", ask.id, ask.state, state))
		}
		if ask.state == asks.StateAnswered && ask.answer != nil && ask.answer.Text != nil {
			words, _, err := graphstoretest.CurrentValue(ctx, database.Pool, graphstore.KindAsk, ask.id, graphstore.TupleAnswer)
			if err != nil {
				t.Fatalf("read the answer of ask %s: %v", ask.id, err)
			}
			if words != *ask.answer.Text {
				wrong = append(wrong, fmt.Sprintf("ask %s's node holds the answer %q, its row %q", ask.id, words, *ask.answer.Text))
			}
		}
		if ask.state == asks.StateResolved && ask.resolution != nil {
			stated, _, err := graphstoretest.CurrentValue(ctx, database.Pool, graphstore.KindAsk, ask.id, graphstore.TupleResolution)
			if err != nil {
				t.Fatalf("read the resolution of ask %s: %v", ask.id, err)
			}
			node := "unreadable " + stated
			var decoded model.AskResolution
			if json.Unmarshal([]byte(stated), &decoded) == nil {
				node = resolutionText(t, decoded)
			}
			if row := resolutionText(t, *ask.resolution); node != row {
				wrong = append(wrong, fmt.Sprintf("ask %s's node holds the resolution %s, its row %s", ask.id, node, row))
			}
		}
		followedBy, err := graphstore.CurrentOut(ctx, database.Pool, graphstore.KindAsk, ask.id,
			[]string{graphstore.TupleFollowedBy})
		if err != nil {
			t.Fatalf("read who follows ask %s: %v", ask.id, err)
		}
		sessions := make([]string, 0, len(followedBy))
		for _, tuple := range followedBy {
			sessions = append(sessions, tuple.ToID)
		}
		slices.Sort(sessions)
		if !slices.Equal(sessions, ask.followers) {
			wrong = append(wrong, fmt.Sprintf("ask %s's node is followed by %v, its follower rows name %v",
				ask.id, sessions, ask.followers))
		}
	}
	if len(wrong) > 0 {
		t.Errorf("%d of %d seeded asks disagree with their nodes, the first few: %v",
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

func resolutionText(t *testing.T, resolution model.AskResolution) string {
	t.Helper()
	encoded, err := asks.ResolutionValue(resolution)
	if err != nil {
		t.Fatalf("encode a resolution: %v", err)
	}
	return encoded
}

func assertNoClosedIssueHoldsAnOpenAsk(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	closedWithOpen, openWithWithdrawn, err := usecases.IssueAsksOwed(ctx, database)
	if err != nil {
		t.Fatalf("ask usecases.IssueAsksOwed over the seeded database: %v", err)
	}
	if closedWithOpen != 0 || openWithWithdrawn != 0 {
		t.Errorf("usecases.IssueAsksOwed counts %d closed issues holding an open ask and %d open issues holding a withdrawn ask over the seeded database, so a server's ask repair (usecases.RunIssueAskRepair) acts on them",
			closedWithOpen, openWithWithdrawn)
	}

	rows, err := database.Pool.Query(ctx, `
		select a.state || coalesce(' ' || (a.resolution->>'kind'), ''), count(*)
		from asks a join issues i on i.key = a.issue_key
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
		       coalesce(a.resolution->>'reason', '')
		from asks a left join issues i on i.key = a.issue_key
		where a.state = $1 and a.resolution->>'kind' = $2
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

// kept for one release: decisions-step
func assertSettleRefusesAnAskWithNoNode(t *testing.T, run *seedRun) {
	t.Helper()
	ctx := context.Background()
	if err := run.settleOwedWork(ctx); err != nil {
		t.Fatalf("the settle step refuses the data set the seed left: %v", err)
	}
	var taken string
	if err := run.database.Pool.QueryRow(ctx, `
		update graph_nodes set state = $2
		where kind = $1 and id = (select id::text from asks order by id limit 1)
		returning id
	`, graphstore.KindAsk, graphstore.StateGone).Scan(&taken); err != nil {
		t.Fatalf("take away the node of one ask: %v", err)
	}
	err := run.settleOwedWork(ctx)
	if _, restored := run.database.Pool.Exec(ctx, `update graph_nodes set state = $3 where kind = $1 and id = $2`,
		graphstore.KindAsk, taken, graphstore.StateLive); restored != nil {
		t.Fatalf("put back the node of ask %s: %v", taken, restored)
	}
	if err == nil {
		t.Fatalf("the settle step passed a data set whose ask %s has no node", taken)
	}
	if !strings.Contains(err.Error(), "graphcensus.ObjectsOwed") {
		t.Errorf("the settle step refused the data set whose ask %s has no node without naming graphcensus.ObjectsOwed: %v",
			taken, err)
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
		if !strings.Contains(err.Error(), "usecases.IssueAsksOwed") {
			t.Errorf("the settle step refused the data set holding %s without naming usecases.IssueAsksOwed: %v", made, err)
		}
	}

	var askID, resolution string
	if err := pool.QueryRow(ctx, `
		with withdrawn as (
			select id, resolution from asks
			where state = $1 and resolution->>'kind' = $2
			order by id limit 1
		)
		update asks a set state = $3, resolution = null
		from withdrawn where a.id = withdrawn.id
		returning a.id::text, withdrawn.resolution::text
	`, asks.StateResolved, model.AskResolutionWithdrawn, asks.StateOpen).Scan(&askID, &resolution); err != nil {
		t.Fatalf("set a withdrawn ask of a closed issue open: %v", err)
	}
	refuses(fmt.Sprintf("a closed issue whose ask %s is open", askID), func() error {
		_, err := pool.Exec(ctx, `update asks set state = $2, resolution = $3::jsonb where id = $1::uuid`,
			askID, asks.StateResolved, resolution)
		return err
	})

	var issueKey string
	var closedAt time.Time
	if err := pool.QueryRow(ctx, `
		with closed as (
			select key, closed_at from issues
			where key = (
				select a.issue_key from asks a
				where a.state = $1 and a.resolution->>'kind' = $2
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
