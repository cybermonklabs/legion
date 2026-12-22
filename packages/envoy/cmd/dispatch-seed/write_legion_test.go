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

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// legionTables are the tables the Legion history fills, beside the two the events' triggers fill
// from the sessions it gives the log (issue_sessions, session_titles).
var legionTables = []string{
	"legion_settings", "legion_current", "workflow_nodes", "workflow_tuples", "issue_sessions", "session_titles",
}

// TestSeedWritesTheLegionHistoryAtProductionsShape holds the history the seed writes to its
// shape: every table of it holds rows; the issues that carry
// Legion phase work (legion.PhaseWorkKeys, over the whole log) are the worked issues; the open
// ones are the sizes' count, and every worked issue's `tree` names its tree's root;
// legion_current holds the newest of the history's observations of every field, changed when it
// was observed; the observations are claim states of the daemon's seven, about 94% of them,
// beside phases, slots, trees and waits; the admission blocks read as the daemon's and build
// waiting lines that move and lines that stand; every titled session carries a Legion title of
// the project, one session at least two, the daemon's session none; each issue a session filed
// has one `issue.created`, the create route's payload, by the filer the history names; the runs
// and the plans read back through the workflow store; and the admission page the trees lay out is
// the page the sizes lay out, by arithmetic, over most of the project's observations.
func TestSeedWritesTheLegionHistoryAtProductionsShape(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	// Keep a closed issue, a large and a small page tree, an open non-root, and an
	// out-of-tree filing. Four blocks include a changed waiting line and a repeated
	// one. The rest of the database can stay small; none of its counts set that shape.
	s := newSizes(0.001)
	s.LegionIssues, s.LegionPageIssues, s.LegionLargeTree = 6, 5, 2
	s.LegionOpenRows, s.LegionAdmissionBlocks, s.LegionStrayFilings = 3, 4, 1
	run, err := seed(ctx, database, s, io.Discard)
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
	var observed [][]any
	for w := range l.issues {
		observed = append(observed, run.legionObservationRows(project, w)...)
	}
	projectRows, err := run.legionProjectObservationRows(project)
	if err != nil {
		t.Fatal(err)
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

	t.Run("the worked issues are the issues with phase work", func(t *testing.T) {
		phaseWork, err := legion.PhaseWorkKeys(ctx, database.Pool)
		if err != nil {
			t.Fatal(err)
		}
		want := slices.Sorted(slices.Values(worked))
		if got := slices.Sorted(maps.Keys(phaseWork)); !slices.Equal(got, want) {
			t.Errorf("%d issues carry Legion phase work and Legion worked %d: %v against %v", len(got), len(want), got, want)
		}
	})

	t.Run("the open issues are the sizes' count and every issue names its tree's root", func(t *testing.T) {
		if open := count(`select count(*) from issues where key = any($1) and closed_at is null`, worked); open != s.LegionOpenRows {
			t.Errorf("%d worked issues are open, not the sizes' %d", open, s.LegionOpenRows)
		}
		current, err := legion.ReadCurrent(ctx, database.Pool, project)
		if err != nil {
			t.Fatal(err)
		}
		for w, key := range worked {
			root := run.plan.issues[l.first+l.trees[l.issues[w].tree].root].Key
			if reported := current.Reported[key]; reported != root {
				t.Errorf("%s stands under %s and its `tree` names %q", key, root, reported)
			}
		}
	})

	t.Run("legion_current holds the newest observation of every field", func(t *testing.T) {
		type point struct{ issue, field string }
		type value struct {
			value string
			at    time.Time
		}
		want := map[point]value{}
		for _, row := range slices.Concat(observed, projectRows) {
			key := point{row[1].(string), row[2].(string)}
			if held, seen := want[key]; !seen || row[4].(time.Time).After(held.at) {
				want[key] = value{row[3].(string), row[4].(time.Time)}
			}
		}
		rows, err := database.Pool.Query(ctx, `select issue_key, field, value::text, observed_at, changed_at
			from legion_current where project = $1`, project)
		if err != nil {
			t.Fatal(err)
		}
		got := map[point]value{}
		var issue, field, held string
		var at time.Time
		var changed *time.Time
		if _, err := pgx.ForEachRow(rows, []any{&issue, &field, &held, &at, &changed}, func() error {
			if changed == nil || !changed.Equal(at) {
				t.Errorf("%s's %s was observed at %s and changed at %v; want the one moment", issue, field, at, changed)
			}
			var canonical any
			if err := json.Unmarshal([]byte(held), &canonical); err != nil {
				t.Errorf("%s's %s holds %s, which is no JSON value: %v", issue, field, held, err)
			}
			got[point{issue, field}] = value{held, at.UTC()}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if len(got) != len(want) {
			t.Errorf("legion_current holds %d fields of %s, and the history observes %d", len(got), project, len(want))
		}
		for key, newest := range want {
			stored, held := got[key]
			var a, b any
			_ = json.Unmarshal([]byte(stored.value), &a)
			_ = json.Unmarshal([]byte(newest.value), &b)
			aText, _ := json.Marshal(a)
			bText, _ := json.Marshal(b)
			if !held || !stored.at.Equal(newest.at) || !bytes.Equal(aText, bText) {
				t.Errorf("%s's %s holds %+v, not its newest observation %+v", key.issue, key.field, stored, newest)
			}
		}
	})

	t.Run("the observations are the daemon's fields", func(t *testing.T) {
		var claims, phases, slots, trees, waits int
		states := map[string]bool{}
		for _, row := range observed {
			switch field := row[2].(string); {
			case len(field) > len(legion.ClaimFieldPrefix) && field[:len(legion.ClaimFieldPrefix)] == legion.ClaimFieldPrefix:
				claims++
				var state string
				if err := json.Unmarshal([]byte(row[3].(string)), &state); err != nil {
					t.Fatalf("a claim observation holds %s: %v", row[3], err)
				}
				states[state] = true
			case field == legion.FieldPhase:
				phases++
			case field == legion.FieldSlot:
				slots++
			case field == legion.FieldTree:
				trees++
			case field == legion.FieldWaitingOn:
				waits++
			}
		}
		total := len(observed)
		if want := s.legionObservations() - s.LegionAdmissionBlocks - legionSettingsObservations; total != want {
			t.Errorf("the worked issues hold %d observations, not the sizes' %d", total, want)
		}
		if share := float64(claims) / float64(total); share < 0.92 || share > 0.96 {
			t.Errorf("%.3f of the issues' observations are claim states, not about 94%%", share)
		}
		if phases == 0 || slots == 0 || trees != len(worked) || waits == 0 {
			t.Errorf("the issues hold %d phases, %d slots, %d trees and %d waits; want each, and one tree an issue", phases, slots, trees, waits)
		}
		if got := slices.Sorted(maps.Keys(states)); !slices.Equal(got, slices.Sorted(slices.Values(legionClaimStates))) {
			t.Errorf("the claims take the states %v, not the daemon's %v", got, legionClaimStates)
		}
	})

	t.Run("the admission blocks build waiting lines that move and lines that stand", func(t *testing.T) {
		var blocks []string
		for _, row := range projectRows {
			if row[1] == legion.AdmissionKey && row[2] == legion.FieldAdmission {
				blocks = append(blocks, row[3].(string))
			}
		}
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
		stored := keyStrings(`select value::text from legion_current where project = $1 and issue_key = $2 and field = $3`,
			project, legion.AdmissionKey, legion.FieldAdmission)
		if len(stored) != 1 || legion.AdmissionOf([]byte(stored[0])) == nil {
			t.Errorf("legion_current holds %v as the project's admission block; want the daemon's newest", stored)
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

		filings := map[string]legionFiling{}
		for index, filing := range l.filings {
			filings[run.plan.issues[index].Key] = filing
		}
		rows, err = database.Pool.Query(ctx, `
			select issue_key, seq, actor->'origin'->>'session_title', payload::text from events
			where type = 'issue.created' and actor->>'kind' = 'session' order by id`)
		if err != nil {
			t.Fatal(err)
		}
		created := map[string]bool{}
		var key, payload string
		var seq int
		if _, err := pgx.ForEachRow(rows, []any{&key, &seq, &title, &payload}, func() error {
			if created[key] {
				t.Errorf("%s has more than one issue.created by a session", key)
			}
			created[key] = true
			filing, held := filings[key]
			switch {
			case !held:
				t.Errorf("%s's issue.created by a session is of no issue the history files", key)
			case title != legionTitle(filing.role, worked[filing.filer]):
				t.Errorf("%s was filed by %q, and the history files it by the %s of %s", key, title, filing.role, worked[filing.filer])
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
		if len(created) != len(l.filings) {
			t.Errorf("%d issues have an issue.created by a session; the history files %d", len(created), len(l.filings))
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
		outside := 0
		for w, key := range worked {
			held := runs[key]
			if len(held.Steps) != runsPerLegionIssue || held.Tuples == 0 {
				t.Errorf("%s holds %d runs of %d tuples; want %d runs", key, len(held.Steps), held.Tuples, runsPerLegionIssue)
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
			case planned && (len(plan.Versions) != planVersionsPerNode || plan.Tuples == 0):
				t.Errorf("%s's plan holds %d versions of %d tuples; want %d versions", key, len(plan.Versions), plan.Tuples, planVersionsPerNode)
			}
		}
		if outside == 0 {
			t.Error("no run is of a role outside Legion's own")
		}
	})

	t.Run("the admission page is the page the sizes lay out", func(t *testing.T) {
		var page []string
		var got admissionPageCounts
		for w, issue := range l.issues {
			if issue.page {
				page = append(page, worked[w])
				got.Observations += len(run.legionObservationRows(project, w))
			}
		}
		got.Issues = len(page)
		if err := database.Pool.QueryRow(ctx, `
			select count(*) filter (where from_kind = $2), count(*) filter (where from_kind = $3) from workflow_tuples
			where to_kind = $4 and to_id = any($1) and kind = $5 and asserted
		`, page, workflowstore.KindStep, workflowstore.KindPlan, workflowstore.KindIssue, workflowstore.RelationPartOf).
			Scan(&got.Runs, &got.PlanNodes); err != nil {
			t.Fatal(err)
		}
		open := keyStrings(`select key from issues where key = any($1) and closed_at is null order by key`, worked)
		if outside := slices.DeleteFunc(slices.Clone(open), func(key string) bool { return slices.Contains(page, key) }); len(outside) > 0 {
			t.Errorf("the open issues %v stand outside the page trees", outside)
		}
		if want := s.admissionPage(); got != want || l.page() != want {
			t.Errorf("the admission page holds %+v, the sizes' arithmetic gives %+v and the history's trees %+v", got, want, l.page())
		}
		total := len(observed) + len(projectRows)
		if total != s.legionObservations() {
			t.Errorf("the history observes %d values of the project, not the sizes' %d", total, s.legionObservations())
		}
		share := float64(got.Observations) / float64(total)
		if share < 0.9 {
			t.Errorf("the admission page holds %.3f of the project's observations, not most of them", share)
		}
		t.Logf("the admission page of %d open issues: %d issues, %d of the project's %d observations (%.3f), %d runs, %d plan nodes",
			len(open), got.Issues, got.Observations, total, share, got.Runs, got.PlanNodes)
	})
}
