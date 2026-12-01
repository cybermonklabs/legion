package api

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry: deliveryRankContract,
		states: func(*testing.T) []State {
			at := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
			boardOnly := AdmissionOf(record.AdmissionBlock{Rank: record.AdmissionRank{
				Setting: record.BoardRankAlone, ReadAt: &at,
			}})
			return []State{{Admission: unreadRankAdmission()}, {Admission: boardOnly}}
		},
	})
}

func unreadRankAdmission() Admission {
	at := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	return AdmissionOf(record.AdmissionBlock{Rank: record.AdmissionRank{
		Unread: &record.RankUnread{Reason: "Dispatch has not answered", Since: at},
	}})
}

func TestDeliveryRankContractServesTheRankAndRetiresRootRank(t *testing.T) {
	state := State{Admission: unreadRankAdmission(), Issues: map[string]Issue{
		"LEGION-10": {WaitingLine: &WaitingLineView{Place: 1, Length: 1, OwnRank: "B", LegacyRootRank: "A", RootKey: "LEGION-1"}},
	}}
	entry := entryNumber(deliveryRankContract)
	handler := stateServer(t, state, nil)
	for _, contract := range []int{entry - 1, entry} {
		var served struct {
			Admission map[string]json.RawMessage
			Issues    map[string]struct{ WaitingLine map[string]json.RawMessage }
		}
		if err := json.Unmarshal(stateStating(t, handler, "192.0.2.1:41000", contract), &served); err != nil {
			t.Fatal(err)
		}
		var rank, rootRank string
		if contract == entry {
			rank = `{"order":[],"readAt":null,"unread":{"reason":"Dispatch has not answered","since":"2026-12-01T14:00:00Z"}}`
		} else {
			rootRank = `"A"`
		}
		if got := string(served.Admission["rank"]); got != rank {
			t.Errorf("contract %d served admission.rank %q, want %q", contract, got, rank)
		}
		if got := string(served.Issues["LEGION-10"].WaitingLine["rootRank"]); got != rootRank {
			t.Errorf("contract %d served waitingLine.rootRank %q, want %q", contract, got, rootRank)
		}
	}
}
