package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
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
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
			rig := newCIRecordRig(t)
			rig.attach(database.Pool)
			issue := issueInRepository(t, handler, "CIATTEST", repo, "An absent job is the assigned tester's check")
			writeHeadOf(t, database, repo, 70, issue.Key, prEventOf("opened", headCommit, 0))
			rig.webhook(repo, headCommit, "lint", 21, "completed", "success", ciRunCompletedAt)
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
				t.Fatalf("read the gate: %+v, %v", gate, err)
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
	for _, row := range []struct{ name, roleType, startedType, want, afterStart string }{
		{"default tester", "", "", model.PassStandsNo, ""},
		{"custom tester", "testing", "", model.PassStandsNo, ""},
		{"custom non-tester", "implementation", "", model.PassStandsYes, ""},
		{"reviewer with owner acceptance", "", "", model.PassStandsYes, ""},
		{"untyped checker starts as testing", "", "testing", model.PassStandsNo, model.PassStandsNo},
		{"untyped checker starts as review", "", "review", model.PassStandsNo, model.PassStandsYes},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const repo = "acme/widgets"
			const project = "CIPLAN"
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
			rig := newCIRecordRig(t)
			rig.attach(database.Pool)
			issue := issueInRepository(t, handler, project, repo, "The selected plan assigns the absent-job check")
			writeHeadOf(t, database, repo, 70, issue.Key, prEventOf("opened", headCommit, 0))
			rig.webhook(repo, headCommit, "lint", 21, "completed", "success", ciRunCompletedAt)
			body := defaultPlanBody(daemonSessionOf(project), 1)
			if row.roleType != "" {
				plan := createIssueDocument(t, handler, issue.Key, "plan.md",
					":::plan_role{#checker type=\""+row.roleType+"\"}\nCheck this change.\n:::\n\n"+
						":::plan_task{#default steps=\"implementer checker reviewer\"}\nVerify the change.\n:::\n")
				body["source"], body["artifact_id"], body["version"] = "owner", plan.ID, 1
				body["tasks"] = []map[string]any{{"id": "default", "block_id": "default", "steps": []string{"implementer", "checker", "reviewer"}}}
			} else if row.startedType != "" {
				body["tasks"] = []map[string]any{{"id": "default", "steps": []string{"implementer", "checker+reviewer"}}}
			} else if row.name == "reviewer with owner acceptance" {
				body["tasks"] = []map[string]any{{"id": "default", "steps": []string{"implementer", "reviewer", "acceptance:owner"}}}
			}
			putPlanRecordOK(t, handler, issue.Key, uuid.NewString(), body)
			uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				ciCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`))
			response := recordResult(t, handler, issue.Key, resultBody("fixture", "pass", headCommit, map[string]any{"role": "reviewer"}))
			if response.Code != http.StatusCreated {
				t.Fatalf("write the reviewer's result: %d %s", response.Code, response.Body.String())
			}
			result := checkOf(t, readResults(t, handler, issue.Key), "fixture")
			if len(result.Results) != 1 || result.Results[0].Role != "reviewer" {
				t.Fatalf("the reviewer's result was not recorded: %+v", result.Results)
			}
			if got := result.PassStands.Answer; got != row.want || (result.Results[0].NotCounted != "") != (row.want == model.PassStandsNo) {
				t.Errorf("reviewer's pass before the custom step starts: standing=%s not_counted=%q, want standing=%s", got, result.Results[0].NotCounted, row.want)
			}
			gate, err := readBridgeGateChecks(t, served, repo, gatePullRequest(issue.Key, headCommit, 70))
			if err != nil || len(gate.Checks) != 1 || gate.Checks[0].PassStands.Answer != row.want {
				t.Errorf("gate before the custom step starts: %+v (%v), want standing=%s", gate.Checks, err, row.want)
			}
			if row.startedType != "" {
				seedExec(t, database, "the merge window's read of the check's repository", `
					insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
					values ($1, 'main', $2, '{}', now())`, repo, headCommit)
				callers, err := database.Pool.Leases()
				if err != nil {
					t.Fatal(err)
				}
				leases, err := callers.For("attester check publication")
				if err != nil {
					t.Fatal(err)
				}
				settler := newCheckStatesSettler(served.deps, leases, checkStatesTestSchedule, checkStatesHooks{})
				settleOwedBy(t, database, settler)
				if held, ok := publishedRow(t, database, issue.Key, repo, headCommit, "fixture"); !ok || held.state != row.want {
					t.Fatalf("published before the checker starts: %+v (held=%t), want %s", held, ok, row.want)
				}
				if marks := dueCheckStateMarks(t, database); marks != 0 {
					t.Fatalf("the first publication left %d due marks", marks)
				}
				var journalFloor int64
				if err := database.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from merge_window_dispatch_changes`).Scan(&journalFloor); err != nil {
					t.Fatal(err)
				}
				step := putStepOK(t, handler, issue.Key, uuid.NewString(), map[string]any{
					"actor": daemonSessionOf(project), "generation": 1, "task": "default", "step": 2, "kind": "step",
					"role": "checker", "type": row.startedType, "started_at": databaseClock(t, database),
				})
				if step.Type != row.startedType || step.StartedAt == nil {
					t.Fatalf("the checker did not start as %s: %+v", row.startedType, step)
				}
				if marks := dueCheckStateMarks(t, database); marks == 0 {
					t.Errorf("the checker starting as %s did not mark the check owed", row.startedType)
				}
				var journalOwed bool
				if err := database.Pool.QueryRow(t.Context(), `select exists (
					select from merge_window_dispatch_changes where id > $1 and issue = $2 and kind = 'result'
				)`, journalFloor, issue.Key).Scan(&journalOwed); err != nil || !journalOwed {
					t.Errorf("the checker starting as %s did not schedule a results refresh for the merge window: %v", row.startedType, err)
				}
				events := eventsOfCheck(settleOwedBy(t, database, settler), "fixture", headCommit)
				if held, ok := publishedRow(t, database, issue.Key, repo, headCommit, "fixture"); !ok || held.state != row.afterStart {
					t.Errorf("published after the checker starts as %s: %+v (held=%t), want %s; events=%v",
						row.startedType, held, ok, row.afterStart, eventLines(events))
				}
				if (row.afterStart == model.PassStandsYes && (len(events) != 1 || events[0].state() != row.afterStart)) ||
					(row.afterStart == model.PassStandsNo && len(events) != 0) {
					t.Errorf("published events after step start as %s: %v", row.startedType, eventLines(events))
				}
				got := checkOf(t, readResults(t, handler, issue.Key), "fixture").PassStands.Answer
				if got != row.afterStart {
					t.Errorf("reviewer's result after the checker starts as %s: standing=%s, want %s", row.startedType, got, row.afterStart)
				}
			}
		})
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
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
			rig := newCIRecordRig(t)
			rig.attach(database.Pool)
			issue := issueInRepository(t, handler, project, repo, "An absent job uses the role type of the recorded step")
			writeHeadOf(t, database, repo, 70, issue.Key, prEventOf("opened", headCommit, 0))
			rig.webhook(repo, headCommit, "lint", 21, "completed", "success", ciRunCompletedAt)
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
				t.Fatalf("read the gate: %+v, %v", gate, err)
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

func readBridgeGateChecks(t *testing.T, served *server, repo string, pr mergewindow.PullRequest) (issueCheckResults, error) {
	t.Helper()
	var body issueCheckResults
	var readErr error
	called := false
	view := mergebot.View{Bot: &mergebot.Bot{
		Modes: mergebot.Modes{repo: mergebot.ModePrint},
		Results: func(ctx context.Context, issue, head, _, _ string, _ int) (mergebot.IssueResults, error) {
			called = true
			body, _, readErr = served.readIssueChecks(ctx, issue, head, false, newCIGate(repo, pr.Number), nil)
			return mergebot.IssueResults{Read: true}, readErr
		},
	}}
	snapshot := mergewindow.Snapshot{Repo: repo, DefaultBranch: "main", RequiredChecks: []string{mergebot.CIOKCheck}}
	if got := view.WouldTake(t.Context(), snapshot, pr); !called {
		t.Fatalf("merge window did not read the issue checks: would take=%+v", got)
	}
	return body, readErr
}
