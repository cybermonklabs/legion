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
		"repositories":[{"repo":"acme/widgets","inFlight":1,"delivered":1,"reasons":["repository-unread"],"targetHours":"85.5","limit":3}],
		"runs":[{"id":73,"issue":"LEGION-11","repo":"acme/widgets","admittedAt":"2026-12-23T06:38:23Z",
		"endedAt":null,"deliveredAt":"2026-12-23T06:38:23Z","deliveryRepo":"acme/widgets"}]
	}}}`), &state); err != nil {
		t.Fatal(err)
	}
	var added, limitAdded int
	for _, entry := range NumberedEntries() {
		switch entry.Slug {
		case "flow-runs":
			added = entry.Number
		case "flow-limit":
			limitAdded = entry.Number
		}
	}
	if added == 0 {
		t.Fatal("daemon API contract entry flow-runs: got none, want the contract that first serves admission.flow")
	}
	if limitAdded <= added {
		t.Fatalf("daemon API contract entry flow-limit: got %d, want a contract after flow-runs (%d)", limitAdded, added)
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
		repositoryKeys := []string{"delivered", "inFlight", "reasons", "repo"}
		if contract >= limitAdded {
			repositoryKeys = []string{"delivered", "inFlight", "limit", "reasons", "repo", "targetHours"}
		}
		for _, tc := range []struct {
			member string
			keys   []string
		}{
			{"repositories", repositoryKeys},
			{"runs", []string{"admittedAt", "deliveredAt", "deliveryRepo", "endedAt", "id", "issue", "repo"}},
		} {
			if rows := members[tc.member]; len(rows) != 1 {
				t.Fatalf("contract %d flow %s: got %d rows, want 1", contract, tc.member, len(rows))
			} else if got := slices.Sorted(maps.Keys(rows[0])); !slices.Equal(got, tc.keys) {
				t.Fatalf("contract %d flow %s fields: got %v, want %v", contract, tc.member, got, tc.keys)
			}
		}
		if contract >= limitAdded {
			repository := members["repositories"][0]
			if string(repository["targetHours"]) != `"85.5"` || string(repository["limit"]) != "3" {
				t.Fatalf("contract %d: got target=%s and limit=%s, want 85.5 and 3", contract, repository["targetHours"], repository["limit"])
			}
		}
	}
}
