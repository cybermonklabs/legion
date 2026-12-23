package api

import (
	"encoding/json"
	"strings"
	"testing"
)

// Both the list and each row's keys are arrays on the wire, empty rather than null: the plugin's
// reader refuses a null, and an admission with nothing blocked is the common case.
func TestTheStatesBlockedIsNeverNull(t *testing.T) {
	t.Parallel()
	encoded, err := json.Marshal(Admission{Cap: 2})
	if err != nil {
		t.Fatalf("marshal the admission: %v", err)
	}
	if !strings.Contains(string(encoded), `"blocked":[]`) {
		t.Fatalf("admission = %s, want an empty blocked array rather than null", encoded)
	}

	row, err := json.Marshal(BlockedIssue{Issue: "LEGION-209"})
	if err != nil {
		t.Fatalf("marshal the blocked issue: %v", err)
	}
	if got, want := string(row), `{"issue":"LEGION-209","blockedBy":[]}`; got != want {
		t.Fatalf("blocked issue = %s, want %s", got, want)
	}
}
