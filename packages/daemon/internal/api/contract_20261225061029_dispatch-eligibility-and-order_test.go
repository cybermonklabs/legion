package api

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry:  dispatchEligibilityAndOrderContract,
		states: func(*testing.T) []State { return []State{committedOrderState()} },
		carry: func(state State) State {
			rank := AdmissionRankView{Setting: record.BoardRankAlone}
			if state.Admission.Rank != nil {
				rank = *state.Admission.Rank
			}
			rank.Revision = 7
			state.Admission.Rank = &rank
			return state
		},
	})
}

func committedOrderState() State {
	return State{Admission: AdmissionOf(record.AdmissionBlock{Rank: record.AdmissionRank{
		Setting: record.BoardRankAlone, Order: []string{"LEGION-2", "LEGION-1"}, Revision: 7,
	}})}
}

// A field the daemon can no longer fill is retired from the contract and not served empty: below
// this entry the rank is served without `readAt` and `unread`, which every reader's schema takes as
// optional, and without `revision`, which this entry adds.
func TestTheRankCarriesTheCommittedOrdersRevisionAtThisEntryAndNoRetiredReadBelowIt(t *testing.T) {
	t.Parallel()
	state := committedOrderState()
	handler := stateServer(t, state, nil)
	below := `{"setting":"board_rank_alone","order":["LEGION-2","LEGION-1"]}`
	for _, tc := range []struct {
		name     string
		contract int
		want     string
	}{
		{name: "the entry's own contract", contract: entryNumber(dispatchEligibilityAndOrderContract),
			want: `{"setting":"board_rank_alone","order":["LEGION-2","LEGION-1"],"revision":7}`},
		{name: "the contract just below", contract: entryNumber(dispatchEligibilityAndOrderContract) - 1, want: below},
		{name: "the delivery-rank contract", contract: entryNumber(deliveryRankContract), want: below},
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
				t.Errorf("contract %d was served admission.rank %s, want %s: a retired field is not served empty", tc.contract, got, tc.want)
			}
		})
	}
	if rank := state.Admission.Rank; rank.Revision != 7 {
		t.Errorf("serving the older contracts changed the source's rank to %+v", rank)
	}
}
