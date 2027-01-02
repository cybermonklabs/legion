package api

import (
	"encoding/json"
	"testing"
	"time"
)

func drawnAt(t *testing.T, experiment string) string {
	t.Helper()
	for _, row := range populatedState(t).Issues["LEGION-208"].Assignments {
		if row.Experiment == experiment && row.DrawnAt != nil {
			return row.DrawnAt.UTC().Format(time.RFC3339)
		}
	}
	t.Fatalf("the populated state's LEGION-208 holds no drawn %s answer; this test proves nothing", experiment)
	return ""
}

func issueViews(t *testing.T, body []byte) map[string]map[string]any {
	t.Helper()
	var state struct {
		Issues map[string]map[string]any `json:"issues"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	return state.Issues
}
