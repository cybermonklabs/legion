package store

import (
	"context"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// reviewAssignmentsVersion is the version of the migration that records review assignments, whose
// release adds the failure cause `assigned_head_moved` (supervise.CauseAssignedHeadMoved).
const reviewAssignmentsVersion = 20261213104702

// The release before review assignments serves claims.failure_cause as it stands, and every
// plugin of its contract reads that field with a closed list of the words before this release, so
// one claim failed under `assigned_head_moved` makes each of those plugins refuse the whole state
// body. So the way back (migrations.WayBack) writes `launch_refused`, the word this release serves
// such a caller in its place (api's failureCauseStandIn), over that word, and leaves every other
// cause as it stands; it also drops the table and the migration's version row. A rollback runs the
// way back of 20261221012142_commit_id_formats first, which replaced the table's head check. The
// negative control is the way back without that statement: the claim keeps the word.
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
