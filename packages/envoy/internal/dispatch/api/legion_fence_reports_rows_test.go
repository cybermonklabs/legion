//go:build testhooks

package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type reportsRun struct {
	issue, run string
	body       report.Submission
}

func (r reportsRun) path(rest string) string {
	return "/api/v2/issues/" + r.issue + "/runs/" + r.run + rest
}

func (rig *fenceRig) reportsLaunched(t *testing.T, task bool) reportsRun {
	t.Helper()
	launched := reportsRun{
		issue: createdIssue(t, "file an issue whose worker reports", rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": fenceTestProject, "title": "The work a worker reports", "force": true,
		})).Key,
		run: uuid.NewString(),
		body: report.Submission{Launch: 1, BindingID: uuid.NewString(), Session: "ses-the-reporting-worker", Facts: report.Facts{
			Summary: "Ready for review", Commit: taskWorkflowHead, Body: `{"summary":"Ready for review"}`,
		}},
	}
	prefix := "/api/v2/issues/" + launched.issue
	write := func(method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		return wantStatus(t, method+" "+path+" at fence 2", rig.serve(rig.daemonWrite(t, method, path, 2, body)), http.StatusOK)
	}
	binding := report.Binding{Session: launched.body.Session, BindingID: launched.body.BindingID}
	if task {
		revision := func() int64 {
			t.Helper()
			return decodeBody[taskWorkflowSnapshot](t, wantStatus(t, "read the workflow",
				rig.asPerson(t, http.MethodGet, prefix+"/workflow", nil), http.StatusOK)).Tasks[0].ReadinessRevision
		}
		write(http.MethodPut, prefix+"/plans/"+uuid.NewString(), map[string]any{
			"source": "default", "generation": 1, "tasks": []map[string]any{{"id": "work", "role": "implementer"}},
		})
		binding.TeamRun = uuid.NewString()
		launched.run = decodeBody[taskTakeResult](t, write(http.MethodPost, prefix+"/tasks/work/take",
			takeTaskBody(binding.TeamRun, uuid.NewString(), revision()))).Attempt
		binding.ReadinessRevision = revision()
	} else {
		write(http.MethodPut, prefix+"/steps/"+launched.run, implementerStart(daemonSessionOf(fenceTestProject)))
		binding.Start = 1
	}
	write(http.MethodPut, launched.path("/launches/1"+durableReportBind), binding)
	return launched
}

func (rig *fenceRig) reportsForwarded(t *testing.T, launched reportsRun, epoch int64, key string) *http.Request {
	t.Helper()
	request := rig.daemonWrite(t, http.MethodPut, launched.path("/reports"), epoch, launched.body)
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	return request
}

// TestARaiseRefusesEachReportWriteBeforeItCommits: TestARaiseRefusesEachDaemonRouteBeforeItCommits's
// proof for the writes of FENCEA's daemon on a worker's report: the report it forwards under an
// Idempotency-Key, of a step's launch and of a task's attempt, and the application and the return of
// an accepted receipt. Each is one transaction, so a refused report leaves no receipt, handoff, event,
// task decision, key, kept acceptance or kept refusal, and a refused application or return leaves the
// receipt accepted.
func TestARaiseRefusesEachReportWriteBeforeItCommits(t *testing.T) {
	t.Parallel()
	memory := filestest.NewMemory()
	rig := newFenceRigOn(t, testServerOptions{settle: time.Hour, files: memory})
	requireFenceAnswer(t, "the raise to 2", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, 2)), fenceTestProject, 2)
	var launched reportsRun
	var receipt string
	launch := func(task bool) func(t *testing.T) {
		return func(t *testing.T) { launched = rig.reportsLaunched(t, task) }
	}
	accept := func(t *testing.T) {
		launched = rig.reportsLaunched(t, false)
		receipt = decodeBody[report.Receipt](t, wantStatus(t, "the report accepted at fence 2",
			rig.serve(rig.reportsForwarded(t, launched, 2, uuid.NewString())), http.StatusOK)).ID
	}
	const reportKey, taskReportKey = "a-deposed-daemons-forwarded-report", "a-deposed-daemons-forwarded-task-report"
	rig.requireARaiseRefusesEach(t, memory, []fenceRouteWrite{
		{route: "PUT /api/v2/issues/{key}/runs/{run}/reports", key: reportKey, before: launch(false),
			request: func(t *testing.T) *http.Request { return rig.reportsForwarded(t, launched, 2, reportKey) }},
		{route: "PUT /api/v2/issues/{key}/runs/{run}/reports", also: "of a task's attempt", key: taskReportKey, before: launch(true),
			request: func(t *testing.T) *http.Request { return rig.reportsForwarded(t, launched, 2, taskReportKey) }},
		{route: "PUT /api/v2/issues/{key}/runs/{run}/report-applications/{receipt}", before: accept,
			request: func(t *testing.T) *http.Request {
				return rig.daemonWrite(t, http.MethodPut, launched.path("/report-applications/"+receipt), 2, struct{}{})
			}},
		{route: "PUT /api/v2/issues/{key}/runs/{run}/report-returns/{receipt}", before: accept,
			request: func(t *testing.T) *http.Request {
				return rig.daemonWrite(t, http.MethodPut, launched.path("/report-returns/"+receipt), 2, map[string]any{"reason": "The commit is not on the branch."})
			}},
	})
}

// TestAReportTheFenceRefusedIsTakenFromTheNewLeader: a report's key keeps Dispatch's decision past the
// key's own row, an acceptance in workflow_run_report_acceptances and a refusal in
// workflow_run_report_refusals, and a repeat is answered from them before it claims the key. The
// decision is written in the report's own transaction, so a keyed report of FENCEA's daemon at FENCEA/2
// that the fence refuses at its commit answers 409 STALE_EPOCH and keeps neither, whether that
// transaction accepted the report or, on a closed issue, refused it. The new leader's repeat of the
// report at FENCEA/3 under the same key, the issue open again, runs and is accepted, its acceptance is
// kept with its receipt, and a second repeat is answered that acceptance, a replay.
func TestAReportTheFenceRefusedIsTakenFromTheNewLeader(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		closed bool
	}{
		{name: "a report its transaction accepted"},
		{name: "a report its transaction refused", closed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const key = "the-outbox-rows-report"
			rig := newFenceRigOn(t, testServerOptions{settle: time.Hour})
			requireFenceAnswer(t, "the old leader's raise", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, 2)), fenceTestProject, 2)
			launched := rig.reportsLaunched(t, false)
			move := func(status string) {
				t.Helper()
				wantStatus(t, "a person moves the issue to "+status, rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+launched.issue,
					map[string]any{"status": status}), http.StatusOK)
			}
			if row.closed {
				move("done")
			}
			awaitBackgroundWrites(t, rig.served)
			checks := rig.checkCounts(t)
			reached, release := rig.check.arm(t)
			written := rig.sent(rig.reportsForwarded(t, launched, 2, key))
			testwait.Receive(t, "the old leader's report to pass the first check", reached)
			requireFenceAnswer(t, "the new leader's raise", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, 3)), fenceTestProject, 3)
			before := databaseFingerprint(t, rig.database)
			release()
			requireFenceRefusal(t, "the old leader's report", testwait.Receive(t, "the old leader's report", written),
				http.StatusConflict, contracts.StaleEpochCode, "")
			awaitBackgroundWrites(t, rig.served)
			assertUnchanged(t, "the old leader's report", before, databaseFingerprint(t, rig.database))
			rig.requireChecksCounted(t, "the old leader's report", checks, map[string]int64{"request/passed": 1, "transaction/stale_epoch": 1})
			if row.closed {
				move("in_progress")
			}

			repeat := wantStatus(t, "the new leader's repeat", rig.serve(rig.reportsForwarded(t, launched, 3, key)), http.StatusOK)
			receipt := decodeBody[report.Receipt](t, repeat)
			if replayed(repeat) || receipt.Status != report.Accepted || !receipt.ForLaunch(launched.issue, launched.run, 1, launched.body.Session) ||
				!receipt.Facts.SameAs(launched.body.Facts) {
				t.Errorf("the new leader's repeat answered %s (replayed %v), want it run and the report accepted", repeat.Body.String(), replayed(repeat))
			}
			if kept := countRows(t, rig.database, `
				select count(*) from workflow_run_report_acceptances a join workflow_run_reports r on r.id = a.receipt_id
				where a.request_key = $1 and r.id = $2 and r.issue_key = $3`, key, receipt.ID, launched.issue); kept != 1 {
				t.Errorf("the key keeps %d acceptances of the receipt %s, want one", kept, receipt.ID)
			}
			second := wantStatus(t, "a second repeat", rig.serve(rig.reportsForwarded(t, launched, 3, key)), http.StatusOK)
			if !replayed(second) || decodeBody[report.Receipt](t, second).ID != receipt.ID {
				t.Errorf("a second repeat answered %s (replayed %v), want the first repeat's answer replayed, %s", second.Body.String(), replayed(second), repeat.Body.String())
			}
		})
	}
}
