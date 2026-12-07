package sim

import (
	"math"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// projectPause is a pause of the project from one moment of the fixtures' day until another, ""
// being a pause the window's reach never ends.
func projectPause(t *testing.T, from, until string) []window.PauseSpan {
	t.Helper()
	return []window.PauseSpan{{Pause: 1, Reason: "maintenance", From: at(t, from), To: moment(t, until)}}
}

// pauseFixture is a window whose project is paused from 11:00 until until, a moment between the
// window's ticks at 10:00 and 12:00 where it is 11:45, so that only the resume's own pass can start
// anything then. ACME-1 reaches the line at 11:30, inside the pause, and plans for an hour; ACME-2
// plans from 10:00 to 10:30, and its implementing falls due at 11:15, inside the pause; ACME-3
// plans from 10:30 to 12:30, through the pause.
func pauseFixture(t *testing.T, slots int, until string) window.Window {
	t.Helper()
	w := fixtureWindow(t, slots,
		fixtureIssue(t, "ACME-1", "11:30", work(t, phase.Planning, "11:30", "12:30")),
		fixtureIssue(t, "ACME-2", "10:00",
			work(t, phase.Planning, "10:00", "10:30"), work(t, phase.Implementing, "11:15", "12:15")),
		fixtureIssue(t, "ACME-3", "10:30", work(t, phase.Planning, "10:30", "12:30")))
	w.Pauses = projectPause(t, "11:00", until)
	return w
}

// A project's pause holds every start until its resume, under every admission rule, since the
// pause is a fact of the record and no choice of a rule (R2, R10): ACME-1, which reaches the line
// at 11:30, and ACME-2's implementing, due at 11:15, both start at the resume at 11:45, which runs
// a pass of its own between two ticks. The resume's pass is the pass of a fact, so a rule that
// admits by signals, under which the pass of a tick starts nothing below P0, starts both there
// too. The work under way runs through the pause at its recorded length: ACME-3's planning ends
// at 12:30, as the record shows, with no time of the pause added.
func TestAProjectPauseHoldsEveryStartUntilItsResume(t *testing.T) {
	t.Parallel()
	for _, admission := range []string{
		"test-cap+cap=3", "legion-v19.57.3+cap=3", "legion-v20.42.5+cap=3", "legion-v22.14.1+cap=3", "main+cap=3",
		"main+cap=3+signals=ceiling",
	} {
		t.Run(admission, func(t *testing.T) {
			t.Parallel()
			got := runFixture(t, pauseFixture(t, 3, "11:45"), Options{
				Admission: admission, Merge: "recorded", Priority: "test-arrival", Seed: 1,
			})
			requireIssues(t, got, map[string]IssueResult{
				"ACME-1": ran(t, "11:45", []string{"11:45-12:45"}, "12:45"),
				"ACME-2": ran(t, "10:00", []string{"10:00-12:45"}, "12:45"),
				"ACME-3": ran(t, "10:30", []string{"10:30-12:30"}, "12:30"),
			})
		})
	}
}

// A pause holds the pass that gives back the slot of an issue that is done (admit's
// releaseSlots), under every admission rule: ACME-2 is done at 11:10, inside the pause, and its
// slot comes back only at the resume's pass at 11:45, where ACME-1, which has waited for the cap's
// one slot since 10:30, takes it. ACME-2's done and its time in flight end at 11:10 all the same,
// and the slot-hours hold the 35 minutes it held the slot after its flight ended: ACME-2's 1.75
// hours and ACME-1's hour, with no worker in a turn, beside 1h10m and 1h in flight.
func TestWorkDoneInsideAProjectPauseHoldsItsSlotUntilTheResume(t *testing.T) {
	t.Parallel()
	for _, admission := range []string{
		"test-cap+cap=1", "legion-v19.57.3+cap=1", "legion-v20.42.5+cap=1", "legion-v22.14.1+cap=1", "main+cap=1",
	} {
		t.Run(admission, func(t *testing.T) {
			t.Parallel()
			w := fixtureWindow(t, 1,
				fixtureIssue(t, "ACME-1", "10:30", work(t, phase.Planning, "10:30", "11:30")),
				fixtureIssue(t, "ACME-2", "10:00", work(t, phase.Planning, "10:00", "11:10")))
			w.Pauses = projectPause(t, "11:00", "11:45")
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

// A boot of the daemon inside a project's pause starts nothing, as the boot's own pass promotes
// nothing while the project is paused (admit's promoteHolds): ACME-1 reaches the line at 11:05,
// while the daemon is down and the project paused, and starts at the resume at 11:45, not at the
// boot at 11:20.
func TestABootInsideAProjectPauseStartsNothing(t *testing.T) {
	t.Parallel()
	w := fixtureWindow(t, 2, fixtureIssue(t, "ACME-1", "11:05", work(t, phase.Planning, "11:05", "12:05")))
	w.Pauses = projectPause(t, "10:50", "11:45")
	w.DownSpans = []window.Span{{From: at(t, "11:00"), To: at(t, "11:20")}}
	w.Boots = []window.Boot{{At: at(t, "11:20"), Started: at(t, "11:20")}}
	got := runFixture(t, w, Options{Admission: "test-cap+cap=2", Merge: "recorded", Priority: "test-arrival", Seed: 1})
	requireIssues(t, got, map[string]IssueResult{
		"ACME-1": ran(t, "11:45", []string{"11:45-12:45"}, "12:45"),
	})
}

// A P0 issue, which the daemon's own rule starts outside the cap, waits for the project's resume
// like any other (R10: every other hold on a start stays, a paused project among them): ACME-1 is
// P0 and reaches the line at 11:30, inside the pause, while ACME-2 holds the cap's one slot, and
// starts at the resume at 11:45.
func TestAP0IssueWaitsForTheProjectsResume(t *testing.T) {
	t.Parallel()
	holder := fixtureIssue(t, "ACME-2", "10:00", work(t, phase.Planning, "10:00", "14:00"))
	urgent := fixtureIssue(t, "ACME-1", "11:30", work(t, phase.Planning, "11:30", "12:30"))
	rank(t, holder, "P1", "a")
	rank(t, urgent, "P0", "b")
	w := fixtureWindow(t, 1, holder, urgent)
	w.Pauses = projectPause(t, "11:00", "11:45")
	got := runFixture(t, w, Options{Admission: "main+cap=1", Merge: "recorded", Priority: "priority-first", Seed: 1})
	requireIssues(t, got, map[string]IssueResult{
		"ACME-1": ran(t, "11:45", []string{"11:45-12:45"}, "12:45"),
		"ACME-2": ran(t, "10:00", []string{"10:00-14:00"}, "14:00"),
	})
}

// A pause the window's reach never ends holds every start from its own on: ACME-1 never starts,
// ACME-2's implementing, due inside the pause, never does, and ACME-3's planning, under way at the
// pause, runs to its recorded end and is done at 12:30 while the slot it held comes back at no
// pass at all.
func TestAnOpenProjectPauseHoldsEveryLaterStart(t *testing.T) {
	t.Parallel()
	got := runFixture(t, pauseFixture(t, 3, ""), Options{
		Admission: "test-cap+cap=3", Merge: "recorded", Priority: "test-arrival", Seed: 1,
	})
	requireIssues(t, got, map[string]IssueResult{
		"ACME-1": ran(t, "", nil, ""),
		"ACME-2": ran(t, "10:00", []string{"10:00-"}, ""),
		"ACME-3": ran(t, "10:30", []string{"10:30-"}, "12:30"),
	})
}

// The daemon's own rule moves a started parent into awaiting_children at a pass (admit's
// childrenWaits, which a paused project's pass never reaches), so a pause holds that stop too and
// the work under way runs through the pause: ACME-2 hangs under ACME-1 at 11:30, inside the pause
// from 11:15 to 12:00, and ACME-1's implementing, under way since 11:00, stops only at the resume,
// with an hour of its two left, and gives its slot back then for its child, which starts at 12:00
// and is done at 14:00. The rest of the implementing runs from 14:00 to 15:00 and the testing to
// 16:00; a stop at 11:30 would have left an hour and a half to run.
func TestAProjectPauseHoldsTheStopOfAStartedParent(t *testing.T) {
	t.Parallel()
	w := startedParentFixture(t)
	w.Pauses = projectPause(t, "11:15", "12:00")
	got := runFixture(t, w, Options{Admission: "main", Merge: "recorded", Priority: "rank", Seed: 1})
	requireIssues(t, got, map[string]IssueResult{
		"ACME-1": ran(t, "10:00", []string{"10:00-12:00", "14:00-16:00"}, "16:00"),
		"ACME-2": ran(t, "12:00", []string{"12:00-14:00"}, "14:00"),
	})
}

// The daemon's own rule gives back every slot of a tree whose root it admits again while the
// project is paused (admit's releaseTreeSlots), the slots the passes the pause held would have
// given back while the tree stood stopped; no recorded release did, so under each of them the tree
// comes back holding its old slots. ACME-1 parks at 12:00 and is admitted again at 13:00, inside
// the pause from 11:45 to 13:30, and its child ACME-2's testing falls due at 12:30.
//
// Under each recorded release ACME-2 keeps the slot it took at 10:00 through the pause, and tests
// on it from the resume at 13:30 to 16:00; ACME-1's slot comes back at the resume's pass, since it
// runs no work of its new generation. Under `main` ACME-1 gave its slot back at 10:00 for its open
// child (TestARootReadmittedWithNoWorkBringsItsTreeBackAtItsRecordedEntry says why), and the
// re-admission at 13:00 gives ACME-2's back, so ACME-2 takes a slot of its own at the resume.
func TestARootReadmittedInsideAProjectPauseGivesBackItsTreesSlotsOnlyUnderMain(t *testing.T) {
	t.Parallel()
	recorded := map[string]IssueResult{
		"ACME-1": ran(t, "09:00", []string{"09:00-13:30"}, ""),
		"ACME-2": ran(t, "10:00", []string{"10:00-16:00"}, "16:00"),
	}
	for _, row := range []struct {
		admission string
		want      map[string]IssueResult
	}{
		{admission: "legion-v19.57.3", want: recorded},
		{admission: "legion-v20.42.5", want: recorded},
		{admission: "legion-v22.14.1", want: recorded},
		{
			admission: "main",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "09:00", []string{"09:00-10:00"}, ""),
				"ACME-2": ran(t, "10:00", []string{"10:00-13:00", "13:30-16:00"}, "16:00"),
			},
		},
	} {
		t.Run(row.admission, func(t *testing.T) {
			t.Parallel()
			w := unworkedReopenFixture(t, "")
			w.Pauses = projectPause(t, "11:45", "13:30")
			got := runFixture(t, w, Options{Admission: row.admission, Merge: "recorded", Priority: "rank", Seed: 1})
			requireIssues(t, got, row.want)
		})
	}
}

// A run of a window whose project was paused names the assumption its measures rest on there, and
// a run of a window with no pause does not.
func TestARunNamesThePauseAssumptionOnlyForAPausedWindow(t *testing.T) {
	t.Parallel()
	const pauses = 32
	if numbers := AssumptionsOf(pauseFixture(t, 3, "11:45"), false, false); !slices.Contains(numbers, pauses) {
		t.Errorf("a run of a paused window names the assumptions %v; want %d among them", numbers, pauses)
	}
	w := pauseFixture(t, 3, "11:45")
	w.Pauses = nil
	if numbers := AssumptionsOf(w, false, false); slices.Contains(numbers, pauses) {
		t.Errorf("a run of a window with no pause names the assumptions %v; want no %d", numbers, pauses)
	}
}
