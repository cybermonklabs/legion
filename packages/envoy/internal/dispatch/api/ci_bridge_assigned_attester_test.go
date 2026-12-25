package api

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTheReviewerFallbackRequiresATaskWithoutATester(t *testing.T) {
	for _, row := range []struct{ name, steps, want string }{
		{"reviewer-only", "implementer reviewer acceptance:owner", model.PassStandsYes},
		{"tester-assigned", "implementer tester reviewer acceptance:owner", model.PassStandsNo},
	} {
		t.Run(row.name, func(t *testing.T) {
			const repo = "acme/widgets"
			const session = "ses-bridge-reviewer"
			f := &listenerBridgeFixture{}
			f.set(settledBridgeFixture(""), true, nil)
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{ciRecords: f, stagedCI: true})
			issue := issueInRepository(t, handler, "CIATTEST", repo, "An absent job is the assigned tester's check")
			writeHeadOf(t, database, repo, 70, issue.Key, prEventOf("opened", headCommit, 0))
			createIssueDocument(t, handler, issue.Key, "plan.md",
				":::plan_task{#default steps=\""+row.steps+"\"}\nVerify the implemented check.\n:::\n")
			uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				ciCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`))
			holdRole(t, handler, issue.Key, "reviewer", session)
			if row.name == "tester-assigned" {
				holdRole(t, handler, issue.Key, "tester", "ses-bridge-tester")
			}
			body := resultBody("fixture", "pass", headCommit, map[string]any{
				"actor": map[string]string{"kind": "session", "id": session},
			})
			delete(body, "role")
			response := bearerRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/results", body)
			if response.Code != http.StatusCreated {
				t.Fatalf("writing the reviewer's result: %d %s", response.Code, response.Body.String())
			}
			result := checkOf(t, readResults(t, handler, issue.Key), "fixture")
			if len(result.Results) != 1 || result.Results[0].Role != "reviewer" || result.Results[0].CommitSHA != headCommit {
				t.Fatalf("wrong result at the fixture head %s: %+v", headCommit, result.Results)
			}
			gate, err := readBridgeGateChecks(t, served, repo, gatePullRequest(issue.Key, headCommit, 70))
			if err != nil || len(gate.Checks) != 1 {
				t.Fatalf("read legacy gate: %+v, %v", gate, err)
			}
			t.Logf("steps=%q, only the reviewer recorded pass at %s: results=%s gate=%s", row.steps, headCommit, result.PassStands.Answer, gate.Checks[0].PassStands.Answer)
			if result.PassStands.Answer != row.want || gate.Checks[0].PassStands.Answer != row.want {
				t.Errorf("reviewer fallback for %s: results=%s gate=%s; want %s", row.name, result.PassStands.Answer, gate.Checks[0].PassStands.Answer, row.want)
			}
		})
	}
}

func TestTheReviewersAbsentJobPassDoesNotTakeTheUnstartedTestersPlace(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	const project = "CIPLAN"
	f := &listenerBridgeFixture{}
	f.set(settledBridgeFixture(""), true, nil)
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{ciRecords: f, stagedCI: true})
	issue := issueInRepository(t, handler, project, repo, "The selected plan assigns the absent-job check to its tester")
	writeHeadOf(t, database, repo, 70, issue.Key, prEventOf("opened", headCommit, 0))
	putPlanRecordOK(t, handler, issue.Key, uuid.NewString(), defaultPlanBody(daemonSessionOf(project), 1))
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		ciCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`))
	response := recordResult(t, handler, issue.Key, resultBody("fixture", "pass", headCommit, map[string]any{"role": "reviewer"}))
	if response.Code != http.StatusCreated {
		t.Fatalf("write the reviewer's result: %d %s", response.Code, response.Body.String())
	}
	result := checkOf(t, readResults(t, handler, issue.Key), "fixture")
	if result.PassStands.Answer != model.PassStandsNo || len(result.Results) != 1 || result.Results[0].Role != "reviewer" ||
		result.Results[0].NotCounted == "" {
		t.Fatalf("reviewer's pass before the tester starts: standing=%+v results=%+v, want recorded but not counted",
			result.PassStands, result.Results)
	}
}
