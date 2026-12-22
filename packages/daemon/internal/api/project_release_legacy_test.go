package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestProjectReleaseReadsOldReportsWithoutCheckoutFacts(t *testing.T) {
	stored := store.ProjectRelease{ID: 7, Result: json.RawMessage(`{"sandboxes":[
		{"name":"one","outcome":"deleted_clean","commits":0},
		{"name":"two","outcome":"deleted_unread","reason":"launcher refused"},
		{"name":"three","outcome":"deleted_lost","commits":2,"workingCopyChanged":true},
		{"name":"four","outcome":"deleted_read_refused","refusal":"shim refused","otherImage":true,
		 "asked":[{"token":"legion-legion-legion-208-tester","role":"tester","bound":true}]},
		{"name":"five","outcome":"left","reason":"delete failed"},
		{"name":"six","outcome":"waiting"}]}`)}
	view, err := ProjectReleaseResponseOf(stored)
	if err != nil {
		t.Fatal(err)
	}
	lines := view.Result.Sandboxes
	if len(lines) != 6 {
		t.Fatalf("the release report has %d lines, want six", len(lines))
	}
	for _, line := range lines[:4] {
		if !line.Deleted() || line.Reason != "" {
			t.Errorf("%s: outcome=%s, reason=%q; want deleted without a checkout report", line.Name, line.Outcome, line.Reason)
		}
	}
	if line := lines[3]; !line.OtherImage || len(line.Asked) != 1 || line.Asked[0].Role != "tester" || !line.Asked[0].Bound {
		t.Errorf("normalization lost the image or push request outcome: %+v", line)
	}
	if lines[4].Outcome != ReleaseLeft || lines[4].Reason != "delete failed" || lines[5].Outcome != ReleaseWaiting {
		t.Errorf("normalization changed the left or waiting outcomes: %+v", lines[4:])
	}
	encoded, err := json.Marshal(view.Result)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"commits":`, `"workingCopyChanged":`, `"refusal":`} {
		if strings.Contains(string(encoded), field) {
			t.Errorf("the normalized report still exposes %s: %s", field, encoded)
		}
	}
}
