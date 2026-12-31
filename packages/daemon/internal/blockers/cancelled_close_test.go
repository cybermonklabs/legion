package blockers

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// TestACancelledCloseDoesNotFinishTheWorkADependentWaitsOn reads the one judgement left after the
// blocker merge reads went: a done a managing parent cancelled ends the issue without finishing its
// work, so an issue blocked_by it still waits. The control beside it is the ordinary done, which
// finishes the wait, so a pass here cannot come from the rule refusing everything.
func TestACancelledCloseDoesNotFinishTheWorkADependentWaitsOn(t *testing.T) {
	t.Parallel()
	const dependent, blocker = "LEGION-208", "LEGION-209"
	for _, tc := range []struct {
		name      string
		mirrored  record.DispatchIssueRow
		unfinshed bool
	}{
		{name: "a close its managing parent cancelled", unfinshed: true,
			mirrored: record.DispatchIssueRow{Key: blocker, Status: record.DoneStatus, Seq: 7, CancelledCloseSeq: 7}},
		{name: "control: an ordinary done",
			mirrored: record.DispatchIssueRow{Key: blocker, Status: record.DoneStatus, Seq: 7}},
		{name: "control: an issue still at work", unfinshed: true,
			mirrored: record.DispatchIssueRow{Key: blocker, Status: "in_progress", Seq: 7}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rows := Rows([]record.DispatchIssueRow{
				{Key: dependent, Status: "in_progress", Blockers: []string{blocker}, Seq: 3},
				tc.mirrored,
			})
			waits := Unfinished(rows, dependent)
			if slices.Contains(waits, blocker) != tc.unfinshed {
				t.Fatalf("%s waits on %v after %s, want it waiting = %t", dependent, waits, tc.name, tc.unfinshed)
			}
		})
	}
}
