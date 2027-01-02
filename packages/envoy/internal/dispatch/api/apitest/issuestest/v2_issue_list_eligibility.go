//go:build testhooks

package issuestest

import (
	"encoding/json"
	"testing"
)

func RequireNoIssueEligibility(t *testing.T, what string, issue map[string]json.RawMessage) {
	t.Helper()
	if issue["key"] == nil {
		t.Errorf("%s answers no issue: %s", what, issue)
	}
	for _, member := range []string{"eligible", "unmet_blockers"} {
		if value, held := issue[member]; held {
			t.Errorf("%s answers %s with %s %s, want no such member", what, issue["key"], member, value)
		}
	}
}
