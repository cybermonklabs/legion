package workflow

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/notify"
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

// The topic the notice of a held completion names is the one the listener serves a claim on.
func TestTheHeldNoticeNamesTheTopicNotifyServes(t *testing.T) {
	t.Parallel()
	if roleTopicPrefix != notify.RoleTopicPrefix {
		t.Errorf("the notice names topics under %q, and the listener serves a claim under %q", roleTopicPrefix, notify.RoleTopicPrefix)
	}
}

// A merge holds no completion. The completion held at h2 whose pull request then merges into another
// issue's branch at another head ends as the refusal it would have had at its own time: the
// implementer's start is owed again at its place, moved back, with the words that name the merged
// head and no report; the held run ends failed, returned to that place; the task stays there, its
// pass count raised; and its implementer's row no longer holds the completion. Merged to main at
// another head, the hold ends by applying the task's step as work on main: it moves on, its pass
// count kept, its passed head the merged head, and the implementer's row keeps the held commit h2.
// At the merged head itself the completion applies, whichever branch the pull request merged into.
func TestAMergeAtAnotherHeadEndsAHeldCompletion(t *testing.T) {
	t.Parallel()
	words := "pull request acme/widgets#42 of task a is merged at head h1, not at this completion's commit h2, so this completion cannot move the task; nothing was recorded. " +
		"If h1 holds your work, complete again with a report whose head is h1; otherwise open a pull request of the task's branch to its base and complete again."
	intoIssue := heldPullRequest("h1")
	intoIssue.State, intoIssue.MergedIntoIssueBase = PullRequestMerged, true
	got, effects := Step(held(), pullRequestAt(300, intoIssue, true))
	var owes, ends bool
	for _, f := range effects {
		switch f.Kind {
		case EffectOweTask:
			owes = f.Owe.Task == "a" && f.Owe.Place == 2 && f.Owe.Role == Implementer && f.Owe.MovedBack && f.Owe.Reason == words &&
				f.Owe.Report == (Handoff{})
		case EffectEndStep:
			ends = f.Step.Task == "a" && f.Step.Place == 2 && f.Step.Role == Implementer && f.Step.Result == ResultFailed &&
				f.Step.ReturnedTo == 2 && f.Step.Commit == "h2"
		}
	}
	if !owes || !ends {
		t.Errorf("merged into another issue's branch at h1, the merge emitted\n%s\nwant the implementer's start owed again at place 2, moved back, with %q and no report, and the held run ended failed, returned to place 2",
			encoded(effects), words)
	}
	if got.Tasks[0].At != 2 || got.Tasks[0].Pass != held().Tasks[0].Pass+1 {
		t.Errorf("merged into another issue's branch at h1, task a is at %d with pass %d, want it at 2, its pass raised", got.Tasks[0].At, got.Tasks[0].Pass)
	}
	if row := rowAt(got.Rows, "a", 2, Implementer); row.Commit != "" || row.Record != "" {
		t.Errorf("merged into another issue's branch at h1, the implementer's row still holds the completion: %+v", row)
	}
	toMain := heldPullRequest("h1")
	toMain.State = PullRequestMerged
	for _, start := range []State{held(), with(held(), func(s *State) { s.Tasks[0].PullState, s.Tasks[0].PullHead = PullRequestMerged, "h1" })} {
		got, effects := Step(start, pullRequestAt(300, toMain, true))
		for _, f := range effects {
			if f.Kind == EffectRefuse || f.Kind == EffectOweTask && f.Owe.Role == Implementer {
				t.Errorf("merged to main at h1, the merge emitted %s: the hold ends as work on main, with no refusal and no implementer owed", encoded([]Effect{f}))
			}
		}
		if got.Tasks[0].At != 3 || got.Tasks[0].Pass != start.Tasks[0].Pass || got.Tasks[0].PassedHead != "h1" {
			t.Errorf("merged to main at h1, task a is at %d with pass %d and passed head %q; want it at 3, its pass kept, its passed head h1",
				got.Tasks[0].At, got.Tasks[0].Pass, got.Tasks[0].PassedHead)
		}
		if row := rowAt(got.Rows, "a", 2, Implementer); row.Commit != "h2" {
			t.Errorf("merged to main at h1, the implementer's row holds commit %q; want h2, the held commit on no merged head", row.Commit)
		}
	}
	mergedHere := heldPullRequest("h2")
	mergedHere.State, mergedHere.MergedIntoIssueBase = PullRequestMerged, true
	if got, _ := Step(held(), pullRequestAt(300, mergedHere, true)); got.Tasks[0].At != 3 {
		t.Errorf("the merge at the completion's own head h2 into another issue's branch left task a at %d, want 3: the completion applies", got.Tasks[0].At)
	}
}

// After an into-issue merge at another head ends a held completion, the implementer opens a new pull
// request (#43) of the task's branch to its base at the completion's commit h2. That pull request
// becomes the task's own (MergedAsOwn is false for an into-issue merge, so followsMerge skips it and
// ownPullRequest picks #43), and the implementer's next completion at h2 applies.
func TestAnIntoIssueMergeEndsThenANewPullRequestApplies(t *testing.T) {
	t.Parallel()
	intoIssue := heldPullRequest("h1")
	intoIssue.State, intoIssue.MergedIntoIssueBase = PullRequestMerged, true
	ended, _ := Step(held(), pullRequestAt(300, intoIssue, true))
	if ended.Tasks[0].At != 2 {
		t.Fatalf("the into-issue merge left task a at %d, want 2: the hold ended and the implementer is owed again", ended.Tasks[0].At)
	}
	if run, ok := entryRun(ended.Runs, "a", 2, Implementer); !ok || run.Entry != 2 || !run.MovedBack || !run.Given {
		t.Fatalf("the into-issue merge raised no new implementer entry at place 2: %+v", run)
	}
	if row := rowAt(ended.Rows, "a", 2, Implementer); row.Commit != "" || row.Record != "" {
		t.Fatalf("the into-issue merge left the implementer's row holding the completion: %+v", row)
	}
	newPR := PullRequest{State: PullRequestOpen, Head: "h2", Repo: "acme/widgets", Number: 43, Branch: "legion/LEG-7",
		WorkingCopy: `"$LEGION_WORKSPACE"`, Task: "a", MergeState: MergeStateClean}
	ended, _ = Step(atPullRequest(ended, newPR), pullRequestAt(310, newPR, true))
	ended.Tasks[0].PullState, ended.Tasks[0].PullHead = PullRequestOpen, "h2"
	report := implementerReport()
	report.Entry = 2
	got, effects := Step(ended, NewReport(200, report))
	if got.Tasks[0].At != 3 {
		t.Fatalf("the completion at h2 on PR #43 left task a at %d, want 3: the completion applies; effects %s", got.Tasks[0].At, encoded(effects))
	}
}

// A close holds no completion either, a reopen being a new pull request. The completion held at h2
// whose pull request then closes without merging, at another head or at its own, ends as the refusal
// it would have had at its own time, closed without merging: the implementer's start is owed again
// at its place, moved back, with those words and no report, and the held run ends failed, returned
// to that place. While the tree lingers, nothing ends.
func TestACloseEndsAHeldCompletion(t *testing.T) {
	t.Parallel()
	words := "pull request acme/widgets#42 of task a is closed without merging, so this completion cannot move the task; nothing was recorded. " +
		"Your architect was told of the close and decides this issue's phase. Open a pull request of the task's branch to its base and complete again."
	for _, head := range []string{"h1", "h2"} {
		closed := heldPullRequest(head)
		closed.State = PullRequestClosed
		got, effects := Step(held(), pullRequestAt(300, closed, true))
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
		if _, effects := Step(lingering, pullRequestAt(300, closed, true)); len(effects) != 0 {
			t.Errorf("closed at %s while the tree lingers: the close emitted\n%s\nwant nothing", head, encoded(effects))
		}
	}
}

// A task whose steps passed holds no completion, so its own pull request's close (or its merge at
// another head) ends no hold. Standing reads a passed task at its implementation step as
// implementing, so without the guard the step would owe the implementer's start again and leave
// the task passed, which the copy's one-live-start guarantee refutes (Workflow.Faults.PassedHoldEnd).
// Its control: the same state with the task still running its step, where the close ends the hold.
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
	got, effects := Step(passed, pullRequestAt(300, passed.PullRequest, true))
	if len(effects) != 0 || !reflect.DeepEqual(got.Tasks, passed.Tasks) || len(got.Owed) != 0 ||
		len(got.RunningAgents) != 0 || len(got.AgentWaiters) != 0 {
		t.Errorf("the close of a passed task's own pull request emitted\n%s\nand left tasks %+v, owed %+v, agents %+v and waiters %+v;"+
			" want nothing emitted and the task, the owed and the agents as they were: a passed task holds no completion to end",
			encoded(effects), got.Tasks, got.Owed, got.RunningAgents, got.AgentWaiters)
	}
	running := passed
	running.Tasks = []Task{{ID: "a", Line: []LineStep{implementing}, At: 1, State: TaskRunning, PullState: PullRequestClosed,
		PullHead: "a1"}}
	if _, effects := Step(running, pullRequestAt(300, running.PullRequest, true)); len(effects) == 0 {
		t.Errorf("the close of a running task's own pull request emitted nothing; want the hold ended, its implementer owed again")
	}
}

// A task whose steps passed holds no completion, on main or not, so its own pull request open at
// another head tells nothing and open at its passed head moves nothing (record.PhaseAt reads a
// passed task as done, so main's engine never raised the event for it). Each case starts from the
// passed state of TestAPassedTasksCloseEndsNoHold with the pull request open. Its control: the same
// state with the task still running its step, where the other head is told and the passed head
// moves the task on.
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
		got, effects := Step(passed, pullRequestAt(300, open, true))
		if len(effects) != 0 || !reflect.DeepEqual(got.Tasks, passed.Tasks) {
			t.Errorf("the pull request of a passed task open at %s emitted\n%s\nand left tasks %+v; want nothing emitted and the task as it was",
				head, encoded(effects), got.Tasks)
		}
		running := passed
		running.Tasks = []Task{{ID: "a", Line: []LineStep{implementing}, At: 1, State: TaskRunning, PullState: PullRequestOpen, PullHead: head}}
		if _, effects := Step(running, pullRequestAt(300, open, true)); len(effects) == 0 {
			t.Errorf("the pull request of a running task open at %s emitted nothing; want the other head told or the task moved on", head)
		}
	}
}

// The loader computes PassedHeadOnMain at the task's passed head (WF-OM1), so the end of a hold as
// work on main, which writes the head on main as the passed head, keeps the fact only where that
// head is the passed head it was computed at, as a pass at a new head does (the copy's applyOnMain).
// Task a holds its completion at h2, and a person merged its passed head h0 to main outside its own
// pull request. That pull request merged to main at h1 ends the hold at passed head h1, which the
// loader never read, so the fact falls. The control: the pull request closed without merging ends
// the hold at h0, the head on main the fact was computed at, where it stays.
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
		got, _ := Step(start, pullRequestAt(300, c.pr, true))
		if a := got.Tasks[0]; a.At != 3 || a.PassedHead != c.head || a.PassedHeadOnMain != c.onMain {
			t.Errorf("%s, task a is at %d with passed head %q and PassedHeadOnMain %v; want it at 3, its passed head %s, PassedHeadOnMain %v",
				c.name, a.At, a.PassedHead, a.PassedHeadOnMain, c.head, c.onMain)
		}
	}
}

func TestS5RunCanRecoverOnMainAfterAReturn(t *testing.T) {
	t.Parallel()
	start := held()
	a := &start.Tasks[0]
	a.Line = append(a.Line[:2:2], a.Line[5])
	a.PassedHead, a.PassedHeadOnMain = "h0", true
	a.DepartingPull.Known = true
	pr := heldPullRequest("h1")
	pr.State = PullRequestMerged
	middle, _ := Step(start, pullRequestAt(300, pr, true))
	if a := middle.Tasks[0]; a.At != 3 || onMain(a) {
		t.Fatalf("hold release left task at %d, on main %v; want its merge, off main", a.At, onMain(a))
	}
	back, effects := Step(middle, NewBackward(400, Backward{Task: "a", Role: Merger, To: Implementing,
		ReturnTo: 2, Reason: "redo", By: cMerger}))
	if a := back.Tasks[0]; a.At != 2 || a.Pass != start.Tasks[0].Pass+1 {
		t.Fatalf("backward left task at %d with %d returns, effects %v", a.At, a.Pass, effectKinds(effects))
	}
	run, _ := entryRun(back.Runs, "a", 2, Implementer)
	reentered, effects := Step(back, NewReport(500, Report{Key: "implementation-after-return",
		Claim: cImplementer, Role: Implementer, Task: "a", Generation: start.Generation, Serving: start.Generation,
		Entry: run.Entry, Commit: pr.Head, Record: "record-after-return", Version: 2, Body: implBody}))
	if a := reentered.Tasks[0]; a.At != 3 || onMain(a) {
		t.Fatalf("new completion left task at %d, on main %v, effects %v", a.At, onMain(a), effectKinds(effects))
	}
	final, effects := Step(reentered, NewPullRequest(600, PullRequestEvent{Task: "a", PullRequest: pr, Cause: CauseMergeEntry}))
	if a := final.Tasks[0]; !onMain(a) || a.Pass != start.Tasks[0].Pass+1 || !implements(a) || !isDone(a) {
		t.Fatalf("final state does not refute no-back composition: task %+v, effects %v", a, effectKinds(effects))
	}
}

// heldPullRequest is task a's pull request #42, open at head on the issue's own branch, whose
// working copy is the issue's.
func heldPullRequest(head string) PullRequest {
	return PullRequest{State: PullRequestOpen, Head: head, Repo: "acme/widgets", Number: 42, Branch: "legion/LEG-7",
		WorkingCopy: `"$LEGION_WORKSPACE"`}
}

// heldAt is task a at its implementing step, its pull request open at head, its implementer's step
// worked under the implementer's own claim.
func heldAt(head string) State {
	return with(atImplementing(heldPullRequest(head)), func(s *State) { s.Implementer = cImplementer })
}

// held is heldAt h1 once the implementer's completion at h2, which the route applied with GitHub
// unread, was taken at 200 and held.
func held() State {
	return with(heldAt("h1"), func(s *State) {
		s.Applied = []Applied{{Key: "implementer", Report: implBody}}
		s.Rows = append(s.Rows, implementerRow(200))
		s.MovedAt = 200
		s.LastEffect = 1
	})
}

// toldAt is the notice to the owner that the completion at h2 waits on the pull request, which stands
// open at head.
func toldAt(id core.EffectID, head string) Effect {
	return Effect{ID: id, Kind: EffectNotice, Notice: Notice{To: owner, Kind: "pull-request-missing", Task: "a", Place: 2, Why: "LEG-7's implementer completed at h2, and its pull request #42 on acme/widgets legion/LEG-7 is open at " + head +
		" as the daemon records it, so LEG-7 stays in implementing: the daemon moves it on only on a pull request at the commit the completion reports. " +
		"Tell its implementer (envoy_publish to `notifications.role.LEG-7/implementer`): if " + head + " holds h2, to stand on it (`jj -R \"$LEGION_WORKSPACE\" git fetch`, then `jj -R \"$LEGION_WORKSPACE\" new legion/LEG-7@origin`), and complete again with a report whose `head` is " + head + "; " +
		"if h2 is newer, GitHub did not move the pull request onto the push, so to carry it with an empty commit of its own (`jj -R \"$LEGION_WORKSPACE\" new --no-edit --insert-after @- -m 'LEG-7: carry the pull request to the pushed commit'`), push it, and complete there with a report whose `head` is that new `@-`. " +
		"The daemon moves LEG-7 to the next step of its task once the pull request's head is the commit its completion reports. " +
		"When the work should not go on, decide LEG-7's phase as for a pull request closed without merging."}}
}

// pullRequestAt is a pull request event of task a's pr. Whether pr is the task's own pull request is
// the core's judgement, from the State it applies to (State.OwnsPullRequest).
func pullRequestAt(at core.Time, pr PullRequest, tells bool) Event {
	return NewPullRequest(at, PullRequestEvent{Task: "a", PullRequest: pr, Tells: tells})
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
	stacked := heldPullRequest("h2")
	stacked.State, stacked.MergedIntoIssueBase = PullRequestMerged, true
	lingering := with(held(), func(s *State) { s.Lingers = true })
	pastImplementing := with(atTesting(), func(s *State) {
		s.Implementer = cImplementer
		s.PullRequest = heldPullRequest("h1")
	})
	// checkerCompleted is task a at implementing on a step the keyed agent checker started and
	// completed at h2, its implementer's step now worked under the implementer's own claim.
	checkerCompleted := with(heldAt("h1"), func(s *State) {
		s.Tasks[0].Line[1].Claim = cChecker
		s.Runs[1].Claim = cChecker
		s.Rows = append(s.Rows, Row{Task: "a", Place: 2, Role: Implementer, Claim: cChecker, Commit: "h2", Summary: "implemented",
			Record: "rec-impl", Version: 1, Report: implBody, Session: "s-checker", Completed: 200})
	})

	return []sequence{
		{
			name: "a completion GitHub could not be read for, at another head than the record's, is held and told; each pull request event at another head tells it again, and the one at its commit moves the task on",
			control: "GitHubUnread is not read, so the completion moves on at the record's other head; the notice names the record's head where the completion's commit stands; " +
				"a pull request event at another head tells nothing; the event leaves the record's pull request as it was; " +
				"the event at the completion's commit moves nothing, leaves MovedAt, carries no report to the next step, tells the owner no phase-finished, or ends no run",
			start: heldAt("h1"),
			steps: []step{
				{NewReport(200, unread(implementerReport())), held(), []Effect{toldAt(1, "h1")}},
				{pullRequestAt(300, heldPullRequest("h3"), true), with(atPullRequest(held(), heldPullRequest("h3")), func(s *State) { s.LastEffect = 2 }),
					[]Effect{toldAt(2, "h3")}},
				{pullRequestAt(400, heldPullRequest("h2"), true), with(atPullRequest(held(), heldPullRequest("h2")), func(s *State) {
					s.MovedAt = 400
					s.Tasks[0].At = 3
					s.Runs = append(s.Runs, run(3, Tester, cTester, 1))
					s.Owed = []Owed{{Effect: 3, Claim: cTester, Task: "a", Place: 3, Role: Tester, Entry: 1}}
					s.LastEffect = 6
				}), []Effect{{ID: 3, Kind: EffectOweTask, Owe: Owe{Claim: cTester, Role: Tester, Task: "a", Place: 3, Phase: Testing, Entry: 1,
					Report: Handoff{Word: "implement", Version: 1, Role: Implementer, Session: "s-impl", Head: "h2", Summary: "implemented", Body: implBody}}},
					openStep(4, "LEG-7/a/3/tester/1", 3), finished(5, "a", 2, Implementer, Implementing, "implemented", ""),
					stepEnd(6, StepRecord{Task: "a", Place: 2, Role: Implementer, Claim: cImplementer, Entry: 1, Result: ResultPassed,
						Record: "rec-impl", Commit: "h2"})}},
			},
		},
		{
			name:    "a pull request event that does not tell, such as a synchronize that moved no head, tells a held completion nothing again",
			control: "Tells is not read, so a head already told is told again",
			start:   held(),
			steps: []step{
				{pullRequestAt(300, heldPullRequest("h1"), false), held(), nil},
			},
		},
		{
			name:    "a pull request event of a pull request that is not the task's own moves nothing and changes nothing",
			control: "the core does not compare the event's pull request with the one State holds, so another pull request at the completion's commit moves the task on",
			start:   held(),
			steps: []step{
				{pullRequestAt(300, another, true), held(), nil},
			},
		},
		{
			name:    "a pull request event of the same number in another repository is not the task's own and changes nothing",
			control: "the core compares the event's pull request with State's by number alone, so a pull request of another repository at the completion's commit moves the task on",
			start:   held(),
			steps: []step{
				{pullRequestAt(300, otherRepository, true), held(), nil},
			},
		},
		{
			name:    "a pull request event where State holds no pull request is no task's own and changes nothing",
			control: "the core takes a pull request event as the task's own where State holds none, so it moves the task on at the completion's commit",
			start:   noneRecorded,
			steps: []step{
				{pullRequestAt(300, heldPullRequest("h2"), true), noneRecorded, nil},
			},
		},
		{
			name:    "a pull request event before the implementer completed moves nothing and tells nothing",
			control: "the test of the implementer's completion removed, so the event tells of a completion no row holds",
			start:   heldAt("h1"),
			steps: []step{
				{pullRequestAt(300, heldPullRequest("h3"), true), heldAt("h3"), nil},
			},
		},
		{
			name:    "a pull request event at the implementer's commit moves nothing for a task that stands past implementing",
			control: "the test of where the task stands removed, so the event moves a task at testing on",
			start:   pastImplementing,
			steps: []step{
				{pullRequestAt(300, heldPullRequest("h2"), true), atPullRequest(pastImplementing, heldPullRequest("h2")), nil},
			},
		},
		{
			name:    "a lingering tree's held completion stays held at its commit, and a pull request at another head is still told",
			control: "the move on a pull request event does not read Lingers; and the notice of another head reads it",
			start:   lingering,
			steps: []step{
				{pullRequestAt(300, heldPullRequest("h2"), true), atPullRequest(lingering, heldPullRequest("h2")), nil},
				{pullRequestAt(400, heldPullRequest("h3"), true), with(atPullRequest(lingering, heldPullRequest("h3")), func(s *State) { s.LastEffect = 2 }),
					[]Effect{toldAt(2, "h3")}},
			},
		},
		{
			name:    "the notice of a held completion names the topic of the claim the implementer's step works under, not the step's start claim",
			control: "the notice names the claim the step's start ran under",
			start:   checkerCompleted,
			steps: []step{
				{pullRequestAt(300, heldPullRequest("h3"), true), with(atPullRequest(checkerCompleted, heldPullRequest("h3")), func(s *State) { s.LastEffect = 1 }),
					[]Effect{toldAt(1, "h3")}},
			},
		},
		{
			// A pull request closed without merging ends the hold, at the completion's commit too, as
			// the close's refusal (TestACloseEndsAHeldCompletion, closed at h2); while the tree lingers
			// it ends nothing, and the close at the completion's commit moves nothing either.
			name:    "a pull request closed at the completion's commit moves nothing and ends nothing while the tree lingers",
			control: "the end of a hold does not read Lingers; or the move on a pull request event does not ask whether the pull request lets an implementation move",
			start:   lingering,
			steps: []step{
				{pullRequestAt(300, closedAtCommit, true), atPullRequest(lingering, closedAtCommit), nil},
			},
		},
		{
			// A pull request merged, into any branch, holds no completion; at its merged head the
			// completion applies.
			name:    "the implementer's completion at the head of a pull request merged into another issue's branch moves on to testing",
			control: "a merge into another issue's branch holds the completion forever; or the completion is refused",
			start:   atPullRequest(heldAt("h2"), stacked),
			steps: []step{
				{NewReport(200, implementerReport()), with(atPullRequest(heldAt("h2"), stacked), func(s *State) {
					s.Applied = []Applied{{Key: "implementer", Report: implBody}}
					s.Rows = append(s.Rows, implementerRow(200))
					s.MovedAt = 200
					s.Tasks[0].At = 3
					s.Runs = append(s.Runs, run(3, Tester, cTester, 1))
					s.Owed = []Owed{{Effect: 1, Claim: cTester, Task: "a", Place: 3, Role: Tester, Entry: 1}}
					s.LastEffect = 4
				}), []Effect{{ID: 1, Kind: EffectOweTask, Owe: Owe{Claim: cTester, Role: Tester, Task: "a", Place: 3, Phase: Testing, Entry: 1,
					Report: Handoff{Word: "implement", Version: 1, Role: Implementer, Session: "s-impl", Head: "h2", Summary: "implemented", Body: implBody}}},
					openStep(2, "LEG-7/a/3/tester/1", 1), finished(3, "a", 2, Implementer, Implementing, "implemented", ""),
					stepEnd(4, StepRecord{Task: "a", Place: 2, Role: Implementer, Claim: cImplementer, Entry: 1, Result: ResultPassed,
						Record: "rec-impl", Commit: "h2"})}},
			},
		},
	}
}
