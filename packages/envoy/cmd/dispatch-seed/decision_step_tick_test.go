package main

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheFirstDecisionsStepTickLeavesEverySeededAskAsTheSeedWroteIt holds the seeded asks to the
// first tick of the decisions step, which a server with no test hook runs as it starts to listen
// (cmd/dispatch's go decisionStep.Run, docs.DecisionStep.Tick). No process is registered, so that
// tick is the step's final catch-up pass (phase 2): on a seeded database its window opens at the
// first event (catchUpWindowOpens), and it states each ask event that no tuple of the ask's node
// names unless the node's newest answer_state names a newer event (applyCaughtUpEvent). A node
// whose answer state the server's own writers stated (an ask's create and transitions, or
// graphcensus.BackfillAsks over a row that named no node) names an event the catch-up reads as
// stated or newer, so the tick leaves the ask as it is. A seeded ask must read the same: the tick
// must leave every ask's row in the state and resolution kind the seed wrote, and no closed issue
// holding an open ask nor an open issue holding a withdrawn one (api.IssueAsksOwed), or a seeded
// measurement reads a data set the server rewrote under it, and the repair's interval pass reads
// and logs the closed issues again every api.IssueAskRepairInterval.
func TestTheFirstDecisionsStepTickLeavesEverySeededAskAsTheSeedWroteIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedAtOnce(t, pairScale, database)

	before := readSeededAskStates(t, database)
	shapes := map[string]int{}
	for _, shape := range before {
		shapes[shape]++
	}
	for _, shape := range []string{"answered", "resolved/resolved", "resolved/withdrawn"} {
		if shapes[shape] == 0 {
			t.Fatalf("the seed wrote no %s ask at scale %v, so this test proves nothing of it; it wrote %v", shape, pairScale, shapes)
		}
	}

	var logged bytes.Buffer
	step := docs.NewDecisionStep(database, "", slog.New(slog.NewTextHandler(&logged, nil)))
	if err := step.Tick(ctx); err != nil {
		t.Fatalf("the decisions step's first tick: %v", err)
	}
	if strings.Contains(logged.String(), "level=ERROR") {
		t.Fatalf("the decisions step's first tick logged an error, so it did not run whole:\n%s", logged.String())
	}

	after := readSeededAskStates(t, database)
	var moved []string
	for id, shape := range before {
		if after[id] != shape {
			moved = append(moved, fmt.Sprintf("ask %s: %s, then %s", id, shape, after[id]))
		}
	}
	slices.Sort(moved)
	if len(moved) > 0 {
		t.Errorf("the decisions step's first tick moved %d of %d seeded asks off the state the seed wrote them in, the first few: %v",
			len(moved), len(before), moved[:min(5, len(moved))])
	}
	closedWithOpen, openWithWithdrawn, err := api.IssueAsksOwed(ctx, database)
	if err != nil {
		t.Fatalf("ask api.IssueAsksOwed after the tick: %v", err)
	}
	if closedWithOpen != 0 || openWithWithdrawn != 0 {
		t.Errorf("after the decisions step's first tick api.IssueAsksOwed counts %d closed issues holding an open ask and %d open issues holding a withdrawn ask, which the repair's interval pass reads and logs",
			closedWithOpen, openWithWithdrawn)
	}
}

// readSeededAskStates reads each ask's state, with the kind of its resolution where it holds one
// (resolved/withdrawn), by the ask's id.
func readSeededAskStates(t *testing.T, database *store.Store) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select id::text, state || coalesce('/' || (resolution->>'kind'), '') from asks`)
	if err != nil {
		t.Fatalf("read the asks' states: %v", err)
	}
	states := map[string]string{}
	var id, shape string
	for rows.Next() {
		if err := rows.Scan(&id, &shape); err != nil {
			t.Fatalf("read the asks' states: %v", err)
		}
		states[id] = shape
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the asks' states: %v", err)
	}
	return states
}
