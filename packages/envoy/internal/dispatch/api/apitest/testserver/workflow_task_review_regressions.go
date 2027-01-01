//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

type outsideGrantRecoveryFixture struct {
	source, Taker TaskWorkflowRig
	Grant         workflowstore.TaskGrant
	Take          map[string]any
	Task          string
	Worker        TourCaller
	Binding       string
}

func TakeOutsideTaskForRecovery(t *testing.T, source TaskWorkflowRig, task string) outsideGrantRecoveryFixture {
	t.Helper()
	taker, team := ActiveTaskTeam(t, source.RouteTour)
	before := ReadDependencyWorkflow(t, source)
	slot := apitest.TaskSlotIn(t, *before.TaskWorkflow, task)
	f := outsideGrantRecoveryFixture{
		source: source, Taker: taker, Task: task,
		Take: apitest.OutsideTaskTakeBody(taker.Issue.Key, team, slot.ReadinessRevision, "acme/source", "implementer"),
	}
	f.Grant = apitest.DecodeBody[workflowstore.TaskGrant](t, apitest.WantStatus(t, "the proven architect takes the original source task",
		f.Request(t, f.Take), http.StatusOK))
	if f.Grant.Task != "default/"+task || f.Grant.TeamRun != team || f.Grant.Attempt == "" {
		t.Fatalf("outside take did not identify its original task and executing team: %+v", f.Grant)
	}
	f.Worker = taker.Worker(t, "session-outside-grant-recovery-worker")
	f.Binding = uuid.NewString()
	apitest.WantStatus(t, "confirm the exact outside launch", source.Call(t, http.MethodPut, "/runs/"+f.Grant.Attempt+"/launches/1", taker.Daemon,
		map[string]any{"team_run": team, "session": f.Worker.Token, "binding_id": f.Binding,
			"readiness_revision": source.LaunchRevision(t, f.Grant.Attempt)}), http.StatusOK)
	bound, slot := f.Read(t)
	if len(bound.Attempts) != len(before.Attempts)+1 {
		t.Fatalf("one take created %d attempts, want 1", len(bound.Attempts)-len(before.Attempts))
	}
	apitest.WantStatus(t, "the bound outside launch can receive work", f.LaunchEligibility(t), http.StatusOK)
	observe := f.Observation(slot.ReadinessRevision)
	apitest.WantStatus(t, "observation requires the executing team's proven architect",
		f.Request(t, apitest.WithFields(observe, map[string]any{"architect_session": "session-not-the-architect"})), http.StatusForbidden)
	for _, request := range []map[string]any{f.Take, observe} {
		got := apitest.DecodeBody[workflowstore.TaskGrant](t, apitest.WantStatus(t, "recover the live grant", f.Request(t, request), http.StatusOK))
		if got != f.Grant {
			t.Fatalf("request %v recovered %+v, want the original grant %+v", request, got, f.Grant)
		}
	}
	recovered, _ := f.Read(t)
	if len(recovered.Attempts) != len(bound.Attempts) {
		t.Fatalf("recovering the live grant changed the attempt count from %d to %d", len(bound.Attempts), len(recovered.Attempts))
	}
	return f
}

func (f outsideGrantRecoveryFixture) Read(t *testing.T) (legionkit.IssueWorkflowSnapshotForTest, workflowstore.TaskSlot) {
	t.Helper()
	view := ReadDependencyWorkflow(t, f.source)
	slot := apitest.TaskSlotIn(t, *view.TaskWorkflow, f.Task)
	attempt := apitest.TaskAttemptIn(t, *view.TaskWorkflow, f.Grant.Attempt)
	if view.Issue != f.source.Issue.Key || !view.Open || slot.Key != f.Grant.Task || slot.Attempt != f.Grant.Attempt ||
		slot.Ready || slot.ClosedAt != nil || slot.Cancelled || !attempt.Current || attempt.Report != nil ||
		attempt.TeamIssue != f.Taker.Issue.Key || attempt.TeamRun != f.Grant.TeamRun ||
		len(attempt.Launches) != 1 || attempt.Launches[0].Number != 1 || attempt.Launches[0].Retired || attempt.Launches[0].Session != f.Worker.Token {
		t.Fatalf("source no longer holds the original outside grant and launch: slot=%+v, attempt=%+v", slot, attempt)
	}
	return view, slot
}

func (f outsideGrantRecoveryFixture) Request(t *testing.T, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return f.source.Call(t, http.MethodPost, "/tasks/"+f.Task+"/take", f.Taker.Daemon, body)
}

func (f outsideGrantRecoveryFixture) Observation(revision int64) map[string]any {
	return apitest.WithFields(apitest.TakeTaskBody(f.Grant.TeamRun, uuid.NewString(), revision), map[string]any{
		"team_issue": f.Taker.Issue.Key, "architect_session": f.Take["architect_session"], "held_attempt": f.Grant.Attempt,
	})
}

func (f outsideGrantRecoveryFixture) LaunchEligibility(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	path := "/runs/" + f.Grant.Attempt + "/launches/1?task=" + f.Grant.Task
	request := f.source.RequestFor(t, http.MethodGet, path, f.Taker.Daemon, nil)
	request.Header.Set("X-Dispatch-Task-Session", f.Worker.Token)
	request.Header.Set("X-Dispatch-Task-Team", f.Grant.TeamRun)
	request.Header.Set("X-Dispatch-Task-Binding", f.Binding)
	return f.source.Serve(request)
}

func (f outsideGrantRecoveryFixture) RequireRefusal(t *testing.T, body map[string]any) {
	t.Helper()
	response := f.Request(t, body)
	if response.Code != http.StatusConflict {
		t.Fatalf("recovery of held grant %+v returned HTTP %d, want %d: %s",
			f.Grant, response.Code, http.StatusConflict, response.Body.String())
	}
}
