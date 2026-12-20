package workflow

import (
	"reflect"
	"testing"
)

// The boot's conversion of a task an earlier release held for its children at its merge, as
// Cores/Workflow/LegacyMerge.lean states it: where the task runs at its merge waiting for nothing,
// with no start of it owed there and no run of it there open in the generation, the step is a live
// move's entry into the merge (enter: not moved back, no report, no reason, no step's end told);
// anywhere else it changes nothing.

const convertMerger = "LEG-7/merger"

// convertState is the issue at the boot: m, the task that merges, released running at its merge
// (place 2) with its own pull request #32 in state pull; x, the task m needs, done.
func convertState(pull string) State {
	return State{Issue: "LEG-7", Tree: "LEG-1", Generation: 3, Owner: "LEG-1/architect", Attests: true, MovedAt: 100,
		LastEffect: 4, RunningAgentsKnown: true,
		Tasks: []Task{
			{ID: "m", Line: []LineStep{
				{Phase: Implementing, Role: Implementer, Claim: "LEG-7/impl-m", Implements: true, Type: TypeImplementation},
				{Phase: Merging, Role: Merger, Claim: convertMerger}},
				At: 2, State: TaskRunning, Needs: []string{"x"}, PassedHead: "m1", JoinedHead: "m1",
				PullState: pull, PullHead: "m1", PullRepo: "o/r", PullNumber: 32},
			{ID: "x", Line: []LineStep{
				{Phase: Implementing, Role: Implementer, Claim: "LEG-7/impl-x", Implements: true, Type: TypeImplementation}},
				At: 1, State: TaskDone, PassedHead: "x1", PullState: PullRequestMerged, PullHead: "x1", PullRepo: "o/r", PullNumber: 31},
		},
		Runs: []Run{{Task: "m", Place: 1, Role: Implementer, Claim: "LEG-7/impl-m", Entry: 1, Given: true}},
	}
}

// liveEntry is the live move's entry into m's merge from s, the entry the conversion must equal.
func liveEntry(s State) (State, []Effect) {
	st := &stepping{s: s, at: 300}
	st.enter(s.Tasks[0], false, Handoff{}, "", Notice{})
	return st.s, st.effects
}

// The conversion of a merge whose own pull request is open owes the merger's start, as the live
// entry does, exactly: its owe_task and that owe's step obligation, nothing else, and the run of the
// raised entry beside the owe. On the base before the event, Step reads the kind as none of its own
// and answers nothing (the seeded deploy's red baseline: 0 merger starts after two facts), so this
// case is written with the kind's word rather than the constructor.
func TestTheConversionOfAMergeHeldForItsChildrenIsTheLiveEntry(t *testing.T) {
	t.Parallel()
	s := convertState(PullRequestOpen)
	got, effects := Step(s, Event{Kind: "convert_legacy_merge", At: 300, Starting: StartPlace{Task: "m", Place: 2}})
	if len(effects) != 2 || effects[0].Kind != EffectOweTask || effects[1].Kind != EffectOpen {
		t.Fatalf("the conversion emits %+v, want the merger's owe_task and its open", effects)
	}
	want := Owe{Claim: convertMerger, Role: Merger, Task: "m", Place: 2, Phase: Merging, Entry: 1}
	if !reflect.DeepEqual(effects[0].Owe, want) || effects[0].ID != 5 {
		t.Errorf("the owe_task is %+v (id %d), want %+v (id 5)", effects[0].Owe, effects[0].ID, want)
	}
	if o := effects[1].Open; o.Kind != ObligationStep || o.Subject != "LEG-7/m/2/merger/1" || o.Episode != 5 || o.Owner != s.Owner {
		t.Errorf("the open is %+v, want the step obligation LEG-7/m/2/merger/1 of episode 5 for %s", o, s.Owner)
	}
	if len(got.Owed) != 1 || got.Owed[0] != (Owed{Effect: 5, Claim: convertMerger, Task: "m", Place: 2, Role: Merger, Entry: 1}) {
		t.Errorf("the core owes %+v, want the merger's start of entry 1", got.Owed)
	}
	if run, ok := entryRun(got.Runs, "m", 2, Merger); !ok || run.Entry != 1 || !run.Given || run.Claim != convertMerger {
		t.Errorf("the merge's run is %+v (found %t), want entry 1, given, under the merger's claim", run, ok)
	}
	liveState, liveEffects := liveEntry(s)
	if !reflect.DeepEqual(got, liveState) || !reflect.DeepEqual(effects, liveEffects) {
		t.Errorf("the conversion leaves %+v and %+v, want the live entry's %+v and %+v", got, effects, liveState, liveEffects)
	}
	if !reflect.DeepEqual(got.Tasks, s.Tasks) {
		t.Errorf("the conversion wrote the tasks %+v, want them as they stood %+v", got.Tasks, s.Tasks)
	}
	again, more := Step(got, NewConvertLegacyMerge(301, "m", 2))
	if len(more) != 0 || !reflect.DeepEqual(again, got) {
		t.Errorf("a second conversion emits %+v and changes the state; want nothing: the merger's start is owed", more)
	}
}

// Where the merge's own pull request merged to main, the conversion is the live entry still: with
// the close free it takes that merge, verifying, with no merger owed; with the close held it owes
// the merger and tells the holds; merged into the issue's base it emits nothing.
func TestTheConversionOfAMergedMergeIsTheLiveEntry(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		into      bool
		closeHeld bool
		kinds     []EffectKind
		state     TaskState
	}{
		{name: "merged_to_main_close_free", kinds: []EffectKind{EffectTakeMerge}, state: TaskVerifying},
		{name: "merged_to_main_close_held", closeHeld: true, kinds: []EffectKind{EffectOweTask, EffectOpen, EffectTellCloseHolds},
			state: TaskRunning},
		{name: "merged_into_issue_base", into: true, state: TaskRunning},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := convertState(PullRequestMerged)
			s.Tasks[0].PullMergedIntoIssueBase = c.into
			s.CloseHeld = c.closeHeld
			got, effects := Step(s, NewConvertLegacyMerge(300, "m", 2))
			kinds := make([]EffectKind, 0, len(effects))
			for _, e := range effects {
				kinds = append(kinds, e.Kind)
			}
			if !reflect.DeepEqual(kinds, c.kinds) && (len(kinds) != 0 || len(c.kinds) != 0) {
				t.Errorf("the conversion emits %v, want %v", kinds, c.kinds)
			}
			if m := taskIn(t, got, "m"); m.State != c.state || m.At != 2 {
				t.Errorf("m after the conversion is %s at %d, want %s at 2", m.State, m.At, c.state)
			}
			liveState, liveEffects := liveEntry(s)
			if !reflect.DeepEqual(got, liveState) || !reflect.DeepEqual(effects, liveEffects) {
				t.Errorf("the conversion leaves %+v and %+v, want the live entry's %+v and %+v", got, effects, liveState, liveEffects)
			}
		})
	}
}

// Anywhere the conversion does not apply it changes nothing: a task already converted (its merger's
// start owed, or that start's run open in the generation), the row the boot skipped (still held,
// stopped for a cause the record does not establish, which stays in the tasks with what it needs),
// a task no longer at its merge, an event naming another place, or no such task. A run of the merge
// open in an earlier generation is no conversion of this one: the control converts.
func TestTheConversionChangesNothingWhereItDoesNotApply(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		change  func(*State)
		task    string
		place   int64
		applies bool
	}{
		{name: "merger_owed", change: func(s *State) {
			s.Owed = []Owed{{Effect: 4, Claim: convertMerger, Task: "m", Place: 2, Role: Merger, Entry: 1}}
		}, task: "m", place: 2},
		{name: "merge_run_open", change: func(s *State) {
			s.OpenRuns = []OpenRun{{Generation: 3, Task: "m", Place: 2, Role: Merger, Claim: convertMerger, Entry: 1}}
		}, task: "m", place: 2},
		// The copy's StopUnknown, which the loader gives a row the boot has not converted.
		{name: "skipped_row_held_unknown", change: func(s *State) {
			s.Tasks[0].State, s.Tasks[0].StopCause = TaskHeld, "unknown"
		}, task: "m", place: 2},
		{name: "not_at_its_merge", change: func(s *State) { s.Tasks[0].At = 1 }, task: "m", place: 2},
		{name: "event_names_its_step", change: func(s *State) { s.Tasks[0].At = 1 }, task: "m", place: 1},
		{name: "waits_for_its_join", change: func(s *State) { s.Tasks[0].Wait = WaitJoin }, task: "m", place: 2},
		{name: "no_such_task", task: "n", place: 2},
		{name: "control_run_of_an_earlier_generation", change: func(s *State) {
			s.OpenRuns = []OpenRun{{Generation: 2, Task: "m", Place: 2, Role: Merger, Claim: convertMerger, Entry: 1}}
		}, task: "m", place: 2, applies: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := convertState(PullRequestOpen)
			if c.change != nil {
				c.change(&s)
			}
			got, effects := Step(s, NewConvertLegacyMerge(300, c.task, c.place))
			if c.applies {
				if len(effects) == 0 || effects[0].Kind != EffectOweTask {
					t.Errorf("the conversion emits %+v, want the merger's owe_task first", effects)
				}
				return
			}
			if len(effects) != 0 || !reflect.DeepEqual(got, s) {
				t.Errorf("the conversion emits %+v and leaves %+v, want nothing and the state as it stood", effects, got)
			}
		})
	}
}
