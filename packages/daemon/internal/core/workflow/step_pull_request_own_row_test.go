package workflow

import (
	"reflect"
	"slices"
	"testing"
)

// A pull request event reads the row of the step its task stands at, as the settle does, never the
// implementer's row of another place: a step moves only on its own row. These are model-level cases
// (the copy's Workflow.Faults.PullRequestOwnRow): task z stands at place 2 of the line [implementer,
// builder (implementing), merger], which no loaded plan holds (plan.RunsAs runs only the implementer
// as implementing and every other role as step), so the table drives the core with that state. The
// only row is the implementer's of place 1, completed at h2, and the builder's run at place 2 is
// open. On its own pull request open at h2, closed with z's work on main or off it, or merged at h3,
// the event finds no completion in the builder's row and records the pull request only; a read of the
// implementer's row would move z off the builder's step, or end its hold, on another step's
// completion, and a move would leave it waiting at its merge's gate with no row of its own. The
// controls: a plain implementer's line moves as before, and the builder's own row completed at h2
// moves z on that row and ends the builder's run (entry 2), not the implementer's (entry 1): at its
// pull request open at h2, merged at h3, and closed.
func TestAPullRequestEventMovesATaskOnlyOnItsOwnStepsRow(t *testing.T) {
	t.Parallel()
	implementer := LineStep{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true}
	builder := LineStep{Phase: Implementing, Role: "builder", Claim: "b"}
	merger := LineStep{Phase: Merging, Role: Merger, Claim: "m"}
	tester := LineStep{Phase: Testing, Role: Tester, Claim: "t"}
	implementerRun := Run{Task: "z", Place: 1, Role: Implementer, Claim: "i", Entry: 1, Given: true, Phase: Implementing}
	builderRun := Run{Task: "z", Place: 2, Role: "builder", Claim: "b", Entry: 2, Given: true, Phase: Implementing}
	implRow := Row{Task: "z", Place: 1, Role: Implementer, Claim: "i", Commit: "h2", Completed: 100}
	builderRow := Row{Task: "z", Place: 2, Role: "builder", Claim: "b", Commit: "h2", Completed: 120}
	pullRequest := func(state, head string) PullRequest { return PullRequest{State: state, Head: head, Task: "z"} }
	openAtH2 := pullRequest(PullRequestOpen, "h2")
	event := func(pr PullRequest) Event {
		return NewPullRequest(250, PullRequestEvent{Task: "z", PullRequest: pr})
	}
	z := func(line []LineStep, at int64, passedHeadOnMain bool) Task {
		return Task{ID: "z", Line: line, At: at, State: TaskRunning, PassedHead: "h1", JoinedHead: "h1",
			JoinedInputs: []Input{{Key: "head:z", Head: "h1"}}, PullState: PullRequestOpen, PullHead: "h2",
			ReadComparedKnown: true, PassedHeadOnMain: passedHeadOnMain}
	}
	stateOf := func(tasks []Task, pr PullRequest, rows []Row, runs []Run, open OpenRun) State {
		return State{Attests: true, RunningAgentsKnown: true, Generation: 3, Tasks: tasks, PullRequest: pr,
			Runs: runs, OpenRuns: []OpenRun{open}, Rows: rows}
	}
	builderLine := []LineStep{implementer, builder, merger}
	builderOpen := OpenRun{Generation: 3, Task: "z", Place: 2, Role: "builder", Claim: "b", Entry: 2}
	builderState := func(tasks []Task, pr PullRequest, rows ...Row) State {
		return stateOf(tasks, pr, rows, []Run{implementerRun, builderRun}, builderOpen)
	}
	waiter := Task{ID: "u", Line: []LineStep{tester}, State: TaskRunning}
	for _, c := range []struct {
		name  string
		tasks []Task
		pr    PullRequest
	}{
		{"open at the implementer's commit", []Task{z(builderLine, 2, false)}, openAtH2},
		{"closed with the work on main", []Task{z(builderLine, 2, true), waiter}, pullRequest(PullRequestClosed, "h2")},
		{"closed with the work off main", []Task{z(builderLine, 2, false)}, pullRequest(PullRequestClosed, "h2")},
		{"merged at another head", []Task{z(builderLine, 2, false)}, pullRequest(PullRequestMerged, "h3")},
	} {
		start := builderState(c.tasks, c.pr, implRow)
		want := clone(start)
		got, effects := Step(start, event(c.pr))
		if !reflect.DeepEqual(got, want) || len(effects) != 0 {
			t.Errorf("%s: z at the builder's step, with only the implementer's row of place 1 completed, left\n%s\nand emitted\n%s\nwant the pull request recorded and nothing more: the builder's own row holds no completion",
				c.name, encoded(got.Tasks), encoded(effects))
		}
	}

	moves := func(name string, start State, pr PullRequest, place int64, role, claim string, entry int64) {
		t.Helper()
		got, effects := Step(start, event(pr))
		var ended bool
		for _, f := range effects {
			if f.Kind == EffectEndStep && f.Step.Task == "z" {
				ended = f.Step.Place == place && f.Step.Role == role && f.Step.Claim == claim && f.Step.Entry == entry &&
					f.Step.Commit == "h2" && f.Step.Result == ResultPassed
			}
		}
		if a := got.Tasks[0]; a.At != place || a.Wait != WaitAttestation || got.MovedAt != 250 || !ended {
			t.Errorf("%s: z is at %d waiting %q, moved at %d, and the event emitted\n%s\nwant z waiting for attestation at %d, moved at 250, its %s run of entry %d and claim %q ended passed at h2",
				name, a.At, a.Wait, got.MovedAt, encoded(effects), place, role, entry, claim)
		}
	}
	implementerOpen := OpenRun{Generation: 3, Task: "z", Place: 1, Role: Implementer, Claim: "i", Entry: 1}
	moves("an implementer's line", stateOf([]Task{z([]LineStep{implementer, merger}, 1, false)}, openAtH2,
		[]Row{implRow}, []Run{implementerRun}, implementerOpen), openAtH2, 1, Implementer, "i", 1)
	ownRow := func(pr PullRequest) State {
		return builderState([]Task{z(builderLine, 2, false)}, pr, implRow, builderRow)
	}
	moves("the builder's own row", ownRow(openAtH2), openAtH2, 2, "builder", "b", 2)
	mergedAtH3 := pullRequest(PullRequestMerged, "h3")
	moves("the builder's own row, merged at h3", ownRow(mergedAtH3), mergedAtH3, 2, "builder", "b", 2)

	closedAtH2 := pullRequest(PullRequestClosed, "h2")
	got, effects := Step(ownRow(closedAtH2), event(closedAtH2))
	var ended bool
	for _, f := range effects {
		if f.Kind == EffectEndStep && f.Step.Task == "z" {
			ended = f.Step.Place == 2 && f.Step.Role == "builder" && f.Step.Claim == "b" && f.Step.Entry == 2 &&
				f.Step.Commit == "h2" && f.Step.Result == ResultFailed && f.Step.ReturnedTo == 2
		}
	}
	if a := got.Tasks[0]; a.At != 2 || a.Pass != 1 || !ended {
		t.Errorf("the builder's own row, closed: z is at %d with pass %d, and the event emitted\n%s\nwant z at 2, its pass raised to 1, its builder run of entry 2 and claim \"b\" ended failed at h2, returned to 2",
			a.At, a.Pass, encoded(effects))
	}
}

func TestExternalMergeEventEndsOnlyItsTasksOpenMergeRun(t *testing.T) {
	t.Parallel()
	own := PullRequest{Repo: "o/r", Number: 42, State: PullRequestOpen}
	otherRun := OpenRun{Generation: 3, Task: "other", Place: 1, Role: Merger, Claim: "other-merger", Entry: 7}
	mergeRun := OpenRun{Generation: 3, Task: "m", Place: 2, Role: Merger, Claim: "merger", Entry: 8}
	start := State{Generation: 3, PullRequest: own, Tasks: []Task{
		{ID: "m", State: TaskRunning, At: 2, Line: []LineStep{{Phase: Implementing, Role: Implementer}, {Phase: Merging, Role: Merger}}},
		{ID: "other", State: TaskRunning, At: 1, Line: []LineStep{{Phase: Merging, Role: Merger}}},
	}, OpenRuns: []OpenRun{otherRun, mergeRun}}
	externallyMerged := own
	externallyMerged.State, externallyMerged.MergedIntoIssueBase = PullRequestMerged, true

	step := func(s State, pr PullRequest) (State, []Effect) {
		return Step(s, NewPullRequest(250, PullRequestEvent{Task: "m", PullRequest: pr}))
	}
	got, effects := step(start, externallyMerged)
	want := StepRecord{Task: "m", Place: 2, Role: Merger, Claim: "merger", Entry: 8, Result: ResultStopped, Generation: 3}
	if len(effects) != 1 || effects[0].Kind != EffectEndStep || !reflect.DeepEqual(effects[0].Step, want) {
		t.Errorf("external merge effects = %+v, want only end_step for %+v", effects, want)
	}
	if !reflect.DeepEqual(got.Tasks, start.Tasks) || !slices.Equal(got.OpenRuns, []OpenRun{otherRun}) {
		t.Errorf("external merge left tasks %+v and open runs %+v, want unchanged tasks and only the other run", got.Tasks, got.OpenRuns)
	}
	if !slices.Equal(start.OpenRuns, []OpenRun{otherRun, mergeRun}) {
		t.Fatal("pull request event changed its input's open runs")
	}
	if _, effects := step(got, externallyMerged); len(effects) != 0 {
		t.Errorf("external merge with no open merge run emitted %+v, want no effects", effects)
	}

	unrelated := externallyMerged
	unrelated.Number++
	if got, effects := step(start, unrelated); len(effects) != 0 || !slices.Equal(got.OpenRuns, start.OpenRuns) {
		t.Errorf("unrelated pull request left runs %+v and emitted %+v, want both runs open and no effects", got.OpenRuns, effects)
	}
}
