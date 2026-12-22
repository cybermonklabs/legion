package api

import (
	"encoding/json"
	"testing"
)

func init() {
	withPending := func(state State) State {
		state.OperatorNoticesPending = new(2)
		return state
	}
	registerEntryTestRows(entryTestRows{
		entry: operatorNoticesPendingContract,
		states: func(*testing.T) []State {
			return []State{withPending(State{})}
		},
		carry: withPending,
	})
}

func TestOperatorNoticeCountIsHiddenFromOlderClients(t *testing.T) {
	entry := entryNumber(operatorNoticesPendingContract)
	for _, tc := range []struct{ contract, count int }{{entry - 1, 2}, {entry, 0}, {entry, 2}} {
		state := State{OperatorNoticesPending: &tc.count}
		body, err := json.Marshal(stateFor(state, tc.contract, tc.contract, nil))
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Count *int `json:"operatorNoticesPending"`
		}
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatal(err)
		}
		if tc.contract < entry && got.Count != nil || tc.contract == entry && (got.Count == nil || *got.Count != tc.count) {
			t.Errorf("contract %d with count %d: pending count in %s", tc.contract, tc.count, body)
		}
	}
}
