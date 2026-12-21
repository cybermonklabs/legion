package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// lingerUntilServed is the `lingerUntil` of each issue of issues, by key, as raw JSON, absent for
// an issue whose object carries no such key.
func lingerUntilServed(issues map[string]map[string]json.RawMessage) map[string]string {
	served := map[string]string{}
	for key, issue := range issues {
		if until, carried := issue["lingerUntil"]; carried {
			served[key] = string(until)
		}
	}
	return served
}

// A caller below the tree-closes-after-retros entry is served `lingerUntil`, a moment long past,
// on each root that left the workflow, by the state and by that root's record, as the release
// before served it on every closed or parked root; a caller at the entry is served no
// `lingerUntil` at all, and nor is a caller below recordFieldsContract, whose band takes the key
// off. A root that runs and a child at done carry none on either side, and the state the source
// answered keeps no stand-in mark for the next caller.
func TestALingerUntilIsServedOnlyBelowTheTreeClosesAfterRetrosEntry(t *testing.T) {
	closed := Issue{Key: "LEGION-207", Generation: 2, Phase: phase.Done, Status: "done", Tree: "LEGION-207", Repo: "acme/widgets"}
	running := Issue{Key: "LEGION-208", Generation: 1, Phase: phase.Implementing, Status: "in_progress", Tree: "LEGION-208", Repo: "acme/widgets"}
	child := Issue{Key: "LEGION-209", Generation: 1, Phase: phase.Done, Status: "done", Tree: "LEGION-208", Repo: "acme/widgets"}
	state := State{Issues: map[string]Issue{closed.Key: closed, running.Key: running, child.Key: child}}
	handler := stateServer(t, state, nil)
	entry := entryNumber(treeClosesAfterRetrosContract)
	ranOut := `"1970-01-01T00:00:00Z"`
	for _, tc := range []struct {
		contract int
		want     map[string]string
	}{
		{contract: recordFieldsContract - 1, want: map[string]string{}},
		{contract: recordFieldsContract, want: map[string]string{closed.Key: ranOut}},
		{contract: entry - 1, want: map[string]string{closed.Key: ranOut}},
		{contract: entry, want: map[string]string{}},
	} {
		var fromState struct {
			Issues map[string]map[string]json.RawMessage `json:"issues"`
		}
		if err := json.Unmarshal(stateStating(t, handler, "192.0.2.1:41000", tc.contract), &fromState); err != nil {
			t.Fatal(err)
		}
		if got := lingerUntilServed(fromState.Issues); !maps.Equal(got, tc.want) {
			t.Errorf("contract %d was served the state's lingerUntil %v, want %v", tc.contract, got, tc.want)
		}
		fromRecords := map[string]map[string]json.RawMessage{}
		for _, key := range []string{closed.Key, running.Key, child.Key} {
			recorder := recordAsked(t, handler, "192.0.2.1:41000", key, tc.contract)
			if recorder.Code != http.StatusOK {
				t.Fatalf("the record of %s answered %d to a caller at %d: %s", key, recorder.Code, tc.contract, recorder.Body)
			}
			var record map[string]json.RawMessage
			if err := json.Unmarshal(recorder.Body.Bytes(), &record); err != nil {
				t.Fatalf("decode the record of %s %s: %v", key, recorder.Body, err)
			}
			fromRecords[key] = record
		}
		if got := lingerUntilServed(fromRecords); !maps.Equal(got, tc.want) {
			t.Errorf("contract %d was served the records' lingerUntil %v, want %v", tc.contract, got, tc.want)
		}
	}
	if state.Issues[closed.Key].lingerShown {
		t.Errorf("the source's closed root after serving carries the stand-in mark, want none")
	}
}
