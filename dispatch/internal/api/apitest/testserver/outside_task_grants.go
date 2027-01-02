//go:build testhooks

package testserver

import (
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
)

func RosterGrantFromWorkflow(t *testing.T, source TaskWorkflowRig, attempt, teamRun, teamIssue string) apitest.RosterGrant {
	t.Helper()
	selected := ReadDependencyWorkflow(t, source)
	for _, slot := range selected.Tasks {
		if attempt != "" && slot.Attempt == attempt && slot.Key != "" {
			return apitest.RosterGrant{Issue: source.Issue.Key, Task: slot.Key, Attempt: attempt, TeamRun: teamRun,
				TeamIssue: teamIssue, Revision: selected.Revision}
		}
	}
	t.Fatalf("grant %s is missing from the original workflow: %+v", attempt, selected.Tasks)
	return apitest.RosterGrant{}
}
