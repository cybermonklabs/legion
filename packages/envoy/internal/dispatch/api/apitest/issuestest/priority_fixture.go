//go:build testhooks

package issuestest

import (
	"encoding/json"
	"testing"
)

func SeededIssuePayload(t testing.TB, status string, changed ...string) string {
	t.Helper()
	fields := map[string]any{"status": status}
	if len(changed) > 0 {
		fields["changed"] = changed
	}
	payload, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode an issue event payload: %v", err)
	}
	return string(payload)
}
