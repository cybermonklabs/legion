package api

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"
)

func TestTheStateServesTheFlowsFields(t *testing.T) {
	t.Parallel()
	var state State
	if err := json.Unmarshal([]byte(`{"admission":{"flow":{
		"repositories":[{"repo":"acme/widgets","inFlight":1,"delivered":1,"reasons":["repository-unread"]}],
		"runs":[{"id":73,"issue":"LEGION-11","repo":"acme/widgets","admittedAt":"2026-12-23T06:38:23Z",
		"endedAt":null,"deliveredAt":"2026-12-23T06:38:23Z","deliveryRepo":"acme/widgets"}]
	}}}`), &state); err != nil {
		t.Fatal(err)
	}
	handler := stateServer(t, state, nil)
	body := stateAsked(t, handler, statePodAddr+":4100")
	var answer struct {
		Admission map[string]json.RawMessage `json:"admission"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode: %v", err)
	}
	flow, shown := answer.Admission["flow"]
	if !shown {
		t.Fatal("the state serves no admission.flow")
	}
	var members map[string][]map[string]json.RawMessage
	if err := json.Unmarshal(flow, &members); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if keys := slices.Sorted(maps.Keys(members)); !slices.Equal(keys, []string{"repositories", "runs"}) {
		t.Fatalf("flow members: got %v, want repositories and runs", keys)
	}
	for _, tc := range []struct {
		member string
		keys   []string
	}{
		{"repositories", []string{"delivered", "inFlight", "reasons", "repo"}},
		{"runs", []string{"admittedAt", "deliveredAt", "deliveryRepo", "endedAt", "id", "issue", "repo"}},
	} {
		if rows := members[tc.member]; len(rows) != 1 {
			t.Fatalf("flow %s: got %d rows, want 1", tc.member, len(rows))
		} else if got := slices.Sorted(maps.Keys(rows[0])); !slices.Equal(got, tc.keys) {
			t.Fatalf("flow %s fields: got %v, want %v", tc.member, got, tc.keys)
		}
	}
}
