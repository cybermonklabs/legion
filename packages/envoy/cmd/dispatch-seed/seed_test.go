package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/answerswindow"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/searchtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
	os.Exit(storetest.RunProcesses(0, 0, func(int) int { return testwait.Run(m) }, false))
}

func createSeedOutputFile(testName string, seedIndex int) (*os.File, error) {
	name := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' {
			return r
		}
		return '_'
	}, testName)
	return os.CreateTemp(os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"),
		fmt.Sprintf("dispatch-seed-%s-seed-%d-*.log", name, seedIndex))
}

func seedOutputFile(t *testing.T, seedIndex int) *os.File {
	t.Helper()
	file, err := createSeedOutputFile(t.Name(), seedIndex)
	if err != nil {
		t.Fatalf("create output file for %s seed %d: %v", t.Name(), seedIndex, err)
	}
	t.Logf("%s seed %d output: %s", t.Name(), seedIndex, file.Name())
	t.Cleanup(func() {
		if err := file.Close(); err != nil {
			t.Errorf("close output file for %s seed %d: %v", t.Name(), seedIndex, err)
		}
	})
	return file
}

func seedAtOnce(t *testing.T, scale float64, databases ...*store.Store) []*seedRun {
	t.Helper()
	runs := make([]*seedRun, len(databases))
	failures := make([]error, len(databases))
	outputs := make([]*os.File, len(databases))
	stores := make([]*store.Store, len(databases))
	for index, database := range databases {
		outputs[index], stores[index] = seedOutputFile(t, index+1), seedStoreOf(t, database)
	}
	var seeds sync.WaitGroup
	for index, database := range stores {
		seeds.Go(func() {
			started := time.Now()
			runs[index], failures[index] = seed(context.Background(), database, newSizes(scale), outputs[index])
			t.Logf("seed %d of %d at scale %v in %s", index+1, len(databases), scale,
				time.Since(started).Round(time.Millisecond))
		})
	}
	seeds.Wait()
	for index, failure := range failures {
		if failure != nil {
			t.Fatalf("seed %d of %d at scale %v: %v", index+1, len(databases), scale, failure)
		}
	}
	return runs
}

const testScale = 0.01

const pairScale = 0.001

const oldSchemaScale = 0.001

const dropBeforeSearchTable = `
	drop table search_items_bm25_terms, search_items_bm25_terms_fill;
	drop function search_items_bm25_terms_write, search_items_bm25_terms_of, search_items_bm25_min_bytes,
	              search_items_bm25_fieldnorm, search_items_bm25_fingerprint, search_items_bm25_config cascade;
	drop function search_items_queue_by_id, issues_search_items_queue, messages_search_items_queue,
	              document_search_items_queue, artifact_versions_search_items_queue cascade;
	drop table search_items_queue, search_items`

// TestSeedAtASmallScale owns both databases until the checks finish, so the
// seeds and the document service's cleanup do not share time with other tests
// in this shard. The pair is seeded concurrently and compared before either
// database is changed.
func TestSeedAtASmallScale(t *testing.T) {
	first, second := storetest.Open(t), storetest.Open(t)
	runs := seedAtOnce(t, pairScale, first, second)
	firstRun := runs[0]

	t.Run("issue_sessions equals main's group by over the seeded events", func(t *testing.T) {
		checkSeededPairs(t, first)
	})
	t.Run("two runs at one scale write the same rows", func(t *testing.T) {
		assertSameRowCounts(t, first, second)
		assertSameChecksums(t, first, second)
	})
	decisionsOK := t.Run("the first decisions-step tick leaves every seeded ask as the seed wrote it", func(t *testing.T) {
		assertTheFirstDecisionsStepTickLeavesEverySeededAskAsTheSeedWroteIt(t, second)
	})
	t.Run("the plan counts every kind the seed writes", func(t *testing.T) {
		assertPlanCountsEveryKindTheSeedWrites(t, first, pairScale)
	})
	t.Run("no row the seed wrote holds a time after its run", func(t *testing.T) {
		assertNoSeededTimeAfterTheRead(t, first)
	})
	t.Run("the seeded database owes no background work", func(t *testing.T) {
		assertNoOwedWork(t, first, staleExcerptCounts)
	})
	t.Run("every seeded issue's task count is stamped with its latest version and this build's rule", func(t *testing.T) {
		if !firstRun.taskProgressRules {
			t.Fatal("the run found no issue_task_progress_rules in the schema the head migrated")
		}
		var issues, drifted, stamped int
		if err := first.Pool.QueryRow(context.Background(), `
			select (select count(*) from issues),
			       (select count(*) from issues i where `+docs.TaskProgressDrift+`),
			       (select count(*) from issue_task_progress_rules where rule = $1)
		`, docs.TaskProgressRule).Scan(&issues, &drifted, &stamped); err != nil {
			t.Fatalf("count the seeded issues' task count drift: %v", err)
		}
		if drifted != 0 || stamped != issues {
			t.Errorf("%d of %d seeded issues' task counts are drift and %d are stamped by %q, want none drift and every one stamped",
				drifted, issues, stamped, docs.TaskProgressRule)
		}
	})
	t.Run("the search table holds one row of every searchable item", func(t *testing.T) {
		assertSearchTableHoldsEveryItem(t, first)
	})
	t.Run("the event counters match the seeded events", func(t *testing.T) {
		assertEventCountersMatch(t, first)
	})
	t.Run("every ask has the event its reader resolves", func(t *testing.T) {
		assertEveryAskHasItsOpeningEvent(t, first)
	})
	t.Run("every ask and every follower names its node, which states what its row holds", func(t *testing.T) {
		assertAsksNameTheirNodes(t, first)
	})
	t.Run("no closed issue holds an open ask, and no open issue a withdrawn one", func(t *testing.T) {
		assertNoClosedIssueHoldsAnOpenAsk(t, first)
	})
	t.Run("every arm of graph_edges holds rows", func(t *testing.T) {
		leaveAsksUnmarked(t, first)
		assertEveryGraphArmHoldsRows(t, first)
	})
	t.Run("every dependency edge is stored with the plan's kind", func(t *testing.T) {
		assertDependencyEdgesCarryThePlansKinds(t, first, firstRun)
	})
	t.Run("the store census reads no difference and every comment its author", func(t *testing.T) {
		assertStoreCensusAgrees(t, first)
	})
	t.Run("the rare word finds exactly the documents holding it", func(t *testing.T) {
		assertRareWordFindsItsDocuments(t, first, firstRun)
	})
	t.Run("every other owner's first window holds a vector, and no other window does", func(t *testing.T) {
		assertWindowVectors(t, first, firstRun)
	})
	t.Run("the answers read finds the seed's deliveries", func(t *testing.T) {
		assertAnswersReadFindsTheDeliveries(t, first, firstRun)
	})
	t.Run("every answer and decline names its ask after the ask's opening event", func(t *testing.T) {
		assertAnswersAndDeclinesNameTheirAsks(t, first)
	})
	t.Run("every issue's updates end in its row, and only an issue in backlog or icebox is re-ranked after its newest move", func(t *testing.T) {
		assertIssueUpdatesEndInTheRow(t, first)
	})
	t.Run("every project's default assignee is a person who has signed in", func(t *testing.T) {
		var unknown int
		if err := first.Pool.QueryRow(context.Background(), `
			select count(*) from projects p
			where not exists (select 1 from people person where person.email = p.default_assignee)
		`).Scan(&unknown); err != nil {
			t.Fatalf("count the projects whose default nobody has signed in as: %v", err)
		}
		if unknown != 0 {
			t.Fatalf("%d seeded projects default to a login no people row holds", unknown)
		}
	})
	t.Run("a second seed of a filled database is refused", func(t *testing.T) {
		err := refuseFilledDatabase(context.Background(), first)
		if err == nil {
			t.Fatal("seeding a filled database again was not refused")
		}
		if !strings.Contains(err.Error(), "projects rows") || !strings.Contains(err.Error(), "issues rows") {
			t.Fatalf("the refusal does not name what it found: %v", err)
		}
	})
	t.Run("the keyword fill reads the seeded log to its newest event", func(t *testing.T) {
		assertKeywordFillReadsTheLog(t, first)
	})
	t.Run("each seeded row carries its keys, so a reader under the row policies reads none of a private project hidden from them, and the key fill fills only the sessions the seeded events name and their titles", func(t *testing.T) {
		assertSeededRowsCarryTheirKeys(t, first)
	})
	if !decisionsOK {
		t.Fatal("the decisions step's first tick failed on the second database, and its restore may have written there, so the checks that read that database after it do not run")
	}
	t.Run("the settle step refuses an issue whose asks the repair would withdraw or restore", func(t *testing.T) {
		assertSettleRefusesAnAskTheRepairOwes(t, runs[1])
	})
	t.Run("the keyword fill stands at the newest seeded event with the rows a fill writes, and the settle step refuses it behind", func(t *testing.T) {
		assertKeywordFillCaughtUp(t, runs[1])
	})
	t.Run("the settle step refuses an ask that names no node", func(t *testing.T) {
		assertSettleRefusesAnAskWithNoNode(t, runs[1])
	})
}

func TestDocumentWindowCountSkipsDuplicateBlockIDs(t *testing.T) {
	document := drawnDocument{
		title: "Example",
		indexed: []indexedVersion{{number: 1, markdown: "# One\n# Two\n", blocks: []pmdoc.BlockOffset{
			{ID: "heading", Type: "heading", From: 0, To: 6},
			{ID: "heading", Type: "heading", From: 6, To: 12},
		}}},
	}
	if count := documentWindowCount(document); count != 1 {
		t.Errorf("document window count = %d, want 1 for two headings with the same id", count)
	}
}

func assertPlanCountsEveryKindTheSeedWrites(t *testing.T, database *store.Store, scale float64) {
	t.Helper()
	ctx := t.Context()
	planned, err := planSearch(ctx, newSizes(scale))
	if err != nil {
		t.Fatalf("plan the seed: %v", err)
	}

	rows, err := database.Pool.Query(ctx, `
		select 'issue' as kind, count(*) from issues i
		where issue_embedding_text(i.title, issue_embedding_spec(i.key)) ~ '[^[:space:]]'
		union all
		select kind, count(*) from embeddings
		where kind in `+refs.WindowKinds+` and text_snapshot ~ '[^[:space:]]'
		group by kind
	`)
	if err != nil {
		t.Fatalf("read seeded coverage counts: %v", err)
	}
	seeded := map[string]int{}
	var kind string
	var count int
	if _, err := pgx.ForEachRow(rows, []any{&kind, &count}, func() error {
		seeded[kind] = count
		return nil
	}); err != nil {
		t.Fatalf("read seeded coverage counts: %v", err)
	}
	for _, kind := range []string{"issue", "document_block", "comment_block", "message_block", "ask_part"} {
		if seeded[kind] == 0 {
			t.Errorf("the fixture wrote no searchable %s rows", kind)
		}
	}
	if !maps.Equal(planned.Kinds, seeded) {
		t.Errorf("planned counts = %v, seeded coverage counts = %v", planned.Kinds, seeded)
	}
}

func assertWindowVectors(t *testing.T, database *store.Store, run *seedRun) {
	t.Helper()
	taken := map[string]map[string]bool{}
	for _, windowed := range windowedKinds {
		count := windowed.count(run.plan)
		taken[windowed.kind] = make(map[string]bool, count)
		for index := range count {
			taken[windowed.kind][windowed.owner(run.plan, index)] = index%2 == 0
		}
	}

	rows, err := database.Pool.Query(context.Background(), `
		select kind, split_part(id, '#', 1), count(*), min(id),
		       coalesce(array_agg(id order by id) filter (where embedding is not null), '{}')
		  from embeddings
		 where kind in `+refs.WindowKinds+`
		 group by 1, 2`)
	if err != nil {
		t.Fatalf("read the windows of each owner: %v", err)
	}
	type tally struct{ windows, embedded, owners, takenOwners int }
	tallies := map[string]*tally{}
	var wrong []string
	var kind, owner, firstWindow string
	var windows int
	var embedded []string
	if _, err := pgx.ForEachRow(rows, []any{&kind, &owner, &windows, &firstWindow, &embedded}, func() error {
		counted := tallies[kind]
		if counted == nil {
			counted = &tally{}
			tallies[kind] = counted
		}
		counted.windows += windows
		counted.embedded += len(embedded)
		counted.owners++
		chosen, planned := taken[kind][owner]
		switch {
		case !planned:
			wrong = append(wrong, fmt.Sprintf("%s %s is no owner of the plan", kind, owner))
		case chosen && !slices.Equal(embedded, []string{firstWindow}):
			counted.takenOwners++
			wrong = append(wrong, fmt.Sprintf("%s %s holds vectors on %v, want on its first window %s alone",
				kind, owner, embedded, firstWindow))
		case chosen:
			counted.takenOwners++
		case len(embedded) > 0:
			wrong = append(wrong, fmt.Sprintf("%s %s is not one the rule takes and holds vectors on %v", kind, owner, embedded))
		}
		return nil
	}); err != nil {
		t.Fatalf("read the windows of each owner: %v", err)
	}
	if len(wrong) > 0 {
		t.Errorf("%d owners' windows break the rule, the first few: %v", len(wrong), wrong[:min(5, len(wrong))])
	}
	for _, windowed := range windowedKinds {
		kind := windowed.kind
		counted := tallies[kind]
		if counted == nil || counted.embedded == 0 {
			t.Errorf("no %s window holds a vector, so meaning search's %s arm reads nothing on a seeded database", kind, kind)
			continue
		}
		t.Logf("%s: %d of %d window rows hold a vector, over %d owners: the %d of them the rule takes of the plan's %d",
			kind, counted.embedded, counted.windows, counted.owners, counted.takenOwners, len(taken[kind]))
	}
}

const seededPairs = `
	with stored as (select issue_key, session_id, first_at from issue_sessions),
	     logged as (select issue_key, actor->>'id' as session_id, min(created_at) as first_at
	                  from events
	                 where issue_key is not null and actor->>'kind' = 'session' and actor->>'id' is not null
	                 group by 1, 2)
	select (select count(*) from logged), (select count(*) from stored),
	       (select count(*) from (select * from stored except all select * from logged) extra),
	       (select count(*) from (select * from logged except all select * from stored) missing)`

func checkSeededPairs(t testing.TB, database *store.Store) {
	t.Helper()
	var logged, stored, extra, missing int
	if err := database.Pool.QueryRow(context.Background(), seededPairs).Scan(&logged, &stored, &extra, &missing); err != nil {
		t.Fatalf("read the seeded pairs: %v", err)
	}
	if stored == 0 {
		t.Errorf("issue_sessions holds no pair after the seed, of the %d main's group by reads from its events", logged)
	}
	if extra+missing > 0 {
		t.Errorf("issue_sessions differs from main's group by over the seeded events: it holds %d rows the group by does not, and lacks %d of the group by's %d",
			extra, missing, logged)
	}
	t.Logf("issue_sessions holds %d pairs; main's group by over the seeded events reads %d", stored, logged)
}

// TestSeedPopulatesIssueSessionsThroughTheTrigger calls the seed's own event writer
// (seedRun.writeEvents: its plan of the log, its COPY into events and the commit of each batch) on
// a small fixture (writeFixtureEvents), on a fresh database migrated to this head on an empty log
// (storetest.Open, the state Seed's own migration of an empty database leaves). The COPY writes
// every (issue, session) pair through 20261204124951's insert trigger, which fires at the batch's
// commit. The writer is held to issue_sessions equalling main's group by over events, with more
// than 0 pairs (checkSeededPairs).
//
// The fixture is one project, one issue, two sessions and six events. Six is the most events whose
// document share (artifactEventShare, 16%) rounds to none: the fixture holds no document, and
// writeEvents refuses a plan that holds fewer rows than its budget. The issue takes the first four
// events and the project the last two (eventBudgets). The sessions write turns 0 to 2 of every
// five (eventTurns, fillerActor): on the issue, the first session writes the events at positions 0
// and 2 and the second the one at 1, so the issue holds two pairs, and the first session's is at
// its earlier event's time, which the group by's first_at holds the trigger to. The session event
// at position 5 is the project's and names no pair.
//
// The seed's other writers of events, the asks' opening events (writeAsks) and the deliveries
// (writeDeliveries), are held to the same check over a whole seed in TestSeedAtASmallScale.
//
// Control: a second database, written by the same fixture with events_issue_sessions_inserted
// disabled, holds no pair, and the check must fail it.
func TestSeedPopulatesIssueSessionsThroughTheTrigger(t *testing.T) {
	t.Parallel()
	seeded, control := storetest.Open(t), storetest.Open(t)
	if _, err := control.Pool.Exec(context.Background(),
		`alter table events disable trigger events_issue_sessions_inserted`); err != nil {
		t.Fatalf("disable events_issue_sessions_inserted on the control's database: %v", err)
	}
	writeFixtureEvents(t, "the seeded database", seeded)
	writeFixtureEvents(t, "the control's database", control)
	checkSeededPairs(t, seeded)
	explaintest.RequireControlFails(t, "a seed with events_issue_sessions_inserted disabled", "the control",
		"a seed whose COPY writes the pairs through the trigger from one that writes none", nil,
		func(tb testing.TB) { checkSeededPairs(tb, control) })
}

func writeFixtureEvents(t *testing.T, what string, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	const project, issue = "SEED1", "SEED1-1"
	if _, err := database.Pool.Exec(ctx,
		`insert into projects (key, name, default_assignee) values ($1, 'Seed events', $2)`,
		project, seedAuthor.ID); err != nil {
		t.Fatalf("create the project on %s: %v", what, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, $2, 1, 'The seed''s events', $3::jsonb, 'n')
	`, issue, project, seedActor); err != nil {
		t.Fatalf("create the issue on %s: %v", what, err)
	}
	fixture := sizes{Events: 6, Sessions: 2}
	plan := &seedPlan{
		sizes:    fixture,
		projects: []projectPlan{{Key: project}},
		issues:   []issuePlan{{Key: issue, Project: 0, Status: model.IssueStatusTriage}},
	}
	plan.planSessions()
	run := &seedRun{database: database, sizes: fixture, out: io.Discard, plan: plan, legion: newLegionPlan(fixture)}
	if err := run.writeEvents(ctx); err != nil {
		t.Fatalf("write the fixture's events on %s: %v", what, err)
	}
}

// TestSeedBuildsTermStatisticsOnMainsSchema seeds the shape the measurement protocol's "before"
// side seeds: a database migrated from a checkout of the release before this change, filled by
// this tool with --no-migrate. Its search_term_totals carries no snapshot column (migration
// 20261101182515) and the build of this release reads one, so without the step choosing its
// build by the schema every project fails and the seed reports a data set whose term statistics
// were never built.
//
// The two columns are dropped from a database migrated to the head rather than the schema being
// migrated from that release, because a test process has no checkout of it to migrate from.
// Dropping them leaves search_term_totals the shape migration 0139 gave it, which is the shape
// the step reads the catalogue for; the rest of that release's schema is older still, and the
// step's build reads nothing of it that this head does not also have.
func TestSeedBuildsTermStatisticsOnMainsSchema(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx,
		`alter table search_term_totals drop column snapshot, drop column snapshot_at`); err != nil {
		t.Fatalf("drop the snapshot columns 20261101182515 added: %v", err)
	}
	run := seedAtOnce(t, oldSchemaScale, database)[0]

	var built int
	if err := database.Pool.QueryRow(ctx, `select count(*) from search_term_totals`).Scan(&built); err != nil {
		t.Fatalf("count the totals rows: %v", err)
	}
	if built != len(run.plan.projects) {
		t.Fatalf("the term statistics were built for %d projects, not %d", built, len(run.plan.projects))
	}
	var unbuilt int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from projects p
		where not exists (select 1 from search_term_totals t
		                   where t.project_key = p.key and t.items > 0 and t.refreshed_at is not null)
		   or not exists (select 1 from search_term_stats s where s.project_key = p.key)
	`).Scan(&unbuilt); err != nil {
		t.Fatalf("count the projects whose statistics were not built: %v", err)
	}
	if unbuilt != 0 {
		t.Fatalf("%d of %d projects hold no counted items or no lexemes", unbuilt, len(run.plan.projects))
	}
}

// TestSeedCommentsOnTheSchemaBeforeAnswers seeds a database whose comments carry no answers
// column, the schema 20261105014808's rollback leaves. That rollback restates graph_edges with
// seven columns, which `create or replace view` cannot do over the eighth, dependency_kind, that
// 20261222162113 adds, so that later migration's rollback runs first and gives the view its seven
// columns back.
func TestSeedCommentsOnTheSchemaBeforeAnswers(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for _, rollback := range []string{
		"20261222162113_component_depends_kind.down.sql",
		"20261105014808_comments_answers.down.sql",
	} {
		text, err := os.ReadFile("../../internal/dispatch/store/migrations/" + rollback)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := database.Pool.Exec(context.Background(), string(text)); err != nil {
			t.Fatalf("restore the schema before comment answers, %s: %v", rollback, err)
		}
	}
	seedAtOnce(t, oldSchemaScale, database)
	var replies int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from comments where reply_to is not null`).Scan(&replies); err != nil {
		t.Fatal(err)
	}
	if replies == 0 {
		t.Fatal("the old schema holds no comment replies")
	}
}

// TestSeedOnTheSchemaBeforeDependencyKinds seeds a database whose component_depends has no kind
// column, the schema of a release before 20261222162113, which the measurement protocol seeds
// with --no-migrate (Seed): the writer asks the catalogue for the column
// (seedRun.hasColumn), writes each edge with its three columns, and the seed runs to its
// end. As TestSeedCommentsOnTheSchemaBeforeAnswers does, the test runs that migration's rollback
// on a database migrated to the head, since a test process has no checkout of that release to
// migrate from.
func TestSeedOnTheSchemaBeforeDependencyKinds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	rollback, err := os.ReadFile("../../internal/dispatch/store/migrations/20261222162113_component_depends_kind.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, string(rollback)); err != nil {
		t.Fatalf("restore the schema before dependency kinds: %v", err)
	}
	run := seedAtOnce(t, oldSchemaScale, database)[0]
	kinds, err := run.hasColumn(ctx, "component_depends", "kind")
	if err != nil {
		t.Fatal(err)
	}
	if kinds {
		t.Fatal("component_depends carries kind after the rollback, so this seed ran on the head's schema")
	}
	if got, want := storedEdges(t, database, false), plannedEdges(run.plan, false); !slices.Equal(got, want) {
		t.Fatalf("component_depends holds %v\nthe plan's edges are %v", got, want)
	}
}

func plannedEdges(plan *seedPlan, withKind bool) []string {
	var edges []string
	for _, component := range plan.components {
		if component.Depends.ID == "" {
			continue
		}
		edge := plan.projects[component.Project].Key + "/" + component.ID + "->" + component.Depends.ID
		if withKind {
			edge += " " + string(component.Depends.Kind)
		}
		edges = append(edges, edge)
	}
	slices.Sort(edges)
	return edges
}

func storedEdges(t *testing.T, database *store.Store, withKind bool) []string {
	t.Helper()
	kind := ""
	if withKind {
		kind = ` || ' ' || coalesce(kind, 'null')`
	}
	rows, err := database.Pool.Query(context.Background(),
		`select project_key || '/' || from_id || '->' || to_id`+kind+` from component_depends`)
	if err != nil {
		t.Fatalf("read component_depends: %v", err)
	}
	edges, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read component_depends: %v", err)
	}
	slices.Sort(edges)
	return edges
}

func assertDependencyEdgesCarryThePlansKinds(t *testing.T, database *store.Store, run *seedRun) {
	t.Helper()
	want := plannedEdges(run.plan, true)
	if got := storedEdges(t, database, true); !slices.Equal(got, want) {
		t.Fatalf("component_depends holds %v\nthe plan's edges are %v", got, want)
	}
	planned := map[notes.DependencyKind]int{}
	for _, component := range run.plan.components {
		if component.Depends.ID != "" {
			planned[component.Depends.Kind]++
		}
	}
	if planned[notes.Build] == 0 || planned[notes.Runtime] == 0 {
		t.Fatalf("the plan's edges are %d build and %d runtime, want at least one of each", planned[notes.Build], planned[notes.Runtime])
	}
}

// TestSeedOnTheSchemaBeforeTheSearchTable seeds a database whose schema has no search table, the
// schema of a release before 20261201082431 and 20261201082432, which the measurement protocol
// seeds with --no-migrate (Seed). The run reads the catalogue for the search table's queue before
// it writes anything (seedRun.searchItems), finds none, so the step that drains that queue finds
// nothing owed, and the seed runs to its end. As TestSeedBuildsTermStatisticsOnMainsSchema does,
// the test drops what those migrations made from a database migrated to the head
// (dropBeforeSearchTable).
//
// Negative control: with settleOwedWork draining and counting the queue whatever the schema
// holds, the seed fails on the search_items_queue the database does not hold.
func TestSeedOnTheSchemaBeforeTheSearchTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, dropBeforeSearchTable); err != nil {
		t.Fatalf("drop what 20261201082431, 20261201082432, 20261213152844 and 20261224203453 made: %v", err)
	}
	seedAtOnce(t, oldSchemaScale, database)
	var issues int
	if err := database.Pool.QueryRow(ctx, `select count(*) from issues`).Scan(&issues); err != nil {
		t.Fatalf("count the seeded issues: %v", err)
	}
	if issues == 0 {
		t.Fatal("the seed wrote no issue on the schema before the search table")
	}
}

func TestSeedOnTheSchemaBeforeTheVersionForm(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.OpenBeforeVersionForm(t)
	requireBeforeTheVersionForm(t, database, "before the seed")
	var stdout, stderr bytes.Buffer
	if status := run(ctx, []string{"--database-url", databaseURLOf(t, database), "--scale", fmt.Sprint(oldSchemaScale), "--no-migrate"},
		&stdout, &stderr); status != 0 {
		t.Fatalf("dispatch-seed --no-migrate answered %d: %s", status, stderr.String())
	}
	requireBeforeTheVersionForm(t, database, "after the seed")
	assertNoOwedWork(t, database, staleExcerptCounts)

	report := stdout.String()
	if settled := "\n  search items queue rows "; !strings.Contains(report, settled) {
		t.Errorf("the report holds no line %q, so the seed did not settle that pass:\n%s", strings.TrimSpace(settled), report)
	}
	_, counted, found := strings.Cut(report, "\nrow counts\n")
	counted, _, ended := strings.Cut(counted, "\ndistributions\n")
	if !found || !ended || !strings.Contains(report, "\ndatabase size ") {
		t.Fatalf("the report holds no whole row counts section and no closing database size line:\n%s", report)
	}
	reported := map[string]string{}
	for _, line := range reportCountLine.FindAllStringSubmatch(counted, -1) {
		reported[line[1]] = line[2]
	}
	held, err := rowCountsOf(database)
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range reportTables {
		if want := fmt.Sprint(held[table]); reported[table] != want {
			t.Errorf("the report counts %q rows of %s, which holds %s", reported[table], table, want)
		}
	}
	if held["artifact_versions"] == 0 || held["document_blocks"] == 0 || held["search_items"] == 0 {
		t.Errorf("the seed wrote %d document versions, %d document blocks and %d search table rows, want each above 0",
			held["artifact_versions"], held["document_blocks"], held["search_items"])
	}
}

var reportCountLine = regexp.MustCompile(`(?m)^  (\S+) +(\d+)$`)

func requireBeforeTheVersionForm(t *testing.T, database *store.Store, when string) {
	t.Helper()
	var recorded, tables, functions, replaced int
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from schema_migrations where version = any($1)),
		       (select count(*) from information_schema.tables
		         where table_schema = 'public' and table_name in ('artifact_version_forms', 'server_process_version_forms')),
		       (select count(*) from pg_proc where proname in ('artifact_version_text', 'artifact_version_search')),
		       (select count(*) from pg_proc
		         where proname in ('artifact_version_text_sha256', 'artifact_versions_search', 'artifact_versions_issues_search')
		           and (prosrc like '%text_form%' or prosrc like '%artifact_version_forms%' or prosrc like '%old.search%'))`,
		storetest.VersionFormMigrations).Scan(&recorded, &tables, &functions, &replaced); err != nil {
		t.Fatalf("%s: read the schema: %v", when, err)
	}
	if recorded != 0 || tables != 0 || functions != 0 || replaced != 0 {
		t.Fatalf("%s: schema_migrations records %d of the version form's migrations %v, and the database holds %d of the version form's tables, %d of its functions and %d trigger function(s) as its migrations replace them; want none",
			when, recorded, storetest.VersionFormMigrations, tables, functions, replaced)
	}
}

// TestSeedWithoutMigratingBuildsNoSearchIndex holds Seed with Migrate false, as --no-migrate runs
// it, to building none of the search indexes a server's boot builds (store.BuildSearchIndexes):
// the measurement protocol seeds that way a database another commit migrated, whose schema may
// carry no search_items, or carry it with none of this release's indexes. Each row is such a
// database, made from one migrated to the head as TestSeedOnTheSchemaBeforeTheSearchTable makes
// its own: with no search table, Seed seeds it to its end; with the search table and its indexes
// dropped, Seed seeds it and leaves no search index on it, so the baseline holds only what its own
// commit built.
//
// Negative control: with the build run whatever Migrate says, the first row fails reading
// search_items' indexes on a database that has no such table (SQLSTATE 42P01), and the second
// finds every search index the seed built.
func TestSeedWithoutMigratingBuildsNoSearchIndex(t *testing.T) {
	t.Parallel()
	names := make([]string, 0, len(store.SearchIndexes()))
	for _, index := range store.SearchIndexes() {
		names = append(names, index.Name)
	}
	for _, row := range []struct {
		name string
		drop string
	}{
		{"the schema before the search table", dropBeforeSearchTable},
		{"the search table with none of its indexes", "drop index " + strings.Join(names, ", ")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			if _, err := database.Pool.Exec(ctx, row.drop); err != nil {
				t.Fatalf("make the schema: %v", err)
			}
			if err := Seed(ctx, Options{DatabaseURL: databaseURLOf(t, database), Sizes: newSizes(oldSchemaScale), Out: io.Discard}); err != nil {
				t.Fatalf("Seed without migrating: %v", err)
			}
			var issues int
			var built []string
			if err := database.Pool.QueryRow(ctx, `
				select (select count(*) from issues),
				       coalesce((select array_agg(indexname order by indexname) from pg_indexes where indexname = any($1)), '{}')
			`, names).Scan(&issues, &built); err != nil {
				t.Fatalf("count the seeded issues and the search indexes: %v", err)
			}
			if issues == 0 {
				t.Error("Seed wrote no issue")
			}
			if len(built) != 0 {
				t.Errorf("Seed without migrating left the search indexes %q; want none", built)
			}
		})
	}
}

// TestSeedOnTheSchemaBeforeTheExcerptFreshnessTable seeds a database whose schema has no
// reference_excerpt_freshness, the schema of a release before 20261204150510, which the
// measurement protocol seeds with --no-migrate (Seed). The seed reads the catalogue for the table
// (seedRun.excerptFreshness), finds none, records each document's excerpts with that release's
// statement (recordExcerptsBeforeFreshness) and counts its stale mentions by that release's rule
// (staleExcerptCountsBeforeFreshness), and runs to its end owing nothing. As
// TestSeedOnTheSchemaBeforeTheSearchTable does, the test drops what that migration made from a
// database migrated to the head, since a test process has no checkout of that release to migrate
// from: the one table, which no trigger, view or function names. It leaves reference_excerpt_owed
// (20261205112557), which that schema does not carry either: the seed takes that release's
// statement wherever reference_excerpt_freshness is missing, whatever else the schema carries,
// since both later statements name that table (writeDocument).
//
// Negative control: with writeDocument queuing refs.QueueRecordExcerpts whatever the schema holds,
// the seed fails on the reference_excerpt_freshness the database does not hold.
func TestSeedOnTheSchemaBeforeTheExcerptFreshnessTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `
		drop trigger zz_row_security_propagate on artifacts;
		drop table reference_excerpt_freshness`); err != nil {
		t.Fatalf("drop what 20261204150510 made: %v", err)
	}
	seedAtOnce(t, oldSchemaScale, database)
	var issues, recorded int
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from issues),
		       (select count(*) from refs where from_kind = 'artifact' and excerpt_version is not null)
	`).Scan(&issues, &recorded); err != nil {
		t.Fatalf("count the seeded issues and recorded mentions: %v", err)
	}
	if issues == 0 {
		t.Fatal("the seed wrote no issue on the schema before the excerpt freshness table")
	}
	if recorded == 0 {
		t.Fatal("the seed recorded no mention's excerpt on the schema before the excerpt freshness table")
	}
	assertNoOwedWork(t, database, staleExcerptCountsBeforeFreshness)
}

// TestSeedOnTheSchemaBeforeTheExcerptOwedTable seeds a database whose schema carries
// reference_excerpt_freshness and no reference_excerpt_owed, the schema of the releases from
// 20261204150510 through the one before 20261205112557 (INFRA-7790's, merged as c586f74a), which
// the measurement protocol seeds with --no-migrate (Seed). The seed reads the catalogue for the
// table (seedRun.excerptOwed), finds none, records each document's excerpts with that release's
// statement (recordExcerptsBeforeOwed), which writes the freshness and names no owed row, counts
// its stale mentions by the rule of a schema with the freshness table (staleExcerptCounts, which
// reads no owed row), and runs to its end owing nothing, with the freshness of every document
// holding a mention at that document's latest version. As
// TestSeedOnTheSchemaBeforeTheExcerptFreshnessTable does, the test drops what that migration made
// from a database migrated to the head, since a test process has no checkout of that release to
// migrate from: the two tables, which no trigger, view or function names.
//
// Negative control: with writeDocument queuing refs.QueueRecordExcerpts wherever the schema carries
// reference_excerpt_freshness, the seed fails on the reference_excerpt_owed the database does not
// hold.
func TestSeedOnTheSchemaBeforeTheExcerptOwedTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `
		drop trigger zz_row_security_propagate on artifacts;
		drop table reference_excerpt_owed;
		drop table server_process_excerpts_owed_by_document`); err != nil {
		t.Fatalf("drop what 20261205112557 made: %v", err)
	}
	seedAtOnce(t, oldSchemaScale, database)
	var issues, recorded, behind int
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from issues),
		       (select count(*) from refs where from_kind = 'artifact' and excerpt_version is not null),
		       (select count(*) from artifacts a
		         where exists (select 1 from refs r where r.from_kind = 'artifact' and r.from_id = a.id::text)
		           and (select f.version from reference_excerpt_freshness f where f.artifact_id = a.id)
		               is distinct from (select max(v.number) from artifact_versions v where v.artifact_id = a.id))
	`).Scan(&issues, &recorded, &behind); err != nil {
		t.Fatalf("count the seeded issues, recorded mentions and documents whose freshness is not their latest version: %v", err)
	}
	if issues == 0 {
		t.Fatal("the seed wrote no issue on the schema before the excerpt owed table")
	}
	if recorded == 0 {
		t.Fatal("the seed recorded no mention's excerpt on the schema before the excerpt owed table")
	}
	if behind != 0 {
		t.Errorf("%d documents holding a mention have no reference_excerpt_freshness row at their latest version, want 0", behind)
	}
	assertNoOwedWork(t, database, staleExcerptCounts)
}

// TestSeedOnTheSchemaBeforeTheTaskProgressRulesTable seeds a database whose schema has no
// issue_task_progress_rules, the schema of a release before 20261209152803, which the measurement
// protocol seeds with --no-migrate (Seed). The seed reads the catalogue for the table once
// (seedRun.taskProgressRules), finds none, and records each primary document's count with the
// statement of the releases before it (recordTaskProgressBeforeRules): the count the server's
// reader takes of the document's latest version, written to the three count columns alone at that
// version, so a server of that release counts no seeded issue again; and the run ends owing
// nothing. As TestSeedOnTheSchemaBeforeTheExcerptOwedTable does, the test drops what that
// migration made from a database migrated to the head, since a test process has no checkout of
// that release to migrate from: the one table, and what the later migrations made that reads it,
// task_progress_owed (20261222175304), its owing function (20261222175306) and that function's two
// triggers (20261222175307, 20261222175308), which a schema of that release has none of.
//
// Negative control: with writeDocument recording through docs.RecordTaskProgress whatever
// the schema holds, the seed fails on the issue_task_progress_rules the database does not hold.
func TestSeedOnTheSchemaBeforeTheTaskProgressRulesTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `
		drop trigger task_progress_owe_versions on artifact_versions;
		drop trigger task_progress_owe_issues on issues;
		drop function task_progress_owe();
		drop table task_progress_owed;
		drop table issue_task_progress_rules`); err != nil {
		t.Fatalf("drop what 20261209152803 and the migrations that read its table made: %v", err)
	}
	runs := seedAtOnce(t, oldSchemaScale, database)
	if runs[0].taskProgressRules {
		t.Fatal("the run found issue_task_progress_rules in a schema that holds none")
	}
	var issues, behind int
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from issues),
		       (select count(*) from issues i
		         where i.tasks_version is distinct from (
		           select coalesce(max(v.number), 0)
		           from artifacts a join artifact_versions v on v.artifact_id = a.id
		           where a.issue_key = i.key and a.is_primary))
	`).Scan(&issues, &behind); err != nil {
		t.Fatalf("count the seeded issues and the counts behind their spec's latest version: %v", err)
	}
	if issues == 0 {
		t.Fatal("the seed wrote no issue on the schema before the task progress rules table")
	}
	if behind != 0 {
		t.Errorf("%d of %d seeded issues hold no count of their spec's latest version, want 0", behind, issues)
	}
	assertNoOwedWork(t, database, staleExcerptCounts)
}

func TestSeedReplyPlansInheritTheirOwnersAndAskThreads(t *testing.T) {
	t.Parallel()
	s := newSizes(testScale)
	plan := newPlan(s, newLegionPlan(s))
	var issueBlocks, projectBlocks int
	for index, ask := range plan.asks {
		if ask.BlockDoc < 0 {
			continue
		}
		wantIssue := plan.documents[ask.BlockDoc].Issue
		wantDocument := -1
		if wantIssue < 0 {
			wantDocument = ask.BlockDoc
			projectBlocks++
		} else {
			issueBlocks++
		}
		if ask.Issue != wantIssue || ask.Document != wantDocument {
			t.Errorf("ask %d on block document %d has owner (%d,%d), want (%d,%d)",
				index, ask.BlockDoc, ask.Issue, ask.Document, wantIssue, wantDocument)
		}
	}
	if issueBlocks == 0 || projectBlocks == 0 {
		t.Errorf("block asks: issue-owned=%d project-owned=%d, want both", issueBlocks, projectBlocks)
	}
	for index, comment := range plan.comments {
		parent := comment.ReplyTo
		if comment.RepliesTo >= 0 {
			parent = comment.RepliesTo
		}
		if parent >= 0 {
			owner := plan.comments[parent]
			if comment.Issue != owner.Issue || comment.Document != owner.Document || comment.Ask != owner.Ask {
				t.Errorf("comment %d replies to %d but owner/thread (%d,%d,%d) differs from (%d,%d,%d)",
					index, parent, comment.Issue, comment.Document, comment.Ask, owner.Issue, owner.Document, owner.Ask)
			}
		}
		if comment.Ask >= 0 {
			ask := plan.asks[comment.Ask]
			if comment.Issue != ask.Issue || comment.Document != ask.Document {
				t.Errorf("comment %d answers ask %d but its owner (%d,%d) differs from (%d,%d)",
					index, comment.Ask, comment.Issue, comment.Document, ask.Issue, ask.Document)
			}
		}
	}
}

// TestSeedRefusesAFilledDatabaseWithoutMigratingIt holds the seed to refusing a database that
// already holds rows before it has written anything to it, its migrations included. A
// --database-url that names a database in use by mistake is the case the order decides: applying
// this release's migrations to somebody else's database is not something the refusal that follows
// takes back.
//
// Each case reads schema_migrations before and after, whole and in order. A database with no
// Dispatch schema carries no such table, so "it did not change" is "it is still not there": a
// migrate-first run creates schema_migrations before it applies anything (store.prepareVersionTable),
// so it shows there whichever migration it then fails on.
func TestSeedRefusesAFilledDatabaseWithoutMigratingIt(t *testing.T) {
	t.Parallel()
	t.Run("a database that is not Dispatch's", func(t *testing.T) {
		ctx := context.Background()
		database := storetest.Open(t)
		for _, statement := range []string{
			`drop schema public cascade`,
			`create schema public`,
			`create table projects (key text primary key, owner text not null)`,
			`insert into projects (key, owner) values ('ledger', 'somebody else')`,
		} {
			if _, err := database.Pool.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		if before := migrationVersionsOf(t, database); before != nil {
			t.Fatalf("the database carries schema_migrations %v before the seed was pointed at it", before)
		}

		err := Seed(ctx, Options{DatabaseURL: databaseURLOf(t, database), Sizes: newSizes(testScale),
			Migrate: true, Out: io.Discard})
		assertFilledDatabaseRefusal(t, err, "1 projects rows")

		if after := migrationVersionsOf(t, database); after != nil {
			t.Errorf("the seed migrated the database it refused: schema_migrations holds %v", after)
		}
		var dispatchTable bool
		if err := database.Pool.QueryRow(ctx, `select to_regclass('issues') is not null`).Scan(&dispatchTable); err != nil {
			t.Fatalf("look for the issues table: %v", err)
		}
		if dispatchTable {
			t.Error("the seed created Dispatch's issues table in the database it refused")
		}
	})

	t.Run("a Dispatch database that already holds rows", func(t *testing.T) {
		ctx := context.Background()
		database := storetest.Open(t)
		if _, err := database.Pool.Exec(ctx, `
			insert into projects (key, name, default_assignee, next_number, created_at, last_seq)
			values ('INUSE', 'a database in use', 'seed@dispatch.invalid', 1, now(), 0)
		`); err != nil {
			t.Fatalf("fill the database: %v", err)
		}
		before := migrationVersionsOf(t, database)
		if len(before) == 0 {
			t.Fatal("the test database records no migration, so its before and after compare nothing")
		}

		err := Seed(ctx, Options{DatabaseURL: databaseURLOf(t, database), Sizes: newSizes(testScale),
			Migrate: true, Out: io.Discard})
		assertFilledDatabaseRefusal(t, err, "1 projects rows")

		if after := migrationVersionsOf(t, database); !slices.Equal(after, before) {
			t.Errorf("schema_migrations holds %v after the refusal and held %v before it", after, before)
		}
	})

	t.Run("an empty database and an empty schema both pass", func(t *testing.T) {
		ctx := context.Background()
		database := storetest.Open(t)
		if err := refuseFilledDatabase(ctx, database); err != nil {
			t.Errorf("a migrated database holding no row was refused: %v", err)
		}
		for _, statement := range []string{`drop schema public cascade`, `create schema public`} {
			if _, err := database.Pool.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		if err := refuseFilledDatabase(ctx, database); err != nil {
			t.Errorf("a database carrying no table at all was refused: %v", err)
		}
	})
}

func seedStoreOf(t *testing.T, database *store.Store) *store.Store {
	t.Helper()
	opened, err := openSeedStore(context.Background(), databaseURLOf(t, database))
	if err != nil {
		t.Fatalf("open the store the way the seed does: %v", err)
	}
	t.Cleanup(opened.Pool.Close)
	return opened
}

func databaseURLOf(t *testing.T, database *store.Store) string {
	t.Helper()
	return database.Pool.Config().ConnString()
}

func migrationVersionsOf(t *testing.T, database *store.Store) []int {
	t.Helper()
	ctx := context.Background()
	var present bool
	if err := database.Pool.QueryRow(ctx, `select to_regclass('schema_migrations') is not null`).Scan(&present); err != nil {
		t.Fatalf("look for schema_migrations: %v", err)
	}
	if !present {
		return nil
	}
	rows, err := database.Pool.Query(ctx, `select version from schema_migrations order by version`)
	if err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	versions, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	return versions
}

func assertFilledDatabaseRefusal(t *testing.T, err error, counted string) {
	t.Helper()
	if err == nil {
		t.Error("the seed accepted a database that already holds rows")
		return
	}
	for _, want := range []string{"the database already holds data", counted} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not name %q: %v", want, err)
		}
	}
}

func readBothAtOnce[T any](t *testing.T, first, second *store.Store, read func(*store.Store) (T, error)) (T, T) {
	t.Helper()
	var firstValue, secondValue T
	var firstErr, secondErr error
	var reads sync.WaitGroup
	reads.Go(func() { firstValue, firstErr = read(first) })
	reads.Go(func() { secondValue, secondErr = read(second) })
	reads.Wait()
	if firstErr != nil {
		t.Errorf("the first run's database: %v", firstErr)
	}
	if secondErr != nil {
		t.Errorf("the second run's database: %v", secondErr)
	}
	if firstErr != nil || secondErr != nil {
		t.FailNow()
	}
	return firstValue, secondValue
}

func assertSameRowCounts(t *testing.T, first, second *store.Store) {
	t.Helper()
	firstCounts, secondCounts := readBothAtOnce(t, first, second, rowCountsOf)
	for table, count := range firstCounts {
		if other := secondCounts[table]; other != count {
			t.Errorf("%s holds %d rows in the first run and %d in the second", table, count, other)
		}
	}
	for table := range secondCounts {
		if _, held := firstCounts[table]; !held {
			t.Errorf("%s is in the second run's database and not the first's", table)
		}
	}
}

const readsAtOnce = 8

func rowCountsOf(database *store.Store) (map[string]int, error) {
	ctx := context.Background()
	rows, err := database.Pool.Query(ctx, `
		select table_name from information_schema.tables
		where table_schema = 'public' and table_type = 'BASE TABLE' order by table_name
	`)
	if err != nil {
		return nil, fmt.Errorf("list the tables: %w", err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list the tables: %w", err)
	}
	counted := make([]int, len(tables))
	counting, ctx := errgroup.WithContext(ctx)
	counting.SetLimit(readsAtOnce)
	for index, table := range tables {
		counting.Go(func() error {
			query := `select count(*) from ` + pgx.Identifier{table}.Sanitize()
			if err := database.Pool.QueryRow(ctx, query).Scan(&counted[index]); err != nil {
				return fmt.Errorf("count %s: %w", table, err)
			}
			return nil
		})
	}
	if err := counting.Wait(); err != nil {
		return nil, err
	}
	counts := make(map[string]int, len(tables))
	for index, table := range tables {
		counts[table] = counted[index]
	}
	return counts, nil
}

var checksums = []struct {
	table   string
	columns string
}{
	{"projects", `key, name, default_repo, next_number, created_at, last_seq`},
	{"issues", `key, project_key, number, title, status, parent_key, created_at, updated_at,
		closed_at, rank, repo, priority, last_seq, tasks_done, tasks_total, tasks_version,
		md5(search::text), title_lexemes::text`},
	{"issue_links", `issue_key, kind, target_key, created_at`},
	{"issue_components", `issue_key, mode, reason, created_at, updated_at`},
	{"issue_component_members", `issue_key, project_key, component_id`},
	{"priority_nodes", `kind, id, supertag, visibility, state, attributes::text, made_at, made_by::text, source_event`},
	{"priority_tuples", `seq, from_kind, from_id, kind, to_kind, to_id, at, who::text, source_event, asserted`},
	{"components", `project_key, id, title, prose, parent, snapshot_id, source_id`},
	{"component_depends", `project_key, from_id, to_id`},
	{"artifacts", `id::text, issue_key, project_key, slug, name, kind, is_primary, created_at, ref_key, last_seq`},
	{"artifact_versions", `artifact_id::text, number, md5(markdown), named, created_at, md5(search::text)`},
	{"artifact_version_forms", `version_id::text, text_form, delta_base, md5(delta::text), text_sha256, text_length, schema_version`},
	{"document_blocks", `artifact_id::text, block_id, node_id, type, text_sha256, md5(excerpt), changed_version, changed_at`},
	{"document_block_texts", `artifact_id::text, block_id, version, md5(text)`},
	{"document_block_versions", `artifact_id::text, version`},
	{"document_indexed_versions", `artifact_id::text, version`},
	{"asks", `id::text, issue_key, artifact_id::text, md5(question), options::text, state, answer::text,
		resolution::text, anchor::text, created_at, block_id, block_artifact_id::text, written_version,
		md5(search::text)`},
	{"ask_followers", `ask_id::text, session_id, since`},
	{"ask_blocks", `ask_id::text, block_id, node_id, position, type, text_sha256, md5(excerpt),
		made_at, made_by::text, changed_revision, changed_at, removed_at`},
	{"ask_block_texts", `ask_id::text, block_id, revision, md5(text)`},
	{"ask_block_state", `ask_id::text, revision, next_block, body_sha256, owed_at`},
	{"ask_block_refs", `ask_id::text, block_id, from_node, to_kind, to_id, kind, created_at`},
	{"comments", `id::text, issue_key, artifact_id::text, md5(body), anchor::text, reply_to::text, answers::text, resolved,
		created_at, ask_id::text, replies_to_block, edited_at, written_version, md5(search::text)`},
	{"comment_blocks", `comment_id::text, block_id, node_id, position, type, text_sha256, md5(excerpt),
		made_at, changed_revision, changed_at, removed_at`},
	{"comment_block_texts", `comment_id::text, block_id, revision, md5(text)`},
	{"comment_block_state", `comment_id::text, revision, next_block, body_sha256, owed_at`},
	{"messages", `id::text, issue_key, md5(body), created_at, in_reply_to::text, replies_to_block, md5(search::text)`},
	{"message_blocks", `message_id::text, block_id, node_id, position, type, text_sha256, md5(excerpt),
		made_at, changed_at, removed_at`},
	{"message_block_state", `message_id::text, body_sha256, owed_at`},
	{"refs", `from_kind, from_id, to_kind, to_id, kind, created_at, excerpt_block_id, md5(excerpt_text), excerpt_version`},
	{"reference_excerpt_freshness", `artifact_id::text, version`},
	{"block_refs", `artifact_id::text, block_id, from_node, to_kind, to_id, kind, created_at, created_version`},
	{"comment_block_refs", `comment_id::text, block_id, from_node, to_kind, to_id, kind, created_at`},
	{"message_block_refs", `message_id::text, block_id, from_node, to_kind, to_id, kind, created_at`},
	{"events", `id, issue_key, artifact_id::text, project_key, seq, type, actor::text, payload::text,
		notify, published_at, created_at, published_destinations::text`},
	{"embeddings", `kind, id, content_hash, embedded_hash, model, embedded_at, md5(embedding::text)`},
	{"search_term_stats", `project_key, lexeme, ndoc`},
	{"search_term_totals", `project_key, items`},
	{"search_items", `kind, id, project_key, issue_key, author::text, written_at, node_kind, node_id, name,
		md5(text), md5(search::text)`},
	{"legion_settings", `project, state_url, created_by::text, updated_at`},
	{"legion_observations", `id, project, issue_key, field, value::text, observed_at`},
	{"legion_current", `project, issue_key, field, value::text, observed_at`},
	{"workflow_nodes", `kind, id, supertag, visibility, state, attributes::text, made_at, made_by::text, source_event`},
	{"workflow_tuples", `seq, from_kind, from_id, kind, to_kind, to_id, at, who::text, source_event, asserted`},
	{"issue_facts", `project_key, issue_key, opened_at, closed_at, hours_by_phase::text, work_hours, review_rounds,
		root_key, tree_depth, slot_hours, waiting_reason, work_first_at, work_last_at, updated_at,
		backlog_or_icebox_hours, queued_hours, started_at, merged_at, bars::text, idle_by_role::text,
		slot_wait_hours, sent_back, implementing_after_first_review, testing_after_first_review, children,
		repo, as_of, growth::text, written_build, plan_tuples, run_tuples`},
	{"issue_facts_computed", `project_key, computed_at, computed_rows, computed_build`},
	{"issue_filings", `issue_key, project_key, filed_at, filer_role, filer_issue, filer_phase, class, root_key, written_build`},
	{"session_titles", `session_id, title, titled_at`},
	{"issue_sessions", `issue_key, session_id, first_at`},
}

func assertSameChecksums(t *testing.T, first, second *store.Store) {
	t.Helper()
	firstSums, secondSums := readBothAtOnce(t, first, second, checksumsOf)
	for index, item := range checksums {
		firstSum, secondSum := firstSums[index], secondSums[index]
		if firstSum != secondSum {
			t.Errorf("%s: the two runs checksum differently (%s and %s)", item.table, firstSum, secondSum)
		}
		if firstSum == "empty" {
			t.Errorf("%s: both runs left the table empty, so its checksum proves nothing", item.table)
		}
	}
}

func checksumsOf(database *store.Store) ([]string, error) {
	sums := make([]string, len(checksums))
	summing, ctx := errgroup.WithContext(context.Background())
	summing.SetLimit(readsAtOnce)
	for index, item := range checksums {
		summing.Go(func() error {
			query := fmt.Sprintf(
				`select coalesce(md5(string_agg(row_text, '|' order by row_text)), 'empty')
				 from (select concat_ws(':', %s) as row_text from %s) sample`,
				item.columns, pgx.Identifier{item.table}.Sanitize())
			if err := database.Pool.QueryRow(ctx, query).Scan(&sums[index]); err != nil {
				return fmt.Errorf("checksum %s: %w", item.table, err)
			}
			return nil
		})
	}
	if err := summing.Wait(); err != nil {
		return nil, err
	}
	return sums, nil
}

const documentSearchOwed = `
	select count(*) from (select artifact_id, max(number) as number from artifact_versions
	                       where markdown is not null group by 1) latest
	  left join document_search held using (artifact_id)
	 where held.number is distinct from latest.number`

func assertNoOwedWork(t *testing.T, database *store.Store, staleCounts string) {
	t.Helper()
	var blocks, grammar, items, excerpts, documentSearchRows, stale, staleDocuments, search int
	if err := database.Pool.QueryRow(context.Background(), owedWorkCounts).
		Scan(&blocks, &grammar, &items, &excerpts); err != nil {
		t.Fatalf("count the owed work: %v", err)
	}
	if err := database.Pool.QueryRow(context.Background(), documentSearchOwed).Scan(&documentSearchRows); err != nil {
		t.Fatalf("count the document_search work owed: %v", err)
	}
	if err := database.Pool.QueryRow(context.Background(), staleCounts).Scan(&stale, &staleDocuments); err != nil {
		t.Fatalf("count the stale excerpts: %v", err)
	}
	if err := database.Pool.QueryRow(context.Background(), searchItemsOwed).Scan(&search); err != nil {
		t.Fatalf("count the items owed a search table row: %v", err)
	}
	for _, count := range []struct {
		label string
		value int
	}{
		{"documents owed a block index", blocks},
		{"bodies owed a grammar pass", grammar},
		{"items owed a block index", items},
		{"mentions owed an excerpt", excerpts},
		{"documents whose document_search row is missing or behind their latest version", documentSearchRows},
		{"mentions whose excerpt is older than their document's latest version and would be owed again", stale},
		{"documents holding a mention whose excerpt freshness is behind their latest version", staleDocuments},
		{"items owed a search table row", search},
	} {
		if count.value != 0 {
			t.Errorf("%s: %d, want 0", count.label, count.value)
		}
	}
}

func assertSearchTableHoldsEveryItem(t *testing.T, database *store.Store) {
	t.Helper()
	var missing, extra, items int
	if err := database.Pool.QueryRow(context.Background(), `
		with expected as (select kind, id from (`+searchtest.ExpectedItemsQuery+`) e)
		select (select count(*) from (select kind, id from expected except select kind, id from search_items) m),
		       (select count(*) from (select kind, id from search_items except select kind, id from expected) x),
		       (select count(*) from expected)`).Scan(&missing, &extra, &items); err != nil {
		t.Fatalf("compare the search table with the searchable items: %v", err)
	}
	if items == 0 {
		t.Fatal("the seeded database holds no searchable item, so this check examined nothing")
	}
	if missing != 0 || extra != 0 {
		t.Errorf("of %d searchable items, %d have no search table row, and the table holds %d rows of no searchable item",
			items, missing, extra)
	}
}

func assertKeywordFillReadsTheLog(t *testing.T, database *store.Store) {
	t.Helper()
	var newest int64
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from events`).Scan(&newest); err != nil {
		t.Fatalf("read the newest event: %v", err)
	}
	if cursor := textversionstest.Cursor(t, database); newest == 0 || cursor != newest {
		t.Fatalf("the keyword fill's cursor stands at event %d, want the newest event %d", cursor, newest)
	}
	var versions, orphans, twice int
	if err := database.Pool.QueryRow(t.Context(), `
		select count(*),
		       count(*) filter (where not case v.kind
		         when 'issue' then exists (select 1 from issues i where i.key = v.id)
		         when 'comment' then exists (select 1 from comments c where c.id::text = v.id)
		         when 'message' then exists (select 1 from messages m where m.id::text = v.id and m.issue_key is not null)
		         when 'ask' then exists (select 1 from asks k where k.id::text = v.id)
		         else false end),
		       (select count(*) from (select v.id from search_text_versions v where v.kind = 'issue'
		                               group by v.id having count(*) > 1) i)
		  from search_text_versions v`).Scan(&versions, &orphans, &twice); err != nil {
		t.Fatalf("read the keyword versions: %v", err)
	}
	if versions == 0 {
		t.Fatal("the keyword fill wrote no version, so this check examined nothing")
	}
	if orphans != 0 || twice != 0 {
		t.Errorf("of the %d keyword versions, %d are of an item the database does not hold, and %d issues have more than one",
			versions, orphans, twice)
	}
	t.Logf("the keyword fill read all %d events and wrote %d versions", newest, versions)
}

const seededReader = "reader@example.com"

const missingItemID = "00000000-0000-4000-8000-000000000000"

var placedTables = []struct{ name, projects string }{
	{"comments", `
		select t.id::text, coalesce(i.project_key, a.project_key, ai.project_key)
		  from comments t
		  left join issues i on i.key = t.issue_key
		  left join artifacts a on a.id = t.artifact_id
		  left join issues ai on ai.key = a.issue_key
		 where coalesce(i.project_key, a.project_key, ai.project_key) is not null`},
	{"asks", `
		select t.id::text, coalesce(i.project_key, a.project_key, ai.project_key)
		  from asks t
		  left join issues i on i.key = t.issue_key
		  left join artifacts a on a.id = t.artifact_id
		  left join issues ai on ai.key = a.issue_key
		 where coalesce(i.project_key, a.project_key, ai.project_key) is not null`},
	{"messages", `select t.id::text, i.project_key from messages t join issues i on i.key = t.issue_key`},
}

type placedRows struct {
	ids       []string
	projectOf map[string]string
}

func (rows placedRows) outside(project string) []string {
	var kept []string
	for _, id := range rows.ids {
		if rows.projectOf[id] != project {
			kept = append(kept, id)
		}
	}
	return kept
}

func readPlacedRows(t *testing.T, database *store.Store, table, query string) placedRows {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), query)
	if err != nil {
		t.Fatalf("read the %s and the project of each: %v", table, err)
	}
	placed := placedRows{projectOf: map[string]string{}}
	for rows.Next() {
		var id, project string
		if err := rows.Scan(&id, &project); err != nil {
			t.Fatalf("read the %s and the project of each: %v", table, err)
		}
		placed.ids = append(placed.ids, id)
		placed.projectOf[id] = project
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the %s and the project of each: %v", table, err)
	}
	slices.Sort(placed.ids)
	return placed
}

func shownIDs(t *testing.T, ctx context.Context, requests *store.Store, table string, ids []string) []string {
	t.Helper()
	var shown []string
	if err := requests.Pool.QueryRow(ctx, `select coalesce(array_agg(t.id::text), '{}') from `+pgx.Identifier{"public", table}.Sanitize()+
		` t where t.id = any($1::text[]::uuid[])`, ids).Scan(&shown); err != nil {
		t.Fatalf("read the %s under the row policies: %v", table, err)
	}
	slices.Sort(shown)
	return shown
}

func countByID(t *testing.T, ctx context.Context, pool *store.Pool, table, id string) int {
	t.Helper()
	var found int
	if err := pool.QueryRow(ctx, `select count(*) from `+pgx.Identifier{"public", table}.Sanitize()+` t where t.id = $1::uuid`, id).Scan(&found); err != nil {
		t.Fatalf("read the %s %s: %v", table, id, err)
	}
	return found
}

func storedKeys(t *testing.T, database *store.Store, table string) []string {
	t.Helper()
	columns := store.RowSecurityClasses.KeyColumns(table)
	if len(columns) == 0 {
		t.Fatalf("the row security names no key column of %s", table)
	}
	read := make([]string, len(columns))
	for index, column := range columns {
		read[index] = "t." + pgx.Identifier{column}.Sanitize()
	}
	var keys []string
	if err := database.Pool.QueryRow(context.Background(), `select coalesce(array_agg(row(t.id, `+strings.Join(read, ", ")+`)::text order by t.id), '{}') from `+
		pgx.Identifier{"public", table}.Sanitize()+` t`).Scan(&keys); err != nil {
		t.Fatalf("read the keys of the %s: %v", table, err)
	}
	return keys
}

func fillKeys(t *testing.T, database *store.Store) map[string]int64 {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `update public.key_fill_control set paused = false`); err != nil {
		t.Fatalf("let the key fill run: %v", err)
	}
	if err := database.FillKeys(ctx, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("run the key fill over the seeded database: %v", err)
	}
	if done, err := database.KeyFillsDone(ctx); err != nil || !done {
		t.Fatalf("the key fill has not ended after its run: done %t (%v)", done, err)
	}
	rows, err := database.Pool.Query(ctx, `select table_name, filled from public.key_fills`)
	if err != nil {
		t.Fatalf("read what the key fill filled: %v", err)
	}
	filled := map[string]int64{}
	for rows.Next() {
		var step string
		var count int64
		if err := rows.Scan(&step, &count); err != nil {
			t.Fatalf("read what the key fill filled: %v", err)
		}
		filled[step] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read what the key fill filled: %v", err)
	}
	if len(filled) == 0 {
		t.Fatal("the key fill recorded no step, so it read no table")
	}
	return filled
}

func assertSeededRowsCarryTheirKeys(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	var projects []string
	if err := database.Pool.QueryRow(ctx, `select array_agg(key order by key) from projects`).Scan(&projects); err != nil {
		t.Fatalf("list the seeded projects: %v", err)
	}
	placed := map[string]placedRows{}
	counted := map[string]map[string]int{}
	for _, table := range placedTables {
		placed[table.name] = readPlacedRows(t, database, table.name, table.projects)
		for _, project := range placed[table.name].projectOf {
			if counted[project] == nil {
				counted[project] = map[string]int{}
			}
			counted[project][table.name]++
		}
	}
	hidden, least := "", 0
	for _, project := range projects {
		fewest := -1
		for _, table := range placedTables {
			if count := counted[project][table.name]; fewest < 0 || count < fewest {
				fewest = count
			}
		}
		if fewest > least {
			hidden, least = project, fewest
		}
	}
	if hidden == "" {
		t.Fatalf("no seeded project holds a comment, an ask and a message of its own, so a hidden project would prove nothing: %v", counted)
	}
	shownProjects := slices.DeleteFunc(slices.Clone(projects), func(project string) bool { return project == hidden })
	requests := storetest.Request(t, database)
	storetest.RequireRoleOf(t, requests, "before the seeded rows are read under the row policies", store.RequestRole)
	everyProject := store.WithViewer(ctx, store.Viewer{Person: seededReader, Open: true, Sees: projects})
	notHidden := store.WithViewer(ctx, store.Viewer{Person: seededReader, Open: true, Sees: shownProjects})
	hiddenIDs := map[string]string{}
	for _, table := range placedTables {
		rows := placed[table.name]
		for _, id := range rows.ids {
			if rows.projectOf[id] == hidden {
				hiddenIDs[table.name] = id
				break
			}
		}
		if got := shownIDs(t, notHidden, requests, table.name, rows.ids); !slices.Equal(got, rows.ids) {
			t.Errorf("while every project is public, a full member whose list leaves out %s reads %d of the %d seeded %s, want each, as the tables' owner reads them",
				hidden, len(got), len(rows.ids), table.name)
		}
		if got := countByID(t, notHidden, requests.Pool, table.name, hiddenIDs[table.name]); got != 1 {
			t.Errorf("while every project is public, a full member whose list leaves out %s reads the seeded %s %s %d times, want once", hidden, table.name, hiddenIDs[table.name], got)
		}
	}
	storetest.WriteAccess(t, database, "make "+hidden+" private", func(tx pgx.Tx) error {
		written, err := tx.Exec(ctx, `update projects set visibility = 'private' where key = $1`, hidden)
		if err == nil && written.RowsAffected() != 1 {
			err = fmt.Errorf("%d projects made private, want 1", written.RowsAffected())
		}
		return err
	})
	stamped := map[string][]string{}
	for _, table := range placedTables {
		rows := placed[table.name]
		want := rows.outside(hidden)
		if got := shownIDs(t, everyProject, requests, table.name, rows.ids); !slices.Equal(got, rows.ids) {
			t.Errorf("a full member who sees every project reads %d of the %d seeded %s, want each, as the tables' owner reads them", len(got), len(rows.ids), table.name)
		}
		if got := shownIDs(t, notHidden, requests, table.name, rows.ids); !slices.Equal(got, want) {
			t.Errorf("a full member from whom %s is hidden reads %d of the %d seeded %s, want the %d of the other projects", hidden, len(got), len(rows.ids), table.name, len(want))
		}
		hiddenID := hiddenIDs[table.name]
		owner, asHidden, asMissing := countByID(t, ctx, database.Pool, table.name, hiddenID), countByID(t, notHidden, requests.Pool, table.name, hiddenID),
			countByID(t, notHidden, requests.Pool, table.name, missingItemID)
		if owner != 1 || asHidden != asMissing || asMissing != 0 {
			t.Errorf("the seeded %s %s of %s reads %d times as the owner and %d times for a reader from whom it is hidden, and an id that no row has %d times; want 1, 0 and 0",
				table.name, hiddenID, hidden, owner, asHidden, asMissing)
		}
		stamped[table.name] = storedKeys(t, database, table.name)
		t.Logf("%d seeded %s, %d of %s: a full member from whom it is hidden reads the other %d", len(rows.ids), table.name, len(rows.ids)-len(want), hidden, len(want))
	}
	var recorded, titles, unplaced int
	if err := database.Pool.QueryRow(ctx, sessionsAndTheirTitles).Scan(&recorded, &titles, &unplaced); err != nil {
		t.Fatalf("count the recorded sessions and the session titles: %v", err)
	}
	if recorded != 0 || titles == 0 || unplaced != titles {
		t.Errorf("the seed recorded %d sessions and wrote %d session titles, %d of them without keys; want no session, since the seed records no use of one, and each title without keys, since the stamp leaves the title of a session that the database has not placed to the key fill",
			recorded, titles, unplaced)
	}
	filled := fillKeys(t, database)
	if err := database.Pool.QueryRow(ctx, sessionsAndTheirTitles).Scan(&recorded, &titles, &unplaced); err != nil {
		t.Fatalf("count the recorded sessions and the session titles: %v", err)
	}
	if recorded == 0 || unplaced != 0 {
		t.Errorf("after the key fill, %d sessions are recorded and %d of the %d session titles are without keys; want the sessions the seeded events name, and no title without keys", recorded, unplaced, titles)
	}
	owed := map[string]int64{"agent_sessions": int64(recorded), "session_titles": int64(titles)}
	for step, rows := range filled {
		if want := owed[step]; rows != want && want == 0 {
			t.Errorf("the key fill filled %d rows of %s that the seed left without their keys", rows, step)
		} else if rows != want {
			t.Errorf("the key fill filled %d rows of %s, want the %d it holds after the fill", rows, step, want)
		}
	}
	t.Logf("the key fill recorded the %d sessions that the seeded events name and gave the %d titles of those sessions their keys", recorded, titles)
	storetest.TakeKeysAway(t, database)
	for _, table := range placedTables {
		rows := placed[table.name]
		got := shownIDs(t, notHidden, requests, table.name, rows.ids)
		if slices.Equal(got, rows.outside(hidden)) {
			t.Errorf("with the keys taken away, a full member from whom %s is hidden still reads the %d %s of the other projects alone, so the check above cannot fail",
				hidden, len(got), table.name)
		}
		t.Logf("with the keys taken away, a full member from whom %s is hidden reads %d of the %d %s", hidden, len(got), len(rows.ids), table.name)
	}
	if _, err := database.Pool.Exec(ctx, `delete from public.key_fills`); err != nil {
		t.Fatalf("start the key fill again: %v", err)
	}
	refilled := fillKeys(t, database)
	for _, table := range placedTables {
		if refilled[table.name] == 0 {
			t.Errorf("the key fill filled no row of the %s after their keys were taken away, so its count above cannot fail", table.name)
		}
		if got := storedKeys(t, database, table.name); !slices.Equal(got, stamped[table.name]) {
			t.Errorf("the key fill gave the %s other keys than the seed's inserts were stamped with", table.name)
		}
		if got := shownIDs(t, notHidden, requests, table.name, placed[table.name].ids); !slices.Equal(got, placed[table.name].outside(hidden)) {
			t.Errorf("after the key fill, a full member from whom %s is hidden reads %d of the %d %s, want the %d of the other projects",
				hidden, len(got), len(placed[table.name].ids), table.name, len(placed[table.name].outside(hidden)))
		}
	}
}

const sessionsAndTheirTitles = `select (select count(*) from agent_sessions), (select count(*) from session_titles),
	(select count(*) from session_titles where project_key is null and owner is null)`

func assertEventCountersMatch(t *testing.T, database *store.Store) {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select 'issue ' || i.key || ' last_seq ' || i.last_seq || ' events ' || coalesce(e.top, 0)
		  from issues i left join (select issue_key, max(seq) as top from events where issue_key is not null group by issue_key) e
		    on e.issue_key = i.key
		 where i.last_seq is distinct from coalesce(e.top, 0)
		union all
		select 'artifact ' || a.id || ' last_seq ' || a.last_seq || ' events ' || coalesce(e.top, 0)
		  from artifacts a left join (select artifact_id, max(seq) as top from events where artifact_id is not null group by artifact_id) e
		    on e.artifact_id = a.id
		 where a.last_seq is distinct from coalesce(e.top, 0)
		union all
		select 'project ' || p.key || ' last_seq ' || p.last_seq || ' events ' || coalesce(e.top, 0)
		  from projects p left join (select project_key, max(seq) as top from events where project_key is not null group by project_key) e
		    on e.project_key = p.key
		 where p.last_seq is distinct from coalesce(e.top, 0)
		union all
		select 'project ' || p.key || ' next_number ' || p.next_number || ' highest issue ' || i.top
		  from projects p join (select project_key, max(number) as top from issues group by project_key) i
		    on i.project_key = p.key
		 where p.next_number <= i.top
	`)
	if err != nil {
		t.Fatalf("read the event counters: %v", err)
	}
	mismatched, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the event counters: %v", err)
	}
	if len(mismatched) > 0 {
		t.Errorf("%d owners whose counter does not match their events, the first few: %v",
			len(mismatched), mismatched[:min(5, len(mismatched))])
	}
}

// The seed's statements finish when each of them runs or waits past the role's default
// statement_timeout, as they do over a seed at --scale 1: the test opens its store the way the seed
// does (openSeedStore) after giving the role a short default, and requires its connections, a
// dedicated one before and after discard all included, to run with no statement_timeout, while a
// connection opened without it starts at the role's default. Then a trigger before each write of issues,
// artifacts, projects and search_items holds the statement past that default, the drain's count of
// the search items queue waits past it for a lock the test holds on the queue, the whole report
// waits past it for a lock the test holds on artifact_versions, which the report's first reading
// counts, and the server's read of the answers window (answerswindow.Read), handed the seed's
// pool, waits past it for a lock the test holds on events. The event counters the test zeroes
// first must match the events again, the search items queue it fills must be drained, and a
// reading of the report (figure) that sleeps past the default must answer.
//
//nolint:paralleltest // it gives its database's role a 200 ms default statement_timeout (storetest.SetRoleDefault with LockWaitRoleDefault), a wall-clock bound parallel tests' load could push the settle's own short statements past.
func TestTheSeedsBulkStepsRunPastTheRolesDefault(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	run, err := seed(ctx, seedStoreOf(t, database), newSizes(minScale), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	statements := []string{
		`update issues set last_seq = 0`,
		`update artifacts set last_seq = 0`,
		`update projects set last_seq = 0, next_number = 1`,
		`insert into search_items_queue (kind, item_id) select 'issue', key from issues`,
		fmt.Sprintf(`create function seed_test_past_the_default() returns trigger language plpgsql as $$
		begin
			perform pg_sleep(%g);
			return null;
		end $$`, storetest.LockWaitPastTheDefault.Seconds()),
	}
	for _, table := range []string{"issues", "artifacts", "projects", "search_items"} {
		statements = append(statements, `create trigger seed_test_past_the_default before insert or update on `+table+
			` for each statement execute function seed_test_past_the_default()`)
	}
	for _, statement := range statements {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("unsettle the counters, queue the issues and hold each write past the role's default: %v", err)
		}
	}
	storetest.SetRoleDefault(t, database, storetest.LockWaitRoleDefault)
	seedStore := seedStoreOf(t, database)
	requireNoStatementTimeout(t, seedStore)
	if got := statementTimeoutOn(t, storetest.SingleConnection(t, database)); got != storetest.LockWaitRoleDefault.String() {
		t.Fatalf("a connection opened without the seed's parameter runs at statement_timeout %s, want the role's %s, so this test proves nothing", got, storetest.LockWaitRoleDefault)
	}
	run.database = storetest.SingleConnection(t, seedStore)
	if err := run.settleEventCounters(ctx); err != nil {
		t.Fatalf("settle the event counters with each update past the role's %s default: %v", storetest.LockWaitRoleDefault, err)
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the search items queue: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, `set local statement_timeout = 0`); err != nil {
		t.Fatalf("lift the holder's statement_timeout: %v", err)
	}
	if _, err := holder.Exec(ctx, `lock table search_items_queue in access exclusive mode`); err != nil {
		t.Fatalf("hold the search items queue: %v", err)
	}
	connection, err := run.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take the settle's connection: %v", err)
	}
	pid := connection.Conn().PgConn().PID()
	connection.Release()
	drained := make(chan error, 1)
	go func() { drained <- run.settleSearchItems(ctx) }()
	if answer, early := storetest.WaitForQueuedBehind(t, holder, pid, drained); early {
		t.Fatalf("the drain answered %v before its count queued behind the held search items queue", answer)
	}
	storetest.HoldPastTheDefault(t)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let the search items queue go: %v", err)
	}
	if err := testwait.Receive(t, "the drain to answer once the search items queue was let go", drained); err != nil {
		t.Fatalf("drain the search items queue with its count waiting and each write held past the role's %s default: %v", storetest.LockWaitRoleDefault, err)
	}
	if _, err := run.figure(ctx, fmt.Sprintf(`select pg_sleep(%g)::text`, storetest.LockWaitPastTheDefault.Seconds())); err != nil {
		t.Fatalf("read a figure past the role's %s default: %v", storetest.LockWaitRoleDefault, err)
	}
	versionsHolder := holdTable(t, database, "artifact_versions")
	reported := make(chan error, 1)
	go func() { reported <- run.report(ctx) }()
	if answer, early := storetest.WaitForQueuedBehind(t, versionsHolder, pid, reported); early {
		t.Fatalf("the report answered %v before its first reading queued behind the held artifact_versions", answer)
	}
	storetest.HoldPastTheDefault(t)
	if err := versionsHolder.Rollback(ctx); err != nil {
		t.Fatalf("let artifact_versions go: %v", err)
	}
	if err := testwait.Receive(t, "the report to answer once artifact_versions was let go", reported); err != nil {
		t.Fatalf("report the seed with its first reading waiting past the role's %s default: %v", storetest.LockWaitRoleDefault, err)
	}
	eventsHolder := holdTable(t, database, "events")
	answered := make(chan error, 1)
	go func() {
		_, err := answerswindow.Read(ctx, run.database.Pool)
		answered <- err
	}()
	if answer, early := storetest.WaitForQueuedBehind(t, eventsHolder, pid, answered); early {
		t.Fatalf("the answers window's read answered %v before it queued behind the held events", answer)
	}
	storetest.HoldPastTheDefault(t)
	if err := eventsHolder.Rollback(ctx); err != nil {
		t.Fatalf("let events go: %v", err)
	}
	if err := testwait.Receive(t, "the answers window's read to answer once events was let go", answered); err != nil {
		t.Fatalf("read the answers window on the seed's pool with its read waiting past the role's %s default: %v", storetest.LockWaitRoleDefault, err)
	}
	assertEventCountersMatch(t, database)
	var queued int
	if err := database.Pool.QueryRow(ctx, searchItemsOwed).Scan(&queued); err != nil {
		t.Fatalf("count the search items queue: %v", err)
	}
	if queued != 0 {
		t.Errorf("the search items queue holds %d rows after the drain, want none", queued)
	}
}

func holdTable(t *testing.T, database *store.Store, table string) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds %s: %v", table, err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, `set local statement_timeout = 0`); err != nil {
		t.Fatalf("lift the %s holder's statement_timeout: %v", table, err)
	}
	if _, err := holder.Exec(ctx, `lock table `+table+` in access exclusive mode`); err != nil {
		t.Fatalf("hold %s: %v", table, err)
	}
	return holder
}

func requireNoStatementTimeout(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	for range 3 {
		connection, err := database.Pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("take a connection of the seed's store: %v", err)
		}
		defer connection.Release()
		var timeout string
		if err := connection.QueryRow(ctx, `show statement_timeout`).Scan(&timeout); err != nil {
			t.Fatalf("read a connection's statement_timeout: %v", err)
		}
		if timeout != "0" {
			t.Fatalf("a connection of the seed's store runs at statement_timeout %s, want 0", timeout)
		}
	}
	dedicated, err := database.Pool.Dedicated(ctx, "dispatch-seed-test")
	if err != nil {
		t.Fatalf("open a dedicated connection of the seed's store: %v", err)
	}
	defer func() { _ = dedicated.Close(context.Background()) }()
	for _, step := range []string{"opened", "discard all"} {
		if step != "opened" {
			if _, err := dedicated.Exec(ctx, step, pgx.QueryExecModeSimpleProtocol); err != nil {
				t.Fatalf("%s on a dedicated connection of the seed's store: %v", step, err)
			}
		}
		var timeout string
		if err := dedicated.QueryRow(ctx, `show statement_timeout`, pgx.QueryExecModeSimpleProtocol).Scan(&timeout); err != nil {
			t.Fatalf("read the dedicated connection's statement_timeout: %v", err)
		}
		if timeout != "0" {
			t.Fatalf("a dedicated connection of the seed's store runs at statement_timeout %s (%s), want 0", timeout, step)
		}
	}
}

func statementTimeoutOn(t *testing.T, database *store.Store) string {
	t.Helper()
	var timeout string
	if err := database.Pool.QueryRow(context.Background(), `show statement_timeout`).Scan(&timeout); err != nil {
		t.Fatalf("read a connection's statement_timeout: %v", err)
	}
	return timeout
}

func assertEveryAskHasItsOpeningEvent(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	rows, err := database.Pool.Query(ctx, `select id::text from asks order by id`)
	if err != nil {
		t.Fatalf("list the asks: %v", err)
	}
	askIDs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list the asks: %v", err)
	}
	if len(askIDs) == 0 {
		t.Fatal("the seeded database holds no ask, so this check proves nothing")
	}
	openedEventIDs, err := events.OpenedEventIDs(ctx, database.Pool, askIDs)
	if err != nil {
		t.Fatalf("resolve the opening events: %v", err)
	}
	missing := []string{}
	for _, askID := range askIDs {
		if _, held := openedEventIDs[askID]; !held {
			missing = append(missing, askID)
		}
	}
	if len(missing) > 0 {
		t.Errorf("%d of %d asks have no opening event, the first few: %v",
			len(missing), len(askIDs), missing[:min(5, len(missing))])
	}
}

func assertAnswersReadFindsTheDeliveries(t *testing.T, database *store.Store, run *seedRun) {
	t.Helper()
	ctx := context.Background()
	rows, err := database.Pool.Query(ctx, `select e.type, count(*) from events e where `+answerswindow.DeliveredPersonEvent+` group by e.type`)
	if err != nil {
		t.Fatalf("count the deliveries by type: %v", err)
	}
	delivered := map[string]int{}
	for rows.Next() {
		var eventType string
		var count int
		if err := rows.Scan(&eventType, &count); err != nil {
			t.Fatalf("count the deliveries by type: %v", err)
		}
		delivered[eventType] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("count the deliveries by type: %v", err)
	}
	t.Logf("person events delivered to a session, by type: %v", delivered)
	for _, eventType := range deliveryTypes {
		if delivered[eventType] == 0 {
			t.Errorf("no person's %s event names a session among its destinations", eventType)
		}
	}

	subjects, err := answerswindow.Read(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if subjects.Since.IsZero() {
		t.Fatal("the answers window has no start: no event delivers a person's words to a session")
	}
	report := *run
	var printed bytes.Buffer
	report.out = &printed
	if err := report.reportSubjects(ctx); err != nil {
		t.Fatalf("print the subjects: %v", err)
	}
	t.Logf("the report's subjects:%s", printed.String())

	kinds := map[string]int{}
	for _, subject := range []struct {
		name    string
		subject answerswindow.Subject
	}{{"old", subjects.Old}, {"most", subjects.Most}, {"fewest", subjects.Fewest}} {
		if subject.subject.Session == "" {
			t.Errorf("the seed holds no %s session for the answers read", subject.name)
			continue
		}
		items, err := sessionanswers.List(ctx, database.Pool, *model.ServerViewer, subject.subject.Session, subjects.Since, false)
		if err != nil {
			t.Fatalf("list the answers of the %s session %s: %v", subject.name, subject.subject.Session, err)
		}
		listed := map[string]int{}
		for _, item := range items {
			listed[item.Kind]++
			kinds[item.Kind]++
		}
		t.Logf("the %s session %s: %d deliveries in the window, %d before it; the read lists %v",
			subject.name, subject.subject.Session, subject.subject.InWindow, subject.subject.BeforeWindow, listed)
		if len(items) == 0 {
			t.Errorf("the answers read lists nothing for the %s session %s since %s",
				subject.name, subject.subject.Session, subjects.Since.Format(time.RFC3339))
		}
	}
	for _, kind := range []string{model.SessionAnswerKindAnswer, model.SessionAnswerKindComment,
		model.SessionAnswerKindMessage, model.SessionAnswerKindDeclined} {
		if kinds[kind] == 0 {
			t.Errorf("the answers read lists no %s item for any of the three sessions", kind)
		}
	}

	if before := subjects.Old.BeforeWindow; before < run.sizes.OldDeliveries {
		t.Errorf("the old session %s holds %d deliveries before the window, want at least %d",
			subjects.Old.Session, before, run.sizes.OldDeliveries)
	}
}

func assertAnswersAndDeclinesNameTheirAsks(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	type closing struct {
		id       int64
		kind     string
		payload  []byte
		askID    string
		askHeld  bool
		rowAgree bool
	}
	rows, err := database.Pool.Query(ctx, `
		select e.id, e.type, e.payload::text, coalesce(e.payload->>'id', ''),
		       a.id is not null,
		       coalesce(case e.type when 'ask.answered' then a.answer = e.payload->'answer'
		                            else a.resolution = e.payload->'resolution' end, false)
		from events e
		left join asks a on a.id::text = e.payload->>'id'
		where e.type in ('ask.answered', 'ask.resolved')
		order by e.id
	`)
	if err != nil {
		t.Fatalf("read the answers and declines: %v", err)
	}
	closings, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (closing, error) {
		var read closing
		var payload string
		err := row.Scan(&read.id, &read.kind, &payload, &read.askID, &read.askHeld, &read.rowAgree)
		read.payload = []byte(payload)
		return read, err
	})
	if err != nil {
		t.Fatalf("read the answers and declines: %v", err)
	}
	askIDs := make([]string, 0, len(closings))
	for _, read := range closings {
		askIDs = append(askIDs, read.askID)
	}
	openedEventIDs, err := events.OpenedEventIDs(ctx, database.Pool, askIDs)
	if err != nil {
		t.Fatalf("resolve the asks' identity events: %v", err)
	}
	written := map[string]int{}
	for _, read := range closings {
		written[read.kind]++
		decoder := json.NewDecoder(bytes.NewReader(read.payload))
		decoder.DisallowUnknownFields()
		var ask model.Ask
		if read.kind == "ask.answered" {
			var payload model.AskAnsweredEventPayload
			err = decoder.Decode(&payload)
			ask = payload.Ask
		} else {
			var payload model.AskEventPayload
			err = decoder.Decode(&payload)
			ask = payload.Ask
			if err == nil && (ask.Resolution == nil || ask.Resolution.Kind != model.AskResolutionDeclined) {
				t.Errorf("ask.resolved event %d carries resolution %+v, not a decline", read.id, ask.Resolution)
			}
		}
		opened, resolved := openedEventIDs[read.askID]
		switch {
		case err != nil:
			t.Errorf("%s event %d does not decode as its payload: %v\n%s", read.kind, read.id, err, read.payload)
		case ask.ID == "" || !read.askHeld:
			t.Errorf("%s event %d names ask %q, which the database does not hold", read.kind, read.id, ask.ID)
		case !read.rowAgree:
			t.Errorf("%s event %d carries an answer or a resolution that ask %s's row does not hold", read.kind, read.id, ask.ID)
		case !resolved || opened >= read.id:
			t.Errorf("%s event %d of ask %s is not after the ask's ask.opened event (%d)", read.kind, read.id, ask.ID, opened)
		}
	}
	for _, kind := range []string{"ask.answered", "ask.resolved"} {
		if written[kind] == 0 {
			t.Errorf("the seed wrote no %s event, so this check proves nothing of it", kind)
		}
	}
}

func assertIssueUpdatesEndInTheRow(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	type state struct {
		seq          int
		status, rank string
	}
	rows, err := database.Pool.Query(ctx, `select key, status, rank from issues`)
	if err != nil {
		t.Fatalf("read the issues: %v", err)
	}
	issues := map[string]state{}
	for rows.Next() {
		var key string
		var row state
		if err := rows.Scan(&key, &row.status, &row.rank); err != nil {
			t.Fatalf("read the issues: %v", err)
		}
		issues[key] = row
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the issues: %v", err)
	}

	moved, last, reranked := map[string]state{}, map[string]state{}, map[string]int{}
	var moves, reranks, backlogElsewhere int
	rows, err = database.Pool.Query(ctx, `
		select e.issue_key, e.seq, e.payload::text from events e
		where e.type = 'issue.updated'
		order by e.issue_key, e.seq
	`)
	if err != nil {
		t.Fatalf("read the issue updates: %v", err)
	}
	for rows.Next() {
		var key, raw string
		var seq int
		if err := rows.Scan(&key, &seq, &raw); err != nil {
			t.Fatalf("read the issue updates: %v", err)
		}
		decoder := json.NewDecoder(strings.NewReader(raw))
		decoder.DisallowUnknownFields()
		var payload model.IssueEventPayload
		if err := decoder.Decode(&payload); err != nil {
			t.Errorf("the update of %s at seq %d does not decode as the patch route's payload: %v\n%s", key, seq, err, raw)
			continue
		}
		if payload.Key != key || payload.LastSeq != seq {
			t.Errorf("the update of %s at seq %d names issue %s and last_seq %d", key, seq, payload.Key, payload.LastSeq)
		}
		before, updated := last[key]
		if !updated {
			before.status = model.IssueStatusTriage
		}
		now := state{seq: seq, status: payload.Status, rank: payload.Rank}
		switch {
		case slices.Equal(payload.Changed, []string{"status"}):
			moves++
			switch {
			case reranked[key] > 0:
				t.Errorf("the status move of %s at seq %d comes after a re-rank of it", key, seq)
			case now.status == before.status || updated && now.rank != before.rank:
				t.Errorf("the status move of %s at seq %d leaves it in %s at rank %q, after %s at rank %q",
					key, seq, now.status, now.rank, before.status, before.rank)
			case payload.ThreadLogins == nil || len(payload.ThreadLogins) != 0:
				t.Errorf("the status move of %s at seq %d carries thread_logins %#v, not []", key, seq, payload.ThreadLogins)
			}
			if slices.Contains(model.IssueStatusesParked, now.status) && !slices.Contains(model.IssueStatusesParked, issues[key].status) {
				backlogElsewhere++
			}
			moved[key] = now
		case slices.Equal(payload.Changed, []string{"rank"}):
			reranks++
			reranked[key]++
			switch {
			case !updated:
				t.Errorf("the re-rank of %s at seq %d comes before any status move of it", key, seq)
			case now.rank == before.rank || now.status != before.status:
				t.Errorf("the re-rank of %s at seq %d leaves it in %s at rank %q, after %s at rank %q",
					key, seq, now.status, now.rank, before.status, before.rank)
			case payload.ThreadLogins != nil:
				t.Errorf("the re-rank of %s at seq %d carries thread_logins %#v, which a write of the rank alone does not", key, seq, payload.ThreadLogins)
			}
		default:
			t.Errorf("the update of %s at seq %d names %v in changed, not the status alone or the rank alone", key, seq, payload.Changed)
		}
		last[key] = now
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the issue updates: %v", err)
	}

	var inBacklog, rerankedInBacklog int
	for key, issue := range issues {
		if newest, updated := last[key]; updated && (newest.status != issue.status || newest.rank != issue.rank) {
			t.Errorf("%s stands in %s at rank %q, and its newest update, at seq %d, leaves it in %s at rank %q",
				key, issue.status, issue.rank, newest.seq, newest.status, newest.rank)
		}
		if !slices.Contains(model.IssueStatusesParked, issue.status) {
			if reranked[key] > 0 {
				t.Errorf("%s stands in %s and holds %d re-ranks, which only an issue in backlog or icebox takes", key, issue.status, reranked[key])
			}
			continue
		}
		inBacklog++
		switch move, hasMove := moved[key]; {
		case !hasMove:
			t.Errorf("%s stands in %s and has no status move", key, issue.status)
		case move.status != issue.status:
			t.Errorf("%s stands in %s, and its newest status move, at seq %d, is into %s", key, issue.status, move.seq, move.status)
		case reranked[key] > 0:
			rerankedInBacklog++
		}
	}
	t.Logf("%d status moves, %d of them into backlog or icebox on an issue that stands elsewhere; %d issues in backlog or icebox, %d of them with re-ranks after their newest move, %d re-ranks",
		moves, backlogElsewhere, inBacklog, rerankedInBacklog, reranks)
	if inBacklog == 0 {
		t.Fatal("no seeded issue stands in backlog or icebox, so this check proves nothing")
	}
	if rerankedInBacklog == 0 {
		t.Error("no issue in backlog or icebox holds a re-rank after its newest status move, so events_issue_state holds no entry above a move that events_backlog_moves does not")
	}
	if backlogElsewhere == 0 {
		t.Error("no move into backlog or icebox is on an issue that stands elsewhere now")
	}
}

func assertStoreCensusAgrees(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	report, err := graphcensus.StoreCensus(ctx, databaseURLOf(t, database), false, docs.ReturnDeclined)
	if err != nil {
		t.Fatalf("take the store census: %v", err)
	}
	var printed strings.Builder
	report.Write(&printed)
	var commentKind graphcensus.KindReport
	for _, kind := range report.Kinds {
		if kind.Kind == graphstore.KindComment {
			commentKind = kind
		}
	}
	if commentKind.Rows == 0 {
		t.Fatalf("the store census read no comment row, so it proves nothing about them:\n%s", printed.String())
	}
	if report.Differences() != 0 || commentKind.RowDifferences != 0 || commentKind.NodeDifferences != 0 {
		t.Errorf("the store census reads %d difference(s) over the seeded database, %d and %d of them of comments:\n%s",
			report.Differences(), commentKind.RowDifferences, commentKind.NodeDifferences, printed.String())
	}

	type commentAuthor struct {
		id        string
		author    model.Actor
		createdAt time.Time
	}
	rows, err := database.Pool.Query(ctx, `select id::text, author, created_at from comments order by id`)
	if err != nil {
		t.Fatalf("list the comments: %v", err)
	}
	comments, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (commentAuthor, error) {
		var comment commentAuthor
		err := row.Scan(&comment.id, &comment.author, &comment.createdAt)
		return comment, err
	})
	if err != nil {
		t.Fatalf("list the comments: %v", err)
	}
	var sample commentAuthor
	authored := 0
	authors := map[[2]string]struct{}{}
	wrong := []string{}
	for _, comment := range comments {
		held, err := graphstore.CurrentOut(ctx, database.Pool, graphstore.KindComment, comment.id,
			[]string{graphstore.TupleAuthoredBy})
		if err != nil {
			t.Fatalf("read who wrote comment %s: %v", comment.id, err)
		}
		kind, id, ok := graphstore.AuthorOf(comment.author)
		if !ok {
			if len(held) != 0 {
				wrong = append(wrong, fmt.Sprintf("%s names nobody and holds %d authored_by", comment.id, len(held)))
			}
			continue
		}
		if authored == 0 {
			sample = comment
		}
		authored++
		if len(held) != 1 || held[0].ToKind != kind || held[0].ToID != id {
			wrong = append(wrong, fmt.Sprintf("%s holds %d current authored_by, want one to %s:%s",
				comment.id, len(held), kind, id))
			continue
		}
		authors[[2]string{kind, id}] = struct{}{}
	}
	if authored == 0 {
		t.Fatalf("none of the %d seeded comments names an author, so this check proves nothing", len(comments))
	}
	if len(wrong) > 0 {
		t.Errorf("%d of %d seeded comments do not hold their author, the first few: %v",
			len(wrong), len(comments), wrong[:min(5, len(wrong))])
	}
	for author := range authors {
		node, found, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, author[0], author[1])
		if err != nil {
			t.Fatalf("read the node of %s:%s: %v", author[0], author[1], err)
		}
		if !found || node.State != graphstore.StateLive {
			t.Errorf("the authored_by tuples end at %s:%s, which the store holds as %+v (found %t), not live",
				author[0], author[1], node, found)
		}
		for attribute, want := range map[string]string{
			"visibility": graphstore.VisibilityProject, "state": graphstore.StateLive,
		} {
			value, held, err := graphstore.CurrentValue(ctx, database.Pool, author[0], author[1], attribute)
			if err != nil {
				t.Fatalf("read the %s of %s:%s: %v", attribute, author[0], author[1], err)
			}
			if !held || value != want {
				t.Errorf("%s:%s states %s %q (held %t), want %q", author[0], author[1], attribute, value, held, want)
			}
		}
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the transaction QueueAuthored runs in: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var lastSeq, nodesBefore, nodesAfter int64
	if err := tx.QueryRow(ctx, `select coalesce(max(seq), 0), (select count(*) from graph_nodes) from graph_tuples`).
		Scan(&lastSeq, &nodesBefore); err != nil {
		t.Fatalf("read the store before QueueAuthored: %v", err)
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		return graphstore.QueueAuthored(b, graphstore.KindComment, sample.id, sample.author, sample.createdAt,
			graphstore.NoEvent)
	}); err != nil {
		t.Fatalf("state the author of comment %s through QueueAuthored: %v", sample.id, err)
	}
	if err := tx.QueryRow(ctx, `select count(*) from graph_nodes`).Scan(&nodesAfter); err != nil {
		t.Fatalf("count the nodes after QueueAuthored: %v", err)
	}
	rows, err = tx.Query(ctx, `
		select from_kind || ':' || from_id || ' ' || kind || ' ' || to_kind || ':' || to_id
		from graph_tuples where seq > $1 order by seq`, lastSeq)
	if err != nil {
		t.Fatalf("read what QueueAuthored appended: %v", err)
	}
	appended, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read what QueueAuthored appended: %v", err)
	}
	kind, id, _ := graphstore.AuthorOf(sample.author)
	want := []string{graphstore.KindComment + ":" + sample.id + " " + graphstore.TupleAuthoredBy + " " + kind + ":" + id}
	if nodesAfter != nodesBefore || !slices.Equal(appended, want) {
		t.Errorf("QueueAuthored over comment %s made %d node(s) and appended %v, want no node and %v: the seed"+
			" states less of its author than QueueAuthored does", sample.id, nodesAfter-nodesBefore, appended, want)
	}
}

const graphArmCount = 29

var (
	armKindLiteral   = regexp.MustCompile(`'([a-z_]+)'::text AS kind`)
	armToKindLiteral = regexp.MustCompile(`'([a-z_]+)'::text AS to_kind`)
)

var armEmptyHere = regexp.MustCompile(`(?s)\bFROM (comments|document_blocks|block_refs)\b.*\bnode_kind IS NULL\b`)

var armOfAFinding = regexp.MustCompile(`'lens_block'::text AS from_kind`)

func assertEveryGraphArmHoldsRows(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	arms := graphEdgeArms(t, database)
	if len(arms) != graphArmCount {
		t.Fatalf("graph_edges has %d arms, not the %d 20261222162113, the last migration to restate it, states; read the view and update the test",
			len(arms), graphArmCount)
	}
	pairs := map[[2]string]bool{}
	for index, arm := range arms {
		rows := armRows(t, database, index, arm)
		switch {
		case rows > 0:
		case armEmptyHere.MatchString(arm):
			t.Logf("arm %d of graph_edges answers no row: it answers the rows of its table that name no node, and every row the seed writes to that table names one, so the store's own arm answers them:\n%s",
				index+1, arm)
		case armOfAFinding.MatchString(arm):
			t.Logf("arm %d of graph_edges answers no row: it answers the relations out of a finding of a lens, and the seed writes no lens:\n%s",
				index+1, arm)
		default:
			t.Errorf("arm %d of graph_edges holds no row:\n%s", index+1, arm)
		}
		if kind, toKind, ok := armPair(arm); ok {
			pairs[[2]string{kind, toKind}] = true
		}
	}
	if len(pairs) == 0 {
		t.Fatal("no arm of graph_edges names its kind and its target kind as literals")
	}
	rows, err := database.Pool.Query(ctx, `
		select kind, to_kind, count(*) from graph_edges group by 1, 2
	`)
	if err != nil {
		t.Fatalf("group the graph edges: %v", err)
	}
	counted := map[[2]string]int{}
	for rows.Next() {
		var kind, toKind string
		var count int
		if err := rows.Scan(&kind, &toKind, &count); err != nil {
			t.Fatalf("group the graph edges: %v", err)
		}
		counted[[2]string{kind, toKind}] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("group the graph edges: %v", err)
	}
	for pair := range pairs {
		if counted[pair] == 0 {
			t.Errorf("graph_edges holds no %s edge to a %s", pair[0], pair[1])
		}
	}
	for _, kind := range []string{"issue", "artifact", "ask", "comment", "message", "component",
		"session", "block", "ask_block", "comment_block", "message_block"} {
		if counted[[2]string{"mentions", kind}] == 0 {
			t.Errorf("no mention names a %s, so the backlink count of that kind reads nothing", kind)
		}
	}
}

// kept for one release: asks-arms
func leaveAsksUnmarked(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	var cleared, followerAsks, followerSessions []string
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			with legacy as (
				(select k.id from asks k
				   join artifacts a on a.id = coalesce(k.block_artifact_id, (k.anchor->>'artifact_id')::uuid)
				  where k.node_kind = $1 and k.node_address = k.id::text
				  order by k.id limit 1)
				union
				(select k.id from asks k
				   join artifacts a on a.id = k.artifact_id
				  where k.node_kind = $1 and k.node_address = k.id::text
				  order by k.id limit 1)
				union
				(select k.id from asks k
				  where k.node_kind = $1 and k.node_address = k.id::text
				    and exists (select 1 from ask_followers f
				                where f.ask_id = k.id and f.node_kind = $1 and f.node_address = f.ask_id::text)
				  order by k.id limit 1)
			)
			update asks k set node_kind = null, node_address = null
			from legacy where k.id = legacy.id
			returning k.id::text`, graphstore.KindAsk)
		if err != nil {
			return err
		}
		if cleared, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			return err
		}
		rows, err = tx.Query(ctx, `
			update ask_followers set node_kind = null, node_address = null
			where ask_id = any($1::uuid[]) and node_kind = $2 and node_address = ask_id::text
			returning ask_id::text, session_id`, cleared, graphstore.KindAsk)
		if err != nil {
			return err
		}
		var askID, session string
		_, err = pgx.ForEachRow(rows, []any{&askID, &session}, func() error {
			followerAsks = append(followerAsks, askID)
			followerSessions = append(followerSessions, session)
			return nil
		})
		return err
	}); err != nil {
		t.Fatalf("clear the node columns of the asks graph_edges' old arms read, and of their followers: %v", err)
	}
	t.Cleanup(func() {
		var asksBack, followersBack int64
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `
				update asks set node_kind = $2, node_address = id::text
				where id = any($1::uuid[]) and node_kind is null`, cleared, graphstore.KindAsk)
			if err != nil {
				return err
			}
			asksBack = tag.RowsAffected()
			tag, err = tx.Exec(ctx, `
				update ask_followers f set node_kind = $3, node_address = p.ask_id
				from unnest($1::text[], $2::text[]) as p (ask_id, session_id)
				where f.ask_id = p.ask_id::uuid and f.session_id = p.session_id and f.node_kind is null`,
				followerAsks, followerSessions, graphstore.KindAsk)
			if err != nil {
				return err
			}
			followersBack = tag.RowsAffected()
			return nil
		}); err != nil {
			t.Errorf("put back the node columns of asks %v and of their followers: %v", cleared, err)
			return
		}
		if asksBack != int64(len(cleared)) || followersBack != int64(len(followerAsks)) {
			t.Errorf("put back the node columns of %d of the %d asks and %d of the %d follower rows cleared",
				asksBack, len(cleared), followersBack, len(followerAsks))
		}
	})
	t.Logf("cleared the node columns of asks %v and of their %d follower rows until this subtest ends",
		cleared, len(followerAsks))
}

func assertRareWordFindsItsDocuments(t *testing.T, database *store.Store, run *seedRun) {
	t.Helper()
	word := run.subject.RareWord
	if word == "" {
		t.Fatal("the run printed no rare word")
	}
	if run.subject.RareHits == 0 || run.subject.RareHits >= 100 {
		t.Fatalf("the rare word %q is in %d documents, which is not fewer than search's per-arm limit and more than none",
			word, run.subject.RareHits)
	}
	if seeded := len(run.plan.documents); run.subject.RareHits >= seeded {
		t.Fatalf("the rare word %q is in %d of the %d seeded documents, so no document lacks it",
			word, run.subject.RareHits, seeded)
	}
	found := documentsMatching(t, database, `
		select a.id::text from artifacts a
		  join lateral (select v.search from artifact_versions v where v.artifact_id = a.id order by v.number desc limit 1) v on true
		 where a.kind = 'doc' and v.search @@ plainto_tsquery('english', $1)
		 order by 1`, word)
	expected := documentsMatching(t, database, `
		select artifact_id::text from (
			select distinct on (artifact_id) artifact_id, search
			  from artifact_versions order by artifact_id, number desc) latest
		 where search @@ plainto_tsquery('english', $1)
		 order by 1`, word)
	if !slices.Equal(found, expected) {
		t.Errorf("the rare word %q finds %d documents through the search leg and %d through the latest versions",
			word, len(found), len(expected))
	}
	if len(found) != run.subject.RareHits {
		t.Errorf("the command printed %d documents for %q and the database holds %d",
			run.subject.RareHits, word, len(found))
	}
}

func documentsMatching(t *testing.T, database *store.Store, query, word string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), query, word)
	if err != nil {
		t.Fatalf("find the documents holding %q: %v", word, err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("find the documents holding %q: %v", word, err)
	}
	return found
}
