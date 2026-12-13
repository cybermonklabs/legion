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
	"github.com/sjawhar/legion/daemon/internal/texts"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// A root architect's start task names the roots that rest on the root's approval apart from the
// decisions it names (workflow.ArchitectStart.Resting, dispatch://INFRA-3320 R8), so a held task
// the send narrows of its decisions (the daemon's rootTask) still names those roots, as the record
// shows them then: a task left naming no decision is sent naming them, beside the approval it kept
// where it kept one and before the first act where the task is of an entry, and is retired only
// when no such root is left in the workflow and the task is of no entry either.
func TestARootTaskNarrowedOfEveryDecisionStillNamesTheRootsRestingOnIt(t *testing.T) {
	t.Parallel()
	const resting = "LEGION-320"
	restingTask, err := texts.Render(texts.RestingRootsRecord{TaskHead: texts.TaskHead{Kind: texts.RestingRoots, Issue: heldTaskRoot},
		Resting: []texts.RestingRootStep{{Root: resting, Step: string(record.DesignStepSpec), Phase: phase.Implementing}}})
	if err != nil {
		t.Fatalf("render the resting-roots task: %v", err)
	}
	approval := record.KeptApproval{Step: record.DesignStepSpec, Approved: 2, Latest: 4}
	approvalTask, err := texts.Render(texts.KeptDecisionsRecord{TaskHead: texts.TaskHead{Kind: texts.KeptDecisions, Issue: heldTaskRoot},
		ApprovalStep: string(approval.Step), ApprovalDocument: "dispatch://" + heldTaskRoot + "/spec", Approved: approval.Approved, Latest: approval.Latest})
	if err != nil {
		t.Fatalf("render the kept-decisions task: %v", err)
	}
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
		{name: "a resting root in the workflow", at: phase.Implementing, status: "in_progress", want: restingTask},
		{name: "a resting root in the workflow beside the approval kept", at: phase.Implementing, status: "in_progress", approval: approval,
			want: restingTask, kept: true},
		{name: "a resting root that is done", at: phase.Done, status: "done", want: ""},
		{name: "a resting root in the workflow, the task of an entry", at: phase.Implementing, status: "in_progress", entry: 2,
			want: restingTask + "\n\n" + firstAct},
		{name: "a resting root in the workflow beside the approval kept, the task of an entry", at: phase.Implementing, status: "in_progress",
			approval: approval, entry: 2, want: restingTask + "\n\n" + firstAct, kept: true},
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
				notice, remaining, found := strings.Cut(task, "\n\n")
				if !found || notice != approvalTask {
					t.Fatalf("task does not start with the kept approval record %q: %q", approvalTask, task)
				}
				task = remaining
			}
			if task != tc.want || (kept != nil) != tc.kept {
				t.Fatalf("the narrowed task = %q naming %s, want %q naming something = %t", task, kept, tc.want, tc.kept)
			}
		})
	}
}
