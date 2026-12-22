package workflow

import (
	"slices"
	"testing"
)

// readyLine is a line of one step of role at phase, attesting where attests says, then the line's
// retro and merge where merges says.
func readyLine(p Phase, role string, implements, attests, merges bool) []LineStep {
	line := []LineStep{{Phase: p, Role: role, Claim: role, Implements: implements, Attests: attests}}
	if merges {
		line = append(line, LineStep{Phase: Retro, Role: Implementer}, LineStep{Phase: Merging, Role: Merger})
	}
	return line
}

// readyOps is each start_ready operation of effects as act:task, in order, with its opening marked.
func readyOps(effects []Effect) []string {
	var ops []string
	for _, f := range effects {
		if f.Kind != EffectStartReady {
			continue
		}
		op := string(f.Ready.Act) + ":" + f.Ready.Task
		if f.Ready.Opening {
			op += ":opening"
		}
		ops = append(ops, op)
	}
	return ops
}

// severalMergesState is the several-merges A/B/C/T/U case on a plan that attests: A merges by itself
// and passed its last step, waiting at its merge, its own pull request open and its passed head not
// on main; B, done, does not merge; T attests A (it implements nothing, reads A and names A its
// attestation target, which the core's attestedInputs reads); C implements and needs A without
// attesting it; U runs, unrelated. T and C wait at no act.
func severalMergesState() State {
	a := Task{ID: "a", At: 2, State: TaskRunning, PassedHead: "ha", PullState: PullRequestOpen,
		Line: readyLine(Implementing, Implementer, true, false, true)}
	b := Task{ID: "b", At: 1, State: TaskDone, PassedHead: "hb", Line: readyLine(Implementing, Implementer, true, false, false)}
	c := Task{ID: "c", State: TaskRunning, WaitingForNeeds: true, Needs: []string{"a", "b"},
		Line: readyLine(Implementing, Implementer, true, false, false)}
	t := Task{ID: "t", State: TaskRunning, WaitingForNeeds: true, Needs: []string{"a"}, AttestationTargets: []string{"a"},
		Line: readyLine(Testing, Tester, false, true, false)}
	u := Task{ID: "u", At: 1, State: TaskRunning, Line: readyLine(Implementing, Implementer, true, false, false)}
	return State{Issue: "L-7", Generation: 3, Attests: true, Tasks: []Task{a, b, c, t, u}, LastEffect: 20}
}

// The core selects ready tasks from stored waiting and left and the need's own work: a need that
// merges by itself lets the task that attests it start once it passed its last step, and any other
// task only once its own work is on main, never at a merge into another issue's branch; a need that
// does not merge lets a task start once done, or passed on a plan that attests. A need that is
// missing or left lets nothing start. Selection is in task key order, at the trigger alone: a stale
// generation, a verifying task, a step that made no task pass, and a task at place 0 not stored
// waiting start nothing.
//
// The faults it catches: starting C early (counting A's last pass, or its merge into another issue's
// branch, as on main), ignoring the attester's rule, admitting a left need, selecting out of key
// order, or a step selecting without a completion.
func TestReadySelectionUsesStoredNeedsAndTrigger(t *testing.T) {
	t.Parallel()
	ready := func(s State) []string {
		_, effects := Step(s, NewReady(100, Ready{Generation: s.Generation, Source: ReadyVersion}))
		return readyOps(effects)
	}
	t.Run("an attester starts at its self-merging need's pass, an ordinary dependent waits for main", func(t *testing.T) {
		t.Parallel()
		if got, want := ready(severalMergesState()), []string{"prepare:t"}; !slices.Equal(got, want) {
			t.Fatalf("ready ops = %v, want %v: t attests a, which passed its last step, and c waits for a's work on main", got, want)
		}
	})
	t.Run("a merge into another issue's branch is not on main", func(t *testing.T) {
		t.Parallel()
		s := severalMergesState()
		s.Tasks[0].PullState, s.Tasks[0].PullMergedIntoIssueBase = PullRequestMerged, true
		if got := ready(s); slices.Contains(got, "prepare:c") {
			t.Fatalf("ready ops = %v, want no start of c: a's stacked merge is not on main", got)
		}
	})
	t.Run("the need's own merge to main lets the ordinary dependent start", func(t *testing.T) {
		t.Parallel()
		s := severalMergesState()
		s.Tasks[0].PullState = PullRequestMerged
		if got, want := ready(s), []string{"prepare:c", "prepare:t"}; !slices.Equal(got, want) {
			t.Fatalf("ready ops = %v, want %v", got, want)
		}
	})
	t.Run("the need's passed head on main lets the ordinary dependent start", func(t *testing.T) {
		t.Parallel()
		s := severalMergesState()
		s.Tasks[0].PassedHeadOnMain = true
		if got, want := ready(s), []string{"prepare:c", "prepare:t"}; !slices.Equal(got, want) {
			t.Fatalf("ready ops = %v, want %v", got, want)
		}
	})
	// A version that makes b need a, which merged by itself, moves the merge to b: a, done at its
	// merge, keeps the merge on its line (the loader keeps a task's standing place there), and the
	// plan in force no longer has it merge by itself (MergeMoved). b then merges a's work, so it
	// starts at a's done, with no work of a on main. The control is the same state with a still
	// merging by itself, where b waits for a's work on main.
	t.Run("a need whose merge a later version moved lets its dependent start once done", func(t *testing.T) {
		t.Parallel()
		for _, attests := range []bool{false, true} {
			s := State{Issue: "L-12", Generation: 1, Attests: attests, OwnState: ownStateDone, LastEffect: 4, Tasks: []Task{
				{ID: "a", At: 3, State: TaskDone, PassedHead: "ha", Line: readyLine(Implementing, Implementer, true, false, true)},
				{ID: "b", State: TaskRunning, WaitingForNeeds: true, Needs: []string{"a"}, Line: readyLine(Implementing, Implementer, true, false, true)},
			}}
			if got := ready(s); len(got) != 0 {
				t.Fatalf("attests %t, control: ready ops = %v, want none: a merges by itself and its work is not on main", attests, got)
			}
			s.Tasks[0].MergeMoved = true
			if got, want := ready(s), []string{"prepare:b"}; !slices.Equal(got, want) {
				t.Errorf("attests %t: ready ops = %v, want %v: a version moved a's merge to b, and a is done", attests, got, want)
			}
		}
	})
	t.Run("stored needs: done, passed by mode, missing and left", func(t *testing.T) {
		t.Parallel()
		step := readyLine(Implementing, Implementer, true, false, false)
		for _, attests := range []bool{false, true} {
			s := State{Issue: "L-8", Generation: 2, Attests: attests, LastEffect: 5, Tasks: []Task{
				{ID: "done", At: 1, State: TaskDone, Line: step},
				{ID: "left", At: 1, State: TaskDone, RecordLeft: true, Line: step},
				{ID: "passed", At: 1, State: TaskPassed, Line: step},
				{ID: "z", State: TaskRunning, WaitingForNeeds: true, Needs: []string{"done"}, Line: step},
				{ID: "a", State: TaskRunning, WaitingForNeeds: true, Needs: []string{"done"}, Line: step},
				{ID: "needs-left", State: TaskRunning, WaitingForNeeds: true, Needs: []string{"left"}, Line: step},
				{ID: "needs-missing", State: TaskRunning, WaitingForNeeds: true, Needs: []string{"missing"}, Line: step},
				{ID: "needs-passed", State: TaskRunning, WaitingForNeeds: true, Needs: []string{"passed"}, Line: step},
				{ID: "unstored", State: TaskRunning, Line: step},
			}}
			want := []string{"prepare:a", "prepare:z"}
			if attests {
				want = []string{"prepare:a", "prepare:needs-passed", "prepare:z"}
			}
			if got := ready(s); !slices.Equal(got, want) {
				t.Errorf("attests %t: ready ops = %v, want %v in task key order", attests, got, want)
			}
		}
	})
	t.Run("the trigger: stale generation, verifying and a step that passed nothing select nothing", func(t *testing.T) {
		t.Parallel()
		s := severalMergesState()
		if _, effects := Step(s, NewReady(100, Ready{Generation: s.Generation - 1, Source: ReadyVersion})); len(readyOps(effects)) != 0 {
			t.Errorf("a stale generation's ready selected %v, want nothing", readyOps(effects))
		}
		verifying := severalMergesState()
		verifying.Tasks[1].State = TaskVerifying
		if got := ready(verifying); len(got) != 0 {
			t.Errorf("ready while b verifies selected %v, want nothing", got)
		}
		if _, effects := selectAfter(s, s, nil); len(effects) != 0 {
			t.Errorf("a step that moved nothing selected %v, want nothing", readyOps(effects))
		}
		passed := severalMergesState()
		passed.Tasks[4].State = TaskDone
		next, effects := selectAfter(s, passed, nil)
		if got, want := readyOps(effects), []string{"prepare:t"}; !slices.Equal(got, want) {
			t.Fatalf("u's move to done selected %v, want %v", got, want)
		}
		if f := effects[0]; f.Ready.Source != ReadyCompletion || f.Ready.CompletedTask != "u" || f.Ready.CompletedRole != Implementer ||
			f.ID != 21 || next.LastEffect != 21 {
			t.Fatalf("u's completion selected %+v with last effect %d; want the completion of u by the implementer, effect 21", f, next.LastEffect)
		}
	})
}

// A task that needs a task that merges by itself starts after that merge, unless it attests that
// task, which starts once the task's last step passed, also while the task waits at its merge's
// gate for that attestation (NeedsDone; #11861's B8 rule, which the engine's needsDone held until
// the core took the ready decision). A merges by itself; T, a tester alone, needs A and attests it
// (A is its named attestation target); B, an implementer, needs A. While A's last step is open,
// neither starts. At A's merge gate, and with A past its last step and its work not on main, T
// starts and B does not. Once A's own pull request merged to main, both start.
//
// The fault it catches is B started on A's pass, before the merge it needs, or T held until a merge
// that waits for it (its control: needLets reading a passed need as done whatever it merges, under
// which B starts when A passed and T never starts at the gate).
func TestATaskStartsAfterItsNeedsMergeUnlessItAttestsIt(t *testing.T) {
	t.Parallel()
	line := []LineStep{{Phase: Implementing, Role: Implementer, Claim: Implementer, Implements: true},
		{Phase: Reviewing, Role: Reviewer, Claim: Reviewer}, {Phase: Retro, Role: Implementer}, {Phase: Merging, Role: Merger}}
	for _, tc := range []struct {
		name      string
		a         Task
		attester  bool
		dependent bool
	}{
		{name: "last step still open", a: Task{At: 2, State: TaskRunning}},
		{name: "last step passed at the merge gate", a: Task{At: 2, State: TaskRunning, Wait: WaitAttestation}, attester: true},
		{name: "past its last step, its work not on main", a: Task{At: 3, State: TaskRunning, PullState: PullRequestOpen}, attester: true},
		{name: "its merge on main", a: Task{At: 4, State: TaskDone, PullState: PullRequestMerged}, attester: true, dependent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := tc.a
			a.ID, a.Line, a.PassedHead = "a", line, "a1"
			s := State{Issue: "L-9", Generation: 1, Attests: true, Tasks: []Task{a,
				{ID: "b", State: TaskRunning, WaitingForNeeds: true, Needs: []string{"a"}, Line: readyLine(Implementing, Implementer, true, false, false)},
				{ID: "t", State: TaskRunning, WaitingForNeeds: true, Needs: []string{"a"}, AttestationTargets: []string{"a"},
					Line: readyLine(Testing, Tester, false, true, false)},
			}}
			for _, task := range []struct {
				id    string
				start bool
			}{{"t", tc.attester}, {"b", tc.dependent}} {
				waiting, _ := taskOf(s.Tasks, task.id)
				if got := NeedsDone(s, waiting); got != task.start {
					t.Errorf("NeedsDone(%s) with %s = %t, want %t", task.id, tc.name, got, task.start)
				}
			}
		})
	}
}

// The first start of a selected task keeps its sequence: a task whose first step's role or model is
// lost is stopped before it gets a branch, and every other is prepared (its branch, then its first
// start); the gate's opening marks its first prepared task alone. The first start acts only on a
// task still waiting at no act with its needs done: a replay after it moved, a stale generation and
// a task not stored waiting start nothing.
//
// The faults it catches: stopping a lost role after the start, giving a lost task its branch,
// writing the gate's opening twice, or starting a task twice on a replay.
func TestReadyStartPreservesFirstStartSequence(t *testing.T) {
	t.Parallel()
	step := readyLine(Implementing, Implementer, true, false, false)
	gate := State{Issue: "L-9", Generation: 1, LastEffect: 3, Tasks: []Task{
		{ID: "a", State: TaskRunning, WaitingForNeeds: true, FirstStepAvailability: FirstStepLost, Line: step},
		{ID: "b", State: TaskRunning, WaitingForNeeds: true, Line: step},
		{ID: "c", State: TaskRunning, WaitingForNeeds: true, Line: step},
	}}
	_, effects := Step(gate, NewReady(10, Ready{Generation: 1, Source: ReadyGate}))
	if got, want := readyOps(effects), []string{"stop:a", "prepare:b:opening", "prepare:c"}; !slices.Equal(got, want) {
		t.Fatalf("the gate's ops = %v, want %v", got, want)
	}
	allLost := gate
	allLost.Tasks = slices.Clone(gate.Tasks)
	allLost.Tasks[1].FirstStepAvailability, allLost.Tasks[2].FirstStepAvailability = FirstStepLost, FirstStepLost
	_, effects = Step(allLost, NewReady(10, Ready{Generation: 1, Source: ReadyGate}))
	if got, want := readyOps(effects), []string{"stop:a", "stop:b", "stop:c"}; !slices.Equal(got, want) {
		t.Fatalf("the gate's ops with every first role lost = %v, want %v and no opening", got, want)
	}
	first := ReadyFirstStart{Generation: 1, Task: "b", Source: ReadyGate, Opening: true}
	_, effects = Step(gate, NewReadyFirstStart(10, first))
	if got, want := readyOps(effects), []string{"start:b:opening"}; !slices.Equal(got, want) {
		t.Fatalf("b's first start = %v, want %v", got, want)
	}
	moved := gate
	moved.Tasks = slices.Clone(gate.Tasks)
	moved.Tasks[1].WaitingForNeeds, moved.Tasks[1].At = false, 1
	if _, effects := Step(moved, NewReadyFirstStart(10, first)); len(effects) != 0 {
		t.Errorf("a replay of b's first start after b moved = %v, want nothing", readyOps(effects))
	}
	stale := first
	stale.Generation = 0
	if _, effects := Step(gate, NewReadyFirstStart(10, stale)); len(effects) != 0 {
		t.Errorf("a stale first start = %v, want nothing", readyOps(effects))
	}
}

// The first start's hold reads the issue's own boundary rule (childwait.HoldsStart), on the task's
// own pull request as the loader read it after the task's branch was given: a plan the daemon chose holds its
// task's start for an unbound open child until its own pull request merges to main, a merge into
// another issue's branch included; an owner's plan, even of one task, holds nothing; the gate's
// opening holds nothing. A restart starts from the exact standing it read before it moved anything,
// at a real place (planning), whatever its standing is not no act; a restart whose task moved since,
// whose pass changed, or whose task needs a task, and an ordinary first start naming a stopped task,
// start nothing.
//
// The faults it catches: counting tasks in place of the plan's source, refusing an authorized
// restart for not standing at no act, letting an ordinary start move a stopped task, or holding at
// the gate's opening.
func TestEntryPolicyMatchesRemainingCallers(t *testing.T) {
	t.Parallel()
	planning := []LineStep{{Phase: Planning, Role: Planner, Claim: "p"}, {Phase: Implementing, Role: Implementer, Claim: "i", Implements: true}}
	child := []OpenChild{{Key: "L-11", Status: "todo"}}
	// base is the default task waiting at no act, its own pull request pr (Task.PullState and
	// Task.PullMergedIntoIssueBase); the state names no pull request of its own.
	base := func(explicit bool, open []OpenChild, pr PullRequest) State {
		return State{Issue: "L-10", Generation: 4, ExplicitPlan: explicit, OpenChildren: open, LastEffect: 1,
			Tasks: []Task{{ID: "default", State: TaskRunning, WaitingForNeeds: true, Line: planning, PullState: pr.State,
				PullMergedIntoIssueBase: pr.MergedIntoIssueBase}}}
	}
	ordinary := ReadyFirstStart{Generation: 4, Task: "default", Source: ReadyVersion}
	for _, tc := range []struct {
		name string
		s    State
		r    ReadyFirstStart
		want []string
	}{
		{"the default task holds for an unbound child", base(false, child, PullRequest{State: PullRequestOpen}), ordinary, []string{"hold:default"}},
		{"without the child it starts", base(false, nil, PullRequest{State: PullRequestOpen}), ordinary, []string{"start:default"}},
		{"a stacked merge still holds", base(false, child, PullRequest{State: PullRequestMerged, MergedIntoIssueBase: true}), ordinary,
			[]string{"hold:default"}},
		{"its own merge to main does not hold", base(false, child, PullRequest{State: PullRequestMerged}), ordinary, []string{"start:default"}},
		{"an owner's one-task plan starts", base(true, child, PullRequest{State: PullRequestOpen}), ordinary, []string{"start:default"}},
		{"the gate's opening holds nothing", base(false, child, PullRequest{State: PullRequestOpen}),
			ReadyFirstStart{Generation: 4, Task: "default", Source: ReadyGate}, []string{"start:default"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, effects := Step(tc.s, NewReadyFirstStart(10, tc.r))
			if got := readyOps(effects); !slices.Equal(got, tc.want) {
				t.Fatalf("ops = %v, want %v", got, tc.want)
			}
			if tc.want[0] == "hold:default" && !slices.Equal(effects[0].Ready.Children, child) {
				t.Fatalf("the hold names children %v, want %v", effects[0].Ready.Children, child)
			}
		})
	}
	stopped := func(needs ...string) State {
		s := base(false, child, PullRequest{State: PullRequestOpen})
		s.Tasks[0] = Task{ID: "default", At: 1, State: TaskHeld, Pass: 2, Needs: needs, Line: planning}
		return s
	}
	restart := ReadyFirstStart{Generation: 4, Task: "default", Origin: ReadyFromRestart, Source: ReadyRestart, StoppedAt: 1, Pass: 2}
	for _, tc := range []struct {
		name string
		s    State
		r    ReadyFirstStart
		want []string
	}{
		{"an authorized restart from planning holds for the child", stopped(), restart, []string{"hold:default"}},
		{"a stale restart for another place starts nothing", stopped(), func() ReadyFirstStart { r := restart; r.StoppedAt = 2; return r }(), nil},
		{"a restart after another pass starts nothing", stopped(), func() ReadyFirstStart { r := restart; r.Pass = 1; return r }(), nil},
		{"a restart whose task needs a task starts nothing", stopped("x"), restart, nil},
		{"an ordinary first start naming the stopped task starts nothing", stopped(), ordinary, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, effects := Step(tc.s, NewReadyFirstStart(10, tc.r))
			if got := readyOps(effects); !slices.Equal(got, tc.want) {
				t.Fatalf("ops = %v, want %v", got, tc.want)
			}
		})
	}
	if !RestartWaits([]string{"x"}) || RestartWaits(nil) {
		t.Fatal("RestartWaits: a restart that needs a task must wait at no act, and one that needs none must not")
	}
}

// A step of the core that lets a waiting task's need let it start selects that task in the same
// step (selectAfter, letsANewNeed), not only a step that makes a task passed, done or on main:
//
//   - gate: m merges by itself on an attesting plan, and t, a tester alone, needs m and names it its
//     attestation target. m's pass at its last step holds m at its merge's gate, waiting for t's
//     evidence (WaitsAtMergeGate); m is neither passed nor done there. NeedsDone(t) now holds
//     (needLets), so the pass selects t. Without it t waits at no act while m waits for t.
//   - pull request: c, an ordinary dependent, needs m; m's own pull request merges to main while m
//     stands at its testing step. The loader reads the merge in the state before the event too (the
//     engine records it first), so the step reads m's own pull request open before the event
//     (beforeMerge), NeedsDone(c) holds after it, and the event selects c.
//   - two rows: the pull request a run of m names (State.PullRequest, 11) is not m's own row
//     (Task.PullNumber, 12). The merge of m's own row selects c, though the run names the other; the
//     merge of the run's other pull request, m's own row merged before it, selects nothing: it made
//     no need of c newly on main.
//   - merge moved: m's line keeps a merge a later version moved away from it (Task.MergeMoved). Its
//     own pull request's merge lets no need newly start, so it selects nothing, though z waits ready
//     beside it; a trigger that reads the line's merge (Merges) in place of mergesByItself selects z.
//   - before the gate: the same merge while m and c both still wait at no act on an issue still
//     admitted at its generation (OwnState "admitted": no task of it started) selects nothing; the
//     gate's opening starts its tasks (readyHeld). Its control is the same state with the issue's
//     work started (OwnState ""), whose merge selects c and m.
//
// Each case has a control: an asked selection (EventReady) on the same state selects the task, so a
// selection is there to see. The faults it catches: a trigger that reads only passed, done or a
// change of on-main between the loader's two states (m's gate wait and its merge event then select
// nothing, and t or c waits for a later step), a merge before the gate's opening that starts the
// plan's tasks while the issue stands admitted, and a merge read against the run's pull request in
// place of the task's own row (the own row's merge then selects nothing, and the other's selects c).
func TestAStepThatLetsAWaitingTasksNeedSelectsIt(t *testing.T) {
	t.Parallel()
	attester := Task{ID: "t", State: TaskRunning, WaitingForNeeds: true, Needs: []string{"m"}, AttestationTargets: []string{"m"},
		Line: []LineStep{{Phase: Testing, Role: Tester, Claim: "LEG-7/tester-2", Attests: true}}}
	gated := func(t *testing.T) (State, []Effect) {
		t.Helper()
		s := mergingTask()
		s.Tasks = append(s.Tasks, attester)
		next, effects := Step(s, NewReport(200, mReport(false)))
		for _, f := range effects {
			if f.Kind == EffectRefuse {
				t.Fatalf("premise: m's pass was refused: %+v", f.Refuse)
			}
		}
		if m := taskIn(t, next, "m"); !WaitsAtMergeGate(m) {
			t.Fatalf("premise: m stands %+v, want it waiting at its merge's gate", m)
		}
		if w := taskIn(t, next, "t"); !w.WaitingForNeeds || !NeedsDone(next, w) {
			t.Fatalf("premise: t stands %+v with NeedsDone %t, want it waiting with its need done", w, NeedsDone(next, w))
		}
		return next, effects
	}
	t.Run("gate control: an asked selection selects the attester", func(t *testing.T) {
		t.Parallel()
		next, _ := gated(t)
		if _, effects := Step(next, NewReady(300, Ready{Generation: next.Generation, Source: ReadyVersion})); !slices.Equal(readyOps(effects), []string{"prepare:t"}) {
			t.Fatalf("an asked selection at m's gate selected %v, want [prepare:t]", readyOps(effects))
		}
	})
	t.Run("gate: m's pass into its merge's gate selects its attester", func(t *testing.T) {
		t.Parallel()
		_, effects := gated(t)
		if got := readyOps(effects); !slices.Equal(got, []string{"prepare:t"}) {
			t.Fatalf("m's pass into its merge's gate selected %v, want [prepare:t]", got)
		}
	})
	merged := func() State {
		s := mergingTask()
		s.PullRequest.State = PullRequestMerged
		s.Tasks[0].PullState, s.Tasks[0].PullNumber = PullRequestMerged, 12
		s.Tasks = append(s.Tasks, Task{ID: "c", State: TaskRunning, WaitingForNeeds: true, Needs: []string{"m"},
			Line: readyLine(Implementing, Implementer, true, false, false)})
		return s
	}
	t.Run("pull request control: an asked selection selects the ordinary dependent", func(t *testing.T) {
		t.Parallel()
		s := merged()
		if c := taskIn(t, s, "c"); !NeedsDone(s, c) {
			t.Fatalf("premise: NeedsDone(c) is false with m's own pull request merged to main")
		}
		if _, effects := Step(s, NewReady(300, Ready{Generation: s.Generation, Source: ReadyVersion})); !slices.Equal(readyOps(effects), []string{"prepare:c"}) {
			t.Fatalf("an asked selection after m's merge selected %v, want [prepare:c]", readyOps(effects))
		}
	})
	t.Run("pull request: m's own merge to main selects the ordinary dependent", func(t *testing.T) {
		t.Parallel()
		event := NewPullRequest(200, PullRequestEvent{Task: "m", PullRequest: PullRequest{State: PullRequestMerged, Head: "m1", Number: 12, Task: "m"}})
		next, effects := Step(merged(), event)
		if got := readyOps(effects); !slices.Equal(got, []string{"prepare:c"}) {
			t.Fatalf("m's own pull request merged to main at its testing step selected %v, want [prepare:c]; m stands at %d, state %s",
				got, taskIn(t, next, "m").At, taskIn(t, next, "m").State)
		}
	})
	// moved is merged with z beside it, which needs nothing and still waits at no act, and with m's
	// merge moved away from it by a later version where mergeMoved says (Task.MergeMoved: m's line
	// keeps the merge, but m no longer merges by itself). The merge of m's own pull request then lets
	// no task start that could not before (needLets reads m as not merging by itself, and m is not
	// done), so it is no trigger: z waits for a step that is one. Its control is m merging by itself,
	// whose merge selects c and z.
	moved := func(mergeMoved bool) State {
		s := merged()
		s.Tasks[0].MergeMoved = mergeMoved
		s.Tasks = append(s.Tasks, Task{ID: "z", State: TaskRunning, WaitingForNeeds: true,
			Line: readyLine(Implementing, Implementer, true, false, false)})
		return s
	}
	t.Run("merge moved control: the own merge of a task that merges by itself selects", func(t *testing.T) {
		t.Parallel()
		event := NewPullRequest(200, PullRequestEvent{Task: "m", PullRequest: PullRequest{State: PullRequestMerged, Head: "m1", Number: 12, Task: "m"}})
		if _, effects := Step(moved(false), event); !slices.Equal(readyOps(effects), []string{"prepare:c", "prepare:z"}) {
			t.Fatalf("m's own merge to main, m merging by itself, selected %v, want [prepare:c prepare:z]", readyOps(effects))
		}
	})
	t.Run("merge moved: the own merge of a task whose merge a later version moved selects nothing", func(t *testing.T) {
		t.Parallel()
		event := NewPullRequest(200, PullRequestEvent{Task: "m", PullRequest: PullRequest{State: PullRequestMerged, Head: "m1", Number: 12, Task: "m"}})
		if _, effects := Step(moved(true), event); len(readyOps(effects)) != 0 {
			t.Fatalf("m's own merge to main, its merge moved away, selected %v, want nothing: it lets no need newly start", readyOps(effects))
		}
	})
	// twoRows is merged with the run of m naming pull request 11, in the state ranks, while m's own
	// row is 12; ranks is 11's state.
	twoRows := func(ranks string) State {
		s := merged()
		s.PullRequest = PullRequest{State: ranks, Head: "m0", Number: 11, Task: "m"}
		return s
	}
	t.Run("two rows control: an asked selection selects the ordinary dependent", func(t *testing.T) {
		t.Parallel()
		if _, effects := Step(twoRows(PullRequestMerged), NewReady(300, Ready{Generation: 3, Source: ReadyVersion})); !slices.Equal(readyOps(effects), []string{"prepare:c"}) {
			t.Fatalf("an asked selection with m's own row merged selected %v, want [prepare:c]", readyOps(effects))
		}
	})
	t.Run("two rows: the merge of m's own row selects c while its run names another pull request", func(t *testing.T) {
		t.Parallel()
		event := NewPullRequest(200, PullRequestEvent{Task: "m", PullRequest: PullRequest{State: PullRequestMerged, Head: "m1", Number: 12, Task: "m"}})
		if _, effects := Step(twoRows(PullRequestOpen), event); !slices.Equal(readyOps(effects), []string{"prepare:c"}) {
			t.Fatalf("the merge of m's own row 12, its run naming 11, selected %v, want [prepare:c]", readyOps(effects))
		}
	})
	t.Run("two rows: the merge of the run's other pull request selects nothing on m's own row merged before", func(t *testing.T) {
		t.Parallel()
		event := NewPullRequest(200, PullRequestEvent{Task: "m", PullRequest: PullRequest{State: PullRequestMerged, Head: "m0", Number: 11, Task: "m"}})
		if _, effects := Step(twoRows(PullRequestMerged), event); len(readyOps(effects)) != 0 {
			t.Fatalf("the merge of the run's pull request 11, m's own row 12 merged before, selected %v, want nothing", readyOps(effects))
		}
	})
	beforeGate := func(own string) State {
		s := merged()
		s.OwnState, s.Runs = own, nil
		s.Tasks[0].At, s.Tasks[0].WaitingForNeeds = 0, true
		return s
	}
	t.Run("before the gate control: a merge once the work started selects the waiting tasks", func(t *testing.T) {
		t.Parallel()
		event := NewPullRequest(200, PullRequestEvent{Task: "m", PullRequest: PullRequest{State: PullRequestMerged, Head: "m1", Number: 12, Task: "m"}})
		if _, effects := Step(beforeGate(""), event); !slices.Equal(readyOps(effects), []string{"prepare:c", "prepare:m"}) {
			t.Fatalf("m's own merge with the issue's work started selected %v, want [prepare:c prepare:m]", readyOps(effects))
		}
	})
	t.Run("before the gate: a merge while the issue is still admitted selects nothing", func(t *testing.T) {
		t.Parallel()
		event := NewPullRequest(200, PullRequestEvent{Task: "m", PullRequest: PullRequest{State: PullRequestMerged, Head: "m1", Number: 12, Task: "m"}})
		if _, effects := Step(beforeGate(ownStateAdmitted), event); len(readyOps(effects)) != 0 {
			t.Fatalf("m's own merge before the gate's opening selected %v, want nothing while the issue stands admitted", readyOps(effects))
		}
	})
}

// The first start names whether the move to the task's first step waits for the first join of its
// needs before any worker (ReadyOp.Join, startJoins), on the branch the start was given
// (Task.OnIssueBranch): a task on a branch of its own joins, and so does a task that needs a task,
// whatever branch it holds; the one task on the issue's own branch that needs none starts on it at
// once. A start, a hold for the issue's open children and a restart each name it.
//
// The faults it catches: a join named by the needs alone (a task on a branch of its own that needs
// none then starts on a branch no join made), a join named for every start (the one task on the
// issue's own branch that needs none then waits for a join that nothing queues), and a hold or a
// restart that names none.
func TestAFirstStartNamesTheJoinOfItsNeeds(t *testing.T) {
	t.Parallel()
	planning := []LineStep{{Phase: Planning, Role: Planner, Claim: "p"}, {Phase: Implementing, Role: Implementer, Claim: "i", Implements: true}}
	child := []OpenChild{{Key: "L-11", Status: "todo"}}
	// waiting is x waiting at no act with needs, on the issue's own branch where onIssueBranch says,
	// beside n, done; open names the issue's open children.
	waiting := func(onIssueBranch bool, needs []string, open []OpenChild) State {
		n := Task{ID: "n", At: 1, State: TaskDone, PassedHead: "hn", OnIssueBranch: true, Line: readyLine(Implementing, Implementer, true, false, false)}
		x := Task{ID: "x", State: TaskRunning, WaitingForNeeds: true, Needs: needs, OnIssueBranch: onIssueBranch, Line: planning}
		return State{Issue: "L-10", Generation: 4, OpenChildren: open, LastEffect: 1, Tasks: []Task{n, x}}
	}
	// stopped is x stopped at its first step after two passes, needing none.
	stopped := func(onIssueBranch bool) State {
		s := waiting(onIssueBranch, nil, nil)
		s.Tasks[1] = Task{ID: "x", At: 1, State: TaskHeld, Pass: 2, OnIssueBranch: onIssueBranch, Line: planning}
		return s
	}
	ordinary := ReadyFirstStart{Generation: 4, Task: "x", Source: ReadyVersion}
	restart := ReadyFirstStart{Generation: 4, Task: "x", Origin: ReadyFromRestart, Source: ReadyRestart, StoppedAt: 1, Pass: 2}
	for _, tc := range []struct {
		name string
		s    State
		r    ReadyFirstStart
		op   string
		join bool
	}{
		{"a start on the issue's branch that needs none joins nothing", waiting(true, nil, nil), ordinary, "start:x", false},
		{"a start on a branch of its own joins", waiting(false, nil, nil), ordinary, "start:x", true},
		{"a start that needs a task joins on the issue's branch too", waiting(true, []string{"n"}, nil), ordinary, "start:x", true},
		{"a start on a branch of its own that needs a task joins", waiting(false, []string{"n"}, nil), ordinary, "start:x", true},
		{"a hold on a branch of its own names the join", waiting(false, nil, child), ordinary, "hold:x", true},
		{"a hold that needs a task names the join", waiting(true, []string{"n"}, child), ordinary, "hold:x", true},
		{"a hold on the issue's branch that needs none names no join", waiting(true, nil, child), ordinary, "hold:x", false},
		{"a restart on a branch of its own joins", stopped(false), restart, "start:x", true},
		{"a restart on the issue's branch joins nothing", stopped(true), restart, "start:x", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, effects := Step(tc.s, NewReadyFirstStart(10, tc.r))
			if got := readyOps(effects); !slices.Equal(got, []string{tc.op}) {
				t.Fatalf("ops = %v, want [%s]", got, tc.op)
			}
			i := slices.IndexFunc(effects, func(f Effect) bool { return f.Kind == EffectStartReady })
			if got := effects[i].Ready.Join; got != tc.join {
				t.Fatalf("the %s names the first join %t, want %t", tc.op, got, tc.join)
			}
		})
	}
}
