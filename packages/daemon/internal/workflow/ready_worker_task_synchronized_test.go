package workflow

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// A phase worker's claim that the task path holds no launch of is a session an earlier release left.
// When it turns ready under task synchronization, the engine queues no legacy start for it: that start
// would serve a step the task workflow does not stand at. The ready is answered with its reason. The
// same ready without task synchronization queues the start, which shows the count can see one.
func TestUnderTaskSynchronizationAReadyPhaseWorkerQueuesNoLegacyStart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		synchronized bool
		starts       int
		reasons      []string
	}{
		{name: "without task synchronization", starts: 1, reasons: []string{}},
		{name: "under task synchronization", synchronized: true, starts: 0, reasons: []string{ReadyNoTaskTaskSynchronized}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Tree: "LEGION-209", Project: "LEGION", Title: "a child", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true}, phase.Testing)
			seedSlot(t, pool, record.Slot{Issue: "LEGION-209", Index: 0})
			seedPhaseWorker(t, pool, "LEGION-209", claim.RoleTester, "")
			engine, logged := loggingEngine()
			if tc.synchronized {
				engine.UseTaskSynchronize()
			}

			if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "supervise", "supervise:tester:2:ready",
				intake.ClaimReady{Issue: "LEGION-209", Role: claim.RoleTester, Launch: 2}, engine, admissionStub{}); err != nil {
				t.Fatalf("apply the ready: %v", err)
			}

			starts := superviseRequests(t, pool, "start")
			if got := starts["LEGION-209/tester"]; got != tc.starts || len(starts) > 1 {
				t.Fatalf("the ready queued the starts %v, want %d start of LEGION-209's tester and no other", starts, tc.starts)
			}
			if got := noTaskReasons(t, logged); !slices.Equal(got, tc.reasons) {
				t.Fatalf("the ready logged %q as the reasons it gave no task, want %q", got, tc.reasons)
			}
		})
	}
}
