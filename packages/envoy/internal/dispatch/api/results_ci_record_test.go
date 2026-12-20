// results_ci_record_test.go holds the results read to Dispatch's CI record: the selection
// (cichecks.Select) decides each check CI proves at a head from the runs and the facts of each
// GitHub Actions suite that the record of that head holds (cievents.Read), and a name a gap of the
// record touches reads unread. The read asks GitHub for no CI and writes nothing into the record.
// Each record here is written as the CI-lane intake writes it from GitHub's check_run,
// workflow_run and check_suite deliveries (deliverCIRuns, deliverCIRunsAlone).
package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// workflowRunsFixture is the workflow runs of testdata/name, one JSON object a line, each as
// GitHub's listing of a head's workflow runs or its read of one attempt gave it, which must hold
// count of them.
func workflowRunsFixture(t *testing.T, name string, count int) []ciWorkflowRun {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read the workflow runs of %s: %v", name, err)
	}
	var runs []ciWorkflowRun
	for line := range bytes.Lines(data) {
		var run struct {
			ID           int64  `json:"id"`
			CheckSuiteID int64  `json:"check_suite_id"`
			Path         string `json:"path"`
			Event        string `json:"event"`
			RunAttempt   int    `json:"run_attempt"`
			RunStartedAt string `json:"run_started_at"`
		}
		if err := json.Unmarshal(line, &run); err != nil {
			t.Fatalf("decode the workflow run %q of %s: %v", line, name, err)
		}
		runs = append(runs, ciWorkflowRun{suite: run.CheckSuiteID, path: run.Path, event: run.Event, runID: run.ID,
			attempt: run.RunAttempt, startedAt: run.RunStartedAt})
	}
	if len(runs) != count {
		t.Fatalf("testdata/%s holds %d workflow runs, want the %d GitHub listed", name, len(runs), count)
	}
	return runs
}

// ciNumberOf is value, a number a check run map holds, as an int64: encoding/json decodes one into
// float64, which holds GitHub's ids exactly, and completedRun writes Go's own integers.
func ciNumberOf(value any) int64 {
	switch number := value.(type) {
	case float64:
		return int64(number)
	case int:
		return int64(number)
	case int64:
		return number
	}
	return 0
}

// ciRunAppOf is the id of the App that created run, 0 where it names none.
func ciRunAppOf(run map[string]any) int64 {
	app, _ := run["app"].(map[string]any)
	return ciNumberOf(app["id"])
}

// ciRunSuiteOf is the id of run's check suite, 0 where it names none.
func ciRunSuiteOf(run map[string]any) int64 {
	suite, _ := run["check_suite"].(map[string]any)
	return ciNumberOf(suite["id"])
}

// deliverCIRunsAlone writes runs, check runs as GitHub's REST answer gives them, into Dispatch's
// CI record of repo at sha as their check_run deliveries alone, and nothing of their suites: the
// record holds a gap of each suite they name (cievents.GapSuiteRunning), which touches the names
// of that suite and every name the record does not hold at the head.
func deliverCIRunsAlone(t *testing.T, rig *ciRecordRig, repo, sha string, runs []map[string]any) {
	t.Helper()
	rig.w().RunObjects(repo, sha, runs...)
}

// ciRecordLacks is how the detail of name begins at head, the head of repo#number, where a gap of
// Dispatch's CI record there touches name: the record of the head does not hold every fact of the
// runs of that name, followed by the gap.
func ciRecordLacks(head, repo string, number int, name string) string {
	return fmt.Sprintf("Dispatch's CI record of %s, the head of %s#%d does not hold every fact of the runs named %s: ", head, repo, number, name)
}

// assertReadFailed asserts that check, whose ci_check is run, reads unread for read_failed with
// each of words in its detail, and holds no result and no pass that stands.
func assertReadFailed(t *testing.T, check displaymodel.CheckBlock, run string, words ...string) {
	t.Helper()
	assertCI(t, check, run, model.CIStateUnread, ciCaseReadFailed, ciUnconcludedLineOf(check.BlockID, run, ciCaseReadFailed))
	for _, word := range words {
		if !strings.Contains(check.CI.Detail, word) {
			t.Errorf("check %s's detail %q does not name %q", check.BlockID, check.CI.Detail, word)
		}
	}
	if len(check.Results) != 0 || check.PassStands.Answer == model.PassStandsYes {
		t.Errorf("check %s holds %+v and pass_stands %+v, want no result and no pass", check.BlockID, check.Results, check.PassStands)
	}
}

// TestAHeadWhoseRecordLacksANeededSuiteReadsUnread: a check whose name a gap of Dispatch's CI
// record touches reads unread for read_failed, never a pass, and its detail names the head and the
// gap. At an open pull request's current head, a record that holds go-test's run and nothing of
// its suite says that suite has not completed; once the suite's workflow run and completion reach
// the record, the check passes from the run. A head the record holds no row of says the record
// holds none, at an open pull request's current head and at a merged pull request's final head
// alike, for go-test and for lint: missing evidence reads unread, never absent and never a pass.
// Mutants: SelectionInput leaving the record's gaps out (the first head passes from run 41 before
// its suite completed; fails); a head with no row read as a known head with no runs (each name
// absent; fails).
func TestAHeadWhoseRecordLacksANeededSuiteReadsUnread(t *testing.T) {
	t.Parallel()
	handler, database, record, _ := resultsGitHubCI(t)
	issueInRepository(t, handler, "RESRL", "acme/widgets", "A record that lacks a suite")
	pass := func() map[string]any { return completedRun(41, ciCheckRun, "success") }
	open := func(t *testing.T, index int) (string, string, int) {
		key := issueOfProject(t, handler, "RESRL", fmt.Sprintf("open head %d", index), ciCheckBlock("c1", ciCheckKept))
		head := fmt.Sprintf("%040x", index)
		writeHead(t, database, "acme/widgets", 100+index, head, "open", key)
		return key, head, 100 + index
	}
	t.Run("a record that lacks the suite's facts", func(t *testing.T) {
		t.Parallel()
		key, head, number := open(t, 1)
		deliverCIRunsAlone(t, record, "acme/widgets", head, []map[string]any{pass()})
		assertReadFailed(t, checkOf(t, readResults(t, handler, key), "c1"), ciCheckRun,
			ciRecordLacks(head, "acme/widgets", number, ciCheckRun)+"check suite 41 has not completed")

		deliverCIRuns(t, record, "acme/widgets", head, []map[string]any{pass()})
		assertDerived(t, checkOf(t, readResults(t, handler, key), "c1"), 41, ciCheckRun, "success", model.CIStatePass, head)
	})
	t.Run("a head the record holds no row of", func(t *testing.T) {
		t.Parallel()
		key, head, number := open(t, 2)
		assertReadFailed(t, checkOf(t, readResults(t, handler, key), "c1"), ciCheckRun,
			ciRecordLacks(head, "acme/widgets", number, ciCheckRun)+"the record holds no row of the head")
	})
	t.Run("a merged head the record holds no row of", func(t *testing.T) {
		t.Parallel()
		key := issueOfProject(t, handler, "RESRL", "merged head", ciCheckBlock("c1", ciCheckKept)+"\n"+
			ciCheckBlock("c2", `negative_control="`+ciCheckNegativeControl+`" ci_check="lint"`))
		head := fmt.Sprintf("%040x", 4)
		writeHead(t, database, "acme/widgets", 104, head, "merged", key)

		read := readResults(t, handler, key)
		assertReadFailed(t, checkOf(t, read, "c1"), ciCheckRun,
			ciRecordLacks(head, "acme/widgets", 104, ciCheckRun)+"the record holds no row of the head")
		assertReadFailed(t, checkOf(t, read, "c2"), "lint",
			ciRecordLacks(head, "acme/widgets", 104, "lint")+"the record holds no row of the head")
	})
}

// TestTheResultsReadAndTheSettlerGiveOneAnswer: one selection decides each check CI proves for the
// results read and for the check-state settler (checkStatesCIAt), each reading Dispatch's CI record
// of the head in the server's database (cievents.StoreReader), so at a head whose record holds the
// runs and the facts of their suites, as the CI-lane intake writes them from GitHub's deliveries,
// the two answer alike: the check's state, its case and the result its runs derive. The heads are
// the captured cases, each the open head of a pull request of its own on a server of its own: the
// record keys a run by its id, and several cases share their runs. LINUX-3358 (unit-tests-2 / test
// of testdata/check-runs-two-workflows.jsonl) passes from the pull request's run 149587544943, and
// from run 149586833002 of the hand-dispatched run-required-jobs.yaml once the repository's CI checks
// map names that workflow for the name. BET-2252 passes from run 149628693495 beside the later
// skipped run of a hand-dispatched workflow. INFRA-6274 has no result, the pull request's run having
// skipped the job, and passes from the dispatched run 150523306409 once the map names ci.yaml. The
// re-run of workflow run 48668129440, whose two attempts the record holds, passes select from
// 149598942422, and the partial re-run of suite 124668340223 passes superfans-scanners / test from
// 140785496313, beside its copy 140792091038. A head whose record holds the runs and nothing of
// their suites reads unread for read_failed in both.
func TestTheResultsReadAndTheSettlerGiveOneAnswer(t *testing.T) {
	t.Parallel()
	repos := map[string]bool{"acme/widgets": true, "acme/entries": true}
	twoWorkflows := checkRunsFixture(t, "check-runs-two-workflows.jsonl", 155)
	twoWorkflowRuns := append(workflowRunsFixture(t, "workflow-runs-two-workflows.jsonl", 3),
		workflowRunsFixture(t, "workflow-run-attempts-rerun.jsonl", 2)...)
	partial := checkRunsFixture(t, "check-runs-partial-rerun.jsonl", 314)
	for index, row := range []struct {
		name      string
		repo      string
		job       string
		runs      []map[string]any
		workflows []ciWorkflowRun
		// alone writes the runs' check_run deliveries alone and nothing of their suites
		// (deliverCIRunsAlone).
		alone         bool
		state, ciCase string
		result        string
	}{
		{name: "LINUX-3358 with no workflows entry", repo: "acme/widgets", job: "unit-tests-2 / test", runs: twoWorkflows, workflows: twoWorkflowRuns,
			state: model.CIStatePass, ciCase: "success", result: "ci-run:149587544943"},
		{name: "LINUX-3358 with run-required-jobs.yaml named", repo: "acme/entries", job: "unit-tests-2 / test", runs: twoWorkflows, workflows: twoWorkflowRuns,
			state: model.CIStatePass, ciCase: "success", result: "ci-run:149586833002"},
		{name: "BET-2252", repo: "acme/widgets", job: ciSkippedTasksJob, runs: skippedRunRuns(t), workflows: skippedRunWorkflows(t),
			state: model.CIStatePass, ciCase: "success", result: fmt.Sprintf("ci-run:%d", ciSkippedTasksPass)},
		{name: "INFRA-6274 with no workflows entry", repo: "acme/widgets", job: ciSkippedShareJob, runs: skippedUIRuns(t), workflows: skippedUIWorkflows(t),
			state: model.CIStateNoResult, ciCase: "skipped"},
		{name: "INFRA-6274 with ci.yaml named", repo: "acme/entries", job: ciSkippedShareJob, runs: skippedUIRuns(t), workflows: skippedUIWorkflows(t),
			state: model.CIStatePass, ciCase: "success", result: fmt.Sprintf("ci-run:%d", ciSkippedSharePass)},
		{name: "the re-run of workflow run 48668129440", repo: "acme/widgets", job: "select", runs: twoWorkflows, workflows: twoWorkflowRuns,
			state: model.CIStatePass, ciCase: "success", result: "ci-run:149598942422"},
		{name: "the partial re-run of suite 124668340223", repo: "acme/widgets", job: "superfans-scanners / test", runs: partial,
			workflows: workflowRunsFixture(t, "workflow-run-attempts-partial-rerun.jsonl", 2),
			state:     model.CIStatePass, ciCase: "success", result: "ci-run:140785496313"},
		{name: "a record that holds no suite's facts", repo: "acme/widgets", job: "unit-tests-2 / test", runs: twoWorkflows, alone: true,
			state: model.CIStateUnread, ciCase: ciCaseReadFailed},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			serving := resultsGitHubOptions(t, repos, nil, "main", func(string, string) (int, string) { return http.StatusOK, "diverged" })
			record := newCIRecordRig(t)
			serving.ciRecord = record
			handler, database, _, _ := newRegisteredTestServer(t, serving)
			project := "RESOA"
			if row.repo == "acme/entries" {
				project = "RESOE"
				storeCIChecksMapWith(t, database, "acme/entries", ciMapCommit, nil, nil, nil, map[string]string{
					"unit-tests-2 / test": ".github/workflows/run-required-jobs.yaml",
					ciSkippedShareJob:     ciDispatchedFile,
				})
			}
			issue := issueInRepository(t, handler, project, row.repo, row.name)
			uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				ciCheckBlock("c1", `negative_control="`+ciCheckNegativeControl+`" ci_check="`+row.job+`"`))
			head, number := fmt.Sprintf("%040x", index+1), 100+index
			writeHead(t, database, row.repo, number, head, "open", issue.Key)
			if row.alone {
				deliverCIRunsAlone(t, record, row.repo, head, row.runs)
			} else {
				deliverCIRuns(t, record, row.repo, head, row.runs, row.workflows...)
			}

			check := checkOf(t, readResults(t, handler, issue.Key), "c1")
			if check.CI == nil || check.CI.State != row.state || check.CI.Case != row.ciCase || check.CI.Result != row.result {
				t.Fatalf("the results read answers c1's ci %+v, want %s for %s from %q", check.CI, row.state, row.ciCase, row.result)
			}
			maps, err := cichecks.ReadHeads(t.Context(), database.Pool, []string{row.repo})
			if err != nil {
				t.Fatalf("read the CI checks map of %s: %v", row.repo, err)
			}
			block := check
			block.Results, block.CI, block.PassStands = nil, nil, displaymodel.CheckPassStands{}
			answers, err := checkStatesCIAt(t.Context(), cievents.StoreReader{Queryer: database.Pool}, cievents.DispatchChecks{},
				checkStateHead{repo: row.repo, sha: head, checks: []displaymodel.CheckBlock{block},
					pullRequests: []checkStatePullRequest{{number: number}}, ciMap: maps[row.repo]})
			if err != nil {
				t.Fatalf("the settler's read of %s at %s: %v", row.repo, head, err)
			}
			settled, held := answers["c1"]
			if !held || settled.ci == nil {
				t.Fatalf("the settler answers %+v, want c1's ci", answers)
			}
			result := ""
			if settled.result != nil {
				result = settled.result.ID
			}
			if settled.ci.State != check.CI.State || settled.ci.Case != check.CI.Case || settled.ci.Result != check.CI.Result || result != check.CI.Result {
				t.Fatalf("the settler answers c1's ci %+v with the result %q, want the results read's %s for %s from %q",
					*settled.ci, result, check.CI.State, check.CI.Case, check.CI.Result)
			}
		})
	}
}
