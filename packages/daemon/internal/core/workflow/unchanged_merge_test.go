package workflow

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func umMerging(id string, needs ...string) Task {
	return Task{ID: id, Line: []LineStep{msImplStep("i" + id), msTestStep, msMergeStep}, At: 3, State: TaskRunning, Needs: needs,
		PassedHead: id + "1", JoinedHead: id + "1", UnchangedWork: true}
}

func umInput(id string, needs ...string) Task {
	return Task{ID: id, Line: []LineStep{msImplStep("i" + id)}, At: 1, State: TaskDone, Needs: needs, PassedHead: id + "1",
		JoinedHead: id + "1", UnchangedWork: true}
}

func umState(tasks ...Task) State {
	s := msBase()
	s.Attests = false
	s.Tasks = tasks
	s.Runs = []Run{{Task: "m", Place: 3, Role: Merger, Claim: "merger", Entry: 1, Given: true}}
	s.Owed = []Owed{{Effect: 9, Claim: "merger", Task: "m", Place: 3, Role: Merger, Entry: 1}}
	return s
}

func umTask(s State, id string) Task {
	t, _ := taskOf(s.Tasks, id)
	return t
}

func TestAPlannedMergeFinishesWithoutItsMergeOnlyWhenItsWholeHistoryChangedNothingAndNothingIsOwed(t *testing.T) {
	t.Parallel()
	changed := umMerging("m")
	changed.UnchangedWork = false
	outstanding := umMerging("m")
	outstanding.WorkOutstanding = true
	owedInput := umInput("a")
	owedInput.UnchangedWork = false
	mergedInput := umInput("a")
	mergedInput.UnchangedWork, mergedInput.PullState, mergedInput.PullHead = false, PullRequestMerged, "a1"
	carriedInput := umInput("a")
	carriedInput.UnchangedWork, carriedInput.PassedHeadOnMain = false, true
	for _, c := range []struct {
		name     string
		s        State
		finishes bool
	}{
		{name: "every run unchanged and nothing owed", s: umState(umMerging("m")), finishes: true},
		{name: "a run that changed its tree or has no observed start", s: umState(changed)},
		{name: "a pull request of its runs not merged", s: umState(outstanding)},
		{name: "a needed task whose work is owed", s: umState(umMerging("m", "a"), owedInput)},
		{name: "a needed task delivered by its own merge", s: umState(umMerging("m", "a"), mergedInput), finishes: true},
		{name: "a needed task whose passed head is on main", s: umState(umMerging("m", "a"), carriedInput), finishes: true},
		{name: "a needed task whose own history changed nothing", s: umState(umMerging("m", "a"), umInput("a")), finishes: true},
		{name: "two needed tasks that share one unchanged input", s: umState(umMerging("m", "b", "c"), umInput("b", "a"), umInput("c", "a"), umInput("a")),
			finishes: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, effects := Step(c.s, NewSettle(500))
			m := umTask(got, "m")
			if slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectTakeMerge }) {
				t.Fatalf("the settle took a merge: %+v", effects)
			}
			if !c.finishes {
				if m.State != TaskRunning || m.At != 3 || !slices.ContainsFunc(got.Owed, func(o Owed) bool { return o.Task == "m" && o.Role == Merger }) {
					t.Fatalf("task m is %s at %d with owed %+v, want it running at its merge with the merger still owed", m.State, m.At, got.Owed)
				}
				return
			}
			if !isDone(m) || slices.ContainsFunc(got.Owed, func(o Owed) bool { return o.Task == "m" }) {
				t.Fatalf("task m is %s with owed %+v, want it done or verifying with nothing owed", m.State, got.Owed)
			}
			if !slices.ContainsFunc(effects, func(e Effect) bool {
				return e.Kind == EffectNotice && e.Notice.Task == "m" && strings.Contains(e.Notice.Summary, "needs no merge")
			}) {
				t.Fatalf("the settle told no one that task m needs no merge: %+v", effects)
			}
			again, more := Step(got, NewSettle(600))
			if !isDone(umTask(again, "m")) || slices.ContainsFunc(more, func(e Effect) bool { return e.Kind == EffectNotice }) {
				t.Fatalf("a second settle answered %+v, want task m done or verifying and no second notice", more)
			}
		})
	}
}

func TestAnUnchangedMergersReportNeverDischargesItsMerge(t *testing.T) {
	t.Parallel()
	m := umMerging("m")
	m.UnchangedWork = false
	s := umState(m)
	s.Runs[0].StartCommit = "m1"
	got, effects := Step(s, NewReport(500, Report{Key: "merge-1", Claim: "merger", Role: Merger, Task: "m", Generation: 3, Serving: 3, Entry: 1,
		Commit: "m1", Summary: "nothing to merge", Record: "rec-merge", Version: 1, Session: "s-merge"}))
	if task := umTask(got, "m"); task.State != TaskRunning || task.At != 3 ||
		slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectTakeMerge || e.Kind == EffectNotice }) {
		t.Fatalf("the merger's report at its run's start left task m %s at %d with effects %+v, want it running at its merge", task.State, task.At, effects)
	}
}

func TestAnUnchangedTaskEnteringItsMergeFinishesWithoutStartingAMerger(t *testing.T) {
	t.Parallel()
	m := umMerging("m")
	m.At = 2
	s := umState(m)
	s.Runs = []Run{{Task: "m", Place: 2, Role: Tester, Claim: "t", Entry: 1, Given: true}}
	s.Owed = nil
	got, effects := Step(s, NewReport(500, Report{Key: "test-1", Claim: "t", Role: Tester, Task: "m", Generation: 3, Serving: 3, Entry: 1,
		Commit: "m1", Verdict: VerdictPass, Summary: "tests pass", Body: `{"test":1}`, Record: "rec-test", Version: 1, Session: "s-test"}))
	if slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectOweTask && e.Owe.Role == Merger }) {
		t.Fatalf("the tester's pass owed task m's merger: %+v", effects)
	}
	if task := umTask(got, "m"); !isDone(task) || task.At != 3 ||
		!slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectFinishUnchanged && e.Step.Task == "m" && e.Step.Place == 3 }) {
		t.Fatalf("after the tester's pass task m is %s at %d with effects %+v, want it done or verifying at its merge by one unchanged finish", task.State, task.At, effects)
	}
}

func umWaived(id string) Task {
	t := umMerging(id)
	t.State = TaskDone
	return t
}

func umMerged(id string, number int64) Task {
	t := umMerging(id)
	t.State, t.UnchangedWork = TaskDone, false
	t.PullState, t.PullHead, t.PullRepo, t.PullNumber = PullRequestMerged, id+"1", "o/r", number
	return t
}

func umUnran(tasks ...Task) State {
	s := umState(tasks...)
	s.Runs, s.Owed = nil, nil
	return s
}

// umTesterPass is the tester's pass of task id at place 2, which moves the task into its merge.
func umTesterPass(id string) Event {
	return NewReport(500, Report{Key: "test-" + id, Claim: "t", Role: Tester, Task: id, Generation: 3, Serving: 3, Entry: 1,
		Commit: id + "1", Verdict: VerdictPass, Summary: "tests pass", Body: `{"test":1}`, Record: "rec-test", Version: 1, Session: "s-test"})
}

func umAtTest(s State, id string) State {
	ti, _ := taskIndex(s.Tasks, id)
	s.Tasks[ti].At = 2
	s.Runs = []Run{{Task: id, Place: 2, Role: Tester, Claim: "t", Entry: 1, Given: true}}
	s.Owed = nil
	return s
}

// umMoves names the task of each effect that carries the issue into verifying: an enter of verifying, or the
// take of a merge that makes it the issue's last.
func umMoves(effects []Effect) []string {
	var moves []string
	for _, e := range effects {
		if e.Kind == EffectEnterVerifying || e.Kind == EffectTakeMerge && !e.MergeEarly {
			moves = append(moves, e.Step.Task)
		}
	}
	return moves
}

func umVerifying(s State) []string {
	var tasks []string
	for _, t := range s.Tasks {
		if t.State == TaskVerifying {
			tasks = append(tasks, t.ID)
		}
	}
	return tasks
}

func umMovesOnceBy(t *testing.T, got State, effects []Effect, carrier string) {
	t.Helper()
	if moves, verifying := umMoves(effects), umVerifying(got); !slices.Equal(moves, []string{carrier}) || !slices.Equal(verifying, []string{carrier}) {
		t.Fatalf("the move into verifying was carried by %v with %v verifying, want it carried once by task %s; effects %v", moves, verifying, carrier, kindsOf(effects))
	}
}

func TestAnIssueWhoseEveryPlannedMergeIsWaivedEntersVerifyingOnceByTheLastTaskToFinish(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		s       State
		event   Event
		carrier string
	}{
		{name: "its only merging task finishes by the rule at a settle", s: umState(umMerging("m")), event: NewSettle(500), carrier: "m"},
		{name: "its only merging task finishes by the rule as it enters its merge", s: umAtTest(umState(umMerging("m")), "m"),
			event: umTesterPass("m"), carrier: "m"},
		{name: "two merging tasks finish by the rule at one settle", s: umUnran(umMerging("m"), umMerging("n")), event: NewSettle(500), carrier: "n"},
		{name: "a merging task finishes by the rule after another one finished so earlier", s: umUnran(umMerging("n"), umWaived("m")),
			event: NewSettle(500), carrier: "n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, effects := Step(c.s, c.event)
			umMovesOnceBy(t, got, effects, c.carrier)
		})
	}
}

func TestAnIssueWithOneMergeDeliveredAndOneWaivedEntersVerifyingOnceByTheLastToSettle(t *testing.T) {
	t.Parallel()
	taking := umMerging("a")
	taking.UnchangedWork = false
	taking.PullState, taking.PullHead, taking.PullRepo, taking.PullNumber = PullRequestMerged, "a1", "o/r", 31
	for _, c := range []struct {
		name    string
		s       State
		event   Event
		carrier string
	}{
		{name: "the real merge first, then the waiver", s: umUnran(umMerging("b"), umMerged("a", 31)), event: NewSettle(500), carrier: "b"},
		{name: "the waiver first, then the real merge", s: umAtTest(umUnran(taking, umWaived("b")), "a"), event: umTesterPass("a"), carrier: "a"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, effects := Step(c.s, c.event)
			umMovesOnceBy(t, got, effects, c.carrier)
		})
	}
}

func TestAnIssueWithAPlannedMergeNeitherDeliveredNorWaivedDoesNotMove(t *testing.T) {
	t.Parallel()
	changed := umMerging("x")
	changed.UnchangedWork = false
	earlier := umMerging("x")
	earlier.At = 2
	for _, c := range []struct {
		name string
		s    State
	}{
		{name: "a merge still owed at its merge", s: umUnran(umMerging("m"), changed)},
		{name: "a merging task still at an earlier step", s: umUnran(umMerging("m"), earlier)},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, effects := Step(c.s, NewSettle(500))
			if m := umTask(got, "m"); m.State != TaskDone {
				t.Fatalf("task m is %s after the settle, want it done by the rule", m.State)
			}
			if moves, verifying := umMoves(effects), umVerifying(got); len(moves) != 0 || len(verifying) != 0 {
				t.Fatalf("with task x's merge outstanding the settle carried the move by %v with %v verifying, want no move; effects %v", moves, verifying, kindsOf(effects))
			}
		})
	}
}

func TestAWaivedMoveIntoVerifyingIsCarriedOnceWhenItsSettleIsReplayed(t *testing.T) {
	t.Parallel()
	passed := Task{ID: "p", Line: []LineStep{msImplStep("ip"), msTestStep}, At: 2, State: TaskPassed, PassedHead: "p1", JoinedHead: "p1"}
	attesting := umState(umMerging("m"), passed)
	attesting.Attests = true
	for _, c := range []struct {
		name   string
		s      State
		settle Event
	}{
		{name: "a second settle", s: umState(umMerging("m")), settle: NewSettle(500)},
		{name: "the same report again", s: umAtTest(umState(umMerging("m")), "m"), settle: umTesterPass("m")},
		{name: "a second settle while a passed task still waits under attestations", s: attesting, settle: NewSettle(500)},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, effects := Step(c.s, c.settle)
			umMovesOnceBy(t, got, effects, "m")
			replay := c.settle
			replay.At = 600
			again, more := Step(got, replay)
			minted := again
			minted.LastEffect = got.LastEffect
			if moves := umMoves(more); len(moves) != 0 || !reflect.DeepEqual(minted, got) {
				t.Fatalf("the replay carried the move by %v and changed the state from\n  %+v\nto\n  %+v\nwant no move and no change; effects %v", moves, got, again, kindsOf(more))
			}
		})
	}
}

// umChangesNothing fails when a step emitted an effect or changed the state beyond the id it minted.
func umChangesNothing(t *testing.T, what string, before, after State, effects []Effect) {
	t.Helper()
	minted := after
	minted.LastEffect = before.LastEffect
	if len(effects) != 0 || !reflect.DeepEqual(minted, before) {
		t.Fatalf("%s emitted %v and changed the state from\n  %+v\nto\n  %+v\nwant nothing", what, kindsOf(effects), before, after)
	}
}

func TestAWaivedIssueHeldAtItsCloseMovesIntoVerifyingOnceTheHoldClears(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		s       State
		carrier string
	}{
		{name: "its only merging task waived", s: umState(umMerging("m")), carrier: "m"},
		{name: "two merging tasks waived at one settle", s: umUnran(umMerging("m"), umMerging("n")), carrier: "n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			held := c.s
			held.CloseHeld = true
			got, effects := Step(held, NewSettle(500))
			tells := slices.DeleteFunc(kindsOf(effects), func(k EffectKind) bool { return k != EffectTellCloseHolds })
			if moves, verifying := umMoves(effects), umVerifying(got); len(moves) != 0 || len(verifying) != 0 || len(tells) != 1 {
				t.Fatalf("the waiver under a close hold carried the move by %v with %v verifying and %d tells, want no move and one tell; effects %v",
					moves, verifying, len(tells), kindsOf(effects))
			}
			still, more := Step(got, NewSettle(550))
			umChangesNothing(t, "a settle while the close is still held", got, still, more)
			got.CloseHeld = false
			after, effects := Step(got, NewSettle(600))
			umMovesOnceBy(t, after, effects, c.carrier)
			again, more := Step(after, NewSettle(700))
			umChangesNothing(t, "a second settle after the move", after, again, more)
		})
	}
}
