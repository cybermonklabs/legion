package catchup

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
)

// The bucket recovery record that keeps a collection pass from deciding, and catch-up's start check
// from passing, is one above every visible record that carries chain_cut that lacks started_at, or
// names neither replaced_stream_id nor chain_cut; any other chain holds none (V92, cases (43k) and
// (14) to (16)). Each row lists its records from the oldest epoch on.
func TestTheOldFormRecordThatHoldsADecisionIsAboveEveryVisibleCut(t *testing.T) {
	t.Parallel()
	started := time.Date(2026, 12, 24, 3, 49, 0, 0, time.UTC)
	newForm := listenerwire.RecoveryLink{ReplacedStreamID: "live", StartedAt: started}
	noStart := listenerwire.RecoveryLink{ReplacedStreamID: "live"}
	noStream := listenerwire.RecoveryLink{StartedAt: started}
	oldForm := listenerwire.RecoveryLink{SyncCompleted: true}
	cut := listenerwire.RecoveryLink{StartedAt: started, ChainCut: true}
	landed := newForm
	landed.LandedThrough = 40
	for _, row := range []struct {
		name    string
		records []listenerwire.RecoveryLink
		held    int
	}{
		{name: "no restore", held: -1},
		{name: "a record of the new form, with no landed_through and no chain_cut", records: []listenerwire.RecoveryLink{newForm}, held: -1},
		{name: "a record of the new form with each fact", records: []listenerwire.RecoveryLink{landed}, held: -1},
		{name: "a cut, which names no replaced_stream_id", records: []listenerwire.RecoveryLink{cut}, held: -1},
		{name: "a record with replaced_stream_id and no started_at", records: []listenerwire.RecoveryLink{noStart}, held: 0},
		{name: "a record with started_at that names neither replaced_stream_id nor chain_cut", records: []listenerwire.RecoveryLink{noStream}, held: 0},
		{name: "a record of the old form with none of the four fields", records: []listenerwire.RecoveryLink{oldForm}, held: 0},
		{name: "a record with no started_at above a cut", records: []listenerwire.RecoveryLink{cut, noStart}, held: 1},
		{name: "a record that names no stream above a cut", records: []listenerwire.RecoveryLink{cut, noStream}, held: 1},
		{name: "a record with no started_at below a cut", records: []listenerwire.RecoveryLink{noStart, cut}, held: -1},
		{name: "a record of the old form below a cut", records: []listenerwire.RecoveryLink{oldForm, cut}, held: -1},
		{name: "a record with no started_at between two cuts", records: []listenerwire.RecoveryLink{cut, noStart, cut}, held: -1},
		{name: "a record of the old form below one of the new form, with no cut", records: []listenerwire.RecoveryLink{oldForm, newForm}, held: 0},
		{name: "the newest of two records that hold the decision", records: []listenerwire.RecoveryLink{oldForm, noStart}, held: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			links := make([]listenerwire.RecoveryLink, len(row.records))
			identity := "stream-0"
			for i, link := range row.records {
				link.RecoveryID, link.From, link.To = fmt.Sprintf("restore-%d", i), identity, fmt.Sprintf("stream-%d", len(row.records)-i)
				link.Epoch = uint64(i + 2)
				links[i], identity = link, link.To
			}
			chain, err := listenerwire.NewRecoveryChain(contextRecordsStream, identity, links...)
			if err != nil {
				t.Fatal(err)
			}
			held, holds := heldOldFormRecord(chain)
			if holds != (row.held >= 0) {
				t.Fatalf("heldOldFormRecord finds %+v, %t; want a record %t", held, holds, row.held >= 0)
			}
			if holds && held != links[row.held] {
				t.Errorf("heldOldFormRecord finds %+v; want %+v", held, links[row.held])
			}
		})
	}
}
