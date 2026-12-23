package api

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// Force the cross-project leg's per-kind walk over near-duplicate vectors, rather
// than accepting an exact plan on the small fixture.
func TestCrossProjectMeaningWalkKeepsExactSortReach(t *testing.T) {
	t.Parallel()
	fixture := newSearchResultsFixture(t)
	ctx := context.Background()
	// The template holds no all-kind graph (store.RetireIndexes dropped it), so the walk can use
	// only its own kind's index.
	if retiredGraphStands(t, fixture.database) {
		t.Fatal("embeddings_cosine stands on the fixture; want it retired, so the walk uses its kind's own index")
	}
	if _, err := fixture.database.Pool.Exec(ctx,
		`update asks set kind = 'question', state = 'answered', answer = '{"text":"A settled answer."}'`); err != nil {
		t.Fatal(err)
	}
	walkSettings := append(searchScanSettings(searchMeaningScan, searchStatementBound), searchPlanSettings...)
	walkSettings = append(walkSettings, "set local jit = off", searchGenericPlanSetting)
	// The exact reads are reference work, not a production latency check, so the test binary's
	// -timeout bounds them, as in TestPerKindMeaningWalksKeepExactSortReach; the walks keep the bound.
	exactSettings := append(searchScanSettings(searchMeaningScan, searchStatementBound), "set local statement_timeout = 0",
		"set local enable_indexscan = off", "set local enable_bitmapscan = off", "set local jit = off")
	arguments := relatedOtherProjectsArguments(fixture.embedder.vectors["quokka"], "OTHER", fixture.embedder.Identity(), everyProjectViewer)
	var raw []byte
	runSearchStatement(t, ctx, fixture.database, "explain (analyze, verbose, format json) "+relatedOtherProjectsSQL, arguments, walkSettings,
		func(row pgx.CollectableRow) error { return row.Scan(&raw) })
	nodes := explaintest.Nodes(t, explaintest.OnePlan(t, raw))
	countMeaningDistanceReads(t, nodes)
	walked := false
	for _, node := range nodes {
		if node.Index == "embeddings_cosine_ask_part" && node.Loops > 0 {
			walked = true
		}
	}
	if !walked {
		t.Fatalf("candidate read never executed embeddings_cosine_ask_part:\n%s", raw)
	}

	countAsks := func(settings []string) int {
		n := 0
		runSearchStatement(t, ctx, fixture.database, relatedOtherProjectsSQL, arguments, settings,
			func(row pgx.CollectableRow) error { n++; return nil })
		return n
	}
	want, got := countAsks(exactSettings), countAsks(walkSettings)
	if want != contracts.SearchKindDepth || got != want {
		t.Errorf("cross-project leg reaches %d asks, want exact sort's %d (depth %d)", got, want, contracts.SearchKindDepth)
	}
	t.Logf("cross-project asks: %d/%d", got, want)
}
