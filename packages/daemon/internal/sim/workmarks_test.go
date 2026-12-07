package sim

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// This file holds the tests of whose work each fact of the record is: a read of a merge state is
// decided on the work that made it, so a decision acts on the answer that work's own end holds and
// on no other; a child's filing stands once its parent's work reaches it, and no later work of the
// parent takes back the child's arrival; and the wait of urgent work counts from the arrival the
// run itself placed.

// sentBack is the backward phase move the record shows at clock, from the phase from back to
// implementing, by the trigger with the cause given.
func sentBack(t *testing.T, clock string, from phase.Phase, trigger, cause string) window.PhaseMove {
	t.Helper()
	return window.PhaseMove{
		At: at(t, clock), From: string(from), To: string(phase.Implementing), Trigger: trigger, Cause: cause,
	}
}

// builtRead is a read of the pull request's merge state that the window's reader built at the move
// that ended a stretch of work (raw's buildStretchReads): at the move's own moment, on the head h1,
// against the base the branch stood at, answered conflicting where conflict says so, with no read
// time and no merge state of GitHub's.
func builtRead(t *testing.T, clock, base string, conflict bool) window.MergeStateRead {
	t.Helper()
	read := stateRead(t, clock, firstPull, "h1", base, conflict)
	read.ReadAt, read.MergeState, read.Built = time.Time{}, "", true
	return read
}

// requireDone fails t where the run took the issue key to done at another moment than done.
func requireDone(t *testing.T, got Result, key, done string) {
	t.Helper()
	if at := clock(got.Issues[key].Done); at != done {
		t.Errorf("%s was done at %s, want %s", key, at, done)
	}
}

// requireLoop fails t where the run counted the rounds of the send-back loop of cause otherwise
// than want.
func requireLoop(t *testing.T, got Result, cause string, want LoopRounds) {
	t.Helper()
	if loop := got.Scorecard.Loops[cause]; loop != want {
		t.Errorf("the run counted %+v of the %s loop, want %+v", loop, cause, want)
	}
}

// A read of a merge state at the moment of the move that ended a piece of work is the read that
// move answered: the daemon reads the head and sends the issue back in one instant (workflow's
// mergeability at legion-v20.42.5), and the window's reader builds its read at the move that ended
// the stretch. So the run decides it on the piece it ended, whose send-back is the record's own
// answer to it, and not on the rework that starts in the same instant.
//
// ACME-1 implements from 10:00, works in the phase the row names from 11:00, is sent back to
// implementing by a conflict at 11:30, implements again to 12:00 and works in that phase again to
// 12:30. The base stands at c1 at 11:30, as the record's read names it, so the run keeps the read's
// conflict: the one conflict round runs from 11:30 until the issue comes back into the phase at
// 12:00, half an hour, and the issue is done at 12:30, as the record shows. A read the daemon
// logged a second after the move is of the rework, where the issue implements already: no move of
// that release goes from implementing, so it adds no loop either.
func TestAReadAtTheEndOfAPieceIsDecidedOnThatPiece(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		in      phase.Phase
		read    func(t *testing.T) window.MergeStateRead
		logged  int
		built   int
		decided string
	}{
		{
			name: "a read the daemon logged at the end of merging", in: phase.Merging,
			read: func(t *testing.T) window.MergeStateRead {
				return stateRead(t, "11:30", firstPull, "h1", "c1", true)
			},
			logged: 1, decided: "11:30:00 #10 base c1 conflict kept-as-recorded",
		},
		{
			name: "a read the reader built at the end of merging", in: phase.Merging,
			read:  func(t *testing.T) window.MergeStateRead { return builtRead(t, "11:30", "c1", true) },
			built: 1, decided: "11:30:00 #10 base c1 conflict kept-as-recorded",
		},
		{
			name: "a read the daemon logged at the end of reviewing", in: phase.Reviewing,
			read: func(t *testing.T) window.MergeStateRead {
				return stateRead(t, "11:30", firstPull, "h1", "c1", true)
			},
			logged: 1, decided: "11:30:00 #10 base c1 conflict kept-as-recorded",
		},
		{
			name: "a read the reader built at the end of reviewing", in: phase.Reviewing,
			read:  func(t *testing.T) window.MergeStateRead { return builtRead(t, "11:30", "c1", true) },
			built: 1, decided: "11:30:00 #10 base c1 conflict kept-as-recorded",
		},
		{
			name: "a read the daemon logged a second after the move", in: phase.Merging,
			read: func(t *testing.T) window.MergeStateRead {
				return stateRead(t, "11:30:01", firstPull, "h1", "c1", true)
			},
			logged: 1, decided: "11:30:01 #10 base c1 conflict kept-as-recorded",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			iss := fixtureIssue(t, "ACME-1", "10:00",
				work(t, phase.Implementing, "10:00", "11:00"),
				work(t, row.in, "11:00", "11:30"),
				work(t, phase.Implementing, "11:30", "12:00"),
				work(t, row.in, "12:00", "12:30"))
			iss.Repo = conflictRepo
			iss.Timeline.Moves = []window.PhaseMove{sentBack(t, "11:30", row.in, "conflict", "conflict")}
			reads(iss, row.read(t))
			got := runFixture(t, recordedBy(conflictWindow(t, 2, iss), recordedRule), Options{
				Admission: recordedRule, Merge: "recorded", Priority: "priority-first", Seed: 1,
			})
			requireDecisions(t, got, []string{row.decided})
			requireDone(t, got, "ACME-1", "12:30:00")
			requireLoop(t, got, "conflict", LoopRounds{Rounds: 1, Hours: 0.5})
			if logged, built := got.Conflicts.ReadsLogged, got.Conflicts.ReadsBuilt; logged != row.logged || built != row.built {
				t.Errorf("the run answered %d logged and %d built reads, want %d and %d", logged, built, row.logged, row.built)
			}
		})
	}
}

// Under release 22.14.1 a conflicting head keeps its phase and its implementer is asked to merge
// the base forward, and a move into implementing drops what was asked: the implementer works the
// head there (merge_forward.go at that tag). So a conflicting read at the moment the architect
// sends the work back from merging to implementing, after its pull request left the merge queue,
// asks for no merging of its own: the work the conflict needs is the rework that move began.
//
// ACME-1 implements from 10:00 and merges from 11:00; at 11:30 its pull request has left the queue
// and the architect sends it back to implementing, and the daemon's read at that moment conflicts.
// The base stands at c1 at 11:30, so the run keeps the read's conflict, and the issue reworks and
// merges again as the record shows. The round of the queue drop runs from 11:30 until the issue
// merges again: at 12:00 where the rework starts at the move, and at 12:15 where it starts a
// quarter of an hour after it. The window's other issue holds the conflict loop a decision would
// draw.
func TestAConflictingReadAtAQueueDropAddsNoMergeForward(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		rework [2]string
		merges [2]string
		done   string
		hours  float64
	}{
		{
			name: "the rework starts at the move", rework: [2]string{"11:30", "12:00"},
			merges: [2]string{"12:00", "12:30"}, done: "12:30:00", hours: 0.5,
		},
		{
			name: "the rework starts a quarter of an hour after the move", rework: [2]string{"11:45", "12:15"},
			merges: [2]string{"12:15", "12:45"}, done: "12:45:00", hours: 0.75,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			iss := fixtureIssue(t, "ACME-1", "10:00",
				work(t, phase.Implementing, "10:00", "11:00"),
				work(t, phase.Merging, "11:00", "11:30"),
				work(t, phase.Implementing, row.rework[0], row.rework[1]),
				work(t, phase.Merging, row.merges[0], row.merges[1]))
			iss.Repo = conflictRepo
			iss.Timeline.Moves = []window.PhaseMove{sentBack(t, "11:30", phase.Merging, "backward", "queue_drop")}
			reads(iss, stateRead(t, "11:30", firstPull, "h1", "c1", true))
			const rule = "legion-v22.14.1"
			got := runFixture(t, recordedBy(conflictWindow(t, 2, iss, loopDonor(t)), rule), Options{
				Admission: rule, Merge: "recorded", Priority: "priority-first", Seed: 1,
			})
			requireDecisions(t, got, []string{"11:30:00 #10 base c1 conflict kept-as-recorded"})
			requireDone(t, got, "ACME-1", row.done)
			requireLoop(t, got, "queue_drop", LoopRounds{Rounds: 1, Hours: row.hours})
		})
	}
}

// Under the releases that send a conflicting head back to implementing, no move goes from
// implementing, where the work a conflict needs is already under way: workflow's table at
// legion-v20.42.5 holds the conflict trigger from testing, reviewing, accepting, retro and merging
// alone, and the one at legion-v19.57.3 the red-checks trigger from those phases, so a conflicting
// read in implementing records the conflict and moves nothing (checks_red_test.go's implementing
// case at those tags).
//
// ACME-1 implements from 10:00 to 11:00 and tests to 11:30, and its read at 10:30 conflicts; the
// base stands at c0 then, as the read names it, so the run keeps the conflict. The run counts that
// decision, in implementing, and opens no round of either conflict cause for ACME-1 nor adds any
// implementing to its work, which is done at 11:30. The window's one conflict round is its other
// issue's own, which merges from 09:30, is sent back at 10:00 and merges again at 10:45.
func TestAConflictingReadInImplementingMovesNothingUnderAReleaseThatMovesBack(t *testing.T) {
	t.Parallel()
	for _, rule := range []string{"legion-v20.42.5", "legion-v19.57.3"} {
		t.Run(rule, func(t *testing.T) {
			t.Parallel()
			iss := fixtureIssue(t, "ACME-1", "10:00",
				work(t, phase.Implementing, "10:00", "11:00"),
				work(t, phase.Testing, "11:00", "11:30"))
			iss.Repo = conflictRepo
			reads(iss, stateRead(t, "10:30", firstPull, "h1", "c0", true))
			got := runFixture(t, recordedBy(conflictWindow(t, 2, iss, loopDonor(t)), rule), Options{
				Admission: rule, Merge: "recorded", Priority: "priority-first", Seed: 1,
			})
			requireDecisions(t, got, []string{"10:30:00 #10 base c0 conflict kept-as-recorded"})
			if decisions := got.Conflicts.Decisions; len(decisions) == 1 && decisions[0].Phase != phase.Implementing {
				t.Errorf("the run decided the read in %s, want implementing", decisions[0].Phase)
			}
			requireDone(t, got, "ACME-1", "11:30:00")
			requireLoop(t, got, "conflict", LoopRounds{Rounds: 1, Hours: 0.75})
			requireLoop(t, got, "red_checks_or_conflict", LoopRounds{})
		})
	}
}

// A clean decision takes out only the conflict loop the record shows answering the read it
// decided: the send-back at the end of the work the read is of. Every other send-back stands.
//
// In the first window ACME-1's review is approved at 11:00 with a clean read at that moment, its
// acceptance from 11:00 is sent back by a conflict at 11:30 with a conflicting read at that
// moment, it implements again to 12:00 and accepts again to 12:30. The run keeps both reads as
// recorded, since the base stands at c0 at 11:00 and at c1 at 11:30, as each names it: the clean
// read is the review's, which no conflict answered, so the acceptance's loop stands, one round of
// half an hour, and the issue is done at 12:30.
//
// In the other two ACME-1's merging from 10:30 is sent back by a conflict at 11:00, it reworks and
// merges again, and that merging is sent back in its turn by a queue drop, after which it reworks
// and merges to its done. The read at 11:00 names the base c1, which the branch does not stand at
// then, so the run's model decides it, clean. The clean answer takes out the conflict loop — the
// rework and the merging the issue returned in — and the merging from 10:30 is the forward visit
// again, which ends in what that return ended in: the queue drop, whose round runs from 11:00
// until the issue merges again, at its recorded offset from its start. The issue is done when the
// record shows it done.
func TestACleanDecisionDropsOnlyTheConflictLoopOfItsOwnRead(t *testing.T) {
	t.Parallel()
	approvedThenSentBack := func(t *testing.T) *window.Issue {
		t.Helper()
		iss := fixtureIssue(t, "ACME-1", "10:00",
			work(t, phase.Implementing, "10:00", "10:30"),
			work(t, phase.Reviewing, "10:30", "11:00"),
			work(t, phase.Accepting, "11:00", "11:30"),
			work(t, phase.Implementing, "11:30", "12:00"),
			work(t, phase.Accepting, "12:00", "12:30"))
		iss.Timeline.Moves = []window.PhaseMove{sentBack(t, "11:30", phase.Accepting, "conflict", "conflict")}
		return reads(iss, stateRead(t, "11:00", firstPull, "h1", "c0", false), stateRead(t, "11:30", firstPull, "h1", "c1", true))
	}
	// twoSendBacks is the issue of the other two windows, its rework starting gap after each move.
	twoSendBacks := func(t *testing.T, gap time.Duration) *window.Issue {
		t.Helper()
		after := func(clock string) string { return at(t, clock).Add(gap).Format("15:04") }
		iss := fixtureIssue(t, "ACME-1", "10:00",
			work(t, phase.Implementing, "10:00", "10:30"),
			work(t, phase.Merging, "10:30", "11:00"),
			work(t, phase.Implementing, after("11:00"), after("11:30")),
			work(t, phase.Merging, after("11:30"), after("12:00")),
			work(t, phase.Implementing, after("12:00"), after("12:30")),
			work(t, phase.Merging, after("12:30"), after("13:00")))
		iss.Timeline.Moves = []window.PhaseMove{
			sentBack(t, "11:00", phase.Merging, "conflict", "conflict"),
			sentBack(t, after("12:00"), phase.Merging, "backward", "queue_drop"),
		}
		return reads(iss, stateRead(t, "11:00", firstPull, "h1", "c1", true))
	}
	for _, row := range []struct {
		name     string
		issue    func(t *testing.T) *window.Issue
		model    ConflictModel
		decided  []string
		done     string
		conflict LoopRounds
		drop     LoopRounds
	}{
		{
			name:  "a clean read at the approval before the conflicting read of the acceptance",
			issue: approvedThenSentBack, model: alwaysConflicts,
			decided: []string{
				"11:00:00 #10 base c0 clean kept-as-recorded",
				"11:30:00 #10 base c1 conflict kept-as-recorded",
			},
			done: "12:30:00", conflict: LoopRounds{Rounds: 1, Hours: 0.5},
		},
		{
			name:    "the return's own queue drop stands where the rework starts at the move",
			issue:   func(t *testing.T) *window.Issue { return twoSendBacks(t, 0) },
			model:   neverConflicts,
			decided: []string{"11:00:00 #10 base c0 clean the-model (never-ran)"},
			done:    "13:00:00", drop: LoopRounds{Rounds: 1, Hours: 1.5},
		},
		{
			name:    "the return's own queue drop stands where the rework starts a quarter of an hour after the move",
			issue:   func(t *testing.T) *window.Issue { return twoSendBacks(t, 15*time.Minute) },
			model:   neverConflicts,
			decided: []string{"11:00:00 #10 base c0 clean the-model (never-ran)"},
			done:    "13:15:00", drop: LoopRounds{Rounds: 1, Hours: 1.75},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			iss := row.issue(t)
			iss.Repo = conflictRepo
			model := row.model
			got := runFixture(t, recordedBy(conflictWindow(t, 2, iss), recordedRule), Options{
				Admission: recordedRule, Merge: "recorded", Priority: "priority-first", Seed: 1, Conflicts: &model,
			})
			requireDecisions(t, got, row.decided)
			requireDone(t, got, "ACME-1", row.done)
			requireLoop(t, got, "conflict", row.conflict)
			requireLoop(t, got, "queue_drop", row.drop)
		})
	}
}

// laterDonor is an issue whose record holds one conflict loop inside a window that starts at
// 11:30, the whole of the distribution a run of it draws a loop from: it merges from 13:30, is
// sent back to implementing by a conflict at 14:00, implements again for 45 minutes and merges
// again for 15.
func laterDonor(t *testing.T) *window.Issue {
	t.Helper()
	iss := fixtureIssue(t, "ACME-9", "13:00",
		work(t, phase.Implementing, "13:00", "13:30"),
		work(t, phase.Merging, "13:30", "14:00"),
		work(t, phase.Implementing, "14:00", "14:45"),
		work(t, phase.Merging, "14:45", "15:00"))
	iss.Repo = conflictRepo
	iss.Timeline.Moves = []window.PhaseMove{sentBack(t, "14:00", phase.Merging, "conflict", "conflict")}
	return iss
}

// A read at the window's start that falls on the end of a piece of work the record shows is that
// piece's read, as any read at the end of a piece is: the piece ends in the run's first instant,
// where the read is decided on it, and the send-back at its end opens its round there.
//
// The window starts at 11:30. ACME-1 implements from 10:00 and merges from 11:00; at 11:30 the
// record sends it back to implementing, by a conflict under legion-v20.42.5 and by the architect
// after its pull request left the queue under legion-v22.14.1, and the daemon's read at that
// moment conflicts. The base stands at c1 then, as the read names it, so the run keeps the
// conflict, and the send-back is the record's answer to it: under the first release a conflict
// loop, under the other a move back to implementing, where the implementer merges the base
// forward. ACME-1 implements again from 11:30 and merges from 12:00 to 12:30, as the record
// shows, and the round of the send-back runs from 11:30 to 12:00. Under legion-v22.14.1 the
// window's other issue holds the conflict loop a decision would draw.
func TestAReadAtTheWindowsStartOnAPiecesEndIsThatPiecesRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		rule    string
		trigger string
		cause   string
		donor   bool
	}{
		{rule: "legion-v20.42.5", trigger: "conflict", cause: "conflict"},
		{rule: "legion-v22.14.1", trigger: "backward", cause: "queue_drop", donor: true},
	} {
		t.Run(row.rule, func(t *testing.T) {
			t.Parallel()
			iss := fixtureIssue(t, "ACME-1", "10:00",
				work(t, phase.Implementing, "10:00", "11:00"),
				work(t, phase.Merging, "11:00", "11:30"),
				work(t, phase.Implementing, "11:30", "12:00"),
				work(t, phase.Merging, "12:00", "12:30"))
			iss.Repo = conflictRepo
			iss.Timeline.Moves = []window.PhaseMove{sentBack(t, "11:30", phase.Merging, row.trigger, row.cause)}
			reads(iss, stateRead(t, "11:30", firstPull, "h1", "c1", true))
			issues := []*window.Issue{iss}
			if row.donor {
				issues = append(issues, laterDonor(t))
			}
			w := conflictWindow(t, 2, issues...)
			w.From = at(t, "11:30")
			got := runFixture(t, recordedBy(w, row.rule), Options{
				Admission: row.rule, Merge: "recorded", Priority: "priority-first", Seed: 1,
			})
			requireDecisions(t, got, []string{"11:30:00 #10 base c1 conflict kept-as-recorded"})
			requireDone(t, got, "ACME-1", "12:30:00")
			requireLoop(t, got, row.cause, LoopRounds{Rounds: 1, Hours: 0.5})
		})
	}
}

// A read the record shows in the stretch between two pieces of work stands in that stretch, after
// the end of the piece before it, wherever the run's work puts the two: where the run shortens the
// stretch, the read is decided at the start of the piece after it, before that piece runs, and
// not on that piece's work.
//
// ACME-1 implements from 10:00, tests from 10:30 to 11:00 and reviews from 11:30, and the
// daemon's read of 11:15, between the testing and the review, names the base c0, which the branch
// does not stand at by then, so the run's model decides it. A hold of ACME-1 from 10:30 to 11:00
// moves the testing to 11:00, and its end to 11:30, while the review falls due at its recorded
// offset, 11:30: the stretch between them runs to nothing, and the read is decided at 11:30,
// before the review starts. A conflict there adds its loop after the testing: 45 minutes of
// implementing, the window's one recorded loop's, and 15 of testing again, whose round runs from
// 11:30 to 12:15, and the review follows from 12:30 to 13:00. A clean answer there takes back no
// send-back of the review, which is the record's answer to no read of the stretch before it: the
// review is sent back at 12:00, implements again and reviews again to 13:00, as the record shows.
func TestAReadOfTheStretchBeforeAPieceIsDecidedBeforeItWhereTheRunShortensIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		conflict bool
		decided  string
		loop     LoopRounds
	}{
		{
			name: "a conflict adds its loop after the piece before the stretch", conflict: true,
			decided: "11:30:00 #10 base c1 conflict the-model (never-ran)",
			// The loop the window's other issue recorded is the other round.
			loop: LoopRounds{Rounds: 2, Hours: 1.5},
		},
		{
			name:    "a clean answer takes back no send-back of the piece after the stretch",
			decided: "11:30:00 #10 base c1 clean the-model (never-ran)",
			loop:    LoopRounds{Rounds: 1, Hours: 0.5},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			recorded := []window.WorkSegment{
				work(t, phase.Implementing, "10:00", "10:30"),
				work(t, phase.Testing, "10:30", "11:00"),
				work(t, phase.Reviewing, "11:30", "12:00"),
			}
			model := neverConflicts
			if row.conflict {
				model = alwaysConflicts
			} else {
				recorded = append(recorded,
					work(t, phase.Implementing, "12:00", "12:30"), work(t, phase.Reviewing, "12:30", "13:00"))
			}
			iss := fixtureIssue(t, "ACME-1", "10:00", recorded...)
			iss.Repo = conflictRepo
			iss.Holds = []window.HoldSpan{{Start: at(t, "10:30"), End: at(t, "11:00"), EndedBy: "released"}}
			if !row.conflict {
				iss.Timeline.Moves = []window.PhaseMove{sentBack(t, "12:00", phase.Reviewing, "conflict", "conflict")}
			}
			reads(iss, stateRead(t, "11:15", firstPull, "h1", "c0", false))
			issues := []*window.Issue{iss}
			if row.conflict {
				issues = append(issues, loopDonor(t))
			}
			got := runFixture(t, recordedBy(conflictWindow(t, 2, issues...), recordedRule), Options{
				Admission: recordedRule, Merge: "recorded", Priority: "priority-first", Seed: 1, Conflicts: &model,
			})
			requireDecisions(t, got, []string{row.decided})
			requireDone(t, got, "ACME-1", "13:00:00")
			requireLoop(t, got, "conflict", row.loop)
		})
	}
}

// A piece the slowdown factor of R3 shrinks or stretches keeps each fact the record shows inside
// it at the same share of its length, as it keeps its turns: a read and a filing it holds stay
// inside it.
//
// ACME-0 plans from 09:00 to 11:00 among 42 issues the record shows working only from 14:00, which
// the run starts with it at 09:00, so its planning begins with 42 more in flight than the record
// shows, and a factor of 0.5 halves it: it plans from 09:00 to 10:00. Its read at 10:30, three
// quarters into its planning, falls at 09:45 in the run, three quarters into the run's hour, and
// its filing of ACME-43 at that moment brings ACME-43 into being then, which reaches the line with
// its filing and starts at once.
func TestAPiecesFactsKeepTheirShareOfItWhereTheSlowdownShrinksIt(t *testing.T) {
	t.Parallel()
	w := inFlightWindow(t, "14:00")
	repo := conflictWindow(t, 1)
	w.Paths, w.PathSets, w.Repositories = repo.Paths, repo.PathSets, repo.Repositories
	parent := w.Issues["ACME-0"]
	parent.Repo = conflictRepo
	parent.Gates = openedGate(t, "08:00")
	parent.Children = []window.ChildFiling{{Child: "ACME-43", At: at(t, "10:30")}}
	reads(parent, stateRead(t, "10:30", firstPull, "h1", "c1", false))
	child := scoredIssue(t, "ACME-43", "P2", "z", "10:30")
	child.Timeline = window.IssueTimeline{
		Segments: segments(t, phase.Planning, "10:30", "11:00"),
		Leaves:   []window.Leave{{At: at(t, "11:00"), Status: "done"}},
	}
	child.Parents = []window.ParentLink{{Parent: "ACME-0", From: at(t, "10:30")}}
	w.Issues[child.Key] = child
	model := neverConflicts
	got := runFixture(t, w, Options{
		Admission: "legion-v20.42.5", Merge: "recorded", Priority: "rank", Seed: 1, Slowdown: 0.5, Conflicts: &model,
	})
	requireDone(t, got, "ACME-0", "10:00:00")
	requireDecisions(t, got, []string{"09:45:00 #10 base c0 clean the-model (never-ran)"})
	if start := clock(got.Issues["ACME-43"].FirstStart); start != "09:45:00" {
		t.Errorf("ACME-43 first started at %s, want 09:45:00", start)
	}
}

// A child's filing is a fact of its parent's work that stands once that work reaches it: a wait
// that stops the work before it puts it off with the work, and no later piece of the parent takes
// back a filing already made, nor the child's arrival in the line, which the record can show later
// than its filing. The child comes into being at its filing, and holds its parent from then on
// where the rule lets an open child stop the work under way.
//
// ACME-1 plans from 10:00 to 11:00, files ACME-2 at 10:30 and implements from 11:30 to 12:30;
// ACME-2 reaches the line at 11:45 and implements to 12:15. Under the cap rule, with no wait that
// stops a phase, ACME-1 runs as recorded and ACME-2 arrives at 11:45, after its parent's next
// piece began, and is done at 12:15; a hold of ACME-1 until 11:00 moves the filing to 11:30 and so
// the child's arrival to 12:45. Under the cap rule whose waits stop the phase, a link wait on an
// issue that never finishes stops the planning at 10:15, before the filing, which never comes, so
// ACME-2 never arrives; with no link, the child filed at 10:30 stops the planning there with half
// an hour left, arrives at 11:45 all the same and is done at 12:15, and ACME-1 plans its half hour
// to 12:45 and implements, its due time past, to 13:45.
func TestAFilingStandsOnceTheParentsWorkReachesIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		admission string
		hold      []window.HoldSpan
		blocked   bool
		want      map[string]IssueResult
	}{
		{
			name:      "the parent starts its next piece before the child arrives",
			admission: "test-cap+cap=2",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-12:30"}, "12:30"),
				"ACME-2": ran(t, "11:45", []string{"11:45-12:15"}, "12:15"),
			},
		},
		{
			name:      "a hold moves the parent's work, its filing and the child's arrival by an hour",
			admission: "test-cap+cap=2",
			hold:      []window.HoldSpan{{Start: at(t, "10:00"), End: at(t, "11:00"), EndedBy: "released"}},
			want: map[string]IssueResult{
				"ACME-1": ran(t, "11:00", []string{"11:00-13:30"}, "13:30"),
				"ACME-2": ran(t, "12:45", []string{"12:45-13:15"}, "13:15"),
			},
		},
		{
			name:      "a wait stops the parent before its filing, which never comes",
			admission: "test-cap+cap=2+stops=yes", blocked: true,
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-"}, ""),
				"ACME-2": ran(t, "", nil, ""),
				"ACME-9": ran(t, "", nil, ""),
			},
		},
		{
			name:      "the child stops its parent once filed and arrives all the same",
			admission: "test-cap+cap=2+stops=yes",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-13:45"}, "13:45"),
				"ACME-2": ran(t, "11:45", []string{"11:45-12:15"}, "12:15"),
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			parent := fixtureIssue(t, "ACME-1", "10:00",
				work(t, phase.Planning, "10:00", "11:00"), work(t, phase.Implementing, "11:30", "12:30"))
			parent.Children = []window.ChildFiling{{Child: "ACME-2", At: at(t, "10:30")}}
			parent.Gates = openedGate(t, "09:00")
			parent.Holds = row.hold
			child := fixtureIssue(t, "ACME-2", "11:45", work(t, phase.Implementing, "11:45", "12:15"))
			child.Parents = []window.ParentLink{{Parent: "ACME-1", From: at(t, "10:30")}}
			issues := []*window.Issue{parent, child}
			if row.blocked {
				parent.BlockedBy = []window.BlockLink{{Blocker: "ACME-9", From: at(t, "10:15")}}
				issues = append(issues, fixtureIssue(t, "ACME-9", "10:00"))
			}
			got := runFixture(t, fixtureWindow(t, 2, issues...), Options{
				Admission: row.admission, Merge: "recorded", Priority: "test-arrival", Seed: 1,
			})
			requireIssues(t, got, row.want)
		})
	}
}

// A child its parent's work files with no work of its own comes into being at that filing too,
// so it holds its parent only once the parent's work reaches it, as a child with work does
// (TestAFilingStandsOnceTheParentsWorkReachesIt). ACME-1 plans from 10:00 to 11:00, files ACME-2
// at 10:30 and implements from 11:30 to 12:30 under its tree's open gate; ACME-2, filed in
// backlog under it at 10:30 and never worked, is done in Dispatch at 12:00. With no hold ACME-1
// runs as recorded: the child comes once its planning has started, which no open child holds
// under the cap rule. A hold of ACME-1 until 11:00 moves its planning, and with it the filing, to
// 11:30, so the child does not hang under it at 11:00 and its planning starts then, to 12:00,
// and its implementing at its recorded offset, from 12:30 to 13:30. A run that hung the child
// under it from its recorded 10:30 would hold ACME-1's first phase on it until 12:00.
func TestAFilingOfAChildWithNoWorkStandsOnceTheParentsWorkReachesIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		hold   []window.HoldSpan
		parent IssueResult
	}{
		{
			name:   "the parent runs as recorded",
			parent: ran(t, "10:00", []string{"10:00-12:30"}, "12:30"),
		},
		{
			name:   "a hold moves the parent's work and its filing by an hour",
			hold:   []window.HoldSpan{{Start: at(t, "10:00"), End: at(t, "11:00"), EndedBy: "released"}},
			parent: ran(t, "11:00", []string{"11:00-13:30"}, "13:30"),
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			parent := fixtureIssue(t, "ACME-1", "10:00",
				work(t, phase.Planning, "10:00", "11:00"), work(t, phase.Implementing, "11:30", "12:30"))
			parent.Children = []window.ChildFiling{{Child: "ACME-2", At: at(t, "10:30")}}
			parent.Gates = openedGate(t, "09:00")
			parent.Holds = row.hold
			child := &window.Issue{
				Key: "ACME-2", Project: "ACME",
				Status:  []window.StatusAt{{At: at(t, "10:30"), Status: "backlog"}, {At: at(t, "12:00"), Status: "done"}},
				Parents: []window.ParentLink{{Parent: "ACME-1", From: at(t, "10:30")}},
			}
			got := runFixture(t, fixtureWindow(t, 2, parent, child), Options{
				Admission: "test-cap+cap=2", Merge: "recorded", Priority: "test-arrival", Seed: 1,
			})
			requireIssues(t, got, map[string]IssueResult{"ACME-1": row.parent, "ACME-2": ran(t, "", nil, "")})
		})
	}
}

// A filing of work the run takes out of the issue's work never comes, and the child never
// comes into being: the work that would have filed it is not work the issue runs.
//
// In the first window ACME-1 implements from 10:00 and merges from 10:30, is sent back to
// implementing by a conflict at 11:00, files ACME-2 a quarter of an hour into that rework, merges
// again from 11:30 and holds its retro from 12:00. Its read at 10:50 names the base c1, which the
// branch does not stand at then, so the run's model decides it, clean: the conflict loop, the
// rework with its filing among it, is no work of the run, and ACME-1 waits for its retro, at its
// recorded offset, and is done at 12:30. In the other ACME-1 merges from 10:30 to 11:30 and files
// ACME-2 at 11:15, the record holding no conflict; the run's model decides its read at 10:45 a
// conflict, and the loop it adds replaces the rest of that merging, the filing with it. A hold on
// ACME-1 from 10:40 to 12:00 holds the start of the loop's rework, and the filing does not come
// while it waits: the rework runs from 12:00 for the 45 minutes the window's one conflict loop,
// its other issue's, took, and the return in merging for its 15 to 13:00.
func TestAFilingOfWorkTheRunTakesOutNeverComes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		parent func(t *testing.T) *window.Issue
		model  ConflictModel
		want   map[string]IssueResult
	}{
		{
			name: "a clean decision takes out the rework that files the child",
			parent: func(t *testing.T) *window.Issue {
				t.Helper()
				parent := fixtureIssue(t, "ACME-1", "10:00",
					work(t, phase.Implementing, "10:00", "10:30"),
					work(t, phase.Merging, "10:30", "11:00"),
					work(t, phase.Implementing, "11:00", "11:30"),
					work(t, phase.Merging, "11:30", "12:00"),
					work(t, phase.Retro, "12:00", "12:30"))
				parent.Timeline.Moves = []window.PhaseMove{sentBack(t, "11:00", phase.Merging, "conflict", "conflict")}
				return reads(parent, stateRead(t, "10:50", firstPull, "h1", "c1", true))
			},
			model: neverConflicts,
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-10:30"}, "12:30"),
				"ACME-2": ran(t, "", nil, ""),
			},
		},
		{
			name: "a loop the run adds replaces the work that files the child",
			parent: func(t *testing.T) *window.Issue {
				t.Helper()
				parent := fixtureIssue(t, "ACME-1", "10:00",
					work(t, phase.Implementing, "10:00", "10:30"),
					work(t, phase.Merging, "10:30", "11:30"))
				parent.Holds = []window.HoldSpan{{Start: at(t, "10:40"), End: at(t, "12:00"), EndedBy: "released"}}
				return reads(parent, stateRead(t, "10:45", firstPull, "h1", "c1", false))
			},
			model: alwaysConflicts,
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-10:30", "12:00-12:45"}, "13:00"),
				"ACME-2": ran(t, "", nil, ""),
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			parent := row.parent(t)
			parent.Repo = conflictRepo
			parent.Children = []window.ChildFiling{{Child: "ACME-2", At: at(t, "11:15")}}
			parent.Gates = openedGate(t, "09:00")
			child := fixtureIssue(t, "ACME-2", "11:15", work(t, phase.Implementing, "11:15", "11:45"))
			child.Parents = []window.ParentLink{{Parent: "ACME-1", From: at(t, "11:15")}}
			model := row.model
			got := runFixture(t, recordedBy(conflictWindow(t, 2, parent, child, loopDonor(t)), recordedRule), Options{
				Admission: recordedRule, Merge: "recorded", Priority: "priority-first", Seed: 1, Conflicts: &model,
			})
			for _, key := range []string{"ACME-1", "ACME-2"} {
				if !reflect.DeepEqual(got.Issues[key], row.want[key]) {
					t.Errorf("%s ran as %s; want %s", key, showIssue(got.Issues[key]), showIssue(row.want[key]))
				}
			}
		})
	}
}

// mergeLoop is ACME-1 of the windows below: it implements from 10:00 and merges from 10:30, is
// sent back to implementing at 11:00 by the trigger with the cause given, implements again to
// 11:30 and merges again to 12:00. Its read at 10:50, inside the first merging, names the base
// c1, which the branch does not stand at then, so the run's model decides it. Its pull request 10
// stays in the queue from 10:40 to 10:55, inside the first merging, and leaves it on the conflict,
// and again from 11:45 to 11:55, inside the merging it returned in, and merges.
func mergeLoop(t *testing.T, trigger, cause string) (*window.Issue, window.PullRequest) {
	t.Helper()
	iss := fixtureIssue(t, "ACME-1", "10:00",
		work(t, phase.Implementing, "10:00", "10:30"),
		work(t, phase.Merging, "10:30", "11:00"),
		work(t, phase.Implementing, "11:00", "11:30"),
		work(t, phase.Merging, "11:30", "12:00"))
	iss.Repo = conflictRepo
	iss.Timeline.Moves = []window.PhaseMove{sentBack(t, "11:00", phase.Merging, trigger, cause)}
	reads(iss, stateRead(t, "10:50", firstPull, "h1", "c1", true))
	return iss, pull(firstPull, "ACME-1", nil,
		window.QueueStay{Entered: at(t, "10:40"), Exited: at(t, "10:55"), ExitCause: "conflict"},
		window.QueueStay{Entered: at(t, "11:45"), Exited: at(t, "11:55"), Merged: true, ExitCause: "merged"})
}

// The queue stays of the work a clean decision takes out go with it where that work opened their
// pull request, and a stay of a pull request opened before the loop stands: that is the pull
// request entering the queue again, and the merge the piece the decision leaves standing ends in.
//
// ACME-1 is mergeLoop's under legion-v20.42.5, and its rework opened pull request 20 at 11:05,
// which stays in the queue from 11:10 to 11:20 and is dequeued. The run's model decides the read
// clean, so the conflict loop is no work of the run: 20's stay, of the rework alone, goes with it,
// while 10's second stay stands, after its first, placed after the first merging at its recorded
// offset from that merging's end, 11:45. The queue holds one removal, on the conflict after a
// quarter of an hour, and one merge after ten minutes, and ACME-1 is done when 10 merges, at 11:55.
func TestAConflictLoopTheRunDropsTakesTheQueueStaysOfItsWorkWithIt(t *testing.T) {
	t.Parallel()
	iss, first := mergeLoop(t, "conflict", "conflict")
	opened := pull(secondPull, "ACME-1", nil,
		window.QueueStay{Entered: at(t, "11:10"), Exited: at(t, "11:20"), ExitCause: "dequeued"})
	opened.Created = at(t, "11:05")
	w := withPulls(recordedBy(conflictWindow(t, 2, iss), recordedRule), first, opened)
	model := neverConflicts
	got := runFixture(t, w, Options{
		Admission: recordedRule, Merge: "recorded", Priority: "priority-first", Seed: 1, Conflicts: &model,
	})
	requireDone(t, got, "ACME-1", "11:55:00")
	queue := got.Scorecard.Queues[conflictRepo]
	if removals := queue.Removals; removals["conflict"] != 1 || removals["dequeued"] != 0 {
		t.Errorf("the queue counted removals %v, want one on the conflict and none dequeued", removals)
	}
	if want := (WaitMinutes{MedianMinutes: 15, P90Minutes: 15}); queue.ToRemoval != want {
		t.Errorf("the queue's wait to removal is %+v, want %+v", queue.ToRemoval, want)
	}
	if want := (WaitMinutes{MedianMinutes: 10, P90Minutes: 10}); queue.ToMerge != want {
		t.Errorf("the queue's wait to merge is %+v, want %+v", queue.ToMerge, want)
	}
}

// The merger's ready mark and the opening of a pull request in the work a clean decision takes
// out go with it too, so neither gives back a slot.
//
// In the first window ACME-1 is mergeLoop's under legion-v19.57.3, which keeps a slot in every
// phase until the merger's ready mark, and the merger marks the merging it returned in ready at
// 11:40. The clean answer takes that merging out with its mark: ACME-1 waits after its first
// merging for 10's second stay, which enters at 11:45 and merges at 11:55, and holds its slot
// until it is done then.
//
// In the other ACME-1 implements from 10:00, the reviewer approves its head at 11:00, it accepts
// from 11:00, is sent back to implementing by a conflict at 11:30, opens pull request 20 at 11:40
// in the rework, accepts again from 12:00 and merges from 12:30 to 13:00. Under the daemon's own
// rule the approval binds the slot through accepting and merging, and a pull request opened after
// it would end that binding. Its read at 11:20 names the base c0, which the branch does not stand
// at then, so the run's model decides it, clean: the rework, 20's opening with it, is no work of
// the run, and ACME-1 holds its slot from 10:00 until its merge at 13:00, its merging at its
// recorded offset.
func TestAConflictLoopTheRunDropsTakesItsReadyMarkAndItsOpeningWithIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		admission string
		window    func(t *testing.T) window.Window
		want      IssueResult
	}{
		{
			name: "the merger's ready mark of the merging the issue returned in", admission: "legion-v19.57.3",
			window: func(t *testing.T) window.Window {
				t.Helper()
				iss, first := mergeLoop(t, "checks_red", "red_checks_or_conflict")
				iss.Timeline.Ready = []time.Time{at(t, "11:40")}
				return withPulls(recordedBy(conflictWindow(t, 2, iss), "legion-v19.57.3"), first)
			},
			want: ran(t, "10:00", []string{"10:00-11:55"}, "11:55"),
		},
		{
			name: "the opening of a pull request in the rework", admission: "main+cap=2",
			window: func(t *testing.T) window.Window {
				t.Helper()
				iss := fixtureIssue(t, "ACME-1", "10:00",
					work(t, phase.Implementing, "10:00", "10:30"),
					approvedReview(t, "10:30", "11:00"),
					work(t, phase.Accepting, "11:00", "11:30"),
					work(t, phase.Implementing, "11:30", "12:00"),
					work(t, phase.Accepting, "12:00", "12:30"),
					mergedWork(t, "12:30", "13:00"))
				iss.Repo = conflictRepo
				iss.Timeline.Moves = []window.PhaseMove{sentBack(t, "11:30", phase.Accepting, "conflict", "conflict")}
				reads(iss, stateRead(t, "11:20", firstPull, "h1", "c0", true))
				opened := pull(secondPull, "ACME-1", nil)
				opened.Created = at(t, "11:40")
				return withPulls(recordedBy(conflictWindow(t, 2, iss), recordedRule), opened)
			},
			want: ran(t, "10:00", []string{"10:00-13:00"}, "13:00"),
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			model := neverConflicts
			got := runFixture(t, row.window(t), Options{
				Admission: row.admission, Merge: "recorded", Priority: "priority-first", Seed: 1, Conflicts: &model,
			})
			if !reflect.DeepEqual(got.Issues["ACME-1"], row.want) {
				t.Errorf("ACME-1 ran as %s; want %s", showIssue(got.Issues["ACME-1"]), showIssue(row.want))
			}
		})
	}
}

// The wait of urgent work counts from the moment the run itself first brought the issue to the
// line, which a child's filing moves with its parent's work: the record's own arrival would read a
// slot and a done the run gave earlier as cut, and a child whose filing the run never reached
// never arrived at all. A reopen is no first arrival.
//
// ACME-1 reaches the line at 10:00, and the record shows it planning from 12:00, two hours later,
// and filing ACME-2 at 12:30, which reaches the line then at P0 and implements for an hour. Under
// a cap of two the run starts ACME-1 at 10:00, so ACME-2 is filed and arrives at 10:30, takes a
// slot then and is done at 11:30: no wait for its slot and an hour to done. A link wait that
// stops ACME-1's planning at 10:15, before the filing, leaves ACME-2 never filed, so no P0 work
// arrives. Where the record shows ACME-2 done at 13:30 and opened again at 15:00 for half an hour
// of work, the wait is still read from its first arrival at 10:30: its first slot then, and its
// done at 15:30, five hours on.
func TestTheWaitOfUrgentWorkCountsFromTheRunsOwnFirstArrival(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		admission string
		blocked   bool
		reopened  bool
		want      UrgentWait
	}{
		{
			name: "the parent's work moves the filing two hours earlier", admission: "test-cap+cap=2",
			want: UrgentWait{Issues: 1, Done: WaitMinutes{MedianMinutes: 60, P90Minutes: 60}},
		},
		{
			name: "a filing the parent's work never reaches", admission: "test-cap+cap=2+stops=yes", blocked: true,
		},
		{
			name: "the child opened again after its first arrival", admission: "test-cap+cap=2", reopened: true,
			want: UrgentWait{Issues: 1, Done: WaitMinutes{MedianMinutes: 300, P90Minutes: 300}},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			parent := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Planning, "12:00", "13:00"))
			parent.Children = []window.ChildFiling{{Child: "ACME-2", At: at(t, "12:30")}}
			parent.Gates = openedGate(t, "09:00")
			child := fixtureIssue(t, "ACME-2", "12:30", work(t, phase.Implementing, "12:30", "13:30"))
			child.Parents = []window.ParentLink{{Parent: "ACME-1", From: at(t, "12:30")}}
			rank(t, child, "P0", "b")
			if row.reopened {
				child.Status = append(child.Status,
					window.StatusAt{At: at(t, "13:30"), Status: "done"}, window.StatusAt{At: at(t, "15:00"), Status: "todo"})
				child.Timeline.Segments = append(child.Timeline.Segments, work(t, phase.Implementing, "15:00", "15:30"))
				child.Timeline.Entries = []window.Entry{
					{At: at(t, "12:30"), Tree: "ACME-2", Generation: 1},
					{At: at(t, "15:00"), Tree: "ACME-2", Generation: 2, Reopen: true},
				}
				child.Timeline.Leaves = []window.Leave{{At: at(t, "13:30"), Status: "done"}, {At: at(t, "15:30"), Status: "done"}}
			}
			issues := []*window.Issue{parent, child}
			if row.blocked {
				parent.BlockedBy = []window.BlockLink{{Blocker: "ACME-9", From: at(t, "10:15")}}
				issues = append(issues, fixtureIssue(t, "ACME-9", "10:00"))
			}
			got := runFixture(t, fixtureWindow(t, 2, issues...), Options{
				Admission: row.admission, Merge: "recorded", Priority: "test-arrival", Seed: 1,
			})
			if urgent := got.Scorecard.Urgent["P0"]; urgent != row.want {
				t.Errorf("the run's wait of P0 work is %+v, want %+v", urgent, row.want)
			}
		})
	}
}
