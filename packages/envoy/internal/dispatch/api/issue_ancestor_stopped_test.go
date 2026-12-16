package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
)

// issueAncestorStopped is the ancestor_stopped field of key's issue read, and whether the read
// carries it at all.
func issueAncestorStopped(t *testing.T, handler http.Handler, key string) (stopped, carried bool) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: %d %s", key, response.Code, response.Body.String())
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &fields); err != nil {
		t.Fatalf("decode %s: %v", key, err)
	}
	raw, carried := fields["ancestor_stopped"]
	if carried {
		if err := json.Unmarshal(raw, &stopped); err != nil {
			t.Fatalf("decode %s's ancestor_stopped %s: %v", key, raw, err)
		}
	}
	return stopped, carried
}

// An issue's ancestor_stopped says whether an issue above it, of any project, holds the work below
// it (rule 2 of INFRA-6532's tree model; INFRA-3570 design row 31, design point 6): one in triage,
// backlog or icebox stops it, a closed or working one does not. A write that moves an ancestor into
// a held status or out of one appends a quiet issue.updated on each issue below it whose flag moved,
// naming ancestor_stopped, so the Legion daemon of the issue's own project reads the stop and the
// return from its stream.
func TestTheAncestorStoppedFlagFollowsAHeldParentOfAnotherProject(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createTestProject(t, handler, "ACME", "OTHER")
	names := issueNames{}
	parent := fileNamed(t, handler, names, "P", "OTHER", "", nil)
	child := fileNamed(t, handler, names, "C", "ACME", parent, nil)
	grandchild := fileNamed(t, handler, names, "G", "ACME", child, nil)

	for _, key := range []string{child, grandchild} {
		if stopped, carried := issueAncestorStopped(t, handler, key); !carried || stopped {
			t.Fatalf("%s under a todo parent reads ancestor_stopped %t (carried %t), want false", names[key], stopped, carried)
		}
	}
	for _, step := range []struct {
		status string
		want   bool
	}{{"backlog", true}, {"todo", false}, {"icebox", true}, {"in_progress", false}, {"triage", true}} {
		after := lastEventID(t, database)
		moved := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+parent, map[string]any{"status": step.status}, "alice")
		if moved.Code != http.StatusOK {
			t.Fatalf("move P to %s: %d %s", step.status, moved.Code, moved.Body.String())
		}
		for _, key := range []string{child, grandchild} {
			if stopped, _ := issueAncestorStopped(t, handler, key); stopped != step.want {
				t.Fatalf("%s with P %s reads ancestor_stopped %t, want %t", names[key], step.status, stopped, step.want)
			}
			found := false
			for _, event := range resolvedLogEventsAfter(t, database, after) {
				if event.key != key || event.kind != "issue.updated" {
					continue
				}
				var stopped bool
				if raw, ok := event.fields["ancestor_stopped"]; ok && json.Unmarshal(raw, &stopped) == nil && stopped == step.want &&
					slices.Contains(event.payload.Changed, "ancestor_stopped") && !event.notify {
					found = true
				}
			}
			if !found {
				t.Fatalf("P's move to %s appended no quiet issue.updated on %s naming ancestor_stopped %t", step.status, names[key], step.want)
			}
		}
	}
}
