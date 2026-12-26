package api

import (
	"encoding/json"
	"strings"
	"testing"
)

// The architect's merge guard (packages/daemon/internal/prompts/roles/architect.md:109) lets it
// merge a pull request no merger merges only if no issue's record names that pull request. This
// change served `pullRequest` and `pullRequests` on the issue as `json:"-"`, which left the guard
// naming keys no reader receives: vacuously true, so an architect merges where the text stops it.
//
// The guard now names `closeWait.pullRequests` and a `productionChecks` entry's `pullRequest`.
// This test fails if those stop being served, because a guard whose keys are absent reads exactly
// like a guard that passes.
func TestTheArchitectMergeGuardsKeysAreServedOnAnIssueRecord(t *testing.T) {
	t.Parallel()
	issue := Issue{
		CloseWait:        &CloseWaitView{PullRequests: []CloseWaitPullRequestView{{Repo: "acme/widgets", Number: 7}}},
		ProductionChecks: []CheckView{{Repo: "acme/widgets", PullRequest: 12}},
	}
	body, err := json.Marshal(issue)
	if err != nil {
		t.Fatal(err)
	}
	served := string(body)
	for _, want := range []string{
		`"closeWait"`, `"pullRequests"`, `"number":7`,
		`"productionChecks"`, `"pullRequest":12`, `"repo":"acme/widgets"`,
	} {
		if !strings.Contains(served, want) {
			t.Errorf("the issue record a reader receives does not carry %s, so the architect's merge guard names a key nobody is served: %s", want, served)
		}
	}
}

// The control for the test above: the keys the guard USED to name are gone, which is the defect
// that made it vacuous. Without this, the test above would pass just as well on the old record and
// prove nothing about why the guard was rewritten.
func TestAnIssueRecordNoLongerServesItsOwnPullRequestKeys(t *testing.T) {
	t.Parallel()
	number := 3
	issue := Issue{
		PullRequest:      &PullRequestView{Number: number},
		PullRequests:     []SetPullRequestView{{Number: number}},
		CloseWait:        &CloseWaitView{PullRequests: []CloseWaitPullRequestView{{Repo: "acme/widgets", Number: 7}}},
		ProductionChecks: []CheckView{{Repo: "acme/widgets", PullRequest: 12}},
	}
	body, err := json.Marshal(issue)
	if err != nil {
		t.Fatal(err)
	}
	served := string(body)
	// Set, and still absent from the answer: that is what this change does, and why the guard had
	// to be repointed rather than left.
	if strings.Contains(served, `"pullRequest":3`) || strings.Contains(served, `"pullRequests":[{"number":3`) {
		t.Errorf("the issue record still serves its own pull request keys; the merge guard's original wording would not have been vacuous: %s", served)
	}
	// And the guard's replacement keys survive the same marshal, so the test above is not passing
	// on an empty answer.
	if !strings.Contains(served, `"number":7`) || !strings.Contains(served, `"pullRequest":12`) {
		t.Errorf("the replacement keys are absent from the same record, so neither test proves what the guard reads: %s", served)
	}
}
