package workflow

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

const cChecker = "LEG-7/checker"

func TestStepHeld(t *testing.T) {
	t.Parallel()
	for _, c := range heldSequences() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := c.start
			for i, st := range c.steps {
				given := clone(s)
				got, effects := Step(s, st.event)
				if !reflect.DeepEqual(s, given) {
					t.Fatalf("event %d (%s) changed the state Step was given; this case catches: %s", i+1, st.event.Kind, c.control)
				}
				if !reflect.DeepEqual(got, st.state) {
					t.Errorf("after event %d (%s) the state is\n%s\nwant\n%s\nthis case catches: %s", i+1, st.event.Kind, encoded(got), encoded(st.state), c.control)
				}
				if !reflect.DeepEqual(effects, st.effects) {
					t.Errorf("event %d (%s) emitted\n%s\nwant\n%s\nthis case catches: %s", i+1, st.event.Kind, encoded(effects), encoded(st.effects), c.control)
				}
				s = st.state
			}
		})
	}
}

func TestAMergeAtAnotherHeadEndsAHeldCompletion(t *testing.T) {
	t.Parallel()
	merged := heldPullRequest("h1")
	merged.State = PullRequestMerged
	for _, start := range []State{held(), with(held(), func(s *State) { s.Tasks[0].PullState, s.Tasks[0].PullHead = PullRequestMerged, "h1" })} {
		got, effects := Step(start, pullRequestAt(300, merged))
		for _, f := range effects {
			if f.Kind == EffectRefuse || f.Kind == EffectOweTask && f.Owe.Role == Implementer {
				t.Errorf("merged at h1, the merge emitted %s: the hold ends as work on main, with no refusal and no implementer owed", encoded([]Effect{f}))
			}
		}
		if got.Tasks[0].At != 3 || got.Tasks[0].Pass != start.Tasks[0].Pass || got.Tasks[0].PassedHead != "h1" {
			t.Errorf("merged at h1, task a is at %d with pass %d and passed head %q; want it at 3, its pass kept, its passed head h1",
				got.Tasks[0].At, got.Tasks[0].Pass, got.Tasks[0].PassedHead)
		}
		if row := rowAt(got.Rows, "a", 2, Implementer); row.Commit != "h2" {
			t.Errorf("merged at h1, the implementer's row holds commit %q; want h2, the held commit on no merged head", row.Commit)
		}
	}
	mergedHere := heldPullRequest("h2")
	mergedHere.State = PullRequestMerged
	if got, _ := Step(held(), pullRequestAt(300, mergedHere)); got.Tasks[0].At != 3 {
		t.Errorf("the merge at the completion's own head h2 left task a at %d, want 3: the completion applies", got.Tasks[0].At)
	}
}

func TestACloseEndsAHeldCompletion(t *testing.T) {
	t.Parallel()
	words := "pull request acme/widgets#42 of task a is closed without merging, so this completion cannot move the task; nothing was recorded. " +
		"Your architect was told of the close and decides this issue's phase. Open a pull request of the task's branch to its base and complete again."
	for _, head := range []string{"h1", "h2"} {
		closed := heldPullRequest(head)
		closed.State = PullRequestClosed
		got, effects := Step(held(), pullRequestAt(300, closed))
		var owes, ends bool
		for _, f := range effects {
			switch f.Kind {
			case EffectOweTask:
				owes = f.Owe.Task == "a" && f.Owe.Place == 2 && f.Owe.Role == Implementer && f.Owe.MovedBack && f.Owe.Reason == words &&
					f.Owe.Report == (Handoff{})
			case EffectEndStep:
				ends = f.Step.Task == "a" && f.Step.Place == 2 && f.Step.Result == ResultFailed && f.Step.ReturnedTo == 2
			}
		}
		if !owes || !ends || got.Tasks[0].At != 2 {
			t.Errorf("closed at %s: the close emitted\n%s\nand left task a at %d; want the implementer's start owed again at place 2 with %q and no report, the held run ended failed, and a at 2",
				head, encoded(effects), got.Tasks[0].At, words)
		}
		lingering := held()
		lingering.Lingers = true
		if _, effects := Step(lingering, pullRequestAt(300, closed)); len(effects) != 0 {
			t.Errorf("closed at %s while the tree lingers: the close emitted\n%s\nwant nothing", head, encoded(effects))
		}
	}
}

func TestAPassedTasksCloseEndsNoHold(t *testing.T) {
	t.Parallel()
	implementing := LineStep{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true}
	passed := State{
		Attests: true, RunningAgentsKnown: true, Generation: 1,
		PullRequest: PullRequest{State: PullRequestClosed, Head: "a1", Repo: "acme/widgets", Number: 42},
		Tasks: []Task{{ID: "a", Line: []LineStep{implementing}, At: 1, State: TaskPassed, PassedHead: "a1",
			JoinedHead: "a1", JoinedInputs: []Input{{Key: "head:a", Head: "a1"}}, PullState: PullRequestClosed,
			PullHead: "a1"}},
		Rows: []Row{{Task: "a", Place: 1, Role: Implementer, Claim: "i", Commit: "a1", Completed: 1}},
		Runs: []Run{{Task: "a", Place: 1, Role: Implementer, Claim: "i", Entry: 1, Given: true}},
	}
	got, effects := Step(passed, pullRequestAt(300, passed.PullRequest))
	if len(effects) != 0 || !reflect.DeepEqual(got.Tasks, passed.Tasks) || len(got.Owed) != 0 ||
		len(got.RunningAgents) != 0 || len(got.AgentWaiters) != 0 {
		t.Errorf("the close of a passed task's own pull request emitted\n%s\nand left tasks %+v, owed %+v, agents %+v and waiters %+v;"+
			" want nothing emitted and the task, the owed and the agents as they were: a passed task holds no completion to end",
			encoded(effects), got.Tasks, got.Owed, got.RunningAgents, got.AgentWaiters)
	}
	running := passed
	running.Tasks = []Task{{ID: "a", Line: []LineStep{implementing}, At: 1, State: TaskRunning, PullState: PullRequestClosed,
		PullHead: "a1"}}
	if _, effects := Step(running, pullRequestAt(300, running.PullRequest)); len(effects) == 0 {
		t.Errorf("the close of a running task's own pull request emitted nothing; want the hold ended, its implementer owed again")
	}
}

func TestAPassedTasksOpenPullRequestMovesAndTellsNothing(t *testing.T) {
	t.Parallel()
	implementing := LineStep{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true}
	for _, head := range []string{"a2", "a1"} {
		open := PullRequest{State: PullRequestOpen, Head: head, Repo: "acme/widgets", Number: 42}
		passed := State{
			Attests: true, RunningAgentsKnown: true, Generation: 1, PullRequest: open,
			Tasks: []Task{{ID: "a", Line: []LineStep{implementing}, At: 1, State: TaskPassed, PassedHead: "a1",
				JoinedHead: "a1", JoinedInputs: []Input{{Key: "head:a", Head: "a1"}}, PullState: PullRequestOpen, PullHead: head}},
			Rows: []Row{{Task: "a", Place: 1, Role: Implementer, Claim: "i", Commit: "a1", Completed: 1}},
			Runs: []Run{{Task: "a", Place: 1, Role: Implementer, Claim: "i", Entry: 1, Given: true}},
		}
		got, effects := Step(passed, pullRequestAt(300, open))
		if len(effects) != 0 || !reflect.DeepEqual(got.Tasks, passed.Tasks) {
			t.Errorf("the pull request of a passed task open at %s emitted\n%s\nand left tasks %+v; want nothing emitted and the task as it was",
				head, encoded(effects), got.Tasks)
		}
		running := passed
		running.Tasks = []Task{{ID: "a", Line: []LineStep{implementing}, At: 1, State: TaskRunning, PullState: PullRequestOpen, PullHead: head}}
		_, effects = Step(running, pullRequestAt(300, open))
		if moved := len(effects) != 0; moved != (head == "a1") {
			t.Errorf("the pull request of a running task open at %s emitted\n%s\nwant the task moved on at its completion's commit a1 alone", head, encoded(effects))
		}
	}
}

func TestAHoldEndedOnMainKeepsTheOnMainFactOnlyAtItsHead(t *testing.T) {
	t.Parallel()
	start := with(held(), func(s *State) { s.Tasks[0].PassedHead, s.Tasks[0].PassedHeadOnMain = "h0", true })
	toMain := heldPullRequest("h1")
	toMain.State = PullRequestMerged
	closed := heldPullRequest("h1")
	closed.State = PullRequestClosed
	for _, c := range []struct {
		name   string
		pr     PullRequest
		head   string
		onMain bool
	}{
		{"merged to main at h1", toMain, "h1", false},
		{"closed without merging", closed, "h0", true},
	} {
		got, effects := Step(start, pullRequestAt(300, c.pr))
		if a := got.Tasks[0]; a.At != 3 || a.PassedHead != c.head || a.PassedHeadOnMain != c.onMain {
			t.Errorf("%s, task a is at %d with passed head %q and PassedHeadOnMain %v; want it at 3, its passed head %s, PassedHeadOnMain %v",
				c.name, a.At, a.PassedHead, a.PassedHeadOnMain, c.head, c.onMain)
		}
		carried := false
		for _, e := range effects {
			carried = carried || e.Kind == EffectOweTask && e.Owe.Place == 3 && e.Owe.Report.Record == "rec-impl" && e.Owe.Report.Body == implBody
		}
		if !carried {
			t.Errorf("%s, the move to step 3 carries no implementer's report with record rec-impl: %+v", c.name, effects)
		}
	}
}

func heldPullRequest(head string) PullRequest {
	return PullRequest{State: PullRequestOpen, Head: head, Repo: "acme/widgets", Number: 42, Branch: "legion/LEG-7",
		WorkingCopy: `"$LEGION_WORKSPACE"`}
}

func heldAt(head string) State {
	return with(atImplementing(heldPullRequest(head)), func(s *State) { s.Implementer = cImplementer })
}

func held() State {
	return with(heldAt("h1"), func(s *State) {
		s.Applied = []Applied{{Key: "implementer", Report: implBody}}
		s.Rows = append(s.Rows, implementerRow(200))
		s.MovedAt = 200
		s.LastEffect = 1
	})
}

func pullRequestAt(at core.Time, pr PullRequest) Event {
	return NewPullRequest(at, PullRequestEvent{Task: "a", PullRequest: pr})
}

func atPullRequest(s State, pr PullRequest) State {
	return with(s, func(s *State) { s.PullRequest = pr })
}

func heldSequences() []sequence {
	closedAtCommit := heldPullRequest("h2")
	closedAtCommit.State = PullRequestClosed
	another := heldPullRequest("h2")
	another.Number = 43
	otherRepository := heldPullRequest("h2")
	otherRepository.Repo = "other/widgets"
	noneRecorded := atPullRequest(held(), PullRequest{})
	mergedAtCommit := heldPullRequest("h2")
	mergedAtCommit.State = PullRequestMerged
	lingering := with(held(), func(s *State) { s.Lingers = true })
	pastImplementing := with(atTesting(), func(s *State) {
		s.Implementer = cImplementer
		s.PullRequest = heldPullRequest("h1")
	})

	return []sequence{
		{
			name:    "a pull request event of a pull request that is not the task's own moves nothing and changes nothing",
			control: "the core does not compare the event's pull request with the one State holds, so another pull request at the completion's commit moves the task on",
			start:   held(),
			steps: []step{
				{pullRequestAt(300, another), held(), nil},
			},
		},
		{
			name:    "a pull request event of the same number in another repository is not the task's own and changes nothing",
			control: "the core compares the event's pull request with State's by number alone, so a pull request of another repository at the completion's commit moves the task on",
			start:   held(),
			steps: []step{
				{pullRequestAt(300, otherRepository), held(), nil},
			},
		},
		{
			name:    "a pull request event where State holds no pull request is no task's own and changes nothing",
			control: "the core takes a pull request event as the task's own where State holds none, so it moves the task on at the completion's commit",
			start:   noneRecorded,
			steps: []step{
				{pullRequestAt(300, heldPullRequest("h2")), noneRecorded, nil},
			},
		},
		{
			name:    "a pull request event before the implementer completed moves nothing and tells nothing",
			control: "the test of the implementer's completion removed, so the event tells of a completion no row holds",
			start:   heldAt("h1"),
			steps: []step{
				{pullRequestAt(300, heldPullRequest("h3")), heldAt("h3"), nil},
			},
		},
		{
			name:    "a pull request event at the implementer's commit moves nothing for a task that stands past implementing",
			control: "the test of where the task stands removed, so the event moves a task at testing on",
			start:   pastImplementing,
			steps: []step{
				{pullRequestAt(300, heldPullRequest("h2")), atPullRequest(pastImplementing, heldPullRequest("h2")), nil},
			},
		},
		{
			name:    "a lingering tree's held completion stays held at its commit",
			control: "the move on a pull request event does not read Lingers",
			start:   lingering,
			steps: []step{
				{pullRequestAt(300, heldPullRequest("h2")), atPullRequest(lingering, heldPullRequest("h2")), nil},
			},
		},
		{
			name:    "a pull request closed at the completion's commit moves nothing and ends nothing while the tree lingers",
			control: "the end of a hold does not read Lingers; or the move on a pull request event does not ask whether the pull request lets an implementation move",
			start:   lingering,
			steps: []step{
				{pullRequestAt(300, closedAtCommit), atPullRequest(lingering, closedAtCommit), nil},
			},
		},
		{
			name:    "the implementer's completion at the head of a merged pull request moves on to testing",
			control: "a merged pull request holds the completion forever; or the completion is refused",
			start:   atPullRequest(heldAt("h2"), mergedAtCommit),
			steps: []step{
				{NewReport(200, implementerReport()), with(atPullRequest(heldAt("h2"), mergedAtCommit), func(s *State) {
					s.Applied = []Applied{{Key: "implementer", Report: implBody}}
					s.Rows = append(s.Rows, implementerRow(200))
					s.MovedAt = 200
					s.Tasks[0].At = 3
					s.Tasks[0].PassedHead, s.Tasks[0].JoinedHead = "h2", "h2"
					s.Runs = append(s.Runs, run(3, Tester, cTester, 1))
					s.Owed = []Owed{{Effect: 1, Claim: cTester, Task: "a", Place: 3, Role: Tester, Entry: 1}}
					s.LastEffect = 4
				}), []Effect{{ID: 1, Kind: EffectOweTask, Owe: Owe{Claim: cTester, Role: Tester, Task: "a", Place: 3, Phase: Testing, Entry: 1,
					Report: Handoff{Word: "implement", Version: 1, Role: Implementer, Session: "s-impl", Head: "h2", Summary: "implemented", Body: implBody,
						Record: "rec-impl"}}},
					openStep(2, "LEG-7/a/3/tester/1", 1), finished(3, "a", 2, Implementer, Implementing, "implemented", ""),
					stepEnd(4, StepRecord{Task: "a", Place: 2, Role: Implementer, Claim: cImplementer, Entry: 1, Result: ResultPassed,
						Record: "rec-impl", Commit: "h2"})}},
			},
		},
	}
}
