package api

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"
)

func TestFlowFieldsAreServedToEachContract(t *testing.T) {
	t.Parallel()
	var state State
	if err := json.Unmarshal([]byte(`{"admission":{"flow":{
		"repositories":[{"repo":"acme/widgets","inFlight":1,"delivered":1,"reasons":["repository-unread"]}],
		"runs":[{"id":73,"issue":"LEGION-11","repo":"acme/widgets","admittedAt":"2026-12-23T06:38:23Z",
		"endedAt":null,"deliveredAt":"2026-12-23T06:38:23Z","deliveryRepo":"acme/widgets"}]
	}}}`), &state); err != nil {
		t.Fatal(err)
	}
	var added int
	for _, entry := range NumberedEntries() {
		if entry.Slug == "flow-runs" {
			added = entry.Number
			break
		}
	}
	if added == 0 {
		t.Fatal("daemon API contract entry flow-runs: got none, want the contract that first serves admission.flow")
	}
	handler := stateServer(t, state, nil)
	for contract := DaemonAPIFloor(); contract <= DaemonAPIVersion(); contract++ {
		body := stateStating(t, handler, statePodAddr+":4100", contract)
		var answer struct {
			Admission map[string]json.RawMessage `json:"admission"`
		}
		if err := json.Unmarshal(body, &answer); err != nil {
			t.Fatalf("contract %d: %v", contract, err)
		}
		flow, shown := answer.Admission["flow"]
		if shown != (contract >= added) {
			t.Fatalf("contract %d serves admission.flow: got %t, want %t", contract, shown, contract >= added)
		}
		if !shown {
			continue
		}
		var members map[string][]map[string]json.RawMessage
		if err := json.Unmarshal(flow, &members); err != nil {
			t.Fatalf("contract %d: %v", contract, err)
		}
		if keys := slices.Sorted(maps.Keys(members)); !slices.Equal(keys, []string{"repositories", "runs"}) {
			t.Fatalf("contract %d flow members: got %v, want repositories and runs", contract, keys)
		}
		for _, tc := range []struct {
			member string
			keys   []string
		}{
			{"repositories", []string{"delivered", "inFlight", "reasons", "repo"}},
			{"runs", []string{"admittedAt", "deliveredAt", "deliveryRepo", "endedAt", "id", "issue", "repo"}},
		} {
			if rows := members[tc.member]; len(rows) != 1 {
				t.Fatalf("contract %d flow %s: got %d rows, want 1", contract, tc.member, len(rows))
			} else if got := slices.Sorted(maps.Keys(rows[0])); !slices.Equal(got, tc.keys) {
				t.Fatalf("contract %d flow %s fields: got %v, want %v", contract, tc.member, got, tc.keys)
			}
		}
	}
}
