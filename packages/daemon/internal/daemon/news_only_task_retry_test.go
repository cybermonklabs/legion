package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestARetryOfAFailedClaimHoldingOnlyANewsTaskStillDeliversItsPhaseTask(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 2, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	kept := supervise.Delivery{ID: "outbox:41", Task: "The approved design of LEGION-208 changed.", Phase: phase.Implementing,
		Generation: issue.Generation, QueuedAt: time.Now(), News: []byte(`{"task":""}`), NewsOnly: true}
	machine := heldImplementer(t, sup, issue, kept)
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{},
		project: "legion", stateDir: t.TempDir(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

	err := runner.execute(context.Background(), retryHeldPhase(t, issue))

	if !errors.Is(err, supervise.ErrDeliveryPending) {
		t.Fatalf("start the held claim = %v, want its own task waiting behind the news task (%v)", err, supervise.ErrDeliveryPending)
	}
	if got := machine.Claim(); got.State != supervise.StateLaunching || len(rt.CallsOf("Resume")) != 1 || got.Pending == nil || got.Pending.ID != kept.ID {
		t.Fatalf("retried claim = %s holding %+v after %d resumes, want it relaunched once, holding the news task its own task waits behind",
			got.State, got.Pending, len(rt.CallsOf("Resume")))
	}
}
