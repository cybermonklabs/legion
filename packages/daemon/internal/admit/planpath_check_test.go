package admit

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// INFRA-3570 plan path check, caller 4 (admit.go:1622): a re-admitted orphan's WritePlan on a
// task-synchronized engine, for a child with no plan rows (no task-form plan, no import row).
// The fresh case stands at admitted, where a fresh issue on the new daemon stands; verifying is
// the other place an issue with no plan rows can stand; the walked case stands at accepting,
// where only a positional walk puts it.
func TestPlanPathCheckCaller4ReadmittedOrphan(t *testing.T) {
	t.Parallel()
	const oldRoot, child = "LEGION-700", "LEGION-301"
	for _, route := range []string{"handover", "orphan"} {
		for _, at := range []phase.Phase{phase.Admitted, phase.Verifying, phase.Accepting} {
			t.Run(route+"/"+string(at), func(t *testing.T) {
				t.Parallel()
				pool := migratedPool(t)
				admission := quiet(t, 4)
				parent := oldRoot
				rootIssue := record.Issue{Key: oldRoot, Tree: oldRoot, Repo: "acme/widgets", DefaultBranch: "main",
					GitHubRepo: "acme/widgets", Project: testProject, Title: "the root", Phase: phase.Done, Generation: 1, Status: "done"}
				if route == "handover" {
					until := fixedNow.Add(-time.Minute)
					rootIssue.LingerUntil = &until
				}
				putIssue(t, pool, rootIssue)
				status := "needs_review"
				if route == "orphan" {
					status = "in_progress"
				}
				putIssue(t, pool, record.Issue{Key: child, Tree: oldRoot, Parent: &parent, Repo: "acme/widgets", DefaultBranch: "main",
					GitHubRepo: "acme/widgets", Project: testProject, Title: "a child", Phase: at,
					Generation: 1, Status: status, Rank: "A", LastDispatchSeq: 1})
				if route == "handover" {
					inTx(t, pool, func(tx pgx.Tx) {
						if err := record.NewStore().PutHandover(context.Background(), tx, record.Handover{Issue: child, Tree: oldRoot, Generation: 1}); err != nil {
							t.Fatalf("fence the hand-over of %s: %v", child, err)
						}
					})
				}

				apply(t, pool, admission, route, intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
					Status: "todo", Title: child, Parent: oldRoot, Rank: "A", HandedOver: true, DaemonActor: route == "handover", StatusChanged: true}, admission.engine)

				stands := issue(t, pool, child)
				plans := planRecordsOf(t, pool, child)
				t.Logf("caller 4 %s from %s: child now tree %s generation %d phase %s; positional plan records %d: %+v",
					route, at, stands.Tree, stands.Generation, stands.Phase, len(plans), plans)
				if stands.Tree != child || stands.Generation != 2 {
					t.Fatalf("the child after the %s = tree %s generation %d, want a tree of its own at generation 2: the case's premise", route, stands.Tree, stands.Generation)
				}
				if len(plans) != 0 {
					t.Errorf("caller 4 (admit.go:1622) on a task-synchronized engine queued %d positional plan records for %s from %s, want none", len(plans), child, at)
				}
			})
		}
	}
}
