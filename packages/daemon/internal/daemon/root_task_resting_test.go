package daemon

import (
	"context"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestARootsStartWithoutItsDecisionsNamesNoRootRestingOnIt(t *testing.T) {
	t.Parallel()
	const resting = "LEGION-320"
	root := record.Issue{Key: heldTaskRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: heldTaskProject, Tree: heldTaskRoot, Title: "Root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "A"}
	steps := []record.DesignStep{record.DesignStepSpec}
	firstAct := workflow.ArchitectStartTask(workflow.ArchitectStart{Root: root, Gate: record.TreeGate{Steps: steps}})
	for _, tc := range []struct {
		name   string
		at     phase.Phase
		status string
		entry  int64
		want   string
	}{
		{name: "a resting root in the workflow", at: phase.Implementing, status: "in_progress", want: ""},
		{name: "a resting root that is done", at: phase.Done, status: "done", want: ""},
		{name: "a resting root in the workflow, the start of an entry", at: phase.Implementing, status: "in_progress", entry: 2,
			want: firstAct},
		{name: "a resting root that is done, the start of an entry", at: phase.Done, status: "done", entry: 2, want: firstAct},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			putOutboxIssue(t, pool, records, root)
			putOutboxIssue(t, pool, records, record.Issue{Key: resting, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: heldTaskProject, Tree: resting, Title: "Resting", Phase: tc.at, Generation: 1, Status: tc.status, Rank: "B"})
			at := time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC)
			putOutboxGate(t, pool, records, record.OpenOnBasis(record.DesignGate{Issue: resting, ArtifactID: "artifact-320", LatestVersion: 2},
				record.GateBasis{Issue: heldTaskRoot, ArtifactID: "artifact-310", Version: 3, Approval: record.EventMark{Seq: 40, At: at},
					Approver: "user:alice", RegisteredAt: at}))
			runner := &outbox{pool: pool, records: records, gatedSteps: steps, log: quietLogger(),
				engine: workflow.New(records, workflow.Config{Project: heldTaskProject, Repositories: testRepositories, Steps: steps}, quietLogger(), workflowtest.Core)}
			var task string
			if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) (err error) {
				task, err = runner.treeStartWithoutKept(ctx, tx, record.SuperviseRequest{Op: "start", Tree: heldTaskRoot, Role: claim.RoleArchitect, Entry: tc.entry})
				return err
			}); err != nil {
				t.Fatalf("write the start's words without its decisions: %v", err)
			}
			if task != tc.want {
				t.Fatalf("the start without its decisions says %q, want %q", task, tc.want)
			}
		})
	}
}
