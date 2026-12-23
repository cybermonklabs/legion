package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// A root architect's start task names no root that rests on the root's approval: a resting root
// holds neither the root's sign-off nor its close, so the narrowed held task (the daemon's
// rootTask) reads the same whether such a root is in the workflow or done. A task left naming no
// decision is retired where it is of no entry and names no kept approval, and otherwise is sent
// naming the approval it kept and, where the task is of an entry, the first act.
func TestARootTaskNarrowedOfEveryDecisionNamesNoRootRestingOnIt(t *testing.T) {
	t.Parallel()
	const resting = "LEGION-320"
	approval := record.KeptApproval{Step: record.DesignStepSpec, Approved: 2, Latest: 4}
	root := record.Issue{Key: heldTaskRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: heldTaskProject, Tree: heldTaskRoot, Title: "Root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "A"}
	// The deployment gates spec, so a person approves the step the approval kept is of: a kept
	// approval is named only while a person approves its step (record.TakesStep).
	steps := []record.DesignStep{record.DesignStepSpec}
	// A held task of an entry is the derivation's, so its rewrite carries the first act again: the
	// fresh tree's, since nothing of this root's tree has run and it holds no gate row.
	firstAct := workflow.ArchitectStartTask(workflow.ArchitectStart{Root: root, Gate: record.TreeGate{Steps: steps}})
	for _, tc := range []struct {
		name     string
		at       phase.Phase
		status   string
		approval record.KeptApproval
		entry    int64
		want     string
		kept     bool
	}{
		{name: "a resting root in the workflow", at: phase.Implementing, status: "in_progress", want: ""},
		{name: "a resting root in the workflow beside the approval kept", at: phase.Implementing, status: "in_progress", approval: approval,
			want: "", kept: true},
		{name: "a resting root that is done", at: phase.Done, status: "done", want: ""},
		{name: "a resting root in the workflow, the task of an entry", at: phase.Implementing, status: "in_progress", entry: 2,
			want: firstAct},
		{name: "a resting root in the workflow beside the approval kept, the task of an entry", at: phase.Implementing, status: "in_progress",
			approval: approval, entry: 2, want: firstAct, kept: true},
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
			putOutboxGate(t, pool, records, record.OpenOnBasis(record.DesignGate{Issue: resting, ArtifactID: "artifact-320", LatestVersion: 2},
				record.GateBasis{Issue: heldTaskRoot, ArtifactID: "artifact-310", Version: 3, Approval: record.EventMark{Seq: 40, At: at},
					Approver: "user:alice", RegisteredAt: at}))
			// The task named one decision this delivery no longer holds: something else told it.
			named, err := json.Marshal(record.KeptDecisions{Decisions: []record.DecisionMark{{Ref: "dispatch://LEGION-310/ask/ask-1", At: at,
				Issue: heldTaskRoot, Decision: record.DecisionAskAnswered, Actor: "user:alice"}}, KeptApproval: tc.approval})
			if err != nil {
				t.Fatalf("encode what the task names: %v", err)
			}
			runtime := &workflowRuntime{pool: pool, records: records, gatedSteps: steps}
			task, kept, _, err := runtime.rootTask(ctx, supervise.Claim{Token: mustClaimToken(t, heldTaskRoot, claim.RoleArchitect), Tree: heldTaskRoot},
				supervise.Delivery{ID: "outbox-71", Task: "a person decided on the tree", Kept: named, Entry: tc.entry})
			if err != nil {
				t.Fatalf("narrow the held task: %v", err)
			}
			if tc.kept {
				var got record.KeptDecisions
				if err := json.Unmarshal(kept, &got); err != nil || got.KeptApproval != tc.approval {
					t.Fatalf("kept approval = %s (%v), want %+v", kept, err, tc.approval)
				}
				// The approval's notice leads the task, and the rest follows it after a blank line.
				notice, remaining, found := strings.Cut(task, "\n\n")
				if !found {
					notice, remaining = task, ""
				}
				if !strings.Contains(notice, "version 2") || !strings.Contains(notice, "version 4") {
					t.Fatalf("task does not start with the approval versions: %q", task)
				}
				task = remaining
			}
			if task != tc.want || (kept != nil) != tc.kept {
				t.Fatalf("the narrowed task = %q naming %s, want %q naming something = %t", task, kept, tc.want, tc.kept)
			}
		})
	}
}
