package workflow

import (
	"slices"
	"strings"
	"testing"
)

// qualifiedState is issue L-7 whose task d, waiting at no act, needs task build of L-8 by a
// qualified reference, and whose own task build, done, is a different task with the same id. The
// loader gave L-8's build as need.
func qualifiedState(need QualifiedTask) State {
	build := Task{ID: "build", At: 1, State: TaskDone, PassedHead: "own", Line: readyLine(Implementing, Implementer, true, false, false)}
	d := Task{ID: "d", State: TaskRunning, WaitingForNeeds: true, Qualified: []TaskRef{need.Ref},
		Line: readyLine(Implementing, Implementer, true, false, false)}
	return State{Issue: "L-7", Generation: 3, Attests: true, Tasks: []Task{build, d}, Qualified: []QualifiedTask{need}}
}

func childBuild(merges bool, edit func(*QualifiedTask)) QualifiedTask {
	need := QualifiedTask{Ref: TaskRef{Issue: "L-8", Block: "b1@1", Task: "build"}, SameRepository: true,
		Task: Task{ID: "build", At: 1, State: TaskRunning, Line: readyLine(Implementing, Implementer, true, false, merges)}}
	if edit != nil {
		edit(&need)
	}
	return need
}

// A qualified need lets its task start at the needed task's milestone as its own issue reads it: a
// task that merges by itself once its own work is on main, never at a merge into another issue's
// branch; any other once done, or passed on a plan that attests (R7, R24: a need names no
// attestation, so no step of the waiting task attests it). A need the loader gave no task for, a
// task that left its plan, or a task of the same issue and id at another block (a recreated
// occurrence) lets nothing start, and the waiting issue's own task of the same id is never the
// need (R29).
//
// The faults it catches: resolving the need by its task id within the waiting issue (the done local
// build starts d), keying it by issue and id without its block, counting the needed task's pass when
// it merges by itself, and treating a stacked merge as on main.
func TestAQualifiedNeedLetsItsTaskStartAtTheNeededTasksMilestone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		need  QualifiedTask
		ready bool
	}{
		{"merges by itself, passed but not merged", childBuild(true, func(q *QualifiedTask) {
			q.Task.At, q.Task.State, q.Task.PassedHead, q.Task.PullState = 2, TaskPassed, "hb", PullRequestOpen
		}), false},
		{"merges by itself, merged into another issue's branch", childBuild(true, func(q *QualifiedTask) {
			q.Task.State, q.Task.PullState, q.Task.PullMergedIntoIssueBase = TaskPassed, PullRequestMerged, true
		}), false},
		{"merges by itself, its own pull request merged to main", childBuild(true, func(q *QualifiedTask) {
			q.Task.State, q.Task.PullState = TaskDone, PullRequestMerged
		}), true},
		{"does not merge, running", childBuild(false, nil), false},
		{"does not merge, passed on a plan that attests", childBuild(false, func(q *QualifiedTask) {
			q.Task.State, q.Task.PassedHead, q.Attests = TaskPassed, "hb", true
		}), true},
		{"does not merge, passed on a plan that does not attest", childBuild(false, func(q *QualifiedTask) {
			q.Task.State, q.Task.PassedHead = TaskPassed, "hb"
		}), false},
		{"does not merge, done", childBuild(false, func(q *QualifiedTask) { q.Task.State, q.Task.PassedHead = TaskDone, "hb" }), true},
		{"left its plan", childBuild(false, func(q *QualifiedTask) { q.Task.State, q.Task.RecordLeft = TaskDone, true }), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := qualifiedState(tc.need)
			if got := NeedsDone(s, s.Tasks[1]); got != tc.ready {
				t.Fatalf("NeedsDone(d) = %t, want %t", got, tc.ready)
			}
		})
	}
	t.Run("a need the loader gave no task for", func(t *testing.T) {
		t.Parallel()
		s := qualifiedState(childBuild(false, func(q *QualifiedTask) { q.Task.State = TaskDone }))
		s.Qualified = nil
		if NeedsDone(s, s.Tasks[1]) {
			t.Fatal("d may start with no read of L-8's build; the waiting issue's own done build is another task")
		}
	})
	t.Run("a recreated occurrence of the same id", func(t *testing.T) {
		t.Parallel()
		s := qualifiedState(childBuild(false, func(q *QualifiedTask) { q.Task.State = TaskDone }))
		s.Qualified[0].Ref.Block = "b2@4"
		if NeedsDone(s, s.Tasks[1]) {
			t.Fatal("d may start on another occurrence of L-8's build than the one its plan names")
		}
	})
}

// The ready selection starts a task whose only need is qualified at the move of the needed task
// that another issue's fact settled (ReadyQualified), and not before; a restart of such a task waits
// for its need, as a restart of a task that needs a task of its own plan does.
//
// The faults it catches: a qualified need ignored by readyTasks (d starts at once), a ready trigger
// of another issue's move dropped, and RestartWaits reading only local needs.
func TestAQualifiedNeedIsSelectedAtTheNeededTasksMove(t *testing.T) {
	t.Parallel()
	ready := func(s State) []string {
		_, effects := Step(s, NewReady(100, Ready{Generation: s.Generation, Source: ReadyQualified, Cause: "task build of L-8 passed"}))
		return readyOps(effects)
	}
	if got := ready(qualifiedState(childBuild(false, nil))); len(got) != 0 {
		t.Fatalf("ready ops = %v before L-8's build passed, want none", got)
	}
	passed := qualifiedState(childBuild(false, func(q *QualifiedTask) { q.Task.State, q.Task.PassedHead = TaskDone, "hb" }))
	if got, want := ready(passed), []string{"prepare:d"}; !slices.Equal(got, want) {
		t.Fatalf("ready ops = %v once L-8's build is done, want %v", got, want)
	}
	if !RestartWaits(passed, "d") {
		t.Fatal("a restart of d starts it at its first step; it needs a task of another issue")
	}
}

// The join of a task takes the work of a qualified need in its own repository under the need's key
// (TaskRef.Key): the passed head of a need that does not merge by itself. Another
// repository's work joins nothing (R29: its revision is supplied apart, and no unrelated history is
// merged). A need that merges by itself adds no input: once it lets the task start its work is on
// main, and the join starts from the default branch that holds it, so it needs no revision. A task
// finishes only once each qualified need is done there (inputsDone).
//
// The faults it catches: a qualified input keyed by the bare task id (it collides with the issue's
// own build), another repository's head merged into the branch, a merged need whose missing merge
// revision holds the join, and a finish before the needed task is done.
func TestAQualifiedNeedJoinsOnlyItsOwnRepositorysWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		need   QualifiedTask
		inputs []Input
		ready  bool
	}{
		{"passed, same repository", childBuild(false, func(q *QualifiedTask) { q.Task.State, q.Task.PassedHead = TaskDone, "hb" }),
			[]Input{{Key: "L-8/build", Head: "hb"}}, true},
		{"merged to main with no merge revision, same repository", childBuild(true, func(q *QualifiedTask) {
			q.Task.State, q.Task.PassedHead, q.Task.PullState = TaskDone, "hb", PullRequestMerged
		}), nil, true},
		{"passed, another repository", childBuild(false, func(q *QualifiedTask) {
			q.Task.State, q.Task.PassedHead, q.SameRepository = TaskDone, "hb", false
		}), nil, true},
		{"running, same repository", childBuild(false, nil), nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := qualifiedState(tc.need)
			inputs, ready := joinInputs(s, s.Tasks[1])
			if ready != tc.ready || !slices.Equal(inputs, tc.inputs) {
				t.Fatalf("d's join = %v (ready %t), want %v (ready %t)", inputs, ready, tc.inputs, tc.ready)
			}
		})
	}
	passed := qualifiedState(childBuild(false, func(q *QualifiedTask) { q.Task.State, q.Attests = TaskPassed, true }))
	if inputsDone(passed, passed.Tasks[1]) {
		t.Fatal("d's inputs are done while L-8's build waits for its attestation there")
	}
	passed.Qualified[0].Task.State = TaskDone
	if !inputsDone(passed, passed.Tasks[1]) {
		t.Fatal("d's inputs are not done once L-8's build is done")
	}
}

// No task waits silently for a qualified need that cannot arrive. An occurrence the loader found
// absent from its issue's selected plan, one that left that plan, and a need that passed in the
// same repository with no recorded head, as a run of an earlier release passed, each hold the task
// and tell the owner once, by a notice naming the need and the cause; a second selection tells
// nothing more. A merged need needs no revision: it lets the task start and its join take no input.
//
// The faults it catches: a waiting task held with no effect for an absent or headless need (the
// probe of the Lean copy's author found all three), the same notice sent at every selection, and a
// merged need that holds its needer for a revision it never needed.
func TestAQualifiedNeedThatCannotArriveTellsTheOwnerOnce(t *testing.T) {
	t.Parallel()
	ready := func(s State) (State, []Effect) {
		return Step(s, NewReady(100, Ready{Generation: s.Generation, Source: ReadyQualified}))
	}
	notices := func(effects []Effect) []string {
		var got []string
		for _, f := range effects {
			if f.Kind == EffectNotice && f.Notice.Kind == NoticeQualifiedNeedHeld {
				got = append(got, f.Notice.Task+": "+f.Notice.Why)
			}
		}
		return got
	}
	merged := qualifiedState(childBuild(true, func(q *QualifiedTask) { q.Task.State, q.Task.PullState = TaskDone, PullRequestMerged }))
	if _, effects := ready(merged); !slices.Equal(readyOps(effects), []string{"prepare:d"}) || len(notices(effects)) != 0 {
		t.Fatalf("a merged need with no merge revision: ops %v, notices %v; want d prepared and nothing told", readyOps(effects), notices(effects))
	}
	for _, tc := range []struct {
		name, cause string
		state       State
	}{
		{"occurrence absent from the selected plan", "the selected plan of L-8 holds no task build at block b1@1",
			func() State { s := qualifiedState(childBuild(false, nil)); s.Qualified = nil; return s }()},
		{"occurrence left its plan", "task build left the plan of L-8",
			qualifiedState(childBuild(false, func(q *QualifiedTask) { q.Task.State, q.Task.RecordLeft = TaskDone, true }))},
		{"passed in the same repository with no recorded head", "task build of L-8 passed with no recorded head",
			qualifiedState(childBuild(false, func(q *QualifiedTask) { q.Task.State = TaskDone }))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			next, effects := ready(tc.state)
			told := notices(effects)
			if len(readyOps(effects)) != 0 || len(told) != 1 || !strings.Contains(told[0], tc.cause) || !strings.HasPrefix(told[0], "d: ") {
				t.Fatalf("ops %v, notices %v; want d held and one notice naming %q", readyOps(effects), told, tc.cause)
			}
			if _, again := ready(next); len(notices(again)) != 0 {
				t.Fatalf("the second selection told %v again", notices(again))
			}
		})
	}
}
