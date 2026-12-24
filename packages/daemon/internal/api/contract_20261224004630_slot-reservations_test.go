package api

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry: slotReservationsContract,
		states: func(*testing.T) []State {
			return []State{{Admission: Admission{Reservations: ReservationViews(nil)}}, reservationStateFixture()}
		},
	})
}

func reservationStateFixture() State {
	at := time.Date(2026, 12, 16, 13, 3, 20, 0, time.UTC)
	committed := record.SlotReservation{
		Issue: "LEGION-1", Project: "LEGION", ID: "00000000-0000-4000-8000-000000000001", RunEpoch: 8,
		Route: record.SlotStatusOnly, State: record.SlotCommitted, ReservedAt: at, Index: 5,
	}
	pending := record.SlotReservation{
		Issue: "LEGION-2", Project: "LEGION", ID: "00000000-0000-4000-8000-000000000002", RunEpoch: 9,
		RequestID: new("00000000-0000-4000-8000-000000000003"),
		Route:     record.SlotGrant, State: record.SlotPending, ReservedAt: at.Add(time.Hour), Index: 6,
	}
	return State{
		Admission: Admission{Active: []string{committed.Issue}, Reservations: ReservationViews([]record.SlotReservation{committed, pending})},
		Issues:    map[string]Issue{committed.Issue: {Key: committed.Issue, Slot: &SlotView{Index: 5, AdmittedAt: at}}},
	}
}

func TestReservationStateBandsKeepLegacySlotAge(t *testing.T) {
	t.Parallel()
	handler := stateServer(t, reservationStateFixture(), nil)
	entry := entryNumber(slotReservationsContract)
	for _, contract := range []int{entry - 1, entry} {
		var served State
		if err := json.Unmarshal(stateStating(t, handler, "192.0.2.1:41000", contract), &served); err != nil {
			t.Fatal(err)
		}
		if slot := served.Issues["LEGION-1"].Slot; !slices.Equal(served.Admission.Active, []string{"LEGION-1"}) ||
			slot == nil || slot.Index != 5 || slot.AdmittedAt.Format(time.RFC3339) != "2026-12-16T13:03:20Z" {
			t.Errorf("contract %d changed the active holder or its original admission: %v, %+v", contract, served.Admission.Active, slot)
		}
		rows := served.Admission.Reservations
		if contract < entry {
			if rows != nil {
				t.Errorf("old contract %d received reservations: %v", contract, rows)
			}
			continue
		}
		if len(rows) != 2 || rows[0].RequestID != nil || rows[0].State != record.SlotCommitted ||
			rows[1].RequestID == nil || rows[1].State != record.SlotPending {
			t.Errorf("current contract did not serve both reservation states: %+v", rows)
		}
	}
}
