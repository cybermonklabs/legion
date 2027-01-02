package api

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTheStateServesNoBelowFirstWaitingWithoutACurrentDecision(t *testing.T) {
	t.Parallel()
	reading := record.SlotsReadingOf(2, nil, nil, nil, nil)
	if reading.BelowFirstWaiting != nil {
		t.Fatalf("the reading with no current decision carries belowFirstWaiting %+v, want none", reading.BelowFirstWaiting)
	}
	at := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	admission := AdmissionOf(record.AdmissionBlock{Rank: record.AdmissionRank{
		Unread: &record.RankUnread{Reason: "Dispatch has not answered", Since: at},
	}})
	admission.Slots = &reading
	handler := stateServer(t, State{Admission: admission}, nil)
	var served struct {
		Admission struct {
			Slots map[string]json.RawMessage `json:"slots"`
		} `json:"admission"`
	}
	if err := json.Unmarshal(stateAsked(t, handler, "192.0.2.1:41000"), &served); err != nil {
		t.Fatal(err)
	}
	if served.Admission.Slots == nil {
		t.Fatal("the state was served no admission.slots")
	}
	if below, carried := served.Admission.Slots["belowFirstWaiting"]; carried {
		t.Errorf("the state was served admission.slots.belowFirstWaiting %s, want no such key", below)
	}
}
