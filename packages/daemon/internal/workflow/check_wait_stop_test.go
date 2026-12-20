package workflow

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

// The root's close stops its tree but spares the worker of a member's open check that waits for
// its next look (stopTree): every other role of the member is suspended, the checker is not, and no
// IssueSuspend competes for the checker's pod. The check itself, and its schedule, stay as they
// were, and the open check keeps the tree's close for later (closeTreeIfDue).
func TestARootsCloseKeepsOnlyTheOpenChecksWaitingWorkerReachable(t *testing.T) {
	t.Parallel()
	rig := childCheckRig(t)
	wake := rig.clock.now.Add(time.Hour)
	rig.apply("pending", intake.CheckReport{Issue: "LEGION-209", Look: 1, Verdict: "pending", Summary: "the deploy is still missing", WakeAt: &wake})
	before := productionCheck(t, rig.pool, "LEGION-209")
	rig.apply("root-close", intake.DispatchIssue{Key: "LEGION-208", Seq: 2, Type: "issue.closed", Status: "done", Title: "root", Rank: "U"})
	stops := superviseRowsOf(t, rig.pool, "LEGION-209", "suspend")
	if len(stops) == 0 {
		t.Fatal("the root's close spared every role, want only the checking worker spared")
	}
	for _, stop := range stops {
		if stop.Role == claim.RoleTester {
			t.Fatalf("the root's close made its waiting checker unreachable: %+v", stop)
		}
	}
	if got := issueSuspensions(t, rig.pool, "LEGION-209"); len(got) != 0 {
		t.Fatalf("the root's close queued a competing close of the checker's pod: %+v", got)
	}
	if got := superviseRowsOf(t, rig.pool, "LEGION-209", "tree_close"); len(got) != 0 {
		t.Fatalf("the root's close closed the tree %+v while the member's check is open, want its close left to the check", got)
	}
	if after := productionCheck(t, rig.pool, "LEGION-209"); !reflect.DeepEqual(before, after) {
		t.Fatalf("the root's close changed the check or schedule: %+v -> %+v", before, after)
	}
}
