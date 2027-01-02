//go:build e2e

package daemon

import (
	"fmt"
	"net/http"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

type statesTeam struct {
	*statesProof
	client *dispatch.HTTPClient
	id     string
}

func (r *statesProof) newStatesTeam() *statesTeam {
	return &statesTeam{statesProof: r, client: typedPlanDispatchClient(r.t, r.cfg), id: uuid.NewString()}
}

func (c *statesTeam) plan(issue string, tasks ...dispatch.WorkflowTask) {
	if _, err := c.client.PutTaskPlan(c.t.Context(), issue, workflow.PlanID(issue, 1),
		dispatch.TaskPlanWrite{Generation: 1, Source: "default", Group: "owner", Tasks: tasks}); err != nil {
		c.fail("team-plan", "write the plan of %s: %v", issue, err)
	}
}

func (c *statesTeam) launch(issue, task string, pull statesPull) (attempt string, binding report.Binding) {
	binding = report.Binding{TeamRun: c.id, BindingID: uuid.NewString(), Session: "states-" + uuid.NewString(),
		Repository: pull.repository(), Revision: pull.head}
	c.appWait("team-launch", func() (bool, string) {
		slot := typedPlanSlot(c.t, readTypedPlan(c.t, c.client, issue), task)
		var err error
		if slot.Ready {
			_, err = c.client.TakeTask(c.t.Context(), issue, slot.Key,
				dispatch.TaskTake{TeamRun: c.id, RequestID: uuid.NewString(), ReadinessRevision: slot.ReadinessRevision})
		} else if slot.Attempt != "" && slot.LaunchReady {
			attempt, binding.AgentKey, binding.ReadinessRevision = slot.Attempt, slot.Role, slot.ReadinessRevision
			if _, err = c.client.ConfirmTaskLaunch(c.t.Context(), issue, attempt, 1, binding); err == nil {
				return true, ""
			}
		}
		if err != nil && !dispatchRefusalIs(err, http.StatusConflict, "RUN_REPORT_CONFLICT") {
			c.fail("team-launch", "start the %s of %s: %v", task, issue, err)
		}
		return false, fmt.Sprintf("the slot of %s's %s is %+v (%v), want its launch confirmed", issue, task, slot, err)
	})
	return attempt, binding
}

func (c *statesTeam) complete(issue, task string, pull statesPull) {
	attempt, binding := c.launch(issue, task, pull)
	facts := report.Facts{Summary: "The " + task + " of " + issue + " is complete.", Commit: pull.head, Body: `{}`}
	if binding.AgentKey != string(claim.RoleImplementer) {
		facts.Verdict = "pass"
	} else if pull.number != 0 {
		facts.PullRequest = &report.ResultPullRequest{Repository: pull.repository(), Number: pull.number}
	}
	if _, err := c.client.SubmitRunReport(c.t.Context(), issue, attempt, report.Submission{
		Launch: 1, BindingID: binding.BindingID, Session: binding.Session, Facts: facts,
	}); err != nil {
		c.fail("team-report", "report the %s of %s: %v", task, issue, err)
	}
	c.appWait("team-report", func() (bool, string) {
		reported, _ := taskAttemptOf(readTypedPlan(c.t, c.client, issue), attempt)
		return reported.PassStands, fmt.Sprintf("the reported %s of %s decided %q (its pass stands: %t)", task, issue, reported.Decision, reported.PassStands)
	})
}
