package store

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// branchRefusalsVersion is the version of the migration this file tests, so the test can name the
// store of the release before it whatever lands beside it.
const branchRefusalsVersion = 20261202160500

// branchRefusalsRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const branchRefusalsRelease = "the release that ends a branch row GitHub refuses for good"

// The way back of the release that ends a branch row GitHub refuses for good, run as the
// migration's header and its rollback file, docs/rollbacks/20261202160500_branch_refusals.md, carry
// it: one transaction, here on a connection of its own. The store holds, for two projects, a
// refusal of each issue's branch row and a branch-refused notice in each of the outbox's two notice
// kinds, and beside them rows the release before reads: a notice and a controller notice of other
// kinds, and a branch row. Twenty-four migrations stand above this one by stamp.
// The following is a version-order schema inventory, not a way-back execution sequence:
// 20261202161332_published_controller_notices, 20261203030000_merged_into_issue_base, the outbox
// kinds' 20261203030347, 20261203085337_phase_step_key, 20261203110224_claim_session_agent,
// 20261203131223_step_suspension_and_delivery_agent, 20261203182604_pod_resume_claim,
// 20261203182606_release_suspends_claims, 20261204000100_task_held, 20261204000200_step_wait,
// 20261204000201_waited_starts, 20261204000300_delivery_branch, 20261204000400_tree_run,
// 20261204000500_stacked_merge_snapshots, 20261204085751_cap_prompt,
// 20261205154717_claim_starting_since, 20261205174728_release_cyber_policy_holds,
// 20261205212853_claim_launch_failure_times, 20261205224500_pod_releases_issue_suspending,
// 20261205230000_launch_profile, 20261206053940_sign_off_wake,
// 20261207001429_production_check_of_each_merge, 20261207052802_status_write_ids and
// 20261208143936_step_commits.
// The index of pod releases has no way back and stays. The store is migrated through the outbox
// kinds and no migration above them, so none of phase_step_key, claim_session_agent,
// step_suspension_and_delivery_agent, pod_resume_claim, release_suspends_claims, task_held,
// step_wait, waited_starts, delivery_branch, tree_run, stacked_merge_snapshots, cap_prompt,
// claim_starting_since, release_cyber_policy_holds, claim_launch_failure_times, launch_profile,
// sign_off_wake, production_check_of_each_merge, status_write_ids and step_commits, whose own ways
// back would run before theirs, newest release first. The ways back of the three it holds run
// first: 20261202161332's, whose release reached main after the other two, then the outbox kinds'
// and then 20261203030000's, since the ways back of a rollback run newest release first, whatever
// their stamps. This way back then deletes
// the two branch-refused notices, which the release before does not decode, keeps every other row
// of the outbox and every issue, drops the table and deletes the migration's version row. The store
// is then the store the release before migrated, every migration below this one, which is the store
// that release boots on, but for the order of the outbox's kind check, which the outbox kinds' way
// back writes from the rows of outbox_kinds in the order of their names (withoutTheKindCheck): that
// check must admit the kinds the release before's check admits. The rollback file says each
// statement runs again with no error, so the branch refusals' block runs a second time and must
// leave the store as the first run left it. The roll forward then applies this migration,
// 20261202161332, 20261203030000 and the outbox kinds' again, and no migration above them, which
// the store never held: the table comes back, empty, and the schema is the one this release
// migrated.
//
// The negative controls are the block without `if exists` on its drop, whose second run fails on
// the table the first run dropped, and the block without its delete, after which the outbox still
// holds the two branch-refused notices.
func TestTheWayBackOfBranchRefusals(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, migrations.OutboxKinds)
	queue := func(kind, issue, payload string) string {
		return fmt.Sprintf(`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('%s', '%s', '%s', 0, now(), '')`, kind, issue, payload)
	}
	execAll(t, store,
		doneByChecksIssue("ACME-1", "ACME-1", "implementing", "in_progress", 2, 2),
		doneByChecksIssue("OTHER-1", "OTHER-1", "planning", "in_progress", 1, 1),
		`insert into branch_refusals (issue, generation, row_id, branch_write, kind, reason, refused_at)
			values ('ACME-1', 2, 121, 'move', 'no-node-id', 'read the node id of acme/widgets: GitHub named none', now())`,
		`insert into branch_refusals (issue, generation, row_id, branch_write, kind, reason, refused_at)
			values ('OTHER-1', 1, 122, 'create', 'name-refused', 'the deployment refuses the name legion/OTHER-1', now())`,
		queue("notice", "ACME-1", `{"kind": "branch-refused", "role": "architect", "reason": "GitHub refused the move of legion/ACME-1"}`),
		queue("controller_notice", "OTHER-1", `{"kind": "branch-refused", "reason": "GitHub refused the create of legion/OTHER-1"}`),
		queue("notice", "ACME-1", `{"kind": "worker-died", "role": "implementer"}`),
		queue("controller_notice", "OTHER-1", `{"kind": "held"}`),
		queue("issue_branch", "OTHER-1", `{"generation": 1}`),
	)
	const issues = `select row(key, tree, phase, generation, status)::text from issues order by key`
	issuesBefore := rowsAsText(t, store, issues)
	migrated := schemaShape(t, store)
	released := emptyStore(t)
	migrateThrough(t, released, branchRefusalsVersion-1)
	releasedShape := withoutTheKindCheck(schemaShape(t, released))
	releasedKinds := admittedOutboxKinds(t, released)
	slices.Sort(releasedKinds)

	block := wayBackOf(t, branchRefusalsVersion, branchRefusalsRelease)
	lines := strings.Split(strings.TrimSpace(block), "\n")
	if len(lines) < 3 || lines[0] != "begin;" || lines[len(lines)-1] != "commit;" {
		t.Fatalf("the way back of %s is not one transaction:\n%s", branchRefusalsRelease, block)
	}
	conn := openWayBackConn(t, store)
	runThePublishedControllerNoticesWayBack(t, conn)
	runTheOutboxKindsWayBack(t, conn)
	runTheMergedIntoIssueBaseWayBack(t, conn)
	for run := 1; run <= 2; run++ {
		if _, err := conn.run(t, block, ""); err != nil {
			t.Fatalf("run %d of the way back: %v", run, err)
		}
		const outbox = `select kind || ' ' || issue || ' ' || coalesce(payload->>'kind', '') from outbox order by id`
		if got, want := rowsAsText(t, store, outbox), []string{
			"notice ACME-1 worker-died", "controller_notice OTHER-1 held", "issue_branch OTHER-1 ",
		}; !slices.Equal(got, want) {
			t.Fatalf("the outbox after run %d of the way back = %q, want %q: the branch-refused notices go, and every other row stays", run, got, want)
		}
		if got := rowsAsText(t, store, issues); !reflect.DeepEqual(got, issuesBefore) {
			t.Fatalf("the issues after run %d of the way back = %v, want them as they were: %v", run, got, issuesBefore)
		}
		if got := withoutTheKindCheck(schemaShape(t, store)); !reflect.DeepEqual(got, releasedShape) {
			extra, missing := shapeDiff(got, releasedShape)
			t.Fatalf("the store after run %d of the way back is not the store the release before migrated:\nit holds besides: %q\nit lacks: %q", run, extra, missing)
		}
		admitted := admittedOutboxKinds(t, store)
		slices.Sort(admitted)
		if !slices.Equal(admitted, releasedKinds) {
			t.Fatalf("the outbox's kind check after run %d of the way back admits %v, want the kinds of the release before's: %v", run, admitted, releasedKinds)
		}
	}

	migrateThrough(t, store, migrations.OutboxKinds)
	if got := rowsAsText(t, store, `select count(*)::text from branch_refusals`); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("the refusals after the roll forward = %v, want none: the way back dropped every one", got)
	}
	if got := schemaShape(t, store); !reflect.DeepEqual(got, migrated) {
		extra, missing := shapeDiff(got, migrated)
		t.Fatalf("the store after the roll forward is not the store this release migrated:\nit holds besides: %q\nit lacks: %q", extra, missing)
	}
}
