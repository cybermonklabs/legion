package api

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// TestCrossProjectMeaningWalkKeepsExactSortReach holds the cross-project leg's walk of the other
// projects' partition graphs to an exact sort's reach. The fixture's projects get their partitions
// and graphs, every one walked (a bound of exact reads below any count), and the walk is forced
// over the fixture's near-duplicate vectors; its candidate windows and its final asks equal those
// of the same statement with every walked project read exactly (meaningVectorReachExactly), so
// neither a graph nor a narrow filter can silently reduce them (exactWhenShort).
func TestCrossProjectMeaningWalkKeepsExactSortReach(t *testing.T) {
	t.Parallel()
	fixture := newSearchResultsFixture(t)
	ctx := context.Background()
	if _, err := fixture.database.Pool.Exec(ctx,
		`update asks set kind = 'question', state = 'answered', answer = '{"text":"A settled answer."}'`); err != nil {
		t.Fatal(err)
	}
	buildWalkTwinGraphs(t, fixture.database, fixture.projects[:]...)
	walkSettings := append(searchScanSettings(searchMeaningScan, searchStatementBound), searchPlanSettings...)
	walkSettings = append(walkSettings, "set local jit = off", searchGenericPlanSetting)
	// The exact reads are reference work, not a production latency check, so they drop the
	// approximate indexes in their own transaction (searchWithoutApproximateIndexes) and the test
	// binary's -timeout bounds them; the reads under walkSettings keep the bound.
	exactSettings := append(searchScanSettings(searchMeaningScan, searchStatementBound), "set local statement_timeout = 0",
		searchWithoutApproximateIndexes, "set local jit = off")
	reach := testRelatedOtherProjectsReach(t, ctx, fixture.database, "OTHER", everyProjectViewer, -1)
	if !reach.walks() {
		t.Fatalf("the cross-project leg walks no project (reach %+v); want the fixture's graphs walked", reach)
	}
	vector, identity := fixture.embedder.vectors["quokka"], fixture.embedder.Identity()
	arguments := relatedOtherProjectsArguments(reach, vector, "OTHER", identity, everyProjectViewer)
	exactArguments := relatedOtherProjectsArguments(meaningVectorReachExactly(reach), vector, "OTHER", identity, everyProjectViewer)
	var raw []byte
	runSearchStatement(t, ctx, fixture.database, "explain (analyze, verbose, format json) "+relatedOtherProjectsSQL, arguments, walkSettings,
		func(row pgx.CollectableRow) error { return row.Scan(&raw) })
	nodes := explaintest.Nodes(t, explaintest.OnePlan(t, raw))
	countMeaningDistanceReads(t, nodes)
	readable := make([]string, 0, len(fixture.projects))
	for _, project := range fixture.projects {
		readable = append(readable, strings.ToLower(project))
	}
	requireWalkedPartition(t, "the cross-project leg", "other_project", nodes, true, readable...)

	beforeBest, _, found := strings.Cut(relatedOtherProjectsSQL, "best as (")
	if !found {
		t.Fatal("cross-project statement has no best CTE")
	}
	countCandidates := func(arguments []any, settings []string) int64 {
		var count int64
		// The full statement's floor and depth parameters are not used by this count, but
		// retain their types and positions.
		query := strings.TrimSuffix(strings.TrimSpace(beforeBest), ",") +
			", count_parameters as (select $10::float8, $14::integer) select count(*) from other_project_candidates"
		runSearchStatement(t, ctx, fixture.database, query, arguments, settings,
			func(row pgx.CollectableRow) error { return row.Scan(&count) })
		return count
	}
	wantCandidates, gotCandidates := countCandidates(exactArguments, exactSettings), countCandidates(arguments, walkSettings)
	if wantCandidates != searchWindowCandidates || gotCandidates != wantCandidates {
		t.Errorf("cross-project leg reaches %d candidate windows, want the exact read's %d (limit %d)", gotCandidates, wantCandidates, searchWindowCandidates)
	}
	countAsks := func(arguments []any, settings []string) int {
		n := 0
		runSearchStatement(t, ctx, fixture.database, relatedOtherProjectsSQL, arguments, settings,
			func(row pgx.CollectableRow) error { n++; return nil })
		return n
	}
	want, got := countAsks(exactArguments, exactSettings), countAsks(arguments, walkSettings)
	if want != contracts.SearchKindDepth || got != want {
		t.Errorf("cross-project leg reaches %d asks, want the exact read's %d (depth %d)", got, want, contracts.SearchKindDepth)
	}
	t.Logf("cross-project candidates: %d/%d; asks: %d/%d", gotCandidates, wantCandidates, got, want)
}

// testRelatedOtherProjectsReach is the reach of the cross-project leg of a check of project, read
// for viewer, on database in a transaction of its own (relatedOtherProjectsReachOf), with exact the
// bound of an exact read: -1 walks every resident graph, as testMeaningVectorReach does, and
// store.MeaningVectorExactWindows reads as a server does.
func testRelatedOtherProjectsReach(t testing.TB, ctx context.Context, database *store.Store, project string, viewer model.Viewer, exact int64) meaningVectorReach {
	t.Helper()
	tx, err := database.Pool.BeginTx(ctx, presentSearchTx)
	if err != nil {
		t.Fatalf("begin the cross-project leg's reach transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	filled, err := store.ReadMeaningVectorsFillDone(ctx, tx)
	if err != nil {
		t.Fatalf("read whether the meaning vector fill is done: %v", err)
	}
	reach, err := relatedOtherProjectsReachOf(ctx, tx, project, viewer, exact, filled)
	if err != nil {
		t.Fatalf("read the cross-project leg's reach of %s: %v", project, err)
	}
	if slices.ContainsFunc(reach.walkedProjects(), func(walked string) bool { return walked == project }) {
		t.Fatalf("the cross-project leg of %s walks %s itself", project, project)
	}
	return reach
}
