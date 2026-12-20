package admit

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// A child carried in reviewing out of its finished tree (readmit's orphan carry) becomes the root
// of a tree of its own at a new generation, and the carry clears no generation. The assignment the
// old tree's architect recorded for its reviewer is of the generation it was written at, so the new
// tree's reviewer, whose architect never assigned it, reads none. The control carries a child with
// no assignment, which reads none either, so the case's answer comes from the assignment.
func TestACarriedChildReadsNoReviewAssignmentOfItsOldTree(t *testing.T) {
	t.Parallel()
	for _, withAssignment := range []bool{false, true} {
		t.Run(map[bool]string{false: "control: no assignment", true: "an assignment of the old tree"}[withAssignment], func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
			engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
				Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
			const root, child = "LEGION-208", "LEGION-209"
			// The hand-over row stands only once the root's linger has ended: the linger's expiry
			// writes it (workflow's lingerExpired).
			until := fixedNow.Add(-time.Minute)
			parent := root
			inTx(t, pool, func(tx pgx.Tx) {
				ctx, records := context.Background(), record.NewStore()
				writes := []error{
					seedPut(ctx, tx, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
						Project: testProject, Title: root, Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until}),
					seedPut(ctx, tx, records, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
						Project: testProject, Title: child, Parent: &parent, Phase: phase.Reviewing, Generation: 1, Status: "retro", Rank: "B", LastDispatchSeq: 1}),
					records.PutHandover(ctx, tx, record.Handover{Issue: child, Tree: root, Generation: 1}),
				}
				if withAssignment {
					writes = append(writes, records.PutReviewAssignment(ctx, tx, record.ReviewAssignment{Issue: child, Generation: 1, TreeGeneration: 1, Repo: "acme/widgets",
						Number: 77, Head: "77777777777777777777777777777777777777aa", AssignedBy: "legion-legion-legion-208-architect", AssignedAt: fixedNow}))
				}
				for _, err := range writes {
					if err != nil {
						t.Fatalf("seed: %v", err)
					}
				}
			})
			apply(t, pool, admission, "handover", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
				Status: "todo", Title: child, Parent: root, Rank: "B", HandedOver: true, DaemonActor: true}, engine)
			if got := issue(t, pool, child); got.Tree != child || got.Generation != 2 {
				t.Fatalf("the carried child = tree %s at generation %d, want a tree of its own at generation 2", got.Tree, got.Generation)
			}
			var assigned *record.ReviewAssignment
			inTx(t, pool, func(tx pgx.Tx) {
				var err error
				if assigned, err = record.NewStore().ReviewAssignmentOf(context.Background(), tx, child); err != nil {
					t.Fatalf("read the assignment: %v", err)
				}
			})
			if assigned != nil {
				t.Fatalf("the carried child, a tree of its own at a new generation, reads the old tree's assignment %+v", *assigned)
			}
		})
	}
}
