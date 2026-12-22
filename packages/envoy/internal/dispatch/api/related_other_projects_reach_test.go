package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// Force the cross-project leg's per-kind walk over near-duplicate vectors, rather
// than accepting an exact plan on the small fixture. Count its candidate windows
// as well as its final asks, so folding windows cannot hide a short candidate read.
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
	// The exact reads are reference work, not a production latency check, so they run under a
	// minute's bounds rather than the server's, as "short exact scope reads distance once" does in
	// TestPerKindMeaningWalksKeepExactSortReach: they read this build's statement, whose walk is
	// gated against the deadline its transaction records, its bound past its start
	// (searchDeadlineSetting, searchWalkDeadline). The walks keep the server's bounds.
	exactSettings := append(searchScanSettings(searchMeaningScan, time.Minute),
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

	beforeBest, best, found := strings.Cut(relatedOtherProjectsSQL, "best as (")
	if !found {
		t.Fatal("cross-project statement has no best CTE")
	}
	_, source, found := strings.Cut(best, "select distinct on (")
	if !found {
		t.Fatal("cross-project best CTE has no candidate source")
	}
	candidates, _, found := strings.Cut(source, ".id)")
	if !found || (candidates != "candidates" && candidates != "other_project_candidates") {
		t.Fatalf("unexpected cross-project candidate source %q", candidates)
	}
	countCandidates := func(settings []string) int64 {
		var count int64
		// The full statement's floor and depth parameters are not used by this count, but
		// retain their types and positions before the credential and viewer parameters.
		query := strings.TrimSuffix(strings.TrimSpace(beforeBest), ",") +
			", count_parameters as (select $4::float8, $5::integer) select count(*) from " + candidates
		runSearchStatement(t, ctx, fixture.database, query, arguments, settings,
			func(row pgx.CollectableRow) error { return row.Scan(&count) })
		return count
	}
	wantCandidates, gotCandidates := countCandidates(exactSettings), countCandidates(walkSettings)
	if wantCandidates != searchWindowCandidates || gotCandidates != wantCandidates {
		t.Errorf("cross-project leg reaches %d candidate windows, want exact sort's %d (limit %d)", gotCandidates, wantCandidates, searchWindowCandidates)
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
	t.Logf("cross-project candidates: %d/%d; asks: %d/%d", gotCandidates, wantCandidates, got, want)
}
