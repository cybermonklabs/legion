package record

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// In a plan of several tasks a role's newest run can be another task's: here the run of task c's
// reviewer-2, entered at 5 after the run of task a's reviewer at 3. A completion of task a's
// reviewer whose entry no run of task a stands on, one of no entry, one a later run of its step
// raised past, or one task c's run stands on, is read on task a's row, never on task c's, whose
// claim, record and verdict the handoff would overwrite. Its controls are CompletionRow's
// `RoleRowNow(ofTask, taskRuns, …)` read over every task's runs, under which the first two
// completions are read on task c's row, and its task filter of the runs left out, under which the
// third is.
func TestACompletionOfOneTaskIsReadOnARowOfThatTask(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	own, err := claim.NewToken("legion", issue, claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	second, err := claim.AgentToken("legion", issue, "reviewer-2")
	if err != nil {
		t.Fatal(err)
	}
	ofA := PhaseRow{Issue: issue, Role: claim.RoleReviewer, Claim: own, StepTask: "a", StepPlace: 2}
	ofC := PhaseRow{Issue: issue, Role: claim.RoleReviewer, Claim: second, StepTask: "c", StepPlace: 2}
	runs := []Run{
		{Ref: StepRef{task: TaskID{issue: issue, generation: 1, id: "a"}, kind: PlaceStep, place: 2}, Role: claim.RoleReviewer, Entry: RunEntry{Entry: 3}},
		{Ref: StepRef{task: TaskID{issue: issue, generation: 1, id: "c"}, kind: PlaceStep, place: 2}, Role: claim.RoleReviewer, Entry: RunEntry{Entry: 5}},
	}
	for _, tc := range []struct {
		name  string
		entry int64
	}{
		{"a completion of no entry", 0},
		{"a completion of an entry a later run of its step raised past", 2},
		{"a completion of an entry another task's run stands on", 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := CompletionRow([]PhaseRow{ofA, ofC}, runs, issue, 1, claim.RoleReviewer, tc.entry, "a")
			if got.StepTask != "a" || got.StepPlace != 2 || got.Claim != own {
				t.Fatalf("task a's reviewer's completion of entry %d is read on the row of task %q at place %d, claim %q; want task a's row at place 2, claim %q",
					tc.entry, got.StepTask, got.StepPlace, got.Claim, own)
			}
		})
	}
}

// A role the task gives no place is read among that task's rows too: task b names no reviewer,
// and the reviewer's one row and run are task c's, so a completion of task b's reviewer is read on
// the zero row of no step, never on task c's row now. Its control is CompletionRow read over every
// task's rows and runs, under which the completion is read on task c's row.
func TestARoleATaskGivesNoPlaceIsReadOnNoOtherTasksRow(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	second, err := claim.AgentToken("legion", issue, "reviewer-2")
	if err != nil {
		t.Fatal(err)
	}
	ofC := PhaseRow{Issue: issue, Role: claim.RoleReviewer, Claim: second, StepTask: "c", StepPlace: 2}
	runs := []Run{{Ref: StepRef{task: TaskID{issue: issue, generation: 1, id: "c"}, kind: PlaceStep, place: 2}, Role: claim.RoleReviewer, Entry: RunEntry{Entry: 5}}}
	got := CompletionRow([]PhaseRow{ofC}, runs, issue, 1, claim.RoleReviewer, 0, "b")
	if got.StepTask != "" || got.StepPlace != 0 || got.Claim != "" {
		t.Fatalf("task b's reviewer's completion is read on the row of task %q at place %d, claim %q; want the zero row of no step",
			got.StepTask, got.StepPlace, got.Claim)
	}
}

// Entry numbers count per role, but another claim's higher entry makes no turn stale.
func TestOtherRunEntryCountsOnlyTheSameWorkersOtherSteps(t *testing.T) {
	t.Parallel()
	own, err := claim.NewToken("legion", "LEGION-208", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	second, err := claim.AgentToken("legion", "LEGION-208", "implementer-2")
	if err != nil {
		t.Fatal(err)
	}
	run := func(task, kind string, place int, worker claim.Token, entry int64) Run {
		return Run{Ref: StepRef{task: TaskID{issue: "LEGION-208", generation: 1, id: task}, kind: kind, place: place},
			Role: claim.RoleImplementer, Claim: worker, Entry: RunEntry{Entry: entry}}
	}
	current := run("a", PlaceStep, 3, own, 4)
	earlier := run("a", PlaceStep, 1, own, 2)
	sibling := run("b", PlaceStep, 1, second, 100)
	retro := run("a", PlaceRetro, 0, own, 5)
	anotherTask := run("c", PlaceStep, 1, own, 6)
	for _, tc := range []struct {
		name        string
		current     Run
		runs        []Run
		entry, want int64
	}{
		{"no other step", current, []Run{current}, 4, 0},
		{"own earlier step", current, []Run{current, earlier}, 4, 2},
		{"another agent alone", current, []Run{current, sibling}, 4, 0},
		{"another agent cannot hide own entry", current, []Run{current, sibling, earlier}, 4, 2},
		{"own retro", current, []Run{current, earlier, retro, sibling}, 4, 5},
		{"own other task", current, []Run{current, sibling, anotherTask, retro}, 4, 6},
		{"numbered agent ignores role own claim", sibling, []Run{sibling, earlier, retro, anotherTask}, 100, 0},
		{"no served entry", current, []Run{current, earlier, retro}, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := OtherRunEntry(tc.runs, tc.current, tc.entry); got != tc.want {
				t.Fatalf("other run entry = %d, want %d", got, tc.want)
			}
		})
	}
}

// Reusing only the completing row misses another step's record. Reading every role row
// instead wrongly refuses records belonging to the role's second agent.
func TestPriorHandoffReadsOnlyTheAgentsRuns(t *testing.T) {
	t.Parallel()
	issue := Issue{Key: "LEGION-208", Project: "LEGION", Generation: 1}
	own, err := claim.NewToken("legion", issue.Key, claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	second, err := claim.AgentToken("legion", issue.Key, "reviewer-2")
	if err != nil {
		t.Fatal(err)
	}
	rows := []PhaseRow{
		{Issue: issue.Key, Role: claim.RoleReviewer, StepTask: "a", StepPlace: 2, LastHandoff: "review-1"},
		{Issue: issue.Key, Role: claim.RoleReviewer, StepTask: "a", StepPlace: 4, LastHandoff: "review-2"},
	}
	runs := []Run{
		{Ref: StepRef{task: TaskID{issue: issue.Key, generation: 1, id: "a"}, kind: PlaceStep, place: 2}, Role: claim.RoleReviewer, Claim: own, Entry: RunEntry{Entry: 1}},
		{Ref: StepRef{task: TaskID{issue: issue.Key, generation: 1, id: "a"}, kind: PlaceStep, place: 4}, Role: claim.RoleReviewer, Claim: second, Entry: RunEntry{Entry: 2}},
	}
	for _, tc := range []struct {
		record string
		worker claim.Token
		want   bool
	}{
		{"review-1", own, true}, {"review-2", own, false}, {"review-2", second, true}, {"review-new", own, false},
	} {
		holder, got, err := PriorHandoff(rows, runs, issue, claim.RoleReviewer, tc.worker, tc.record)
		if err != nil || got != tc.want || got && holder.LastHandoff != tc.record {
			t.Fatalf("record %q of %s: holder %+v, %t, %v; want %t", tc.record, tc.worker, holder, got, err, tc.want)
		}
	}
	runs[0].Entry = RunEntry{}
	if _, held, err := PriorHandoff(rows, runs, issue, claim.RoleReviewer, own, "review-1"); err != nil || !held {
		t.Fatalf("record of a run that raised no entry: held %t, %v; want it held by the run's claim", held, err)
	}
}
