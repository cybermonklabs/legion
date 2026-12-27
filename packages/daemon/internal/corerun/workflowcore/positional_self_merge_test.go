package workflowcore_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// TestTheSoleReviewerThatPreparesReachesTheMergeDecision drives the shape the release before refuses
// at registration — a task whose only step is a review that prepares the branch — to the merge
// decision, with the input task's implementer holding the same agent key as that reviewer. It
// observes whether the merge is released or refused; it reads no gate probe for the answer.
func TestTheSoleReviewerThatPreparesReachesTheMergeDecision(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, key string }{
		{name: "the reviewer holds the input implementer's agent key", key: "k"},
		{name: "control: the reviewer holds a key of its own", key: "j"},
	} {
		t.Run(tc.name, func(t *testing.T) { soleReviewerMergeDecision(t, tc.key) })
	}
}

func soleReviewerMergeDecision(t *testing.T, reviewerKey string) {
	t.Parallel()
	const head = "prepared-head"
	r := newRig(t, phase.Admitted)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := putContractPlan(ctx, tx, true,
			contractTask{id: "a", roles: []string{"implementer"}, keys: []string{"k"}},
			contractTask{id: "b", needs: []string{"a"}, roles: []string{"reviewer"}, keys: []string{reviewerKey}}); err != nil {
			return err
		}
		if err := standTask(ctx, tx, "a", contractStep(1), record.TaskDone); err != nil {
			return err
		}
		if err := standTask(ctx, tx, "b", contractStep(1), record.TaskRunning); err != nil {
			return err
		}
		records := record.NewStore()
		if err := records.SetPassedHead(ctx, tx, issueKey, 7, "a", head); err != nil {
			return err
		}
		return records.SetJoinedHeads(ctx, tx, issueKey, 7, "b", head, map[string]string{"a": head})
	})

	s := r.load(workflow.Event{})
	a, b := s.Tasks[0], s.Tasks[1]
	t.Logf("a's implementer agent %q, b's reviewer agent %q, attests %t, prepares-for-later %t",
		a.Line[0].Agent, b.Line[0].Agent, b.Line[0].Attests, b.Line[0].ReviewPreparesForLaterReview)
	if len(b.Line) == 0 || !workflow.Merges(b) {
		t.Fatalf("b's line %+v does not reach a merge: this case proves nothing", b.Line)
	}
	if !b.Line[0].Attests {
		t.Logf("REFUSED AT THE LINE: b's only step does not attest, so it releases no merge of a")
	}
	t.Logf("a's implementer claim %q, b's reviewer claim %q, shared key: %t",
		a.Line[0].Claim, b.Line[0].Claim, a.Line[0].Claim == b.Line[0].Claim)

	s.Tasks[1].PullState, s.Tasks[1].PullHead = workflow.PullRequestOpen, head
	s.Tasks[1].ReadComparedKnown = true
	s.Tasks[1].PassedHead = head
	s.PullRequest = workflow.PullRequest{State: workflow.PullRequestOpen, Head: head,
		MergeState: workflow.MergeStateClean, Mergeability: workflow.MergeabilityMergeable,
		HeadChecks: "concluded", ReviewRequestsRead: true, StateReadAt: 100}
	s.Runs = []workflow.Run{{Task: "b", Place: 1, Role: b.Line[0].Role, Claim: b.Line[0].Claim, Entry: 1, Given: true}}
	s.Rows = append(s.Rows, workflow.Row{Task: "b", Place: 1, Role: b.Line[0].Role,
		Decision: workflow.ReviewDecision{State: workflow.DecisionApproved, Head: head}})

	next, effects := workflow.Step(s, workflow.NewReport(200, workflow.Report{
		Key: "sole-review", Task: "b", Role: b.Line[0].Role, Claim: b.Line[0].Claim, Generation: 7, Serving: 7, Entry: 1,
		Commit: head, Summary: "Prepared the branch and reviewed it.", Verdict: workflow.VerdictPass,
		Record: "review", Version: 1, Body: `{"head":"prepared-head"}`,
	}))
	t.Logf("evidence after the sole reviewer's pass: %+v", next.Evidence)
	for _, e := range effects {
		if e.Kind == workflow.EffectRefuse {
			t.Logf("REFUSE %s: %s", e.Refuse.Code, e.Refuse.Words)
		}
	}
	settled, more := workflow.Step(next, workflow.NewSettle(300))
	_ = more
	at := settled.Tasks[1]
	released := at.At >= 1 && at.At <= int64(len(at.Line)) && at.Line[at.At-1].Phase == workflow.Merging && at.Wait == ""
	t.Logf("POSITIONAL RESULT: merge released = %t (place %d of %d, wait %q, state %s)",
		released, at.At, len(at.Line), at.Wait, at.State)
	if released {
		t.Fatalf("RELEASED: the sole preparing reviewer of b, sharing a's implementer key, stands at its merge with no gate")
	}
}
