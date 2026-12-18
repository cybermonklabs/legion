// results_ci_skipped_test.go holds the results read to the skipped-run rule: among the runs of a
// check-run name by its CI App at a head, a run that concluded skipped ran nothing, so it never
// replaces a run of that name that concluded otherwise or has not completed, whatever their ids. Of
// the runs that did not skip, the highest id decides; where every run skipped, the check has no
// result. Two heads hold check runs GitHub listed: testdata/check-runs-skipped-run.jsonl, the 146
// runs of acme/bench at 6a8e1cf1, where test-tasks-root-and-lint passed
// in one workflow and a later workflow skipped it, and testdata/check-runs-skipped-dispatch-ui.jsonl,
// the 239 runs of cybermonklabs/legion at c2e092aa, where a hand-dispatched run passed
// dispatch-ui / dispatch-ui-share and failed lint / lint, and the pull request's later run skipped
// both.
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

// The runs of testdata/check-runs-skipped-dispatch-ui.jsonl: the hand-dispatched pass of the
// dispatch-ui job and fail of the lint job, each beside the pull request's later run that skipped
// it.
const (
	ciSkippedShareJob   = "dispatch-ui / dispatch-ui-share"
	ciSkippedSharePass  = 150523306409
	ciSkippedShareLater = 150523338205
	ciSkippedLintJob    = "lint / lint"
	ciSkippedLintFail   = 150523305360
)

// skippedRunRuns is the 146 check runs of testdata/check-runs-skipped-run.jsonl.
func skippedRunRuns(t *testing.T) []map[string]any {
	t.Helper()
	return checkRunsFixture(t, "check-runs-skipped-run.jsonl", 146)
}

// skippedUIRuns is the 239 check runs of testdata/check-runs-skipped-dispatch-ui.jsonl.
func skippedUIRuns(t *testing.T) []map[string]any {
	t.Helper()
	return checkRunsFixture(t, "check-runs-skipped-dispatch-ui.jsonl", 239)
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

// ciRunIDOf is the id of run, a check run a fixture decoded or completedRun built. encoding/json
// decodes a number into float64, which holds a check run's id exactly: GitHub's ids are far below
// 2^53.
func ciRunIDOf(run map[string]any) int64 {
	switch id := run["id"].(type) {
	case float64:
		return int64(id)
	case int64:
		return id
	}
	return 0
}

// skippedRow is one head of these tests: the check c1 at it, the runs GitHub lists there, and what
// c1 reads. A row with a run reads that run's verdict through the one result derived from it; a
// row with none reads no result for its case.
type skippedRow struct {
	name   string
	check  string
	runs   []map[string]any
	run    map[string]any
	state  string
	ciCase string
	pages  int
}

// readSkippedRows reads each row at a head of acme/widgets of its own, of an issue of its own.
func readSkippedRows(t *testing.T, project string, rows []skippedRow) {
	t.Helper()
	handler, database, fake := resultsGitHubCheckRuns(t)
	issueInRepository(t, handler, project, "acme/widgets", "Skipped runs")
	for index, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			key := issueOfProject(t, handler, project, row.name, row.check)
			head := fmt.Sprintf("%040x", index+1)
			writeHead(t, database, "acme/widgets", 100+index, head, "open", key)
			fake.set(head, row.runs...)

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

// TestASkippedRunNeverReplacesARunOfItsName: at 6a8e1cf1 of acme/bench,
// test-tasks-root-and-lint passes from run 149628693495 beside the later skipped 149633837049; at
// c2e092aa of cybermonklabs/legion, dispatch-ui / dispatch-ui-share passes from run 150523306409
// beside the later skipped 150523338205, and lint / lint fails from its run beside a later skipped
// one, each head read in the pages GitHub lists it in. A run that has not completed beside a later
// skipped run reads not_completed, and a pass listed before a later skipped run passes as one
// listed after it.
func TestASkippedRunNeverReplacesARunOfItsName(t *testing.T) {
	t.Parallel()
	tasks, ui := skippedRunRuns(t), skippedUIRuns(t)
	pass := completedRun(45, ciCheckRun, "success")
	readSkippedRows(t, "RESKN", []skippedRow{
		{name: "a pass beside a later skipped run of another workflow", check: skippedCheck(ciSkippedTasksJob), runs: tasks,
			run: ciFixtureRun(t, tasks, ciSkippedTasksPass), state: model.CIStatePass, pages: 2},
		{name: "a hand-dispatched pass beside the pull request's skipped run", check: skippedCheck(ciSkippedShareJob), runs: ui,
			run: ciFixtureRun(t, ui, ciSkippedSharePass), state: model.CIStatePass, pages: 3},
		{name: "a fail beside a later skipped run", check: skippedCheck(ciSkippedLintJob), runs: ui,
			run: ciFixtureRun(t, ui, ciSkippedLintFail), state: model.CIStateFail, pages: 3},
		{name: "a run not completed beside a later skipped run", check: skippedCheck(ciCheckRun),
			runs:  []map[string]any{pendingRun(43, ciCheckRun, "in_progress"), completedRun(44, ciCheckRun, "skipped")},
			state: model.CIStateNoResult, ciCase: ciCaseNotCompleted},
		{name: "a pass listed before a later skipped run", check: skippedCheck(ciCheckRun),
			runs: []map[string]any{pass, completedRun(46, ciCheckRun, "skipped")},
			run:  pass, state: model.CIStatePass},
	})
	for _, later := range []struct {
		runs      []map[string]any
		pass, run int64
	}{{tasks, ciSkippedTasksPass, ciSkippedTasksLater}, {ui, ciSkippedSharePass, ciSkippedShareLater}} {
		if run := ciFixtureRun(t, later.runs, later.run); run["conclusion"] != "skipped" || later.run < later.pass {
			t.Errorf("the fixture's run %d concluded %v, want a skipped run newer than the pass %d", later.run, run["conclusion"], later.pass)
		}
	}
}

// TestEverySkippedRunGivesNoResult: where every run of the check's name at the head skipped, the
// check has no result, for the case skipped, whichever of them GitHub lists first.
func TestEverySkippedRunGivesNoResult(t *testing.T) {
	t.Parallel()
	readSkippedRows(t, "RESKA", []skippedRow{
		{name: "two skipped runs", check: skippedCheck(ciCheckRun),
			runs:  []map[string]any{completedRun(51, ciCheckRun, "skipped"), completedRun(52, ciCheckRun, "skipped")},
			state: model.CIStateNoResult, ciCase: "skipped"},
		{name: "two skipped runs listed newest first", check: skippedCheck(ciCheckRun),
			runs:  []map[string]any{completedRun(54, ciCheckRun, "skipped"), completedRun(53, ciCheckRun, "skipped")},
			state: model.CIStateNoResult, ciCase: "skipped"},
	})
}

// TestAMappedNameTakesItsRunByTheSkippedRule: a check whose old name the CI checks map gives the
// fixtures' names in its place takes each mapped name's run by the same rule. Mapped to
// test-tasks-root-and-lint, it passes from run 149628693495 beside the later skipped run; mapped to
// dispatch-ui / dispatch-ui-share and lint / lint, it fails through the one result made of the
// pass and the fail beside their later skipped runs.
func TestAMappedNameTakesItsRunByTheSkippedRule(t *testing.T) {
	t.Parallel()
	handler, database, fake := resultsGitHubCheckRuns(t)
	issueInRepository(t, handler, "RESKM", "acme/widgets", "A mapped name's skipped run")
	const uiOldJob = "ui / ui"
	storeCIChecksMap(t, database, "acme/widgets", ciMapCommit, nil, nil, map[string][]string{
		ciMapOldJob: {ciSkippedTasksJob},
		uiOldJob:    {ciSkippedShareJob, ciSkippedLintJob},
	})
	for index, row := range []struct {
		name    string
		oldJob  string
		runs    []map[string]any
		verdict string
		ciCase  string
		result  string
	}{
		{"one mapped name", ciMapOldJob, skippedRunRuns(t), model.CIStatePass, "success", fmt.Sprintf("ci-run:%d", ciSkippedTasksPass)},
		{"two mapped names", uiOldJob, skippedUIRuns(t), model.CIStateFail, "failure", fmt.Sprintf("ci-run:%d+%d", ciSkippedSharePass, ciSkippedLintFail)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			key := issueOfProject(t, handler, "RESKM", row.name, skippedCheck(row.oldJob))
			head := fmt.Sprintf("%040x", index+1)
			writeHead(t, database, "acme/widgets", 100+index, head, "open", key)
			fake.set(head, row.runs...)

			check := checkOf(t, readResults(t, handler, key), "c1")
			if check.CI == nil || check.CI.Run != row.oldJob || check.CI.State != row.verdict || check.CI.Case != row.ciCase || check.CI.Result != row.result {
				t.Fatalf("c1's ci = %+v, want %s for %s through the result %s", check.CI, row.verdict, row.ciCase, row.result)
			}
			if len(check.Results) != 1 || check.Results[0].ID != row.result || check.Results[0].Verdict != row.verdict {
				t.Fatalf("c1 holds %+v, want the one result %s", check.Results, row.result)
			}
		})
	}
}
