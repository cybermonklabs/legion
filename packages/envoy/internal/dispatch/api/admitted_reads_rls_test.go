package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (rig closeRig) hideFrom(t *testing.T, caller tourCaller) {
	t.Helper()
	makeProjectPrivateTo(t, rig.database, rig.served.deps.Events, rig.project, "bob")
	wantStatus(t, "hide the issue from a read by the credential that lists its project", rig.send(t, http.MethodGet, "", caller, nil), http.StatusNotFound)
}

func (rig closeRig) send(t *testing.T, method, path string, caller tourCaller, body any) *httptest.ResponseRecorder {
	t.Helper()
	return rig.serve(rig.request(t, apiRoute{routeRow: routeRow{Method: method, Pattern: "/api/v2/issues/" + rig.issue + path}}, tourRequest{As: caller, Body: body}, ""))
}

func (rig closeRig) worker(t *testing.T, session string) tourCaller {
	t.Helper()
	return taskWorkflowRig{routeTour: rig.routeTour, issue: tourIssue{Key: rig.issue}, daemon: rig.daemon}.worker(t, session)
}

func TestTheDaemonOfAPrivateProjectClosesItsIssueByItsChecks(t *testing.T) {
	t.Parallel()
	rig := newCloseRig(t, "VPRA")
	rig.approveVerification(t, checkStatesBlock("k1", ciCheckOrdinary, "The command exits successfully."))
	rig.protectedMerge(t, 70)
	unmet := rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t))
	rig.hideFrom(t, rig.daemon)
	hidden := rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t))
	if code, _ := refusalOf(t, unmet); hidden.Code != unmet.Code || !strings.Contains(hidden.Body.String(), code) || rig.status(t) == "done" {
		t.Fatalf("with a check unmet the close answers %d %s, and %d %s before its project was private", hidden.Code, hidden.Body, unmet.Code, unmet.Body)
	}
	giveProjectBackToTheReader(t, rig.database, rig.served.deps.Events, rig.project)
	rig.record(t, "k1", "pass", headCommit)
	rig.passStands(t, "k1", model.PassStandsYes)
	rig.hideFrom(t, rig.daemon)
	wantClosed(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), closeOutcomeClosed)
	if mark := rig.closedMark(t); mark == nil || mark.Disposition != model.IssueCloseVerified {
		t.Fatalf("the private project's close left mark %+v, want a verified one", mark)
	}
}

func TestAnOrdinaryCloseInAPrivateProjectWaitsForItsChecks(t *testing.T) {
	t.Parallel()
	rig := newCloseRig(t, "VPRO")
	rig.verification(t, checkStatesBlock("k1", ciCheckOrdinary, "The command exits successfully."))
	linkPullRequests(t, rig.handler, rig.issue, "https://github.com/acme/gadgets/pull/5")
	writePullRequestHeads(t, rig.database, pullRequestHead{repo: "acme/gadgets", number: 5, state: "merged", mergedAt: &mergedHeadsAt})
	worker := rig.worker(t, "session-worker")
	done := map[string]any{"status": "done"}
	wantRefusal := func(what string) {
		t.Helper()
		response := rig.send(t, http.MethodPatch, "", worker, done)
		if code, _ := refusalOf(t, response); code != apicode.IssueChecksNotPassing.Name() || rig.status(t) == "done" {
			t.Fatalf("%s a close with a check unmet answers %d %s, want %s", what, response.Code, response.Body, apicode.IssueChecksNotPassing.Name())
		}
	}
	wantRefusal("while its project is public")
	rig.hideFrom(t, worker)
	wantRefusal("in the private project")
	giveProjectBackToTheReader(t, rig.database, rig.served.deps.Events, rig.project)
	rig.record(t, "k1", "pass", fmt.Sprintf("%040d", 5))
	rig.hideFrom(t, worker)
	wantStatus(t, "close the private project's issue once its check passes", rig.send(t, http.MethodPatch, "", worker, done), http.StatusOK)
}

func TestAResultInAPrivateProjectIsHeldToItsIssue(t *testing.T) {
	t.Parallel()
	rig := newCloseRigHolding(t, "VPRR", map[string]bool{headCommit: true})
	rig.verification(t, twoChecks)
	rig.protectedMerge(t, 70)
	worker := rig.worker(t, "session-tester")
	holders := map[string]any{"holders": []map[string]any{{"role": "tester", "session": "session-tester"}}}
	result := func(commit string) map[string]any {
		return map[string]any{"check": "k1", "verdict": "pass", "commit": commit, "negative_control": "Broke what the check proves and the run failed."}
	}
	const unknown = "9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d"
	wantStatus(t, "publish the tester's session", rig.send(t, http.MethodPut, "/role-holder-session-set", rig.daemon, holders), http.StatusOK)
	public := decodeBody[checkResultDryRun](t, wantStatus(t, "preview the result while its project is public",
		rig.send(t, http.MethodPost, "/results/dry-run", worker, result(headCommit)), http.StatusOK))
	if !strings.Contains(public.Line, "tester") {
		t.Fatalf("the public preview %q names no role, so it compares nothing", public.Line)
	}
	refuseUnknown := func(what string) {
		t.Helper()
		for _, path := range []string{"/results/dry-run", "/results"} {
			response := rig.send(t, http.MethodPost, path, worker, result(unknown))
			if code, text := refusalOf(t, response); code != "RESULT_COMMIT_UNKNOWN" || !strings.Contains(text, closeRepo) {
				t.Fatalf("%s %s of a commit that %s doesn't hold answers %d %s, want RESULT_COMMIT_UNKNOWN", what, path, closeRepo, response.Code, response.Body)
			}
		}
	}
	refuseUnknown("while its project is public")
	rig.hideFrom(t, worker)
	refuseUnknown("in the private project")
	wantStatus(t, "repeat the same role holders in the private project", rig.send(t, http.MethodPut, "/role-holder-session-set", rig.daemon, holders), http.StatusOK)
	private := decodeBody[checkResultDryRun](t, wantStatus(t, "preview the result in the private project",
		rig.send(t, http.MethodPost, "/results/dry-run", worker, result(headCommit)), http.StatusOK))
	if private != public {
		t.Errorf("the preview reads %q in the private project, and %q before", private.Line, public.Line)
	}
	wantStatus(t, "record the result at the pull request's head", rig.send(t, http.MethodPost, "/results", worker, result(headCommit)), http.StatusCreated)
}
