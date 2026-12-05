package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// assertAsksNameTheirNodes holds the seeded asks and their followers to the nodes their rows name.
// graphcensus.AsksOwed, the probe on which a server's boot runs the asks backfill before it serves
// (docs' DecisionStep.Boot), answers false. Every asks row names its own node (node_kind ask,
// node_address its id), which graph_nodes holds, and that node states the answer state the row
// holds - open where it states none, as every read of a marked ask lays the node over the row
// (api's askNodeStateOf) - the words of an answered ask's answer, and a resolved ask's resolution.
// Every ask_followers row names its ask's node too, which graph_nodes holds, and each ask's node
// holds a current followed_by to each session its follower rows name, and to no other. The data
// set must hold asks open, answered, resolved and declined - the seed writes the first three, and
// its deliveries answer some more and decline others - and followers, or the check reads nothing
// of one of them, and fails.
func assertAsksNameTheirNodes(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	owed, err := graphcensus.AsksOwed(ctx, database)
	if err != nil {
		t.Fatalf("ask graphcensus.AsksOwed over the seeded database: %v", err)
	}
	if owed {
		t.Error("graphcensus.AsksOwed answers true over the seeded database, so a server's boot runs the asks backfill before it serves")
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
		state, held, err := graphstore.CurrentValue(ctx, database.Pool, graphstore.KindAsk, ask.id, graphstore.TupleAnswerState)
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
			words, _, err := graphstore.CurrentValue(ctx, database.Pool, graphstore.KindAsk, ask.id, graphstore.TupleAnswer)
			if err != nil {
				t.Fatalf("read the answer of ask %s: %v", ask.id, err)
			}
			if words != *ask.answer.Text {
				wrong = append(wrong, fmt.Sprintf("ask %s's node holds the answer %q, its row %q", ask.id, words, *ask.answer.Text))
			}
		}
		if ask.state == asks.StateResolved && ask.resolution != nil {
			stated, _, err := graphstore.CurrentValue(ctx, database.Pool, graphstore.KindAsk, ask.id, graphstore.TupleResolution)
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
		asks.StateResolved + " " + model.AskResolutionDeclined,
	} {
		if seen[shape] == 0 {
			t.Errorf("the seed wrote no ask %s, so this check proves nothing of it; it wrote %v", shape, seen)
		}
	}
}

// resolutionText is resolution as the one writer of an ask's answer state states it on the ask's
// node (asks.ResolutionValue), so the node's value, decoded, and the row's jsonb, which keeps its
// keys in its own order, read as one text where they hold one resolution.
func resolutionText(t *testing.T, resolution model.AskResolution) string {
	t.Helper()
	encoded, err := asks.ResolutionValue(resolution)
	if err != nil {
		t.Fatalf("encode a resolution: %v", err)
	}
	return encoded
}

// assertSettleRefusesAnUnmarkedAsk holds the seed's settle step (settleOwedWork) to refusing a data
// set on which a server's boot would run the asks backfill. It runs the step once on run's database
// as the seed left it, where it passes, then clears the node columns of one ask, as a writer of the
// seed that left an ask without its node would leave it, and runs it again: it must refuse, and
// name the probe it asked (graphcensus.AsksOwed). The database is run's own, which the seed's own
// run of the step settled, so the step's other writes find nothing left to write: the
// document_search fill reads its record done (store.FillDocumentSearch), and the search table's
// drain finds its queue empty, since 20261201082432's trigger on asks names no node column.
func assertSettleRefusesAnUnmarkedAsk(t *testing.T, run *seedRun) {
	t.Helper()
	ctx := context.Background()
	if err := run.settleOwedWork(ctx); err != nil {
		t.Fatalf("the settle step refuses the data set the seed left: %v", err)
	}
	var cleared string
	if err := run.database.Pool.QueryRow(ctx, `
		update asks set node_kind = null, node_address = null
		where id = (select id from asks order by id limit 1)
		returning id::text
	`).Scan(&cleared); err != nil {
		t.Fatalf("clear the node columns of one ask: %v", err)
	}
	err := run.settleOwedWork(ctx)
	if err == nil {
		t.Fatalf("the settle step passed a data set whose ask %s names no node", cleared)
	}
	if !strings.Contains(err.Error(), "graphcensus.AsksOwed") {
		t.Errorf("the settle step refused the data set whose ask %s names no node without naming graphcensus.AsksOwed: %v",
			cleared, err)
	}
}
