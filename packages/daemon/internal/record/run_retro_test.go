package record

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A run's row and its task's retro tell three things apart that the close and every fence behind
// them read (INFRA-5602's P1): a run whose retro never started, a retro that started inside the run
// before its issue closed, which the run had and which is no retro after a close (a retro that
// passed, one that moved the work back, one stopped at its bound, whichever step the row came from),
// and the retro Legion runs of a task after the close, which is open from its opening to its end.
// Only the last is a retro anything waits for, and only the second and the last count as the run's
// retro: the issue that closes after a retro of its run gets none. The run's row says whether it had
// a retro (RunRetro.RetroHad, its first task retro's start); the task's retro says whether its retro
// of no phase opened and is open (TaskRetro.AfterClose, TaskRetro.Open).
func TestARunRetroSaysWhatTheRunHadAndWhetherItsRetroAfterTheCloseIsOpen(t *testing.T) {
	started := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	retro := started.Add(time.Hour)
	opened := started.Add(2 * time.Hour)
	bound := retro.Add(24 * time.Hour)
	ended := opened.Add(30 * time.Minute)
	run := RunRetro{Issue: "LEGION-208", Generation: 2, Tree: "LEGION-200", StartedAt: started}
	if run.RetroHad() {
		t.Error("a run that started and has had no retro reads RetroHad true")
	}
	run.RetroStartedAt = &retro
	if !run.RetroHad() {
		t.Error("a run whose task's retro started reads RetroHad false")
	}
	for _, tc := range []struct {
		name               string
		row                TaskRetro
		afterClose, isOpen bool
	}{
		{
			name: "a retro that started inside the run before the close",
			row:  TaskRetro{Issue: "LEGION-208", Generation: 2, Task: "default", Tree: "LEGION-200", RetroStartedAt: retro},
		},
		{
			name: "a retro opened after the close, not yet reported",
			row: TaskRetro{Issue: "LEGION-208", Generation: 2, Task: "default", Tree: "LEGION-200", RetroStartedAt: retro,
				OpenedAt: &opened, BoundAt: &bound, Agent: "legion-legion-legion-208-implementer"},
			afterClose: true, isOpen: true,
		},
		{
			name: "a retro after the close that its report ended",
			row: TaskRetro{Issue: "LEGION-208", Generation: 2, Task: "default", Tree: "LEGION-200", RetroStartedAt: retro,
				OpenedAt: &opened, BoundAt: &bound, Agent: "legion-legion-legion-208-implementer",
				EndedAt: &ended, Outcome: RetroOutcomePassed, EndedBy: RetroEndReport},
			afterClose: true,
		},
		{
			name: "a retro beside the merge that the merger's return stopped",
			row: TaskRetro{Issue: "LEGION-208", Generation: 2, Task: "default", Tree: "LEGION-200", RetroStartedAt: retro,
				OpenedAt: &opened, BoundAt: &bound, Agent: "legion-legion-legion-208-implementer",
				EndedAt: &ended, Outcome: RetroOutcomeStopped, EndedBy: RetroEndReturn},
			afterClose: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.row.AfterClose(); got != tc.afterClose {
				t.Errorf("AfterClose() = %t, want %t", got, tc.afterClose)
			}
			if got := tc.row.Open(); got != tc.isOpen {
				t.Errorf("Open() = %t, want %t", got, tc.isOpen)
			}
		})
	}
	if got, want := (TaskRetro{EndedBy: RetroEndReturn}).EndedHow(), "when the merger sent the work back"; got != want {
		t.Errorf("EndedHow(RetroEndReturn) = %q, want %q", got, want)
	}
	if got, want := (TaskRetro{EndedBy: RetroEndNextChange}).EndedHow(), "when a next change of the issue started"; got != want {
		t.Errorf("EndedHow(RetroEndNextChange) = %q, want %q", got, want)
	}
}

// The task of a retro of no phase is taken where its issue is out of the workflow, the retro after
// its close, and where its issue stands in merging or verifying at the retro's own run (StandsIn),
// the retro beside the merge: in merging, or held from it, as a merger whose claim failed or an
// escalation holds it, which leaves the retro going on, and in verifying after the merge, whose
// close the retro does not hold. Anywhere else in the workflow it is dropped: back in its steps,
// held from an earlier step, held for its children, or in a later run. Where a plan names the
// retro's own task, that task's standing decides too: at its merge or done at it, its retro beside
// its merge holds while the issue stands where its other tasks put it, a reviewing step of another
// task that merges by itself (R13); back at its steps, the issue's own standing decides.
//
// The fault is a hold read from the issue's standing alone, under which the retro of a task at its
// merge is dropped while another task reviews (the driven TestAPlanOfTwoMergingTasksMergesBoth
// stood so: a's retro start finished without acting).
func TestARetroTaskHoldsOutOfTheWorkflowOrInMergingAtItsRun(t *testing.T) {
	issue := func(at phase.Phase, status string, generation uint64) Issue {
		return Issue{Key: "LEGION-208", Tree: "LEGION-208", Phase: at, Status: status, Generation: generation}
	}
	heldFrom := func(from phase.Phase, status string, generation uint64) Issue {
		held := issue(phase.Held, status, generation)
		held.Hold = &Hold{From: from}
		return held
	}
	heldForChildren := heldFrom(phase.Merging, "in_review", 2)
	heldForChildren.Hold.Reason = HoldForChildren
	heldEscalated := heldFrom(phase.Merging, "retro", 2)
	heldEscalated.Hold.Reason = HoldEscalated
	atMerge := &PlanTask{Task: "a", State: TaskRunning, Place: TaskPlace{Kind: PlaceMerge}}
	doneAtMerge := &PlanTask{Task: "a", State: TaskDone}
	backAtStep := &PlanTask{Task: "a", State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 1}}
	for _, tc := range []struct {
		name  string
		issue Issue
		task  *PlanTask
		holds bool
	}{
		{"closed, the retro after its close", issue(phase.Done, DoneStatus, 2), nil, true},
		{"in merging at the retro's run, the retro beside the merge", issue(phase.Merging, "retro", 2), nil, true},
		{"in merging at a later run", issue(phase.Merging, "retro", 3), nil, false},
		{"in verifying at the retro's run, after the merge", issue(phase.Verifying, "testing", 2), nil, true},
		{"in verifying at a later run", issue(phase.Verifying, "testing", 3), nil, false},
		{"held from merging for a failed worker", heldFrom(phase.Merging, "retro", 2), nil, true},
		{"held from merging for an escalation", heldEscalated, nil, true},
		{"held from merging for its children", heldForChildren, nil, false},
		{"held from merging at a later run", heldFrom(phase.Merging, "retro", 3), nil, false},
		{"held from implementing", heldFrom(phase.Implementing, "in_progress", 2), nil, false},
		{"sent back to implementing", issue(phase.Implementing, "in_progress", 2), nil, false},
		{"in the retro phase of the release before", issue(phase.Retro, "retro", 2), nil, false},
		{"its task at its merge while another task reviews", issue(phase.Reviewing, "needs_review", 2), atMerge, true},
		{"its task done at its merge while another task implements", issue(phase.Implementing, "in_progress", 2), doneAtMerge, true},
		{"its task at its merge in a later run", issue(phase.Reviewing, "needs_review", 3), atMerge, false},
		{"its task at its merge, held for children", heldForChildren, atMerge, false},
		{"its task sent back to its steps", issue(phase.Implementing, "in_progress", 2), backAtStep, false},
	} {
		if got := RetroTaskHolds(tc.issue, 2, tc.task); got != tc.holds {
			t.Errorf("%s: RetroTaskHolds = %t, want %t", tc.name, got, tc.holds)
		}
	}
}

// Each text an agent or an operator reads names the retro of no phase of a run by where its issue
// stands at that run: the retro beside the merge while the issue is in the workflow, and the retro
// after the close once it has left it. A todo takes the issue into a later run, whose record says
// nothing of where the issue stood in the retro's run, so a text about that run's retro, a refusal
// of its late report among them, names it by the name true of both kinds.
func TestARetroIsNamedByWhereItsIssueStoodAtItsRun(t *testing.T) {
	for _, tc := range []struct {
		name  string
		issue Issue
		want  string
	}{
		{"in merging at the retro's run", Issue{Key: "LEGION-208", Phase: phase.Merging, Status: "retro", Generation: 1}, "retro beside the merge"},
		{"closed at the retro's run", Issue{Key: "LEGION-208", Phase: phase.Done, Status: DoneStatus, Generation: 1}, "retro after the close"},
		{"in the workflow at a later run, after a todo", Issue{Key: "LEGION-208", Phase: phase.Admitted, Status: "todo", Generation: 2}, "retro of no phase"},
		{"closed at a later run", Issue{Key: "LEGION-208", Phase: phase.Done, Status: DoneStatus, Generation: 2}, "retro of no phase"},
	} {
		if got := RetroName(tc.issue, 1); got != tc.want {
			t.Errorf("%s: RetroName of run 1 = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// The lines of one task's steps differ only after the steps: the line of a run whose row holds
// retro_beside_merge false ends with the retro and the merge (Line), the line of the retro beside
// the merge with the merge alone (the steps then merging, which the workflow's Walk.walkLine
// builds), and the line of a task that does not merge at its last step (Line). LineSteps reads the
// same steps off each, so a place on any of them derives the same phase.
func TestBothLinesOfATaskHoldTheSameSteps(t *testing.T) {
	steps := []PlanStep{{Position: 1, Role: "implementer"}, {Position: 2, Role: "tester"}}
	today, alone := Line(steps, true), Line(steps, false)
	beside := append(slices.Clone(alone), phase.Merging)
	if want := []phase.Phase{phase.Implementing, phase.Testing, phase.Retro, phase.Merging}; !slices.Equal(today, want) {
		t.Fatalf("Line = %v, want %v", today, want)
	}
	if want := []phase.Phase{phase.Implementing, phase.Testing}; !slices.Equal(alone, want) {
		t.Fatalf("Line of a task that does not merge = %v, want %v", alone, want)
	}
	for _, line := range [][]phase.Phase{today, beside, alone} {
		if got, want := LineSteps(line), []phase.Phase{phase.Implementing, phase.Testing}; !slices.Equal(got, want) {
			t.Errorf("LineSteps(%v) = %v, want %v", line, got, want)
		}
		if got := PhaseAt(line, TaskPlace{Kind: PlaceStep, Position: 2}, TaskRunning); got != phase.Testing {
			t.Errorf("PhaseAt(%v) at step 2 = %s, want testing", line, got)
		}
	}
	for _, line := range [][]phase.Phase{today, beside} {
		if got := PhaseAt(line, TaskPlace{Kind: PlaceRetro}, TaskRunning); got != phase.Retro {
			t.Errorf("PhaseAt(%v) at the retro = %s, want retro", line, got)
		}
	}
}
