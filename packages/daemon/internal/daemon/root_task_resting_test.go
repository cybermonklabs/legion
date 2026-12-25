package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestARootTaskNarrowedOfEveryDecisionNamesNoRootRestingOnIt(t *testing.T) {
	t.Parallel()
	const resting = "LEGION-320"
	root := record.Issue{Key: heldTaskRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: heldTaskProject, Tree: heldTaskRoot, Title: "Root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "A"}
	firstAct := workflow.ArchitectStartTask(workflow.ArchitectStart{Root: root})
	for _, tc := range []struct {
		name   string
		at     phase.Phase
		status string
		entry  int64
		want   string
	}{
		{name: "a resting root in the workflow", at: phase.Implementing, status: "in_progress", want: ""},
		{name: "a resting root that is done", at: phase.Done, status: "done", want: ""},
		{name: "a resting root in the workflow, the task of an entry", at: phase.Implementing, status: "in_progress", entry: 2,
			want: firstAct},
		{name: "a resting root that is done, the task of an entry", at: phase.Done, status: "done", entry: 2, want: firstAct},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			putOutboxIssue(t, pool, records, root)
			putOutboxIssue(t, pool, records, record.Issue{Key: resting, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: heldTaskProject, Tree: resting, Title: "Resting", Phase: tc.at, Generation: 1, Status: tc.status, Rank: "B"})
			at := time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC)
			named, err := json.Marshal(record.KeptDecisions{Decisions: []record.DecisionMark{{Ref: "dispatch://LEGION-310/ask/ask-1", At: at,
				Issue: heldTaskRoot, Decision: record.DecisionAskAnswered, Actor: "user:alice"}}})
			if err != nil {
				t.Fatalf("encode what the task names: %v", err)
			}
			runtime := &workflowRuntime{pool: pool, records: records}
			task, kept, err := runtime.rootTask(ctx, supervise.Claim{Token: mustClaimToken(t, heldTaskRoot, claim.RoleArchitect), Tree: heldTaskRoot},
				supervise.Delivery{ID: "outbox-71", Task: "a person decided on the tree", Kept: named, Entry: tc.entry})
			if err != nil {
				t.Fatalf("narrow the held task: %v", err)
			}
			if task != tc.want || kept != nil {
				t.Fatalf("the narrowed task = %q naming %s, want %q naming nothing", task, kept, tc.want)
			}
		})
	}
}
