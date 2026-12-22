package workflow

import (
	"reflect"
	"slices"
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

// The topic a review-stuck notice names is the one the listener serves a claim on.
func TestTheReviewStuckNoticeNamesTheTopicNotifyServes(t *testing.T) {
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
// loader never read, so the fact falls, and a keeps that its work was on main (WasOnMain). The
// control: the pull request closed without merging ends the hold at h0, the head on main the fact
// was computed at, where it stays and nothing fell.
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
		got, effects := Step(start, pullRequestAt(300, c.pr, true))
		if a := got.Tasks[0]; a.At != 3 || a.PassedHead != c.head || a.PassedHeadOnMain != c.onMain || a.WasOnMain == c.onMain {
			t.Errorf("%s, task a is at %d with passed head %q, PassedHeadOnMain %v and WasOnMain %v; want it at 3, its passed head %s, PassedHeadOnMain %v, WasOnMain %v",
				c.name, a.At, a.PassedHead, a.PassedHeadOnMain, a.WasOnMain, c.head, c.onMain, !c.onMain)
		}
		// The end of the hold as work on main (applyOnMain) carries the implementer's report, its
		// record among it, to the step it moves the task to.
		carried := false
		for _, e := range effects {
			carried = carried || e.Kind == EffectOweTask && e.Owe.Place == 3 && e.Owe.Report.Record == "rec-impl" && e.Owe.Report.Body == implBody
		}
		if !carried {
			t.Errorf("%s, the move to step 3 carries no implementer's report with record rec-impl: %+v", c.name, effects)
		}
	}
}

// A task whose work was on main stays on main, so nothing sends it back (R7). Task a holds its
// completion at h2, and its own pull request #42 merges to main at h1: the hold ends as work on main
// at h1 (applyOnMain), and the task keeps #42's merge as its witness (TakenMerge), the on-main fact
// the record keeps for it and the loader reads back. Where a person had merged its passed head h0 to
// main outside its pull request (PassedHeadOnMain), that fact falls at h1, a head the loader never
// read (TestAHoldEndedOnMainKeepsTheOnMainFactOnlyAtItsHead); without it, as the loader gives every
// task, the witness alone keeps the task on main. On the line [planning, implementing, merging], with
// the run at its place selecting no pull request (DepartingPull known, none), the move into the merge
// takes nothing; the merger's move back to implementing is then refused as a merged change's, leaving
// a at its merge with its count of returns as it was and no implementer owed, and the handed merge
// entry of #42 takes the merge, a done with its count kept. On the default line a moves on to its
// testing step, where its tester's fail is refused as main's and a stays there. These refusals are
// today's rule; the fail-stands change of R7 turns each into a fail that stands in the record and the
// step's report and a defect of the issue that names a, still with no return.
func TestATaskWhoseHoldEndedOnMainNeverReturns(t *testing.T) {
	t.Parallel()
	key := PullRequestKey{Repo: "acme/widgets", Number: 42}
	merged := heldPullRequest("h1")
	merged.State = PullRequestMerged
	for _, ancestry := range []bool{true, false} {
		start := held()
		if ancestry {
			start.Tasks[0].PassedHead, start.Tasks[0].PassedHeadOnMain = "h0", true
		}
		pass := start.Tasks[0].Pass

		atMerge := clone(start)
		atMerge.Tasks[0].Line = append(atMerge.Tasks[0].Line[:2:2], atMerge.Tasks[0].Line[5])
		atMerge.Tasks[0].DepartingPull.Known = true
		middle, _ := Step(atMerge, pullRequestAt(300, merged, true))
		if a := middle.Tasks[0]; a.At != 3 {
			t.Fatalf("ancestry %v: the merge of #42 at h1 left task a at %d, want 3, its merge", ancestry, a.At)
		}
		if a := middle.Tasks[0]; a.Pass != pass || a.PassedHead != "h1" || a.TakenMerge != key || !onMain(a) {
			t.Errorf("ancestry %v: the hold ended on main left task a with pass %d, passed head %q, taken merge %+v, on main %v; want pass %d, passed head h1, #42 taken, on main",
				ancestry, a.Pass, a.PassedHead, a.TakenMerge, onMain(a), pass)
		}
		id := middle.LastEffect + 1
		back, effects := Step(middle, NewBackward(400, Backward{Task: "a", Role: Merger, To: Implementing, ReturnTo: 2, Reason: "redo", By: cMerger}))
		if want := []Effect{refuse(id, 409, "BACKWARD_REFUSED", backwardMergedWords(Merger, issueKey, Implementing))}; !reflect.DeepEqual(effects, want) ||
			!reflect.DeepEqual(back, refused(middle, id)) {
			t.Errorf("ancestry %v: the merger's move back of task a, on main, emitted\n%s\nand left a at %d with pass %d; want only the refusal of a merged change's move back, a at 3 with pass %d",
				ancestry, encoded(effects), back.Tasks[0].At, back.Tasks[0].Pass, pass)
		}
		final, effects := Step(back, NewPullRequest(600, PullRequestEvent{Task: "a", PullRequest: merged, Cause: CauseMergeEntry}))
		if a := final.Tasks[0]; !isDone(a) || a.At != 3 || a.Pass != pass || a.TakenMerge != key {
			t.Errorf("ancestry %v: the handed merge entry of #42 emitted %v and left task a %s at %d with pass %d and taken merge %+v; want it done at 3, pass %d, #42 taken",
				ancestry, effectKinds(effects), a.State, a.At, a.Pass, a.TakenMerge, pass)
		}

		atTest, _ := Step(start, pullRequestAt(300, merged, true))
		if a := atTest.Tasks[0]; a.At != 3 || a.TakenMerge != key || !onMain(a) {
			t.Errorf("ancestry %v: on the default line the merge of #42 at h1 left task a at %d with taken merge %+v, on main %v; want it at 3, testing, #42 taken, on main",
				ancestry, a.At, a.TakenMerge, onMain(a))
		}
		tester, _ := entryRun(atTest.Runs, "a", 3, Tester)
		fails := testerReport(func(r *Report) {
			r.Key, r.Entry, r.Commit, r.Verdict, r.Summary, r.Body = "tester-fail", tester.Entry, "h1", VerdictFail, "tests fail", failBody
		})
		id = atTest.LastEffect + 1
		failed, effects := Step(atTest, NewReport(400, fails))
		if want := []Effect{refuse(id, 409, "FAILED_INPUTS_ON_MAIN", ownOnMainWords("a"))}; !reflect.DeepEqual(effects, want) ||
			!reflect.DeepEqual(failed, refused(atTest, id)) {
			t.Errorf("ancestry %v: the tester's fail of task a, on main, emitted\n%s\nand left a at %d with pass %d; want only the refusal of a failure that is main's, a at 3 with pass %d",
				ancestry, encoded(effects), failed.Tasks[0].At, failed.Tasks[0].Pass, pass)
		}
	}
}

// The record keeps one witness for each task (the carrier's record.KeepTakenMerge fails a second
// one), so a take keeps the witness that the task holds already. Task a's hold ended on main on the
// merge of #42 at h1, so #42 is its witness. At its merge, the handed entry of #43, which a person
// also merged to main, takes the merge of #43: take_merge names #43, a is done, and #42 stays its
// witness.
func TestATakeKeepsTheWitnessOfAHoldEndedOnMain(t *testing.T) {
	t.Parallel()
	merged := heldPullRequest("h1")
	merged.State = PullRequestMerged
	start := held()
	start.Tasks[0].Line = append(start.Tasks[0].Line[:2:2], start.Tasks[0].Line[5])
	start.Tasks[0].DepartingPull.Known = true
	middle, _ := Step(start, pullRequestAt(300, merged, true))
	other := heldPullRequest("h3")
	other.Number, other.State = 43, PullRequestMerged
	final, effects := Step(middle, NewPullRequest(400, PullRequestEvent{Task: "a", PullRequest: other, Cause: CauseMergeEntry}))
	take := slices.IndexFunc(effects, func(f Effect) bool { return f.Kind == EffectTakeMerge })
	if a := final.Tasks[0]; !isDone(a) || take < 0 || effects[take].Merge != (PullRequestKey{Repo: "acme/widgets", Number: 43}) ||
		a.TakenMerge != (PullRequestKey{Repo: "acme/widgets", Number: 42}) {
		t.Errorf("the handed entry of merged #43 emitted %v and left task a %s with taken merge %+v; want #43 taken, a done, #42 kept as its witness",
			effectKinds(effects), final.Tasks[0].State, final.Tasks[0].TakenMerge)
	}
}

// An early merge to main of the task's own pull request puts its work on main too, so the task never
// returns (R7, R12). Task a stands at its testing step and holds no completion, and its own pull
// request #42 merges to main while its branch ranks no merged row. The merge keeps #42 as a's witness
// (TakenMerge), at a direct observation (merge) and at a batch's trigger (merge_batch) alike. So its
// tester's fail is refused as main's, and a stays at testing with its count of returns kept (the
// fail-stands change of R7 turns that refusal into a fail that stands and a defect of the issue). The
// control: a merge into another issue's branch is no merge of a's work, so it keeps no witness, and
// the fail returns a to its implementation step.
func TestAnEarlyOwnMergeToMainKeepsTheTaskOnMain(t *testing.T) {
	t.Parallel()
	key := PullRequestKey{Repo: "acme/widgets", Number: 42}
	start := atPullRequest(atTesting(), heldPullRequest("h2"))
	fails := testerReport(func(r *Report) {
		r.Key, r.Verdict, r.Summary, r.Body = "tester-fail", VerdictFail, "tests fail", failBody
	})
	merged := heldPullRequest("h2")
	merged.State = PullRequestMerged
	for _, cause := range []string{CauseMerge, CauseMergeBatch} {
		next, _ := Step(start, NewPullRequest(300, PullRequestEvent{Task: "a", PullRequest: merged, Cause: cause}))
		if a := next.Tasks[0]; a.At != 3 || a.TakenMerge != key || !onMain(a) {
			t.Errorf("%s: the early merge of #42 to main left task a at %d with taken merge %+v, on main %v; want it at 3, #42 its witness, on main",
				cause, a.At, a.TakenMerge, onMain(a))
		}
		id := next.LastEffect + 1
		failed, effects := Step(next, NewReport(400, fails))
		if want := []Effect{refuse(id, 409, "FAILED_INPUTS_ON_MAIN", ownOnMainWords("a"))}; !reflect.DeepEqual(effects, want) ||
			!reflect.DeepEqual(failed, refused(next, id)) {
			t.Errorf("%s: the tester's fail of task a, on main, emitted\n%s\nand left a at %d with pass %d; want only the refusal of a failure that is main's, a at 3 with pass 0",
				cause, encoded(effects), failed.Tasks[0].At, failed.Tasks[0].Pass)
		}
	}
	stacked := heldPullRequest("h2")
	stacked.State, stacked.MergedIntoIssueBase = PullRequestMerged, true
	next, _ := Step(start, NewPullRequest(300, PullRequestEvent{Task: "a", PullRequest: stacked, Cause: CauseMerge}))
	if a := next.Tasks[0]; a.TakenMerge != (PullRequestKey{}) || onMain(a) {
		t.Errorf("a merge of #42 into another issue's branch left task a with taken merge %+v, on main %v; want no witness, off main", a.TakenMerge, onMain(a))
	}
	if failed, effects := Step(next, NewReport(400, fails)); failed.Tasks[0].At != 2 || failed.Tasks[0].Pass != 1 {
		t.Errorf("after a merge into another issue's branch the tester's fail emitted %v and left a at %d with pass %d; want it returned to 2, pass 1",
			effectKinds(effects), failed.Tasks[0].At, failed.Tasks[0].Pass)
	}
}

// A task whose selected pull request merged to main stays on main while a link holds its issue-final
// take (CloseHeld), so nothing sends it back (R7, R12). The held take keeps that merge as the task's
// witness without taking it, and tells the owner what holds it. Task a's run selected o/r#7, merged
// to main, while its branch ranks the open o/r#8, at both doors of a held take: a standing at its
// merge, whose merge run selected #7, observes the merge; and a at its retro, whose run selected #7,
// moves into its merge on its retro's completion, its merger owed. While the hold stands, the
// merger's move back is refused as a merged change's (the fail-stands change of R7 turns that
// refusal into a fail that stands and a defect of the issue). Once the hold clears, the recheck still
// takes #7 and a enters verifying for the issue: a witness never stands in for the take.
func TestAHeldIssueFinalTakeKeepsItsWitness(t *testing.T) {
	t.Parallel()
	standing := s5MergeStanding()
	standing.Tasks[0].PullNumber, standing.Tasks[0].PullState, standing.Tasks[0].PullHead = 8, PullRequestOpen, "open-head"
	standing.CloseHeld = true
	entering := s5AtRetroForEntry(PullRequest{Repo: "o/r", Number: 8, Task: "a", State: PullRequestOpen, Head: "open-head"},
		MergeEntryPull{Known: true, Key: s5Key7, State: PullRequestMerged})
	entering.CloseHeld = true
	for _, door := range []struct {
		name   string
		start  State
		event  Event
		merger string
	}{
		{"standing", standing, s5MergeFact(CauseMerge, standing.PullRequest), "merge-run"},
		{"entry", entering, NewReport(300, retroReport(3, "review finished")), cMerger},
	} {
		held, effects := Step(door.start, door.event)
		if told := slices.IndexFunc(effects, func(f Effect) bool { return f.Kind == EffectTellCloseHolds }); told < 0 || effects[told].Merge != s5Key7 ||
			slices.Contains(effectKinds(effects), EffectTakeMerge) {
			t.Fatalf("%s: the held merge of o/r#7 emitted %v; want tell_close_holds of o/r#7 and no take", door.name, effectKinds(effects))
		}
		if a := held.Tasks[0]; a.State != TaskRunning || a.At != 6 || a.TakenMerge != s5Key7 || !onMain(a) {
			t.Errorf("%s: the held merge of o/r#7 left task a %s at %d with taken merge %+v, on main %v; want it running at its merge 6, o/r#7 its witness, on main",
				door.name, a.State, a.At, a.TakenMerge, onMain(a))
		}
		id := held.LastEffect + 1
		back, effects := Step(held, NewBackward(400, Backward{Task: "a", Role: Merger, To: Implementing, ReturnTo: 2, Reason: "redo", By: door.merger}))
		if want := []Effect{refuse(id, 409, "BACKWARD_REFUSED", backwardMergedWords(Merger, issueKey, Implementing))}; !reflect.DeepEqual(effects, want) ||
			!reflect.DeepEqual(back, refused(held, id)) {
			t.Errorf("%s: the merger's move back of task a while the hold stands emitted\n%s\nand left a at %d with pass %d; want only the refusal of a merged change's move back, a at 6 with pass 0",
				door.name, encoded(effects), back.Tasks[0].At, back.Tasks[0].Pass)
		}
		cleared := with(back, func(s *State) { s.CloseHeld = false })
		next, effects := Step(cleared, s5MergeFact(CauseMergeRecheck, cleared.PullRequest))
		take := slices.IndexFunc(effects, func(f Effect) bool { return f.Kind == EffectTakeMerge })
		if a := next.Tasks[0]; take < 0 || effects[take].Merge != s5Key7 || a.State != TaskVerifying || a.TakenMerge != s5Key7 {
			t.Errorf("%s: the recheck after the hold cleared emitted %v and left task a %s with taken merge %+v; want the take of o/r#7, a verifying the issue, o/r#7 kept",
				door.name, effectKinds(effects), a.State, a.TakenMerge)
		}
	}
}

// A task whose work was on main never returns (R7), on an attesting plan too. Task a's passed head
// h0 is on main (PassedHeadOnMain: a person merged it outside its own pull request #42), and its held
// implementation at h2 moves to its merge on #42 open at h2, its own-head read valid. On an
// attesting plan the pass records h2 as a's passed head (passAttested), so the fact of h0 falls, as
// it falls at each new head (TestAPassAtANewHeadDropsTheOnMainFact), and #42, open, is no merge, so
// a keeps no TakenMerge; but a's work was on main, so the merger's return of a is refused and a stays
// at its merge with its count of returns kept. Controls: the plan that does not attest, where no
// pass records a head, keeps the fact and refuses the return; and a task whose work was never on
// main returns to its implementation step, Pass+1.
//
// The fault it catches: the return rule reading only today's on-main facts, so the return moves a's
// work that was on main back to its implementation step.
func TestAnOnMainTaskCannotReturnAfterAnAttestedOpenPullPass(t *testing.T) {
	t.Parallel()
	open := heldPullRequest("h2")
	for _, c := range []struct {
		name            string
		attests, onMain bool
	}{
		{name: "attesting, on main", attests: true, onMain: true},
		{name: "not attesting, on main", onMain: true},
		{name: "attesting, never on main", attests: true},
	} {
		start := held()
		start.Attests = c.attests
		a := &start.Tasks[0]
		a.Line = append(a.Line[:2:2], a.Line[5])
		a.AttestationTargets = []string{}
		a.PassedHead, a.PassedHeadOnMain = "h0", c.onMain
		// Give the gate a valid read at the held implementation's head, compared against no inputs.
		a.JoinedHead = open.Head
		a.JoinedInputs = []Input{{Key: "head:a", Head: open.Head}}
		a.ReadComparedKnown = true
		a.PullRepo, a.PullNumber, a.PullState, a.PullHead = open.Repo, open.Number, open.State, open.Head
		a.DepartingPull.Known = true
		withoutAncestry := clone(start)
		withoutAncestry.Tasks[0].PassedHeadOnMain = false
		if ready, _ := MergeGateJudgement(withoutAncestry, a.ID); !ready {
			t.Fatalf("%s: the fixture's recorded own-head read must satisfy the merge gate without ancestry", c.name)
		}
		if onMain(*a) != c.onMain || !implements(*a) {
			t.Fatalf("%s: the fixture must start with an implementing task whose old passed head is on main %t", c.name, c.onMain)
		}

		atMerge, effects := Step(start, pullRequestAt(300, open, true))
		a1 := atMerge.Tasks[0]
		if a1.At != 3 || a1.State != TaskRunning || a1.Wait != "" {
			t.Fatalf("%s: the held pass did not reach its merge: task=%+v effects=%v", c.name, a1, effectKinds(effects))
		}
		if c.attests && (a1.PassedHead != "h2" || a1.PassedHeadOnMain || a1.TakenMerge != (PullRequestKey{})) {
			t.Errorf("%s: the pass at h2 left passed head %q, PassedHeadOnMain %t, TakenMerge %+v; want h2, the fact of h0 dropped, no merge taken",
				c.name, a1.PassedHead, a1.PassedHeadOnMain, a1.TakenMerge)
		}
		back, effects := Step(atMerge, NewBackward(400, Backward{Task: "a", Role: Merger,
			To: Implementing, ReturnTo: 2, By: cMerger, Reason: "redo"}))
		a2, pass := back.Tasks[0], start.Tasks[0].Pass
		if !c.onMain {
			if a2.At != 2 || a2.Pass != pass+1 {
				t.Errorf("%s: the return left a at %d with Pass %d, effects %v; want it returned to 2, Pass %d", c.name, a2.At, a2.Pass, effectKinds(effects), pass+1)
			}
			continue
		}
		if a2.At != 3 || a2.Pass != pass || len(effects) != 1 || effects[0].Kind != EffectRefuse || effects[0].Refuse.Code != "BACKWARD_REFUSED" {
			t.Errorf("%s: the return of a task whose work was on main left a at %d with Pass %d, effects %+v; want it refused (BACKWARD_REFUSED), at 3 with Pass %d",
				c.name, a2.At, a2.Pass, effects, pass)
		}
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

// toldAt is the tell to the claim task a's implementer step works under that its completion at h2
// waits on the pull request, which the record holds open at head. It goes to that worker alone: the
// owner gets no copy and no words to relay.
func toldAt(id core.EffectID, head string, unread bool) Effect {
	why := "pull-request-missing: You completed LEG-7 task a's implementer step at h2. The daemon records pull request #42 on acme/widgets legion/LEG-7 at " +
		head + ". Check the live pull request head on GitHub. If the live head is h2, do not push again. " +
		"Wait for the daemon to record it. If the task remains held after the daemon's read, ask the operator to restart the daemon so it reads the open pull request again. " +
		"If the live head is newer and contains h2, " +
		"fetch (`jj -R \"$LEGION_WORKSPACE\" git fetch`), stand on that head (`jj -R \"$LEGION_WORKSPACE\" new 'exactly(remote_bookmarks(exact:\"legion/LEG-7\", exact:\"origin\"), 1)'`) and complete again at the live head."
	if unread {
		why += " If the live head is older and does not contain h2, stand on the pushed work and carry it with an empty commit " +
			"(`jj -R \"$LEGION_WORKSPACE\" new --no-edit --insert-after @- -m 'LEG-7: carry the pull request to the pushed commit'`). Push that commit and complete again at it."
	}
	why += " On a new completion, set `head` in the implementation report to the new commit. " +
		"If the work should not go on, ask the architect to decide the issue's phase."
	return Effect{ID: id, Kind: EffectTell, Tell: Tell{Claim: cImplementer, Role: Implementer, Task: "a", Why: why}}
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
			name: "a completion GitHub could not be read for, at another head than the record's, is held and told to its worker; each pull request event at another head tells it again, and the one at its commit moves the task on",
			control: "the completion moves on at the record's other head; the tell omits the unread carry advice or names a stored head as live; " +
				"the owner is told instead of the step's worker, or as well; " +
				"a pull request event at another head tells nothing; the event leaves the record's pull request as it was; " +
				"the event at the completion's commit moves nothing, leaves MovedAt, carries no report to the next step, tells the owner no phase-finished, or ends no run",
			start: heldAt("h1"),
			steps: []step{
				{NewReport(200, unread(implementerReport())), held(), []Effect{toldAt(1, "h1", true)}},
				{pullRequestAt(300, heldPullRequest("h3"), true), with(atPullRequest(held(), heldPullRequest("h3")), func(s *State) { s.LastEffect = 2 }),
					[]Effect{toldAt(2, "h3", false)}},
				{pullRequestAt(400, heldPullRequest("h2"), true), with(atPullRequest(held(), heldPullRequest("h2")), func(s *State) {
					s.MovedAt = 400
					s.Tasks[0].At = 3
					s.Runs = append(s.Runs, run(3, Tester, cTester, 1))
					s.Owed = []Owed{{Effect: 3, Claim: cTester, Task: "a", Place: 3, Role: Tester, Entry: 1}}
					s.LastEffect = 6
				}), []Effect{{ID: 3, Kind: EffectOweTask, Owe: Owe{Claim: cTester, Role: Tester, Task: "a", Place: 3, Phase: Testing, Entry: 1,
					Report: Handoff{Word: "implement", Version: 1, Role: Implementer, Session: "s-impl", Head: "h2", Summary: "implemented", Body: implBody,
						Record: "rec-impl"}}},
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
			control: "the move on a pull request event does not read Lingers; and the tell of another head reads it",
			start:   lingering,
			steps: []step{
				{pullRequestAt(300, heldPullRequest("h2"), true), atPullRequest(lingering, heldPullRequest("h2")), nil},
				{pullRequestAt(400, heldPullRequest("h3"), true), with(atPullRequest(lingering, heldPullRequest("h3")), func(s *State) { s.LastEffect = 2 }),
					[]Effect{toldAt(2, "h3", false)}},
			},
		},
		{
			name:    "the tell of a held completion goes to the claim the implementer's step works under, not the step's start claim",
			control: "the tell goes to the claim the step's start ran under",
			start:   checkerCompleted,
			steps: []step{
				{pullRequestAt(300, heldPullRequest("h3"), true), with(atPullRequest(checkerCompleted, heldPullRequest("h3")), func(s *State) { s.LastEffect = 1 }),
					[]Effect{toldAt(1, "h3", false)}},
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
					Report: Handoff{Word: "implement", Version: 1, Role: Implementer, Session: "s-impl", Head: "h2", Summary: "implemented", Body: implBody,
						Record: "rec-impl"}}},
					openStep(2, "LEG-7/a/3/tester/1", 1), finished(3, "a", 2, Implementer, Implementing, "implemented", ""),
					stepEnd(4, StepRecord{Task: "a", Place: 2, Role: Implementer, Claim: cImplementer, Entry: 1, Result: ResultPassed,
						Record: "rec-impl", Commit: "h2"})}},
			},
		},
	}
}
