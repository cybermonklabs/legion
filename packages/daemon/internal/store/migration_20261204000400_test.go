package store

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// treeRunVersion is the migration's stamp, so tests can build a database through it or stop just
// below it without assuming which migrations shipped in the same release.
const treeRunVersion = 20261204000400

// treeRunRelease names the release whose way back the migration's header carries, as a failure to
// read that block names it.
const treeRunRelease = "the release that reads the tree's run"

// releaseWayBack is the way back a migration's header carries for its release: the migration's
// version, and the release's name, by which a failure to read or run that block names it.
type releaseWayBack struct {
	version int
	release string
}

// runTheWaysBackInOrder runs on conn the way back of each of wayBacks, in the order given, and
// fails the test at the first that fails, naming the way back it ran after.
func runTheWaysBackInOrder(t *testing.T, conn *wayBackConn, wayBacks ...releaseWayBack) {
	t.Helper()
	after := ""
	for _, wayBack := range wayBacks {
		if _, err := conn.run(t, wayBackOf(t, wayBack.version, wayBack.release), ""); err != nil {
			if after == "" {
				t.Fatalf("run the way back of %s, the first of them: %v", wayBack.release, err)
			}
			t.Fatalf("run the way back of %s, which runs after the way back of %s: %v", wayBack.release, after, err)
		}
		after = wayBack.release
	}
}

// runTheClaimTokenWaysBack runs three ways back on conn in this order:
// 20261203182606_release_suspends_claims, which marks a release's claims by their tokens;
// 20261203182604_pod_resume_claim, which keys a pod resume by its claim; and
// 20261203131223_step_suspension_and_delivery_agent, which marks a claim's step suspension and
// records a delivery's agent. Callers run these before their other selected ways back.
// This helper does not run the guide's full rollback sequence: #6145's release, including
// 20261128145838_idle_decline_claim and 20261128145835_pod_wake_backstop_claim, shipped after these
// three, so the guide runs its ways back before them.
func runTheClaimTokenWaysBack(t *testing.T, conn *wayBackConn) {
	t.Helper()
	runTheWaysBackInOrder(t, conn,
		releaseWayBack{releaseSuspendsClaimsVersion, releaseSuspendsClaimsRelease},
		releaseWayBack{podResumeClaimVersion, podResumeClaimRelease},
		releaseWayBack{stepSuspensionVersion, stepSuspensionRelease},
	)
}

// runTheWaysBackFromTheTreeRunThroughTheTaskCopies runs these ways back on conn in the order
// given: tree run, delivery branch, waited starts, step wait, held task, claim session agent,
// phase step key, outbox kinds, stacked merge record, branch refusals, pull requests by task, then
// task copies. Each caller runs runTheClaimTokenWaysBack before this helper.
// These are selected higher-stamped migrations, not the guide's full rollback sequence: the
// lower-stamped claim backstop and idle decline migrations remain applied. The tree run's way
// back must precede block B of the done-by-checks way back, which drops issues.tree_generation,
// a column the functions the tree run's migration writes read.
func runTheWaysBackFromTheTreeRunThroughTheTaskCopies(t *testing.T, conn *wayBackConn) {
	t.Helper()
	runTheWaysBackInOrder(t, conn,
		releaseWayBack{treeRunVersion, treeRunRelease},
		releaseWayBack{deliveryBranchVersion, deliveryBranchRelease},
		releaseWayBack{waitedStartsVersion, waitedStartsRelease},
		releaseWayBack{stepWaitVersion, stepWaitRelease},
		releaseWayBack{taskHeldVersion, taskHeldRelease},
		releaseWayBack{claimSessionAgentVersion, claimSessionAgentRelease},
		releaseWayBack{phaseStepKeyVersion, phaseStepKeyRelease},
		releaseWayBack{migrations.OutboxKinds, outboxKindsRelease},
		releaseWayBack{mergedIntoIssueBaseVersion, "the release that records stacked merges"},
		releaseWayBack{branchRefusalsVersion, branchRefusalsRelease},
		releaseWayBack{pullRequestsByTaskVersion, pullRequestsByTaskRelease},
		releaseWayBack{migrations.TaskCopies, taskCopiesRelease},
	)
}

// treeRunCredits is each item of carried that design_news_credits counts, as `issue audience`.
func treeRunCredits(t *testing.T, store *Store, carried string) []string {
	t.Helper()
	return rowsAsText(t, store, fmt.Sprintf(`select issue || ' ' || audience from design_news_credits('%s'::jsonb) order by issue, audience`, carried))
}

// The migration sets each row's tree_generation again from its generation, and has the design
// news functions and the step's run witness read the tree's run on the root. The test migrates
// through treeRunVersion-1 and seeds rows that simulate a daemon from before 20261201223437
// leaving tree_generation behind generation: the root stands at generation 3 with tree_generation
// 1, and its child at generation 2 with tree_generation 1. After the
// migration each row's tree_generation is its generation. A next change of the root then raises
// the root's generation to 4 and leaves its tree's run at 3. An item told to the tree's architect on
// the root at the tree's run counts, and so does a holder's item on the child at its own generation
// and the tree's run: the root's next change ends no run of either. A holder's item on the root at
// its old generation counts no more, and an item that names the root's new generation as the tree's
// run counts nothing, since the tree's run is 3. The witness of the child's step names the tree's
// run as its root generation, and the one design_news_current left is the four-argument one.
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

// The way back of the release that reads the tree's run, run as the migration's header and its
// rollback file, docs/rollbacks/20261204000400_tree_run.md, carry it: one transaction, here on a
// connection of its own. The store holds a root on its next change, at generation 4 with its tree's
// run at 3, a child at work, and for the child a suspension, a release and a workspace check that
// name the tree's run 3, beside a notice of the release before. The way back gives each of the three
// pod rows the tree generation the release before reads, the root's generation 4, keeps the notice
// and every issue as it was, tree_generation included, and leaves the schema of every migration
// below treeRunVersion, including the four from 20261204000100_task_held to
// 20261204000300_delivery_branch. The test migrates through treeRunVersion, runs only this
// migration's way back twice, and compares against treeRunVersion-1. Both databases keep the
// lower-stamped claim backstop and idle decline migrations; this is not a full release rollback.
// The second run checks that the block leaves the same store with no error. The roll forward
// then reapplies only this migration, and each row's tree_generation is set again from its
// generation.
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
	lines := strings.Split(strings.TrimSpace(block), "\n")
	if len(lines) < 3 || lines[0] != "begin;" || lines[len(lines)-1] != "commit;" {
		t.Fatalf("the way back of %s is not one transaction:\n%s", treeRunRelease, block)
	}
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
