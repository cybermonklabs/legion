package store

import (
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
)

const treeRunVersion = 20261204000400

const treeRunRelease = "the release that reads the tree's run"

func runTheWaysBackFromTheTreeRunThroughTheTaskCopies(t *testing.T, conn *wayBackConn) {
	t.Helper()
	runTheWaysBack(t, conn, migrations.TaskCopies-1, treeRunVersion, "ACME")
}

func treeRunCredits(t *testing.T, store *Store, carried string) []string {
	t.Helper()
	return rowsAsText(t, store, fmt.Sprintf(`select issue || ' ' || audience from design_news_credits('%s'::jsonb) order by issue, audience`, carried))
}

func TestTheTreeRunMigrationReadsTheTreesRun(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, treeRunVersion-1)
	execAll(t, store,
		doneByChecksIssue("ACME-1", "ACME-1", "implementing", "in_progress", 3, 1),
		doneByChecksIssue("ACME-2", "ACME-1", "implementing", "in_progress", 2, 1),
	)
	if _, err := store.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate through the tree-run migration: %v", err)
	}
	const runs = `select key || ' ' || generation || ' ' || tree_generation from issues order by key`
	if got, want := rowsAsText(t, store, runs), []string{"ACME-1 3 3", "ACME-2 2 2"}; !slices.Equal(got, want) {
		t.Fatalf("the issues after the migration = %q, want %q: each row's tree_generation set again from its generation", got, want)
	}

	execAll(t, store, `update issues set generation = 4 where key = 'ACME-1'`)
	carried := `{"items": [
		{"issue": "ACME-1", "audience": "architect", "step": "spec", "from": null, "to": 2, "generation": 3, "tree_generation": 3},
		{"issue": "ACME-2", "audience": "holder", "step": "spec", "from": null, "to": 2, "generation": 2, "tree_generation": 3},
		{"issue": "ACME-1", "audience": "holder", "step": "spec", "from": null, "to": 2, "generation": 3, "tree_generation": 3},
		{"issue": "ACME-2", "audience": "holder", "step": "criteria", "from": null, "to": 1, "generation": 2, "tree_generation": 4}]}`
	if got, want := treeRunCredits(t, store, carried), []string{"ACME-1 architect", "ACME-2 holder"}; !slices.Equal(got, want) {
		t.Fatalf("the credits after the root's next change = %q, want %q: the tree's architect and the child's holder run on at the tree's run, 3", got, want)
	}
	if got := rowsAsText(t, store, `select step_run_witness('ACME-2', 'ACME-1') ->> 'root_generation'`); !reflect.DeepEqual(got, []string{"3"}) {
		t.Fatalf("the child's step witness names root generation %v, want the tree's run, 3", got)
	}
	if got := rowsAsText(t, store, `select pronargs::text from pg_proc where proname = 'design_news_current' order by pronargs`); !reflect.DeepEqual(got, []string{"4"}) {
		t.Fatalf("the design_news_current functions take %v arguments, want the four-argument one alone", got)
	}
}

func TestTheWayBackOfTheTreeRun(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, treeRunVersion)
	row := func(kind, issue, payload string) string {
		return fmt.Sprintf(`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('%s', '%s', '%s', 0, now(), '')`, kind, issue, payload)
	}
	execAll(t, store,
		doneByChecksIssue("ACME-1", "ACME-1", "implementing", "in_progress", 4, 3),
		doneByChecksIssue("ACME-2", "ACME-1", "implementing", "in_progress", 1, 1),
		row("issue_suspend", "ACME-2", `{"tree": "ACME-1", "generation": 1, "treeGeneration": 3}`),
		row("issue_release", "ACME-2", `{"tree": "ACME-1", "generation": 1, "treeGeneration": 3}`),
		row("issue_bundle", "ACME-2", `{"tree": "ACME-1", "generation": 1, "treeGeneration": 3, "role": "implementer"}`),
		row("notice", "ACME-1", `{"kind": "worker-died", "role": "implementer"}`),
	)
	const issues = `select row(key, tree, phase, generation, status, tree_generation)::text from issues order by key`
	issuesBefore := rowsAsText(t, store, issues)
	migrated := schemaShape(t, store)
	released := emptyStore(t)
	migrateThrough(t, released, treeRunVersion-1)
	releasedShape := schemaShape(t, released)

	block := wayBackOf(t, treeRunVersion, treeRunRelease)
	conn := openWayBackConn(t, store)
	for run := 1; run <= 2; run++ {
		if _, err := conn.run(t, block, ""); err != nil {
			t.Fatalf("run %d of the way back: %v", run, err)
		}
		const outbox = `select kind || ' ' || issue || ' ' || coalesce(payload->>'treeGeneration', payload->>'kind', '') from outbox order by id`
		if got, want := rowsAsText(t, store, outbox), []string{
			"issue_suspend ACME-2 4", "issue_release ACME-2 4", "issue_bundle ACME-2 4", "notice ACME-1 worker-died",
		}; !slices.Equal(got, want) {
			t.Fatalf("the outbox after run %d of the way back = %q, want %q: each pod row at the root's generation, and the notice as it was", run, got, want)
		}
		if got := rowsAsText(t, store, issues); !reflect.DeepEqual(got, issuesBefore) {
			t.Fatalf("the issues after run %d of the way back = %v, want them as they were: %v", run, got, issuesBefore)
		}
		if got := schemaShape(t, store); !reflect.DeepEqual(got, releasedShape) {
			extra, missing := shapeDiff(got, releasedShape)
			t.Fatalf("the store after run %d of the way back is not the store the release before migrated:\nit holds besides: %q\nit lacks: %q", run, extra, missing)
		}
		if got := timesRecorded(t, store, treeRunVersion); got != 0 {
			t.Fatalf("the migration's version rows after run %d of the way back = %d, want none, so the roll forward applies it again", run, got)
		}
	}

	migrateThrough(t, store, treeRunVersion)
	if got := schemaShape(t, store); !reflect.DeepEqual(got, migrated) {
		extra, missing := shapeDiff(got, migrated)
		t.Fatalf("the store after the roll forward is not the store this release migrated:\nit holds besides: %q\nit lacks: %q", extra, missing)
	}
	if got, want := rowsAsText(t, store, `select key || ' ' || generation || ' ' || tree_generation from issues order by key`),
		[]string{"ACME-1 4 4", "ACME-2 1 1"}; !slices.Equal(got, want) {
		t.Fatalf("the issues after the roll forward = %q, want %q: the migration sets each row's tree_generation again", got, want)
	}
}
