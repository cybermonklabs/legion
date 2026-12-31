package record_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	. "github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
)

func checkerPlan(issue string, generation uint64, state TaskState, place TaskPlace) (PlanVersion, []PlanTask, []PlanStep) {
	v := PlanVersion{Issue: issue, Generation: generation, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
	tasks := []PlanTask{{Issue: issue, Generation: generation, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: state, Place: place}}
	steps := []PlanStep{
		{Issue: issue, Generation: generation, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: issue, Generation: generation, Task: "a", Position: 2, Role: "checker", Type: "review"},
	}
	return v, tasks, steps
}

func stepRun(t *testing.T, tx pgx.Tx, issue string, generation uint64, task string, place TaskPlace, agent claim.Agent) Run {
	t.Helper()
	token, err := claim.AgentToken("legion", issue, agent)
	must(t, err)
	run, err := startTestRun(context.Background(), tx, taskOf(t, tx, issue, generation, task).ID,
		place, token, string(agent), RunEntry{}, planGivenAt)
	must(t, err)
	return run
}

func TestAnIssueReadsTheRoleOfItsRunningStep(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	records := NewStore()
	running := issueFixture("LEGION-208")
	running.Phase = phase.Step
	held := issueFixture("LEGION-209")
	held.Phase, held.Hold = phase.Held, &Hold{From: phase.Step, Reason: HoldEscalated}
	bare := issueFixture("LEGION-210")
	earlier := issueFixture("LEGION-211")
	stopped := issueFixture("LEGION-213")
	stopped.Phase, stopped.Hold = phase.Held, &Hold{From: phase.Step, Reason: HoldTaskStopped}
	issues := []Issue{running, held, bare, earlier, stopped}
	inTx(t, st, func(tx pgx.Tx) {
		atStep := TaskPlace{Kind: PlaceStep, Position: 2}
		v, tasks, steps := checkerPlan(running.Key, running.Generation, TaskRunning, atStep)
		putPlan(t, tx, v, tasks, steps)
		stepRun(t, tx, running.Key, running.Generation, "a", atStep, "checker")
		v, tasks, steps = checkerPlan(held.Key, held.Generation, TaskRunning, atStep)
		putPlan(t, tx, v, tasks, steps)
		stepRun(t, tx, held.Key, held.Generation, "a", atStep, "checker")
		must(t, recordtest.SeedHeldTask(ctx, tx, taskOf(t, tx, held.Key, held.Generation, "a").ID, held.Hold.Reason))
		v, tasks, steps = checkerPlan(earlier.Key, earlier.Generation-1, TaskRunning, atStep)
		putPlan(t, tx, v, tasks, steps)
		v, tasks, steps = checkerPlan(stopped.Key, stopped.Generation, TaskRunning, atStep)
		putPlan(t, tx, v, tasks, steps)
		ended := stepRun(t, tx, stopped.Key, stopped.Generation, "a", atStep, "checker")
		must(t, records.StopTask(ctx, tx, taskOf(t, tx, stopped.Key, stopped.Generation, "a").ID, "the owner stopped it"))
		if ok, err := endTestRun(ctx, tx, ended.Ref); err != nil || !ok {
			t.Fatalf("end the run the stop of %s ended = %t, %v", stopped.Key, ok, err)
		}
		for i, issue := range issues {
			seedAt(t, tx, issue, issue.Phase)
			must(t, records.PutSlot(ctx, tx, Slot{Issue: issue.Key, Index: i, AdmittedAt: planGivenAt}))
		}
	})

	recorded := map[string]string{running.Key: "checker", held.Key: "checker", bare.Key: "", earlier.Key: "", stopped.Key: "checker"}
	inTx(t, st, func(tx pgx.Tx) {
		for key, wanted := range recorded {
			var got string
			must(t, tx.QueryRow(ctx, `select observed_step_role from issues where key = $1`, key).Scan(&got))
			if got != wanted {
				t.Errorf("the write of %s recorded the observed step role %q, want %q", key, got, wanted)
			}
		}
	})

	want := map[string]claim.Role{running.Key: "checker", held.Key: "checker", bare.Key: "", earlier.Key: ""}
	inTx(t, st, func(tx pgx.Tx) {
		reads := map[string]func() ([]Issue, error){
			"Issues":        func() ([]Issue, error) { return records.Issues(ctx, tx) },
			"LiveIssues":    func() ([]Issue, error) { return records.LiveIssues(ctx, tx, running.Project) },
			"SlottedIssues": func() ([]Issue, error) { return records.SlottedIssues(ctx, tx, running.Project) },
			"Issue": func() ([]Issue, error) {
				var issues []Issue
				for key := range want {
					issue, err := records.Issue(ctx, tx, key)
					if err != nil || issue == nil {
						return nil, err
					}
					issues = append(issues, *issue)
				}
				return issues, nil
			},
			"TreeIssues": func() ([]Issue, error) {
				var issues []Issue
				for key := range want {
					tree, err := records.TreeIssues(ctx, tx, key)
					if err != nil {
						return nil, err
					}
					issues = append(issues, tree...)
				}
				return issues, nil
			},
		}
		for name, read := range reads {
			issues, err := read()
			must(t, err)
			seen := map[string]bool{}
			for _, issue := range issues {
				if wanted, ok := want[issue.Key]; ok {
					seen[issue.Key] = true
					if got := roleAtStep(issue); got != wanted {
						t.Errorf("%s reads %s with the role %q at step, want %q", name, issue.Key, got, wanted)
					}
				}
			}
			if len(seen) != len(want) {
				t.Errorf("%s read %d of the %d issues, so it proves nothing of the others: %v", name, len(seen), len(want), seen)
			}
		}

		read, err := records.Issue(ctx, tx, running.Key)
		must(t, err)
		if got := roleAtStep(*read); got != "checker" {
			t.Errorf("RunningAt(step) of %s names %q, want checker", running.Key, got)
		}
		if got := read.RunningAt(phase.Implementing); len(got) != 0 {
			t.Errorf("RunningAt(implementing) of %s = %+v, want none: its task stands at step 2", running.Key, got)
		}
		if !KeepsSlot(*read) || !AtWork(*read, TreeGate{}) {
			t.Errorf("an issue at step keeps its slot %t and is at work %t, want both", KeepsSlot(*read), AtWork(*read, TreeGate{}))
		}
		heldRead, err := records.Issue(ctx, tx, held.Key)
		must(t, err)
		if got := heldRead.RunningAt(phase.Held); len(got) != 0 {
			t.Errorf("RunningAt(held) of %s = %+v, want none: no step runs at a hold", held.Key, got)
		}
		if got := heldRead.RunningAt(heldRead.Hold.From); len(got) != 1 || got[0].Role != "checker" {
			t.Errorf("RunningAt(%s) of %s, held from it, = %+v, want the checker's step, which the issue's hold holds", heldRead.Hold.From, held.Key, got)
		}
		if !KeepsSlot(*heldRead) {
			t.Errorf("an issue held from step keeps no slot, want it to keep the slot of step")
		}
	})
}

func roleAtStep(issue Issue) claim.Role {
	if at := issue.RunningAt(phase.Step); len(at) > 0 {
		return at[0].Role
	}
	return ""
}

func TestAStepThatWaitsForItsAgentIsNoStepRoleTheIssueRecords(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	records := NewStore()
	issue := issueFixture("LEGION-213")
	issue.Phase = phase.Step
	at := TaskPlace{Kind: PlaceStep, Position: 2}
	v := PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
	var tasks []PlanTask
	var steps []PlanStep
	for id, second := range map[string]string{"a": "checker", "b": "critic"} {
		tasks = append(tasks, PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: id, PlanVersion: 1, BlockText: "Check " + id + ".", State: TaskRunning, Place: at})
		steps = append(steps,
			PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: id, Position: 1, Role: "implementer", Type: "implementation"},
			PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: id, Position: 2, Role: second, Type: "review"})
	}
	recorded := func() string {
		t.Helper()
		var got string
		inTx(t, st, func(tx pgx.Tx) {
			seedAt(t, tx, issue, issue.Phase)
			must(t, tx.QueryRow(ctx, `select observed_step_role from issues where key = $1`, issue.Key).Scan(&got))
		})
		return got
	}
	since := planGivenAt
	inTx(t, st, func(tx pgx.Tx) {
		putPlan(t, tx, v, tasks, steps)
		must(t, records.SetStepWait(ctx, tx, issue.Key, issue.Generation, "a", StepWaitAgent, &since))
		stepRun(t, tx, issue.Key, issue.Generation, "b", at, "reviewer")
	})
	if got := recorded(); got != "critic" {
		t.Fatalf("%s with a's checker step waiting records the step role %q, want %q, b's running step", issue.Key, got, "critic")
	}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.SetStepWait(ctx, tx, issue.Key, issue.Generation, "a", StepWaitNone, nil))
		stepRun(t, tx, issue.Key, issue.Generation, "a", at, "checker")
	})
	if got := recorded(); got != "checker" {
		t.Fatalf("%s with a's wait ended records the step role %q, want %q, a's step first in task id order", issue.Key, got, "checker")
	}
}

func TestAnIssueAtStepRecordsTheStepRoleOfItsOwnScope(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	records := NewStore()
	at := TaskPlace{Kind: PlaceStep, Position: 2}
	for _, tc := range []struct {
		key  string
		a, b string
		want claim.Role
	}{
		{key: "LEGION-214", a: "checker", b: "linter", want: "checker"},
		{key: "LEGION-215", a: "tester", b: "checker", want: "checker"},
	} {
		issue := issueFixture(tc.key)
		issue.Phase = phase.Step
		v := PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
		var tasks []PlanTask
		var steps []PlanStep
		for _, task := range []struct{ id, second string }{{"a", tc.a}, {"b", tc.b}} {
			tasks = append(tasks, PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: task.id, PlanVersion: 1, BlockText: "Check " + task.id + ".",
				State: TaskRunning, Place: at})
			steps = append(steps,
				PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: task.id, Position: 1, Role: "implementer", Type: "implementation"},
				PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: task.id, Position: 2, Role: task.second, Type: "testing"})
		}
		inTx(t, st, func(tx pgx.Tx) {
			putPlan(t, tx, v, tasks, steps)
			for _, task := range []struct{ id, second string }{{"a", tc.a}, {"b", tc.b}} {
				stepRun(t, tx, issue.Key, issue.Generation, task.id, at, claim.Agent(task.second))
			}
			seedAt(t, tx, issue, phase.Step)
		})
		inTx(t, st, func(tx pgx.Tx) {
			read, err := records.Issue(ctx, tx, issue.Key)
			must(t, err)
			if read == nil {
				t.Fatalf("%s is not recorded after its write", issue.Key)
			}
			runs, err := records.OpenRuns(ctx, tx, []string{issue.Key})
			must(t, err)
			if worker := read.RunWorkerAt(runs, "", phase.Step); read.ObservedStepRole != tc.want || worker != tc.want {
				t.Errorf("%s at step records the step role %q with %q working its step, want %q, the step of its own scope",
					issue.Key, read.ObservedStepRole, worker, tc.want)
			}
		})
	}
}

func TestAnIssuesStepRoleIsGatedByItsRowsAndNotTheCopyOfItsPhase(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	records := NewStore()
	for _, tc := range []struct {
		key    string
		places []TaskPlace
		copied phase.Phase
		want   claim.Role
	}{
		{key: "LEGION-216", places: []TaskPlace{{Kind: PlaceStep, Position: 2}}, copied: phase.Implementing, want: "checker"},
		{key: "LEGION-217", places: []TaskPlace{{Kind: PlaceStep, Position: 1}, {Kind: PlaceStep, Position: 2}}, copied: phase.Step},
	} {
		issue := issueFixture(tc.key)
		v := PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
		var tasks []PlanTask
		var steps []PlanStep
		ids := []string{"a", "b"}[:len(tc.places)]
		for i, id := range ids {
			tasks = append(tasks, PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: id, PlanVersion: 1, BlockText: "Check " + id + ".",
				State: TaskRunning, Place: tc.places[i]})
			steps = append(steps,
				PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: id, Position: 1, Role: "implementer", Type: "implementation"},
				PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: id, Position: 2, Role: "checker", Type: "review"})
		}
		inTx(t, st, func(tx pgx.Tx) {
			putPlan(t, tx, v, tasks, steps)
			for i, id := range ids {
				if tc.places[i].Position == 2 {
					stepRun(t, tx, issue.Key, issue.Generation, id, tc.places[i], "checker")
				}
			}
			must(t, recordtest.WriteIssue(ctx, tx, records, issue))
			_, err := tx.Exec(ctx, `update issues set phase = $2 where key = $1`, issue.Key, string(tc.copied))
			must(t, err)
		})
		inTx(t, st, func(tx pgx.Tx) {
			read, err := records.Issue(ctx, tx, issue.Key)
			must(t, err)
			if read == nil {
				t.Fatalf("%s is not recorded after its write", issue.Key)
			}
			if read.Phase != tc.copied {
				t.Fatalf("UNKNOWN: %s reads the copy of its phase %s, want %s, the copy written over: the case's premise", issue.Key, read.Phase, tc.copied)
			}
			if read.ObservedStepRole != tc.want {
				t.Errorf("%s reads the step role %q with its copy at %s, want %q, from where its rows put it", issue.Key, read.ObservedStepRole, tc.copied, tc.want)
			}
		})
	}
}
