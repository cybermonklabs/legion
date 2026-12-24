package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestLeavingWorkflowFollowsIssueMode(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"a1", "a2"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seeded := cwSeedWaiting(t, pool, cwParent, phase.Implementing)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				_, err := record.PutEngineIssue(t.Context(), tx, record.EngineIssue{IssueKey: seeded.Key, Project: seeded.Project,
					Status: "in_progress", Revision: 1, RunEpoch: 1, Mode: mode, ModeEpoch: 1, Legion: true, AppliedEventSeq: 1})
				return err
			})
			applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))("moved-to-backlog",
				intake.DispatchIssue{Key: cwParent, Seq: 2, Type: "issue.updated", Status: "backlog", Title: "parent", Rank: "U", HandedOver: true})
			got := storedIssue(t, pool, cwParent)
			if mode == "a1" {
				if got.Phase != phase.Done || got.LingerUntil == nil || len(claimReleases(t, pool)) != 1 {
					t.Fatalf("A1 leave: phase %s, linger %v, releases %v; want legacy linger and claim release", got.Phase, got.LingerUntil, claimReleases(t, pool))
				}
				return
			}
			if got.Status != "backlog" || got.DispatchStatus != "backlog" || got.Phase != phase.AwaitingChildren || got.LingerUntil != nil {
				t.Fatalf("A2 backlog observation: phase %s, statuses %s/%s, linger %v; want backlog without a legacy phase change or linger", got.Phase, got.Status, got.DispatchStatus, got.LingerUntil)
			}
			for _, kind := range []string{"supervise", "claim_release", "linger_close", "issue_suspend"} {
				if count := queuedKinds(t, pool)[kind]; count != 0 {
					t.Errorf("A2 leave queued %d %s rows", count, kind)
				}
			}
		})
	}
}
