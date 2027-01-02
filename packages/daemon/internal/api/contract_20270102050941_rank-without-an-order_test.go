package api

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

const fixtureNoOrder = "RANK_BOUND: The order was not committed within its bound."

func init() {
	registerEntryTestRows(entryTestRows{
		entry:  rankWithoutAnOrderContract,
		states: func(*testing.T) []State { return []State{rankWithoutAnOrderState()} },
		carry: func(state State) State {
			rank := AdmissionRankView{Setting: record.BoardRankAlone}
			if state.Admission.Rank != nil {
				rank = *state.Admission.Rank
			}
			rank.NoOrder = fixtureNoOrder
			state.Admission.Rank = &rank
			return state
		},
	})
}

func rankWithoutAnOrderState() State {
	readAt := time.Date(2027, 1, 2, 5, 0, 0, 0, time.UTC)
	return State{Admission: AdmissionOf(record.AdmissionBlock{Rank: record.AdmissionRank{
		Setting: record.BoardRankAlone, Order: []string{"LEGION-2", "LEGION-1"}, ReadAt: &readAt, NoOrder: fixtureNoOrder,
	}})}
}

func TestTheRankNamesWhyThereIsNoOrderAtThisEntryAndNotBelowIt(t *testing.T) {
	t.Parallel()
	state := rankWithoutAnOrderState()
	handler := stateServer(t, state, nil)
	for _, tc := range []struct {
		name     string
		contract int
		want     string
	}{
		{name: "the entry's own contract", contract: entryNumber(rankWithoutAnOrderContract),
			want: `{"setting":"board_rank_alone","order":["LEGION-2","LEGION-1"],"readAt":"2027-01-02T05:00:00Z","noOrder":"` + fixtureNoOrder + `","unread":null}`},
		{name: "the contract just below", contract: entryNumber(rankWithoutAnOrderContract) - 1,
			want: `{"setting":"board_rank_alone","order":["LEGION-2","LEGION-1"],"readAt":"2027-01-02T05:00:00Z","unread":null}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var served struct {
				Admission struct {
					Rank json.RawMessage `json:"rank"`
				} `json:"admission"`
			}
			if err := json.Unmarshal(stateStating(t, handler, "192.0.2.1:41000", tc.contract), &served); err != nil {
				t.Fatal(err)
			}
			if got := string(served.Admission.Rank); got != tc.want {
				t.Errorf("contract %d was served admission.rank %s, want %s", tc.contract, got, tc.want)
			}
		})
	}
	if rank := state.Admission.Rank; rank.NoOrder != fixtureNoOrder {
		t.Errorf("serving the older contract changed the source's rank to %+v", rank)
	}
}
