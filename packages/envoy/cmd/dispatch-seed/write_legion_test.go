package main

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// The admission page production INFRA's Legion facts consumer read: its 806 open rows widened to
// their trees, 2,207 issues holding 936,594 observations, 25,626 runs and 1,417 plan nodes. The
// seed's admission page of its big project at --scale 1 must reach each figure, rounded to the
// figures below.
const (
	productionPageIssues       = 2_207
	productionPageObservations = 937_000
	productionPageRuns         = 25_600
	productionPagePlanNodes    = 1_400
)

// TestTheLargestProjectsAdmissionPageAtScaleOneIsAtLeastProductions computes the admission page of
// the big project at --scale 1 twice, from the sizes alone by arithmetic (sizes.admissionPage) and
// by counting the trees the Legion history lays out at those sizes (legionPlan.page), and holds the
// two to each other and each of the page's four counts to at least production's: 2,207 issues,
// 937,000 observations, 25,600 runs and 1,400 plan nodes. It holds the rest of the history at that
// scale to production INFRA's shape per worked issue too: 3,423 worked issues, about 294
// observations and about 94% of them claim states, about 24% of the rows open, every open row in a
// page tree and every page tree holding one, and the page's share of the project's observations
// about 93%, as INFRA's 936,594 of 1,007,969. It reads no database.
func TestTheLargestProjectsAdmissionPageAtScaleOneIsAtLeastProductions(t *testing.T) {
	t.Parallel()
	s := newSizes(1)
	page := s.admissionPage()
	l := newLegionPlan(s)
	t.Logf("the admission page of %d open rows at --scale 1: %d issues, %d observations, %d runs, %d plan nodes; the project holds %d observations",
		s.LegionOpenRows, page.Issues, page.Observations, page.Runs, page.PlanNodes, s.legionObservations())
	if laid := l.page(); laid != page {
		t.Errorf("the trees the Legion history lays out hold a page of %+v, and the sizes' arithmetic gives %+v", laid, page)
	}
	for _, count := range []struct {
		name         string
		got, atLeast int
	}{
		{"issues", page.Issues, productionPageIssues},
		{"observations", page.Observations, productionPageObservations},
		{"runs", page.Runs, productionPageRuns},
		{"plan nodes", page.PlanNodes, productionPagePlanNodes},
	} {
		if count.got < count.atLeast {
			t.Errorf("the admission page at --scale 1 holds %d %s, below production's %d", count.got, count.name, count.atLeast)
		}
	}

	if s.LegionIssues != 3_423 {
		t.Errorf("the big project holds %d worked issues at --scale 1, not INFRA's 3,423", s.LegionIssues)
	}
	worked := s.legionObservations() - s.LegionAdmissionBlocks - legionSettingsObservations
	if perIssue := float64(worked) / float64(s.LegionIssues); perIssue < 293 || perIssue > 295 {
		t.Errorf("a worked issue holds %.1f observations on average, not about 294", perIssue)
	}
	claims := s.LegionPageIssues*(observationsPerPageIssue*legionClaimShare/100) +
		(s.LegionIssues-s.LegionPageIssues)*(observationsPerClosedIssue*legionClaimShare/100)
	if share := float64(claims) / float64(worked); share < 0.93 || share > 0.95 {
		t.Errorf("%.3f of the worked issues' observations are claim states, not about 94%%", share)
	}
	if share := float64(s.LegionOpenRows) / float64(s.LegionIssues); share < 0.235 || share > 0.245 {
		t.Errorf("%.3f of the stored rows are open, not about 24%%", share)
	}
	if share := float64(page.Observations) / float64(s.legionObservations()); share < 0.92 || share > 0.95 {
		t.Errorf("the page holds %.3f of the project's observations, not about 93%%", share)
	}
	if len(l.open) != s.LegionOpenRows {
		t.Errorf("the history lays out %d open rows, not the sizes' %d", len(l.open), s.LegionOpenRows)
	}
	holding := map[int]bool{}
	for _, w := range l.open {
		if !l.issues[w].page {
			t.Errorf("worked issue %d holds an open row outside the page trees", w)
		}
		holding[l.issues[w].tree] = true
	}
	for index, tree := range l.trees {
		if tree.page != holding[index] {
			t.Errorf("tree %d (root %d, %d issues) is a page tree %t and holds an open row %t", index, tree.root, tree.size, tree.page, holding[index])
		}
	}
}

// TestTheLegionHistoryStaysInsideTheBigProjectAtEveryScale holds each profile's sizes to the
// history newLegionPlan can lay out: Legion works no hub, and every filing names an issue of the
// big project. Each profile's big project holds one issue, its hub, at a small enough scale:
// --scale 0.0001 for the default profile, and --scale 0.0002 for expert-press, which sets the big
// project after newSizes sizes the history.
func TestTheLegionHistoryStaysInsideTheBigProjectAtEveryScale(t *testing.T) {
	t.Parallel()
	for _, profile := range []struct {
		name  string
		sizes func(float64) sizes
	}{
		{"default", newSizes},
		{expertPressProfile, newExpertPressSizes},
	} {
		for _, scale := range []float64{0.0001, 0.0002, 0.001, 0.01, 1} {
			s := profile.sizes(scale)
			l := newLegionPlan(s)
			if s.LegionIssues > 0 && l.first < 1 {
				t.Errorf("%s at --scale %v: Legion works plan issue %d, the big project's hub", profile.name, scale, l.first)
			}
			for index, filing := range l.filings {
				if index < 0 || index >= s.BigProjectIssues {
					t.Errorf("%s at --scale %v: a filing names plan issue %d, outside the big project's %d issues",
						profile.name, scale, index, s.BigProjectIssues)
				}
				if filing.filer < 0 || filing.filer >= len(l.issues) {
					t.Errorf("%s at --scale %v: plan issue %d's filer is worked issue %d of %d",
						profile.name, scale, index, filing.filer, len(l.issues))
				}
			}
		}
	}
}

// legionTables are the tables the Legion history fills, beside the two the events' triggers fill
// from the sessions it gives the log (issue_sessions, session_titles).
var legionTables = []string{
	"legion_settings", "legion_observations", "legion_current", "workflow_nodes", "workflow_tuples",
	"issue_facts", "issue_facts_computed", "issue_filings", "issue_sessions", "session_titles",
}

// TestSeedWritesTheLegionHistoryAtProductionsShape seeds a fresh database at testScale and holds
// the Legion history it writes to its shape: every table of it holds rows; the issues that carry
// Legion phase work (legion.PhaseWorkKeys, over the whole log) are the worked issues, each with
// its stored row; the open rows are the sizes' count, stand under the page trees' roots alone and
// close as their issues do, and every row names its tree's root as its `tree` names it;
// legion_current holds the newest observation of every field, as its trigger keeps it; the
// observations are claim states of the daemon's seven, about 94% of them, beside phases, slots,
// trees and waits, some stored out of time order; the admission blocks read as the daemon's and
// build waiting lines that move and lines that stand; every titled session carries a Legion title
// of the project, one session at least two, the daemon's session none; each issue a session filed
// has one `issue.created`, the create route's payload, and its stored filing; the runs and the
// plans read back through the workflow store, with the tuple counts the rows keep; and the
// admission page the facts consumer reads (metrics.ReadIssues over the open rows and the filings
// a pass computes with them) is the page the sizes lay out, by arithmetic, over most of the
// project's observations.
func TestSeedWritesTheLegionHistoryAtProductionsShape(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	run := seedAtOnce(t, testScale, database)[0]
	s, l := run.sizes, run.legion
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
			case legion.SameLine(before, block):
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
		daemon := ciphertoken.LegionDaemonSessionPrefix + project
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
		runs, err := workflowstore.IssuesSteps(ctx, database.Pool, worked)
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
			held := runs[key]
			if len(held.Steps) != runsPerLegionIssue || held.Tuples != stored[key].run || held.Tuples == 0 {
				t.Errorf("%s holds %d runs of %d tuples, and its row counts %d; want %d runs", key, len(held.Steps), held.Tuples, stored[key].run, runsPerLegionIssue)
			}
			for _, step := range held.Steps {
				if step.Role == "checker" && step.StartedAt != nil {
					outside++
				}
			}
			plan, planned := plans[key]
			switch {
			case planned != l.planned(w):
				t.Errorf("%s holds a plan %t, and the history plans it %t", key, planned, l.planned(w))
			case planned && (len(plan.Versions) != planVersionsPerNode || plan.Tuples != stored[key].plan):
				t.Errorf("%s's plan holds %d versions of %d tuples, and its row counts %d; want %d versions", key, len(plan.Versions), plan.Tuples, stored[key].plan, planVersionsPerNode)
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
