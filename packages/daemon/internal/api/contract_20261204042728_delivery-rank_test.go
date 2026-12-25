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

func TestDeliveryRankContractServesNoBelowFirstWaitingWithoutACurrentDecision(t *testing.T) {
	t.Parallel()
	reading := record.SlotsReadingOf(2, nil, nil, nil, nil)
	if reading.BelowFirstWaiting != nil {
		t.Fatalf("the reading with no current decision carries belowFirstWaiting %+v, want none", reading.BelowFirstWaiting)
	}
	admission := rankAdmission()
	admission.Slots = &reading
	handler := stateServer(t, State{Admission: admission}, nil)
	for _, tc := range []struct {
		contract int
		want     string
	}{
		{contract: entryNumber(slotsReadingContract), want: `{"count":0}`},
		{contract: entryNumber(deliveryRankContract)},
	} {
		var served struct {
			Admission struct {
				Slots map[string]json.RawMessage `json:"slots"`
			} `json:"admission"`
		}
		if err := json.Unmarshal(stateStating(t, handler, "192.0.2.1:41000", tc.contract), &served); err != nil {
			t.Fatal(err)
		}
		if served.Admission.Slots == nil {
			t.Fatalf("contract %d was served no admission.slots", tc.contract)
		}
		if got := string(served.Admission.Slots["belowFirstWaiting"]); got != tc.want {
			t.Errorf("contract %d was served admission.slots.belowFirstWaiting %q, want %q", tc.contract, got, tc.want)
		}
	}
	if reading.BelowFirstWaiting != nil {
		t.Errorf("serving the slots-reading contract wrote belowFirstWaiting %+v into the source's reading", reading.BelowFirstWaiting)
	}
}
