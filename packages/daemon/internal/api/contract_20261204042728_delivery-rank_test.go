package api

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry: deliveryRankContract,
		states: func(*testing.T) []State {
			priorityFirst := AdmissionOf(record.AdmissionBlock{Rank: record.AdmissionRank{
				Setting: record.PriorityFirst, Order: []string{"LEGION-1"},
			}})
			return []State{{Admission: rankAdmission()}, {Admission: priorityFirst}}
		},
	})
}

func rankAdmission() Admission {
	return AdmissionOf(record.AdmissionBlock{Rank: record.AdmissionRank{Setting: record.BoardRankAlone}})
}

func TestTheSlotsReadingCountsNoHolderBelowAFirstWaitingIssueWhenNoneWaits(t *testing.T) {
	t.Parallel()
	reading := record.SlotsReadingOf(2, nil, nil, nil, record.OrderPlace{})
	if want := (record.BelowFirstWaiting{}); reading.BelowFirstWaiting == nil || *reading.BelowFirstWaiting != want {
		t.Fatalf("the reading with no issue waiting carries belowFirstWaiting %+v, want %+v: Dispatch's committed order is always there to count against", reading.BelowFirstWaiting, want)
	}
	admission := rankAdmission()
	admission.Slots = &reading
	handler := stateServer(t, State{Admission: admission}, nil)
	for _, contract := range []int{entryNumber(slotsReadingContract), entryNumber(deliveryRankContract)} {
		var served struct {
			Admission struct {
				Slots map[string]json.RawMessage `json:"slots"`
			} `json:"admission"`
		}
		if err := json.Unmarshal(stateStating(t, handler, "192.0.2.1:41000", contract), &served); err != nil {
			t.Fatal(err)
		}
		if served.Admission.Slots == nil {
			t.Fatalf("contract %d was served no admission.slots", contract)
		}
		if got, want := string(served.Admission.Slots["belowFirstWaiting"]), `{"count":0}`; got != want {
			t.Errorf("contract %d was served admission.slots.belowFirstWaiting %q, want %q", contract, got, want)
		}
	}
}
