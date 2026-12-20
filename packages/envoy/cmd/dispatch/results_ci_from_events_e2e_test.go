//go:build e2e

package main

// The real surfaces of INFRA-3663's W2-R2 (plan-ci-from-events §7, Task R4) for the dispatch
// command: this checkout's dispatch command (packages/envoy-client/bin/dispatch.ts, which bun runs
// as an agent session) reads a check CI proves from Dispatch's CI record, which this checkout's
// envoy-dispatch writes only from the CI lane, and never from GitHub. It runs on the harness of the
// result-rule tests (results_rules_e2e_test.go, startRulesServer): envoy-dispatch on a Postgres
// database of its own and this checkout's listener beside it, on a NATS server of their own, with a
// GitHub App whose every call goes to a loopback GitHub that counts each CI read by kind. Every CI
// delivery is posted, signed, to the listener's /webhook/github, as GitHub posts it; the listener
// publishes its copy on GitHub's lane, and the server's CI intake applies the copy to the record.
// The loops that read GitHub in the background are held off (holdBackgroundLeases), so a CI read the
// loopback GitHub counts can come only from a results read or a settle.
//
// From packages/envoy, with DISPATCH_TEST_DATABASE_URL naming a Postgres server and this checkout's
// packages/envoy-client holding its Bun dependencies (or SERVED_ADDRESSES_E2E_DISPATCH_CLI naming
// the dispatch.ts of a copy that holds them):
//
//	go test -tags e2e -count=1 -run '^TestTheResultsCommandReadsCIFromTheEventFedRecord$' ./cmd/dispatch/

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The job and the head of the failed run, as Task R2 of the plan names them: pull request #7 of
// acme/widgets at its head, whose check c1 names unit-tests, and GitHub Actions' failed run of
// unit-tests there, check run eventFedFailedRunID in check suite eventFedSuiteID, whose workflow
// run is eventFedWorkflowRunID. The output's title and the completion are the run's own.
const (
	eventFedJob           = "unit-tests"
	eventFedFailedRunID   = 7001
	eventFedSuiteID       = 9001
	eventFedWorkflowRunID = 8001
	eventFedFailedTitle   = "2 tests failed"
	eventFedCompletedAt   = "2026-12-18T10:00:00Z"
	eventFedStartedAt     = "2026-12-18T09:55:00Z"
	// eventFedPassRunID is GitHub Actions' passing run of unit-tests at the head of pull request
	// #8, which GitHub holds from the start and which reaches the record only in the last step.
	eventFedPassRunID = 7002
)

// eventFedFailedURL is the job page of the failed run, under its workflow run, as GitHub Actions
// gives a run's html_url.
var eventFedFailedURL = fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", rulesRepo, eventFedWorkflowRunID, eventFedFailedRunID)

// eventFedFailedRun is the failed run as GitHub's check_run delivery carries it.
func eventFedFailedRun() map[string]any {
	return map[string]any{
		"id": int64(eventFedFailedRunID), "name": eventFedJob, "status": "completed", "conclusion": "failure",
		"started_at": eventFedStartedAt, "completed_at": eventFedCompletedAt,
		"html_url": eventFedFailedURL, "details_url": eventFedFailedURL,
		"output":      map[string]any{"title": eventFedFailedTitle, "summary": nil},
		"app":         map[string]any{"id": rulesActionsApp, "slug": rulesActionsAppSlug},
		"check_suite": map[string]any{"id": int64(eventFedSuiteID)},
	}
}

// eventFedAttempt is the one attempt of the failed run's workflow run: a pull_request run of
// ci.yaml whose check suite is eventFedSuiteID, which GitHub counts for the pull request.
var eventFedAttempt = rulesWorkflowRun{
	ID: eventFedWorkflowRunID, CheckSuiteID: eventFedSuiteID, Path: ".github/workflows/ci.yaml", Event: "pull_request",
	RunAttempt: 1, RunStartedAt: "2026-12-18T09:54:00Z", Conclusion: "failure",
}

// eventFedResult is one result of a check as these reads decode it, with the parts of a derived
// result that rulesResult leaves out: its role, what it observed, its commit and when it was made.
type eventFedResult struct {
	ID        string      `json:"id"`
	Verdict   string      `json:"verdict"`
	Role      string      `json:"role"`
	Observed  string      `json:"observed"`
	CommitSHA string      `json:"commit_sha"`
	CreatedAt time.Time   `json:"created_at"`
	Actor     model.Actor `json:"actor"`
}

// eventFedCheck is one check of a results answer as these reads decode it: its block id, its ci
// member, its results and the subjects of its pass_stands.
type eventFedCheck struct {
	BlockID    string           `json:"block_id"`
	CI         *model.CheckCI   `json:"ci"`
	Results    []eventFedResult `json:"results"`
	PassStands struct {
		Subjects []model.PassStandsSubject `json:"subjects"`
	} `json:"pass_stands"`
}

// subject is c's pass_stands subject whose basis names head, and false where none does.
func (c eventFedCheck) subject(head string) (model.PassStandsSubject, bool) {
	for _, subject := range c.PassStands.Subjects {
		if subject.Basis.Commit == head {
			return subject, true
		}
	}
	return model.PassStandsSubject{}, false
}

// eventFedSurface is one reader's answer of a check: what reader names it, and the check.
type eventFedSurface struct {
	reader string
	check  eventFedCheck
}

// eventFedReads is check id of issue as each surface of Dispatch's results answer gives it: `dispatch
// results --issue <issue> --json`, GET /api/v1/issues/{key}/results and GET
// /api/v2/issues/{key}/checks with the shared agent token, and `dispatch results --issue <issue>`'s
// text (text).
type eventFedReads struct {
	surfaces []eventFedSurface
	text     string
}

// readEventFed reads check id of issue on every surface (eventFedReads), each as an agent on the
// shared agent token. A command that does not exit 0 or a route that does not answer 200 fails the
// test.
func (s *rulesServer) readEventFed(t *testing.T, issue, id string) eventFedReads {
	t.Helper()
	asJSON := s.dispatch(t, "results", "--issue", issue, "--json")
	if asJSON.code != 0 {
		t.Fatalf("dispatch results --issue %s --json exited %d:\n%s", issue, asJSON.code, asJSON.said())
	}
	text := s.dispatch(t, "results", "--issue", issue)
	if text.code != 0 {
		t.Fatalf("dispatch results --issue %s exited %d:\n%s", issue, text.code, text.said())
	}
	return eventFedReads{
		surfaces: []eventFedSurface{
			{reader: "dispatch results --json", check: eventFedCheckIn(t, asJSON.stdout, "checks", id)},
			{reader: "GET /api/v1/issues/{key}/results", check: eventFedCheckIn(t, s.agentRead(t, "/api/v1/issues/"+issue+"/results"), "checks", id)},
			{reader: "GET /api/v2/issues/{key}/checks", check: eventFedCheckIn(t, s.agentRead(t, "/api/v2/issues/"+issue+"/checks"), "items", id)},
		},
		text: text.stdout,
	}
}

// agentRead is the body of GET path as the server answers a caller presenting the shared agent
// token, the bearer every agent session sends; an answer other than 200 fails the test.
func (s *rulesServer) agentRead(t *testing.T, path string) string {
	t.Helper()
	answer := s.process.send(t, http.MethodGet, path, "", http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}})
	if answer.status != http.StatusOK {
		t.Fatalf("GET %s with the agent token answered %s, want 200", path, answer)
	}
	return string(answer.body)
}

// eventFedCheckIn decodes the checks of a results answer, body, which holds them under list, and
// answers the one whose block id is id, failing the test where it holds none.
func eventFedCheckIn(t *testing.T, body, list, id string) eventFedCheck {
	t.Helper()
	var answer map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		t.Fatalf("decode the results answer: %v:\n%s", err, body)
	}
	var checks []eventFedCheck
	if err := json.Unmarshal(answer[list], &checks); err != nil {
		t.Fatalf("decode the %s of the results answer: %v:\n%s", list, err, body)
	}
	for _, check := range checks {
		if check.BlockID == id {
			return check
		}
	}
	t.Fatalf("the results answer holds no check %s under %s:\n%s", id, list, body)
	return eventFedCheck{}
}

// eventFedWant is a check's read at one head that every surface must give: its ci member's state,
// case and derived result ("" for none), words its detail must hold, and the answer and reason of
// its pass_stands subject there, with that subject's ci case.
type eventFedWant struct {
	state, ciCase, result string
	detail                []string
	answer, reason        string
}

// requireEventFed fails the test unless every surface of reads gives the check at head want's ci
// member, one and the same member on each, and a pass_stands subject at head with want's answer,
// reason and ci case; and the text names the member's line. It answers the subject the first
// surface gives, which the stored state is compared with.
func requireEventFed(t *testing.T, reads eventFedReads, head string, want eventFedWant) model.PassStandsSubject {
	t.Helper()
	var first model.PassStandsSubject
	var firstCI *model.CheckCI
	for index, surface := range reads.surfaces {
		ci := surface.check.CI
		if ci == nil {
			t.Fatalf("%s gives check %s no ci member, want %s (%s) at %s", surface.reader, surface.check.BlockID, want.state, want.ciCase, head)
		}
		t.Logf("%s: check %s reads ci %s (%s) at %s, result %q: %s", surface.reader, surface.check.BlockID, ci.State, ci.Case, ci.Commit, ci.Result, ci.Detail)
		if ci.Run != eventFedJob || ci.State != want.state || ci.Case != want.ciCase || ci.Commit != head || ci.Repo != rulesRepo || ci.Result != want.result {
			t.Errorf("%s gives check %s ci %+v, want run %s, %s (%s) at %s of %s with result %q",
				surface.reader, surface.check.BlockID, *ci, eventFedJob, want.state, want.ciCase, head, rulesRepo, want.result)
		}
		for _, words := range want.detail {
			if !strings.Contains(ci.Detail, words) {
				t.Errorf("%s gives check %s the detail %q, which does not hold %q", surface.reader, surface.check.BlockID, ci.Detail, words)
			}
		}
		subject, found := surface.check.subject(head)
		switch {
		case !found:
			t.Errorf("%s gives check %s no pass_stands subject at %s: %+v", surface.reader, surface.check.BlockID, head, surface.check.PassStands.Subjects)
		case subject.Answer != want.answer || subject.Reason != want.reason || subject.CI == nil || subject.CI.Case != want.ciCase:
			t.Errorf("%s gives check %s the subject %+v at %s, want %s (%q) with ci case %s", surface.reader, surface.check.BlockID, subject, head, want.answer, want.reason, want.ciCase)
		}
		if index == 0 {
			first, firstCI = subject, ci
			continue
		}
		if *ci != *firstCI {
			t.Errorf("%s gives check %s the ci member %+v, and %s gives %+v: the surfaces read one answer", surface.reader, surface.check.BlockID, *ci, reads.surfaces[0].reader, *firstCI)
		}
	}
	if firstCI != nil && !strings.Contains(reads.text, firstCI.Line) {
		t.Errorf("dispatch results' text does not hold the pull-request line %q:\n%s", firstCI.Line, reads.text)
	}
	return first
}

// requireStoredEventFed fails the test unless the check states settler stores check c1 of issue at
// head as subject, a pass_stands subject every surface gave there (requireEventFed): its answer,
// its reason, its roles and its ci case.
func (s *rulesServer) requireStoredEventFed(t *testing.T, issue, head string, subject model.PassStandsSubject) {
	t.Helper()
	want := rulesCheckState{Answer: subject.Answer, Reason: subject.Reason, Roles: subject.Roles}
	if subject.CI != nil {
		want.CICase = subject.CI.Case
	}
	s.requireStoredStates(t, rulesStateWant{Issue: issue, Repo: rulesRepo, Head: head, Check: "c1", Want: want})
}

// TestTheResultsCommandReadsCIFromTheEventFedRecord: the result of check c1 (ci_check unit-tests) at
// the head of pull request #7 is GitHub Actions' failed run of unit-tests, fed whole through the CI
// lane as Task R2 of the plan names it: its check_run delivery (output title "2 tests failed",
// completed at 2026-12-18T10:00:00Z, suite 9001), the completed workflow_run of suite 9001 (event
// pull_request, attempt 1), then suite 9001's completed check_suite counting one run. dispatch
// results --json, GET /api/v1/issues/{key}/results and GET /api/v2/issues/{key}/checks, each with
// the agent token, all read c1 failed at that head, the result derived from run 7001 with the
// observed text "conclusion: failure", the output's title and the run's URL, one line each, by the
// actor github_app github-actions, made when the run completed; dispatch results' text holds the
// line and the reading; and the settler stores the same state. At the head of pull request #8,
// where GitHub holds a pass of unit-tests and no CI-lane message has come, every surface reads c1
// unread for read_failed, saying the record holds no row of the head, and the settler stores
// unknown: no reader takes GitHub's pass. Once the pass's deliveries reach the record through the
// lane, every surface reads the pass, which shows the reads of #8's head can see a pass. Last, the
// loopback GitHub took requests, the architecture import's among them, and none of them read CI.
//
// Negative controls, each a planted fault in the server, the test unchanged: a GitHub fallback
// where the record holds no row (the unread step fails, and the last); the run's output left out of
// the record (the observed text fails); actor.id written as the App's number (the actor fails).
func TestTheResultsCommandReadsCIFromTheEventFedRecord(t *testing.T) {
	t.Parallel()
	server := startRulesServer(t)
	const (
		project    = "RCE"
		mainCommit = "3663000000000000000000000000000000000c00"
		failedHead = "3663000000000000000000000000000000000c07"
		quietHead  = "3663000000000000000000000000000000000c08"
	)
	server.github.setMain(mainCommit, "app_id: 15368\n")
	server.project(t, project, rulesRepo)
	server.importFrom(t, project)
	checks := rulesCheckBlock("c1", fmt.Sprintf("ci_check=%q ", eventFedJob), "The unit tests pass at the head.")
	var quiet string

	t.Run("a failed run fed whole through the CI lane reads failed on every surface and in the stored state", func(t *testing.T) {
		issue := server.issue(t, project, "A failed run from the CI lane reads failed", "", checks)
		server.openPullRequest(t, issue, rulesRepo, 7, failedHead)
		server.listener.postWholeHead(t, rulesRepo, failedHead, 7, []map[string]any{eventFedFailedRun()}, eventFedAttempt)
		reads := server.readEventFed(t, issue, "c1")
		result := fmt.Sprintf("ci-run:%d", eventFedFailedRunID)
		subject := requireEventFed(t, reads, failedHead, eventFedWant{
			state: "fail", ciCase: "failure", result: result,
			detail: []string{fmt.Sprintf("CI run %s concluded failure at %s", eventFedJob, failedHead)},
			answer: "no", reason: "fail",
		})
		completed, err := time.Parse(time.RFC3339, eventFedCompletedAt)
		if err != nil {
			t.Fatal(err)
		}
		observed := "conclusion: failure\n" + eventFedFailedTitle + "\n" + eventFedFailedURL
		for _, surface := range reads.surfaces {
			var derived *eventFedResult
			for index := range surface.check.Results {
				if surface.check.Results[index].ID == result {
					derived = &surface.check.Results[index]
				}
			}
			switch {
			case derived == nil:
				t.Errorf("%s gives c1 the results %+v, want among them %s", surface.reader, surface.check.Results, result)
			case derived.Verdict != "fail" || derived.Role != "ci" || derived.CommitSHA != failedHead:
				t.Errorf("%s gives %s as a %s of role %q at %s, want a fail of role ci at %s", surface.reader, result, derived.Verdict, derived.Role, derived.CommitSHA, failedHead)
			case derived.Actor.Kind != "github_app" || derived.Actor.ID != rulesActionsAppSlug:
				t.Errorf("%s gives %s the actor %s %s, want github_app %s", surface.reader, result, derived.Actor.Kind, derived.Actor.ID, rulesActionsAppSlug)
			case !derived.CreatedAt.Equal(completed):
				t.Errorf("%s gives %s the time %s, want the run's completion %s", surface.reader, result, derived.CreatedAt.Format(time.RFC3339), eventFedCompletedAt)
			case derived.Observed != observed:
				t.Errorf("%s gives %s the observed text %q, want %q", surface.reader, result, derived.Observed, observed)
			}
		}
		for _, words := range []string{fmt.Sprintf("fail at %s by ci (CI run %s, failure)", failedHead, eventFedJob), eventFedFailedTitle, eventFedFailedURL} {
			if !strings.Contains(reads.text, words) {
				t.Errorf("dispatch results' text does not hold %q:\n%s", words, reads.text)
			}
		}
		server.requireStoredEventFed(t, issue, failedHead, subject)
	})

	t.Run("a head no CI-lane message reached reads unread on every surface, never the pass GitHub holds there", func(t *testing.T) {
		quiet = server.issue(t, project, "A head no CI event reached reads unread", "", checks)
		server.github.setRuns(rulesRepo, quietHead, rulesCheckRun(eventFedPassRunID, eventFedJob, "success", rulesActionsApp, rulesActionsAppSlug))
		server.openPullRequest(t, quiet, rulesRepo, 8, quietHead)
		reads := server.readEventFed(t, quiet, "c1")
		subject := requireEventFed(t, reads, quietHead, eventFedWant{
			state: "unread", ciCase: "read_failed", detail: []string{"no row of the head"},
			answer: "unknown", reason: "read_failed",
		})
		if !strings.Contains(reads.text, "no result: ") {
			t.Errorf("dispatch results' text does not say c1 has no result:\n%s", reads.text)
		}
		server.requireStoredEventFed(t, quiet, quietHead, subject)
	})

	t.Run("once the pass reaches the record through the CI lane, every surface reads it at the same head", func(t *testing.T) {
		server.serveHead(t, rulesRepo, quietHead, 8, rulesCheckRun(eventFedPassRunID, eventFedJob, "success", rulesActionsApp, rulesActionsAppSlug))
		reads := server.readEventFed(t, quiet, "c1")
		subject := requireEventFed(t, reads, quietHead, eventFedWant{
			state: "pass", ciCase: "success", result: fmt.Sprintf("ci-run:%d", eventFedPassRunID),
			answer: "yes",
		})
		server.requireStoredEventFed(t, quiet, quietHead, subject)
	})

	t.Run("GitHub was asked nothing for CI: every surface and the settler read Dispatch's record alone", func(t *testing.T) {
		server.github.requireAskedNothingForCI(t)
	})
}
