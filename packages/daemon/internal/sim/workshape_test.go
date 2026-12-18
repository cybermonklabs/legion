package sim

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// This file holds the tests of the work a rule shapes: the conflict decisions of the spec's R2,
// which drop a recorded conflict loop and add a drawn one, and the four fields of the rule that
// shape work rather than slots.

// The rules these tests register: each is the rule releases 20.25.1 and 20.42.5 ran with one
// field of its own turned on, so that a run of a window those releases recorded runs under a
// rule that differs from the record's in that one field alone.
func init() {
	for _, each := range []struct {
		name string
		doc  string
		turn func(*slotRule)
	}{
		{
			name: "test-holds-acceptance",
			doc:  "release 20.42.5's rule, with an open child holding the issue's acceptance",
			turn: func(r *slotRule) { r.openChildHoldsAcceptance = true },
		},
		{
			name: "test-retro-after-close",
			doc:  "release 20.42.5's rule, with a close opening the retro after it",
			turn: func(r *slotRule) { r.retroAfterClose = true },
		},
		{
			name: "test-defers-conflict",
			doc:  "release 20.42.5's rule, with a conflict in testing or reviewing leaving the round to go on",
			turn: func(r *slotRule) { r.conflictDefersForRound = true },
		},
	} {
		registerOrPanic(Admission, Rule[AdmissionRule]{
			Name: each.name,
			Doc:  each.doc,
			New: func(Params) (AdmissionRule, error) {
				rule := windowOneRule()
				rule.name = each.name
				each.turn(&rule)
				return rule, nil
			},
		})
	}
}

// recordedBy is w as a window one release recorded: one part over the whole of it under the
// rule named, which a run compares the rule it takes with.
func recordedBy(w window.Window, rule string) window.Window {
	w.Parts = []window.Part{{From: w.From, To: w.To, Release: rule, Commit: strings.Repeat("0", 40), Rule: rule}}
	return w
}

// recordedRule is the rule the windows of these tests were recorded under.
const recordedRule = "legion-v20.42.5"

// alwaysConflicts and neverConflicts are conflict models a run reads one answer from: a chance
// of one and a chance of none, so that no draw of the run moves what it decides.
var (
	alwaysConflicts = ConflictModel{Stretches: 1, Conflicts: 1}
	neverConflicts  = ConflictModel{Stretches: 1, Conflicts: 0}
)

// loopDonor is an issue whose record holds one conflict loop, which is the whole of the
// distribution a run of these windows draws a loop from: it merges from 09:30, is sent back to
// implementing at 10:00 by a conflict, implements again for 45 minutes and merges again for 15,
// with a worker in a turn through each of those segments.
func loopDonor(t *testing.T) *window.Issue {
	t.Helper()
	iss := fixtureIssue(t, "ACME-9", "09:00",
		work(t, phase.Implementing, "09:00", "09:30"),
		work(t, phase.Merging, "09:30", "10:00"),
		work(t, phase.Implementing, "10:00", "10:45"),
		work(t, phase.Merging, "10:45", "11:00"))
	iss.Repo = conflictRepo
	iss.Timeline.Turns = turns(t, "implementer", "09:00", "09:30", "merger", "09:30", "10:00",
		"implementer", "10:00", "10:45", "merger", "10:45", "11:00")
	iss.Timeline.Moves = []window.PhaseMove{{
		At: at(t, "10:00"), From: string(phase.Merging), To: string(phase.Implementing),
		Trigger: "conflict", Cause: "conflict",
	}}
	return iss
}

// modelRead is a recorded read of a pull request's merge state that no verdict of the window
// can answer again: the window holds no pull request of the issue, so a run that did not keep
// the record's own answer asks its conflict model. GitHub answered it conflicting where
// conflict says so.
func modelRead(t *testing.T, clock string, conflict bool) window.MergeStateRead {
	t.Helper()
	read := stateRead(t, clock, firstPull, "h1", "c0", conflict)
	return read
}

// TestACleanDecisionDropsTheRecordedConflictLoop proves R2 on the work: where a run decides a
// read of a merge state clean and the record held a conflict at that read, the loop the record
// shows — the send-back and the rework it caused — is no work of the run.
func TestACleanDecisionDropsTheRecordedConflictLoop(t *testing.T) {
	t.Parallel()
	fixture := func(t *testing.T) window.Window {
		t.Helper()
		iss := fixtureIssue(t, "ACME-1", "10:00",
			work(t, phase.Implementing, "10:00", "11:00"),
			work(t, phase.Merging, "11:00", "11:30"),
			work(t, phase.Implementing, "11:30", "12:00"),
			work(t, phase.Merging, "12:00", "12:30"))
		iss.Repo = conflictRepo
		iss.Timeline.Moves = []window.PhaseMove{{
			At: at(t, "11:30"), From: string(phase.Merging), To: string(phase.Implementing),
			Trigger: "conflict", Cause: "conflict",
		}}
		reads(iss, modelRead(t, "11:29", true))
		return recordedBy(conflictWindow(t, 2, iss), recordedRule)
	}
	for _, each := range []struct {
		name   string
		model  ConflictModel
		done   string
		rounds float64
	}{
		{name: "the run decides the read a conflict, as the record did", model: alwaysConflicts, done: "12:30", rounds: 1},
		{name: "the run decides the read clean", model: neverConflicts, done: "11:30", rounds: 0},
	} {
		t.Run(each.name, func(t *testing.T) {
			t.Parallel()
			model := each.model
			got := runFixture(t, fixture(t), Options{
				Admission: recordedRule, Merge: "recorded", Priority: "priority-first",
				Seed: 1, Conflicts: &model,
			})
			if done := clock(got.Issues["ACME-1"].Done); done != each.done+":00" {
				t.Errorf("ACME-1 was done at %s, want %s", done, each.done)
			}
			if rounds := got.Scorecard.Loops["conflict"].Rounds; float64(rounds) != each.rounds {
				t.Errorf("the run counted %d rounds of the conflict loop, want %v", rounds, each.rounds)
			}
		})
	}
}

// TestAConflictDecisionAddsADrawnLoop proves R2 on the work the other way: where a run decides
// a read a conflict and the record held none, a conflict loop is added, its lengths drawn from
// the loops the record holds, and the run's output names the distribution they came from.
func TestAConflictDecisionAddsADrawnLoop(t *testing.T) {
	t.Parallel()
	iss := fixtureIssue(t, "ACME-1", "10:00",
		work(t, phase.Implementing, "10:00", "11:00"),
		work(t, phase.Merging, "11:00", "11:30"))
	iss.Repo = conflictRepo
	reads(iss, modelRead(t, "11:29", false))
	w := recordedBy(conflictWindow(t, 2, iss, loopDonor(t)), recordedRule)

	model := alwaysConflicts
	got := runFixture(t, w, Options{
		Admission: recordedRule, Merge: "recorded", Priority: "priority-first",
		Seed: 1, Conflicts: &model,
	})
	// The read falls at 11:29, 45 minutes of rework follow it and the 15 minutes the loop took
	// to merge again follow those.
	if done := clock(got.Issues["ACME-1"].Done); done != "12:29:00" {
		t.Errorf("ACME-1 was done at %s, want 12:29:00", done)
	}
	// The window also holds the one loop the donor's own record shows, which the run counts
	// beside the loop the decision added.
	if rounds := got.Scorecard.Loops["conflict"].Rounds; rounds != 2 {
		t.Errorf("the run counted %d rounds of the conflict loop, want 2", rounds)
	}
	drawn := slices.IndexFunc(got.Distributions, func(d Distribution) bool { return d.Name == string(DrawnConflictLoop) })
	if drawn < 0 {
		t.Fatalf("the run names no %q among its distributions: %+v", DrawnConflictLoop, got.Distributions)
	}
	if draws := got.Distributions[drawn].Draws; draws != 1 {
		t.Errorf("the run made %d draws of a conflict loop, want 1", draws)
	}
	if from := got.Distributions[drawn].From; from == "" {
		t.Error("the run names no source for the conflict loops it drew from")
	}
}

// TestARulesConflictPathShapesTheConflictLoop proves that the conflict path of the rule shapes
// the loop a decision adds: a path that moves the issue back to implementing gives it a slot
// again for the rework and opens a round of the send-back loop, and one that keeps its phase
// does neither.
func TestARulesConflictPathShapesTheConflictLoop(t *testing.T) {
	t.Parallel()
	fixture := func(t *testing.T) window.Window {
		t.Helper()
		iss := fixtureIssue(t, "ACME-1", "10:00",
			work(t, phase.Implementing, "10:00", "11:00"),
			work(t, phase.Merging, "11:00", "11:30"))
		iss.Repo = conflictRepo
		reads(iss, modelRead(t, "11:29", false))
		return recordedBy(conflictWindow(t, 2, iss, loopDonor(t)), recordedRule)
	}
	for _, each := range []struct {
		name   string
		rule   string
		slots  []string
		rounds int
	}{
		{
			name:  "a rule whose conflicting head moves back to implementing",
			rule:  recordedRule,
			slots: []string{"10:00-11:00", "11:29-12:14"},
			// The donor's own recorded loop is the other round.
			rounds: 2,
		},
		{
			name:   "a rule whose implementer merges the base forward in the phase the issue stands in",
			rule:   "legion-v22.14.1",
			slots:  []string{"10:00-11:00"},
			rounds: 1,
		},
	} {
		t.Run(each.name, func(t *testing.T) {
			t.Parallel()
			model := alwaysConflicts
			got := runFixture(t, fixture(t), Options{
				Admission: each.rule, Merge: "recorded", Priority: "priority-first",
				Seed: 1, Conflicts: &model,
			})
			slots := make([]string, 0, len(got.Issues["ACME-1"].Slots))
			for _, slot := range got.Issues["ACME-1"].Slots {
				slots = append(slots, clock(slot.Taken)[:5]+"-"+clock(slot.Given)[:5])
			}
			if !slices.Equal(slots, each.slots) {
				t.Errorf("ACME-1 held the slots %v, want %v", slots, each.slots)
			}
			if rounds := got.Scorecard.Loops["conflict"].Rounds; rounds != each.rounds {
				t.Errorf("the run counted %d rounds of the conflict loop, want %d", rounds, each.rounds)
			}
		})
	}
}

// TestAnOpenChildHoldsAcceptanceUnderARuleThatSaysSo proves that the rule's field holds the end
// of an issue's acceptance while a child of it is open, where the record was written under a
// rule that let the acceptance end.
func TestAnOpenChildHoldsAcceptanceUnderARuleThatSaysSo(t *testing.T) {
	t.Parallel()
	fixture := func(t *testing.T) window.Window {
		t.Helper()
		parent := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Accepting, "10:00", "12:00"))
		parent.Gates = openedGate(t, "10:00")
		child := fixtureIssue(t, "ACME-2", "11:00", work(t, phase.Implementing, "11:00", "13:00"))
		child.Parents = []window.ParentLink{{Parent: "ACME-1", From: at(t, "11:00")}}
		return recordedBy(fixtureWindow(t, 2, parent, child), recordedRule)
	}
	for _, each := range []struct {
		name string
		rule string
		done string
	}{
		{name: "the rule the record was written under", rule: recordedRule, done: "12:00:00"},
		{name: "a rule under which an open child holds the acceptance", rule: "test-holds-acceptance", done: "13:00:00"},
	} {
		t.Run(each.name, func(t *testing.T) {
			t.Parallel()
			got := runFixture(t, fixture(t), Options{
				Admission: each.rule, Merge: "recorded", Priority: "priority-first", Seed: 1,
			})
			if done := clock(got.Issues["ACME-1"].Done); done != each.done {
				t.Errorf("ACME-1 was done at %s, want %s", done, each.done)
			}
		})
	}
}

// TestARetroAfterCloseMovesTheMergeEarlier proves that the rule's field orders an issue's retro
// after its close rather than before its merge, so that the pull request of the issue enters
// its merge queue earlier and waits there longer.
func TestARetroAfterCloseMovesTheMergeEarlier(t *testing.T) {
	t.Parallel()
	fixture := func(t *testing.T) window.Window {
		t.Helper()
		iss := fixtureIssue(t, "ACME-1", "10:00",
			work(t, phase.Implementing, "10:00", "11:00"),
			work(t, phase.Retro, "11:00", "12:00"),
			work(t, phase.Merging, "12:00", "12:30"))
		iss.Repo = conflictRepo
		w := conflictWindow(t, 2, iss)
		stay := window.QueueStay{Entered: at(t, "12:10"), Exited: at(t, "12:25"), Merged: true, ExitCause: "merged"}
		return recordedBy(withPulls(w, pull(firstPull, "ACME-1", nil, stay)), recordedRule)
	}
	for _, each := range []struct {
		name  string
		rule  string
		waits float64
	}{
		{name: "the rule the record was written under", rule: recordedRule, waits: 15},
		{name: "a rule under which the close opens the retro after it", rule: "test-retro-after-close", waits: 75},
	} {
		t.Run(each.name, func(t *testing.T) {
			t.Parallel()
			got := runFixture(t, fixture(t), Options{
				Admission: each.rule, Merge: "recorded", Priority: "priority-first", Seed: 1,
			})
			if waits := got.Scorecard.Queues[conflictRepo].ToMerge.MedianMinutes; waits != each.waits {
				t.Errorf("the pull request waited %v minutes to merge, want %v", waits, each.waits)
			}
		})
	}
}

// A stage whose record holds two retros is ordered once: each retro goes past the work that
// follows it, the retros keeping their own order, and the merge moves ahead of both as it does
// for a stage of one retro. ACME-1's record, under legion-v20.42.5, implements from 10:00 to
// 11:00, runs its retro R1 to 11:30 and its retro R2 to 12:00, and merges to 12:30. Its pull
// request 20 enters the queue at 11:10, ten minutes into R1, and is dequeued at 12:20, and its
// pull request 10 stays in the queue from 12:10 to 12:25 and merges. Under a rule whose close
// opens the retro after it, the merging runs from 11:00 to 11:30, R1 to 12:00 and R2 to 12:30:
// 10 enters at 11:10 and waits 75 minutes to merge, and 20 enters at 11:40.
func TestAStageOfTwoRetrosIsOrderedOnce(t *testing.T) {
	t.Parallel()
	fixture := func(t *testing.T) window.Window {
		t.Helper()
		iss := fixtureIssue(t, "ACME-1", "10:00",
			work(t, phase.Implementing, "10:00", "11:00"),
			work(t, phase.Retro, "11:00", "11:30"),
			work(t, phase.Retro, "11:30", "12:00"),
			work(t, phase.Merging, "12:00", "12:30"))
		iss.Repo = conflictRepo
		w := conflictWindow(t, 2, iss)
		stay := queueStay(t, "12:10", "12:25", "merged")
		inRetro := pull(secondPull, "ACME-1", nil, queueStay(t, "11:10", "12:20", "dequeued"))
		return recordedBy(withPulls(w, pull(firstPull, "ACME-1", nil, stay), inRetro), recordedRule)
	}
	for _, each := range []struct {
		name  string
		rule  string
		waits float64
		stays []string
	}{
		{
			name: "the rule the record was written under", rule: recordedRule, waits: 15,
			stays: []string{"11:10:00-12:20:00 removed:dequeued", "12:10:00-12:25:00 merged"},
		},
		{
			name: "a rule under which the close opens the retro after it", rule: "test-retro-after-close", waits: 75,
			stays: []string{"11:10:00-12:25:00 merged", "11:40:00-12:20:00 removed:dequeued"},
		},
	} {
		t.Run(each.name, func(t *testing.T) {
			t.Parallel()
			opts := Options{Admission: each.rule, Merge: "recorded", Priority: "priority-first", Seed: 1}
			got := runFixture(t, fixture(t), opts)
			if waits := got.Scorecard.Queues[conflictRepo].ToMerge.MedianMinutes; waits != each.waits {
				t.Errorf("the pull request waited %v minutes to merge, want %v", waits, each.waits)
			}
			requireStays(t, fixture(t), opts, each.stays...)
		})
	}
}

// A rule that differs from the record's in both of the choices that move a retro, as `main` and
// each recorded release do, moves the stage once: run under a recorded release, a window recorded
// under `main` has each retro moved back past the work before it once, so the retros moved past
// the same work stand in the reverse of their order, and the stage is laid out once, from the
// place of the first. ACME-1's record implements from 10:00 to 11:00, merges to 11:30,
// implements again to 12:00, and runs its retro R1 to 12:30 and its retro R2 to 13:30. Its pull
// request 10 enters the queue at 12:10, ten minutes into R1, and merges at 13:20; its pull
// request 20 enters at 12:40, ten minutes into R2, and is dequeued at 13:25. Under
// legion-v20.42.5 R2 runs from 11:30 to 12:30, R1 to 13:00 and the implementing to 13:30, so 20
// enters at 11:40 and 10 at 12:40.
func TestARuleThatDiffersInBothRetroChoicesMovesTheStageOnce(t *testing.T) {
	t.Parallel()
	iss := fixtureIssue(t, "ACME-1", "10:00",
		work(t, phase.Implementing, "10:00", "11:00"),
		work(t, phase.Merging, "11:00", "11:30"),
		work(t, phase.Implementing, "11:30", "12:00"),
		work(t, phase.Retro, "12:00", "12:30"),
		work(t, phase.Retro, "12:30", "13:30"))
	iss.Repo = conflictRepo
	w := recordedBy(withPulls(conflictWindow(t, 2, iss),
		pull(firstPull, "ACME-1", nil, queueStay(t, "12:10", "13:20", "merged")),
		pull(secondPull, "ACME-1", nil, queueStay(t, "12:40", "13:25", "dequeued"))), "main")
	requireStays(t, w, Options{Admission: recordedRule, Merge: "recorded", Priority: "priority-first", Seed: 1},
		"11:40:00-13:25:00 removed:dequeued", "12:40:00-13:20:00 merged")
}

// TestAConflictDefersForTheRoundUnderARuleThatSaysSo proves that the rule's field leaves the
// round in testing to go on at a conflicting head, so that the loop a decision adds follows the
// round rather than cutting it short.
func TestAConflictDefersForTheRoundUnderARuleThatSaysSo(t *testing.T) {
	t.Parallel()
	fixture := func(t *testing.T) window.Window {
		t.Helper()
		iss := fixtureIssue(t, "ACME-1", "10:00",
			work(t, phase.Implementing, "10:00", "11:00"),
			work(t, phase.Testing, "11:00", "12:00"))
		iss.Repo = conflictRepo
		reads(iss, modelRead(t, "11:29", false))
		return recordedBy(conflictWindow(t, 2, iss, loopDonor(t)), recordedRule)
	}
	for _, each := range []struct {
		name string
		rule string
		done string
	}{
		{name: "the rule the record was written under", rule: recordedRule, done: "12:29:00"},
		{name: "a rule under which a conflict in testing waits for the round", rule: "test-defers-conflict", done: "13:00:00"},
	} {
		t.Run(each.name, func(t *testing.T) {
			t.Parallel()
			model := alwaysConflicts
			got := runFixture(t, fixture(t), Options{
				Admission: each.rule, Merge: "recorded", Priority: "priority-first",
				Seed: 1, Conflicts: &model,
			})
			if done := clock(got.Issues["ACME-1"].Done); done != each.done {
				t.Errorf("ACME-1 was done at %s, want %s", done, each.done)
			}
		})
	}
}

// The rework of a conflict loop that waited for the round is work the issue runs: the loop
// follows the round, its rework in a turn of its own and then the segment the issue returned
// in, so the issue holds its slot with a worker in a turn throughout and not idle for the
// rework's length. The window is the one above, run under the rule that defers for the round:
// an hour of implementing, an hour of testing, each with a worker in a turn throughout, then
// the loop's 45 minutes of rework and the 15 minutes it took to come back, three hours of work
// in all.
func TestTheReworkOfADeferredConflictLoopIsWorkTheIssueRuns(t *testing.T) {
	t.Parallel()
	iss := fixtureIssue(t, "ACME-1", "10:00",
		work(t, phase.Implementing, "10:00", "11:00"),
		work(t, phase.Testing, "11:00", "12:00"))
	iss.Repo = conflictRepo
	iss.Timeline.Turns = turns(t, "implementer", "10:00", "11:00", "tester", "11:00", "12:00")
	reads(iss, modelRead(t, "11:29", false))
	model := alwaysConflicts
	got := runFixture(t, recordedBy(conflictWindow(t, 2, iss, loopDonor(t)), recordedRule), Options{
		Admission: "test-defers-conflict", Merge: "recorded", Priority: "priority-first",
		Seed: 1, Conflicts: &model,
	})
	if done := clock(got.Issues["ACME-1"].Done); done != "13:00:00" {
		t.Errorf("ACME-1 was done at %s, want 13:00:00", done)
	}
	if hours := got.Scorecard.SlotHoursInTurn; hours != 3+loopDonorHours {
		t.Errorf("the run held a slot with a worker in a turn for %v hours, want %v", hours, 3+loopDonorHours)
	}
	if hours := got.Scorecard.SlotHoursNoTurn; hours != 0 {
		t.Errorf("the run held a slot with no worker in a turn for %v hours, want 0", hours)
	}
}

// loopDonorHours is how long the donor of the window's one conflict loop holds a slot with a
// worker in a turn: its half hour of implementing from 09:00 and the three quarters of an hour
// its own conflict loop reworked, the merging between them keeping no slot under the rule
// these windows run.
const loopDonorHours = 1.25

// TestARunOverSeedsCountsTheConflictsOfEachSeedByPhase proves that a run over seeds keeps the
// conflicts each of its seeds decided, by the phase the issue stood in, so that a reader of a
// forecast reads every seed and not the first alone.
func TestARunOverSeedsCountsTheConflictsOfEachSeedByPhase(t *testing.T) {
	t.Parallel()
	iss := fixtureIssue(t, "ACME-1", "10:00",
		work(t, phase.Implementing, "10:00", "11:00"),
		work(t, phase.Merging, "11:00", "11:30"))
	iss.Repo = conflictRepo
	reads(iss, modelRead(t, "11:29", false))
	w := recordedBy(conflictWindow(t, 2, iss, loopDonor(t)), recordedRule)

	seeds := []uint64{1, 2, 3, 4, 5}
	model := alwaysConflicts
	opts := Options{
		Admission: recordedRule, Merge: "recorded", Priority: "priority-first",
		Seeds: seeds, Conflicts: &model,
	}
	report, err := RunSeeds(w, opts)
	if err != nil {
		t.Fatalf("RunSeeds: %v", err)
	}
	if len(report.ConflictPhases) != len(seeds) {
		t.Fatalf("the run kept the conflicts of %d seeds, want %d", len(report.ConflictPhases), len(seeds))
	}
	for at, seed := range seeds {
		each := opts
		each.Seed, each.Seeds = seed, nil
		result := runFixture(t, w, each)
		want := result.Conflicts.ByPhase()
		if !reflect.DeepEqual(report.ConflictPhases[at], want) {
			t.Errorf("seed %d decided %v, and the run over seeds kept %v", seed, want, report.ConflictPhases[at])
		}
	}
}

// A piece a rule lays out again keeps the read at its end where the models drew its length: the
// read moves to the piece's new end, and the piece decides it as it ends. ACME-1's record, under
// legion-v20.42.5, implements from 10:00 to 11:00, runs its retro from 11:00 to 12:00 and merges
// from 12:00 to 12:20, where the daemon read its pull request's merge state. The daemon's own rule
// runs the retro beside the merge. The models give every segment thirty minutes, so implementing
// ends at 10:30 and the relaid merging runs to 11:00, where the run decides that read.
func TestARelaidPieceOfADrawnLengthDecidesTheReadAtItsEnd(t *testing.T) {
	t.Parallel()
	iss := fixtureIssue(t, "ACME-1", "10:00",
		work(t, phase.Implementing, "10:00", "11:00"),
		work(t, phase.Retro, "11:00", "12:00"),
		work(t, phase.Merging, "12:00", "12:20"))
	iss.Repo = conflictRepo
	reads(iss, stateRead(t, "12:20", firstPull, "h1", "c2", false))
	w := withPulls(recordedBy(conflictWindow(t, 2, iss), recordedRule), pull(firstPull, "ACME-1", nil))
	model := neverConflicts
	got := runFixture(t, w, Options{
		Admission: "main", Merge: "recorded", Priority: "priority-first", Seed: 1,
		Lengths: drawnLengths{}, Conflicts: &model,
	})
	if decided := len(got.Conflicts.Decisions); decided != 1 {
		t.Fatalf("the run decided %d reads; want 1, the read at the end of the relaid merging", decided)
	}
	if decided := got.Conflicts.Decisions[0].At; !decided.Equal(at(t, "11:00")) {
		t.Errorf("the read was decided at %s; want 11:00:00, the relaid merging's end", clock(decided))
	}
}
