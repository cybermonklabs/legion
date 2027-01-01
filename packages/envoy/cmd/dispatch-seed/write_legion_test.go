package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legion/legionseed"
	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var legionTables = []string{
	"legion_settings", "legion_observations", "legion_current", "workflow_nodes", "workflow_tuples",
	"issue_facts", "issue_facts_computed", "issue_filings", "issue_sessions", "session_titles",
}

func TestLegionSeedKeepsTheLastChangeThroughLateAndRepeatedRows(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `drop trigger if exists legion_observations_current on legion_observations`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `insert into projects (key, name, default_assignee) values ('ALPHA', 'Alpha', 'alice@d.example')`); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	phase := func(minute int, value string) legionseed.Observation {
		return legionseed.Observation{Issue: "ALPHA-1", Field: legion.FieldPhase, Value: value, At: start.Add(time.Duration(minute) * time.Minute)}
	}
	for _, rows := range [][]legionseed.Observation{
		{phase(3, `"reviewing"`), phase(1, `"testing"`), phase(2, `"reviewing"`)},
		{phase(4, `"reviewing"`)},
		{phase(0, `"planning"`)},
	} {
		if err := writeLegionBatch(ctx, tx, "ALPHA", rows); err != nil {
			t.Fatal(err)
		}
	}
	var value string
	var observed, changed time.Time
	var history int
	if err := tx.QueryRow(ctx, `
		select value::text, observed_at, changed_at,
			(select count(*) from legion_observations where issue_key = 'ALPHA-1')
		from legion_current where issue_key = 'ALPHA-1' and field = 'phase'
	`).Scan(&value, &observed, &changed, &history); err != nil {
		t.Fatal(err)
	}
	if history != 5 || value != `"reviewing"` || !observed.Equal(start.Add(4*time.Minute)) || !changed.Equal(start.Add(2*time.Minute)) {
		t.Errorf("got %d rows, phase %s observed %s and changed %s, want 5 rows and reviewing at minutes 4 and 2", history, value, observed, changed)
	}
}

func (s sizes) admissionPage() admissionPageCounts {
	return admissionPageCounts{
		Issues:       s.LegionPageIssues,
		Observations: s.LegionPageIssues * observationsPerPageIssue,
		Runs:         s.LegionPageIssues * runsPerLegionIssue,
		PlanNodes:    plannedIssues(s.LegionPageIssues),
	}
}

func plannedIssues(n int) int {
	return n - n/3
}

// TestSeedWritesTheLegionHistoryAtProductionsShape holds the history the seed writes to its
// shape: every table of it holds rows; the issues that carry
// Legion phase work (legion.PhaseWorkKeys, over the whole log) are the worked issues, each with
// its stored row; the open rows are the sizes' count, stand under the page trees' roots alone and
// close as their issues do, and every row names its tree's root as its `tree` names it;
// legion_current holds the newest observation of every field; the
// observations are claim states of the daemon's seven, about 94% of them, beside phases, slots,
// trees and waits, some stored out of time order; the admission blocks read as the daemon's and
// build waiting lines that move and lines that stand; every titled session carries a Legion title
// of the project, one session at least two, the daemon's session none; each issue a session filed
// has one `issue.created`, the create route's payload, and its stored filing; the runs and the
// plans read back through the workflow store, with the tuple counts the rows keep; and the
// admission page (metrics.ReadIssues over the open rows and the filings that name them) is the
// page the sizes lay out, by arithmetic, over most of the project's observations.
// If this test fails because it is brittle, delete it.
func TestSeedWritesTheLegionHistoryAtProductionsShape(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	s := newSizes(0.001)
	s.LegionIssues, s.LegionPageIssues, s.LegionLargeTree = 6, 5, 2
	s.LegionOpenRows, s.LegionAdmissionBlocks, s.LegionStrayFilings = 3, 4, 1
	run, err := seed(ctx, seedStoreOf(t, database), s, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	l := run.legion
	project := run.plan.projects[legionProject].Key
	worked := make([]string, len(l.issues))
	for w := range l.issues {
		worked[w] = run.plan.issues[l.first+w].Key
	}
	keyStrings := func(query string, args ...any) []string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, query, args...)
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return keys
	}
	count := func(query string, args ...any) int {
		t.Helper()
		var counted int
		if err := database.Pool.QueryRow(ctx, query, args...).Scan(&counted); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return counted
	}

	t.Run("every Legion table holds rows", func(t *testing.T) {
		counts, err := rowCountsOf(database)
		if err != nil {
			t.Fatal(err)
		}
		for _, table := range legionTables {
			if counts[table] == 0 {
				t.Errorf("%s holds no row after the seed", table)
			}
			t.Logf("%s: %d rows", table, counts[table])
		}
	})

	t.Run("the worked issues are the issues with phase work, each with its stored row", func(t *testing.T) {
		phaseWork, err := legion.PhaseWorkKeys(ctx, database.Pool)
		if err != nil {
			t.Fatal(err)
		}
		want := slices.Sorted(slices.Values(worked))
		if got := slices.Sorted(maps.Keys(phaseWork)); !slices.Equal(got, want) {
			t.Errorf("%d issues carry Legion phase work and Legion worked %d: %v against %v", len(got), len(want), got, want)
		}
		if got := keyStrings(`select issue_key from issue_facts where project_key = $1 order by issue_key`, project); !slices.Equal(got, want) {
			t.Errorf("issue_facts holds rows of %v, not of the %d worked issues %v", got, len(want), want)
		}
		if computed := count(`select computed_rows from issue_facts_computed where project_key = $1`, project); computed != len(worked) {
			t.Errorf("the project's whole-read record counts %d rows, not %d", computed, len(worked))
		}
	})

	t.Run("the open rows stand under the page trees' roots and every row under its tree's root", func(t *testing.T) {
		if open := count(`select count(*) from issue_facts where project_key = $1 and closed_at is null`, project); open != s.LegionOpenRows {
			t.Errorf("%d stored rows are open, not the sizes' %d", open, s.LegionOpenRows)
		}
		if roots := count(`select count(distinct root_key) from issue_facts where project_key = $1 and closed_at is null`, project); roots != s.legionPageTrees() {
			t.Errorf("the open rows stand in %d trees, not the %d page trees", roots, s.legionPageTrees())
		}
		if moved := count(`select count(*) from issue_facts f join issues i on i.key = f.issue_key
			where f.closed_at is distinct from i.closed_at`); moved != 0 {
			t.Errorf("%d stored rows close otherwise than their issues", moved)
		}
		current, err := legion.ReadCurrent(ctx, database.Pool, project)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := database.Pool.Query(ctx, `select issue_key, root_key from issue_facts where project_key = $1`, project)
		if err != nil {
			t.Fatal(err)
		}
		var key, root string
		if _, err := pgx.ForEachRow(rows, []any{&key, &root}, func() error {
			if reported := current.Reported[key]; reported != root {
				t.Errorf("%s's row stands under %s and its `tree` names %q", key, root, reported)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("legion_current holds the newest observation of every field", func(t *testing.T) {
		if differ := count(`
			select count(*) from (
				select distinct on (project, issue_key, field) project, issue_key, field, value, observed_at
				from legion_observations order by project, issue_key, field, observed_at desc) newest
			full join legion_current current using (project, issue_key, field)
			where current.value is distinct from newest.value or current.observed_at is distinct from newest.observed_at`); differ != 0 {
			t.Errorf("legion_current differs from the newest observation of %d fields", differ)
		}
	})

	t.Run("the observations are the daemon's fields, some stored out of time order", func(t *testing.T) {
		var claims, total, phases, slots, trees, waits int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) filter (where field like 'claim.%' or field like 'in\_turn.%'), count(*),
			       count(*) filter (where field = $2), count(*) filter (where field = $3),
			       count(*) filter (where field = $4), count(*) filter (where field = $5)
			from legion_observations where project = $1 and issue_key <> ''
		`, project, legion.FieldPhase, legion.FieldSlot, legion.FieldTree, legion.FieldWaitingOn).
			Scan(&claims, &total, &phases, &slots, &trees, &waits); err != nil {
			t.Fatal(err)
		}
		if want := s.legionObservations() - s.LegionAdmissionBlocks - legionSettingsObservations; total != want {
			t.Errorf("the worked issues hold %d observations, not the sizes' %d", total, want)
		}
		if share := float64(claims) / float64(total); share < 0.92 || share > 0.96 {
			t.Errorf("%.3f of the issues' observations are claim words and turns, not about 94%%", share)
		}
		if phases == 0 || slots == 0 || trees != len(worked) || waits == 0 {
			t.Errorf("the issues hold %d phases, %d slots, %d trees and %d waits; want each, and one tree an issue", phases, slots, trees, waits)
		}
		if words := keyStrings(`select distinct value #>> '{}' from legion_observations
			where project = $1 and field like 'claim.%' order by 1`, project); !slices.Equal(words, slices.Sorted(slices.Values(legionClaimWords))) {
			t.Errorf("the claims take the words %v, not the daemon's %v", words, legionClaimWords)
		}
		if turns := keyStrings(`select distinct value::text from legion_observations
			where project = $1 and field like 'in\_turn.%' order by 1`, project); !slices.Equal(turns, []string{"false", "true"}) {
			t.Errorf("the claims' turns take %v, want false and true", turns)
		}
		if late := count(`select count(*) from (
				select observed_at < lag(observed_at) over (partition by issue_key order by id) as late
				from legion_observations where project = $1 and issue_key <> '') o
			where late`, project); late == 0 {
			t.Error("no observation was stored after one observed later than it, so ids and times run in one order")
		}
	})

	t.Run("the admission blocks build waiting lines that move and lines that stand", func(t *testing.T) {
		blocks := keyStrings(`select value::text from legion_observations
			where project = $1 and issue_key = $2 and field = $3 order by observed_at`, project, legion.AdmissionKey, legion.FieldAdmission)
		if len(blocks) != s.LegionAdmissionBlocks {
			t.Errorf("the project holds %d admission blocks, not the sizes' %d", len(blocks), s.LegionAdmissionBlocks)
		}
		var moved, stood int
		var before *legion.Admission
		for index, value := range blocks {
			block := legion.AdmissionOf([]byte(value))
			if block == nil || block.Cap == nil || len(block.Waiting) == 0 {
				t.Errorf("admission block %d reads as no daemon's block: %s", index, value)
				continue
			}
			switch {
			case before == nil:
			case slices.Equal(before.Waiting, block.Waiting) && slices.EqualFunc(before.Blocked, block.Blocked, func(x, y legion.BlockedIssue) bool {
				return x.Issue == y.Issue && slices.Equal(x.BlockedBy, y.BlockedBy)
			}):
				stood++
			default:
				moved++
			}
			before = block
		}
		if moved == 0 || stood == 0 {
			t.Errorf("of the admission blocks after the first, %d moved the waiting line and %d left it; want both", moved, stood)
		}
	})

	t.Run("the sessions carry Legion titles and each filing its issue.created", func(t *testing.T) {
		rows, err := database.Pool.Query(ctx, `
			select actor->>'id', actor->'origin'->>'session_title' from events
			where actor->>'kind' = 'session' and coalesce(actor->'origin'->>'session_title', '') <> ''
			group by 1, 2`)
		if err != nil {
			t.Fatal(err)
		}
		titles := map[string]int{}
		var session, title string
		if _, err := pgx.ForEachRow(rows, []any{&session, &title}, func() error {
			if parsed, ok := legion.WorkerTitle(title); !ok || !parsed.OfProject(project) {
				t.Errorf("session %s carries %q, which is no title of a Legion role of %s", session, title, project)
			}
			titles[session]++
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		retitled := 0
		for _, held := range titles {
			if held > 1 {
				retitled++
			}
		}
		if len(titles) == 0 || retitled == 0 {
			t.Errorf("%d sessions carry a Legion title and %d of them more than one; want sessions, and one retitled", len(titles), retitled)
		}
		daemon := cipheroauth.LegionDaemonSessionPrefix + project
		if !legion.DaemonSession(daemon) {
			t.Fatalf("%s is no session the Legion daemon writes as", daemon)
		}
		if wrote := count(`select count(*) from events where actor->>'kind' = 'session' and actor->>'id' = $1 and not actor ? 'origin'`, daemon); wrote == 0 {
			t.Errorf("the daemon's session %s wrote no untitled event", daemon)
		}

		type filing struct {
			at          time.Time
			role, filer string
		}
		filings := map[string]filing{}
		rows, err = database.Pool.Query(ctx, `select issue_key, filed_at, filer_role, filer_issue from issue_filings where project_key = $1`, project)
		if err != nil {
			t.Fatal(err)
		}
		var key string
		var stored filing
		if _, err := pgx.ForEachRow(rows, []any{&key, &stored.at, &stored.role, &stored.filer}, func() error {
			filings[key] = stored
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		rows, err = database.Pool.Query(ctx, `
			select issue_key, seq, created_at, actor->'origin'->>'session_title', payload::text from events
			where type = 'issue.created' and actor->>'kind' = 'session' order by id`)
		if err != nil {
			t.Fatal(err)
		}
		created := map[string]bool{}
		var seq int
		var at time.Time
		var payload string
		if _, err := pgx.ForEachRow(rows, []any{&key, &seq, &at, &title, &payload}, func() error {
			if created[key] {
				t.Errorf("%s has more than one issue.created by a session", key)
			}
			created[key] = true
			stored, held := filings[key]
			switch {
			case !held:
				t.Errorf("%s's issue.created by a session has no stored filing", key)
			case !stored.at.Equal(at) || title != legionTitle(stored.role, stored.filer):
				t.Errorf("%s was filed at %s by %q, and its filing names %s by the %s of %s", key, at, title, stored.at, stored.role, stored.filer)
			}
			decoder := json.NewDecoder(bytes.NewReader([]byte(payload)))
			decoder.DisallowUnknownFields()
			var read model.IssueEventPayload
			if err := decoder.Decode(&read); err != nil {
				t.Errorf("%s's issue.created does not decode as the create route's payload: %v\n%s", key, err, payload)
			} else if read.Key != key || read.Status != model.IssueStatusTriage || read.LastSeq != seq || seq != 1 || read.ClosedAt != nil {
				t.Errorf("%s's issue.created at seq %d names issue %s in %s, last_seq %d and closed_at %v", key, seq, read.Key, read.Status, read.LastSeq, read.ClosedAt)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if len(created) != len(filings) || len(created) != len(l.filings) {
			t.Errorf("%d issues have an issue.created by a session and %d a stored filing; the history files %d", len(created), len(filings), len(l.filings))
		}
	})

	t.Run("the runs and the plans read back through the workflow store", func(t *testing.T) {
		runs, err := workflowstore.IssuesStepReads(ctx, database.Pool, worked)
		if err != nil {
			t.Fatal(err)
		}
		plans, err := workflowstore.IssuesPlans(ctx, database.Pool, worked)
		if err != nil {
			t.Fatal(err)
		}
		stored := map[string]legionTupleCounts{}
		rows, err := database.Pool.Query(ctx, `select issue_key, plan_tuples, run_tuples from issue_facts where project_key = $1`, project)
		if err != nil {
			t.Fatal(err)
		}
		var key string
		var counts legionTupleCounts
		if _, err := pgx.ForEachRow(rows, []any{&key, &counts.plan, &counts.run}, func() error {
			stored[key] = counts
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		outside := 0
		for w, key := range worked {
			revision, err := workflowstore.IssueRunsRevision(ctx, database.Pool, key)
			if err != nil {
				t.Fatal(err)
			}
			if len(runs[key]) != runsPerLegionIssue || revision != stored[key].run || revision == 0 {
				t.Errorf("%s holds %d runs of %d tuples, and its row counts %d; want %d runs", key, len(runs[key]), revision, stored[key].run, runsPerLegionIssue)
			}
			for _, step := range runs[key] {
				if step.Role == "checker" && step.StartedAt != nil {
					outside++
				}
			}
			plan, planned := plans[key]
			var planTuples int64
			if err := database.Pool.QueryRow(ctx, `select count(*) from workflow_tuples part
				join workflow_tuples tuple on tuple.from_kind = part.from_kind and tuple.from_id = part.from_id
				where part.to_kind = '`+workflowstore.KindIssue+`' and part.to_id = $1 and part.kind = '`+workflowstore.RelationPartOf+`'
					and part.from_kind = '`+workflowstore.KindPlan+`' and part.asserted`, key).Scan(&planTuples); err != nil {
				t.Fatal(err)
			}
			switch {
			case planned != l.planned(w):
				t.Errorf("%s holds a plan %t, and the history plans it %t", key, planned, l.planned(w))
			case planned && (len(plan.Versions) != planVersionsPerNode || planTuples != stored[key].plan):
				t.Errorf("%s's plan holds %d versions of %d tuples, and its row counts %d; want %d versions", key, len(plan.Versions), planTuples, stored[key].plan, planVersionsPerNode)
			}
		}
		if outside == 0 {
			t.Error("no run is of a role outside Legion's own")
		}
	})

	t.Run("the admission page is the page the sizes lay out", func(t *testing.T) {
		open := keyStrings(`select issue_key from issue_facts where project_key = $1 and closed_at is null order by issue_key`, project)
		filed := keyStrings(`select issue_key from issue_filings
			where project_key = $1 and (issue_key = any($2) or filer_issue = any($2)) order by issue_key`, project, open)
		population, err := metrics.ReadIssues(ctx, database.Pool, project, open, filed, legionNow, nil)
		if err != nil {
			t.Fatal(err)
		}
		var scope []string
		var got admissionPageCounts
		for _, key := range population.Keys {
			marks := 0
			for _, field := range population.Issues[key].Observed {
				marks += len(field)
			}
			if marks > 0 {
				scope = append(scope, key)
				got.Observations += marks
			}
		}
		got.Issues = len(scope)
		if err := database.Pool.QueryRow(ctx, `
			select count(*) filter (where from_kind = $2), count(*) filter (where from_kind = $3) from workflow_tuples
			where to_kind = $4 and to_id = any($1) and kind = $5 and asserted
		`, scope, workflowstore.KindStep, workflowstore.KindPlan, workflowstore.KindIssue, workflowstore.RelationPartOf).
			Scan(&got.Runs, &got.PlanNodes); err != nil {
			t.Fatal(err)
		}
		var page []string
		for w, issue := range l.issues {
			if issue.page {
				page = append(page, worked[w])
			}
		}
		slices.Sort(scope)
		slices.Sort(page)
		if !slices.Equal(scope, page) {
			t.Errorf("the facts read widened the %d open rows to %v, not to the page trees %v", len(open), scope, page)
		}
		if want := s.admissionPage(); got != want || l.page() != want {
			t.Errorf("the admission page holds %+v, the sizes' arithmetic gives %+v and the history's trees %+v", got, want, l.page())
		}
		total := count(`select count(*) from legion_observations where project = $1`, project)
		if total != s.legionObservations() {
			t.Errorf("the project holds %d observations, not the sizes' %d", total, s.legionObservations())
		}
		share := float64(got.Observations) / float64(total)
		if share < 0.9 {
			t.Errorf("the admission page holds %.3f of the project's observations, not most of them", share)
		}
		t.Logf("the admission page of %d open rows and %d filings: %d issues, %d of the project's %d observations (%.3f), %d runs, %d plan nodes",
			len(open), len(filed), got.Issues, got.Observations, total, share, got.Runs, got.PlanNodes)
	})
}
