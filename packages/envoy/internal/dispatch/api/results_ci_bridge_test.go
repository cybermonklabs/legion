package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestLegionCIRunAloneDoesNotPassACheck(t *testing.T) {
	t.Parallel()
	const legion = "cybermonklabs/legion"
	const other = "acme/widgets"
	started := contracts.CIOKEvidenceEnd.Add(time.Hour)
	completed := started.Add(10 * time.Minute)
	handler, database, served := resultsGitHubServed(t, map[string]bool{legion: true, other: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	rig := newCIRecordRig(t)
	rig.attach(database.Pool)
	for index, repo := range []string{legion, other} {
		issue := issueInRepository(t, handler, fmt.Sprintf("CIJOB%d", index), repo, "Read a named CI job")
		writeHead(t, database, repo, 70, headCommit, "open", issue.Key)
		runID := int64(1 + 10*index)
		rig.w().Head(
			cieventstest.Run{Repo: repo, SHA: headCommit, Name: "ci", ID: runID, SuiteID: runID + 100,
				Conclusion: "success", StartedAt: started, CompletedAt: completed},
			cieventstest.Run{Repo: repo, SHA: headCommit, Name: "lint", ID: runID + 1, SuiteID: runID + 100,
				Conclusion: "success", StartedAt: started, CompletedAt: completed},
		)
		const definition = `negative_control="Break the build." ci_check="ci"`
		response := uploadVerification(t, handler, issue.Key,
			ciCheckBlock("rollup", definition)+
				ciCheckBlock("scoped", definition+` ci_repo="`+repo+`"`))
		if response.Code != http.StatusCreated {
			t.Errorf("write checks naming ci in %s: status=%d %s, want 201", repo, response.Code, response.Body.String())
		} else {
			read := readResults(t, handler, issue.Key)
			for _, id := range []string{"rollup", "scoped"} {
				check := checkOf(t, read, id)
				if check.CICheck != "ci" || check.PassStands.Answer != model.PassStandsNo {
					t.Errorf("%s/%s: job=%q standing=%+v, want no standing pass without an agent result", repo, id, check.CICheck, check.PassStands)
				}
			}
		}
		for _, job := range []string{"ci", "lint"} {
			block := ciOKCheckOf(issue.Key, job)
			derived := ciOKDerived(t, served, issue.Key, block)
			states, err := checkStatesCIAt(t.Context(), served.deps.ciEvidence(), served.deps.DispatchChecks, checkStateHead{
				repo: repo, sha: headCommit, checks: []displaymodel.CheckBlock{block}, pullRequests: []checkStatePullRequest{{number: 70}},
			})
			if err != nil {
				t.Fatal(err)
			}
			wantPass := job != "ci"
			if got := derived.Results; (len(got) == 1 && got[0].Verdict == "pass") != wantPass || (!wantPass && len(got) != 0) {
				t.Errorf("results read of %s/%s: %+v, want CI pass=%t", repo, job, got, wantPass)
			}
			if got := states[block.BlockID].result; (got != nil && got.Verdict == "pass") != wantPass || (!wantPass && got != nil) {
				t.Errorf("settler read of %s/%s: %+v, want CI pass=%t", repo, job, got, wantPass)
			}
		}
	}
}

func TestLegionCIRollupStaysWhenBrowserChecksSettle(t *testing.T) {
	t.Parallel()
	for _, owner := range []string{"issue", "project"} {
		t.Run(owner, func(t *testing.T) {
			t.Parallel()
			handler, database, documents, settles := newClosedSettlementHandler(t)
			const project = "ROLLCI"
			issue := issueInRepository(t, handler, project, "cybermonklabs/legion", "Keep the named CI job when a browser edit settles")
			const words = `negative_control="Make the fixture fail."`
			seed := ciCheckBlock("rollup", words) + ciCheckBlock("other", words)
			var id string
			if owner == "issue" {
				id = uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", seed).Artifact.ID
			} else {
				id = createProjectDocument(t, handler, project, "Runbook", seed).ID
			}
			stored := storedUpdateCount(t, database, id)
			writeBrowserDocument(t, documents, id,
				ciCheckBlock("rollup", words+` ci_check="ci"`)+ciCheckBlock("other", words+` ci_check="lint"`))
			awaitStoredUpdates(t, database, id, stored+1)
			settleNow(t, documents, database, id, settles)
			after, err := documents.Text(t.Context(), id)
			if err != nil || !strings.Contains(after, `ci_check="ci"`) || !strings.Contains(after, `ci_check="lint"`) {
				t.Errorf("settled %s-owned document: %q, err=%v; want both named jobs kept", owner, after, err)
			}
		})
	}
}

func TestTheTesterAndReviewerRecordTheResultOfTheirCheckoutThroughDispatch(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	handler, database := resultsGitHub(t, map[string]bool{repo: true}, func(string, string) string { return "diverged" })
	server := httptest.NewServer(handler)
	testcleanup.Add(t, server.Close)
	for i, role := range []string{"tester", "reviewer"} {
		t.Run(role, func(t *testing.T) {
			issue := issueInRepository(t, handler, fmt.Sprintf("CITEST%d", i), repo, "Record the "+role+"'s test")
			createIssueDocument(t, handler, issue.Key, "plan.md",
				":::plan_task{#task steps=\"implementer "+role+" acceptance:owner\"}\nRecord the fixture check after implementing it.\n:::\n")
			const check = "fixture"
			const verification = ":::check{#fixture surface=\"cli\" run=\"sh check.sh\"}\nThe checked-out program is ready.\n:::\n"
			uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", verification)
			session := "ses-" + role
			holdRole(t, handler, issue.Key, role, session)
			checkout, git := resultGitFixture(t)
			if err := os.WriteFile(checkout+"/check.sh", []byte("test \"$(cat version)\" = ready\n"), 0600); err != nil {
				t.Fatal(err)
			}
			number := 70 + i
			run := func(value, want string) string {
				t.Helper()
				if err := os.WriteFile(checkout+"/version", []byte(value), 0600); err != nil {
					t.Fatal(err)
				}
				git("add", "check.sh", "version")
				git("commit", "-qm", "Fixture is "+value)
				head := git("rev-parse", "HEAD")
				writeHead(t, database, repo, number, head, "open", issue.Key)
				fixture := exec.CommandContext(t.Context(), "sh", "check.sh")
				fixture.Dir = checkout
				verdict := "pass"
				if err := fixture.Run(); err != nil {
					if status, ok := err.(*exec.ExitError); !ok || status.ExitCode() != 1 {
						t.Fatalf("run the fixture at %s: %v", head, err)
					}
					verdict = "fail"
				}
				if verdict != want {
					t.Fatalf("fixture at %s: %s, want %s", head, verdict, want)
				}
				args := []string{"result", "--issue", issue.Key, "--check", check, "--commit", head, "--verdict", verdict,
					"--observed", "The checked-out program answered " + value + ".",
					"--negative-control", "Change version from ready to broken; the shell assertion exits 1."}
				if verdict == "fail" {
					args = append(args, "--failed", "1")
				}
				if result := runDispatchCLIAs(t, server.URL, session, args...); result.code != 0 {
					t.Fatalf("dispatch result at %s: %s", head, result)
				}
				return head
			}
			headCommit := run("ready", "pass")
			first := checkOf(t, readResults(t, handler, issue.Key), check)
			if first.PassStands.Answer != "yes" || len(first.Results) != 1 || first.Results[0].Role != role || first.Results[0].CommitSHA != headCommit {
				t.Fatalf("pass at %s from %s: %+v / %+v", headCommit, role, first.PassStands, first.Results)
			}
			newHeadCommit := run("broken", "fail")
			second := checkOf(t, readResults(t, handler, issue.Key), check)
			if second.PassStands.Answer != "no" || len(second.Results) != 2 || second.Results[0].Role != role ||
				second.Results[0].CommitSHA != newHeadCommit || second.Results[0].Verdict != "fail" {
				t.Fatalf("failure at %s from %s replaced by an earlier pass or not recorded: %+v / %+v",
					newHeadCommit, role, second.PassStands, second.Results)
			}
		})
	}
}

func resultGitFixture(t *testing.T) (string, func(...string) string) {
	t.Helper()
	checkout := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{
			"-c", "user.name=Dispatch fixture", "-c", "user.email=fixture@example.com",
			"-c", "commit.gpgsign=false",
		}, args...)...)
		cmd.Dir = checkout
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + checkout, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "--object-format=sha1")
	return checkout, git
}

func TestAgentResultForAnAbsentJobIsBoundToItsRepository(t *testing.T) {
	t.Parallel()
	recordedRepo, otherRepo := "acme/widgets", "acme/other"
	key := ciHeadKeyOf(recordedRepo, headCommit)
	pass := placedDerived(displaymodel.CheckResult{ID: "agent-pass", CommitSHA: headCommit, CommitRepo: &recordedRepo, CIAbsent: true, Verdict: "pass", Role: "tester"})
	check := displaymodel.CheckBlock{When: "before_merge", Results: []displaymodel.CheckResult{pass}}
	recorded := model.CheckBasis{Kind: model.CheckBasisPullRequest, Repo: recordedRepo, Commit: headCommit}
	other := model.CheckBasis{Kind: model.CheckBasisPullRequest, Repo: otherRepo, Commit: headCommit}
	for _, verdict := range []string{"pass", "fail"} {
		pass.Verdict = verdict
		check.Results[0] = pass
		want := model.PassStandsYes
		if verdict == "fail" {
			want = model.PassStandsNo
		}
		got := passStandsOf(check, comparison{
			subjects: []headSubject{{basis: recorded, repo: recordedRepo}, {basis: other, repo: otherRepo}},
			ci:       map[ciHeadKey]*model.CheckCI{key: nil},
		})
		if len(got.Subjects) != 2 || got.Subjects[0].Answer != want || len(got.Subjects[0].Results) != 1 ||
			got.Subjects[1].Answer != model.PassStandsNo || len(got.Subjects[1].Results) != 0 {
			t.Errorf("recorded %s at H: %+v; only the recorded repository can use the result", verdict, got.Subjects)
		}
	}
	pass.Verdict = "pass"
	check.Results = []displaymodel.CheckResult{pass}
	other.Kind = model.CheckBasisNamed
	got := passStandsOf(check, comparison{bases: []model.CheckBasis{other}})
	if got.Answer == model.PassStandsYes || len(got.Results) != 0 {
		t.Errorf("named read of other repository at H: %+v; want no agent pass from %s", got, recordedRepo)
	}
	fail := placedDerived(displaymodel.CheckResult{ID: "ci-run:2", CommitSHA: headCommit, Verdict: "fail"})
	check.Results = append(check.Results, fail)
	other.Kind = model.CheckBasisPullRequest
	got = passStandsOf(check, comparison{subjects: []headSubject{{basis: other, repo: otherRepo}}})
	if len(got.Subjects) != 1 || got.Subjects[0].Answer != model.PassStandsNo || got.Subjects[0].Reason != model.PassSubjectReasonFail {
		t.Errorf("conflict from another repository replaced the CI failure: %+v", got)
	}
}

func TestEventCIRecordsAnAbsentJobOnlyAfterItsHeadSettles(t *testing.T) {
	t.Parallel()
	const repo, block, job = "acme/widgets", "fixture", "runme"
	const lintRun, lintSuite, realRun, realSuite = 21, 201, 22, 202
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{})
	rig := newCIRecordRig(t)
	rig.attach(database.Pool)
	issue := issueInRepository(t, handler, "CIEVENT", repo, "Record the agent result only when the event record proves absence")
	writeHead(t, database, repo, 70, headCommit, "open", issue.Key)
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		ciCheckBlock(block, `negative_control="Make the fixture fail." ci_check="`+job+`"`))
	post := func() *httptest.ResponseRecorder {
		return recordResult(t, handler, issue.Key, resultBody(block, "pass", headCommit, map[string]any{"role": "tester"}))
	}
	requireRefusedWithoutWriting := func(when string) {
		t.Helper()
		response := post()
		if code, _ := refusalOf(t, response); response.Code != http.StatusConflict || code != "CHECK_PROVED_BY_CI" {
			t.Fatalf("%s: %d %s; want 409 CHECK_PROVED_BY_CI", when, response.Code, response.Body.String())
		}
		var count int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from check_results where issue_key = $1`, issue.Key).Scan(&count); err != nil || count != 0 {
			t.Fatalf("%s: stored %d results, err=%v; want no result", when, count, err)
		}
	}
	requireRefusedWithoutWriting("without an event record")
	rig.actionsRun(repo, headCommit, "lint", lintRun, lintSuite, "in_progress", "", ciRunStartedAt, "")
	requireRefusedWithoutWriting("while the head's lint run is pending")
	rig.actionsRun(repo, headCommit, "lint", lintRun, lintSuite, "completed", "success", ciRunStartedAt, ciRunCompletedAt)
	requireRefusedWithoutWriting("before the Actions suite's completion arrives")
	rig.workflowRun(repo, headCommit, lintSuite, ciWorkflowPath, "pull_request", lintSuite+1000, 1, ciAttemptStartedAt)
	response := post()
	if response.Code != http.StatusCreated {
		t.Fatalf("complete suite with no %s: %d %s; want 201", job, response.Code, response.Body.String())
	}
	id := decodeBody[recordedResult](t, response).Result.ID
	check := checkOf(t, readResults(t, handler, issue.Key), block)
	if check.PassStands.Answer != model.PassStandsYes || len(check.Results) != 1 || check.Results[0].ID != id {
		t.Fatalf("verified absence did not count the agent result: standing=%+v results=%+v", check.PassStands, check.Results)
	}

	pendingAt := ciTime(t, ciRunCompletedAt).Add(time.Minute)
	rig.w().Runs(cieventstest.Run{Repo: repo, SHA: headCommit, Name: job, ID: 24, SuiteID: 204,
		Status: "in_progress", StartedAt: pendingAt})
	rig.w().Suite(cieventstest.Suite{Repo: repo, SHA: headCommit, ID: 204, Count: 1, StartedAt: pendingAt.Add(-time.Second)})
	settler := checkStatesSettler{pool: database.Pool, docs: deps.Docs, heads: deps.Attributor, evidence: deps.ciEvidence(), dispatch: deps.DispatchChecks}
	if _, err := settler.compute(t.Context(), issue.Key); err != nil {
		t.Fatal(err)
	}
	check = checkOf(t, readResults(t, handler, issue.Key), block)
	if check.CI == nil || check.CI.Case != ciCaseNotCompleted || check.PassStands.Answer == model.PassStandsYes {
		t.Errorf("a pending run with completed suite must remain pending: CI=%+v standing=%+v", check.CI, check.PassStands)
	}
	var premature int16
	if err := database.Pool.QueryRow(t.Context(), `select ci_superseded from check_results where id = $1::uuid`, id).Scan(&premature); err != nil || premature != 0 {
		t.Errorf("pending run stored supersession %d (%v), want none", premature, err)
	}
	rig.w().Runs(cieventstest.Run{Repo: repo, SHA: headCommit, Name: job, ID: 24, SuiteID: 204,
		Conclusion: "skipped", StartedAt: pendingAt, CompletedAt: pendingAt.Add(time.Minute)})
	if _, err := settler.compute(t.Context(), issue.Key); err != nil {
		t.Fatal(err)
	}
	check = checkOf(t, readResults(t, handler, issue.Key), block)
	if check.CI != nil || check.PassStands.Answer != model.PassStandsYes {
		t.Errorf("a pending-to-skipped completion lost the valid fallback: CI=%+v standing=%+v", check.CI, check.PassStands)
	}
	if response := post(); response.Code != http.StatusCreated {
		t.Errorf("pending-to-skipped completion poisoned later fallback writes: %d %s", response.Code, response.Body.String())
	}
	later := ciTime(t, ciRunCompletedAt).Add(time.Hour)
	rig.w().Head(cieventstest.Run{Repo: repo, SHA: headCommit, Name: job, ID: realRun, SuiteID: realSuite,
		Conclusion: "failure", StartedAt: later, CompletedAt: later.Add(time.Minute)})
	check = checkOf(t, readResults(t, handler, issue.Key), block)
	if check.CI == nil || check.CI.State != model.CIStateFail || check.CI.Result != "ci-run:22" || check.PassStands.Answer != model.PassStandsNo {
		t.Errorf("the later Actions failure did not supersede the agent result: CI=%+v standing=%+v", check.CI, check.PassStands)
	}
	settler = checkStatesSettler{pool: database.Pool, docs: deps.Docs, heads: deps.Attributor, evidence: deps.ciEvidence(), dispatch: deps.DispatchChecks}
	if _, err := settler.compute(t.Context(), issue.Key); err != nil {
		t.Fatal(err)
	}
	var marked int16
	var run int64
	err := database.Pool.QueryRow(t.Context(), `select ci_superseded, ci_superseding_run_id from check_results
		where id = $1::uuid and ci_absent and commit_repo = $2 and commit_sha = $3`, id, repo, headCommit).Scan(&marked, &run)
	if err != nil || marked != int16(ciSupersededFailure) || run != realRun {
		t.Errorf("stored fallback supersession: outcome=%d, run=%d, err=%v; want the later Actions failure", marked, run, err)
	}
}

func TestDurableCIAtAMergedHeadSurvivesListenerExpiry(t *testing.T) {
	t.Parallel()
	const repo, block, job = "acme/widgets", "fixture", "runme"
	listener := &listenerBridgeFixture{}
	listener.set(settledBridgeFixture(""), true, nil)
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{ciRecords: listener, stagedCI: true})
	rig := newCIRecordRig(t)
	rig.attach(database.Pool)
	cieventstest.ServeForTest(t, database.Pool)
	issue := issueInRepository(t, handler, "CIDURABLE", repo, "Keep complete event evidence after the listener expires")
	writeHead(t, database, repo, 70, headCommit, "open", issue.Key)
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		ciCheckBlock(block, `negative_control="Make the fixture fail." ci_check="`+job+`"`))
	rig.webhook(repo, headCommit, "lint", 21, "completed", "success", ciRunCompletedAt)
	response := recordResult(t, handler, issue.Key, resultBody(block, "pass", headCommit, map[string]any{"role": "tester"}))
	if response.Code != http.StatusCreated {
		t.Fatalf("record against proved absence: %d %s", response.Code, response.Body.String())
	}
	id := decodeBody[recordedResult](t, response).Result.ID
	listener.set(cistore.State{}, false, nil)
	rig.webhook(repo, headCommit, job, 22, "completed", "failure", ciRunCompletedAt)
	settler := checkStatesSettler{pool: database.Pool, docs: deps.Docs, heads: deps.Attributor, evidence: deps.ciEvidence(), dispatch: deps.DispatchChecks}
	if _, err := settler.compute(t.Context(), issue.Key); err != nil {
		t.Fatal(err)
	}
	var marked int16
	if err := database.Pool.QueryRow(t.Context(), `select ci_superseded from check_results where id = $1::uuid`, id).Scan(&marked); err != nil || marked != int16(ciSupersededFailure) {
		t.Fatalf("the settled failure did not supersede the fallback: marker=%d err=%v", marked, err)
	}
	writeHead(t, database, repo, 70, headCommit, "merged", issue.Key)
	assertVerdict := func(state, answer, result string) {
		t.Helper()
		check := checkOf(t, readResults(t, handler, issue.Key), block)
		if check.CI == nil || check.CI.State != state || check.CI.Result != result || check.PassStands.Answer != answer {
			t.Fatalf("durable evidence at the merged head: CI=%+v standing=%+v; want %s/%s from %s",
				check.CI, check.PassStands, state, answer, result)
		}
		body, _, err := served.readIssueChecks(t.Context(), issue.Key, headCommit, false, newCIGate(repo, 70), nil)
		if err != nil || len(body.Checks) != 1 || body.Checks[0].CI == nil || body.Checks[0].CI.State != state ||
			body.Checks[0].PassStands.Answer != answer {
			t.Fatalf("gate at the merged head: %+v, err=%v; want %s/%s", body.Checks, err, state, answer)
		}
	}
	assertVerdict(model.CIStateFail, model.PassStandsNo, "ci-run:22")
	later := ciTime(t, ciRunCompletedAt).Add(time.Hour)
	rig.w().Runs(cieventstest.Run{Repo: repo, SHA: headCommit, Name: job, ID: 23, SuiteID: 22,
		Conclusion: "success", StartedAt: later, CompletedAt: later.Add(time.Minute)})
	rig.w().Suite(cieventstest.Suite{Repo: repo, SHA: headCommit, ID: 22, Count: 1, RunID: 22,
		Attempt: 2, Starts: []time.Time{ciTime(t, ciAttemptStartedAt), later}})
	rig.w().Place(repo, headCommit, 22, 2, 23)
	assertVerdict(model.CIStatePass, model.PassStandsYes, "ci-run:23")
	writeHead(t, database, repo, 71, headCommit, "open", issue.Key)
	if _, err := settler.compute(t.Context(), issue.Key); err != nil {
		t.Fatal(err)
	}
	var supersedingRun int64
	if err := database.Pool.QueryRow(t.Context(), `select ci_superseded, ci_superseding_run_id from check_results where id = $1::uuid`, id).Scan(&marked, &supersedingRun); err != nil ||
		marked != int16(ciSupersededPass) || supersedingRun != 23 {
		t.Fatalf("the later pass did not replace the failure marker: marker=%d run=%d err=%v", marked, supersedingRun, err)
	}
	writeHead(t, database, repo, 71, headCommit, "closed", issue.Key)
	if err := delivery.RecordMergedHeadCI(t.Context(), database.Pool, repo, 70, headCommit, settledBridgeFixture("success"), "settlement"); err != nil {
		t.Fatal(err)
	}
	rig.actionsRun(repo, headCommit, job, 24, 24, "in_progress", "", later.Add(time.Hour).Format(time.RFC3339), "")
	check := checkOf(t, readResults(t, handler, issue.Key), block)
	if check.CI == nil || check.CI.State != model.CIStateUnread || check.PassStands.Answer != model.PassStandsUnknown {
		t.Errorf("an event gap was rescued by a stored pass marker: CI=%+v standing=%+v", check.CI, check.PassStands)
	}
}

func TestGateFallbackKeepsGapsDistinctFromReadErrors(t *testing.T) {
	t.Parallel()
	const repo, block, job = "acme/widgets", "fixture", "runme"
	t.Run("event", func(t *testing.T) {
		t.Parallel()
		r := newGateRig(t, ciCheckBlock(block, `negative_control="Make the fixture fail." ci_check="`+job+`"`))
		holdRole(t, r.handler, r.issue, "tester", "ses-tester")
		r.github.record.webhook(repo, headCommit, "lint", 21, "completed", "success", ciRunCompletedAt)
		if response := recordResult(t, r.handler, r.issue, resultBody(block, "pass", headCommit, map[string]any{"role": "tester"})); response.Code != http.StatusCreated {
			t.Fatalf("record fallback: %d %s", response.Code, response.Body.String())
		}
		got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70)
		if err != nil || !got.Read || len(got.Failing) != 0 || len(got.RecordUndecided) != 0 {
			t.Fatalf("verified absence at the gate: %+v (%v); want read and passing", got, err)
		}
		failed, _, _ := r.counted(errors.New("the database did not answer"))
		if got, err := failed.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70); err != nil || got.Read ||
			!slices.Equal(got.Failing, []string{block}) || len(got.RecordUndecided) != 0 {
			t.Errorf("hard read error with fallback: %+v (%v); want Read=false, failing [%s], not record_undecided", got, err, block)
		}
		later := ciTime(t, ciRunCompletedAt).Add(time.Hour)
		r.github.record.actionsRun(repo, headCommit, job, 22, 202, "completed", "success", later.Format(time.RFC3339), later.Add(time.Minute).Format(time.RFC3339))
		r.github.record.workflowRun(repo, headCommit, 202, ciWorkflowPath, "pull_request", 2202, 1, ciAttemptStartedAt)
		r.github.record.actionsRun(repo, headCommit, job, 23, 203, "completed", "failure", later.Format(time.RFC3339), later.Add(time.Minute).Format(time.RFC3339))
		r.github.record.workflowRun(repo, headCommit, 203, ".github/workflows/nightly.yaml", "pull_request", 2203, 1, ciAttemptStartedAt)
		if got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70); err != nil || !got.Read ||
			!slices.Equal(got.Failing, []string{block}) || len(got.RecordUndecided) != 0 {
			t.Errorf("ambiguous runs with fallback: %+v (%v); want Read=true, failing [%s], no record_undecided", got, err, block)
		}
		if check := r.gateCheckAt(t, headCommit, block); check.CI == nil || check.CI.Case != cichecks.CaseAmbiguous {
			t.Errorf("ambiguous runs with fallback lost their CI case: %+v", check.CI)
		}
		r.github.record.actionsRun(repo, headCommit, job, 24, 204, "in_progress", "", later.Add(time.Hour).Format(time.RFC3339), "")
		if got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70); err != nil || !got.Read ||
			!slices.Equal(got.Failing, []string{block}) || !slices.Equal(got.RecordUndecided, []string{block}) {
			t.Errorf("record gap with fallback: %+v (%v); want Read=true and record_undecided [%s]", got, err, block)
		}
	})
	t.Run("legacy", func(t *testing.T) {
		t.Parallel()
		f := &listenerBridgeFixture{}
		f.set(settledBridgeFixture(""), true, nil)
		handler, database, _, served := newRegisteredTestServer(t, testServerOptions{ciRecords: f, stagedCI: true})
		issue := issueInRepository(t, handler, "CIGATE", repo, "Gate keeps record gaps distinct from read errors")
		writeHead(t, database, repo, 70, headCommit, "open", issue.Key)
		uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
			ciCheckBlock(block, `negative_control="Make the fixture fail." ci_check="`+job+`"`))
		holdRole(t, handler, issue.Key, "tester", "ses-tester")
		if response := recordResult(t, handler, issue.Key, resultBody(block, "pass", headCommit, map[string]any{"role": "tester"})); response.Code != http.StatusCreated {
			t.Fatalf("record fallback: %d %s", response.Code, response.Body.String())
		}
		gate := NewGateReader(served.deps, nil)
		if got, err := gate.ResultsAt(t.Context(), issue.Key, headCommit, repo, "main", 70); err != nil || !got.Read || len(got.Failing) != 0 {
			t.Fatalf("verified absence at the legacy gate: %+v (%v); want read and passing", got, err)
		}
		f.set(cistore.State{}, false, nil)
		if got, err := gate.ResultsAt(t.Context(), issue.Key, headCommit, repo, "main", 70); err != nil || !got.Read ||
			!slices.Equal(got.Failing, []string{block}) || !slices.Equal(got.RecordUndecided, []string{block}) {
			t.Errorf("missing listener record with fallback: %+v (%v); want Read=true and record_undecided [%s]", got, err, block)
		}
		f.set(cistore.State{}, false, &cistore.OverflowError{})
		if got, err := gate.ResultsAt(t.Context(), issue.Key, headCommit, repo, "main", 70); err != nil || !got.Read ||
			!slices.Equal(got.Failing, []string{block}) || !slices.Equal(got.RecordUndecided, []string{block}) {
			t.Errorf("overflowed listener record with fallback: %+v (%v); want Read=true and record_undecided [%s]", got, err, block)
		}
		f.set(cistore.State{}, false, errors.New("listener read interrupted"))
		if got, err := gate.ResultsAt(t.Context(), issue.Key, headCommit, repo, "main", 70); err != nil || got.Read ||
			!slices.Equal(got.Failing, []string{block}) || len(got.RecordUndecided) != 0 {
			t.Errorf("hard listener read error with fallback: %+v (%v); want Read=false, failing [%s], not record_undecided", got, err, block)
		}
		pending := settledBridgeFixture("")
		pending.Checks = map[string]cistore.Check{job: {
			Name: job, AppID: contracts.GithubActionsAppID, SuiteID: "100", CheckRunID: 25,
			Status: "in_progress", StartedAt: ciRunStartedAt, ObservedAt: ciRunCompletedAt,
		}}
		pending.SuiteFacts = bridgeSuiteFacts()
		pending.SettledHash = ""
		f.set(pending, true, nil)
		if got, err := gate.ResultsAt(t.Context(), issue.Key, headCommit, repo, "main", 70); err != nil || !got.Read ||
			!slices.Equal(got.Failing, []string{block}) || len(got.RecordUndecided) != 0 {
			t.Errorf("pending run with fallback: %+v (%v); want Read=true, failing [%s], no record_undecided", got, err, block)
		}
		body, _, err := served.readIssueChecks(t.Context(), issue.Key, headCommit, false, newCIGate(repo, 70), nil)
		if err != nil || len(body.Checks) != 1 || body.Checks[0].CI == nil || body.Checks[0].CI.Case != ciCaseNotCompleted {
			t.Errorf("pending run with fallback lost its CI case: %+v (%v)", body.Checks, err)
		}
	})
}

func TestConfiguredAppSkippedFallbackAndLoadedMarkerCost(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	for _, eventMode := range []bool{false, true} {
		name := "legacy"
		if eventMode {
			name = "event"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var eventView *savedHeadReader
			if eventMode {
				eventView = &savedHeadReader{}
			}
			statements := &requestStatements{}
			f := &listenerBridgeFixture{}
			options := testServerOptions{ciRecords: f, stagedCI: true, tracer: statements}
			if eventMode {
				options.ciEvidence = eventView
			}
			handler, database, deps, served := newRegisteredTestServer(t, options)
			if eventMode {
				eventView.inner = cievents.StoreReader{Queryer: database.Pool}
			}
			var rig *ciRecordRig
			if eventMode {
				rig = newCIRecordRig(t)
				rig.attach(database.Pool)
				cieventstest.ServeForTest(t, database.Pool)
			}
			storeCIChecksMap(t, database, repo, "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1", nil,
				map[string]int64{"CodeQL": ciCodeQLAppID}, map[string][]string{"old-codeql": {"CodeQL"}})
			issue := issueInRepository(t, handler, "CIAPP", repo, "Configured App skipped job accepts agent fallback")
			writeHead(t, database, repo, 70, headCommit, "open", issue.Key)
			uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				ciCheckBlock("direct", `negative_control="Make CodeQL fail." ci_check="CodeQL"`)+
					ciCheckBlock("aliased", `negative_control="Make CodeQL fail." ci_check="old-codeql"`))
			holdRole(t, handler, issue.Key, "tester", "ses-tester")
			if eventMode {
				rig.webhook(repo, headCommit, "lint", 21, "completed", "success", ciRunCompletedAt)
				rig.w().Runs(cieventstest.Run{Repo: repo, SHA: headCommit, Name: "CodeQL", ID: 31, SuiteID: 301,
					AppID: ciCodeQLAppID, AppSlug: ciCodeQLAppSlug, Conclusion: "skipped",
					StartedAt: ciTime(t, ciRunStartedAt), CompletedAt: ciTime(t, ciRunCompletedAt)})
				rig.w().Suite(cieventstest.Suite{Repo: repo, SHA: headCommit, ID: 301, AppID: ciCodeQLAppID,
					AppSlug: ciCodeQLAppSlug, Count: 1, StartedAt: ciTime(t, ciSuiteStartedAt)})
			} else {
				state := settledBridgeFixture("")
				state.Checks = map[string]cistore.Check{"CodeQL": {
					Name: "CodeQL", AppID: "57789", SuiteID: "301", CheckRunID: 31,
					Status: "completed", Conclusion: "skipped", StartedAt: ciRunStartedAt, CompletedAt: ciRunCompletedAt, ObservedAt: ciRunCompletedAt,
				}}
				state.SettledHash = state.Hash()
				f.set(state, true, nil)
			}
			for _, block := range []string{"direct", "aliased"} {
				preview := dispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/results/dry-run",
					resultBody(block, "pass", headCommit, map[string]any{"role": "tester"}), "alice")
				if preview.Code != http.StatusOK {
					t.Fatalf("%s preview refused configured-App skip: %d %s", block, preview.Code, preview.Body.String())
				}
				response := recordResult(t, handler, issue.Key, resultBody(block, "pass", headCommit, map[string]any{"role": "tester"}))
				if response.Code != http.StatusCreated {
					t.Fatalf("%s write refused configured-App skip: %d %s", block, response.Code, response.Body.String())
				}
			}
			readResults(t, handler, issue.Key)
			unmarkedSince := statements.mark()
			read := readResults(t, handler, issue.Key)
			for _, block := range []string{"direct", "aliased"} {
				if check := checkOf(t, read, block); check.PassStands.Answer != model.PassStandsYes {
					t.Errorf("%s results read did not count fallback on configured-App skip: %+v", block, check.PassStands)
				}
			}
			statements.mu.Lock()
			unmarkedQueries := 0
			for _, stmt := range statements.sent[unmarkedSince:] {
				if strings.Contains(stmt.sql, "result.ci_superseded") ||
					strings.Contains(stmt.sql, "select ci_superseded from check_results where") ||
					strings.Contains(stmt.sql, "select distinct check_version, check_sha256 from check_results") {
					unmarkedQueries++
				}
			}
			statements.mu.Unlock()
			if unmarkedQueries != 1 {
				t.Errorf("two unmarked configured-App skipped fallbacks sent %d authority queries, want one shared query", unmarkedQueries)
			}
			gate := NewGateReader(served.deps, nil)
			if got, err := gate.ResultsAt(t.Context(), issue.Key, headCommit, repo, "main", 70); err != nil || !got.Read || len(got.Failing) != 0 {
				t.Errorf("gate did not pass configured-App skip fallbacks: %+v (%v)", got, err)
			}
			if eventMode {
				saved, err := eventView.inner.Read(t.Context(), repo, headCommit)
				if err != nil {
					t.Fatal(err)
				}
				rig.w().Runs(cieventstest.Run{Repo: repo, SHA: headCommit, Name: "CodeQL", ID: 32, SuiteID: 302,
					AppID: ciCodeQLAppID, AppSlug: ciCodeQLAppSlug, Conclusion: "failure",
					StartedAt: ciTime(t, ciRunCompletedAt).Add(time.Minute), CompletedAt: ciTime(t, ciRunCompletedAt).Add(2 * time.Minute)})
				rig.w().Suite(cieventstest.Suite{Repo: repo, SHA: headCommit, ID: 302, AppID: ciCodeQLAppID,
					AppSlug: ciCodeQLAppSlug, Count: 1, StartedAt: ciTime(t, ciRunCompletedAt)})
				settler := checkStatesSettler{pool: database.Pool, docs: deps.Docs, heads: deps.Attributor, evidence: deps.ciEvidence(), dispatch: deps.DispatchChecks}
				if _, err := settler.compute(t.Context(), issue.Key); err != nil {
					t.Fatal(err)
				}
				eventView.repo, eventView.sha, eventView.saved = repo, headCommit, &saved
			} else {
				failed := settledBridgeFixture("")
				failed.Checks = map[string]cistore.Check{"CodeQL": {
					Name: "CodeQL", AppID: "57789", SuiteID: "302", CheckRunID: 32,
					Status: "completed", Conclusion: "failure", StartedAt: ciRunStartedAt, CompletedAt: ciRunCompletedAt, ObservedAt: ciRunCompletedAt,
				}}
				failed.SettledHash = failed.Hash()
				f.set(failed, true, nil)
				settler := checkStatesSettler{pool: database.Pool, docs: deps.Docs, heads: deps.Attributor, ciRecords: f, stagedCI: true}
				if _, err := settler.compute(t.Context(), issue.Key); err != nil {
					t.Fatal(err)
				}
				skipped := settledBridgeFixture("")
				skipped.Checks = map[string]cistore.Check{"CodeQL": {
					Name: "CodeQL", AppID: "57789", SuiteID: "301", CheckRunID: 31,
					Status: "completed", Conclusion: "skipped", StartedAt: ciRunStartedAt, CompletedAt: ciRunCompletedAt, ObservedAt: ciRunCompletedAt,
				}}
				skipped.SettledHash = skipped.Hash()
				f.set(skipped, true, nil)
			}
			since := statements.mark()
			after := readResults(t, handler, issue.Key)
			for _, block := range []string{"direct", "aliased"} {
				if check := checkOf(t, after, block); check.CI == nil || check.CI.State != model.CIStateUnread || check.PassStands.Answer != model.PassStandsUnknown {
					t.Errorf("%s loaded supersession marker must veto without inventing a verdict: CI=%+v standing=%+v", block, check.CI, check.PassStands)
				}
			}
			statements.mu.Lock()
			extra := 0
			for _, stmt := range statements.sent[since:] {
				if strings.Contains(stmt.sql, "result.ci_superseded") || strings.Contains(stmt.sql, "select ci_superseded from check_results where") || strings.Contains(stmt.sql, "select distinct check_version, check_sha256 from check_results") {
					extra++
				}
			}
			statements.mu.Unlock()
			if extra != 0 {
				t.Errorf("already-loaded matching supersession markers sent %d extra supersession SQL queries, want 0", extra)
			}
			logs := &logtest.Buffer{}
			gateDeps := served.deps
			gateDeps.Logger = slog.New(slog.NewJSONHandler(logs, nil))
			if got, err := NewGateReader(gateDeps, nil).ResultsAt(t.Context(), issue.Key, headCommit, repo, "main", 70); err != nil || !got.Read ||
				!slices.Equal(got.Failing, []string{"direct", "aliased"}) {
				t.Errorf("loaded marker gate must refuse both fallbacks: %+v (%v)", got, err)
			}
			if !eventMode {
				if afterGapLog := logs.Lines("dispatch: merge gate: the listener's CI record cannot decide a check"); afterGapLog != "" {
					t.Errorf("a complete record with a marker veto logged a missing-record fact: %s", afterGapLog)
				}
			}
		})
	}
}

type savedHeadReader struct {
	inner     cievents.Reader
	repo, sha string
	saved     *cievents.Head
}

func (r *savedHeadReader) Read(ctx context.Context, repo, sha string) (cievents.Head, error) {
	if r.saved != nil && strings.EqualFold(repo, r.repo) && sha == r.sha {
		return *r.saved, nil
	}
	return r.inner.Read(ctx, repo, sha)
}

type perNumberCIRecords struct {
	mu    sync.Mutex
	state cistore.State
	held  bool
	errs  map[string]error
}

func (r *perNumberCIRecords) Head(_ context.Context, _, _, number, _ string) (cistore.State, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.errs[number]; err != nil {
		return cistore.State{}, false, err
	}
	return r.state, r.held, nil
}

func TestTwoListenerRecordFailuresBothReachTheirChecks(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	records := &perNumberCIRecords{state: settledBridgeFixture(""), held: true}
	logged := &logtest.Buffer{}
	options, _ := resultsGitHubCountedOptions(t, map[string]bool{repo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" },
		gitHubRoute{
			pattern: "GET /repos/{owner}/{repo}/commits/{sha}/check-runs",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprintf(w, `{"total_count":1,"check_runs":[{"id":91,"name":"lint","status":"completed","conclusion":"success","started_at":%q,"completed_at":%q,"html_url":"https://github.com/acme/widgets/runs/91","app":{"id":15368,"slug":"github-actions"},"check_suite":{"id":100}}]}`,
					ciRunStartedAt, ciRunCompletedAt)
			},
		})
	options.ciRecords = records
	options.stagedCI = true
	options.logger = slog.New(slog.NewJSONHandler(logged, nil))
	handler, database, _, _ := newRegisteredTestServer(t, options)
	issue := issueInRepository(t, handler, "CI6H", repo, "Two listener record failures at one head").Key
	uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md",
		ciCheckBlock("c1", `negative_control="Break it." ci_check="runme"`)+"\n"+
			ciCheckBlock("c2", `negative_control="Break lint." ci_check="lint"`))
	writeHead(t, database, repo, 70, headCommit, "open", issue)
	writeHead(t, database, repo, 71, headCommit, "open", issue)
	holdRole(t, handler, issue, "tester", "ses-tester")
	if response := recordResult(t, handler, issue, resultBody("c1", "pass", headCommit, map[string]any{"role": "tester"})); response.Code != http.StatusCreated {
		t.Fatalf("record bridge fallback: %d %s", response.Code, response.Body.String())
	}

	records.mu.Lock()
	records.errs = map[string]error{
		"70": errors.New("listener record 70 unavailable"),
		"71": errors.New("listener record 71 unavailable"),
	}
	records.mu.Unlock()

	read := readResults(t, handler, issue)
	first, later := records.errs["71"].Error(), records.errs["70"].Error()
	for _, id := range []string{"c1", "c2"} {
		ci := checkOf(t, read, id).CI
		if ci == nil || ci.State != model.CIStateUnread {
			t.Fatalf("%s CI = %+v, want unread", id, ci)
		}
		if strings.Contains(ci.Detail, later) || id == "c2" && !strings.Contains(ci.Detail, first) {
			t.Errorf("%s's detail %q names the listener record failure of #70, or not that of #71, want the first failure the read lists, #71's, alone", id, ci.Detail)
		}
	}
	got := map[float64][]string{}
	for _, line := range logtest.JSONLines(t, logged.String()) {
		if line["msg"] == resultsCauseMessage && line["dependency"] == dependencyListenerRecord {
			number, _ := line["number"].(float64)
			got[number] = causeChecks(line)
		}
	}
	if len(got) != 2 || !slices.Equal(got[70], []string{"c1", "c2"}) || !slices.Equal(got[71], []string{"c1", "c2"}) {
		t.Errorf("listener record cause lines = %+v, want both 70:[c1 c2] and 71:[c1 c2]; log:\n%s", got, logged.String())
	}
}
