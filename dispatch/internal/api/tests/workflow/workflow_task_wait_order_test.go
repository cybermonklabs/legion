//go:build testhooks

package workflow_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/workflowstore"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

func TestAWaitThatComesAfterALaterOneOfItsAgentLeavesTheLaterOneStanding(t *testing.T) {
	t.Parallel()
	timed := func() string { return uuid.Must(uuid.NewV7()).String() }
	first, second := timed(), timed()
	if first >= second {
		t.Fatalf("the ID %s of the first wait does not come before %s of the second", first, second)
	}
	for _, tc := range []struct {
		name      string
		sent      [2]string
		stands    string
		endReason report.WaitEndReason
	}{
		{name: "in the order of their saves", sent: [2]string{first, second}, stands: second},
		{name: "the earlier one last", sent: [2]string{second, first}, stands: second, endReason: report.WaitEndInterrupted},
		{name: "IDs without a time", sent: [2]string{"ffffffff-0000-4000-8000-000000000002", "00000000-0000-4000-8000-000000000001"}, stands: "00000000-0000-4000-8000-000000000001"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tour := testserver.NewRouteTour(t)
			issue := tour.Issue(t)
			rig := testserver.TaskWorkflowRig{RouteTour: tour, Issue: issue, Daemon: testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As}
			rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
			team, binding := uuid.NewString(), uuid.NewString()
			grant := apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "take the task", rig.Call(t, http.MethodPost, "/tasks/work/take", rig.Daemon,
				apitest.TakeTaskBody(team, uuid.NewString(), rig.Revision(t, "work"))), http.StatusOK))
			worker := rig.Worker(t, "session-worker-of-two-waits")
			apitest.WantStatus(t, "confirm the task launch", rig.Call(t, http.MethodPut, fmt.Sprintf("/runs/%s/launches/1", grant.Attempt), rig.Daemon, report.Binding{
				Session: worker.Token, TeamRun: team, BindingID: binding, ReadinessRevision: rig.LaunchRevision(t, grant.Attempt), WorkerKey: &worker.Broker.Jkt,
			}), http.StatusOK)

			declared := map[string]*report.TaskWait{}
			for _, id := range tc.sent {
				request := rig.RequestFor(t, http.MethodPut, "/workflow/waits/"+id, worker, map[string]any{"task_wait": report.TaskWaitDeclaration{
					TaskWaitProof: report.TaskWaitProof{Task: grant.Task, Attempt: grant.Attempt, Launch: 1, Session: worker.Token, TeamRun: team, BindingID: binding},
					WaitingOn:     "the checks of " + id,
					WakeAt:        time.Now().Add(time.Hour),
				}})
				request.Header.Set(contracts.IdempotencyKeyHeader, id)
				got := apitest.WantStatus(t, "declare "+id, rig.Serve(request), http.StatusOK)
				declared[id] = apitest.DecodeBody[workflowstore.WorkflowWait](t, got).TaskWait
			}
			if last := declared[tc.sent[1]]; last == nil || last.Current != (last.ID == tc.stands) {
				t.Errorf("the last request answered %+v, want it current only when it is %s", last, tc.stands)
			}

			view := apitest.WantStatus(t, "read the waits", rig.Call(t, http.MethodGet, "/workflow", worker, nil), http.StatusOK)
			waits := map[string]*report.TaskWait{}
			for _, wait := range apitest.DecodeBody[struct {
				People workflowstore.WorkflowPeople `json:"people"`
			}](t, view).People.Waits {
				waits[wait.ID] = wait.TaskWait
			}
			for _, id := range tc.sent {
				wait := waits[id]
				switch {
				case wait == nil:
					t.Errorf("Dispatch has no wait %s", id)
				case id == tc.stands && (wait.EndedAt != nil || !wait.Current):
					t.Errorf("the newest wait is %+v, want it open", wait)
				case id != tc.stands && (wait.EndedAt == nil || wait.Current || wait.EndReason != tc.endReason):
					t.Errorf("the earlier wait is %+v, want it ended with the reason %q", wait, tc.endReason)
				}
			}
		})
	}
}
