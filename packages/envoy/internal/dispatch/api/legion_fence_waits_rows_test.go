//go:build testhooks

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func fenceCloseAndWaitRows(t *testing.T) (*fenceRig, *filestest.Memory, []fenceRouteWrite) {
	t.Helper()
	github := &tourGitHub{answers: map[string]http.HandlerFunc{}}
	rig, memory := newFenceRowsRig(t, testServerOptions{
		app:           &auth.AppConfig{ClientID: "Iv1.fence", PEM: fixtureAppPEM(t)},
		githubAPIBase: githubtest.Server(t, githubtest.Spec{Handle: github.serve}),
	})

	atFence2 := &routeTour{github: github, database: rig.database, handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.Header.Get("Authorization"), fenceDaemonTokenOf(fenceTestProject)) {
			r.Header.Set(contracts.LegionEpochHeader, fenceTestProject+"/2")
		}
		rig.handler.ServeHTTP(w, r)
	})}
	tasksOf := func(title string) taskWorkflowRig {
		return taskWorkflowRig{routeTour: atFence2, issue: tourIssue{Key: createdIssue(t, "file "+title, rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": fenceTestProject, "title": title, "force": true,
		})).Key}, daemon: tourCaller{Token: fenceDaemonTokenOf(fenceTestProject), Broker: rig.caller}}
	}
	write := func(method, path string, body any) func(t *testing.T) *http.Request {
		return func(t *testing.T) *http.Request { return rig.daemonWrite(t, method, "/api/v2/issues/"+path, 2, body) }
	}

	waiting := tasksOf("the task whose worker waits")
	waiting.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
	proof := report.TaskWaitProof{Task: "default/work", Launch: 1, Session: "ses-a-waiting-worker", TeamRun: uuid.NewString()}
	proof.Attempt = waiting.take(t, "work", proof.TeamRun)
	proof.BindingID = waiting.confirm(t, proof.Attempt, proof.TeamRun, tourBearer(proof.Session))
	wait := waiting.issue.Key + "/workflow/waits/" + uuid.NewString()
	declare := write(http.MethodPut, wait, map[string]any{"task_wait": report.TaskWaitDeclaration{
		TaskWaitProof: proof, WaitingOn: "the build", WakeAt: time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond),
	}})

	prepared := tasksOf("the task whose pull request is prepared")
	servePreparedRepositoryRead(prepared)
	setDefaultRepository(t, rig.handler, fenceTestProject, preparedFixtureRepo)
	plan := createIssueDocument(t, rig.handler, prepared.issue.Key, "plan.md", "A legacy plan.")
	wantStatus(t, "record the legacy plan", prepared.call(t, http.MethodPut, "/plans/"+uuid.NewString(), prepared.daemon, map[string]any{
		"source": "owner", "artifact_id": plan.ID, "version": 1, "generation": 1,
		"tasks": []map[string]any{{"id": "d", "steps": []string{"reviewer"}}},
	}), http.StatusOK)
	servePreparedPullGitHub(t, prepared, "legion/"+prepared.issue.Key+".d", time.Now().UTC().Truncate(time.Second), preparedPullGitHubCase{})
	checkPull := write(http.MethodPost, prepared.issue.Key+preparedPullRoute, preparedPullBody(prepared.issue.Key))

	closing := closeRig{routeTour: atFence2, issue: tasksOf("the issue whose merge is recorded").issue.Key}
	closing.protectedMerge(t, 70)
	closeIt := func(t *testing.T) *http.Request {
		return rig.daemonWrite(t, http.MethodPost, "/api/v2/issues/"+closing.issue+"/close", 2,
			map[string]any{"request_id": uuid.NewString(), "expected_revision": closing.revision(t)})
	}

	return rig, memory, []fenceRouteWrite{
		{route: "POST /api/v2/issues/{key}/close", request: closeIt, refusedAtLeast: 2, admitted: func(t *testing.T, response *httptest.ResponseRecorder) {
			wantClosed(t, response, closeOutcomeClosed)
			if records := closing.closeRecords(t); records != 1 {
				t.Errorf("the admitted close stored %d answers, want one", records)
			}
		}},
		{route: "POST /api/v2/issues/{key}/close", also: "a closed issue", request: closeIt, admitted: func(t *testing.T, response *httptest.ResponseRecorder) {
			wantClosed(t, response, closeOutcomeAlreadyClosed)
			if records := closing.closeRecords(t); records != 2 {
				t.Errorf("the admitted already-closed request stored %d answers, want two", records)
			}
		}},
		{route: "PUT /api/v2/issues/{key}/workflow/waits/{id}", also: "a task's wait", request: declare,
			admitted: func(t *testing.T, response *httptest.ResponseRecorder) {
				if rows := countRows(t, rig.database, `select count(*) from workflow_task_waits where issue_key = $1 and ended_at is null`, waiting.issue.Key); rows != 1 {
					t.Errorf("the admitted declaration left %d current waits, want one: %s", rows, response.Body.String())
				}
			}},
		{route: "PUT /api/v2/issues/{key}/workflow/waits/{id}/acknowledgement", also: "a task's wait", request: write(http.MethodPut, wait+"/acknowledgement",
			map[string]any{"task_wait": proof}), admitted: func(t *testing.T, response *httptest.ResponseRecorder) {
			if rows := countRows(t, rig.database, `select count(*) from workflow_task_waits where issue_key = $1 and ended_at is not null`, waiting.issue.Key); rows != 1 {
				t.Errorf("the admitted acknowledgement ended %d waits, want one: %s", rows, response.Body.String())
			}
		}},
		{route: "POST /api/v2/issues/{key}/workflow/prepared-pull-check", reads: true, request: checkPull, admitted: func(t *testing.T, response *httptest.ResponseRecorder) {
			if answer := decodeBody[preparedPullCheckResult](t, response); answer.Reason != "prepared" {
				t.Errorf("the admitted computation answered %q, want prepared", answer.Reason)
			}
		}},
	}
}

// TestARaiseBetweenAVerifiedClosesTransactionsKeepsOnlyItsSettlement: a verified close of an issue
// whose spec holds a live edit no version holds yet, sent by FENCEA's daemon at FENCEA/2, saves the
// edit in a transaction of its own (settleIssueBeforeClose), which passes its step and commits. The
// close is held in its second transaction (afterIssueLoad), which would record the refusal
// CLOSE_REVISION_STALE, since the saved version moved the issue's revision. FENCEA's fence is raised
// to 3; released, that transaction is refused at its step: the close answers 409 STALE_EPOCH, the
// saved version stays and no record names the request_id, so the same request at FENCEA/3 is judged
// anew and its refusal is recorded.
func TestARaiseBetweenAVerifiedClosesTransactionsKeepsOnlyItsSettlement(t *testing.T) {
	t.Parallel()
	rig := newFenceRigOn(t, testServerOptions{settle: time.Hour})
	requireFenceAnswer(t, "the raise to 2", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, 2)), fenceTestProject, 2)
	issue := createdIssue(t, "file the issue a deposed daemon closes", rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": fenceTestProject, "title": "An issue whose spec owes a settlement", "spec": "# Spec\n\nThe work.\n", "force": true,
	}))
	if err := insertLiveBlocks(rig.database, rig.deps.Docs, issue.PrimaryArtifactID, "A line only the settlement saves.\n",
		model.Actor{Kind: "user", ID: brokerTestPerson}); err != nil {
		t.Fatalf("edit the spec live: %v", err)
	}
	versions := func() int64 {
		t.Helper()
		return countRows(t, rig.database, `select count(*) from artifact_versions where artifact_id = $1`, issue.PrimaryArtifactID)
	}
	closing := closeRig{routeTour: &routeTour{database: rig.database}, issue: issue.Key}
	body := map[string]any{"request_id": uuid.NewString(), "expected_revision": closing.revision(t)}
	path := "/api/v2/issues/" + issue.Key + "/close"
	saved := versions() + 1

	reached := make(chan struct{})
	released, release := heldUntilReleased(t)
	var hold sync.Once
	rig.served.afterIssueLoad = func(context.Context, string) {
		hold.Do(func() {
			close(reached)
			<-released
		})
	}
	awaitBackgroundWrites(t, rig.served)
	checks := rig.checkCounts(t)
	answered := rig.sent(rig.daemonWrite(t, http.MethodPost, path, 2, body))
	testwait.Receive(t, "the close to reach its second transaction", reached)
	requireFenceAnswer(t, "the raise to 3 between the transactions", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, 3)), fenceTestProject, 3)
	before := databaseFingerprint(t, rig.database)
	release()
	requireFenceRefusal(t, "the close once the fence stands at 3", testwait.Receive(t, "the close", answered), http.StatusConflict, contracts.StaleEpochCode, "")
	awaitBackgroundWrites(t, rig.served)
	assertUnchanged(t, "the close, after its settlement", before, databaseFingerprint(t, rig.database))
	if got, records := versions(), closing.closeRecords(t); got != saved || records != 0 {
		t.Errorf("the refused close left %d versions of the spec and %d close records, want %d and none", got, records, saved)
	}
	rig.requireChecksCounted(t, "the close", checks, map[string]int64{"request/passed": 1, "transaction/passed": 1, "transaction/stale_epoch": 1})

	wantCloseRefused(t, rig.serve(rig.daemonWrite(t, http.MethodPost, path, 3, body)), apicode.CloseRevisionStale)
	if records := closing.closeRecords(t); records != 1 {
		t.Errorf("the same request at FENCEA/3 left %d close records, want its own one", records)
	}
}
