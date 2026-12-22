package api

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestAgentResultForAnAbsentCIJobAtThePullRequestHead(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	const workflow = `name: CI
on: pull_request
jobs:
  integration:
    runs-on: ubuntu-latest
    steps:
      - run: exit 1
  queued:
    runs-on: ubuntu-latest
    steps:
      - run: exit 0
  downstream:
    needs: queued
    runs-on: ubuntu-latest
    steps:
      - run: exit 0
`
	fake := newCheckRunsFake()
	otherApp := completedRun(5, "outside-app", "failure")
	otherApp["app"] = map[string]any{"id": 42, "slug": "another-app"}
	unknownApp := completedRun(6, "unknown-app", "failure")
	delete(unknownApp, "app")
	fake.set(headCommit, completedRun(1, "integration", "failure"), pendingRun(2, "queued", "queued"), otherApp, unknownApp)
	handler, database, served := resultsGitHubServed(t, map[string]bool{repo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, fake.serve,
		gitHubRoute{"GET /repos/acme/widgets/pulls/70", func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"number":70,"state":"open","head":{"sha":%q,"repo":{"full_name":%q}},"base":{"sha":%q,"repo":{"full_name":%q}},"merge_commit_sha":%q}`, headCommit, repo, baseMergeCommit, repo, mergeCommit)
		}},
		gitHubRoute{"GET /repos/acme/widgets/git/commits/" + mergeCommit, func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"sha":%q,"tree":{"sha":%q},"parents":[{"sha":%q},{"sha":%q}]}`, mergeCommit, integrationCommit, baseMergeCommit, headCommit)
		}},
		gitHubRoute{"GET /repos/acme/widgets/git/trees/{tree}", func(w http.ResponseWriter, r *http.Request) {
			ref, dir, _ := strings.Cut(r.PathValue("tree"), ":")
			if dir != ".github/workflows" || (ref != headCommit && ref != baseMergeCommit && ref != mergeCommit) {
				http.Error(w, "not the fixture workflow tree", http.StatusNotFound)
				return
			}
			fmt.Fprintf(w, `{"sha":%q,"truncated":false,"tree":[{"path":"ci.yml","mode":"100644","type":"blob","sha":%q,"size":%d}]}`, integrationCommit, strayCommit, len(workflow))
		}},
		gitHubRoute{"GET /repos/acme/widgets/git/blobs/" + strayCommit, func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"sha":%q,"encoding":"base64","content":%q,"size":%d}`, strayCommit, base64.StdEncoding.EncodeToString([]byte(workflow)), len(workflow))
		}},
	)
	issue := issueInRepository(t, handler, "BRIDGE", repo, "Read check results at a pull request head")
	writeHead(t, database, repo, 70, headCommit, "open", issue.Key)
	var verification strings.Builder
	for _, name := range []string{"removed", "integration", "queued", "downstream", "outside-app", "unknown-app"} {
		verification.WriteString(ciCheckBlock(name, `negative_control="Change the expected exit status from zero to one." ci_check="`+name+`"`))
	}
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", verification.String())
	const session = "ses-tester"
	holdRole(t, handler, issue.Key, "tester", session)
	for _, row := range []struct {
		name   string
		status int
	}{
		{"removed", http.StatusCreated},
		{"outside-app", http.StatusCreated},
		{"unknown-app", http.StatusConflict},
		{"integration", http.StatusConflict},
		{"queued", http.StatusConflict},
		{"downstream", http.StatusConflict},
	} {
		fixture := func(value string) error {
			t.Helper()
			cmd := exec.CommandContext(t.Context(), "sh", "-c", `test "$1" = ready`, "fixture", value)
			cmd.Dir = t.TempDir()
			return cmd.Run()
		}
		if status, ok := fixture("broken").(*exec.ExitError); !ok || status.ExitCode() != 1 {
			t.Fatalf("negative control for %s did not fail its assertion", row.name)
		}
		if err := fixture("ready"); err != nil {
			t.Fatalf("passing fixture for %s: %v", row.name, err)
		}
		body := resultBody(row.name, "pass", headCommit, map[string]any{
			"actor":            map[string]string{"kind": "session", "id": session},
			"observed":         "The fixture exits successfully with the behavior present.",
			"negative_control": "The fixture fails when the tested operation does not return ready.",
		})
		delete(body, "role")
		resp := bearerRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/results", body)
		if resp.Code != row.status {
			t.Errorf("record at %s for %s returned %d: %s; want %d", headCommit, row.name, resp.Code, resp.Body.String(), row.status)
		} else if row.status == http.StatusConflict {
			if code, _ := refusalOf(t, resp); code != "CHECK_PROVED_BY_CI" {
				t.Errorf("record for %s: want CHECK_PROVED_BY_CI, got %s", row.name, code)
			}
		}
	}
	if err := served.deps.Docs.SettleIssueDocuments(t.Context(), issue.Key); err != nil {
		t.Fatalf("settle Verification after recording the result: %v", err)
	}
	read := readResults(t, handler, issue.Key)
	for _, name := range []string{"removed", "outside-app"} {
		if check := checkOf(t, read, name); check.CICheck != name || check.CI != nil || check.PassStands.Answer != model.PassStandsYes ||
			len(check.Results) != 1 || check.Results[0].Role != "tester" || check.Results[0].CommitSHA != headCommit {
			t.Errorf("%s: CI=%+v, standing=%+v, results=%+v; want the tester's pass at H, not a CI result", name, check.CI, check.PassStands, check.Results)
		}
	}
	if check := checkOf(t, read, "integration"); check.CI == nil || check.CI.State != "fail" || check.PassStands.Answer != model.PassStandsNo {
		t.Errorf("integration: CI=%+v, standing=%+v; want the job's failure at H", check.CI, check.PassStands)
	}
	rig := newCIRecordRig(t)
	if err := rig.store.Record(t.Context(), contracts.CIObservation{Owner: "acme", Repo: "widgets", Number: "70", SHA: headCommit,
		CheckName: "integration", CheckRunID: 1, URL: ciRunURL(1), Status: "completed", Conclusion: "failure", ObservedAt: ciRunCompletedAt}); err != nil {
		t.Fatal(err)
	}
	if err := rig.store.Record(t.Context(), contracts.CIObservation{Owner: "acme", Repo: "widgets", Number: "70", SHA: headCommit,
		CheckName: "outside-app", CheckRunID: 5, AppID: "42", URL: ciRunURL(5), Status: "completed",
		Conclusion: "failure", ObservedAt: ciRunCompletedAt}); err != nil {
		t.Fatal(err)
	}
	settler := checkStatesSettler{pool: database.Pool, docs: served.deps.Docs, heads: served.deps.Attributor, ciRecords: rig.reader}
	computed, err := settler.compute(t.Context(), issue.Key)
	if err != nil || len(computed.heads) != 1 {
		t.Fatalf("settle H: heads=%+v err=%v", computed.heads, err)
	}
	states := make(map[string]checkStateAt)
	for _, state := range computed.heads[0].states {
		states[state.check] = state
	}
	for _, name := range []string{"removed", "outside-app"} {
		if state := states[name]; state.state != "yes" || state.ciCase != "" || len(state.roles) != 1 || state.roles[0] != "tester" {
			t.Errorf("%s at the settler: %+v, want a tester pass with no CI case", name, state)
		}
	}
	if state := states["integration"]; state.state != "no" || state.ciCase != "failure" {
		t.Errorf("integration at the settler: %+v, want the CI failure", state)
	}

	// Even a run first seen after a result was recorded keeps authority at the same head.
	spoof := completedRun(8, "removed", "success")
	spoof["app"] = map[string]any{"id": 42, "slug": "another-app"}
	fake.set(headCommit, completedRun(3, "removed", "failure"), spoof)
	if err := rig.store.Record(t.Context(), contracts.CIObservation{Owner: "acme", Repo: "widgets", Number: "70", SHA: headCommit,
		CheckName: "removed", CheckRunID: 3, AppID: contracts.GithubActionsAppID, URL: ciRunURL(3), Status: "completed", Conclusion: "failure", ObservedAt: ciRunCompletedAt}); err != nil {
		t.Fatal(err)
	}
	read = readResults(t, handler, issue.Key)
	if check := checkOf(t, read, "removed"); check.CI == nil || check.CI.State != "fail" || check.PassStands.Answer != "no" {
		t.Errorf("later CI failure at H: CI=%+v standing=%+v; want a current CI failure", check.CI, check.PassStands)
	}
	computed, err = settler.compute(t.Context(), issue.Key)
	if err != nil || len(computed.heads) != 1 {
		t.Fatalf("settle H after the CI failure: heads=%+v err=%v", computed.heads, err)
	}
	for _, state := range computed.heads[0].states {
		states[state.check] = state
	}
	if state := states["removed"]; state.state != "no" || state.ciCase != "failure" {
		t.Errorf("later CI failure at H in the settler: %+v, want the CI failure", state)
	}

	writeHead(t, database, repo, 70, newHeadCommit, "open", issue.Key)
	fake.set(newHeadCommit, completedRun(4, "removed", "failure"))
	if check := checkOf(t, readResults(t, handler, issue.Key), "removed"); check.CI == nil || check.CI.Commit != newHeadCommit ||
		check.CI.State != "fail" || check.PassStands.Answer != "no" {
		t.Errorf("CI failure at the next head: CI=%+v standing=%+v; the earlier agent record must not disable CI", check.CI, check.PassStands)
	}
}

func TestLegionCIJobIsNotCheckEvidence(t *testing.T) {
	t.Parallel()
	fake := newCheckRunsFake()
	const legion = "cybermonklabs/legion"
	const other = "acme/widgets"
	started := contracts.CIOKEvidenceEnd.Add(time.Hour)
	fake.set(headCommit, ciOKRunStarted(1, "ci", "success", started), ciOKRunStarted(2, "lint", "success", started))
	handler, database, served := resultsGitHubServed(t, map[string]bool{legion: true, other: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, fake.serve)
	rig := newCIRecordRig(t)
	for index, repo := range []string{legion, other} {
		issue := issueInRepository(t, handler, fmt.Sprintf("CIJOB%d", index), repo, "Read a named CI job")
		writeHead(t, database, repo, 70, headCommit, "open", issue.Key)
		ciCheck := ciCheckBlock("rollup", `negative_control="Break the build." ci_check="ci"`)
		response := uploadVerification(t, handler, issue.Key, ciCheck)
		if repo == legion {
			if response.Code != http.StatusBadRequest {
				t.Errorf("write a check naming ci in %s: status=%d %s, want 400 INVALID_CI_CHECK", repo, response.Code, response.Body.String())
			} else if code, _ := refusalOf(t, response); code != "INVALID_CI_CHECK" {
				t.Errorf("write a check naming ci in %s: %s, want INVALID_CI_CHECK", repo, code)
			}
		} else if response.Code != http.StatusCreated {
			t.Errorf("write a check naming ci in %s: status=%d %s, want 201", repo, response.Code, response.Body.String())
		}
		owner, name, _ := strings.Cut(repo, "/")
		for id, job := range []string{"ci", "lint"} {
			if err := rig.store.Record(t.Context(), contracts.CIObservation{Owner: owner, Repo: name, Number: "70", SHA: headCommit,
				CheckName: job, CheckRunID: uint64(id + 1), URL: ciRunURL(int64(id + 1)), Status: "completed", Conclusion: "success",
				ObservedAt: started.Add(time.Minute).Format(time.RFC3339), StartedAt: started.Format(time.RFC3339)}); err != nil {
				t.Fatal(err)
			}
			block := ciOKCheckOf(issue.Key, job)
			derived := ciOKDerived(t, served, issue.Key, block)
			states, _, err := checkStatesCIAt(t.Context(), rig.reader, checkStateHead{
				repo: repo, sha: headCommit, checks: []displaymodel.CheckBlock{block}, pullRequests: []checkStatePullRequest{{number: 70}},
			})
			if err != nil {
				t.Fatal(err)
			}
			want := repo != legion || job != "ci"
			if got := len(derived.Results) == 1; got != want || (want && derived.Results[0].Verdict != "pass") {
				t.Errorf("results read of %s/%s: %+v, want pass=%t", repo, job, derived.Results, want)
			}
			if got := states[block.BlockID].result; (got != nil) != want || (want && got.Verdict != "pass") {
				t.Errorf("settler read of %s/%s: %+v, want pass=%t", repo, job, got, want)
			}
		}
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
			checkout := t.TempDir()
			if err := os.WriteFile(checkout+"/check.sh", []byte("test \"$(cat version)\" = ready\n"), 0600); err != nil {
				t.Fatal(err)
			}
			run := func(head, value, want string) {
				t.Helper()
				if err := os.WriteFile(checkout+"/version", []byte(value), 0600); err != nil {
					t.Fatal(err)
				}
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
			}
			number := 70 + i
			writeHead(t, database, repo, number, headCommit, "open", issue.Key)
			run(headCommit, "ready", "pass")
			first := checkOf(t, readResults(t, handler, issue.Key), check)
			if first.PassStands.Answer != "yes" || len(first.Results) != 1 || first.Results[0].Role != role || first.Results[0].CommitSHA != headCommit {
				t.Fatalf("pass at %s from %s: %+v / %+v", headCommit, role, first.PassStands, first.Results)
			}
			writeHead(t, database, repo, number, newHeadCommit, "open", issue.Key)
			run(newHeadCommit, "broken", "fail")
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

func TestWorkflowOmissionDoesNotGuessGeneratedJobNames(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		job, declaration string
		absent           bool
	}{
		{"retired", "jobs: {build: {runs-on: ubuntu-latest}}", true},
		{"build (linux)", "jobs: {build: {strategy: {matrix: {os: [linux]}}}}", false},
		{"probe / integration", "jobs: {probe: {uses: './.github/workflows/probe.yml'}}", false},
		{"integration", "jobs: {build: {name: '${{ inputs.check_name }}'}}", false},
		{"integration", "jobs: {build: {name: '${{ invalid'", false},
	} {
		if got := workflowOmitsJob([]byte(row.declaration), row.job); got != row.absent {
			t.Errorf("%q in %s: absence=%t, want %t", row.job, row.declaration, got, row.absent)
		}
	}
}

func TestOnlyAProvedAbsentCIJobLetsARecordCount(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		ciCase         string
		verified, want bool
	}{
		{"absent", true, true},
		{"absent", false, false},
		{"not_completed", true, false},
		{"no_head", true, false},
		{"github_unreadable", true, false},
		{"read_failed", true, false},
		{"not_started", true, false},
		{"record_undecided", true, false},
		{"snapshot_undecided", true, false},
		{"ambiguous", true, false},
		{"success", true, false},
		{"failure", true, false},
	} {
		if got := ciAllowsFallback(row.ciCase, row.verified); got != row.want {
			t.Errorf("CI reported %q, verified absence=%t: fallback=%t; want %t", row.ciCase, row.verified, got, row.want)
		}
	}
}
