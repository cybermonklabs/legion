package contracts

import (
	"encoding/json"
	"os"
	"regexp"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire"
)

// TestTheContractsAndDispatchwireSpellTheProjectKeyAlike: ProjectKeyPattern and ProjectKeyRule are
// generated from packages/contracts, and dispatchwire holds the same rule for the Go readers of a
// key, so until one source writes both the two are held equal here, in pattern and in words, and
// ProjectKeyPattern takes an input of the shared key cases
// (packages/envoy/dispatchwire/testdata/cases/keys.json) as a project key exactly where its
// project_key column does.
func TestTheContractsAndDispatchwireSpellTheProjectKeyAlike(t *testing.T) {
	t.Parallel()
	if ProjectKeyPattern != dispatchwire.ProjectKeyPattern {
		t.Errorf("contracts.ProjectKeyPattern is %q, dispatchwire.ProjectKeyPattern %q: want one pattern", ProjectKeyPattern, dispatchwire.ProjectKeyPattern)
	}
	if ProjectKeyRule != dispatchwire.ProjectKeyRule {
		t.Errorf("contracts.ProjectKeyRule is %q, dispatchwire.ProjectKeyRule %q: want one wording", ProjectKeyRule, dispatchwire.ProjectKeyRule)
	}
	raw, err := os.ReadFile("../../dispatchwire/testdata/cases/keys.json")
	if err != nil {
		t.Fatalf("read the key cases: %v", err)
	}
	var cases []struct {
		Input      string `json:"input"`
		ProjectKey bool   `json:"project_key"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases) == 0 {
		t.Fatalf("read %d key cases: %v", len(cases), err)
	}
	pattern := regexp.MustCompile(ProjectKeyPattern)
	for _, c := range cases {
		if got := pattern.MatchString(c.Input); got != c.ProjectKey {
			t.Errorf("contracts.ProjectKeyPattern matches %q: %t, want project_key %t", c.Input, got, c.ProjectKey)
		}
	}
}
