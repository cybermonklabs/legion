package api

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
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
	rig := newCloseRigOn(t, "VPRR", map[string]bool{closeRepo: true}, map[string]bool{headCommit: true})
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

func TestAResultsLaterResolutionStillFindsALinkedRepositorysCommit(t *testing.T) {
	t.Parallel()
	const linked, commit = "acme/gadgets", "9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d"
	for index, test := range []struct {
		name, path, check, later string
		status                   int
	}{
		{"a result whose check is reworded meanwhile", "/results", "k1", siblingChecksReworded, http.StatusCreated},
		{"a pinned preview beside another check's edit", "/results/dry-run", "dispatch://%s/artifact/verification-md#b-k1@v1",
			strings.Replace(siblingChecks, "nobody reworded", "somebody reworded", 1), http.StatusOK},
	} {
		for _, private := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, private=%t", test.name, private), func(t *testing.T) {
				t.Parallel()
				held, release, stop := make(chan struct{}), make(chan struct{}), t.Context().Done()
				var first sync.Once
				project := fmt.Sprintf("VPL%c%c", 'A'+index, map[bool]rune{false: 'P', true: 'H'}[private])
				rig := newCloseRigOn(t, project, map[string]bool{closeRepo: true, linked: true}, nil, gitHubRoute{
					pattern: "GET /repos/" + closeRepo + "/commits/" + commit,
					handler: func(w http.ResponseWriter, _ *http.Request) {
						first.Do(func() {
							if offerCheckRead(held, struct{}{}, stop) == nil {
								_ = awaitCheckGate(release, stop)
							}
						})
						w.WriteHeader(http.StatusUnprocessableEntity)
						fmt.Fprintf(w, `{"message":"No commit found for SHA: %s"}`, commit)
					},
				}, gitHubRoute{
					pattern: "GET /repos/" + linked + "/pulls/5",
					handler: func(w http.ResponseWriter, _ *http.Request) {
						fmt.Fprintf(w, `{"number":5,"state":"open","merged":false,"head":{"sha":%q,"ref":"work"},"base":{"ref":"main"}}`, commit)
					},
				})
				rig.verification(t, siblingChecks)
				linkPullRequests(t, rig.handler, rig.issue, "https://github.com/"+linked+"/pull/5")
				writePullRequestHeads(t, rig.database, pullRequestHead{repo: linked, number: 5, state: "open"})
				worker, check := rig.worker(t, "session-tester"), test.check
				if strings.Contains(check, "%s") {
					check = fmt.Sprintf(check, rig.issue)
				}
				artifacts := "/api/v1/issues/" + rig.issue + "/artifacts"
				edit := map[string]any{"name": "verification.md", "content": test.later,
					"precondition": uploadBaseNamed(t, rig.handler, artifacts, "verification.md")}
				if private {
					rig.hideFrom(t, worker)
				}
				answered := make(chan *httptest.ResponseRecorder, 1)
				go func() {
					answered <- rig.send(t, http.MethodPost, test.path, worker, map[string]any{
						"check": check, "verdict": "pass", "commit": commit, "negative_control": "Broke what the check proves and the run failed.",
					})
				}()
				func() {
					defer close(release)
					testwait.Receive(t, "the first resolution to ask the issue's own repository for the commit", held)
					wantStatus(t, "edit the checks", dispatchRequest(t, rig.handler, http.MethodPost, artifacts, edit, "bob"), http.StatusCreated)
				}()
				answer := wantStatus(t, "resolve the commit again", testwait.Receive(t, "the later resolution to answer", answered), test.status)
				if test.status != http.StatusCreated {
					return
				}
				recorded := decodeBody[recordedResult](t, answer).Result
				if repo := storedCommitRepo(t, rig.database, recorded); recorded.CheckVersion != 2 || repo == nil || *repo != linked {
					t.Errorf("the result records version %d and repository %v, want the reworded check's version 2 and %s", recorded.CheckVersion, repo, linked)
				}
			})
		}
	}
}

var oneEventID = regexp.MustCompile(`"event_ids":\[[0-9]+\]`)

func TestAProjectWriteCountsTheOpenQuestionsOfItsListedProject(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssueWriteProjects(t, database)
	seedExec(t, database, "another project", `insert into projects (key, name, default_assignee) values ('ELSE', 'ELSE', 'alice')`)
	for rank, issue := range map[string][2]string{"A": {"PRIV-1", "todo"}, "B": {"PRIV-2", "done"}, "C": {"ELSE-1", "todo"}} {
		seedIssueWriteRow(t, database, issue[0], "", issue[1], rank, nil)
	}
	seedExec(t, database, "open questions on the issues", `insert into asks (issue_key, author, question)
		select unnest(array['PRIV-1', 'PRIV-1', 'PRIV-2', 'ELSE-1', 'ELSE-1', 'ELSE-1', 'ELSE-1']), '{"kind":"user","id":"alice"}', 'Which way?'`)
	request, owner := newListedTour(t, database, true, nil), newListedTour(t, database, false, nil)
	document := uploadDocument(t, request.handler, "/api/v1/projects/PRIV", "notes.md", "# Notes\n\nThe notes.\n").Artifact.ID
	seedExec(t, database, "an open question on the project's document", `insert into asks (artifact_id, author, question)
		values ($1, '{"kind":"user","id":"alice"}', 'Which way?')`, document)
	caller := newBrokerCaller(t)
	session := liveNamedToken(caller.jkt)
	session.Projects = []string{"PRIV"}
	for _, tour := range []*routeTour{request, owner} {
		tour.brokerSays("the-listed-session", session)
		tour.brokerSays("the-listed-daemon", liveDaemonTokenOf(caller.jkt, "PRIV"))
	}
	bySession := tourCaller{Token: "the-listed-session", Broker: caller}
	byDaemon := tourCaller{Token: "the-listed-daemon", Broker: caller}
	requireTaken(t, "publish the session as the project's controller", peopleRequest(t, request, http.MethodPut, controllerAPIPath("PRIV"), byDaemon,
		map[string]any{"session": brokerTestSession, "revision": 1}), http.StatusOK)
	for _, project := range []string{"PRIV", "ELSE"} {
		makeProjectPrivateTo(t, database, request.served.deps.Events, project, "bob")
	}
	steps := func(actor map[string]any, steps ...string) map[string]any {
		return map[string]any{"gated_steps": steps, "actor": actor}
	}
	ofSession := map[string]any{"kind": "session", "id": brokerTestSession}
	const stored = `select concat_ws(' ', gated_steps::text, proven_sessions) from projects where key = 'PRIV'`
	for _, write := range []struct {
		name, method, target string
		as                   tourCaller
		body                 any
		before               bool
		stored               string
	}{
		{"the gated steps by a session", http.MethodPatch, "/api/v2/projects/PRIV", bySession, steps(ofSession, "spec"), false, "{spec} f"},
		{"the gated steps by the daemon", http.MethodPatch, "/api/v2/projects/PRIV", byDaemon, steps(daemonSessionOf("PRIV"), "criteria", "spec"), false, "{criteria,spec} f"},
		{"the proven sessions on, by the controller", http.MethodPut, "/api/v1/projects/PRIV/proven-sessions", bySession, map[string]any{"actor": ofSession}, false, "{} t"},
		{"the proven sessions off, by the controller", http.MethodDelete, "/api/v1/projects/PRIV/proven-sessions", bySession, nil, true, "{} f"},
	} {
		send := func(tour *routeTour) (*httptest.ResponseRecorder, string) {
			seedExec(t, database, "the settings before the write", `update projects set gated_steps = '{}', proven_sessions = $1 where key = 'PRIV'`, write.before)
			answer := peopleRequest(t, tour, write.method, write.target, write.as, write.body)
			return answer, oneEventID.ReplaceAllString(answer.Body.String(), `"event_ids":[one]`)
		}
		answer, body := send(request)
		requireTaken(t, write.name, answer, http.StatusOK)
		if open := decodeBody[struct {
			OpenAsks int `json:"open_asks"`
		}](t, answer).OpenAsks; open != 3 {
			t.Errorf("%s answers %d open questions, want the 3 of its open issue and its document", write.name, open)
		}
		var now string
		if err := database.Pool.QueryRow(t.Context(), stored).Scan(&now); err != nil || now != write.stored {
			t.Errorf("%s stores %q (%v), want %q", write.name, now, err, write.stored)
		}
		if whole, wanted := send(owner); whole.Code != answer.Code || body != wanted {
			t.Errorf("%s answers %s, and %d %s on the owner's pool", write.name, body, whole.Code, wanted)
		}
	}
	for _, tour := range []*routeTour{request, owner} {
		if refused := peopleRequest(t, tour, http.MethodPatch, "/api/v2/projects/ELSE", bySession, steps(ofSession, "spec")); refused.Code != http.StatusForbidden && refused.Code != http.StatusNotFound {
			t.Errorf("the gated steps of a project that the credential does not list answer %d %s", refused.Code, refused.Body)
		}
	}
	listed := decodeBody[page[projectV2]](t, wantStatus(t, "list the projects", peopleRequest(t, request, http.MethodGet, "/api/v2/projects", bySession, nil), http.StatusOK))
	counts := map[string]int{}
	for _, project := range listed.Items {
		counts[project.Key] = project.OpenAsks
	}
	if want := map[string]int{"PUB": 0, "PRIV": 1, "ELSE": 0}; len(listed.Items) != len(want) || !maps.Equal(counts, want) {
		t.Errorf("a read lists the projects with %v open questions, want %v, those that its caller sees", counts, want)
	}
}
