package workflow

import (
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
)

func TestALingerKeepsOnlyTheOpenChecksWaitingWorkerReachable(t *testing.T) {
	t.Parallel()
	rig := childCheckRig(t)
	waitingLegacyCheck(t, rig)
	if _, err := rig.pool.Exec(t.Context(), `update issues set phase = 'verifying', status = 'testing', dispatch_status = 'testing' where key = 'LEGION-209'`); err != nil {
		t.Fatal(err)
	}
	if early := superviseRowsOf(t, rig.pool, "LEGION-209", "end_session"); len(early) != 0 {
		t.Fatalf("fixture: %d roles of the child ended before its root closed", len(early))
	}
	before := productionCheck(t, rig.pool, "LEGION-209")
	rig.apply("root-close", intake.DispatchIssue{Key: "LEGION-208", Seq: 2, Type: "issue.closed", Status: "done", Title: "root", Rank: "U"})
	stops := superviseRowsOf(t, rig.pool, "LEGION-209", "end_session")
	if len(stops) == 0 {
		t.Fatal("the linger spared every role, want only the checking worker spared")
	}
	for _, stop := range stops {
		if stop.Role == claim.RoleTester {
			t.Fatalf("the linger made its waiting checker unreachable: %+v", stop)
		}
	}
	if got := issueSuspensions(t, rig.pool, "LEGION-209"); len(got) != 0 {
		t.Fatalf("the linger queued a competing close of the checker's pod: %+v", got)
	}
	if after := productionCheck(t, rig.pool, "LEGION-209"); !reflect.DeepEqual(before, after) {
		t.Fatalf("starting the linger changed the check or schedule: %+v -> %+v", before, after)
	}
}
