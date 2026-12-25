package main

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// kept for one release: decisions-step
func assertTheFirstDecisionsStepTickLeavesEverySeededAskAsTheSeedWroteIt(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	before := readSeededAskStates(t, database)
	shapes := map[string]int{}
	for _, shape := range before {
		shapes[shape]++
	}
	for _, shape := range []string{"answered", "resolved/resolved", "resolved/withdrawn"} {
		if shapes[shape] == 0 {
			t.Fatalf("the seed wrote no %s ask at scale %v, so this check proves nothing of it; it wrote %v", shape, pairScale, shapes)
		}
	}
	t.Logf("ask states at scale %v: %v", pairScale, shapes)
	footprint := readSeededAskFootprint(t, database)

	var logged logtest.Buffer
	step := docs.NewDecisionStep(database, "", slog.New(slog.NewTextHandler(&logged, nil)))
	documents := docs.New(docs.Deps{Store: database})
	t.Cleanup(func() {
		if cutoff, bounded := testwait.GiveUpAt(t); bounded {
			t.Logf("decisions-tick shutdown starts %s before the cleanup cutoff (now %s, cutoff %s)",
				time.Until(cutoff).Round(time.Millisecond), time.Now().UTC().Format(time.RFC3339Nano), cutoff.UTC().Format(time.RFC3339Nano))
		}
		if err := docstest.Shutdown(t, context.Background(), documents); err != nil {
			t.Errorf("shut the document service down: %v", err)
		}
	})
	step.UseDocuments(documents)
	if err := step.Tick(ctx); err != nil {
		t.Fatalf("the decisions step's first tick: %v", err)
	}
	switch owed := step.Owed(); {
	case owed == nil:
		t.Errorf("the decisions step's first tick took no count of what the restore and the conversion owe (Owed is nil)")
	case owed.Total != 0:
		t.Errorf("the decisions step's first tick counted %d owed to the restore and the conversion: DecisionsDocuments %d, AnswersLeftSpec %d, GatedStepsLists %d",
			owed.Total, owed.DecisionsDocuments, owed.AnswersLeftSpec, owed.GatedStepsLists)
	}
	if strings.Contains(logged.String(), "level=ERROR") {
		t.Fatalf("the decisions step's first tick logged an error, so it did not run whole:\n%s", logged.String())
	}

	after := readSeededAskStates(t, database)
	afterFootprint := readSeededAskFootprint(t, database)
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
	if afterFootprint.tuples != footprint.tuples || afterFootprint.newestTuple != footprint.newestTuple {
		t.Errorf("the decisions step's first tick appended %d tuples to the seeded asks' nodes: %d tuples up to seq %d, then %d up to seq %d",
			afterFootprint.tuples-footprint.tuples, footprint.tuples, footprint.newestTuple, afterFootprint.tuples, afterFootprint.newestTuple)
	}
	if afterFootprint.nodes != footprint.nodes || afterFootprint.nodesDigest != footprint.nodesDigest {
		t.Errorf("the decisions step's first tick rewrote the seeded asks' nodes: %d nodes digested %s, then %d digested %s",
			footprint.nodes, footprint.nodesDigest, afterFootprint.nodes, afterFootprint.nodesDigest)
	}
	if afterFootprint.asksDigest != footprint.asksDigest {
		t.Errorf("the decisions step's first tick rewrote the seeded asks rows: digested %s, then %s",
			footprint.asksDigest, afterFootprint.asksDigest)
	}
	if afterFootprint.followersDigest != footprint.followersDigest {
		t.Errorf("the decisions step's first tick rewrote the seeded ask_followers rows: digested %s, then %s",
			footprint.followersDigest, afterFootprint.followersDigest)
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

type askFootprint struct {
	tuples          int
	newestTuple     int64
	nodes           int
	nodesDigest     string
	asksDigest      string
	followersDigest string
}

func readSeededAskFootprint(t *testing.T, database *store.Store) askFootprint {
	t.Helper()
	var footprint askFootprint
	if err := database.Pool.QueryRow(context.Background(), `
		select tuples.count, tuples.newest, nodes.count, nodes.digest, asked.digest, followers.digest
		from (select count(*), coalesce(max(seq), 0) from graph_tuples where from_kind = $1) tuples (count, newest),
		     (select count(*), coalesce(md5(string_agg(n::text, '|' order by n.id)), '')
		      from graph_nodes n where n.kind = $1) nodes (count, digest),
		     (select coalesce(md5(string_agg(a::text, '|' order by a.id)), '') from asks a) asked (digest),
		     (select coalesce(md5(string_agg(f::text, '|' order by f.ask_id, f.session_id)), '')
		      from ask_followers f) followers (digest)
	`, graphstore.KindAsk).Scan(&footprint.tuples, &footprint.newestTuple, &footprint.nodes, &footprint.nodesDigest,
		&footprint.asksDigest, &footprint.followersDigest); err != nil {
		t.Fatalf("read the asks' tuples, nodes, rows and followers: %v", err)
	}
	return footprint
}
