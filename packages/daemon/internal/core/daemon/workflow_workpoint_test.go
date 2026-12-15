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
		{"qualified notice, which the workflow core no longer opens", "LEG-7", ID{Kind: workflow.ObligationNotice, Subject: core.WorkflowNoticeSubject("LEG-7", "a"), Episode: 1}, false},
		{"step", "LEG-7", ID{Kind: workflow.ObligationStep, Subject: "LEG-7/a/1/planner/1", Episode: 1}, true},
		{"step issue with prefix", "workflow:LEG-7", ID{Kind: workflow.ObligationStep, Subject: "workflow:LEG-7/a/1/planner/1", Episode: 1}, true},
		{"start", "LEG-7", ID{Kind: "start", Subject: "LEG-7/a/4/reviewer/agent-wait", Episode: 1}, true},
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
