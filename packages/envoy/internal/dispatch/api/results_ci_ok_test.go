// results_ci_ok_test.go holds the results read to the end of ci-ok's evidence
// (contracts.CIOKEvidenceEnd): from that instant a ci-ok check run proves no check, since a check
// names the job or the test target that proves it and ci-ok, which judges every job of its run,
// names neither. So a ci-ok check run that started at or after it derives no result for a check CI
// proves, one that started before it derives as before, and the newest of those decides at a head
// whatever later ci-ok runs the head holds.
package api

import (
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ciOKHead is the head of pull request #70 of acme/widgets, the one open head of the issue these
// tests read, when the row at index is read: each row moves #70 to a head of its own, since
// Dispatch's CI record of a head keeps every run delivered there.
func ciOKHead(index int) string {
	return fmt.Sprintf("c0%038x", index)
}

// ciOKRunStarted is a check run named name that GitHub Actions started at started and concluded
// with conclusion ten minutes later, with no output, as its own jobs carry, in a check suite of
// its own (completedRun).
func ciOKRunStarted(id int64, name, conclusion string, started time.Time) map[string]any {
	run := completedRun(id, name, conclusion)
	run["started_at"] = started.Format(time.RFC3339)
	run["completed_at"] = started.Add(10 * time.Minute).Format(time.RFC3339)
	return run
}

// ciOKServed is a server reading Dispatch's CI record (resultsGitHubOfHeads), its database, the CI
// that writes that record, and an issue of acme/widgets, whose pull request #70 the test opens at
// each row's head (ciOKHead).
func ciOKServed(t *testing.T) (*server, *store.Store, *ciEachHeadGitHub, string) {
	t.Helper()
	github := newCIEachHeadGitHub()
	handler, database, served := resultsGitHubOfHeads(t, map[string]bool{"acme/widgets": true}, github)
	issue := issueInRepository(t, handler, "CIOK", "acme/widgets", "A check CI proves after ci-ok's evidence ends")
	return served, database, github, issue.Key
}

// ciOKCheckOf is c1, a before_merge check of issue that CI proves from the run ciCheck names.
func ciOKCheckOf(issue, ciCheck string) displaymodel.CheckBlock {
	return displaymodel.CheckBlock{BlockID: "c1", IssueKey: issue, ArtifactID: "verification", Text: "The server builds at the head.",
		When: docs.CheckWhenBeforeMerge, NegativeControl: "Break the build.", CICheck: ciCheck, Version: 1, Results: []displaymodel.CheckResult{}}
}

// ciOKDerived is check as a route's results read derives it at the issue's heads
// (deriveCIResults): its `ci` member and the results the read added to it. A Verification document
// cannot take a new check naming ci-ok any more (docs' ciCheckRuleCIOK), so the check is built here
// as one a document written before that refusal holds.
func ciOKDerived(t *testing.T, served *server, issue string, check displaymodel.CheckBlock) displaymodel.CheckBlock {
	t.Helper()
	checks := []displaymodel.CheckBlock{check}
	reader := newComparisonReader(t.Context(), served, noCommitNamed, map[string]repositoryAnswer{})
	reader.learn(t.Context(), checks)
	if _, err := served.deriveCIResults(t.Context(), reader, issue, checks, nil); err != nil {
		t.Fatalf("derive the CI results of %s: %v", issue, err)
	}
	if checks[0].CI == nil {
		t.Fatalf("the read derived no ci member for %s's check naming %q", issue, check.CICheck)
	}
	return checks[0]
}

// ciOKWants fails the test unless derived's `ci` member is state for ciCase at head and its
// results hold one derived result of verdict there, from the run of id runID, or none where
// verdict is "".
func ciOKWants(t *testing.T, what string, derived displaymodel.CheckBlock, head, state, ciCase, verdict string, runID int64) {
	t.Helper()
	ci := derived.CI
	if ci.State != state || ci.Case != ciCase || ci.Commit != head {
		t.Fatalf("%s: ci is %s for %q at %s (%s), want %s for %q at %s", what, ci.State, ci.Case, ci.Commit, ci.Detail, state, ciCase, head)
	}
	switch {
	case verdict == "" && len(derived.Results) != 0:
		t.Fatalf("%s: the read derived %+v, want no result", what, derived.Results)
	case verdict != "" && (len(derived.Results) != 1 || derived.Results[0].Verdict != verdict || derived.Results[0].CommitSHA != head ||
		derived.Results[0].ID != ciResultIDPrefix+strconv.FormatInt(runID, 10)):
		t.Fatalf("%s: the read derived %+v, want one result of %s at %s from run %d", what, derived.Results, verdict, head, runID)
	}
}

// From the end of ci-ok's evidence on, a ci-ok check run proves nothing: one that started at the
// end or after it derives no result, the case absent, whatever its conclusion, and so do a run of
// another name ci-ok's job posts its verdict under and a run GitHub gives no start. One that
// started before the end derives as before, a pass or a fail, even where it completed after the
// end: GitHub's started_at is when the run began, and a check run carries no created_at. Where the
// head holds both, the newest run from before the end decides, though a later run of the name has
// the higher id: the plain ci-ok a pull request's run posts at a head it tested before keeps that
// pass standing. Another job's run after the end derives as before. Each row is read at a head of
// its own, to which it moves #70, since Dispatch's CI record of a head keeps every run delivered
// there. Each run is GitHub Actions', alone in a suite of its own, which the record of the row's
// head holds whole: the run's check_run delivery, a pull_request workflow run whose attempt
// started before the run, and the suite's completion (github.deliver), so the selection holds the
// facts it needs of each suite at the open pull request's current head.
func TestACIOKRunFromTheEvidenceEndOnDerivesNoResult(t *testing.T) {
	t.Parallel()
	served, database, github, issue := ciOKServed(t)
	end := contracts.CIOKEvidenceEnd
	noStart := ciOKRunStarted(108, "ci-ok", "success", end.Add(-time.Hour))
	delete(noStart, "started_at")
	for index, row := range []struct {
		name                   string
		ciCheck                string
		runs                   []map[string]any
		state, ciCase, verdict string
		runID                  int64
	}{
		{name: "a ci-ok success that started an hour after the end", ciCheck: "ci-ok",
			runs:  []map[string]any{ciOKRunStarted(101, "ci-ok", "success", end.Add(time.Hour))},
			state: model.CIStateNoResult, ciCase: ciCaseAbsent},
		{name: "a ci-ok success that started at the end", ciCheck: "ci-ok",
			runs:  []map[string]any{ciOKRunStarted(102, "ci-ok", "success", end)},
			state: model.CIStateNoResult, ciCase: ciCaseAbsent},
		{name: "a ci-ok failure that started after the end", ciCheck: "ci-ok",
			runs:  []map[string]any{ciOKRunStarted(103, "ci-ok", "failure", end.Add(time.Minute))},
			state: model.CIStateNoResult, ciCase: ciCaseAbsent},
		{name: "a run of another name of ci-ok's after the end", ciCheck: "ci-ok (run 7 tests this head)",
			runs:  []map[string]any{ciOKRunStarted(104, "ci-ok (run 7 tests this head)", "success", end.Add(time.Hour))},
			state: model.CIStateNoResult, ciCase: ciCaseAbsent},
		{name: "a ci-ok success GitHub gives no start", ciCheck: "ci-ok", runs: []map[string]any{noStart},
			state: model.CIStateNoResult, ciCase: ciCaseAbsent},
		{name: "a ci-ok success that started a second before the end and completed after it", ciCheck: "ci-ok",
			runs:  []map[string]any{ciOKRunStarted(105, "ci-ok", "success", end.Add(-time.Second))},
			state: model.CIStatePass, ciCase: "success", verdict: model.CIStatePass, runID: 105},
		{name: "a ci-ok failure that started before the end", ciCheck: "ci-ok",
			runs:  []map[string]any{ciOKRunStarted(106, "ci-ok", "failure", end.Add(-time.Hour))},
			state: model.CIStateFail, ciCase: "failure", verdict: model.CIStateFail, runID: 106},
		{name: "a pass from before the end beside a later plain run", ciCheck: "ci-ok",
			runs: []map[string]any{
				ciOKRunStarted(110, "ci-ok", "success", end.Add(-time.Hour)),
				ciOKRunStarted(111, "ci-ok", "success", end.Add(time.Hour)),
			},
			state: model.CIStatePass, ciCase: "success", verdict: model.CIStatePass, runID: 110},
		{name: "the later plain run listed first", ciCheck: "ci-ok",
			runs: []map[string]any{
				ciOKRunStarted(113, "ci-ok", "failure", end.Add(time.Hour)),
				ciOKRunStarted(112, "ci-ok", "success", end.Add(-time.Hour)),
			},
			state: model.CIStatePass, ciCase: "success", verdict: model.CIStatePass, runID: 112},
		{name: "a fail from before the end beside a later pass", ciCheck: "ci-ok",
			runs: []map[string]any{
				ciOKRunStarted(114, "ci-ok", "failure", end.Add(-time.Hour)),
				ciOKRunStarted(115, "ci-ok", "success", end.Add(time.Hour)),
			},
			state: model.CIStateFail, ciCase: "failure", verdict: model.CIStateFail, runID: 114},
		{name: "the newer of two runs from before the end", ciCheck: "ci-ok",
			runs: []map[string]any{
				ciOKRunStarted(116, "ci-ok", "failure", end.Add(-2*time.Hour)),
				ciOKRunStarted(117, "ci-ok", "success", end.Add(-time.Hour)),
				ciOKRunStarted(118, "ci-ok", "failure", end.Add(time.Hour)),
			},
			state: model.CIStatePass, ciCase: "success", verdict: model.CIStatePass, runID: 117},
		{name: "two runs after the end", ciCheck: "ci-ok",
			runs: []map[string]any{
				ciOKRunStarted(119, "ci-ok", "success", end.Add(time.Hour)),
				ciOKRunStarted(120, "ci-ok", "success", end.Add(2*time.Hour)),
			},
			state: model.CIStateNoResult, ciCase: ciCaseAbsent},
		{name: "another job's success after the end", ciCheck: "go-checks",
			runs:  []map[string]any{ciOKRunStarted(107, "go-checks", "success", end.Add(time.Hour))},
			state: model.CIStatePass, ciCase: "success", verdict: model.CIStatePass, runID: 107},
	} {
		head := ciOKHead(index)
		writeHead(t, database, "acme/widgets", 70, head, "open", issue)
		github.deliver(t, "acme/widgets", head, row.runs...)
		ciOKWants(t, row.name, ciOKDerived(t, served, issue, ciOKCheckOf(issue, row.ciCheck)), head, row.state, row.ciCase, row.verdict, row.runID)
	}
}
