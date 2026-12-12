package sim

import (
	"math"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// daemonDown is a down span of the daemon from one moment of the fixtures' day to another, which
// the record ends with a boot.
func daemonDown(t *testing.T, w *window.Window, from, until string) {
	t.Helper()
	w.DownSpans = []window.Span{{From: at(t, from), To: at(t, until)}}
	w.Boots = []window.Boot{{At: at(t, until), Started: at(t, until)}}
}

// No pass of the daemon runs while it is down (assumption 19), so none gives back the slot of an
// issue that is done, under any admission rule: ACME-2 is done at 11:10, inside the down span from
// 11:00 to 11:45, and its slot comes back only at the boot's pass at 11:45, where ACME-1, which has
// waited for the cap's one slot since 10:30, takes it. ACME-2's done and its time in flight end at
// 11:10 all the same, and the slot-hours hold the 35 minutes it held the slot after its flight
// ended: ACME-2's 1.75 hours and ACME-1's hour, with no worker in a turn, beside 1h10m and 1h in
// flight.
func TestWorkDoneInsideADownSpanHoldsItsSlotUntilTheBoot(t *testing.T) {
	t.Parallel()
	for _, admission := range []string{
		"test-cap+cap=1", "legion-v19.57.3+cap=1", "legion-v20.42.5+cap=1", "legion-v22.14.1+cap=1", "main+cap=1",
	} {
		t.Run(admission, func(t *testing.T) {
			t.Parallel()
			w := fixtureWindow(t, 1,
				fixtureIssue(t, "ACME-1", "10:30", work(t, phase.Planning, "10:30", "11:30")),
				fixtureIssue(t, "ACME-2", "10:00", work(t, phase.Planning, "10:00", "11:10")))
			daemonDown(t, &w, "11:00", "11:45")
			got := runFixture(t, w, Options{Admission: admission, Merge: "recorded", Priority: "test-arrival", Seed: 1})
			requireIssues(t, got, map[string]IssueResult{
				"ACME-1": ran(t, "11:45", []string{"11:45-12:45"}, "12:45"),
				"ACME-2": ran(t, "10:00", []string{"10:00-11:45"}, "11:10"),
			})
			for _, row := range []struct {
				measure   string
				got, want float64
			}{
				{"inFlight.hours", got.Scorecard.InFlight.Hours, (70*time.Minute + time.Hour).Hours()},
				{"slotHours.noTurn", got.Scorecard.SlotHoursNoTurn, (105*time.Minute + time.Hour).Hours()},
				{"slotHours.inTurn", got.Scorecard.SlotHoursInTurn, 0},
			} {
				if math.Abs(row.got-row.want) > 1e-9 {
					t.Errorf("%s = %g; want %g", row.measure, row.got, row.want)
				}
			}
		})
	}
}

// The daemon's own rule moves a started parent into awaiting_children at a pass (admit's
// childrenWaits), so a down span of the daemon holds that stop until the boot, and the work under
// way runs through the span: ACME-2 hangs under ACME-1 at 11:30, inside the down span from 11:15
// to 12:00, and ACME-1's implementing, under way since 11:00, stops only at the boot, with an hour
// of its two left, and gives its slot back then for its child, which starts at 12:00 and is done at
// 14:00. The rest of the implementing runs from 14:00 to 15:00 and the testing to 16:00; a stop at
// 11:30 would have left an hour and a half to run. Under each recorded release and the tests' own
// rule no open child stops a started parent, so ACME-1 keeps its slot to its done at 14:00 and its
// child starts at the boot all the same.
func TestADownSpanHoldsTheStopOfAStartedParent(t *testing.T) {
	t.Parallel()
	kept := map[string]IssueResult{
		"ACME-1": ran(t, "10:00", []string{"10:00-14:00"}, "14:00"),
		"ACME-2": ran(t, "12:00", []string{"12:00-14:00"}, "14:00"),
	}
	for _, row := range []struct {
		admission string
		want      map[string]IssueResult
	}{
		{admission: "test-cap+cap=2", want: kept},
		{admission: "legion-v19.57.3", want: kept},
		{admission: "legion-v20.42.5", want: kept},
		{admission: "legion-v22.14.1", want: kept},
		{
			admission: "main",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-12:00", "14:00-16:00"}, "16:00"),
				"ACME-2": ran(t, "12:00", []string{"12:00-14:00"}, "14:00"),
			},
		},
	} {
		t.Run(row.admission, func(t *testing.T) {
			t.Parallel()
			w := startedParentFixture(t)
			daemonDown(t, &w, "11:15", "12:00")
			got := runFixture(t, w, Options{Admission: row.admission, Merge: "recorded", Priority: "rank", Seed: 1})
			requireIssues(t, got, row.want)
		})
	}
}

// The daemon takes in what happened while it was down at its boot, in order, and the pass of each
// fact runs as it does (admit's Apply), so an issue that leaves the workflow and comes back inside
// one down span gives back its old slot at the boot, at the pass of its leave, before its return
// is read; only a pause standing at the boot would hold that pass too. ACME-1 plans from 10:00 to
// 10:30, is parked at 11:10 and admitted again at 11:20, both inside the down span from 11:00 to
// 11:45, and plans for an hour; ACME-2 has waited since 10:15 for the cap's one slot. At the boot
// ACME-1's old slot comes back and ACME-2, first in the line by its arrival, takes it, so ACME-1's
// planning waits for ACME-2's done at 12:45.
func TestAnIssueBackInsideADownSpanGivesItsOldSlotBackAtTheBoot(t *testing.T) {
	t.Parallel()
	for _, admission := range []string{
		"test-cap+cap=1", "legion-v19.57.3+cap=1", "legion-v20.42.5+cap=1", "legion-v22.14.1+cap=1", "main+cap=1",
	} {
		t.Run(admission, func(t *testing.T) {
			t.Parallel()
			back := fixtureIssue(t, "ACME-1", "10:00",
				work(t, phase.Planning, "10:00", "10:30"), work(t, phase.Planning, "11:20", "12:20"))
			back.Timeline.Entries = []window.Entry{
				{At: at(t, "10:00"), Tree: "ACME-1", Generation: 1},
				{At: at(t, "11:20"), Tree: "ACME-1", Generation: 2, Reopen: true},
			}
			back.Timeline.Leaves = []window.Leave{{At: at(t, "11:10"), Status: "backlog"}, {At: at(t, "12:20"), Status: "done"}}
			back.Status = append(back.Status, window.StatusAt{At: at(t, "11:10"), Status: "backlog"},
				window.StatusAt{At: at(t, "11:20"), Status: "todo"})
			w := fixtureWindow(t, 1, back, fixtureIssue(t, "ACME-2", "10:15", work(t, phase.Planning, "10:15", "11:15")))
			daemonDown(t, &w, "11:00", "11:45")
			got := runFixture(t, w, Options{Admission: admission, Merge: "recorded", Priority: "test-arrival", Seed: 1})
			requireIssues(t, got, map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-11:45", "12:45-13:45"}, "13:45"),
				"ACME-2": ran(t, "11:45", []string{"11:45-12:45"}, "12:45"),
			})
		})
	}
}
