package api

import (
	"reflect"
	"testing"
)

// assignmentsOf is the `assignments` of one issue of a state body, as the plugin's reader sees
// them: the list of objects, and nil where the issue carries no key at all.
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

// Every assignment that applies to an issue rides its record: the tree experiment its whole tree
// was drawn for and the issue experiment drawn for the issue itself, each with the arm, the mode
// and the instant of the draw, and, for an experiment that sets how its issues are done, the group
// its arm set (`plan`). A row a hand-over settled carries an empty arm, an empty mode and no
// instant, which is how a reader tells a unit settled at no arm from a unit never drawn, which
// carries no row — and no key at all, since the wire never writes an empty list.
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
		// The hand-over's answer: an arm and a mode on the wire, both empty, and no instant.
		"LEGION-210": {{"experiment": "plan-length", "variant": "", "mode": ""}},
		// An issue of a tree no experiment has reached carries no key.
		"LEGION-211": nil,
	} {
		if got := assignmentsOf(t, body, key); !reflect.DeepEqual(got, want) {
			t.Errorf("issue %s of %s runs under %v, want %v", key, body, got, want)
		}
	}
}
