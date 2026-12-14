package workflow

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

func TestRootCloseKeepsOnlyTheOpenChecksWaitingWorkerReachable(t *testing.T) {
	t.Parallel()
	rig := childCheckRig(t)
	wake := rig.clock.now.Add(time.Hour)
	rig.apply("pending", intake.CheckReport{Issue: "LEGION-209", Look: 1, Verdict: "pending", Summary: "the deploy is still missing", WakeAt: &wake})
	before := productionCheck(t, rig.pool, "LEGION-209")
	rig.apply("root-close", intake.DispatchIssue{Key: "LEGION-208", Seq: 2, Type: "issue.closed", Status: "done", Title: "root", Rank: "U"})
	stops := superviseRowsOf(t, rig.pool, "LEGION-209", "suspend")
	if len(stops) == 0 {
		t.Fatal("root close spared every role, want only the checking worker spared")
	}
	for _, stop := range stops {
		if stop.Role == claim.RoleTester {
			t.Fatalf("root close made its waiting checker unreachable: %+v", stop)
		}
	}
	if got := issueSuspensions(t, rig.pool, "LEGION-209"); len(got) != 0 {
		t.Fatalf("root close queued a competing close of the checker's pod: %+v", got)
	}
	if after := productionCheck(t, rig.pool, "LEGION-209"); !reflect.DeepEqual(before, after) {
		t.Fatalf("root close changed the check or schedule: %+v -> %+v", before, after)
	}
}
