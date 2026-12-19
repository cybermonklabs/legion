// results_ci_skipped_test.go holds the results read to the skipped-run rule and to the runs that
// count: among the runs of a check-run name by its CI App at a head, a run that concluded skipped
// ran nothing, so it never replaces a run of that name that concluded otherwise or has not
// completed, whatever their ids, and where every run skipped, the check has no result. A run of a
// suite whose workflow event GitHub does not count for the pull request, such as
// workflow_dispatch, decides nothing unless the repository's CI checks map names its workflow for
// the name. Two heads hold the check runs GitHub listed, with the listener's record of the
// workflow runs GitHub listed there: testdata/check-runs-skipped-run.jsonl, the 146 runs of
// acme/bench at 6a8e1cf1, where test-tasks-root-and-lint passed in the pull request's run of
// ci.yml and a later hand-dispatched run of ci-by-hand.yml skipped it, and
// testdata/check-runs-dispatched-pass.jsonl, the 239 runs of cybermonklabs/legion at c2e092aa,
// where a hand-dispatched run of ci.yaml passed dispatch-ui / dispatch-ui-share and failed
// lint / lint, and the pull request's later run of the same file skipped both.
package api

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The runs of testdata/check-runs-skipped-run.jsonl: the pass of test-tasks-root-and-lint and the
// later run that skipped it.
const (
	ciSkippedTasksJob   = "test-tasks-root-and-lint"
	ciSkippedTasksPass  = 149628693495
	ciSkippedTasksLater = 149633837049
)

// The runs of testdata/check-runs-dispatched-pass.jsonl: the hand-dispatched pass of the
// dispatch-ui job and fail of the lint job, each beside the pull request's later run that skipped
// it, all of .github/workflows/ci.yaml.
const (
	ciSkippedShareJob   = "dispatch-ui / dispatch-ui-share"
	ciSkippedSharePass  = 150523306409
	ciSkippedShareLater = 150523338205
	ciSkippedLintJob    = "lint / lint"
	ciSkippedLintFail   = 150523305360
	ciDispatchedFile    = ".github/workflows/ci.yaml"
)

// skippedRunRuns is the 146 check runs of testdata/check-runs-skipped-run.jsonl.
func skippedRunRuns(t *testing.T) []map[string]any {
	t.Helper()
	return checkRunsFixture(t, "check-runs-skipped-run.jsonl", 146)
}

// skippedRunWorkflows is the 5 workflow runs GitHub listed at the head of
// testdata/check-runs-skipped-run.jsonl.
func skippedRunWorkflows(t *testing.T) []ciWorkflowRun {
	t.Helper()
	return workflowRunsFixture(t, "workflow-runs-skipped-run.jsonl", 5)
}

// skippedUIRuns is the 239 check runs of testdata/check-runs-dispatched-pass.jsonl.
func skippedUIRuns(t *testing.T) []map[string]any {
	t.Helper()
	return checkRunsFixture(t, "check-runs-dispatched-pass.jsonl", 239)
}

// skippedUIWorkflows is the 5 workflow runs GitHub listed at the head of
// testdata/check-runs-dispatched-pass.jsonl.
func skippedUIWorkflows(t *testing.T) []ciWorkflowRun {
	t.Helper()
	return workflowRunsFixture(t, "workflow-runs-dispatched-pass.jsonl", 5)
}

// ciFixtureRun is the run of runs whose id is id.
func ciFixtureRun(t *testing.T, runs []map[string]any, id int64) map[string]any {
	t.Helper()
	for _, run := range runs {
		if ciRunIDOf(run) == id {
			return run
		}
	}
	t.Fatalf("the fixture holds no check run %d", id)
	return nil
}

// ciRunIDOf is the id of run, a check run a fixture decoded or completedRun built (ciNumberOf).
func ciRunIDOf(run map[string]any) int64 {
	return ciNumberOf(run["id"])
}

// skippedRow is one head of these tests: the check c1 at it, the runs GitHub lists there, the
// workflow runs the listener's record folded for their suites (deliverCIRuns: each other suite a
// pull request's run), and what c1 reads. A row with a run reads that run's verdict through the one
// result derived from it; a row with none reads no result for its case.
type skippedRow struct {
	name      string
	check     string
	runs      []map[string]any
	workflows []ciWorkflowRun
	run       map[string]any
	state     string
	ciCase    string
	pages     int
}

// readSkippedRows reads each row at a head of acme/widgets of its own, of an issue of its own, the
// open head of its pull request, whose record holds the row's runs and workflow runs. workflows,
// where it is not nil, is the `workflows` member of the CI checks map of acme/widgets.
func readSkippedRows(t *testing.T, project string, workflows map[string]string, rows []skippedRow) {
	t.Helper()
	handler, database, fake := resultsGitHubCheckRuns(t)
	issueInRepository(t, handler, project, "acme/widgets", "Skipped runs")
	if workflows != nil {
		storeCIChecksMapWith(t, database, "acme/widgets", ciMapCommit, nil, nil, nil, workflows)
	}
	for index, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			key := issueOfProject(t, handler, project, row.name, row.check)
			head := fmt.Sprintf("%040x", index+1)
			writeHead(t, database, "acme/widgets", 100+index, head, "open", key)
			fake.set(head, row.runs...)
			deliverCIRuns(t, fake.record, "acme/widgets", 100+index, head, row.runs, row.workflows...)

			check := checkOf(t, readResults(t, handler, key), "c1")
			if row.run == nil {
				if check.CI == nil || check.CI.State != row.state || check.CI.Case != row.ciCase || check.CI.Result != "" {
					t.Fatalf("c1's ci = %+v, want %s for %s and no result", check.CI, row.state, row.ciCase)
				}
				if len(check.Results) != 0 || check.PassStands.Answer != model.PassStandsNo {
					t.Fatalf("c1 holds %+v and pass_stands %+v, want no result and no pass", check.Results, check.PassStands)
				}
			} else {
				assertFixtureDerived(t, check, row.state, head, row.run)
			}
			if row.pages != 0 {
				if pages := fake.reads(head); pages != row.pages {
					t.Errorf("the read asked for %d pages of %s's check runs, want the %d GitHub lists them in", pages, head, row.pages)
				}
			}
		})
	}
}

// assertFixtureDerived asserts that check, c1, reads verdict at sha from run, a check run of a
// fixture by GitHub Actions: its ci names the one result derived from run, which names run's own
// name, conclusion, URL and completion.
func assertFixtureDerived(t *testing.T, check displaymodel.CheckBlock, verdict, sha string, run map[string]any) {
	t.Helper()
	id := ciRunIDOf(run)
	name, _ := run["name"].(string)
	conclusion, _ := run["conclusion"].(string)
	url, _ := run["html_url"].(string)
	completed, _ := run["completed_at"].(string)
	want := fmt.Sprintf("ci-run:%d", id)
	if check.CI == nil || check.CI.State != verdict || check.CI.Case != conclusion || check.CI.Result != want || check.CI.Commit != sha {
		t.Fatalf("c1's ci = %+v, want %s for %s at %s from the result %s", check.CI, verdict, conclusion, sha, want)
	}
	if len(check.Results) != 1 {
		t.Fatalf("c1 holds %+v, want the one result %s", check.Results, want)
	}
	result := check.Results[0]
	completedAt, err := time.Parse(time.RFC3339, completed)
	if err != nil {
		t.Fatalf("the fixture's run %s completed at %q: %v", want, completed, err)
	}
	if result.ID != want || result.Run != name || result.Verdict != verdict || result.CommitSHA != sha ||
		result.Actor.Kind != ciResultActorKind || result.Actor.ID != "github-actions" || !result.CreatedAt.Equal(completedAt) {
		t.Fatalf("c1's derived result = %+v, want %s, %s's %s at %s by github-actions, completed %s", result, want, name, verdict, sha, completed)
	}
	if observed := "conclusion: " + conclusion + "\n" + url; result.Observed != observed {
		t.Fatalf("c1's derived result observed %q, want %q", result.Observed, observed)
	}
	wantStands := model.PassStandsNo
	if verdict == model.CIStatePass {
		wantStands = model.PassStandsYes
	}
	if check.PassStands.Answer != wantStands {
		t.Fatalf("c1 pass_stands = %+v, want %s", check.PassStands, wantStands)
	}
}

// skippedCheck is c1, a check CI proves whose ci_check names job.
func skippedCheck(job string) string {
	return ciCheckBlock("c1", `negative_control="`+ciCheckNegativeControl+`" ci_check="`+job+`"`)
}

// TestASkippedRunNeverReplacesARunOfItsName: at 6a8e1cf1 of acme/bench, test-tasks-root-and-lint
// passes from run 149628693495 of the pull request's run beside the later skipped 149633837049 of
// a hand-dispatched one, read in the 2 pages GitHub lists the head in. A run that has not completed
// beside a later skipped run reads not_completed, and a pass listed before a later skipped run
// passes as one listed after it.
func TestASkippedRunNeverReplacesARunOfItsName(t *testing.T) {
	t.Parallel()
	tasks := skippedRunRuns(t)
	pass := completedRun(45, ciCheckRun, "success")
	readSkippedRows(t, "RESKN", nil, []skippedRow{
		{name: "a pass beside a later skipped run of another workflow", check: skippedCheck(ciSkippedTasksJob), runs: tasks,
			workflows: skippedRunWorkflows(t), run: ciFixtureRun(t, tasks, ciSkippedTasksPass), state: model.CIStatePass, pages: 2},
		{name: "a run not completed beside a later skipped run", check: skippedCheck(ciCheckRun),
			runs:  []map[string]any{pendingRun(43, ciCheckRun, "in_progress"), completedRun(44, ciCheckRun, "skipped")},
			state: model.CIStateNoResult, ciCase: ciCaseNotCompleted},
		{name: "a pass listed before a later skipped run", check: skippedCheck(ciCheckRun),
			runs: []map[string]any{pass, completedRun(46, ciCheckRun, "skipped")},
			run:  pass, state: model.CIStatePass},
	})
	if run := ciFixtureRun(t, tasks, ciSkippedTasksLater); run["conclusion"] != "skipped" || ciSkippedTasksLater < ciSkippedTasksPass {
		t.Errorf("the fixture's run %d concluded %v, want a skipped run newer than the pass %d", ciSkippedTasksLater, run["conclusion"], ciSkippedTasksPass)
	}
}

// TestAHandDispatchedRunDecidesOnlyThroughAWorkflowsEntry: at c2e092aa of cybermonklabs/legion, the
// passes of dispatch-ui / dispatch-ui-share and the fail of lint / lint are runs of a
// workflow_dispatch suite of ci.yaml, which GitHub does not count for the pull request, and the
// pull request's later run of ci.yaml skipped both jobs: with no `workflows` entry, each check has
// no result, for the skipped run, though the record holds the dispatched pass. Once the CI checks
// map names ci.yaml for both names, every run of that file counts, the skipped ones count for
// nothing, and the dispatched runs decide: dispatch-ui / dispatch-ui-share passes and lint / lint
// fails. Each head is read in the 3 pages GitHub lists it in.
func TestAHandDispatchedRunDecidesOnlyThroughAWorkflowsEntry(t *testing.T) {
	t.Parallel()
	ui, workflows := skippedUIRuns(t), skippedUIWorkflows(t)
	readSkippedRows(t, "RESKD", nil, []skippedRow{
		{name: "a hand-dispatched pass beside the pull request's skipped run", check: skippedCheck(ciSkippedShareJob), runs: ui,
			workflows: workflows, state: model.CIStateNoResult, ciCase: "skipped", pages: 3},
		{name: "a hand-dispatched fail beside the pull request's skipped run", check: skippedCheck(ciSkippedLintJob), runs: ui,
			workflows: workflows, state: model.CIStateNoResult, ciCase: "skipped", pages: 3},
	})
	readSkippedRows(t, "RESKE", map[string]string{ciSkippedShareJob: ciDispatchedFile, ciSkippedLintJob: ciDispatchedFile}, []skippedRow{
		{name: "the named workflow's dispatched pass", check: skippedCheck(ciSkippedShareJob), runs: ui,
			workflows: workflows, run: ciFixtureRun(t, ui, ciSkippedSharePass), state: model.CIStatePass, pages: 3},
		{name: "the named workflow's dispatched fail", check: skippedCheck(ciSkippedLintJob), runs: ui,
			workflows: workflows, run: ciFixtureRun(t, ui, ciSkippedLintFail), state: model.CIStateFail, pages: 3},
	})
	if run := ciFixtureRun(t, ui, ciSkippedShareLater); run["conclusion"] != "skipped" || ciSkippedShareLater < ciSkippedSharePass {
		t.Errorf("the fixture's run %d concluded %v, want a skipped run newer than the pass %d", ciSkippedShareLater, run["conclusion"], ciSkippedSharePass)
	}
}

// TestEverySkippedRunGivesNoResult: where every run of the check's name at the head skipped, the
// check has no result, for the case skipped, whichever of them GitHub lists first.
func TestEverySkippedRunGivesNoResult(t *testing.T) {
	t.Parallel()
	readSkippedRows(t, "RESKA", nil, []skippedRow{
		{name: "two skipped runs", check: skippedCheck(ciCheckRun),
			runs:  []map[string]any{completedRun(51, ciCheckRun, "skipped"), completedRun(52, ciCheckRun, "skipped")},
			state: model.CIStateNoResult, ciCase: "skipped"},
		{name: "two skipped runs listed newest first", check: skippedCheck(ciCheckRun),
			runs:  []map[string]any{completedRun(54, ciCheckRun, "skipped"), completedRun(53, ciCheckRun, "skipped")},
			state: model.CIStateNoResult, ciCase: "skipped"},
	})
}

// TestAMappedNameTakesItsRunByTheSkippedRule: a check whose old name the CI checks map gives the
// fixtures' names in its place takes each mapped name's run by the same rules. Mapped to
// test-tasks-root-and-lint, it passes from run 149628693495 beside the later skipped run. Mapped to
// dispatch-ui / dispatch-ui-share and lint / lint, it has no result while their only runs that count
// are skipped, and once the map names ci.yaml for both, it fails through the one result made of the
// dispatched pass and fail.
func TestAMappedNameTakesItsRunByTheSkippedRule(t *testing.T) {
	t.Parallel()
	const uiOldJob = "ui / ui"
	for _, config := range []struct {
		name      string
		workflows map[string]string
		ui        struct{ verdict, ciCase, result string }
	}{
		{name: "no workflows entry", ui: struct{ verdict, ciCase, result string }{model.CIStateNoResult, "skipped", ""}},
		{name: "ci.yaml named for both", workflows: map[string]string{ciSkippedShareJob: ciDispatchedFile, ciSkippedLintJob: ciDispatchedFile},
			ui: struct{ verdict, ciCase, result string }{model.CIStateFail, "failure", fmt.Sprintf("ci-run:%d+%d", ciSkippedSharePass, ciSkippedLintFail)}},
	} {
		t.Run(config.name, func(t *testing.T) {
			t.Parallel()
			handler, database, fake := resultsGitHubCheckRuns(t)
			issueInRepository(t, handler, "RESKM", "acme/widgets", "A mapped name's skipped run")
			storeCIChecksMapWith(t, database, "acme/widgets", ciMapCommit, nil, nil, map[string][]string{
				ciMapOldJob: {ciSkippedTasksJob},
				uiOldJob:    {ciSkippedShareJob, ciSkippedLintJob},
			}, config.workflows)
			for index, row := range []struct {
				name                    string
				oldJob                  string
				runs                    []map[string]any
				workflows               []ciWorkflowRun
				verdict, ciCase, result string
			}{
				{"one mapped name", ciMapOldJob, skippedRunRuns(t), skippedRunWorkflows(t), model.CIStatePass, "success", fmt.Sprintf("ci-run:%d", ciSkippedTasksPass)},
				{"two mapped names", uiOldJob, skippedUIRuns(t), skippedUIWorkflows(t), config.ui.verdict, config.ui.ciCase, config.ui.result},
			} {
				t.Run(row.name, func(t *testing.T) {
					t.Parallel()
					key := issueOfProject(t, handler, "RESKM", row.name, skippedCheck(row.oldJob))
					head := fmt.Sprintf("%040x", index+1)
					writeHead(t, database, "acme/widgets", 100+index, head, "open", key)
					fake.set(head, row.runs...)
					deliverCIRuns(t, fake.record, "acme/widgets", 100+index, head, row.runs, row.workflows...)

					check := checkOf(t, readResults(t, handler, key), "c1")
					if check.CI == nil || check.CI.Run != row.oldJob || check.CI.State != row.verdict || check.CI.Case != row.ciCase || check.CI.Result != row.result {
						t.Fatalf("c1's ci = %+v, want %s for %s through the result %q", check.CI, row.verdict, row.ciCase, row.result)
					}
					if row.result == "" {
						if len(check.Results) != 0 {
							t.Fatalf("c1 holds %+v, want no result", check.Results)
						}
						return
					}
					if len(check.Results) != 1 || check.Results[0].ID != row.result || check.Results[0].Verdict != row.verdict {
						t.Fatalf("c1 holds %+v, want the one result %s", check.Results, row.result)
					}
				})
			}
		})
	}
}
