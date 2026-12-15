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
		{"qualified notice", "LEG-7", ID{Kind: workflow.ObligationNotice, Subject: core.WorkflowNoticeSubject("LEG-7", "a"), Episode: 1}, true},
		{"step", "LEG-7", ID{Kind: workflow.ObligationStep, Subject: "LEG-7/a/1/planner/1", Episode: 1}, true},
		{"step issue with prefix", "workflow:LEG-7", ID{Kind: workflow.ObligationStep, Subject: "workflow:LEG-7/a/1/planner/1", Episode: 1}, true},
		{"other kind", "LEG-7", ID{Kind: "start", Subject: "LEG-7/a", Episode: 1}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issues := []workflow.State{{Issue: tc.issue}}
			r := workflowRouting{s: WorkflowState{Issues: issues}}
			r.workPoint(0, tc.ref)
			// Workflow's work-point step is currently a no-op; routing it copies the issue slice.
			if got := &r.s.Issues[0] != &issues[0]; got != tc.routed {
				t.Fatalf("routed to %q = %v, want %v", tc.issue, got, tc.routed)
			}
		})
	}
}
