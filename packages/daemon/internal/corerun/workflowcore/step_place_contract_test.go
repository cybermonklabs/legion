package workflowcore_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// isStepPlace is the core's isStepPlace (core/workflow, step.go), which the Lean copy states as
// its own: place names a step of t's line that is neither its retro nor its merge.
func isStepPlace(t workflow.Task, place int64) bool {
	if place < 1 || place > int64(len(t.Line)) {
		return false
	}
	p := t.Line[place-1].Phase
	return p != workflow.Retro && p != workflow.Merging
}

func linePhases(t workflow.Task) []workflow.Phase {
	phases := make([]workflow.Phase, len(t.Line))
	for i, step := range t.Line {
		phases[i] = step.Phase
	}
	return phases
}

// taskByID is the task id of the loaded state s; the test fails when s holds no such task.
func taskByID(t *testing.T, s workflow.State, id string) workflow.Task {
	t.Helper()
	for _, task := range s.Tasks {
		if task.ID == id {
			return task
		}
	}
	t.Fatalf("the loaded state holds no task %s: %+v", id, s.Tasks)
	return workflow.Task{}
}

// placeName names place as a case names it.
func placeName(place record.TaskPlace) string {
	switch place.Kind {
	case record.PlaceStep:
		return fmt.Sprintf("step %d", place.Position)
	case "":
		return "no act"
	}
	return string(place.Kind)
}

// waitsOffStep is each task of s that waits for attestation at a place that is no step place.
func waitsOffStep(s workflow.State) []string {
	var off []string
	for _, t := range s.Tasks {
		if t.Wait == workflow.WaitAttestation && !isStepPlace(t, t.At) {
			off = append(off, fmt.Sprintf("task %s waits for attestation at place %d of %v", t.ID, t.At, linePhases(t)))
		}
	}
	return off
}

// loadOrRefusal is what a new adapter's Load answers for the issue, with what the runner keeps:
// the state, or the load's refusal.
func loadOrRefusal(r *rig) (workflow.State, error) {
	r.t.Helper()
	var s workflow.State
	var refused error
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		kept, err := keptOf(ctx, tx)
		if err != nil {
			return err
		}
		s, refused = r.adapter().Load(ctx, tx, issueKey, workflow.Event{}, kept)
		return nil
	})
	return s, refused
}

// standWaiting writes task running at place, its step waiting for attestation where it stands as
// main's engine writes that wait (record.Store.SetStepWait, which takes the wait only of a running
// task), then keeps it as keep says: running; held for a failed claim, escalated, or for its
// children (record.Store.HoldTask keeps the wait); or held and then released (ReleaseTask keeps it
// too). Only a move and a stop end the wait (MoveTask, StopTask), so these are the rows the record
// can hold with the wait.
func standWaiting(ctx context.Context, tx pgx.Tx, task string, place record.TaskPlace, keep string) error {
	records := record.NewStore()
	id, err := recordtest.TaskOf(ctx, tx, records, issueKey, 7, task)
	if err != nil {
		return err
	}
	if err := records.MoveTask(ctx, tx, id, place, record.TaskRunning); err != nil {
		return err
	}
	if err := waitForAttestation(ctx, tx, task); err != nil {
		return err
	}
	switch keep {
	case "running":
		return nil
	case "held":
		return records.HoldTask(ctx, tx, id, "")
	case "escalated":
		return records.HoldTask(ctx, tx, id, record.HoldEscalated)
	case "children":
		return records.HoldTask(ctx, tx, id, record.HoldForChildren)
	case "released":
		if err := records.HoldTask(ctx, tx, id, ""); err != nil {
			return err
		}
		return records.ReleaseTask(ctx, tx, id)
	}
	return fmt.Errorf("no such keep of the wait: %q", keep)
}

// The Lean copy's premise that a task waiting for attestation stands at a step place (isStepPlace),
// read of every state the loader gives. The plan is a, then v, which only reviews a and does not
// merge, then m, which tests and reviews and merges. Each case writes one row the record can hold
// with the wait (standWaiting), every other task waiting at no act, and loads it:
//   - the places where main's engine writes the wait: its gate (a task that merges waits at its
//     last step while its inputs are not attested), at m's step 2, and its return of failed inputs
//     (a task that implements nothing waits at the step that attests them), at v's step 1 and m's
//     step 1; each kept running, held for each reason, and released;
//   - a wait at m's merge, running and held, which the loader refuses (mergeContract);
//   - controls, rows no writer writes: a wait at m's retro (no place of a line with the retro
//     beside the merge; place 3 on the line of the release before), at m's no act, at v's merge
//     and retro, which v's line holds neither of, and at m's step 2 once a later plan version gives
//     m one step (record.Store.PutPlan keeps a task's place and wait). Each must be refused, or
//     load with the wait where waitsOffStep names it: a check that names none of them is blind to
//     a wait off a step. Each logs which of the two the loader did.
func TestALoadedAttestationWaitStandsAtAStepPlace(t *testing.T) {
	t.Parallel()
	const (
		atStep   = "step"
		refused  = "refused"
		offSteps = "control"
	)
	type stage struct {
		task  string
		place record.TaskPlace
		keep  string
		kind  string
		// then is written after the wait, and note names it.
		then func(ctx context.Context, tx pgx.Tx) error
		note string
	}
	var attesting []stage
	for _, at := range []struct {
		task     string
		position int
	}{{"v", 1}, {"m", 1}, {"m", 2}} {
		for _, keep := range []string{"running", "held", "escalated", "children", "released"} {
			attesting = append(attesting, stage{task: at.task, place: contractStep(at.position), keep: keep, kind: atStep})
		}
	}
	attesting = append(attesting,
		stage{task: "m", place: contractMerge, keep: "running", kind: refused},
		stage{task: "m", place: contractMerge, keep: "held", kind: refused},
		stage{task: "m", place: contractRetro, keep: "running", kind: offSteps},
		stage{task: "m", place: record.TaskPlace{}, keep: "running", kind: offSteps},
		stage{task: "v", place: contractMerge, keep: "running", kind: offSteps},
		stage{task: "v", place: contractRetro, keep: "running", kind: offSteps},
		stage{task: "m", place: contractStep(2), keep: "running", kind: offSteps, note: ", then a plan version giving m one step",
			then: func(ctx context.Context, tx pgx.Tx) error {
				version := record.PlanVersion{Issue: issueKey, Generation: 7, Version: 2, Source: record.PlanSourceDefault, GivenAt: epoch.Add(-time.Minute)}
				m := record.PlanTask{Issue: issueKey, Generation: 7, Task: "m", PlanVersion: 2, BlockText: "Do m.", Needs: []string{"v"}, State: record.TaskWaiting}
				steps := []record.PlanStep{{Issue: issueKey, Generation: 7, Task: "m", Position: 1, Role: "tester", Type: plan.TypeTesting}}
				return record.NewStore().PutPlan(ctx, tx, version, []record.PlanTask{m}, record.NameAgents(nil, nil, nil, steps))
			}})
	loadedState := map[string]workflow.TaskState{"running": workflow.TaskRunning, "held": workflow.TaskHeld,
		"escalated": workflow.TaskHeld, "children": workflow.TaskHeldForChildren, "released": workflow.TaskRunning}
	storedState := map[string]string{"running": "running", "held": "held", "escalated": "held", "children": "held", "released": "running"}
	for _, tc := range []struct {
		name    string
		attests bool
		stages  []stage
	}{
		{name: "an attesting run", attests: true, stages: attesting},
		{name: "a run of the release before", stages: []stage{
			{task: "m", place: contractStep(2), keep: "running", kind: atStep},
			{task: "m", place: contractMerge, keep: "running", kind: refused},
			{task: "m", place: contractRetro, keep: "running", kind: offSteps},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Admitted, nil)
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				return putContractPlan(ctx, tx, tc.attests, contractTask{id: "a", roles: []string{"implementer"}},
					contractTask{id: "v", needs: []string{"a"}, roles: []string{"reviewer"}},
					contractTask{id: "m", needs: []string{"v"}, roles: []string{"tester", "reviewer"}})
			})
			for _, st := range tc.stages {
				name := fmt.Sprintf("%s at %s, %s%s", st.task, placeName(st.place), st.keep, st.note)
				r.write(func(ctx context.Context, tx pgx.Tx) error {
					for _, task := range []string{"a", "v", "m"} {
						if err := standTask(ctx, tx, task, record.TaskPlace{}, record.TaskWaiting); err != nil {
							return err
						}
					}
					if err := standWaiting(ctx, tx, st.task, st.place, st.keep); err != nil || st.then == nil {
						return err
					}
					return st.then(ctx, tx)
				})
				if n := r.count(`select count(*) from plan_tasks where issue = $1 and generation = 7 and step_wait = 'attestation'
					and task = $2 and running_kind = $3 and position = $4 and state = $5`,
					issueKey, st.task, string(st.place.Kind), st.place.Position, storedState[st.keep]); n != 1 {
					t.Fatalf("%s: rows stored so = %d, want 1: this case proves nothing", name, n)
				}
				s, err := loadOrRefusal(r)
				switch st.kind {
				case atStep:
					if err != nil {
						t.Errorf("%s: the load refuses the state: %v", name, err)
						continue
					}
					task := taskByID(t, s, st.task)
					if task.Wait != workflow.WaitAttestation || task.State != loadedState[st.keep] || task.At != int64(st.place.Position) {
						t.Errorf("%s: task %s loads %s at place %d waiting for %q, want %s at place %d waiting for attestation: this case proves nothing",
							name, st.task, task.State, task.At, task.Wait, loadedState[st.keep], st.place.Position)
					}
					if off := waitsOffStep(s); len(off) > 0 {
						t.Errorf("%s: %s", name, strings.Join(off, "; "))
					}
				case refused:
					if want := "task m is stored waiting for attestation at its merge"; err == nil || !strings.Contains(err.Error(), want) {
						t.Errorf("%s: the load answers %v, want a refusal naming %q; the state it gives: %s", name, err, want,
							strings.Join(waitsOffStep(s), "; "))
					}
				case offSteps:
					if err != nil {
						t.Logf("%s: the load refuses the state: %v", name, err)
						continue
					}
					off := waitsOffStep(s)
					if !slices.ContainsFunc(off, func(o string) bool { return strings.HasPrefix(o, "task "+st.task+" ") }) {
						task := taskByID(t, s, st.task)
						t.Errorf("%s: the load gives task %s %s at place %d of %v waiting for %q, and waitsOffStep names it not: %v",
							name, st.task, task.State, task.At, linePhases(task), task.Wait, off)
						continue
					}
					t.Logf("%s: the load gives %s", name, strings.Join(off, "; "))
				}
			}
		})
	}
}

// attestsOffStep is each place of a task of s whose step attests and is no step place.
func attestsOffStep(s workflow.State) []string {
	var off []string
	for _, t := range s.Tasks {
		for i, step := range t.Line {
			if step.Attests && !isStepPlace(t, int64(i+1)) {
				off = append(off, fmt.Sprintf("task %s attests at place %d of %v", t.ID, i+1, linePhases(t)))
			}
		}
	}
	return off
}

// lineShapeBroken is each part of the Lean copy's LineShape that a line of s breaks: no place of
// the line is a retro, a merge is the line's last place, and a merge past place 1 follows a step
// place.
func lineShapeBroken(s workflow.State) []string {
	var broken []string
	for _, t := range s.Tasks {
		for i, step := range t.Line {
			switch step.Phase {
			case workflow.Retro:
				broken = append(broken, fmt.Sprintf("retro: task %s's line %v holds a retro at place %d", t.ID, linePhases(t), i+1))
			case workflow.Merging:
				if i+1 != len(t.Line) {
					broken = append(broken, fmt.Sprintf("last: task %s's merge at place %d is not the last place of its line %v", t.ID, i+1, linePhases(t)))
				}
				if i > 0 && !isStepPlace(t, int64(i)) {
					broken = append(broken, fmt.Sprintf("after a step: task %s's line %v holds a merge at place %d after a place that is no step place",
						t.ID, linePhases(t), i+1))
				}
			}
		}
	}
	return broken
}

// startRun writes the run's row of run_retros for generation as the start of its first phase writes
// it (besideMerge) or the start of a retro step of a run with no row (not besideMerge), at hours
// before epoch (record.Store.MarkRunStarted).
func startRun(ctx context.Context, tx pgx.Tx, generation uint64, besideMerge bool, hours int) error {
	return record.NewStore().MarkRunStarted(ctx, tx, issueKey, generation, issueKey, epoch.Add(-time.Duration(hours)*time.Hour), besideMerge)
}

// carryRun carries generation 6's run to generation 7, as the carry of an orphan does
// (record.Store.CarryRunRetro).
func carryRun(ctx context.Context, tx pgx.Tx) error {
	return record.NewStore().CarryRunRetro(ctx, tx, issueKey, 6, 7, issueKey)
}

// The Lean copy's AttestingLinesNoRetro, read of every state the loader gives: on a plan that
// attests (State.Attests, the run's run_retros.task_attestations), no line holds a retro, a line's
// merge is its last place and follows a step place (LineShape), and, on any plan, Attests stands
// only on a step place (AttestsAtSteps, the stronger reading). The loader builds lines with no
// retro only where the run walks the retro beside the merge (linesOf, retro_beside_merge), so the
// premise holds because every writer of a run's row sets the two together: the start of a first
// phase writes both true and the start of a retro step with no row both false
// (record.Store.MarkRunStarted), a later start keeps the row's pair, a carry copies both from the
// run that started first (CarryRunRetro), and migration 20261206214137 wrote task attestations false
// on every row it found, which 20261207052831, setting the line of the release before on converted
// runs with no plan rows, leaves false. Each plan shape loads on an attesting run its first
// phase started and on one carried from an earlier generation; the chain also loads on each order
// of two writers. Controls: the run of the release before, and a planted row with task attestations
// on the line of the release before, which no writer writes: on each the check must name the
// retro (or the load refuses the planted row), so it is not blind to a line that holds one.
func TestOnAnAttestingPlanNoLineHoldsARetro(t *testing.T) {
	t.Parallel()
	pair := []string{"implementer", "reviewer"}
	type shape struct {
		name  string
		tasks []contractTask
		stand func(ctx context.Context, tx pgx.Tx) error
		// unattested is a shape with no step that attests, which reads the line's shape alone.
		unattested bool
	}
	chain := shape{name: "a chain", tasks: []contractTask{{id: "a", roles: pair}, {id: "b", needs: []string{"a"}, roles: pair}}}
	shapes := []shape{
		{name: "one task", tasks: []contractTask{{id: "x", roles: pair}}},
		chain,
		{name: "a diamond", tasks: []contractTask{{id: "a", roles: []string{"implementer", "tester", "reviewer"}},
			{id: "b", needs: []string{"a"}, roles: pair}, {id: "c", needs: []string{"a"}, roles: pair},
			{id: "d", needs: []string{"b", "c"}, roles: []string{"implementer", "tester", "reviewer"}}}},
		{name: "today's steps with the owner's acceptance",
			tasks: []contractTask{{id: "x", roles: []string{"planner", "implementer", "tester", "reviewer", "acceptance"}}}},
		{name: "a step stored under the merger's role", tasks: []contractTask{{id: "x", roles: []string{"merger", "implementer"}}}},
		{name: "a task that only reviews its input",
			tasks: []contractTask{{id: "a", roles: []string{"implementer"}}, {id: "r", needs: []string{"a"}, roles: []string{"reviewer"}}}},
		{name: "one implementing step", tasks: []contractTask{{id: "x", roles: []string{"implementer"}}}, unattested: true},
		{name: "two tasks no task needs, at their retro and their merge",
			tasks: []contractTask{{id: "a", needs: []string{"c"}, roles: pair}, {id: "b", roles: pair}, {id: "c", roles: pair}},
			stand: func(ctx context.Context, tx pgx.Tx) error {
				if err := standTask(ctx, tx, "c", contractStep(2), record.TaskDone); err != nil {
					return err
				}
				if err := standTask(ctx, tx, "a", contractRetro, record.TaskRunning); err != nil {
					return err
				}
				return standTask(ctx, tx, "b", contractMerge, record.TaskRunning)
			}},
	}
	type run struct {
		name    string
		write   func(ctx context.Context, tx pgx.Tx) error
		attests bool
		planted bool
	}
	firstPhase := run{name: "a run its first phase started", attests: true,
		write: func(ctx context.Context, tx pgx.Tx) error { return startRun(ctx, tx, 7, true, 1) }}
	carried := run{name: "an attesting run carried from generation 6", attests: true, write: func(ctx context.Context, tx pgx.Tx) error {
		if err := startRun(ctx, tx, 6, true, 2); err != nil {
			return err
		}
		return carryRun(ctx, tx)
	}}
	releaseBefore := run{name: "a run of the release before",
		write: func(ctx context.Context, tx pgx.Tx) error { return startRun(ctx, tx, 7, false, 1) }}
	planted := run{name: "a planted row attesting on the line of the release before", attests: true, planted: true,
		write: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `insert into run_retros (issue, generation, tree, started_at, retro_beside_merge, task_attestations)
				values ($1, 7, $1, $2, false, true)`, issueKey, epoch.Add(-time.Hour))
			return err
		}}
	type loadCase struct {
		shape shape
		run   run
	}
	var cases []loadCase
	for _, sh := range shapes {
		for _, rn := range []run{firstPhase, carried, releaseBefore, planted} {
			cases = append(cases, loadCase{shape: sh, run: rn})
		}
	}
	for _, rn := range []run{
		{name: "no row"},
		{name: "a first phase's start after a retro step's", write: func(ctx context.Context, tx pgx.Tx) error {
			if err := startRun(ctx, tx, 7, false, 2); err != nil {
				return err
			}
			return startRun(ctx, tx, 7, true, 1)
		}},
		{name: "a retro step's start after a first phase's", attests: true, write: func(ctx context.Context, tx pgx.Tx) error {
			if err := startRun(ctx, tx, 7, true, 2); err != nil {
				return err
			}
			return startRun(ctx, tx, 7, false, 1)
		}},
		{name: "an earlier attesting run carried onto a later run of the release before", attests: true,
			write: func(ctx context.Context, tx pgx.Tx) error {
				if err := startRun(ctx, tx, 7, false, 1); err != nil {
					return err
				}
				if err := startRun(ctx, tx, 6, true, 2); err != nil {
					return err
				}
				return carryRun(ctx, tx)
			}},
		{name: "an earlier run of the release before carried onto a later attesting run",
			write: func(ctx context.Context, tx pgx.Tx) error {
				if err := startRun(ctx, tx, 7, true, 1); err != nil {
					return err
				}
				if err := startRun(ctx, tx, 6, false, 2); err != nil {
					return err
				}
				return carryRun(ctx, tx)
			}},
	} {
		cases = append(cases, loadCase{shape: chain, run: rn})
	}
	for _, tc := range cases {
		t.Run(tc.shape.name+", "+tc.run.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Admitted, nil)
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				if err := putContractPlan(ctx, tx, false, tc.shape.tasks...); err != nil {
					return err
				}
				if tc.run.write != nil {
					if err := tc.run.write(ctx, tx); err != nil {
						return err
					}
				}
				if tc.shape.stand != nil {
					return tc.shape.stand(ctx, tx)
				}
				return nil
			})
			s, err := loadOrRefusal(r)
			if err != nil {
				if tc.run.planted {
					t.Logf("the load refuses the planted row: %v", err)
					return
				}
				t.Fatalf("the load refuses the state: %v", err)
			}
			merges, attesting := 0, 0
			for _, task := range s.Tasks {
				if workflow.Merges(task) {
					merges++
				}
				for _, step := range task.Line {
					if step.Attests {
						attesting++
					}
				}
			}
			if s.Attests != tc.run.attests || merges == 0 || (attesting == 0) != tc.shape.unattested {
				t.Fatalf("the state loads Attests %t with %d merging lines and %d attesting steps, want Attests %t beside a merge and, unless the shape has none, an attesting step: this case proves nothing",
					s.Attests, merges, attesting, tc.run.attests)
			}
			if off := attestsOffStep(s); len(off) > 0 {
				t.Errorf("Attests off a step place: %s", strings.Join(off, "; "))
			}
			broken := lineShapeBroken(s)
			if s.Attests && !tc.run.planted {
				if len(broken) > 0 {
					t.Errorf("on an attesting plan: %s", strings.Join(broken, "; "))
				}
				return
			}
			if !slices.ContainsFunc(broken, func(b string) bool { return strings.HasPrefix(b, "retro: ") }) {
				t.Errorf("control: lines %v load and lineShapeBroken names no retro: %v", loadedLines(s), broken)
				return
			}
			t.Logf("control: %s", strings.Join(broken, "; "))
		})
	}
}

func loadedLines(s workflow.State) map[string][]workflow.Phase {
	lines := map[string][]workflow.Phase{}
	for _, t := range s.Tasks {
		lines[t.ID] = linePhases(t)
	}
	return lines
}
