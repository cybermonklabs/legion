package api

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestTheStatesBlockedIsNeverNull(t *testing.T) {
	t.Parallel()
	encoded, err := json.Marshal(Admission{Cap: 2})
	if err != nil {
		t.Fatalf("marshal the admission: %v", err)
	}
	if !strings.Contains(string(encoded), `"blocked":[]`) {
		t.Fatalf("admission = %s, want an empty blocked array rather than null", encoded)
	}

	for _, tc := range []struct {
		row  BlockedIssue
		want string
	}{
		{BlockedIssue{Issue: "LEGION-209"}, `{"issue":"LEGION-209"}`},
		{BlockedIssue{Issue: "LEGION-209", BlockedBy: []string{}}, `{"issue":"LEGION-209"}`},
		{BlockedIssue{Issue: "LEGION-208", BlockedBy: []string{"LEGION-209"}}, `{"issue":"LEGION-208","blockedBy":["LEGION-209"]}`},
	} {
		row, err := json.Marshal(tc.row)
		if err != nil {
			t.Fatalf("marshal the blocked issue: %v", err)
		}
		if got := string(row); got != tc.want {
			t.Fatalf("blocked issue %#v = %s, want %s: a wait on Dispatch's blockers names none and carries no blockedBy, never a null one", tc.row, got, tc.want)
		}
	}
}
