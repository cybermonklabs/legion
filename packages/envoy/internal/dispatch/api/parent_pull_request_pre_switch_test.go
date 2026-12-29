package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// preSwitchParentChecks holds two checks CI proves at a parent's pull request whose head is the
// fork's commit: fork, whose ci_repo names the fork, and parent, whose ci_repo names the parent.
var preSwitchParentChecks = checkStatesBlock("fork", ciCheckOrdinary+` ci_check="`+checkStatesJob+`" ci_repo="`+matrixFork+`"`, "The fork runs CI.") + "\n" +
	checkStatesBlock("parent", ciCheckOrdinary+` ci_check="`+checkStatesJob+`" ci_repo="`+matrixParent+`"`, "The parent runs CI.")

// newPreSwitchParentRig is the parent matrix's rig read before the CI serving switch: the settler
// and the gate read the listener's CI record (newCheckStatesRigWith), and the results route reads it
// beside the check runs GitHub lists, runs[repo] of a repository. GitHub answers the App's
// installation lookup of the parent as installed where installed is true and 404 where it is false;
// it lists a repository's check suites (standInSuites) and GitHub Actions workflow runs, one of each
// suite of runs[repo], which only the CI reconcile asks for; the counter holds every request GitHub
// took.
func newPreSwitchParentRig(t *testing.T, verification string, installed bool, runs map[string][]map[string]any) (*parentMatrixRig, *githubtest.Counter) {
	t.Helper()
	rig := newCheckStatesRigWith(t, verification, checkStatesRigOptions{})
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, r *http.Request) {
		if !installed && strings.EqualFold(r.PathValue("owner")+"/"+r.PathValue("repo"), matrixParent) {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read","checks":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main"}`, r.PathValue("owner")+"/"+r.PathValue("repo"))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"sha":%q}`, r.PathValue("sha"))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `[]`)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/compare/{basehead}", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"status":"diverged"}`)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/check-runs", func(w http.ResponseWriter, r *http.Request) {
		listed := runs[strings.ToLower(r.PathValue("owner")+"/"+r.PathValue("repo"))]
		if page := r.URL.Query().Get("page"); page != "" && page != "1" {
			listed = nil
		}
		body, _ := json.Marshal(map[string]any{"total_count": len(listed), "check_runs": listed})
		_, _ = w.Write(body)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/check-suites", func(w http.ResponseWriter, r *http.Request) {
		suites := []any{}
		if page := r.URL.Query().Get("page"); page == "" || page == "1" {
			suites = standInSuites(r.PathValue("sha"), runs[strings.ToLower(r.PathValue("owner")+"/"+r.PathValue("repo"))])
		}
		body, _ := json.Marshal(map[string]any{"total_count": len(suites), "check_suites": suites})
		_, _ = w.Write(body)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/actions/runs", func(w http.ResponseWriter, r *http.Request) {
		workflowRuns := []any{}
		listed := map[any]bool{}
		for _, run := range runs[strings.ToLower(r.PathValue("owner")+"/"+r.PathValue("repo"))] {
			suite := run["check_suite"].(map[string]any)["id"]
			if page := r.URL.Query().Get("page"); listed[suite] || (page != "" && page != "1") {
				continue
			}
			listed[suite] = true
			workflowRuns = append(workflowRuns, map[string]any{"id": suite, "check_suite_id": suite, "event": "pull_request",
				"path": ciWorkflowPath, "run_attempt": 1, "run_started_at": ciAttemptStartedAt})
		}
		body, _ := json.Marshal(map[string]any{"total_count": len(workflowRuns), "workflow_runs": workflowRuns})
		_, _ = w.Write(body)
	})
	counter := githubtest.NewCounter(t, githubtest.Spec{Handle: mux.ServeHTTP})
	route, _, deps, served := newRegisteredTestServer(t, testServerOptions{
		store: rig.database, app: &auth.AppConfig{ClientID: "Iv1.route", PEM: fixtureAppPEM(t)}, githubAPIBase: counter.URL(),
		stagedCI: true, ciRecords: rig.listener.reader,
	})
	return &parentMatrixRig{checkStatesRig: rig, route: route, served: served, gate: NewGateReader(deps, nil)}, counter
}

// preSwitchRouteRead is one read of the results route of r's issue: each check's answer at the
// parent's pull request's head (routeLine), and the requests GitHub took during that read.
func preSwitchRouteRead(t *testing.T, r *parentMatrixRig, github *githubtest.Counter) (map[string]string, []githubtest.Request) {
	t.Helper()
	before := len(github.Requests())
	response := dispatchRequest(t, r.route, http.MethodGet, "/api/v1/issues/"+r.issue+"/results", nil, "alice")
	made := github.Requests()[before:]
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s: status=%d body=%s", r.issue, response.Code, response.Body.String())
	}
	var read eachHeadAnswer
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		t.Fatalf("decode the results of %s: %v", r.issue, err)
	}
	answers := map[string]string{}
	for _, check := range read.Checks {
		var at *eachHeadSubject
		for index := range check.PassStands.Subjects {
			subject := &check.PassStands.Subjects[index]
			if subject.Basis.Commit == eachHeadH1 && strings.EqualFold(subject.Basis.Repo, matrixParent) {
				at = subject
			}
		}
		answers[check.BlockID] = routeLine(at, check.PassStands.Answer, check.PassStands.Reason)
	}
	return answers, made
}

// githubRequestsTo is how many of requests were a GET of a path that ends in path, compared without
// case.
func githubRequestsTo(requests []githubtest.Request, path string) int {
	count := 0
	for _, request := range requests {
		if request.Method == http.MethodGet && strings.HasSuffix(strings.ToLower(request.Path), strings.ToLower(path)) {
			count++
		}
	}
	return count
}

var (
	preSwitchPass = stateAt{state: "yes", ciCase: "success", roles: []string{ciResultRole}}
	preSwitchFail = stateAt{state: "no", reason: "fail", ciCase: ciCaseFailure}
)

func preSwitchStateOf(conclusion string) stateAt {
	if conclusion == "success" {
		return preSwitchPass
	}
	return preSwitchFail
}

// TestAPreSwitchResultsReadOfAParentsHeadListsTheForksCheckRunsAlone: a results read before the CI
// serving switch, at a parent's pull request whose head is the fork's commit, lists check runs at
// GitHub where main listed them, at the fork alone. The check whose ci_repo names the fork reads the
// fork's runs from one page of the fork's listing. The check whose ci_repo names the parent reads the
// parent's stored evidence, the listener's record of the parent's pull request, as the gate and the
// settler read it. The read looks up no installation of the parent and lists none of its check runs,
// whether the App is installed on the parent or its lookup answers 404: where it is installed the
// parent's record decides the check, and where it is not, the listener holds no record of the parent
// and the check reads unknown for read_failed.
//
// Control: the read lists the fork's check runs in one page, and the fork's check answers the fork's
// failure.
//
// Mutant: the read lists the head of the parent's record at GitHub too, after a lookup of the
// parent's installation (M-ParentListedAtGitHub).
func TestAPreSwitchResultsReadOfAParentsHeadListsTheForksCheckRunsAlone(t *testing.T) {
	t.Parallel()
	for _, shape := range matrixShapes[:2] {
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			r, github := newPreSwitchParentRig(t, preSwitchParentChecks, shape.installed(), map[string][]map[string]any{
				matrixFork:   {completedRun(902, checkStatesJob, "failure")},
				matrixParent: {completedRun(901, checkStatesJob, "success")},
			})
			r.seedParentHead(t, shape, matrixHolders[0])
			r.listener.webhook("acme", "widgets", 70, eachHeadH1, checkStatesJob, 902, "completed", "failure", ciRunCompletedAt)
			parent := stateAt{state: "unknown", reason: "read_failed", ciCase: string(ciCaseReadFailed)}
			if shape.installed() {
				r.listener.webhook("acme-upstream", "widgets", 70, eachHeadH1, checkStatesJob, 901, "completed", "success", ciRunCompletedAt)
				parent = preSwitchPass
			}
			answers, made := preSwitchRouteRead(t, r, github)
			if listings := githubRequestsTo(made, "/repos/"+matrixFork+"/commits/"+eachHeadH1+"/check-runs"); listings != 1 {
				t.Errorf("control: the read listed the fork's check runs in %d requests, want one page", listings)
			}
			if want := "subject " + stateLine(preSwitchFail); answers["fork"] != want {
				t.Errorf("control: the fork's check reads %q, want %q from the fork's listing", answers["fork"], want)
			}
			if lookups := githubRequestsTo(made, "/repos/"+matrixParent+"/installation"); lookups != 0 {
				t.Errorf("the read looked up the parent's installation %d times, want none", lookups)
			}
			if listings := githubRequestsTo(made, "/repos/"+matrixParent+"/commits/"+eachHeadH1+"/check-runs"); listings != 0 {
				t.Errorf("the read listed the parent's check runs in %d requests, want none", listings)
			}
			if want := "subject " + stateLine(parent); answers["parent"] != want {
				t.Errorf("the parent's check reads %q, want %q from the listener's record of the parent", answers["parent"], want)
			}
		})
	}
}

// TestEveryReaderTakesTheParentsListenerRecordForAParentScopedCheckBeforeTheSwitch: before the CI
// serving switch, a check whose ci_repo names the parent reads, at a parent's pull request whose head
// is the fork's commit, the listener's record of the parent's pull request at the results route, the
// settler and the gate alike: each takes the record ciRecordHead names, and of the parent's record,
// the keys of the parent's pull requests at the head. So the three answer the parent's verdict where
// the parent's record and the fork's disagree, either way round.
//
// Control: the check whose ci_repo names the fork answers the fork's verdict at all three readers.
//
// Mutants: the settler reads the fork's record for every check, so it publishes the fork's verdict
// for the parent's check (M-SettlerReadsTheForksRecordAlone); the results route holds no answer of
// the parent's record at its head (M-RouteSkipsTheParentsRecord).
func TestEveryReaderTakesTheParentsListenerRecordForAParentScopedCheckBeforeTheSwitch(t *testing.T) {
	t.Parallel()
	want := func(state stateAt) matrixAnswers {
		gate := "failing"
		if state.state == "yes" {
			gate = "not failing"
		}
		return matrixAnswers{route: "subject " + stateLine(state), settler: "state " + stateLine(state), gate: gate}
	}
	for _, row := range []struct{ fork, parent string }{{"failure", "success"}, {"success", "failure"}} {
		t.Run("the parent's record "+row.parent, func(t *testing.T) {
			t.Parallel()
			r, _ := newPreSwitchParentRig(t, preSwitchParentChecks, true, map[string][]map[string]any{
				matrixFork:   {completedRun(902, checkStatesJob, row.fork)},
				matrixParent: {completedRun(901, checkStatesJob, row.parent)},
			})
			r.seedParentHead(t, matrixShapes[0], matrixHolders[0])
			r.listener.webhook("acme", "widgets", 70, eachHeadH1, checkStatesJob, 902, "completed", row.fork, ciRunCompletedAt)
			r.listener.webhook("acme-upstream", "widgets", 70, eachHeadH1, checkStatesJob, 901, "completed", row.parent, ciRunCompletedAt)
			r.settle(t)
			got := r.readAll(t)
			if w := want(preSwitchStateOf(row.fork)); got["fork"] != w {
				t.Errorf("control: the fork's check reads %+v, want %+v from the fork's record", got["fork"], w)
			}
			if w := want(preSwitchStateOf(row.parent)); got["parent"] != w {
				t.Errorf("the parent's check reads %+v, want %+v from the parent's record at every reader", got["parent"], w)
			}
		})
	}
}

// preSwitchUnscopedChecks holds the two checks of preSwitchParentChecks and un, a check CI proves
// that names no ci_repo.
var preSwitchUnscopedChecks = preSwitchParentChecks + "\n" +
	checkStatesBlock("un", ciCheckOrdinary+` ci_check="`+checkStatesJob+`"`, "The unit job runs where GitHub runs it.")

// TestEveryReaderTakesTheInstalledParentsListenerRecordForAnUnscopedCheckBeforeTheSwitch: before
// the CI serving switch, un, a check with no ci_repo, reads at the head of an installed parent's
// pull request whose head is the fork's commit the listener's record of the parent's pull request,
// as main read it, at the results route, the settler and the gate, whether the issue holds the pull
// request attributed or linked: the three answer the parent's verdict where the parent's record and
// the fork's disagree, either way round. Its read of the parent is the listener's stored record
// alone: the results route and the gate look up no installation of the parent and list none of its
// check runs.
//
// Control: fork, whose ci_repo names the fork, answers the fork's verdict at all three readers, from
// one page of the fork's listing at the results route.
//
// Mutants: the results route asks no parent's listener record for a fact (M-RouteListenerFactUnread),
// which the gate's read takes too; the settler does not (M-SettlerListenerFactUnread).
func TestEveryReaderTakesTheInstalledParentsListenerRecordForAnUnscopedCheckBeforeTheSwitch(t *testing.T) {
	t.Parallel()
	want := func(state stateAt) matrixAnswers {
		gate := "failing"
		if state.state == "yes" {
			gate = "not failing"
		}
		return matrixAnswers{route: "subject " + stateLine(state), settler: "state " + stateLine(state), gate: gate}
	}
	for _, holder := range matrixHolders[:2] {
		for _, row := range []struct{ fork, parent string }{{"failure", "success"}, {"success", "failure"}} {
			t.Run(holder.name+", the parent's record "+row.parent, func(t *testing.T) {
				t.Parallel()
				r, github := newPreSwitchParentRig(t, preSwitchUnscopedChecks, true, map[string][]map[string]any{
					matrixFork:   {completedRun(902, checkStatesJob, row.fork)},
					matrixParent: {completedRun(901, checkStatesJob, row.parent)},
				})
				r.seedParentHead(t, matrixShapes[0], holder)
				r.listener.webhook("acme", "widgets", 70, eachHeadH1, checkStatesJob, 902, "completed", row.fork, ciRunCompletedAt)
				r.listener.webhook("acme-upstream", "widgets", 70, eachHeadH1, checkStatesJob, 901, "completed", row.parent, ciRunCompletedAt)
				r.settle(t)
				before := len(github.Requests())
				got := r.readAll(t)
				made := github.Requests()[before:]
				if w := want(preSwitchStateOf(row.fork)); got["fork"] != w {
					t.Errorf("control: the fork's check reads %+v, want %+v from the fork's record", got["fork"], w)
				}
				if listings := githubRequestsTo(made, "/repos/"+matrixFork+"/commits/"+eachHeadH1+"/check-runs"); listings != 1 {
					t.Errorf("control: the results route and the gate listed the fork's check runs in %d requests, want one page", listings)
				}
				if w := want(preSwitchStateOf(row.parent)); got["un"] != w {
					t.Errorf("un reads %+v, want %+v from the parent's record at every reader", got["un"], w)
				}
				if lookups := githubRequestsTo(made, "/repos/"+matrixParent+"/installation"); lookups != 0 {
					t.Errorf("the results route and the gate looked up the parent's installation %d times, want none", lookups)
				}
				if listings := githubRequestsTo(made, "/repos/"+matrixParent+"/commits/"+eachHeadH1+"/check-runs"); listings != 0 {
					t.Errorf("the results route and the gate listed the parent's check runs in %d requests, want none", listings)
				}
			})
		}
	}
}

// TestAResultsReadsWholeReadAtAnInstalledParentsHeadIsAnsweredFromTheFork: before the CI serving
// switch, a results read at an installed parent's pull request whose head is the fork's commit
// (head_repo the fork, read_via null) asks a whole read of the parent's row when GitHub lists a suite
// of the fork's that the fork's listener record lacks (ciListsUnheldSuite). The CI reconcile answers
// it from the fork, the head's commit repository, as main's worker did when it kept that row under
// the fork: it lists the fork's check runs and check suites at the head and asks the parent's
// repository nothing there, writes the fork's record whole with the run it lacked, marks the issue
// owed and clears the request under the row's key, the parent's. The settle after it answers the
// fork's check from the fork's run, and the parent's check from the parent's record, which
// disagrees.
//
// Controls: the settle before the request does not answer the fork's check yes, the results read
// lists the fork's check runs in one page, and it asks the whole read under the parent's row.
//
// Mutant: the reconcile takes the repository of a whole read from read_via alone, so it lists the
// parent at the head and the fork's record never holds run 902 (M-WholeReadViaReadViaAlone).
func TestAResultsReadsWholeReadAtAnInstalledParentsHeadIsAnsweredFromTheFork(t *testing.T) {
	t.Parallel()
	atHead := func(run map[string]any) map[string]any {
		run["head_sha"], run["started_at"] = eachHeadH1, ciRunStartedAt
		return run
	}
	r, github := newPreSwitchParentRig(t, preSwitchParentChecks, true, map[string][]map[string]any{
		matrixFork:   {atHead(completedRun(902, checkStatesJob, "success")), atHead(completedRun(903, "acme-lint", "success"))},
		matrixParent: {atHead(completedRun(901, checkStatesJob, "failure"))},
	})
	r.seedParentHead(t, matrixShapes[0], matrixHolders[0])
	r.exec(t, `update pull_request_heads set event_at = now() - interval '1 hour' where repo = $1 and number = 70`, matrixParent)
	r.listener.webhook("acme", "widgets", 70, eachHeadH1, "acme-lint", 903, "completed", "success", ciRunCompletedAt)
	r.listener.webhook("acme-upstream", "widgets", 70, eachHeadH1, checkStatesJob, 901, "completed", "failure", ciRunCompletedAt)
	r.settle(t)
	if row, held := publishedRow(t, r.database, r.issue, matrixFork, eachHeadH1, "fork"); held && row.state == "yes" {
		t.Fatalf("control: before the whole read the fork's check is published %+v, want it not yes: the fork's record holds no run of %s", row, checkStatesJob)
	}
	_, routed := preSwitchRouteRead(t, r, github)
	if listings := githubRequestsTo(routed, "/repos/"+matrixFork+"/commits/"+eachHeadH1+"/check-runs"); listings != 1 {
		t.Fatalf("control: the results read listed the fork's check runs in %d requests, want one page", listings)
	}
	if asked := ciReadWholeSHA(t, r.database, matrixParent, 70); asked != eachHeadH1 {
		t.Fatalf("control: after the results read %s#70 asks a whole read at %q, want %s: GitHub lists the fork's suite 902, which the fork's record lacks",
			matrixParent, asked, eachHeadH1)
	}
	r.exec(t, `delete from check_states_owed where issue_key = $1`, r.issue)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.cireconcile", PEM: fixtureAppPEM(t)}, github.URL())
	if err != nil {
		t.Fatalf("the reconcile's GitHub client: %v", err)
	}
	before := len(github.Requests())

	r.reconciler(t, client, nil).Pass(t.Context())

	made := github.Requests()[before:]
	for _, listing := range []struct {
		repo, what string
		want       int
	}{
		{matrixFork, "check-runs", 1}, {matrixFork, "check-suites", 1},
		{matrixParent, "check-runs", 0}, {matrixParent, "check-suites", 0},
	} {
		if got := githubRequestsTo(made, "/repos/"+listing.repo+"/commits/"+eachHeadH1+"/"+listing.what); got != listing.want {
			t.Errorf("the reconcile's whole read of %s#70 listed %s's %s at the head in %d requests, want %d", matrixParent, listing.repo, listing.what, got, listing.want)
		}
	}
	record := r.listener.state("acme", "widgets", 70, eachHeadH1)
	holds902 := false
	for _, check := range record.Checks {
		holds902 = holds902 || check.CheckRunID == 902
	}
	for _, runs := range record.Runs {
		for _, check := range runs {
			holds902 = holds902 || check.CheckRunID == 902
		}
	}
	if !record.RunsWhole || !record.HoldsEverySuite() || !holds902 {
		t.Errorf("the fork's record of #70 at H1 is whole %t, holds every suite %t, holds run 902 %t; want all three after the fork's whole read",
			record.RunsWhole, record.HoldsEverySuite(), holds902)
	}
	if marks := dueMarksHeld(t, r.database, r.issue); marks < 1 {
		t.Errorf("after the whole read %s holds %d due marks, want the reconcile's wake", r.issue, marks)
	}
	if asked := ciReadWholeSHA(t, r.database, matrixParent, 70); asked != "" {
		t.Errorf("after the reconcile %s#70 still asks a whole read at %q, want it cleared under the row's key", matrixParent, asked)
	}
	r.settle(t)
	for check, want := range map[string]stateAt{"fork": preSwitchPass, "parent": preSwitchFail} {
		got := "none"
		if row, held := publishedRow(t, r.database, r.issue, matrixFork, eachHeadH1, check); held {
			got = stateLine(stateAt{row.state, row.reason, row.ciCase, row.roles})
		}
		if got != stateLine(want) {
			t.Errorf("after the whole read the settler publishes %s's check %s, want %s", check, got, stateLine(want))
		}
	}
}
