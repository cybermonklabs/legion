package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// An issue event's ancestor_states is each issue above it, parent first, of any project: its
// project, whether its status holds the work below it (triage, backlog, icebox; never a closed or
// working one), and whether it carries the legion label as Dispatch reads it (rule 2 of
// INFRA-6532's tree model; INFRA-3570 design row 31, design point 6). Dispatch carries the facts
// and each Legion daemon applies the rule with the projects it runs. A write that moves an
// ancestor's hold or legion label appends a quiet issue.updated on each issue below it naming
// ancestor_states, so the daemon of the issue's own project reads the stop and the return.
func TestAncestorStatesFollowAParentOfAnotherProject(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createTestProject(t, handler, "ACME", "OTHER")
	names := issueNames{}
	parent := fileNamed(t, handler, names, "P", "OTHER", "", nil)
	child := fileNamed(t, handler, names, "C", "ACME", parent, nil)
	grandchild := fileNamed(t, handler, names, "G", "ACME", child, nil)
	// A new issue stands in triage, which holds: P and C start in todo, so each step below moves
	// P's hold or its label alone.
	for _, key := range []string{parent, child} {
		if started := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "todo"}, "alice"); started.Code != http.StatusOK {
			t.Fatalf("move %s to todo: %d %s", names[key], started.Code, started.Body.String())
		}
	}

	statesOf := func(after int64, key string) ([]model.AncestorState, bool) {
		t.Helper()
		var states []model.AncestorState
		found := false
		for _, event := range resolvedLogEventsAfter(t, database, after) {
			if event.key != key || event.kind != "issue.updated" || !slices.Contains(event.payload.Changed, "ancestor_states") || event.notify {
				continue
			}
			raw, carried := event.fields["ancestor_states"]
			if !carried || json.Unmarshal(raw, &states) != nil {
				t.Fatalf("the ancestor_states event on %s carries %s", names[key], raw)
			}
			found = true
		}
		return states, found
	}
	for _, step := range []struct {
		write    map[string]any
		held     bool
		labelled bool
	}{
		{map[string]any{"status": "backlog"}, true, false},
		{map[string]any{"status": "todo"}, false, false},
		{map[string]any{"labels": []string{"legion"}}, false, true},
		{map[string]any{"status": "icebox"}, true, true},
		{map[string]any{"status": "in_progress"}, false, true},
		{map[string]any{"labels": []string{}}, false, false},
		{map[string]any{"status": "triage"}, true, false},
	} {
		after := lastEventID(t, database)
		moved := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+parent, step.write, "alice")
		if moved.Code != http.StatusOK {
			t.Fatalf("write P %v: %d %s", step.write, moved.Code, moved.Body.String())
		}
		wantP := model.AncestorState{Key: parent, Project: "OTHER", Held: step.held, Labelled: step.labelled}
		for key, want := range map[string][]model.AncestorState{
			child:      {wantP},
			grandchild: {{Key: child, Project: "ACME"}, wantP},
		} {
			got, found := statesOf(after, key)
			if !found {
				t.Fatalf("P's write %v appended no quiet issue.updated on %s naming ancestor_states", step.write, names[key])
			}
			if !slices.Equal(got, want) {
				t.Fatalf("after P's write %v, %s's ancestor_states = %+v, want %+v", step.write, names[key], got, want)
			}
		}
	}
}

// GET /api/v1/issues?ancestor_states=true answers each row's chain as an issue event carries it,
// a root's as [], which a Legion daemon's boot listing reads to apply rule 2 again with the
// projects it runs; a listing without the key carries no chain.
func TestTheListingAnswersAncestorStatesOnlyWhenAsked(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createTestProject(t, handler, "ACME", "OTHER")
	names := issueNames{}
	parent := fileNamed(t, handler, names, "P", "OTHER", "", nil)
	child := fileNamed(t, handler, names, "C", "ACME", parent, nil)
	read := func(query string) map[string]json.RawMessage {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?"+query, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("list %s: %d %s", query, response.Code, response.Body.String())
		}
		var rows []map[string]json.RawMessage
		if err := json.Unmarshal(response.Body.Bytes(), &rows); err != nil {
			t.Fatalf("decode the listing: %v", err)
		}
		byKey := map[string]json.RawMessage{}
		for _, row := range rows {
			var key string
			_ = json.Unmarshal(row["key"], &key)
			byKey[key] = row["ancestor_states"]
		}
		return byKey
	}
	asked := read("ancestor_states=true")
	var childStates, parentStates []model.AncestorState
	if json.Unmarshal(asked[child], &childStates) != nil || !slices.Equal(childStates, []model.AncestorState{{Key: parent, Project: "OTHER", Held: true}}) {
		t.Fatalf("C's listed ancestor_states = %s, want P held (a new issue stands in triage)", asked[child])
	}
	if json.Unmarshal(asked[parent], &parentStates) != nil || parentStates == nil || len(parentStates) != 0 {
		t.Fatalf("P's listed ancestor_states = %s, want [] for a root", asked[parent])
	}
	if unasked := read(""); unasked[child] != nil || unasked[parent] != nil {
		t.Fatalf("a listing without ancestor_states=true carries %s and %s, want neither", unasked[child], unasked[parent])
	}
}
