package admit

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// An earlier release's third arm (admit/architect_stall.go:architectSlowBeforeGate) counted from
// the first confirmation of the entry's task by a turn of the architect wherever that is later than
// the moment it would count from, with or without a pause: " That time is counted from %s, when a
// turn of its architect first confirmed a task of phase entry %d." The branch writes that as
// counted_from_event: entry-confirmed with no pause_id. The notice of a root no pause touched,
// whose architect took its entry's task and then registered no gate step for 90 minutes, is told
// as counted from that confirmation, and carries no pause.
func TestASlowBeforeGateCountedFromAConfirmationWithNoPauseIsNotToldAsAPause(t *testing.T) {
	t.Parallel()
	admitted := time.Date(2026, 11, 21, 8, 0, 0, 0, time.UTC)
	confirmed := admitted.Add(5 * time.Minute)
	now := confirmed.Add(2 * time.Hour)
	root := record.Issue{Key: "ALPHA-1", Tree: "ALPHA-1", Phase: phase.Admitted, Generation: 1}
	row := record.PhaseEntry{Entry: 4, RaisedAt: admitted}
	run := record.RoleRun{Claim: &record.RoleClaim{Handshake: supervise.EntryHandshake{Entry: 4, Generation: 1, QueuedAt: admitted, ConfirmedAt: confirmed}}}

	slow := architectSlowBeforeGate(root, record.TreeGate{}, admitted, row, run, stallFloor{}, time.Time{}, now)
	if slow == nil || slow.CountedFromEvent != texts.CountedFromEntryConfirmed || slow.PauseID != 0 {
		t.Fatalf("the arm read %+v, want a slow-before-gate notice counted from the entry's confirmation with no pause", slow)
	}
}
