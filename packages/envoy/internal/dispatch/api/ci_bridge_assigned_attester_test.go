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

func TestAnAbsentJobUsesTheRecordedStepTypeForACustomRole(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, stepType, standing string }{
		{"testing", "testing", model.PassStandsYes},
		{"active testing", "testing", model.PassStandsYes},
		{"implementation", "implementation", model.PassStandsNo},
		{"review", "review", model.PassStandsYes},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const project = "ACME"
			const repo = "acme/widgets"
			const role = "checker"
			const session = "ses-ci-checker"
			f := &listenerBridgeFixture{}
			f.set(settledBridgeFixture(""), true, nil)
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{ciRecords: f, stagedCI: true})
			issue := issueInRepository(t, handler, project, repo, "An absent job uses the role type of the recorded step")
			writeHeadOf(t, database, repo, 70, issue.Key, prEventOf("opened", headCommit, 0))
			daemon := daemonSessionOf(project)
			putPlanRecordOK(t, handler, issue.Key, uuid.NewString(), map[string]any{
				"actor": daemon, "generation": 1, "source": "default",
				"tasks": []map[string]any{{"id": "default", "steps": []string{"implementer", role, "reviewer"}}},
			})
			agent := claimTokenOf(issue.Key, role)
			id := uuid.NewString()
			step := map[string]any{
				"actor": daemon, "generation": 1, "task": "default", "step": 2, "kind": "step",
				"role": role, "type": row.stepType, "agent": agent, "started_at": stepStart,
			}
			active := row.name == "active testing"
			if !active {
				step["session"] = session
			}
			run := putStepOK(t, handler, issue.Key, id, step)
			if run.Type != row.stepType || active && run.Session != "" || !active && run.Session != session {
				t.Fatalf("wrong identity for %s step to test: %+v", row.name, run)
			}
			publishRoleHolderSessionSet(t, handler, issue.Key, []issueRoleHolderSetEntry{
				{Role: role, Session: session, Claim: agent, WorksStep: true},
			})
			uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				ciCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`))
			body := resultBody("fixture", "pass", headCommit, map[string]any{
				"actor": map[string]string{"kind": "session", "id": session},
			})
			delete(body, "role")
			response := bearerRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/results", body)
			if response.Code != http.StatusCreated {
				t.Fatalf("write the %s step's result: %d %s", row.stepType, response.Code, response.Body.String())
			}
			result := checkOf(t, readResults(t, handler, issue.Key), "fixture")
			if len(result.Results) != 1 || result.Results[0].Role != role {
				t.Fatalf("results = %+v, want one result stored under %s", result.Results, role)
			}
			gate, err := readBridgeGateChecks(t, served, repo, gatePullRequest(issue.Key, headCommit, 70))
			if err != nil || len(gate.Checks) != 1 {
				t.Fatalf("read the legacy gate: %+v, %v", gate, err)
			}
			if read, gate := result.PassStands.Answer, gate.Checks[0].PassStands.Answer; read != row.standing || gate != row.standing {
				t.Errorf("%s held by the %s step: results=%s gate=%s; want %s", role, row.stepType, read, gate, row.standing)
			}
			if active {
				putStepOK(t, handler, issue.Key, id, withFields(step, map[string]any{
					"session": session, "result": "passed", "ended_at": stepEnd,
				}))
				publishRoleHolderSessionSet(t, handler, issue.Key, []issueRoleHolderSetEntry{})
				if after := checkOf(t, readResults(t, handler, issue.Key), "fixture"); after.PassStands.Answer != model.PassStandsYes {
					t.Errorf("the testing step's pass was lost after its live role assignment ended: %+v", after.PassStands)
				}
			}
		})
	}
}
