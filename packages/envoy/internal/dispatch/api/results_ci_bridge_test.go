package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
				want := model.PassStandsYes
				if repo == legion {
					want = model.PassStandsNo
				}
				if check.CICheck != "ci" || check.PassStands.Answer != want {
					t.Errorf("%s/%s: job=%q standing=%+v, want %q", repo, id, check.CICheck, check.PassStands, want)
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
			wantPass := repo != legion || job != "ci"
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
			t.Logf("control: the same pass assertion that held at %.12s is false after %s recorded the failing fixture at %.12s", headCommit, role, newHeadCommit)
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
		if code, _ := refusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "CHECK_CI_UNDECIDED" {
			t.Fatalf("%s: %d %s; want 503 CHECK_CI_UNDECIDED", when, response.Code, response.Body.String())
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

	later := ciTime(t, ciRunCompletedAt).Add(time.Hour)
	rig.w().Head(cieventstest.Run{Repo: repo, SHA: headCommit, Name: job, ID: realRun, SuiteID: realSuite,
		Conclusion: "failure", StartedAt: later, CompletedAt: later.Add(time.Minute)})
	check = checkOf(t, readResults(t, handler, issue.Key), block)
	if check.CI == nil || check.CI.State != model.CIStateFail || check.CI.Result != "ci-run:22" || check.PassStands.Answer != model.PassStandsNo {
		t.Errorf("the later Actions failure did not supersede the agent result: CI=%+v standing=%+v", check.CI, check.PassStands)
	}
	settler := checkStatesSettler{pool: database.Pool, docs: deps.Docs, heads: deps.Attributor, evidence: deps.ciEvidence(), dispatch: deps.DispatchChecks}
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
