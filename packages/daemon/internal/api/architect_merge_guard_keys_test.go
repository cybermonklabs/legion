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
		Check:            &CheckView{Repo: "acme/widgets", PullRequest: 5},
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
		`"check"`, `"pullRequest":5`,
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
	// Decode and read the TOP-LEVEL keys. A substring match cannot do this job, in either
	// direction: `"pullRequest":3` never appears, because the marshal writes the key's object
	// (`"pullRequest":{"repo":"","number":3,...}`), so an earlier version could not fail and
	// restoring both tags left it green; and `"pullRequests":[` DOES appear on a correct record,
	// nested under `closeWait`, so the obvious repair would fail on the answer it should accept. A
	// guard's self-check that cannot fail is worth less than none, because it reads as cover.
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"pullRequest", "pullRequests"} {
		if raw, served := top[gone]; served {
			t.Errorf("the issue record still serves its own %q (%s); the merge guard's original wording would not have been vacuous", gone, raw)
		}
	}
	served := string(body)
	// And the guard's replacement keys survive the same marshal, so the test above is not passing
	// on an empty answer.
	if !strings.Contains(served, `"number":7`) || !strings.Contains(served, `"pullRequest":12`) {
		t.Errorf("the replacement keys are absent from the same record, so neither test proves what the guard reads: %s", served)
	}
}
