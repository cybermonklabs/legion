package api

import (
	"reflect"
	"testing"
)

func assignmentsOf(t *testing.T, body []byte, key string) []map[string]any {
	t.Helper()
	view, shown := issueViews(t, body)[key]
	if !shown {
		t.Fatalf("the state %s carries no issue %s", body, key)
	}
	raw, carried := view["assignments"]
	if !carried {
		return nil
	}
	rows, listed := raw.([]any)
	if !listed {
		t.Fatalf("issue %s carries assignments %v, want a list", key, raw)
	}
	assignments := make([]map[string]any, len(rows))
	for i, row := range rows {
		assignment, object := row.(map[string]any)
		if !object {
			t.Fatalf("issue %s carries the assignment %v, want an object", key, row)
		}
		assignments[i] = assignment
	}
	return assignments
}

func TestTheStateShowsEveryIssueTheExperimentsItRunsUnder(t *testing.T) {
	t.Parallel()
	body := stateFrom(t, populatedState(t), "192.0.2.1:41000", podClaims(DaemonAPIVersion()))

	drawn := drawnAt(t, "memory")
	planned := drawnAt(t, "plan-length")
	for key, want := range map[string][]map[string]any{
		"LEGION-208": {
			{"experiment": "memory", "variant": "memory", "mode": "random", "drawnAt": drawn},
			{"experiment": "plan-length", "variant": "short", "mode": "random", "drawnAt": planned},
		},
		"LEGION-209": {
			{"experiment": "memory", "variant": "memory", "mode": "random", "drawnAt": drawn},
			{"experiment": "plan-length", "variant": "long", "mode": "random", "drawnAt": planned},
			{"experiment": "planning", "variant": "b", "mode": "random", "drawnAt": planned, "plan": "default"},
		},
		"LEGION-210": {{"experiment": "plan-length", "variant": "", "mode": ""}},
		"LEGION-211": nil,
	} {
		if got := assignmentsOf(t, body, key); !reflect.DeepEqual(got, want) {
			t.Errorf("issue %s of %s runs under %v, want %v", key, body, got, want)
		}
	}
}
