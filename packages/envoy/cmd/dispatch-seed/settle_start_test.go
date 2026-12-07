package main

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/dashboard"
	dispatchdelivery "github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
)

// TestCountsShapeIsSettledForServerStart is the row of c-seed-settled (dispatch://INFRA-7740/spec
// R3): a server that starts on a seeded shape finds no work owed by settleOwedWork's invariants,
// by any blocking pass cmd/dispatch/main.go runs on stored data before it listens, by any finite
// fill it starts on stored data, or by doc_compaction_owed. It seeds the `ci` counts, and the
// `empty` shape, each on a database of its own, and holds each to assertSettledForServerStart.
//
// Negative controls, each in a scratch overlay of settle_start.go: with the decisions step's pass
// (docs.DecisionStep.Boot) left out of serverStartPasses the row fails naming
// graphcensus.AsksOwed; with the session titles fill (Store.FillSessionTitles) left out of both
// the empty clone's fills (emptyCloneFills) and serverStartPasses it fails naming
// session_titles_backfill, read before the row runs that fill; and with the display tree fill
// (texttreefill.FillThrough) left out of initialFills it fails naming text_tree_rebuild for
// pmdoc.DisplayTreeVersionNow.
func TestCountsShapeIsSettledForServerStart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, shape := range []string{"ci", "empty"} {
		t.Run(shape, func(t *testing.T) {
			path := filepath.Join("testdata", "counts-"+shape+".json")
			counts, err := readShapeCounts(path)
			if err != nil {
				t.Fatalf("read %s: %v", path, err)
			}
			database := storetest.Open(t)
			started := time.Now()
			if err := seedCounts(ctx, database, shape, counts, "", io.Discard); err != nil {
				t.Fatalf("seed the %s counts: %v", shape, err)
			}
			t.Logf("seeded the %s counts in %s", shape, time.Since(started).Round(time.Millisecond))
			assertSettledForServerStart(t, database)
		})
	}
}

// assertSettledForServerStart holds a seeded database to what a server's start finds owed, in the
// order c-seed-settled states it. First settleOwedWork's own invariants (checkNoOwedWork, the
// document_search fill's record among them, and checkNoOwedWindows). Then, before any fill or pass
// runs, every owed-state and completion record (settledRecords), so a record a pass would settle
// is read as the seed left it. Then the passes themselves, each through the call main.go makes,
// each of which must find nothing to do: store.EnsureProjectOwners with no fallback,
// RetirePlainRefreshTokens, dashboard.Prune of the builds no live process serves, and every other
// pass before the listen (startPassesFindNothing).
func assertSettledForServerStart(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	run := &seedRun{database: database, out: io.Discard}
	if err := run.readSchemaTables(ctx); err != nil {
		t.Fatalf("read the schema's tables: %v", err)
	}
	if err := run.checkNoOwedWork(ctx); err != nil {
		t.Errorf("checkNoOwedWork: %v", err)
	}
	if err := run.checkNoOwedWindows(ctx); err != nil {
		t.Errorf("checkNoOwedWindows: %v", err)
	}
	for _, owed := range settledRecords(t, database) {
		t.Error(owed)
	}
	pool := database.Pool
	if err := store.EnsureProjectOwners(store.WithTransactionTracking(ctx), pool, "", nil); err != nil {
		t.Errorf("store.EnsureProjectOwners with no fallback: %v", err)
	}
	retired, failed, err := store.NewPgPeopleStore(pool, auth.SingleSigningKey("settled-start"), nil).RetirePlainRefreshTokens(ctx)
	if err != nil || retired != 0 || failed != 0 {
		t.Errorf("store.PgPeopleStore.RetirePlainRefreshTokens retired %d and failed %d (%v), want 0 and 0", retired, failed, err)
	}
	live, err := api.LiveDashboardBuilds(ctx, pool)
	if err != nil {
		t.Fatalf("api.LiveDashboardBuilds: %v", err)
	}
	pruned, err := dashboard.Prune(ctx, pool, live)
	if err != nil || pruned.Builds != 0 || pruned.Assets != 0 {
		t.Errorf("dashboard.Prune pruned %d builds and %d assets (%v), want 0 and 0", pruned.Builds, pruned.Assets, err)
	}
	startPassesFindNothing(t, database)
}

// settledRecords reads every owed-state and completion record a server's start reads, before any
// pass or fill runs, and answers each that stands owed, naming the record: the tables a pass
// drains holding no row, the decisions step owing no backfill, restore or conversion, no issue or
// document whose row names no node (unmarkedObjectRows), which the block-index tick's object pass
// reads on a server's first tick, no issue's task count drifted (docs.TaskProgressDrift, an issue
// with no primary document among them), the five fills' records done, the display tree fill done
// at this build's version, the keyword fill's cursor at the newest event under this build's rules,
// and the coverage counts filled.
func settledRecords(t *testing.T, database *store.Store) []string {
	t.Helper()
	ctx := context.Background()
	pool := database.Pool
	var owed []string
	for _, table := range []struct{ name, why string }{
		{"session_titles_backfill", "its progress row, which Store.FillSessionTitles deletes once it has filled session_titles"},
		{"issue_sessions_fill", "its progress row, which Store.FillIssueSessions deletes once it has filled issue_sessions"},
		{"refs_forms_owed", "the texts docs.Service.ReconcileRefsForms indexes again with the reference forms"},
		{"refs_decisions_forms_owed", "the texts docs.Service.ReconcileRefsForms indexes again with the Decisions page's reference forms"},
		{"refs_store_forms_owed", "the texts docs.Service.ReconcileRefsForms indexes again with the reference forms of this release's node kinds"},
		{"refs_decisions_forms_seed_owed", "the stored texts the migration owed an index with the Decisions page's reference forms"},
		{"doc_compaction_owed", "the documents docs.Service.RunCompactionSweep folds at its start tick"},
		{"artifact_retirements", "the documents the decisions step would retire after converting their decisions to spec blocks"},
	} {
		var rows int
		if err := pool.QueryRow(ctx, `select count(*) from `+table.name).Scan(&rows); err != nil {
			t.Fatalf("count %s: %v", table.name, err)
		}
		if rows != 0 {
			owed = append(owed, fmt.Sprintf("%s holds %d rows before any pass runs, want 0: %s", table.name, rows, table.why))
		}
	}
	if asks, err := graphcensus.AsksOwed(ctx, database); err != nil {
		t.Fatalf("graphcensus.AsksOwed: %v", err)
	} else if asks {
		owed = append(owed, "graphcensus.AsksOwed answers true: an asks or ask_followers row names no node, which docs.DecisionStep.Boot states before the server listens")
	}
	var unmarkedIssues, unmarkedDocuments int
	if err := pool.QueryRow(ctx, unmarkedObjectRows).Scan(&unmarkedIssues, &unmarkedDocuments); err != nil {
		t.Fatalf("count the issues and documents whose row names no node: %v", err)
	}
	if unmarkedIssues != 0 || unmarkedDocuments != 0 {
		owed = append(owed, fmt.Sprintf("%d issues and %d documents name no node (node_kind is null) before any pass runs, want 0 and 0: the block-index tick's object pass (graphcensus.WriteOwedObjectNodes) reads and marks each on a server's first tick",
			unmarkedIssues, unmarkedDocuments))
	}
	for _, record := range []struct{ name, query string }{
		{"decisions_documents()", `select count(*) from decisions_documents()`},
		{"projects.gated_steps containing decisions", `select count(*) from projects where 'decisions' = any(gated_steps)`},
	} {
		var rows int
		if err := pool.QueryRow(ctx, record.query).Scan(&rows); err != nil {
			t.Fatalf("count %s: %v", record.name, err)
		}
		if rows != 0 {
			owed = append(owed, fmt.Sprintf("%s holds %d rows before any pass runs, want 0: the decisions step's restore and conversion would change them", record.name, rows))
		}
	}
	restore, err := graphcensus.ReadRestoreWork(ctx, pool)
	if err != nil {
		t.Fatalf("graphcensus.ReadRestoreWork: %v", err)
	}
	for _, work := range restore {
		if work.Shape == graphcensus.RestoreReturns {
			owed = append(owed, fmt.Sprintf("graphcensus.ReadRestoreWork owes RestoreReturns for %s's ask %s at %s before any pass runs", work.Issue, work.Ask, work.Address))
		}
	}
	var drifted int
	if err := pool.QueryRow(ctx, `select count(*) from issues i where `+docs.TaskProgressDrift).Scan(&drifted); err != nil {
		t.Fatalf("count the issues of docs.TaskProgressDrift: %v", err)
	}
	if drifted != 0 {
		owed = append(owed, fmt.Sprintf("%d issues match docs.TaskProgressDrift, which docs.Service.RunTaskProgressReconciliation counts at the server's start, want 0", drifted))
	}
	for _, fill := range []struct {
		name string
		done func(context.Context) (bool, error)
	}{
		{"Store.EmbeddingProjectKeyFillDone", database.EmbeddingProjectKeyFillDone},
		{"Store.SearchItemsFillDone", database.SearchItemsFillDone},
		{"Store.PriorityMembersFillDone", database.PriorityMembersFillDone},
		{"Store.PriorityMembersFieldsFillDone", database.PriorityMembersFieldsFillDone},
		{"Store.IssueResolvedFillDone", database.IssueResolvedFillDone},
	} {
		done, err := fill.done(ctx)
		if err != nil {
			t.Fatalf("%s: %v", fill.name, err)
		}
		if !done {
			owed = append(owed, fill.name+" answers false: the server starts that fill")
		}
	}
	version := pmdoc.DisplayTreeVersionNow()
	var treesDone bool
	if err := pool.QueryRow(ctx, `select exists (select 1 from text_tree_rebuild where version = $1 and done)`, version).Scan(&treesDone); err != nil {
		t.Fatalf("read text_tree_rebuild: %v", err)
	}
	if !treesDone {
		owed = append(owed, fmt.Sprintf("text_tree_rebuild holds no row of done = true for version %d (pmdoc.DisplayTreeVersionNow), so texttreefill.Run fills the display trees at the server's start", version))
	}
	var keywordsRead bool
	if err := pool.QueryRow(ctx, `
		select exists (select 1 from search_text_versions_fill
		               where id = 1 and event_id >= coalesce((select max(id) from public.events), 0) and rules >= $1)
	`, textversions.RulesVersion).Scan(&keywordsRead); err != nil {
		t.Fatalf("read search_text_versions_fill: %v", err)
	}
	if !keywordsRead {
		owed = append(owed, fmt.Sprintf("search_text_versions_fill (id = 1) holds no cursor at the newest event under rules %d, so the keyword fill (textversions.Run) reads the event log at the server's start", textversions.RulesVersion))
	}
	var coverageFilled bool
	if err := pool.QueryRow(ctx, `select exists (select 1 from search_coverage_filled where id)`).Scan(&coverageFilled); err != nil {
		t.Fatalf("read search_coverage_filled: %v", err)
	}
	if !coverageFilled {
		owed = append(owed, "search_coverage_filled holds no row, so the coverage counts loop (embedqueue.RunCounts) fills them at the server's start")
	}
	return owed
}

// startPassesFindNothing runs every other blocking pass main.go runs on stored data before it
// listens, each through the call main.go makes, and fails each that moved, filled, restored,
// rewrote or changed a row, or failed.
func startPassesFindNothing(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	pool := database.Pool
	zero := func(pass string, rows int64, err error) {
		t.Helper()
		if err != nil || rows != 0 {
			t.Errorf("%s changed %d rows (%v), want 0", pass, rows, err)
		}
	}
	moved, err := dispatchdelivery.DrainPending(ctx, pool)
	zero("delivery.DrainPending", moved, err)
	filled, err := database.FillDocumentSearch(ctx)
	zero("Store.FillDocumentSearch", filled, err)
	filled, err = database.FillSessionTitles(ctx)
	zero("Store.FillSessionTitles", filled, err)
	filled, err = database.FillIssueSessions(ctx)
	zero("Store.FillIssueSessions", filled, err)
	if err := docs.NewDecisionStep(database, "", nil).Boot(ctx); err != nil {
		t.Errorf("docs.DecisionStep.Boot: %v", err)
	}
	if asks, err := graphcensus.AsksOwed(ctx, database); err != nil || asks {
		t.Errorf("graphcensus.AsksOwed answers %v (%v) after docs.DecisionStep.Boot, want false", asks, err)
	}

	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Events: broker, Origins: seedOrigins})
	defer func() {
		if err := documents.Shutdown(ctx); err != nil {
			t.Errorf("shut down the document service: %v", err)
		}
	}()
	restored, copies, err := documents.RestoreDecidedWordings(ctx)
	zero("docs.Service.RestoreDecidedWordings", int64(restored+copies), err)
	hashed, err := docs.FillReviewContentHashes(ctx, pool)
	zero("docs.FillReviewContentHashes", int64(hashed.Filled+hashed.Unhashable), err)
	pairs, err := store.ReadRepoRenames(ctx, pool)
	if err != nil {
		t.Fatalf("store.ReadRepoRenames: %v", err)
	}
	renamed := store.RewriteRenamedRepositories(ctx, pool, pairs)
	if renamed.Failures != 0 {
		t.Errorf("store.RewriteRenamedRepositories failed %d of its lines, want none", renamed.Failures)
	}
	zero("store.RewriteRenamedRepositories", renamed.Rows+renamed.Deleted, nil)
	markedSince := time.Now().Add(-api.IssueAskRepairInterval)
	repair, err := api.RepairIssueAsks(ctx, api.Deps{Store: database, Docs: documents, Events: broker}, &markedSince)
	if err != nil || repair.Changed() {
		t.Errorf("api.RepairIssueAsks withdrew %d, restored %d, swept %d and left %d resolved (%v), want none", repair.Withdrawn, repair.Restored, repair.Swept, repair.LeftResolved, err)
	}
}
