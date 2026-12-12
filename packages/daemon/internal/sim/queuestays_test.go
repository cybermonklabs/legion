package sim

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// This file holds the tests of whose each stay of a pull request in a merge queue is: a stay the
// work of a stage of its issue brings moves with that work, every other stay enters at the moment
// the record shows, and a pull request stands in its queue once at a time, each stay in its turn.

// queuedPull is a window of the fixtures' day, under a cap of one slot, whose one issue has the
// one pull request 10 of conflictRepo, with the stays given in the record's order.
func queuedPull(t *testing.T, issue *window.Issue, stays ...window.QueueStay) window.Window {
	t.Helper()
	issue.Repo = conflictRepo
	w := fixtureWindow(t, 1, issue)
	w.Repositories = map[string]*window.Repository{conflictRepo: {
		BaseBranch:   "main",
		PullRequests: []window.PullRequest{pull(firstPull, issue.Key, nil, stays...)},
	}}
	return w
}

// queueStay is a stay the record shows from entered to exited: merged where cause is "merged", and
// removed for cause otherwise.
func queueStay(t *testing.T, entered, exited, cause string) window.QueueStay {
	t.Helper()
	return window.QueueStay{Entered: at(t, entered), Exited: at(t, exited), Merged: cause == "merged", ExitCause: cause}
}

// requireStays fails t where the queue of conflictRepo, run under opts, holds other stays than
// want, in the order they entered, each written "<entered>-<exited> merged" or
// "<entered>-<exited> removed:<cause>" in clocks of the fixtures' day.
func requireStays(t *testing.T, w window.Window, opts Options, want ...string) {
	t.Helper()
	var got []string
	for _, stay := range runTimeline(t, w, opts).Queues[conflictRepo].Stays {
		outcome := "removed:" + stay.Cause
		if stay.Merged {
			outcome = "merged"
		}
		got = append(got, clock(stay.Entered)+"-"+clock(stay.Exited)+" "+outcome)
	}
	if !slices.Equal(got, want) {
		t.Errorf("the queue held the stays\n\t%s\nwant\n\t%s", strings.Join(got, "\n\t"), strings.Join(want, "\n\t"))
	}
}

// A stay of a pull request in a merge queue is a fact of the stage of its issue's work whose life
// holds it, from the stage's arrival to the moment the record shows it leaving the workflow, and
// moves with that work: a stay after the end of the stage's last work segment and before that
// leave is the stage's own merge. A stay outside every stage the run plays enters the queue at the
// moment the record shows, as the stay of an issue the run runs no work of does, and holds none of
// the issue's work open. Under the recorded merge rule each stay leaves at its recorded exit, or at
// its entry where the run enters it later than that.
//
//   - ACME-1 works 06:00 to 07:00 and leaves the workflow at done then, before the window's start
//     at 08:00, and the record shows pull request 10 in the queue from 09:00 to 09:20, where it
//     merges. The run plays no work of that stage, and takes the issue to done at no moment of the
//     window, so the stay enters at 09:00 and merges at 09:20: one wait to merge, of 20 minutes.
//   - ACME-1 works 10:00 to 11:00, a hold keeps it from starting until 11:00, and it leaves the
//     workflow at done at 13:30; 10 stays in the queue from 11:30 to 13:00, after the work and
//     before the leave. The work runs 11:00 to 12:00, the stay enters half an hour after it, at
//     12:30, and merges at 13:00, and the close keeps the half hour the record shows after that
//     exit: 13:30.
//   - The same work leaves the workflow at done at 11:00, and 10 stays from 11:30 to 11:50, after
//     that leave. The stay enters and merges at its own moments while the work runs 11:00 to
//     12:00, and the issue is done when its work ends, at 12:00.
//   - ACME-1 works 06:00 to 07:00 and leaves at backlog then, and the record opens it again at
//     08:15 for half an hour of work, done at 08:45. 10 entered the queue at 06:30, in the first
//     stage, and stands there at the window's start until it is dequeued at 09:30. The stay enters
//     the run's queue at the start, at its recorded 06:30, and the reopened work, which holds none
//     of it, is done at 08:45.
func TestAQueueStayIsOfTheStageWhoseLifeHoldsItAndEveryOtherEntersAtItsRecordedMoment(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		window func(t *testing.T) window.Window
		stays  []string
		done   string
		merge  WaitMinutes
	}{
		{
			name: "a stay after the stage and its leave, both before the window's start",
			window: func(t *testing.T) window.Window {
				t.Helper()
				issue := fixtureIssue(t, "ACME-1", "06:00", work(t, phase.Implementing, "06:00", "07:00"))
				return queuedPull(t, issue, queueStay(t, "09:00", "09:20", "merged"))
			},
			stays: []string{"09:00:00-09:20:00 merged"},
			done:  "none",
			merge: WaitMinutes{MedianMinutes: 20, P90Minutes: 20},
		},
		{
			name: "a stay after the stage's last work and before its leave",
			window: func(t *testing.T) window.Window {
				t.Helper()
				issue := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Implementing, "10:00", "11:00"))
				issue.Timeline.Leaves = []window.Leave{{At: at(t, "13:30"), Status: "done"}}
				issue.Holds = []window.HoldSpan{{Start: at(t, "10:00"), End: at(t, "11:00")}}
				return queuedPull(t, issue, queueStay(t, "11:30", "13:00", "merged"))
			},
			stays: []string{"12:30:00-13:00:00 merged"},
			done:  "13:30:00",
			merge: WaitMinutes{MedianMinutes: 30, P90Minutes: 30},
		},
		{
			name: "a stay after the stage's leave",
			window: func(t *testing.T) window.Window {
				t.Helper()
				issue := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Implementing, "10:00", "11:00"))
				issue.Holds = []window.HoldSpan{{Start: at(t, "10:00"), End: at(t, "11:00")}}
				return queuedPull(t, issue, queueStay(t, "11:30", "11:50", "merged"))
			},
			stays: []string{"11:30:00-11:50:00 merged"},
			done:  "12:00:00",
			merge: WaitMinutes{MedianMinutes: 20, P90Minutes: 20},
		},
		{
			name: "a stay standing at the window's start, of a stage that ended before it",
			window: func(t *testing.T) window.Window {
				t.Helper()
				issue := fixtureIssue(t, "ACME-1", "06:00",
					work(t, phase.Implementing, "06:00", "07:00"),
					work(t, phase.Implementing, "08:15", "08:45"))
				issue.Timeline.Entries = []window.Entry{
					{At: at(t, "06:00"), Tree: issue.Key, Generation: 1},
					{At: at(t, "08:15"), Tree: issue.Key, Generation: 2, Reopen: true},
				}
				issue.Timeline.Leaves = []window.Leave{
					{At: at(t, "07:00"), Status: "backlog"},
					{At: at(t, "08:45"), Status: "done"},
				}
				return queuedPull(t, issue, queueStay(t, "06:30", "09:30", "dequeued"))
			},
			stays: []string{"06:30:00-09:30:00 removed:dequeued"},
			done:  "08:45:00",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := row.window(t)
			requireStays(t, w, startedRun, row.stays...)
			got := runFixture(t, w, startedRun)
			requireDone(t, got, "ACME-1", row.done)
			if merge := got.Scorecard.Queues[conflictRepo].ToMerge; merge != row.merge {
				t.Errorf("the queue's wait to merge is %+v, want %+v", merge, row.merge)
			}
		})
	}
}

// A stay of a pull request in a merge queue that began before the first recorded work of the
// stage that holds it is no fact of that work: it enters the queue at the moment the record shows,
// whenever the run starts the work, and keeps its recorded length. ACME-1 reaches the line at
// 09:00, a hold keeps it from starting until 10:00, and the record shows its work from 10:00 to
// 11:00, leaving at done then, with pull request 10 in the queue from 09:30 to 09:45, where a
// person takes it out. The stay enters at 09:30 and leaves at 09:45, a quarter of an hour, in the
// run as in the record, and the work runs 10:00 to 11:00, done then. A run that placed the stay at
// the start of the work it came before would enter it at 10:00 and, its recorded exit past, take
// it out in that same instant.
func TestAStayBeforeTheStagesFirstWorkEntersAtItsRecordedMoment(t *testing.T) {
	t.Parallel()
	issue := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Implementing, "10:00", "11:00"))
	issue.Holds = []window.HoldSpan{{Start: at(t, "09:00"), End: at(t, "10:00")}}
	w := queuedPull(t, issue, queueStay(t, "09:30", "09:45", "dequeued"))
	requireStays(t, w, startedRun, "09:30:00-09:45:00 removed:dequeued")
	got := runFixture(t, w, startedRun)
	requireDone(t, got, "ACME-1", "11:00:00")
	want := WaitMinutes{MedianMinutes: 15, P90Minutes: 15}
	if removal := got.Scorecard.Queues[conflictRepo].ToRemoval; removal != want {
		t.Errorf("the run's wait to removal is %+v, want %+v", removal, want)
	}
	if removal := Score(w).Queues[conflictRepo].ToRemoval; removal != want {
		t.Errorf("the record's wait to removal is %+v, want %+v", removal, want)
	}
}

// A pull request stands in its merge queue once at a time. A stay of it that the run brings while
// an earlier stay of it stands in the queue waits for that one to leave, and enters then; the
// issue counts it from the moment it comes, so the issue is done only once its last stay has left.
// Each stay keeps its own recorded outcome, and one whose recorded exit has passed by the time it
// enters leaves at once, as the recorded merge rule leaves any such stay.
//
//   - ACME-1 reaches the line at 09:00, and the record shows its work from 10:00 to 11:00, with
//     pull request 10 in the queue from 10:10 to 10:20, removed on failed checks, from 10:25 to
//     10:35, removed on a conflict, and from 10:40 to 10:50, where it merges. The run starts the
//     work at 09:00, an hour early: the first stay enters at 09:10 and leaves at its recorded
//     10:20, the second comes at 09:25 and the third at 09:40, while the first stands, and each
//     enters as the one before it leaves, at 10:20 and at 10:35. The issue is done when 10 merges,
//     at 10:50.
//   - ACME-1 reaches the line at 10:00, a hold keeps it from starting until 11:30, and the record
//     shows its work from 10:00 to 11:00, leaving at done then, with 10 in the queue from 10:20 to
//     10:40, removed on a conflict, and from 11:10 to 12:00, after the leave, where a person takes
//     it out of the queue. The second stay enters at its recorded 11:10; the work runs 11:30 to
//     12:30 and brings the first at 11:50, which waits for the removal at 12:00 and then enters and
//     leaves in that instant, its recorded exit long past. The issue is done when its work ends, at
//     12:30.
func TestEachStayOfAPullRequestEntersItsQueueInTurn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		window func(t *testing.T) window.Window
		stays  []string
		done   string
	}{
		{
			name: "stays the work brings early wait for the one ahead of them",
			window: func(t *testing.T) window.Window {
				t.Helper()
				issue := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Implementing, "10:00", "11:00"))
				return queuedPull(t, issue,
					queueStay(t, "10:10", "10:20", "failed-checks"),
					queueStay(t, "10:25", "10:35", "conflict"),
					queueStay(t, "10:40", "10:50", "merged"))
			},
			stays: []string{
				"09:10:00-10:20:00 removed:failed-checks",
				"10:20:00-10:35:00 removed:conflict",
				"10:35:00-10:50:00 merged",
			},
			done: "10:50:00",
		},
		{
			name: "a stay whose recorded exit has passed when the removal ahead of it leaves",
			window: func(t *testing.T) window.Window {
				t.Helper()
				issue := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Implementing, "10:00", "11:00"))
				issue.Holds = []window.HoldSpan{{Start: at(t, "10:00"), End: at(t, "11:30")}}
				return queuedPull(t, issue,
					queueStay(t, "10:20", "10:40", "conflict"),
					queueStay(t, "11:10", "12:00", "dequeued"))
			},
			stays: []string{
				"11:10:00-12:00:00 removed:dequeued",
				"12:00:00-12:00:00 removed:conflict",
			},
			done: "12:30:00",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := row.window(t)
			requireStays(t, w, startedRun, row.stays...)
			requireDone(t, runFixture(t, w, startedRun), "ACME-1", row.done)
		})
	}
}

// Once a stay of a pull request merges in the run, the pull request has merged: GitHub's queue
// takes a merged pull request in no more and removes it never. So each other stay of it that has
// not entered the queue by then plays no more: it enters no queue, counts as no removal and in no
// measure of the queue, and holds no obligation of its issue's stage, whether it waited behind the
// stay that merged or the issue's work had still to bring it.
//
//   - ACME-1 reaches the line at 10:00, a hold keeps it from starting until 11:30, and the record
//     shows its work from 10:00 to 11:00, leaving at done then, with pull request 10 in the queue
//     from 10:20 to 10:40, removed on a conflict, and from 11:10 to 12:00, after the leave, where it
//     merges. The second stay enters at its recorded 11:10; the work runs 11:30 to 12:30 and brings
//     the first at 11:50, which waits behind it. 10 merges at 12:00, so the first stay never
//     enters, and the issue is done when its work ends, at 12:30. The queue holds the one stay, 50
//     minutes to its merge, and no removal.
//   - ACME-1 reaches the line at 09:00, and the record shows its work from 10:00 to 11:00 and its
//     leave at done at 12:00, with 10 in the queue from 10:10 to 10:20, where it merges, and from
//     11:30 to 11:40, removed on a conflict. The run starts the work at 09:00, an hour early: the
//     first stay enters at 09:10 and merges at its recorded 10:20, before the work's end at 10:00
//     brings the second, at 10:30, which so never enters. The issue's last obligation is that
//     merge, and the close keeps the 20 minutes the record shows after its own last stay: 10:40.
//     The queue holds the one stay, 70 minutes to its merge, and no removal.
func TestAPullRequestThatMergesInTheRunEntersItsQueueNoMore(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		window func(t *testing.T) window.Window
		stays  []string
		done   string
		merge  WaitMinutes
	}{
		{
			name: "a stay that waits behind the merge of its pull request",
			window: func(t *testing.T) window.Window {
				t.Helper()
				issue := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Implementing, "10:00", "11:00"))
				issue.Holds = []window.HoldSpan{{Start: at(t, "10:00"), End: at(t, "11:30")}}
				return queuedPull(t, issue,
					queueStay(t, "10:20", "10:40", "conflict"),
					queueStay(t, "11:10", "12:00", "merged"))
			},
			stays: []string{"11:10:00-12:00:00 merged"},
			done:  "12:30:00",
			merge: WaitMinutes{MedianMinutes: 50, P90Minutes: 50},
		},
		{
			name: "a stay the work brings after its pull request merged",
			window: func(t *testing.T) window.Window {
				t.Helper()
				issue := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Implementing, "10:00", "11:00"))
				issue.Timeline.Leaves = []window.Leave{{At: at(t, "12:00"), Status: "done"}}
				return queuedPull(t, issue,
					queueStay(t, "10:10", "10:20", "merged"),
					queueStay(t, "11:30", "11:40", "conflict"))
			},
			stays: []string{"09:10:00-10:20:00 merged"},
			done:  "10:40:00",
			merge: WaitMinutes{MedianMinutes: 70, P90Minutes: 70},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := row.window(t)
			requireStays(t, w, startedRun, row.stays...)
			got := runFixture(t, w, startedRun)
			requireDone(t, got, "ACME-1", row.done)
			queue := got.Scorecard.Queues[conflictRepo]
			for cause, removals := range queue.Removals {
				if removals != 0 {
					t.Errorf("the queue counted %d removals on %s, want none of a merged pull request", removals, cause)
				}
			}
			if queue.ToRemoval != (WaitMinutes{}) {
				t.Errorf("the queue's wait to removal is %+v, want none", queue.ToRemoval)
			}
			if queue.ToMerge != row.merge {
				t.Errorf("the queue's wait to merge is %+v, want %+v", queue.ToMerge, row.merge)
			}
		})
	}
}

// A stay of a conflict loop the run drops that is a later stay of a pull request the record shows
// in the queue before it stands, as the stays a dropped loop takes out of the work leave it
// (dropLoopFacts), wherever that earlier stay is: in a stage the run plays, as in
// TestAConflictLoopTheRunDropsTakesTheQueueStaysOfItsWorkWithIt, or in one it does not.
//
// ACME-1 works 06:00 to 07:00 and leaves the workflow at backlog then, before the window's start,
// with pull request 10 in the queue from 06:30 to 06:50, removed on a conflict. The record opens
// it again at 10:00 for mergeLoop's work under legion-v20.42.5: it implements from 10:00, merges
// from 10:30, is sent back to implementing by a conflict at 11:00, implements again to 11:30 and
// merges again to 12:00, where it leaves at done; its read at 10:50 names the base c1, which the
// branch does not stand at then, and 10 stays in the queue from 11:45 to 11:55, inside the merging
// it returned in, and merges. The run's model decides the read clean, so the conflict loop is no
// work of the run, and 10's stay of the loop stands: placed after the first merging at its
// recorded offset from that merging's end, it enters at 11:45 and merges at 11:55, and ACME-1 is
// done then.
func TestALaterStayOfADroppedLoopStandsBehindAStayOfAStageTheRunDoesNotPlay(t *testing.T) {
	t.Parallel()
	iss := fixtureIssue(t, "ACME-1", "06:00",
		work(t, phase.Implementing, "06:00", "07:00"),
		work(t, phase.Implementing, "10:00", "10:30"),
		work(t, phase.Merging, "10:30", "11:00"),
		work(t, phase.Implementing, "11:00", "11:30"),
		work(t, phase.Merging, "11:30", "12:00"))
	iss.Repo = conflictRepo
	iss.Timeline.Entries = []window.Entry{
		{At: at(t, "06:00"), Tree: iss.Key, Generation: 1},
		{At: at(t, "10:00"), Tree: iss.Key, Generation: 2, Reopen: true},
	}
	iss.Timeline.Leaves = []window.Leave{{At: at(t, "07:00"), Status: "backlog"}, {At: at(t, "12:00"), Status: "done"}}
	iss.Timeline.Moves = []window.PhaseMove{sentBack(t, "11:00", phase.Merging, "conflict", "conflict")}
	reads(iss, stateRead(t, "10:50", firstPull, "h1", "c1", true))
	w := withPulls(recordedBy(conflictWindow(t, 2, iss), recordedRule), pull(firstPull, "ACME-1", nil,
		queueStay(t, "06:30", "06:50", "conflict"),
		queueStay(t, "11:45", "11:55", "merged")))
	model := neverConflicts
	opts := Options{Admission: recordedRule, Merge: "recorded", Priority: "priority-first", Seed: 1, Conflicts: &model}
	requireStays(t, w, opts, "11:45:00-11:55:00 merged")
	requireDone(t, runFixture(t, w, opts), "ACME-1", "11:55:00")
}

// A stay a stage has still to offer holds that stage open, and a merge of its pull request in the
// run settles it before its offer, so the issue leaves at that merge, whichever stay merged: one
// the issue counts or one no stage of it holds. ACME-1 implements from 06:00 to 07:00 and leaves
// the workflow at backlog then, before the window's start, with pull request 10 entering the
// queue at 06:30, in that stage, which the run does not play, and standing there at the start
// until it merges at 11:20. The record opens ACME-1 again at 10:00 for an hour of work, with a
// stay of 10 from 11:40 to 11:55, after that work, and its leave at done at 12:00. The work ends
// at 11:00 and the issue waits for the later stay's offer; the merge at 11:20 settles that stay,
// which so never enters the queue, and ACME-1 leaves the workflow then, the record's five
// minutes from the stay's recorded exit to the close having run out.
func TestAMergeThatSettlesAStayStillToBeOfferedLetsItsIssueLeave(t *testing.T) {
	t.Parallel()
	iss := fixtureIssue(t, "ACME-1", "06:00",
		work(t, phase.Implementing, "06:00", "07:00"),
		work(t, phase.Implementing, "10:00", "11:00"))
	iss.Timeline.Entries = []window.Entry{
		{At: at(t, "06:00"), Tree: iss.Key, Generation: 1},
		{At: at(t, "10:00"), Tree: iss.Key, Generation: 2, Reopen: true},
	}
	iss.Timeline.Leaves = []window.Leave{{At: at(t, "07:00"), Status: "backlog"}, {At: at(t, "12:00"), Status: "done"}}
	w := queuedPull(t, iss, queueStay(t, "06:30", "11:20", "merged"), queueStay(t, "11:40", "11:55", "merged"))
	requireStays(t, w, startedRun, "06:30:00-11:20:00 merged")
	requireDone(t, runFixture(t, w, startedRun), "ACME-1", "11:20:00")
}

// A stay in the work of a conflict loop the run drops stands where the loop's own work did not
// open its pull request: the pull request whose read the decision answered clean was open before
// the loop, and its merge is what the piece the decision leaves standing ends in. ACME-1 is
// mergeLoop's under legion-v20.42.5, with pull request 10 in the queue only from 11:45 to 11:55,
// inside the merging it returned in, where it merges: its merging read a conflict at 10:50,
// before the pull request entered the queue. The run's model decides that read clean, so the
// loop is no work of the run, and 10's one stay, placed after the first merging at its recorded
// offset from that merging's end, enters at 11:45 and merges at 11:55, and ACME-1 is done then.
func TestTheOnlyStayOfAPullRequestInADroppedLoopStands(t *testing.T) {
	t.Parallel()
	iss, _ := mergeLoop(t, "conflict", "conflict")
	w := withPulls(recordedBy(conflictWindow(t, 2, iss), recordedRule),
		pull(firstPull, "ACME-1", nil, queueStay(t, "11:45", "11:55", "merged")))
	model := neverConflicts
	opts := Options{Admission: recordedRule, Merge: "recorded", Priority: "priority-first", Seed: 1, Conflicts: &model}
	requireStays(t, w, opts, "11:45:00-11:55:00 merged")
	requireDone(t, runFixture(t, w, opts), "ACME-1", "11:55:00")
}

// A dropped conflict loop tells the pull requests its own work opened by the opening of each,
// which moves with the work as the loop's stays and its bounds do, so a rule that lays the work
// out again tells them on the moments the work runs at, in both directions.
//
// ACME-1's record, under legion-v20.42.5, runs its retro from 10:00 to 11:00 and merges from
// 11:00, where its read at 11:20 names the base c2, which the branch does not stand at then. A
// conflict sends it back to implementing at 11:30; it implements again to 12:00 and merges again
// to 12:30. Its pull request 10, opened at 11:05 in the first merging, stays in the queue only
// from 12:15 to 12:25, inside the merging it returned in, and merges; the rework opened pull
// request 20 at 11:35, which stays in the queue from 11:50 to 11:55 and is dequeued. The run's
// model decides the read clean, so the loop is no work of the run.
//
// Under `main`, which runs the retro beside the merge, the run lays the work out from 10:00: the
// first merging to 10:30, the loop's rework to 11:00 and its return to 11:30, then the retro,
// each fact with its piece. The read falls at 10:20, and the loop runs from 10:30 to 11:30: 20,
// opened at 10:35 inside it, goes with its stay, while 10, opened at 10:05 before it, keeps its
// one stay, placed after the first merging at its offset from that merging's end, 11:15, and
// merging at its recorded 12:25. Under the rule the record was written under, the work stays
// where it ran: the loop runs from 11:30 to 12:30, and 10's stay enters at 12:15.
func TestADroppedLoopTellsThePullRequestsItsWorkOpenedOnTheMomentsTheWorkRuns(t *testing.T) {
	t.Parallel()
	fixture := func(t *testing.T) window.Window {
		t.Helper()
		iss := fixtureIssue(t, "ACME-1", "10:00",
			work(t, phase.Retro, "10:00", "11:00"),
			work(t, phase.Merging, "11:00", "11:30"),
			work(t, phase.Implementing, "11:30", "12:00"),
			work(t, phase.Merging, "12:00", "12:30"))
		iss.Repo = conflictRepo
		iss.Timeline.Moves = []window.PhaseMove{sentBack(t, "11:30", phase.Merging, "conflict", "conflict")}
		reads(iss, stateRead(t, "11:20", firstPull, "h1", "c2", true))
		before := pull(firstPull, "ACME-1", nil, queueStay(t, "12:15", "12:25", "merged"))
		before.Created = at(t, "11:05")
		rework := pull(secondPull, "ACME-1", nil, queueStay(t, "11:50", "11:55", "dequeued"))
		rework.Created = at(t, "11:35")
		return withPulls(recordedBy(conflictWindow(t, 2, iss), recordedRule), before, rework)
	}
	for _, row := range []struct {
		admission string
		want      string
	}{
		{admission: "main", want: "11:15:00-12:25:00 merged"},
		{admission: recordedRule, want: "12:15:00-12:25:00 merged"},
	} {
		t.Run(row.admission, func(t *testing.T) {
			t.Parallel()
			model := neverConflicts
			requireStays(t, fixture(t), Options{
				Admission: row.admission, Merge: "recorded", Priority: "priority-first", Seed: 1, Conflicts: &model,
			}, row.want)
		})
	}
}
