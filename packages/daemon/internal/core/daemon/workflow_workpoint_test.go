package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

func TestWorkflowWorkPointRoutesToIssue(t *testing.T) {
	for _, tc := range []struct {
		name   string
		issue  string
		ref    ID
		routed bool
	}{
		{"notice, which no core opens", "LEG-7", ID{Kind: "notice", Subject: "workflow:LEG-7/a", Episode: 1}, false},
		{"step", "LEG-7", ID{Kind: workflow.ObligationStep, Subject: "LEG-7/a/1/planner/1", Episode: 1}, true},
		{"step issue with prefix", "workflow:LEG-7", ID{Kind: workflow.ObligationStep, Subject: "workflow:LEG-7/a/1/planner/1", Episode: 1}, true},
		{"start", "LEG-7", ID{Kind: "start", Subject: "LEG-7/a/4/reviewer/agent-wait", Episode: 1}, true},
		{"technical read", "LEG-7", ID{Kind: "technical_read", Subject: "LEG-7/a/4/technical-read", Episode: 1}, true},
		{"other kind", "LEG-7", ID{Kind: "wait", Subject: "LEG-7/a", Episode: 1}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issues := []workflow.State{{Issue: tc.issue}}
			r := workflowRouting{s: WorkflowState{Issues: issues}}
			r.workPoint(0, tc.ref)
			// An issue with no matching waiter is copied only if the core was called.
			if got := &r.s.Issues[0] != &issues[0]; got != tc.routed {
				t.Fatalf("routed to %q = %v, want %v", tc.issue, got, tc.routed)
			}
		})
	}
}

func TestAHeldTechnicalReadReasksOnlyItsWorkPoint(t *testing.T) {
	t.Parallel()
	const due = 1_800_200
	const retry = due + 60_000
	const secondRetry = retry + 60_000
	id := ID{Kind: "technical_read", Subject: "LEG-7/a/2/technical-read", Episode: 1}
	issue := workflow.State{Issue: "LEG-7", LastEffect: 1,
		Tasks: []workflow.Task{{ID: "a", At: 2, State: workflow.TaskHeld, Line: []workflow.LineStep{
			{Phase: workflow.Testing, Role: workflow.Tester}, {Phase: workflow.Reviewing, Role: workflow.Reviewer},
		}}},
		Rows: []workflow.Row{{Task: "a", Place: 2, Role: workflow.Reviewer, Record: "review", Version: 1, Completed: 200,
			Commit: "h2", Verdict: workflow.VerdictPass,
			Decision: workflow.ReviewDecision{State: workflow.DecisionApproved, Head: "h2", Entry: 1,
				Deferred: workflow.DeferredStuck{Repo: "acme/widgets", Number: 42, Head: "h2", Record: "review",
					Version: 1, Episode: 1}}}},
		PullRequest: workflow.PullRequest{Task: "a", State: workflow.PullRequestOpen, Repo: "acme/widgets", Number: 42,
			Head: "h2", ConflictingHead: "h2", Mergeability: workflow.MergeabilityConflicting, MergeState: "dirty",
			Checks: "required-check", Approval: workflow.Approval{Yes: true, Head: "h2"}}}
	issue.TechnicalReadPull = issue.PullRequest
	l := DefaultLimits()
	table, opens := StepTable(l, Table{}, OpenEvent(200, core.Open{Kind: id.Kind, Subject: id.Subject, Episode: id.Episode,
		WorkLimit: "technical_read"}))
	if len(opens) != 1 || opens[0].Kind != AskPoint || opens[0].Point != PointWork || opens[0].At != due {
		t.Fatalf("the obligation opened %v, want only the work point at %d", opens, due)
	}
	s := WorkflowState{Table: table, Issues: []workflow.State{issue}}
	point := func(at core.Time, p Point) WorkflowEvent { return WorkflowTableEvent(PointEvent(at, id, p)) }
	for i, delivery := range []struct{ at, again core.Time }{{due, retry}, {retry, secondRetry}} {
		next, effects := StepWorkflow(l, s, point(delivery.at, PointWork))
		want := TableEffect{ID: core.EffectID(3 + 2*i), Kind: AskPoint, Ref: id, Point: PointWork, At: delivery.again}
		if len(effects) != 1 || effects[0].Part != PartTable || effects[0].Table != want {
			t.Fatalf("held delivery %d emitted %v, want %v", i, effects, want)
		}
		if len(next.Table.Entries) != 1 || next.Table.Entries[0].WorkPoint != due ||
			next.Table.Entries[0].RetryPoint != delivery.again || next.Issues[0].Rows[0].Decision.Deferred.Episode != 1 {
			t.Fatalf("held delivery %d lost or moved the open wait: %+v", i, next)
		}
		for _, event := range []WorkflowEvent{point(delivery.at, PointWork), point(delivery.again, PointAlert), point(delivery.again, PointOutage)} {
			if _, effects := StepWorkflow(l, next, event); len(effects) != 0 {
				t.Fatalf("after held delivery %d, a replay, alert or outage emitted %v", i, effects)
			}
		}
		s = next
	}
	s.Issues[0].Tasks[0].State = workflow.TaskRunning
	finished, effects := StepWorkflow(l, s, point(secondRetry, PointWork))
	if len(finished.Table.Entries) != 0 || finished.Issues[0].Rows[0].Decision.Deferred.Episode != 0 ||
		len(effects) != 1 || effects[0].Part != PartWorkflow || effects[0].Workflow.Notice.Kind != workflow.NoticeReviewStuck {
		t.Fatalf("the resumed review's point left %+v and emitted %v; want just the review-stuck notice", finished.Table, effects)
	}
}
