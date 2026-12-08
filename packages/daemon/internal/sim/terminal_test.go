package sim

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// Exhausting observed work is not evidence that the issue reached done. Moving a censored
// segment earlier must leave the issue in flight after the observed part has run out.
func TestExhaustedUnfinishedWorkDoesNotBecomeDone(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"censored", "implementation_ready", "held_merge"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			segment := work(t, phase.Implementing, "18:00", "19:00")
			if kind == "censored" {
				segment.End, segment.EndedBy = time.Time{}, "open"
			} else if kind == "held_merge" {
				segment.Phase, segment.EndedBy, segment.Outcome = "merging", "held_merge", "pull_request_merged"
			} else {
				segment.Outcome = "implementation_ready"
			}
			issue := fixtureIssue(t, "ACME-1", "10:00", segment)
			issue.Timeline.Leaves = nil
			w := fixtureWindow(t, 1, issue)
			got := runFixture(t, w, startedRun)
			if !got.Issues[issue.Key].Done.IsZero() || got.Scorecard.Done != 0 || got.Scorecard.WorkLeft != 1 {
				t.Errorf("exhausted %s work: done at %s, done=%d, workLeft=%d; want no done and workLeft=1",
					kind, clock(got.Issues[issue.Key].Done), got.Scorecard.Done, got.Scorecard.WorkLeft)
			}
			tl := runTimeline(t, w, startedRun)
			if count := inFlightAt(tl, at(t, "13:00")); count != 1 {
				t.Errorf("at 13:00, after the observed work ran out, inFlight=%d; want 1", count)
			}
		})
	}
}

// Each non-done leave ends flight and releases the slot, without counting a successful close.
func TestAWorkedStageParksWithoutBecomingDone(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "triage", "icebox"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			parked := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Implementing, "10:00", "11:00"))
			parked.Timeline.Leaves = []window.Leave{{At: at(t, "11:00"), Status: status}}
			parked.Status = append(parked.Status, window.StatusAt{At: at(t, "11:00"), Status: status})
			w := fixtureWindow(t, 1, parked)
			got := runFixture(t, w, startedRun)
			requireIssues(t, got, map[string]IssueResult{parked.Key: ran(t, "10:00", []string{"10:00-11:00"}, "")})
			if got.Scorecard.Done != 0 || got.Scorecard.WorkLeft != 0 || got.Scorecard.InFlight.Hours != 1 {
				t.Errorf("parked work: done=%d, workLeft=%d, inFlight.hours=%v; want 0, 0, 1",
					got.Scorecard.Done, got.Scorecard.WorkLeft, got.Scorecard.InFlight.Hours)
			}
		})
	}
}

// A Dispatch-only close after a worked stage parks is an external fact, not a success at the
// park. It stays at its recorded time whether the park is inside the window or before it.
func TestADispatchCloseAfterWorkedParkingKeepsItsOwnTime(t *testing.T) {
	t.Parallel()
	for _, span := range []struct{ from, to string }{{"10:00", "11:00"}, {"06:00", "07:00"}} {
		t.Run(span.from, func(t *testing.T) {
			t.Parallel()
			parked := fixtureIssue(t, "ACME-1", span.from, work(t, phase.Implementing, span.from, span.to))
			parked.Timeline.Leaves = []window.Leave{{At: at(t, span.to), Status: "backlog"}}
			parked.Status = append(parked.Status,
				window.StatusAt{At: at(t, span.to), Status: "backlog"},
				window.StatusAt{At: at(t, "15:00"), Status: "done"})
			w := fixtureWindow(t, 1, parked)
			tl := runTimeline(t, w, startedRun)
			if done := tl.Issues[parked.Key].Done; !done.Equal(at(t, "15:00")) {
				t.Errorf("Dispatch close counted at %s; want 15:00", clock(done))
			}
			earlier := tl
			earlier.To = at(t, "14:00")
			if got := Measure(earlier).Done; got != 0 {
				t.Errorf("before Dispatch closed it, done=%d; want 0", got)
			}
			if got := Measure(tl).Done; got != 1 {
				t.Errorf("after Dispatch closed it, done=%d; want 1", got)
			}
		})
	}
}

// The worked counterpart of an issue that Dispatch shows leaving done after the daemon's close
// and reaching done again (TestDoneCountsTheIssuesThatStoodInTheLineAtTheirLastClose): the last
// close counts on the record and on a run alike. ACME-1 implements from 10:00 to 11:00 and the
// daemon takes it out of the workflow at done then; a person moves it back to in_progress in
// Dispatch at 11:30 and to done again at 12:00, which no daemon line shows. The record and a run
// that moves nothing count it done at 12:00, and neither counts it done at 11:45.
func TestALaterDispatchCloseAfterAWorkedCloseCountsAsOnTheRecord(t *testing.T) {
	t.Parallel()
	issue := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Implementing, "10:00", "11:00"))
	issue.Status = append(issue.Status,
		window.StatusAt{At: at(t, "11:00"), Status: "done"},
		window.StatusAt{At: at(t, "11:30"), Status: "in_progress"},
		window.StatusAt{At: at(t, "12:00"), Status: "done"})
	w := fixtureWindow(t, 1, issue)
	for _, side := range []struct {
		name string
		tl   Timeline
	}{{"the record", recordTimeline(w)}, {"the run", runTimeline(t, w, startedRun)}} {
		if done := side.tl.Issues[issue.Key].Done; !done.Equal(at(t, "12:00")) {
			t.Errorf("%s counts ACME-1 done at %s; want 12:00, its last close", side.name, clock(done))
		}
		earlier := side.tl
		earlier.To = at(t, "11:45")
		if got := Measure(earlier).Done; got != 0 {
			t.Errorf("before its last close, %s gives done=%d; want 0", side.name, got)
		}
	}
}

// A standing blocked_by link holds its waiter's first start until its blocker closes, the close a
// link wait reads (run.blockerDone): a blocker leaving the workflow is no close of itself, and the
// close of a blocker of the project is a Dispatch event the daemon's pass follows at once
// (run.linkTurned). ACME-1 reaches the line at 09:00 for an hour of planning and stands blocked by
// ACME-2 from then on. Ticks are hourly, and no other admission event coincides with the 14:15
// close. Where ACME-2 plans from 09:00 to 11:00 and closes as it leaves, ACME-1 takes its
// first slot in that pass. Where ACME-2 parks in backlog at 11:00 and Dispatch closes it at 14:15,
// or Dispatch alone closes it at 14:15 with no work of it, ACME-1 takes its first slot at 14:15.
// Where ACME-2 parks and never closes, or the window holds no record of it, ACME-1 never starts. A
// blocker of another project reaches the daemon at its controller tick's re-read of Dispatch, so
// its close at 14:15 starts ACME-1 at the tick of 15:00. Every rule a recorded window runs under
// reads the link of an issue at admitted, so each gives these starts.
func TestAStandingLinkHoldsAFirstStartUntilItsBlockerCloses(t *testing.T) {
	t.Parallel()
	worked := func(t *testing.T, parks bool, closed string) *window.Issue {
		t.Helper()
		blocker := fixtureIssue(t, "ACME-2", "09:00", work(t, phase.Planning, "09:00", "11:00"))
		if parks {
			blocker.Timeline.Leaves[0].Status = "backlog"
			blocker.Status = append(blocker.Status, window.StatusAt{At: at(t, "11:00"), Status: "backlog"})
		}
		if closed != "" {
			blocker.Status = append(blocker.Status, window.StatusAt{At: at(t, closed), Status: "done"})
		}
		return blocker
	}
	for _, row := range []struct {
		name            string
		issue           func(t *testing.T) *window.Issue
		waiter, blocker IssueResult
	}{
		{
			name:    "the blocker closes as it leaves",
			issue:   func(t *testing.T) *window.Issue { return worked(t, false, "") },
			waiter:  ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
			blocker: ran(t, "09:00", []string{"09:00-11:00"}, "11:00"),
		},
		{
			name:    "Dispatch closes the parked blocker between ticks",
			issue:   func(t *testing.T) *window.Issue { return worked(t, true, "14:15") },
			waiter:  ran(t, "14:15", []string{"14:15-15:15"}, "15:15"),
			blocker: ran(t, "09:00", []string{"09:00-11:00"}, ""),
		},
		{
			name:    "the parked blocker never closes",
			issue:   func(t *testing.T) *window.Issue { return worked(t, true, "") },
			waiter:  ran(t, "", nil, ""),
			blocker: ran(t, "09:00", []string{"09:00-11:00"}, ""),
		},
		{
			name:    "Dispatch closes a blocker with no work between ticks",
			issue:   func(t *testing.T) *window.Issue { return waitFactIssue(t, "ACME-2", "14:15") },
			waiter:  ran(t, "14:15", []string{"14:15-15:15"}, "15:15"),
			blocker: ran(t, "", nil, ""),
		},
		{
			name: "Dispatch closes a blocker of another project between ticks",
			issue: func(t *testing.T) *window.Issue {
				blocker := waitFactIssue(t, "OTHER-2", "14:15")
				blocker.Project = "OTHER"
				return blocker
			},
			waiter:  ran(t, "15:00", []string{"15:00-16:00"}, "16:00"),
			blocker: ran(t, "", nil, ""),
		},
		{
			name:   "the window holds no record of the blocker",
			waiter: ran(t, "", nil, ""),
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			waiter := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Planning, "09:00", "10:00"))
			w := fixtureWindow(t, 2, waiter)
			w.TickInterval = window.Duration(time.Hour)
			want := map[string]IssueResult{waiter.Key: row.waiter}
			blocks := "ACME-2"
			if row.issue != nil {
				blocker := row.issue(t)
				blocks = blocker.Key
				w.Issues[blocker.Key] = blocker
				want[blocker.Key] = row.blocker
			}
			waiter.BlockedBy = []window.BlockLink{{Blocker: blocks, From: at(t, "09:00")}}
			for _, admission := range recordedReleases {
				t.Run(admission, func(t *testing.T) {
					t.Parallel()
					got := runFixture(t, w, Options{Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1})
					requireIssues(t, got, want)
				})
			}
		})
	}
}

// Dispatch reopening a blocker after its close holds its links again until its next close, as the
// record reads a link at each moment from Dispatch's status (raw's linkWaits), while the close the
// run counts done stays the last one (run.doneOf). ACME-2 plans from 09:00 to 11:00, the daemon
// takes it out of the workflow at done then, and a person moves it back to in_progress in Dispatch
// and to done again later, which no daemon line shows.
//
// Its first waiter, ACME-1, at the line from 09:00, starts at the close of 11:00 and is done
// before the reopening at 12:30; ACME-3, reaching the line at 12:45 with ACME-2 reopened, takes no
// slot until the next close at 14:15, between ticks, and takes its first then.
//
// A waiter at work through the reopening, ACME-1 at admitted from 09:00 to 15:00 linked from
// 10:00, waits on ACME-2 from 10:00 to the close at 11:00 and again from the reopening at 11:30 to
// the close at 12:15, each wait ended by blocker_done. Release 20.42.5 gives the slot back for a
// link wait while the work goes on, so ACME-1 holds it from 09:00 to 10:00, from 11:00 to the
// reopening at 11:30, and from the close at 12:15 to its done at 15:00. ACME-2 counts done at
// 12:15, its last close.
func TestADispatchReopeningOfAClosedBlockerHoldsItsLinksUntilItsNextClose(t *testing.T) {
	t.Parallel()
	blocker := func(t *testing.T, reopened, closed string) *window.Issue {
		t.Helper()
		in := fixtureIssue(t, "ACME-2", "09:00", work(t, phase.Planning, "09:00", "11:00"))
		in.Status = append(in.Status,
			window.StatusAt{At: at(t, "11:00"), Status: "done"},
			window.StatusAt{At: at(t, reopened), Status: "in_progress"},
			window.StatusAt{At: at(t, closed), Status: "done"})
		return in
	}
	t.Run("first starts", func(t *testing.T) {
		t.Parallel()
		first := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Planning, "09:00", "10:00"))
		first.BlockedBy = []window.BlockLink{{Blocker: "ACME-2", From: at(t, "09:00")}}
		later := fixtureIssue(t, "ACME-3", "12:45", work(t, phase.Planning, "12:45", "13:45"))
		later.BlockedBy = []window.BlockLink{{Blocker: "ACME-2", From: at(t, "12:45")}}
		w := fixtureWindow(t, 2, first, blocker(t, "12:30", "14:15"), later)
		w.TickInterval = window.Duration(time.Hour)
		for _, admission := range recordedReleases {
			t.Run(admission, func(t *testing.T) {
				t.Parallel()
				got := runFixture(t, w, Options{Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1})
				requireIssues(t, got, map[string]IssueResult{
					"ACME-1": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
					"ACME-2": ran(t, "09:00", []string{"09:00-11:00"}, "11:00"),
					"ACME-3": ran(t, "14:15", []string{"14:15-15:15"}, "15:15"),
				})
			})
		}
	})
	t.Run("link waits, slots and the counted close", func(t *testing.T) {
		t.Parallel()
		waiter := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Admitted, "09:00", "15:00"))
		waiter.Gates = openedGate(t, "09:00")
		waiter.BlockedBy = []window.BlockLink{{Blocker: "ACME-2", From: at(t, "10:00")}}
		w := fixtureWindow(t, 2, waiter, blocker(t, "11:30", "12:15"))
		opts := Options{Admission: "legion-v20.42.5", Merge: "recorded", Priority: "rank", Seed: 1}
		got := runFixture(t, w, opts)
		requireIssues(t, got, map[string]IssueResult{
			"ACME-1": ran(t, "09:00", []string{"09:00-10:00", "11:00-11:30", "12:15-15:00"}, "15:00"),
			"ACME-2": ran(t, "09:00", []string{"09:00-11:00"}, "11:00"),
		})
		requireWaitHours(t, got.Scorecard, map[string]WaitHours{EndedByBlockerDone: {Count: 2, Hours: 1.75}})
		if done := runTimeline(t, w, opts).Issues["ACME-2"].Done; !done.Equal(at(t, "12:15")) {
			t.Errorf("the run counts ACME-2 done at %s; want 12:15, its last close", clock(done))
		}
	})
	t.Run("a second native close after reopening keeps its own time", func(t *testing.T) {
		t.Parallel()
		in := blocker(t, "11:30", "12:15")
		closed := at(t, "12:15").Add(56320 * time.Nanosecond)
		in.Timeline.Moves = []window.PhaseMove{{At: at(t, "12:15"), From: string(phase.Merging), To: string(phase.Done)}}
		in.Timeline.Leaves = append(in.Timeline.Leaves, window.Leave{At: closed, Status: "done"})
		waiter := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Planning, "09:00", "10:00"))
		waiter.BlockedBy = []window.BlockLink{{Blocker: in.Key, From: at(t, "09:00")}}
		w := fixtureWindow(t, 2, waiter, in)
		opts := Options{Admission: "legion-v19.57.3", Merge: "recorded", Priority: "rank", Seed: 1}
		requireIssues(t, runFixture(t, w, opts), map[string]IssueResult{
			waiter.Key: ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
			in.Key:     ran(t, "09:00", []string{"09:00-11:00"}, "11:00"),
		})
		if done := runTimeline(t, w, opts).Issues[in.Key].Done; !done.Equal(closed) {
			t.Errorf("the run counts the reopened blocker done at %s; want its second native close %s", done, closed)
		}
	})
}

// A move to done, its matching daemon leave and a late same-value Dispatch write are one close.
// ACME-2 arrives at 08:00 with recorded planning from 10:00 to 11:00. Its stage exits at the move
// to done at 11:00; the leave follows with either no gap, a microsecond-scale gap or a full second.
// Running the work earlier closes ACME-2 at 09:00 and starts its waiter then. Neither the later
// leave nor the Dispatch write may pin the run's counted Done to the recorded calendar or open
// a post-completion link wait. The record itself still counts its latest native close.
func TestAMatchingDoneMoveAndLeaveMoveWithSimulatedCompletion(t *testing.T) {
	t.Parallel()
	for _, gap := range []time.Duration{0, 56320 * time.Nanosecond, time.Second} {
		t.Run(gap.String(), func(t *testing.T) {
			t.Parallel()
			blocker := fixtureIssue(t, "ACME-2", "08:00", work(t, phase.Planning, "10:00", "11:00"))
			closed := at(t, "11:00").Add(gap)
			blocker.Timeline.Moves = []window.PhaseMove{
				{At: at(t, "11:00"), From: string(phase.Planning), To: string(phase.Done)},
			}
			blocker.Timeline.Leaves = []window.Leave{{At: closed, Status: "done"}}
			blocker.Status = append(blocker.Status, window.StatusAt{At: closed.Add(time.Second), Status: "done"})
			waiter := fixtureIssue(t, "ACME-1", "08:00", work(t, phase.Planning, "08:00", "09:00"))
			waiter.BlockedBy = []window.BlockLink{{Blocker: blocker.Key, From: at(t, "08:00")}}
			w := fixtureWindow(t, 2, waiter, blocker)
			got := runFixture(t, w, startedRun)
			requireIssues(t, got, map[string]IssueResult{
				waiter.Key:  ran(t, "09:00", []string{"09:00-10:00"}, "10:00"),
				blocker.Key: ran(t, "08:00", []string{"08:00-09:00"}, "09:00"),
			})
			requireWaitHours(t, got.Scorecard, nil)
			tl := runTimeline(t, w, startedRun)
			if done := tl.Issues[blocker.Key].Done; !done.Equal(at(t, "09:00")) {
				t.Errorf("simulated Done is pinned to %s; want 09:00, when the run completed the work", done)
			}
			tl.To = at(t, "10:30")
			if done := Measure(tl).Done; done != 2 {
				t.Errorf("by 10:30 the run counts %d issues done; want both simulated completions", done)
			}
			if done := recordTimeline(w).Issues[blocker.Key].Done; !done.Equal(closed) {
				t.Errorf("the record counts Done at %s; want its latest native close %s", done, closed)
			}
		})
	}
}

// A slot holder whose kept link stands on a blocker that has not closed reads issue, not idle, as
// a link wait reads that blocker (run.blockerDone), whether the blocker has left the workflow or
// the window holds no record of it. In idleFixture ACME-1 and ACME-2 pause their work from 11:00
// to 13:00 holding their slots, here linked blocked by ACME-9 from 10:30, which plans from 09:00
// to 12:15 and parks in backlog then. With ACME-9 parked, both read issue at ACME-4's arrival at
// 12:30, the idle share stays at zero and ACME-4 starts then, as it does under a link whose
// blocker never ran (TestAKeptLinkWaitDoesNotCountAsIdleForSignalAdmission); Dispatch's close of
// ACME-9 at 12:45 comes after that start. A run that read the park, or the missing record, as a
// close would read both holders idle from 11:00 and hold ACME-4's start to 13:00.
func TestAKeptLinkOnAnUnclosedBlockerKeepsItsHoldersFromReadingIdle(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, closed string
		missing      bool
	}{
		{name: "Dispatch closes the parked blocker after the arrival", closed: "12:45"},
		{name: "the parked blocker never closes"},
		{name: "the window holds no record of the blocker", missing: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := idleFixture(t)
			want := map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-16:00"}, "16:00"),
				"ACME-2": ran(t, "10:00", []string{"10:00-16:00"}, "16:00"),
				"ACME-3": ran(t, "10:00", []string{"10:00-16:00"}, "16:00"),
				"ACME-4": ran(t, "12:30", []string{"12:30-13:30"}, "13:30"),
			}
			if !row.missing {
				blocker := fixtureIssue(t, "ACME-9", "09:00", work(t, phase.Planning, "09:00", "12:15"))
				blocker.Timeline.Leaves[0].Status = "backlog"
				blocker.Status = append(blocker.Status, window.StatusAt{At: at(t, "12:15"), Status: "backlog"})
				if row.closed != "" {
					blocker.Status = append(blocker.Status, window.StatusAt{At: at(t, row.closed), Status: "done"})
				}
				w.Issues[blocker.Key] = blocker
				want[blocker.Key] = ran(t, "09:00", []string{"09:00-12:15"}, "")
			}
			for _, key := range []string{"ACME-1", "ACME-2"} {
				w.Issues[key].BlockedBy = []window.BlockLink{{Blocker: "ACME-9", From: at(t, "10:30")}}
			}
			got := runFixture(t, w, Options{
				Admission: "legion-v19.57.3+cap=4+signals=ceiling+limit.idle=0.5",
				Merge:     "recorded", Priority: "rank", Seed: 1,
			})
			requireIssues(t, got, want)
		})
	}
}

func TestAParkedStageDoesNotBlockItsReopenedWork(t *testing.T) {
	t.Parallel()
	issue := fixtureIssue(t, "ACME-1", "10:00",
		work(t, phase.Implementing, "10:00", "11:00"),
		work(t, phase.Implementing, "12:00", "12:30"))
	issue.Timeline.Entries = []window.Entry{
		{At: at(t, "10:00"), Tree: issue.Key, Generation: 1},
		{At: at(t, "12:00"), Tree: issue.Key, Generation: 2, Reopen: true},
	}
	issue.Timeline.Leaves = []window.Leave{
		{At: at(t, "11:00"), Status: "backlog"},
		{At: at(t, "12:30"), Status: "done"},
	}
	w := fixtureWindow(t, 1, issue)
	tl := runTimeline(t, w, startedRun)
	if got := inFlightAt(tl, at(t, "11:30")); got != 0 {
		t.Errorf("parked issue inFlight=%d; want 0", got)
	}
	if got := inFlightAt(tl, at(t, "12:15")); got != 1 {
		t.Errorf("reopened issue inFlight=%d; want 1", got)
	}
	requireIssues(t, runFixture(t, w, startedRun), map[string]IssueResult{
		issue.Key: ran(t, "10:00", []string{"10:00-11:00", "12:00-12:30"}, "12:30"),
	})
}

// A park leaves the workflow at its own moment whatever queue stay of its stage still stands:
// the daemon gives back the slot of an issue that has left the workflow (record.NeedsSlot),
// whatever its pull request does in the queue, and the stay plays on in its queue apart from the
// issue, whose next stage it holds nothing of. ACME-1 implements from 10:00 to 11:00, and its
// pull request 10 stands in the queue from 10:30 to 12:00, where a person takes it out; the
// record parks ACME-1 at backlog at 11:00 and opens it again at 11:30 for an hour of work, done
// at 12:30. The run parks it at 11:00 with its slot, starts it again at 11:30 and has it done at
// 12:30, while the stay leaves the queue at 12:00 as recorded.
func TestAParkLeavesWhateverQueueStayOfItsStageStillStands(t *testing.T) {
	t.Parallel()
	issue := fixtureIssue(t, "ACME-1", "10:00",
		work(t, phase.Implementing, "10:00", "11:00"),
		work(t, phase.Implementing, "11:30", "12:30"))
	issue.Timeline.Entries = []window.Entry{
		{At: at(t, "10:00"), Tree: issue.Key, Generation: 1},
		{At: at(t, "11:30"), Tree: issue.Key, Generation: 2, Reopen: true},
	}
	issue.Timeline.Leaves = []window.Leave{{At: at(t, "11:00"), Status: "backlog"}, {At: at(t, "12:30"), Status: "done"}}
	w := queuedPull(t, issue, queueStay(t, "10:30", "12:00", "dequeued"))
	requireIssues(t, runFixture(t, w, startedRun), map[string]IssueResult{
		issue.Key: ran(t, "10:00", []string{"10:00-11:00", "11:30-12:30"}, "12:30"),
	})
	requireStays(t, w, startedRun, "10:30:00-12:00:00 removed:dequeued")
}

// Unfinished work enters the window in the state the record shows it in (assumption 6), however
// much of it the record shows run: neither an unfinished piece entered while still running nor one
// whose observed work all ended before the window's start is done, since the record gives no exit.
func TestWindowInitializationKeepsUnfinishedWorkApartFromItsFallback(t *testing.T) {
	t.Parallel()
	for _, each := range []struct {
		end, done string
		left      int
	}{
		{"09:00", "", 1},
		// The record still holds this issue in flight at 08:00 with no exit. Ending its
		// observed work at 07:00 does not prove completion, so its work remains left.
		{"07:00", "", 1},
	} {
		t.Run(each.end, func(t *testing.T) {
			t.Parallel()
			segment := work(t, phase.Implementing, "06:00", each.end)
			segment.Outcome = "implementation_ready"
			issue := fixtureIssue(t, "ACME-1", "06:00", segment)
			issue.Timeline.Leaves = nil
			issue.Timeline.Slots = []window.SlotSpan{{Start: at(t, "06:00")}}
			got := runFixture(t, fixtureWindow(t, 1, issue), startedRun)
			if done := got.Issues[issue.Key].Done; !done.Equal(moment(t, each.done)) {
				t.Errorf("done at %s; want %s", clock(done), clock(moment(t, each.done)))
			}
			if got.Scorecard.WorkLeft != each.left {
				t.Errorf("workLeft=%d; want %d", got.Scorecard.WorkLeft, each.left)
			}
		})
	}
}

// A close after the last worker segment is still part of that stage. The run keeps the gap
// after the work, rather than treating the worker's end as the close itself.
func TestAStageKeepsItsTerminalBoundaryAfterItsLastWork(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"done", "backlog"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			issue := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Implementing, "10:00", "11:00"))
			issue.Timeline.Leaves = []window.Leave{{At: at(t, "12:00"), Status: status}}
			w := fixtureWindow(t, 1, issue)
			tl := runTimeline(t, w, startedRun)
			if got := inFlightAt(tl, at(t, "11:30")); got != 1 {
				t.Errorf("before its %s leave, inFlight=%d; want 1", status, got)
			}
			if got := inFlightAt(tl, at(t, "12:30")); got != 0 {
				t.Errorf("after its %s leave, inFlight=%d; want 0", status, got)
			}
			done := ""
			if status == "done" {
				done = "12:00"
			}
			requireIssues(t, runFixture(t, w, startedRun), map[string]IssueResult{
				issue.Key: ran(t, "10:00", []string{"10:00-12:00"}, done),
			})
		})
	}
}

func TestADispatchCloseAfterParkingCannotPrecedeMovedWork(t *testing.T) {
	t.Parallel()
	issue := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Implementing, "10:00", "11:00"))
	issue.Timeline.Leaves = []window.Leave{{At: at(t, "11:00"), Status: "backlog"}}
	issue.Status = append(issue.Status, window.StatusAt{At: at(t, "11:00"), Status: "backlog"},
		window.StatusAt{At: at(t, "15:00"), Status: "done"})
	issue.Holds = []window.HoldSpan{{Start: at(t, "10:00"), End: at(t, "16:00")}}
	tl := runTimeline(t, fixtureWindow(t, 1, issue), startedRun)
	if done := tl.Issues[issue.Key].Done; !done.Equal(at(t, "17:00")) {
		t.Errorf("done at %s; want 17:00, after the moved work", clock(done))
	}
}

func TestAStageReadsTerminalFactsWithoutInferringSuccessFromLength(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"phase done", "Dispatch done", "Dispatch park", "merged outcome"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			segment := work(t, phase.Implementing, "10:00", "11:00")
			if source == "merged outcome" {
				segment.Outcome = "pull_request_merged"
			}
			issue := fixtureIssue(t, "ACME-1", "10:00", segment)
			issue.Timeline.Leaves = nil
			switch source {
			case "phase done":
				issue.Timeline.Moves = []window.PhaseMove{{
					At: at(t, "11:00"), From: "implementing", To: "done", Trigger: "pull_request_merged",
				}}
			case "Dispatch done":
				issue.Status = append(issue.Status, window.StatusAt{At: at(t, "11:00"), Status: "done"})
			case "Dispatch park":
				issue.Status = append(issue.Status, window.StatusAt{At: at(t, "11:00"), Status: "backlog"})
			}
			done := "11:00"
			if source == "Dispatch park" {
				done = ""
			}
			got := runFixture(t, fixtureWindow(t, 1, issue), startedRun)
			requireIssues(t, got, map[string]IssueResult{
				issue.Key: ran(t, "10:00", []string{"10:00-11:00"}, done),
			})
			if got.Scorecard.WorkLeft != 0 {
				t.Errorf("workLeft=%d after the known exit; want 0", got.Scorecard.WorkLeft)
			}
		})
	}
}

func TestWindowEntryKeepsAKnownParkAfterAlreadyObservedWork(t *testing.T) {
	t.Parallel()
	issue := fixtureIssue(t, "ACME-1", "06:00", work(t, phase.Implementing, "06:00", "07:00"))
	issue.Timeline.Leaves = []window.Leave{{At: at(t, "09:00"), Status: "backlog"}}
	issue.Timeline.Slots = []window.SlotSpan{{Start: at(t, "06:00"), End: at(t, "09:00")}}
	w := fixtureWindow(t, 1, issue)
	got := runFixture(t, w, startedRun)
	requireIssues(t, got, map[string]IssueResult{
		issue.Key: ran(t, "", []string{"08:00-09:00"}, ""),
	})
	if got.Scorecard.Done != 0 || got.Scorecard.WorkLeft != 0 {
		t.Errorf("known park: done=%d, workLeft=%d; want neither", got.Scorecard.Done, got.Scorecard.WorkLeft)
	}
	tl := runTimeline(t, w, startedRun)
	if got := inFlightAt(tl, at(t, "08:30")); got != 1 {
		t.Errorf("before the recorded park, inFlight=%d; want 1", got)
	}
}

// queuedClose is a window whose ACME-1 works 10:00 to 11:00 in the record, has one queue stay
// of its pull request from entered to exited, and leaves the workflow at done at closed. The
// issue reaches the line at todo and a hold, where held is true, stops its start until 11:00.
func queuedClose(t *testing.T, todo, entered, exited, closed string, held bool) window.Window {
	t.Helper()
	issue := fixtureIssue(t, "ACME-1", todo, work(t, phase.Implementing, "10:00", "11:00"))
	issue.Timeline.Leaves = []window.Leave{{At: at(t, closed), Status: "done"}}
	if held {
		issue.Holds = []window.HoldSpan{{Start: at(t, todo), End: at(t, "11:00")}}
	}
	return queuedPull(t, issue, queueStay(t, entered, exited, "merged"))
}

// A recorded close keeps the time the record shows after the last obligation of its stage: the
// end of the last work segment or the exit of the last queue stay, whichever is later. A queue
// stay that ended before the work keeps the whole gap after the work. A queue stay after the
// work keeps the stage open until its entry and exit, and then only the gap that remains. Under
// the recorded merge rule a stay leaves at its recorded exit, or at its entry where the run
// enters it later than that, so moving the work moves the last obligation and the close follows
// it once.
func TestAQueuedStageClosesAfterItsLastObligationAndTheResidualGap(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                                string
		todo, entered, exited, closed, done string
		held                                bool
		inFlight                            map[string]int
	}{
		{
			// The stay ends at 10:30, inside the work, so the hour from 11:00 to the close
			// stays.
			name: "a queue stay before the work's end", todo: "10:00",
			entered: "10:15", exited: "10:30", closed: "12:00", done: "12:00",
			inFlight: map[string]int{"11:30": 1, "12:30": 0},
		},
		{
			// The work runs 11:00 to 12:00 and the stay enters and leaves at 11:15. The work
			// is the last obligation, so the close is the hour after 12:00.
			name: "a queue stay before the work's end, the work moved later", todo: "10:00", held: true,
			entered: "10:15", exited: "10:30", closed: "12:00", done: "13:00",
		},
		{
			// The work runs 09:00 to 10:00 and the stay enters at 09:15 and leaves at its
			// recorded 10:30. The stay is now the last obligation, so the close is the hour
			// after 10:30.
			name: "a queue stay before the work's end, the work moved earlier", todo: "09:00",
			entered: "10:15", exited: "10:30", closed: "12:00", done: "11:30",
		},
		{
			// The stay enters at 11:30, after the work, and leaves at 11:45. The stage stays
			// open until then, and the close follows a quarter of an hour later.
			name: "a queue stay after the work's end", todo: "10:00",
			entered: "11:30", exited: "11:45", closed: "12:00", done: "12:00",
			inFlight: map[string]int{"11:15": 1, "11:50": 1, "12:05": 0},
		},
		{
			// The work runs 11:00 to 12:00, and the stay enters at 12:30 and leaves at once.
			// The close is a quarter of an hour after that exit, not an hour after the work.
			name: "a queue stay after the work's end, the work moved later", todo: "10:00", held: true,
			entered: "11:30", exited: "11:45", closed: "12:00", done: "12:45",
			inFlight: map[string]int{"12:15": 1, "12:40": 1, "12:50": 0},
		},
		{
			// The work runs 09:00 to 10:00, and the stay enters at 10:30 and leaves at its
			// recorded 11:45. The close is a quarter of an hour after that exit.
			name: "a queue stay after the work's end, the work moved earlier", todo: "09:00",
			entered: "11:30", exited: "11:45", closed: "12:00", done: "12:00",
			inFlight: map[string]int{"10:15": 1, "11:50": 1, "12:05": 0},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := queuedClose(t, row.todo, row.entered, row.exited, row.closed, row.held)
			got := runFixture(t, w, startedRun)
			if done := got.Issues["ACME-1"].Done; !done.Equal(at(t, row.done)) {
				t.Errorf("ACME-1 was done at %s; want %s", clock(done), row.done)
			}
			tl := runTimeline(t, w, startedRun)
			for moment, want := range row.inFlight {
				if count := inFlightAt(tl, at(t, moment)); count != want {
					t.Errorf("at %s inFlight=%d; want %d", moment, count, want)
				}
			}
		})
	}
}

// A queue stay that stands in the queue at the window's start is an obligation of the stage
// that holds it, as a stay the stage's work places is. Here the work ran 06:00 to 07:00, before
// the window's start at 08:00, and the pull request stood in the queue from 06:30 to 08:30. The
// stay is the last obligation, so the close keeps only the recorded time after its exit.
func TestAStayStandingAtTheWindowsStartIsAnObligationOfItsStage(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		closed   string
		inFlight map[string]int
	}{
		{closed: "08:30", inFlight: map[string]int{"08:15": 1, "08:45": 0}},
		{closed: "09:00", inFlight: map[string]int{"08:45": 1, "09:15": 0}},
	} {
		t.Run(row.closed, func(t *testing.T) {
			t.Parallel()
			w := queuedClose(t, "06:00", "06:30", "08:30", row.closed, false)
			w.Issues["ACME-1"].Timeline.Segments = []window.WorkSegment{work(t, phase.Implementing, "06:00", "07:00")}
			got := runFixture(t, w, startedRun)
			if done := got.Issues["ACME-1"].Done; !done.Equal(at(t, row.closed)) {
				t.Errorf("ACME-1 was done at %s; want %s", clock(done), row.closed)
			}
			tl := runTimeline(t, w, startedRun)
			for moment, want := range row.inFlight {
				if count := inFlightAt(tl, at(t, moment)); count != want {
					t.Errorf("at %s inFlight=%d; want %d", moment, count, want)
				}
			}
		})
	}
}
