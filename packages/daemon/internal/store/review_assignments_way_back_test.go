package store

import (
	"context"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const reviewAssignmentsVersion = 20261213104702
const dropReviewAssignmentsVersion = 20261222081719

func TestDroppingReviewAssignmentsRestoresThePreviousSchemaOnRollback(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, dropReviewAssignmentsVersion-1)
	before := schemaShape(t, st)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-208', 'LEGION-208', 'LEGION', 'review', 'reviewing', 1, 'in_progress', 'A', 1)`)
	const assign = `insert into review_assignments (issue, generation, tree_generation, own_pull_request, repo, number, head, assigned_by, assigned_at)
		values ('LEGION-208', 1, 1, 0, 'acme/widgets', 77, repeat('7', 40), 'legion-LEGION-208-architect', now())`
	execAll(t, st, assign)
	if got := rowsAsText(t, st, `select number::text from review_assignments`); !reflect.DeepEqual(got, []string{"77"}) {
		t.Fatalf("before the drop, the previous writer recorded %q, want pull request 77", got)
	}
	const table = `select (to_regclass('review_assignments') is not null)::text`
	applyVersion(t, st, dropReviewAssignmentsVersion)
	if got := rowsAsText(t, st, table); !reflect.DeepEqual(got, []string{"false"}) {
		t.Fatalf("after the upgrade the table exists = %v, want false", got)
	}
	back := wayBackOf(t, dropReviewAssignmentsVersion, "the release that stops storing review assignments")
	execAll(t, st, back, back)
	if after := schemaShape(t, st); !reflect.DeepEqual(after, before) {
		extra, missing := shapeDiff(after, before)
		t.Fatalf("rollback differs from the previous schema: extra %q, missing %q", extra, missing)
	}
	if got := rowsAsText(t, st, `select count(*)::text from review_assignments`); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("rollback restored %v assignments, want none", got)
	}
	execAll(t, st, assign)
	if applied := migrateThrough(t, st, dropReviewAssignmentsVersion); applied != 1 {
		t.Fatalf("rolling forward applied %d migrations, want only the drop", applied)
	}
	if got := rowsAsText(t, st, table); !reflect.DeepEqual(got, []string{"false"}) {
		t.Fatalf("after the roll forward the table exists = %v, want false", got)
	}
}

func TestTheReviewAssignmentsWayBackLeavesNoCauseTheReleaseBeforeRefuses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	execAll(t, store, wayBackOf(t, dropReviewAssignmentsVersion, "the release that stops storing review assignments"))
	failed := func(token string, cause supervise.FailureCause) {
		t.Helper()
		c := tmuxClaim(claim.Token(token))
		c.State, c.Failure, c.FailureCause, c.FailedAt = supervise.StateFailed, "launch failures ran out: "+string(cause), cause, at(11)
		if err := store.PutClaim(ctx, c); err != nil {
			t.Fatalf("put the claim failed under %s: %v", cause, err)
		}
	}
	failed("legion-LEGION-209-reviewer", supervise.CauseAssignedHeadMoved)
	failed("legion-LEGION-209-implementer", supervise.CauseDied)
	failed("legion-LEGION-209-tester", supervise.CauseLaunchRefused)

	if _, err := store.Pool().Exec(ctx, wayBackOf(t, reviewAssignmentsVersion, "the release that records review assignments")); err != nil {
		t.Fatalf("run the way back: %v", err)
	}
	const causes = `select token || ' ' || failure_cause from claims order by token`
	if got, want := rowsAsText(t, store, causes), []string{
		"legion-LEGION-209-implementer died",
		"legion-LEGION-209-reviewer launch_refused",
		"legion-LEGION-209-tester launch_refused",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the failure causes after the way back = %q, want %q: `assigned_head_moved` reads `launch_refused`, "+
			"which the release before admits, and every other word stays", got, want)
	}
	const gone = `select (select count(*) from information_schema.tables where table_name = 'review_assignments')::text
		|| ' ' || (select count(*) from schema_version where version = 20261213104702)::text`
	if got := rowsAsText(t, store, gone); !reflect.DeepEqual(got, []string{"0 0"}) {
		t.Fatalf("the table and the version row after the way back = %v, want neither", got)
	}
}
