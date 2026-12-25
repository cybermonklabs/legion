package store

import (
	"context"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const reviewAssignmentsVersion = 20261213104702

func TestTheReviewAssignmentsWayBackLeavesNoCauseTheReleaseBeforeRefuses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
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

	for _, version := range []int{commitIDFormatsVersion, reviewAssignmentsVersion} {
		if _, err := store.Pool().Exec(ctx, wayBackOf(t, version, "the release before")); err != nil {
			t.Fatalf("run the way back of %d: %v", version, err)
		}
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
