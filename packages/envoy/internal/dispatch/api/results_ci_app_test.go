// results_ci_app_test.go holds the results read to the CI App rule: at each head, a check CI proves
// counts a run of its `ci_check` name only where the run's App is the one the head repository's CI
// checks map gives that name (cichecks.Map.AppOf): the App its `apps` names, else its `app_id`,
// else GitHub Actions, App 15368. A run of the same name by any other App proves nothing. Dispatch's
// CI record of each head holds the 143 check runs GitHub listed at af56a33c of cybermonklabs/legion
// (testdata/check-runs-two-apps.jsonl), 142 of GitHub Actions and CodeQL's of App 57789, with each
// suite of them completed and each GitHub Actions suite a pull request's run (deliverCIRuns).
package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const (
	ciOtherAppID   = 424242
	ciOtherAppSlug = "legion-review"
)

const (
	ciCodeQLRunID   = 142960497662
	ciCodeQLAppID   = 57789
	ciCodeQLAppSlug = "github-advanced-security"
)

func checkRunsFixture(t *testing.T, name string, count int) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read the check runs of %s: %v", name, err)
	}
	var runs []map[string]any
	for line := range bytes.Lines(data) {
		var run map[string]any
		if err := json.Unmarshal(line, &run); err != nil {
			t.Fatalf("decode the check run %q of %s: %v", line, name, err)
		}
		runs = append(runs, run)
	}
	if len(runs) != count {
		t.Fatalf("testdata/%s holds %d check runs, want the %d GitHub listed", name, len(runs), count)
	}
	return runs
}

func twoAppsRuns(t *testing.T, more ...map[string]any) []map[string]any {
	t.Helper()
	return append(checkRunsFixture(t, "check-runs-two-apps.jsonl", 143), more...)
}

func runOfApp(id int64, name, conclusion string, app int64, slug string) map[string]any {
	run := completedRun(id, name, conclusion)
	run["app"] = map[string]any{"id": app, "slug": slug}
	return run
}

// TestASameNamedRunOfAnotherAppProvesNoCICheck: at a head holding the 143 runs of af56a33c, a run
// named as the check's ci_check by another App than GitHub Actions proves nothing. With no run of
// that name by GitHub Actions there, the check reads absent, and the detail names the App whose
// run the read left out. A run of that name by GitHub Actions decides the check, though the other
// App's run of it is newer and failed. Each head is decided from the record, which holds every run
// there, and GitHub is asked for no CI.
func TestASameNamedRunOfAnotherAppProvesNoCICheck(t *testing.T) {
	t.Parallel()
	handler, database, rig, github := resultsGitHubCI(t)
	issueInRepository(t, handler, "RESAO", "acme/widgets", "Another App's run")
	for index, test := range []struct {
		name  string
		runs  []map[string]any
		state string
		run   int64
	}{
		{"only another App's run", twoAppsRuns(t, runOfApp(990002, ciCheckRun, "success", ciOtherAppID, ciOtherAppSlug)), model.CIStateNoResult, 0},
		{"GitHub Actions' run beside another App's newer one", twoAppsRuns(t,
			completedRun(990001, ciCheckRun, "success"), runOfApp(990003, ciCheckRun, "failure", ciOtherAppID, ciOtherAppSlug)), model.CIStatePass, 990001},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			key := issueOfProject(t, handler, "RESAO", test.name, ciCheckBlock("c1", ciCheckKept))
			head := fmt.Sprintf("%040x", index+1)
			writeHead(t, database, "acme/widgets", 100+index, head, "open", key)
			deliverCIRuns(t, rig, "acme/widgets", head, test.runs)

			check := checkOf(t, readResults(t, handler, key), "c1")
			if test.run == 0 {
				assertCI(t, check, ciCheckRun, test.state, ciCaseAbsent, ciUnconcludedLineOf("c1", ciCheckRun, ciCaseAbsent))
				if other := fmt.Sprintf("App %d (%s)", ciOtherAppID, ciOtherAppSlug); !strings.Contains(check.CI.Detail, other) {
					t.Errorf("c1's detail %q does not name %s, the App whose run of %s the read left out", check.CI.Detail, other, ciCheckRun)
				}
				if len(check.Results) != 0 || check.PassStands.Answer != model.PassStandsNo {
					t.Errorf("c1 holds %+v and pass_stands %+v, want no result and no pass", check.Results, check.PassStands)
				}
			} else {
				assertCI(t, check, ciCheckRun, test.state, "success", ciVerdictLineOf("c1", ciCheckRun, test.state, head))
				assertDerived(t, check, test.run, ciCheckRun, "success", test.state, head)
			}
			requireNoCIReadOfGitHub(t, github, "the read of "+head)
		})
	}
}

// TestALegacySameNamedRunOfAnotherAppProvesNoCICheck: the App rule holds on the listener's record
// that legacy mode reads. At a head holding the 143 runs of af56a33c, a run named as the check's
// ci_check by another App than GitHub Actions proves nothing. With no run of that name by GitHub
// Actions there, the check reads absent, and the detail names the App whose run the read left out.
// A run of that name by GitHub Actions decides the check, though the other App's run of it is newer
// and failed. Each head is read in the two pages GitHub lists its runs in.
func TestALegacySameNamedRunOfAnotherAppProvesNoCICheck(t *testing.T) {
	t.Parallel()
	handler, database, fake := resultsGitHubCheckRuns(t)
	issueInRepository(t, handler, "RESAO", "acme/widgets", "Another App's run")
	for index, test := range []struct {
		name  string
		runs  []map[string]any
		state string
		run   int64
	}{
		{"only another App's run", twoAppsRuns(t, runOfApp(990002, ciCheckRun, "success", ciOtherAppID, ciOtherAppSlug)), model.CIStateNoResult, 0},
		{"GitHub Actions' run beside another App's newer one", twoAppsRuns(t,
			completedRun(990001, ciCheckRun, "success"), runOfApp(990003, ciCheckRun, "failure", ciOtherAppID, ciOtherAppSlug)), model.CIStatePass, 990001},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			key := issueOfProject(t, handler, "RESAO", test.name, ciCheckBlock("c1", ciCheckKept))
			head := fmt.Sprintf("%040x", index+1)
			writeHead(t, database, "acme/widgets", 100+index, head, "open", key)
			fake.set(head, test.runs...)
			fake.deliver(t, 100+index, head)

			check := checkOf(t, readResults(t, handler, key), "c1")
			if test.run == 0 {
				assertCI(t, check, ciCheckRun, test.state, ciCaseAbsent, ciUnconcludedLineOf("c1", ciCheckRun, ciCaseAbsent))
				if other := fmt.Sprintf("App %d (%s)", ciOtherAppID, ciOtherAppSlug); !strings.Contains(check.CI.Detail, other) {
					t.Errorf("c1's detail %q does not name %s, the App whose run of %s the read left out", check.CI.Detail, other, ciCheckRun)
				}
				if len(check.Results) != 0 || check.PassStands.Answer != model.PassStandsNo {
					t.Errorf("c1 holds %+v and pass_stands %+v, want no result and no pass", check.Results, check.PassStands)
				}
			} else {
				assertCI(t, check, ciCheckRun, test.state, "success", ciVerdictLineOf("c1", ciCheckRun, test.state, head))
				assertDerived(t, check, test.run, ciCheckRun, "success", test.state, head)
			}
			if pages := fake.reads(head); pages != 2 {
				t.Errorf("the read asked for %d pages of %s's check runs, want the 2 GitHub lists them in", pages, head)
			}
		})
	}
}

// TestTheMapsAppIsTheCIAppOfItsRepository: a run counts for a name only where it is by the App
// the CI checks map in force for the head's repository gives that name. At a head holding the 143
// runs of af56a33c, a check naming CodeQL reads absent while the repository holds no map, naming
// App 57789, whose run the read left out. Once a map names App 57789 for CodeQL in apps, that
// App's run proves the check, with that App's slug as its actor, and the check naming go-test
// still counts GitHub Actions' run. A later map in force whose app_id names App 4242 makes 4242
// the CI App of every name its apps does not name: the check naming go-test is then decided by
// 4242's run, which failed, and the one naming CodeQL still by App 57789's.
func TestTheMapsAppIsTheCIAppOfItsRepository(t *testing.T) {
	t.Parallel()
	handler, database, rig, _ := resultsGitHubCI(t)
	issue := issueInRepository(t, handler, "RESAM", "acme/widgets", "The map's App")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciCheckBlock("c1", ciCheckKept)+"\n"+
		ciCheckBlock("q1", `negative_control="`+ciCheckNegativeControl+`" ci_check="CodeQL"`))
	writeHead(t, database, "acme/widgets", 7, headCommit, "open", issue.Key)
	const ciAppID, ciAppSlug = 4242, "acme-ci"
	deliverCIRuns(t, rig, "acme/widgets", headCommit, twoAppsRuns(t, completedRun(990001, ciCheckRun, "success"), runOfApp(990002, ciCheckRun, "failure", ciAppID, ciAppSlug)))

	read := readResults(t, handler, issue.Key)
	codeQL := checkOf(t, read, "q1")
	assertCI(t, codeQL, "CodeQL", model.CIStateNoResult, ciCaseAbsent, ciUnconcludedLineOf("q1", "CodeQL", ciCaseAbsent))
	if app := fmt.Sprintf("App %d (%s)", ciCodeQLAppID, ciCodeQLAppSlug); !strings.Contains(codeQL.CI.Detail, app) {
		t.Errorf("with no map, q1's detail %q does not name %s, the App whose CodeQL run the read left out", codeQL.CI.Detail, app)
	}
	assertDerived(t, checkOf(t, read, "c1"), 990001, ciCheckRun, "success", model.CIStatePass, headCommit)

	storeCIChecksMap(t, database, "acme/widgets", "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1", nil, map[string]int64{"CodeQL": ciCodeQLAppID}, nil)
	read = readResults(t, handler, issue.Key)
	assertAppsResult(t, checkOf(t, read, "q1"), ciCodeQLRunID, "CodeQL", model.CIStatePass, ciCodeQLAppSlug)
	assertDerived(t, checkOf(t, read, "c1"), 990001, ciCheckRun, "success", model.CIStatePass, headCommit)

	storeCIChecksMap(t, database, "acme/widgets", "a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2", new(int64(ciAppID)), map[string]int64{"CodeQL": ciCodeQLAppID}, nil)
	read = readResults(t, handler, issue.Key)
	assertAppsResult(t, checkOf(t, read, "q1"), ciCodeQLRunID, "CodeQL", model.CIStatePass, ciCodeQLAppSlug)
	assertAppsResult(t, checkOf(t, read, "c1"), 990002, ciCheckRun, model.CIStateFail, ciAppSlug)
}

func assertAppsResult(t *testing.T, check displaymodel.CheckBlock, id int64, run, state, slug string) {
	t.Helper()
	want := fmt.Sprintf("ci-run:%d", id)
	if check.CI == nil || check.CI.State != state || check.CI.Result != want {
		t.Fatalf("check %s's ci = %+v, want %s from the result %s", check.BlockID, check.CI, state, want)
	}
	if len(check.Results) != 1 {
		t.Fatalf("check %s holds %+v, want the one result derived from run %d", check.BlockID, check.Results, id)
	}
	result := check.Results[0]
	if result.ID != want || result.Run != run || result.Verdict != state || result.CommitSHA != headCommit ||
		result.Actor.Kind != ciResultActorKind || result.Actor.ID != slug {
		t.Fatalf("check %s's derived result = %+v, want %s, run %s's %s at %s by the App %s", check.BlockID, result, want, run, state, headCommit, slug)
	}
}
