package api

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

// TestOutsideLaunchRoutesAdmitOnlyTheRecordedExecutingDaemon: an outside team's attempt records
// the team's project as its executing project. The router admits that project's proven daemon
// on the launch's confirmation (PUT), retirement (DELETE) and the task's release, and the
// native handler decides in its transaction. The source issue's own daemon and a third
// project's daemon are refused on each route and change nothing. A repeated confirmation and a
// repeated retirement answer the same and change nothing more.
func TestOutsideLaunchRoutesAdmitOnlyTheRecordedExecutingDaemon(t *testing.T) {
	t.Parallel()
	source := newTaskWorkflowRig(t)
	setDefaultRepository(t, source.handler, legionProjectOf(source.issue.Key), "acme/source")
	source.setPlan(t, graphTask("work"))
	// The fixture takes the task and confirms launch 1 as the executing team's daemon.
	held := takeOutsideTaskForRecovery(t, source, "work")
	third, thirdRun := activeTaskTeam(t, source.routeTour)
	if legionProjectOf(third.issue.Key) == legionProjectOf(held.taker.issue.Key) ||
		legionProjectOf(held.taker.issue.Key) == legionProjectOf(source.issue.Key) || thirdRun == held.grant.TeamRun {
		t.Fatal("the test did not create three projects")
	}
	launch := "/runs/" + held.grant.Attempt + "/launches/1"
	view, slot := held.read(t)
	binding := report.Binding{
		TeamRun: held.grant.TeamRun, Session: held.worker.Token, BindingID: held.binding,
		ReadinessRevision: slot.ReadinessRevision, Repository: "acme/source",
	}
	unchanged := func(what string, before issueWorkflowSnapshot) {
		t.Helper()
		after := readDependencyWorkflow(t, source)
		if after.Revision != before.Revision || !reflect.DeepEqual(taskAttemptIn(t, *after.TaskWorkflow, held.grant.Attempt),
			taskAttemptIn(t, *before.TaskWorkflow, held.grant.Attempt)) {
			t.Fatalf("%s changed the outside attempt: revision %d to %d", what, before.Revision, after.Revision)
		}
	}
	refused := func(what string, response *httptest.ResponseRecorder) {
		t.Helper()
		wantCode(t, wantStatus(t, what, response, http.StatusForbidden), "RUN_REPORT_FORBIDDEN")
	}

	confirmed := decodeBody[report.Confirmation](t, wantStatus(t, "the executing daemon confirms its placed launch",
		source.call(t, http.MethodPut, launch, held.taker.daemon, binding), http.StatusOK))
	view, _ = held.read(t)
	again := decodeBody[report.Confirmation](t, wantStatus(t, "the executing daemon repeats the same confirmation",
		source.call(t, http.MethodPut, launch, held.taker.daemon, binding), http.StatusOK))
	if !reflect.DeepEqual(again, confirmed) {
		t.Fatalf("the repeated confirmation answered %+v, first %+v", again, confirmed)
	}
	unchanged("the repeated confirmation", view)

	refused("the source issue's own daemon cannot confirm the outside launch",
		source.call(t, http.MethodPut, launch, source.daemon, binding))
	refused("a third project's daemon cannot confirm the outside launch",
		source.call(t, http.MethodPut, launch, third.daemon, binding))
	refused("the source issue's own daemon cannot retire the outside launch",
		source.call(t, http.MethodDelete, launch, source.daemon, nil))
	refused("a third project's daemon cannot retire the outside launch",
		source.call(t, http.MethodDelete, launch, third.daemon, nil))
	unchanged("the refused confirmations and retirements", view)

	retired := decodeBody[report.Retirement](t, wantStatus(t, "the executing daemon retires its launch",
		source.call(t, http.MethodDelete, launch, held.taker.daemon, nil), http.StatusOK))
	after := readDependencyWorkflow(t, source)
	got := taskAttemptIn(t, *after.TaskWorkflow, held.grant.Attempt)
	if len(got.Launches) != 1 || !got.Launches[0].Retired {
		t.Fatalf("the executing daemon's retirement left launches %+v", got.Launches)
	}
	replayed := decodeBody[report.Retirement](t, wantStatus(t, "the executing daemon repeats the same retirement",
		source.call(t, http.MethodDelete, launch, held.taker.daemon, nil), http.StatusOK))
	if !reflect.DeepEqual(replayed, retired) {
		t.Fatalf("the repeated retirement answered %+v, first %+v", replayed, retired)
	}
	unchanged("the repeated retirement", after)

	release := "/tasks/" + held.task + "/release/close"
	closeBody := map[string]any{"team_run": held.grant.TeamRun, "attempt": held.grant.Attempt}
	refused("a third project's daemon cannot close the outside team's custody",
		source.call(t, http.MethodPost, release, third.daemon, closeBody))
	unchanged("the refused close", after)
	closed := decodeBody[report.TaskRelease](t, wantStatus(t, "the executing daemon closes the custody of its retired launch",
		source.call(t, http.MethodPost, release, held.taker.daemon, closeBody), http.StatusOK))
	if closed.ReleaseID == "" || closed.ClosedAt == nil || len(closed.Launches) != 0 {
		t.Fatalf("closing after the retirement answered %+v, want a release with no launch left to end", closed)
	}
}
