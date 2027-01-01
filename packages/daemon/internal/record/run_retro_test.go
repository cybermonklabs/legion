package record

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func TestARunRetroSaysWhatTheRunHadAndWhetherItsRetroAfterTheCloseIsOpen(t *testing.T) {
	t.Parallel()
	started := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	retro := started.Add(time.Hour)
	opened := started.Add(2 * time.Hour)
	ended := opened.Add(30 * time.Minute)
	for _, tc := range []struct {
		name                         string
		row                          RunRetro
		retroHad, afterClose, isOpen bool
	}{
		{
			name: "a run that started and has had no retro",
			row:  RunRetro{Issue: "LEGION-208", Generation: 2, Tree: "LEGION-200", StartedAt: started},
		},
		{
			name:     "a retro that started inside the run before the close",
			row:      RunRetro{Issue: "LEGION-208", Generation: 2, Tree: "LEGION-200", StartedAt: started, RetroStartedAt: &retro},
			retroHad: true,
		},
		{
			name: "a retro opened after the close, not yet reported",
			row: RunRetro{Issue: "LEGION-208", Generation: 2, Tree: "LEGION-200", StartedAt: started, RetroStartedAt: &retro,
				OpenedAt: &opened, Agent: "legion-legion-legion-208-implementer"},
			retroHad: true, afterClose: true, isOpen: true,
		},
		{
			name: "a retro after the close that its report ended",
			row: RunRetro{Issue: "LEGION-208", Generation: 2, Tree: "LEGION-200", StartedAt: started, RetroStartedAt: &retro,
				OpenedAt: &opened, Agent: "legion-legion-legion-208-implementer",
				EndedAt: &ended, Outcome: RetroOutcomePassed, EndedBy: RetroEndReport},
			retroHad: true, afterClose: true,
		},
		{
			name: "a retro beside the merge that the merger's return stopped",
			row: RunRetro{Issue: "LEGION-208", Generation: 2, Tree: "LEGION-200", StartedAt: started, RetroStartedAt: &retro,
				OpenedAt: &opened, Agent: "legion-legion-legion-208-implementer",
				EndedAt: &ended, Outcome: RetroOutcomeStopped, EndedBy: RetroEndReturn},
			retroHad: true, afterClose: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.row.RetroHad(); got != tc.retroHad {
				t.Errorf("RetroHad() = %t, want %t", got, tc.retroHad)
			}
			if got := tc.row.AfterClose(); got != tc.afterClose {
				t.Errorf("AfterClose() = %t, want %t", got, tc.afterClose)
			}
			if got := tc.row.Open(); got != tc.isOpen {
				t.Errorf("Open() = %t, want %t", got, tc.isOpen)
			}
		})
	}
	if got, want := (RunRetro{EndedBy: RetroEndReturn}).EndedHow(), "when the merger sent the work back"; got != want {
		t.Errorf("EndedHow(RetroEndReturn) = %q, want %q", got, want)
	}
	if got, want := (RunRetro{EndedBy: RetroEndRestart}).EndedHow(), "when its task, stopped at its merge, started again"; got != want {
		t.Errorf("EndedHow(RetroEndRestart) = %q, want %q", got, want)
	}
	if got, want := (RunRetro{EndedBy: RetroEndMergeMoved}).EndedHow(), "when a later version of the plan moved the merge away from its task"; got != want {
		t.Errorf("EndedHow(RetroEndMergeMoved) = %q, want %q", got, want)
	}
	if got, want := (RunRetro{EndedBy: RetroEndNextChange}).EndedHow(), "when a next change of the issue started"; got != want {
		t.Errorf("EndedHow(RetroEndNextChange) = %q, want %q", got, want)
	}
}

func TestTheTaskOfARetroIsReadAtItsOwnGeneration(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := NewStore()
	const issue = "LEGION-1"
	const agent claim.Token = "legion-legion-legion-1-implementer"
	place := StepPlace{Task: "a", Kind: PlaceRetro}
	at := time.Date(2026, 11, 17, 1, 0, 0, 0, time.UTC)
	inTx(t, st, func(tx pgx.Tx) {
		first, err := records.StartRun(t.Context(), tx, runTask(t, tx, issue, 1, "a"), TaskPlace{Kind: PlaceRetro}, runStart(place, agent, at))
		must(t, err)
		end(t, tx, first.Ref)
		if got, err := RetroTaskOf(t.Context(), tx, issue, 1); err != nil || got != "a" {
			t.Fatalf("the task of the first retro before a second generation = %q, %v; want a", got, err)
		}
		_, err = records.StartRun(t.Context(), tx, runTask(t, tx, issue, 2, "a"), TaskPlace{Kind: PlaceRetro}, runStart(place, agent, at.Add(time.Hour)))
		must(t, err)
		for _, tc := range []struct {
			generation uint64
			want       string
		}{{1, "a"}, {2, "a"}, {3, ""}} {
			got, err := RetroTaskOf(t.Context(), tx, issue, tc.generation)
			if err != nil || got != tc.want {
				t.Errorf("the task of retro generation %d = %q, %v; want %q", tc.generation, got, err, tc.want)
			}
		}
	})
}

func TestANewRunBeganWhereItsFirstStepDidWhateverItsDate(t *testing.T) {
	t.Parallel()
	const issue, root, other = "LEGION-2", "LEGION-1", "LEGION-3"
	const agent claim.Token = "legion-legion-legion-2-implementer"
	place := StepPlace{Task: "a", Kind: PlaceStep, Place: 1}
	message := time.Date(2026, 12, 21, 18, 0, 0, 0, time.UTC)
	type run struct {
		tree    string
		dated   int
		carried bool
		undated bool
		steps   []int
	}
	first := run{tree: root, dated: -3, steps: []int{-3}}
	for _, tc := range []struct {
		name       string
		runs       []run
		unrecorded bool
		want       bool
	}{
		{name: "the one run goes on", runs: []run{{tree: root, dated: -3, steps: []int{-3, 1}}}},
		{name: "a new run is dated before the message and began after it", runs: []run{first, {tree: root, dated: -1, steps: []int{1}}}, want: true},
		{name: "a new run began before the message and goes on", runs: []run{first, {tree: root, dated: -2, steps: []int{-2, 1}}}},
		{name: "a new run began with a step of no date and goes on", runs: []run{first, {tree: root, dated: -2, undated: true, steps: []int{1}}}},
		{name: "a new run has no step yet", runs: []run{first, {tree: root, dated: -1}}},
		{name: "a new run is dated after the message and has no step yet", runs: []run{first, {tree: root, dated: 1}}, want: true},
		{name: "the issue is at a new run that the record holds no row of", runs: []run{first}, unrecorded: true, want: true},
		{name: "the run is carried into a tree of its own", runs: []run{first, {tree: issue, dated: -3, carried: true, steps: []int{1}}}},
		{name: "the run is carried two times", runs: []run{first, {tree: issue, dated: -3, carried: true, steps: []int{1}}, {tree: issue, dated: -3, carried: true, steps: []int{2}}}},
		{name: "a new run began after the message and is carried", runs: []run{first, {tree: root, dated: -1, steps: []int{1}}, {tree: issue, dated: -1, carried: true, steps: []int{2}}}, want: true},
		{name: "a new run is in another tree and is dated as the run before it", runs: []run{first, {tree: issue, dated: -3, steps: []int{1}}}, want: true},
		{name: "a new run is in another tree and has a later date", runs: []run{first, {tree: other, dated: -1, steps: []int{1}}}, want: true},
		{name: "a new run follows a carried one", runs: []run{first, {tree: issue, dated: -3, carried: true, steps: []int{1}}, {tree: issue, dated: -1, steps: []int{2}}}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			records := NewStore()
			current := len(tc.runs)
			if tc.unrecorded {
				current++
			}
			inTx(t, st, func(tx pgx.Tx) {
				_, err := tx.Exec(t.Context(), `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
					values ($1, $1, 'LEGION', $1, 'implementing', $2, 'in_progress', 'a', 1)`, issue, current)
				must(t, err)
				for i, r := range tc.runs {
					generation := uint64(i + 1)
					must(t, records.MarkRunStarted(t.Context(), tx, issue, generation, r.tree, message.Add(time.Duration(r.dated)*time.Hour), true))
					if r.carried {
						must(t, records.PutHandedOverRoot(t.Context(), tx, HandedOverRoot{Issue: issue, Generation: generation}))
					}
					task := runTask(t, tx, issue, generation, place.Task)
					if r.undated {
						started, err := records.StartRun(t.Context(), tx, task, place.TaskPlace(), runStart(place, agent, time.Time{}))
						must(t, err)
						end(t, tx, started.Ref)
					}
					for _, at := range r.steps {
						started, err := records.StartRun(t.Context(), tx, task, place.TaskPlace(), runStart(place, agent, message.Add(time.Duration(at)*time.Hour)))
						must(t, err)
						end(t, tx, started.Ref)
					}
				}
				newest, err := records.NewestRunRetro(t.Context(), tx, issue)
				must(t, err)
				if got, err := records.RunBeganAfter(t.Context(), tx, Issue{Key: issue, Generation: uint64(current)}, newest, message); err != nil || got != tc.want {
					t.Fatalf("a new run began after the message: %t, %v; want %t", got, err, tc.want)
				}
			})
		})
	}
}

func TestARetroTaskHoldsOutOfTheWorkflowOrInMergingAtItsRun(t *testing.T) {
	t.Parallel()
	issue := func(at phase.Phase, status string, generation uint64) Issue {
		return Issue{Key: "LEGION-208", Tree: "LEGION-208", Phase: at, Status: status, Generation: generation}
	}
	heldFrom := func(from phase.Phase, status string, generation uint64) Issue {
		held := issue(phase.Held, status, generation)
		held.Hold = &Hold{From: from}
		return held
	}
	heldEscalated := heldFrom(phase.Merging, "retro", 2)
	heldEscalated.Hold.Reason = HoldEscalated
	for _, tc := range []struct {
		name  string
		issue Issue
		holds bool
	}{
		{"closed, the retro after its close", issue(phase.Done, DoneStatus, 2), true},
		{"in merging at the retro's run, the retro beside the merge", issue(phase.Merging, "retro", 2), true},
		{"in merging at a later run", issue(phase.Merging, "retro", 3), false},
		{"in verifying at the retro's run, after the merge", issue(phase.Verifying, "testing", 2), true},
		{"in verifying at a later run", issue(phase.Verifying, "testing", 3), false},
		{"held from merging for a failed worker", heldFrom(phase.Merging, "retro", 2), true},
		{"held from merging for an escalation", heldEscalated, true},
		{"held from merging at a later run", heldFrom(phase.Merging, "retro", 3), false},
		{"held from implementing", heldFrom(phase.Implementing, "in_progress", 2), false},
		{"sent back to implementing", issue(phase.Implementing, "in_progress", 2), false},
		{"in the retro phase of the release before", issue(phase.Retro, "retro", 2), false},
	} {
		if got := RetroTaskHolds(tc.issue, 2); got != tc.holds {
			t.Errorf("%s: RetroTaskHolds = %t, want %t", tc.name, got, tc.holds)
		}
	}
}

func TestARetroIsNamedByWhereItsIssueStoodAtItsRun(t *testing.T) {
	t.Parallel()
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

func TestBothLinesOfATaskHoldTheSameSteps(t *testing.T) {
	t.Parallel()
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

// The rules a next change carries onto its plan (CarryRunRules) are no start of its run: the
// change's generation holds no run_retros row after the carry, whose started_at stays not null, and
// its plan reads the carried rules where it would read none. The run's start (MarkRunStarted) then
// writes the row with its start and the carried rules, not the column's default; a generation that
// carried none takes the default; and a row that stands keeps its rules whatever a later carry
// writes on its plan. Run 1 attests (the default of a run its first phase starts) and is carried to
// 2; run 3 does not (a run whose retro started with no row) and is carried to 4; 5 carries nothing.
//
// The faults it catches are a carry that writes a run row (a start before the run's), a plan read
// that ignores the carried rules, and a start that takes the default over them.
func TestCarriedRunRulesAreNoStartAndTheRunsStartTakesThem(t *testing.T) {
	st := migratedStore(t)
	records := NewStore()
	const issue = "LEGION-1"
	at := time.Date(2026, 12, 21, 18, 0, 0, 0, time.UTC)
	inTx(t, st, func(tx pgx.Tx) {
		ctx := t.Context()
		for generation := 1; generation <= 5; generation++ {
			if _, err := tx.Exec(ctx, `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
				values ($1, $2, 1, 'owner', 'doc', 'legion-legion-legion-1-architect', $3)`, issue, generation, at); err != nil {
				t.Fatal(err)
			}
		}
		must(t, records.MarkRunStarted(ctx, tx, issue, 1, issue, at, true))
		must(t, records.MarkRunStarted(ctx, tx, issue, 3, issue, at, false))
		must(t, records.CarryRunRules(ctx, tx, issue, 1, 2))
		must(t, records.CarryRunRules(ctx, tx, issue, 3, 4))
		run := func(generation uint64) *RunRetro {
			t.Helper()
			row, err := records.RunRetro(ctx, tx, issue, generation)
			must(t, err)
			return row
		}
		for generation, want := range map[uint64]bool{2: true, 4: false, 5: false} {
			if row := run(generation); row != nil {
				t.Fatalf("generation %d holds a run row %+v after the carry, want none: a carry starts no run", generation, *row)
			}
			if got := readPlan(t, tx, issue, generation).TaskAttestations; got != want {
				t.Errorf("the plan at generation %d attests %t before its run starts, want %t", generation, got, want)
			}
		}
		start := at.Add(time.Hour)
		for _, generation := range []uint64{2, 4, 5} {
			must(t, records.MarkRunStarted(ctx, tx, issue, generation, issue, start, true))
		}
		for generation, want := range map[uint64]bool{2: true, 4: false, 5: true} {
			row := run(generation)
			if row == nil || !row.StartedAt.Equal(start) || row.TaskAttestations != want || !row.RetroBesideMerge {
				t.Errorf("the run row at generation %d after its start = %+v, want started at %s, attesting %t, beside the merge", generation, row, start, want)
			}
			if got := readPlan(t, tx, issue, generation).TaskAttestations; got != want {
				t.Errorf("the plan at generation %d attests %t after its run started, want %t", generation, got, want)
			}
		}
		must(t, records.CarryRunRules(ctx, tx, issue, 3, 2))
		must(t, records.MarkRunStarted(ctx, tx, issue, 2, issue, at, true))
		if row := run(2); row == nil || !row.TaskAttestations || !row.StartedAt.Equal(at) {
			t.Errorf("run 2 after a later carry and an earlier start = %+v, want it attesting still, started at %s", row, at)
		}
	})
}
