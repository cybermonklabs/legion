package workflow

import (
	"reflect"
	"slices"
	"testing"
)

func takeOwnImplStep(claim string) LineStep {
	return LineStep{Phase: Implementing, Role: Implementer, Claim: claim, Implements: true, Type: TypeImplementation}
}

func takeOwnState(xPull, mPull string) State {
	return State{Issue: "LEG-7", Tree: "LEG-1", Generation: 3, Owner: "LEG-1/architect", Attests: true, MovedAt: 100,
		PullRequest: PullRequest{State: xPull, Head: "x1", Repo: "o/r", Number: 31, Task: "x"},
		Tasks: []Task{
			{ID: "x", Line: []LineStep{takeOwnImplStep("LEG-7/impl-x")}, At: 1, State: TaskRunning,
				PassedHead: "x1", JoinedHead: "x1", JoinedInputs: []Input{{Key: "head:x", Head: "x1"}}, ReadComparedKnown: true,
				PullState: xPull, PullHead: "x1", PullRepo: "o/r", PullNumber: 31},
			{ID: "m", Line: []LineStep{takeOwnImplStep("LEG-7/impl-m"), {Phase: Merging, Role: Merger, Claim: "LEG-7/merger"}},
				At: 1, State: TaskRunning, Wait: WaitAttestation, Needs: []string{"x"}, PassedHead: "m1", JoinedHead: "m1",
				JoinedInputs: []Input{{Key: "head:m", Head: "m1"}, {Key: "x", Head: "x1"}}, JoinAttempt: 1,
				ReadCompared: []Input{{Key: "x", Head: "x1"}}, ReadComparedKnown: true,
				PullState: mPull, PullHead: "m1", PullRepo: "o/r", PullNumber: 32},
		},
		Runs: []Run{{Task: "x", Place: 1, Role: Implementer, Claim: "LEG-7/impl-x", Entry: 1, Given: true},
			{Task: "m", Place: 1, Role: Implementer, Claim: "LEG-7/impl-m", Entry: 1, Given: true}},
		Rows: []Row{{Task: "m", Place: 1, Role: Implementer, Claim: "LEG-7/impl-m", Commit: "m1", Completed: 90,
			Record: "rec-m", Version: 1}},
	}
}

var takeOwnReport = Report{Key: "impl-x", Claim: "LEG-7/impl-x", Role: Implementer, Task: "x", Generation: 3, Serving: 3,
	Entry: 1, Commit: "x1", Body: "{}", Record: "rec-x", Version: 1, Session: "s-x"}

func TestTakeMergeReadsTheMovingTasksOwnPullRequest(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name         string
		xPull, mPull string
		want         TaskState
		take         *PullRequestKey
	}{
		{name: "event_pull_request_merged_own_open", xPull: PullRequestMerged, mPull: PullRequestOpen, want: TaskRunning},
		{name: "own_pull_request_merged_event_open", xPull: PullRequestOpen, mPull: PullRequestMerged, want: TaskVerifying,
			take: &PullRequestKey{Repo: "o/r", Number: 32}},
		{name: "both_open", xPull: PullRequestOpen, mPull: PullRequestOpen, want: TaskRunning},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, effects := Step(takeOwnState(c.xPull, c.mPull), NewReport(200, takeOwnReport))
			if x := taskIn(t, got, "x"); x.State != TaskDone {
				t.Fatalf("x after its implementer's completion is %s, want done", x.State)
			}
			m := taskIn(t, got, "m")
			if m.State != c.want || m.At != 2 {
				t.Errorf("m after x's completion is %s at %d, want %s at 2", m.State, m.At, c.want)
			}
			var takes []PullRequestKey
			owed := false
			for _, e := range effects {
				switch {
				case e.Kind == EffectTakeMerge:
					if e.Step.Task != "m" || e.Step.Place != 2 || e.Step.Role != Merger {
						t.Errorf("take_merge names %s at %d to %s, want m at 2 to the merger", e.Step.Task, e.Step.Place, e.Step.Role)
					}
					takes = append(takes, e.Merge)
				case e.Kind == EffectOweTask && e.Owe.Task == "m" && e.Owe.Role == Merger:
					owed = true
				}
			}
			if c.take == nil {
				if len(takes) != 0 || !owed {
					t.Errorf("the step took %v and owed m's merger %v, want no take and m's merger owed", takes, owed)
				}
				return
			}
			if !reflect.DeepEqual(takes, []PullRequestKey{*c.take}) || owed {
				t.Errorf("the step took %v and owed m's merger %v, want the take of %v alone", takes, owed, *c.take)
			}
		})
	}
}

func TestSeparateMergeReleasesOnlyItsDependent(t *testing.T) {
	t.Parallel()
	s := mergedAtRetro()
	s.Tasks[0].PassedHead = "h2"
	s.Tasks[0].PullState = PullRequestOpen
	s.PullRequest.State = PullRequestOpen
	for _, pair := range [][2]string{{"b", "a"}, {"c", "other"}} {
		s.Tasks = append(s.Tasks, Task{ID: pair[0], State: TaskRunning, At: 1, Wait: WaitJoin, Needs: []string{pair[1]},
			Line: []LineStep{{Phase: StepPhase, Role: "custom-check", Claim: "LEG-7/check-" + pair[0]}}})
	}
	s.Tasks = append(s.Tasks, Task{ID: "other", State: TaskRunning, At: 1, PassedHead: "other-head",
		Line: []LineStep{takeOwnImplStep("LEG-7/impl-other"), {Phase: Merging, Role: Merger, Claim: cMerger}}})
	s, effects := Step(s, NewSettle(200))
	if slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectStartCarriedTask }) {
		t.Fatalf("work started before the required merge: %v", kindsOf(effects))
	}
	s.Tasks[0].PullState = PullRequestMerged
	s.PullRequest.State = PullRequestMerged
	s.CloseHeld = true
	s, effects = Step(s, NewReport(300, retroReport(4, "fit")))
	if a := taskIn(t, s, "a"); a.State != TaskDone || a.At != 6 {
		t.Fatalf("after its own merge, a = %s at %d; want only a settled at its merge", a.State, a.At)
	}
	if other := taskIn(t, s, "other"); other.State != TaskRunning || other.At != 1 {
		t.Fatalf("the unrelated task moved: %+v", other)
	}
	var takes []PullRequestKey
	for _, effect := range effects {
		if effect.Kind == EffectTakeMerge && effect.Step.Task == "a" && effect.MergeEarly {
			takes = append(takes, effect.Merge)
		}
	}
	if !slices.Equal(takes, []PullRequestKey{{Repo: "acme/widgets", Number: 12}}) {
		t.Fatalf("a took %v, want exactly its own pull request", takes)
	}
	_, settled := Step(s, NewSettle(400))
	var starts []string
	for _, batch := range [][]Effect{effects, settled} {
		for _, effect := range batch {
			if effect.Kind == EffectStartCarriedTask {
				starts = append(starts, effect.CarriedTask)
			}
		}
	}
	if !slices.Equal(starts, []string{"b"}) {
		t.Fatalf("the merge started %v, want only b", starts)
	}
}

func TestSeparateMergeDoesNotWaitForUnrelatedWork(t *testing.T) {
	t.Parallel()
	for _, state := range []string{PullRequestOpen, PullRequestMerged} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			s := takeOwnState(state, PullRequestOpen)
			s.Tasks[0].Line = append(s.Tasks[0].Line, LineStep{Phase: Merging, Role: Merger, Claim: cMerger})
			s.Tasks[1].Wait, s.Tasks[1].Needs = "", nil
			got, effects := Step(s, NewReport(200, takeOwnReport))
			x := taskIn(t, got, "x")
			if x.At != 2 || x.Wait != "" || (x.State == TaskDone) != (state == PullRequestMerged) {
				t.Fatalf("x = %s at %d waiting %q after its last step (pull %s); effects %v", x.State, x.At, x.Wait, state, kindsOf(effects))
			}
		})
	}
}

func TestSeparateMergeCanVerifyAfterTheLastNonMergingTask(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{false, true} {
		name := "ready to verify"
		if held {
			name = "existing close hold"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := takeOwnState(PullRequestOpen, PullRequestMerged)
			s.Attests, s.CloseHeld = false, held
			s.Tasks[1].At, s.Tasks[1].State, s.Tasks[1].Wait = 2, TaskDone, ""
			got, effects := Step(s, NewReport(200, takeOwnReport))
			if x := taskIn(t, got, "x"); x.State != TaskDone {
				t.Fatalf("the last task has not finished: %+v", x)
			}
			verify := func(s State) bool { return taskIn(t, s, "m").State == TaskVerifying }
			enters := func(e Effect) bool { return e.Kind == EffectEnterVerifying && e.Step.Task == "m" }
			if verify(got) == held || slices.ContainsFunc(effects, enters) == held {
				t.Fatalf("verification started = %v, close held = %v; effects %v", verify(got), held, kindsOf(effects))
			}
			got.CloseHeld = false
			after, effects := Step(got, NewSettle(250))
			if verify(after) != verify(got) || slices.ContainsFunc(effects, enters) {
				t.Fatalf("ordinary settle retried the merge without a pull request decision: %v", kindsOf(effects))
			}
			m := taskIn(t, got, "m")
			pr := PullRequest{Repo: m.PullRepo, Number: m.PullNumber, Head: m.PullHead, State: PullRequestMerged, MergedIntoDefault: true}
			after.PullRequest = pr
			after, effects = Step(after, NewPullRequest(300, PullRequestEvent{Task: "m", PullRequest: pr}))
			if !verify(after) || slices.ContainsFunc(effects, enters) != held ||
				slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectTakeMerge }) {
				t.Fatalf("verification after the hold cleared = %v; effects %v", verify(after), kindsOf(effects))
			}
			if _, effects := Step(after, NewSettle(400)); slices.ContainsFunc(effects, enters) {
				t.Fatalf("another settle started verification again: %v", kindsOf(effects))
			}
		})
	}
}

func TestSeparateMergeSharedMergerReportsItsOwnRun(t *testing.T) {
	t.Parallel()
	s := takeOwnState(PullRequestOpen, PullRequestOpen)
	s.Attests = false
	s.Tasks[0].Line = append(s.Tasks[0].Line, LineStep{Phase: Merging, Role: Merger, Claim: cMerger})
	s.Tasks[0].At = 2
	s.Tasks[1].Wait, s.Tasks[1].Needs = "", nil
	s.Runs = append(s.Runs, Run{Task: "x", Place: 2, Role: Merger, Claim: cMerger, Entry: 1, Given: true})
	s.PullRequest = PullRequest{Task: "m", State: PullRequestOpen, Head: "m1", Repo: "o/r", Number: 32}
	m := Report{Key: "impl-m", Claim: "LEG-7/impl-m", Role: Implementer, Task: "m", Generation: 3, Serving: 3,
		Entry: 1, Commit: "m1", Body: "{}", Record: "rec-m", Version: 1, Session: "s-m"}
	s, effects := Step(s, NewReport(200, m))
	owesM := func(effects []Effect) bool {
		return slices.ContainsFunc(effects, func(e Effect) bool {
			return e.Kind == EffectOweTask && e.Owe.Task == "m" && e.Owe.Role == Merger
		})
	}
	if pending := taskIn(t, s, "m"); pending.At != 2 || pending.Wait != WaitAgent || owesM(effects) {
		t.Fatalf("m did not wait for x's merger: m = %+v, effects %v", pending, kindsOf(effects))
	}
	unselected := PullRequest{Task: "x", State: PullRequestMerged, Head: "x1", Repo: "o/r", Number: 39, MergedIntoDefault: true}
	wrongRead := s
	wrongRead.PullRequest = unselected
	if _, effects := Step(wrongRead, NewPullRequest(250, PullRequestEvent{Task: "x", PullRequest: unselected})); len(effects) != 0 {
		t.Fatalf("x's merge moved for an unselected pull request: %v", kindsOf(effects))
	}
	xPull := PullRequest{Task: "x", State: PullRequestMerged, Head: "x1", Repo: "o/r", Number: 31, MergedIntoDefault: true}
	s.PullRequest = xPull
	s, effects = Step(s, NewPullRequest(300, PullRequestEvent{Task: "x", PullRequest: xPull}))
	if x := taskIn(t, s, "x"); x.State != TaskDone {
		t.Fatalf("x was not settled by its own merge: %s, effects %v", x.State, kindsOf(effects))
	}
	after, ready := Step(s, NewAgentAvailable(350, 3))
	if !owesM(ready) || taskIn(t, after, "m").Wait != "" {
		t.Fatalf("m's merger did not start after x's take: %v", kindsOf(ready))
	}
	if _, repeat := Step(after, NewAgentAvailable(400, 3)); owesM(repeat) {
		t.Fatalf("a repeat of agent availability started m twice: %v", kindsOf(repeat))
	}
	completion := Report{Key: "merge-x", Claim: cMerger, Role: Merger, Task: "x", Generation: 3, Serving: 3,
		Entry: 1, Commit: "x-merged"}
	wrong := completion
	wrong.Key, wrong.Task = "wrong-merge", "m"
	refused, effects := Step(after, NewReport(600, wrong))
	if !slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectRefuse }) ||
		rowAt(refused.Rows, "m", 2, Merger).Completed != 0 || len(refused.Receipts) != 0 {
		t.Fatalf("m accepted x's merge entry: effects %v", kindsOf(effects))
	}
	mPull := PullRequest{Task: "m", State: PullRequestMerged, Head: "m1", Repo: "o/r", Number: 32, MergedIntoDefault: true}
	after.PullRequest = mPull
	finished, effects := Step(after, NewPullRequest(700, PullRequestEvent{Task: "m", PullRequest: mPull}))
	if taskIn(t, finished, "x").State != TaskDone || taskIn(t, finished, "m").State != TaskVerifying ||
		!slices.ContainsFunc(effects, func(e Effect) bool {
			return e.Kind == EffectTakeMerge && !e.MergeEarly && e.Step.Task == "m" && e.Merge.Number == 32
		}) {
		t.Fatalf("the last merge did not take m into verification: %v", kindsOf(effects))
	}
	finished, effects = Step(finished, NewReport(750, completion))
	if !finished.MergerOwed || !slices.Equal(finished.Receipts, []MergerReceipt{
		{Claim: cMerger, Commit: "x-merged", Generation: 3, Entry: 1},
	}) {
		t.Fatalf("x's late handoff left debt %v and receipts %+v; want only x's receipt, with m still owed; effects %v",
			finished.MergerOwed, finished.Receipts, kindsOf(effects))
	}
	mCompletion := Report{Key: "merge-m", Claim: cMerger, Role: Merger, Task: "m", Generation: 3, Serving: 3,
		Entry: 2, Commit: "m-merged"}
	finished, effects = Step(finished, NewReport(800, mCompletion))
	if finished.MergerOwed || len(finished.Receipts) != 2 {
		t.Fatalf("the second handoff left debt %v and receipts %+v; effects %v", finished.MergerOwed, finished.Receipts, kindsOf(effects))
	}
	completion.Key, completion.Serving, completion.Task, completion.Entry = "retry-x", 0, "", 0
	_, effects = Step(finished, NewReport(900, completion))
	if !slices.ContainsFunc(effects, func(e Effect) bool {
		return e.Kind == EffectRefuse && e.Refuse.Code == "HANDOFF_ALREADY_RECORDED"
	}) {
		t.Fatalf("the late retry did not find x's receipt: %v", kindsOf(effects))
	}
}

func TestSeparateMergeOnlyAttesterCanStartBeforeDelivery(t *testing.T) {
	t.Parallel()
	s := State{Attests: true, Runs: []Run{{Task: "a", Place: 1, Role: Implementer, Claim: "LEG-7/impl-a", Entry: 1, Given: true}}, Tasks: []Task{
		{ID: "a", State: TaskRunning, At: 1, Wait: WaitAttestation, PassedHead: "a1", PullState: PullRequestOpen,
			Line: []LineStep{takeOwnImplStep("LEG-7/impl-a"), {Phase: Merging, Role: Merger, Claim: cMerger}}},
		{ID: "reader", State: TaskRunning, At: 1, Wait: WaitJoin, Needs: []string{"a"},
			Line: []LineStep{{Phase: Testing, Role: Tester, Claim: cTester, Attests: true}}},
		{ID: "user", State: TaskRunning, At: 1, Wait: WaitJoin, Needs: []string{"a"},
			Line: []LineStep{{Phase: StepPhase, Role: "custom-check", Claim: "LEG-7/custom-check"}}},
	}}
	next, effects := Step(s, NewSettle(100))
	var starts []string
	for _, effect := range effects {
		if effect.Kind == EffectStartCarriedTask {
			starts = append(starts, effect.CarriedTask)
		}
	}
	if !slices.Equal(starts, []string{"reader"}) ||
		!slices.Equal(taskIn(t, next, "reader").JoinedInputs, []Input{{Key: "a", Head: "a1"}}) ||
		taskIn(t, next, "user").Wait != WaitJoin {
		t.Fatalf("before a's merge, started %v; want only its attester with a's revision", starts)
	}
}

func TestSeparateMergeReadyTogetherShareClaim(t *testing.T) {
	t.Parallel()
	s := takeOwnState(PullRequestOpen, PullRequestOpen)
	s.Tasks[0].Line = append(s.Tasks[0].Line, LineStep{Phase: Merging, Role: Merger, Claim: cMerger})
	s.Tasks[0].Wait = WaitAttestation
	s.Tasks[1].Needs = nil
	s.Tasks[1].JoinedInputs = []Input{{Key: "head:m", Head: "m1"}}
	s.Tasks[1].ReadCompared = nil
	s.Rows = append(s.Rows, Row{Task: "x", Place: 1, Role: Implementer, Claim: "LEG-7/impl-x", Commit: "x1", Completed: 90,
		Record: "rec-x", Version: 1})
	s.RunningAgentsKnown = true
	next, effects := Step(s, NewSettle(200))
	var started, waited []string
	for _, e := range effects {
		switch {
		case e.Kind == EffectOweTask && e.Owe.Role == Merger:
			started = append(started, e.Owe.Task)
		case e.Kind == EffectAwaitAgent && e.Owe.Role == Merger:
			waited = append(waited, e.Owe.Task)
		}
	}
	if !slices.Equal(started, []string{"x"}) || !slices.Equal(waited, []string{"m"}) ||
		taskIn(t, next, "x").At != 2 || taskIn(t, next, "m").Wait != WaitAgent {
		t.Fatalf("ready together, merger starts %v and waits %v; want one start for x and m waiting", started, waited)
	}
}

func TestSeparateMergeLegacyGateResumesSavedStep(t *testing.T) {
	t.Parallel()
	for _, phase := range []Phase{Merging, Retro} {
		t.Run(string(phase), func(t *testing.T) {
			t.Parallel()
			s := takeOwnState(PullRequestOpen, PullRequestOpen)
			s.Attests = false
			s.PullRequest = PullRequest{Task: "m", State: PullRequestOpen, Repo: "o/r", Number: 32, Head: "m1"}
			s.Tasks[1].Pass = 2
			s.Runs[1].Ended = true
			role := Merger
			if phase == Retro {
				role = Implementer
				s.Tasks[1].Line = append(s.Tasks[1].Line[:1:1],
					LineStep{Phase: Retro, Role: role, Claim: s.Runs[1].Claim}, s.Tasks[1].Line[1])
			}
			held, effects := Step(s, NewSettle(200))
			if m := taskIn(t, held, "m"); m.At != 1 || m.Wait != WaitAttestation || len(effects) != 0 {
				t.Fatalf("an unfinished dependency let m leave its gate: %+v, effects %v", m, effectKindsOf(effects))
			}
			held.Tasks[0].State = TaskDone
			incomplete := held
			incomplete.Rows = nil
			if _, effects := Step(incomplete, NewSettle(300)); len(effects) != 0 {
				t.Fatalf("m left its gate without its saved completion: %v", effectKindsOf(effects))
			}
			next, effects := Step(held, NewSettle(400))
			m := taskIn(t, next, "m")
			var starts []Owe
			for _, effect := range effects {
				switch effect.Kind {
				case EffectOweTask:
					starts = append(starts, effect.Owe)
				case EffectEndStep, EffectReadInputs:
					t.Fatalf("resuming a completed step ran it again: %v", effectKindsOf(effects))
				}
			}
			if m.At != 2 || m.State != TaskRunning || m.Wait != "" || m.Pass != 2 ||
				len(starts) != 1 || starts[0].Task != "m" || starts[0].Role != role || starts[0].Phase != phase ||
				starts[0].Report.Record != "rec-m" || starts[0].Report.Head != "m1" {
				t.Fatalf("legacy cursor = %+v, starts = %+v; want one %s start carrying the saved implementation", m, starts, phase)
			}
			run, _ := entryRun(next.Runs, "m", 1, Implementer)
			if run != s.Runs[1] || rowAt(next.Rows, "m", 1, Implementer).Completed != 90 {
				t.Fatalf("the already completed step changed: run %+v, rows %+v", run, next.Rows)
			}
			if _, effects := Step(next, NewSettle(500)); len(effects) != 0 {
				t.Fatalf("a second settle started m again: %v", effectKindsOf(effects))
			}
		})
	}
}
