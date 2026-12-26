package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAFailedArchitectClaimIsRelaunchedByAFreshStartOfItsRun(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	root := record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Phase: phase.Admitted, Generation: 2}
	start := func(age time.Duration) record.QueuedSupervise {
		return record.QueuedSupervise{ID: 7, Age: age, Request: record.SuperviseRequest{Op: "start", Tree: root.Key, Role: claim.RoleArchitect,
			Generation: root.Generation, Task: "Your pod was released and has come back."}}
	}
	for _, tc := range []struct {
		name   string
		queued []record.QueuedSupervise
		floor  time.Time
		want   ArchitectRelaunch
		why    string
	}{
		{name: "a start of the run that brings the architect work, queued just now", queued: []record.QueuedSupervise{start(0)},
			floor: now.Add(-time.Hour), want: RelaunchNext, why: "that start is the daemon's next move, which brings the failed claim back"},
		{name: "control: nothing queued", floor: now.Add(-time.Hour), want: RelaunchNone,
			why: "no queued start brings the claim back"},
		{name: "control: a start queued longer ago than the release wake, the floor as old", queued: []record.QueuedSupervise{start(2 * StrandedReleaseWake)},
			floor: now.Add(-2 * StrandedReleaseWake), want: RelaunchNone, why: "a start that old is no next move: it has not brought the claim back"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			failed := record.RoleRun{Queued: tc.queued, Claim: &record.RoleClaim{State: supervise.StateFailed, Tree: root.Key, GivenEntry: 3}}
			if got := ArchitectRelaunchOf(failed, root, tc.floor, now); got != tc.want {
				t.Fatalf("ArchitectRelaunchOf = %d, want %d: %s", got, tc.want, tc.why)
			}
		})
	}
}
