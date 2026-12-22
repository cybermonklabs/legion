package workflow

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

func rrStep(t *testing.T, s State, e Event) (State, []Effect) {
	t.Helper()
	next, effects := Step(s, e)
	if refused := refusalOf(effects); refused != "" {
		t.Fatalf("event %s was refused: %s", e.Kind, refused)
	}
	return next, effects
}

func rrOwed(effects []Effect, role string, place int64) core.EffectID {
	for _, f := range effects {
		if f.Kind == EffectOweTask && f.Owe.Role == role && f.Owe.Place == place {
			return f.ID
		}
	}
	return 0
}

func rrOwedAt(s State, role string, place int64) []Owed {
	var owed []Owed
	for _, o := range s.Owed {
		if o.Task == "a" && o.Role == role && o.Place == place {
			owed = append(owed, o)
		}
	}
	return owed
}

func rrEndsAt(effects []Effect, place int64) bool {
	return slices.ContainsFunc(effects, func(f Effect) bool {
		return f.Kind == EffectEndStep && f.Step.Place == place && f.Step.Result == ResultPassed
	})
}

func rrSpent(s State, key string) bool {
	return slices.ContainsFunc(s.Applied, func(a Applied) bool { return a.Key == key })
}

func TestANewCommitWhileTheReviewerRerunsOwesTheTesterFirst(t *testing.T) {
	t.Parallel()
	s, effects := rrReviewerAfterHeadMove(t, abAtMerge(abYes("h2")))
	owe := rrOwed(effects, Reviewer, 4)
	if owe == 0 {
		t.Fatalf("the tester's rerun pass owed no reviewer's start at place 4: %v", effectKinds(effects))
	}
	s, _ = rrStep(t, s, NewDelivered(260, owe))
	assertReviewChangesNothing(t, s, abPerson(23, DecisionApproved, "h3"))
	s, effects = rrStep(t, s, abChange(abGitHub("h4"), "synchronize", true))
	if a := s.Tasks[0]; !slices.Equal(a.Reruns, []int64{3, 4}) || rrOwed(effects, Tester, 3) == 0 {
		t.Fatalf("after the reset the reruns are %v and the tester's start at place 3 owed %v; want reruns [3 4] and that start owed: %v",
			a.Reruns, rrOwed(effects, Tester, 3) != 0, effectKinds(effects))
	}
	old := reviewerCompletion(VerdictPass)
	old.Key, old.Entry, old.Commit, old.Body = "reviewer-rerun-old", 2, "h3", `{"head":"h3"}`
	next, effects := Step(s, NewReport(400, old))
	a := next.Tasks[0]
	if !strings.HasPrefix(refusalOf(effects), "HANDOFF_NOT_CURRENT_PHASE: ") || !rrSpent(next, old.Key) ||
		rrEndsAt(effects, 4) || endsFailed(effects) || !reflect.DeepEqual(next.Rows, s.Rows) ||
		!slices.Equal(a.Reruns, []int64{3, 4}) || a.At != 6 || next.PullRequest.Approval != (Approval{}) {
		t.Fatalf("the earlier review report: refused %q, spent %v, effects %v, reruns %v, task at %d, approval %+v; want the displaced completion refused without changing reports or the new reruns",
			refusalOf(effects), rrSpent(next, old.Key), effectKinds(effects), a.Reruns, a.At, next.PullRequest.Approval)
	}
}

func TestANewCommitDuringARerunSupersedesTheRunOfTheOldCommit(t *testing.T) {
	t.Parallel()
	start := abAtMerge(abYes("h2"))
	s, effects := rrStep(t, start, abChange(abGitHub("h3"), "synchronize", true))
	owe := rrOwed(effects, Tester, 3)
	if owe == 0 || s.PullRequest.Approval != (Approval{}) {
		t.Fatalf("the first new commit: approval %+v, effects %v; want approval reset and tester at place 3 owed", s.PullRequest.Approval, effectKinds(effects))
	}
	s, _ = rrStep(t, s, NewDelivered(260, owe))
	assertReviewChangesNothing(t, s, abPerson(23, DecisionApproved, "h3"))
	s, effects = rrStep(t, s, abChange(abGitHub("h4"), "synchronize", true))
	if a := s.Tasks[0]; !slices.Equal(a.Reruns, []int64{3, 4}) || rrOwed(effects, Tester, 3) == 0 {
		t.Fatalf("after the second new commit the reruns are %v and the tester's start at place 3 owed again %v; want reruns [3 4] and that start owed: %v",
			a.Reruns, rrOwed(effects, Tester, 3) != 0, effectKinds(effects))
	}
	old := testerPass()
	old.Key, old.Entry, old.Commit, old.Body = "tester-rerun-h3", 2, "h3", `{"head":"h3","verdict":"pass"}`
	next, effects := Step(s, NewReport(400, old))
	if refusalOf(effects) == "" || rrSpent(next, old.Key) || rrEndsAt(effects, 3) || endsFailed(effects) {
		t.Fatalf("the report of the run that reviewed h3: refused %q, key spent %v, ended %v; want refused, unspent, nothing ended",
			refusalOf(effects), rrSpent(next, old.Key), rrEndsAt(effects, 3) || endsFailed(effects))
	}
}

func TestAMergeOfMainKeepsTheDeliveredReviewRerun(t *testing.T) {
	t.Parallel()
	s, effects := rrReviewerAfterHeadMove(t, abAtMerge(abYes("h2")))
	owe := rrOwed(effects, Reviewer, 4)
	if owe == 0 {
		t.Fatalf("the tester's rerun pass owed no reviewer's start at place 4: %v", effectKinds(effects))
	}
	s, _ = rrStep(t, s, NewDelivered(260, owe))
	assertReviewChangesNothing(t, s, abPerson(23, ReviewDismissed, "h3"))
	s, effects = rrStep(t, s, abChange(abGitHub("h4"), "synchronize", false))
	entry, ok := entryRun(s.Runs, "a", 4, Reviewer)
	if !ok || entry.Entry != 2 || !slices.Equal(s.Tasks[0].Reruns, []int64{4}) || rrOwed(effects, Reviewer, 4) != 0 ||
		slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectMoot }) {
		t.Fatalf("base merge replaced the delivered review rerun: entry=%+v, reruns=%v, effects=%v", entry, s.Tasks[0].Reruns, effectKinds(effects))
	}
	report := reviewerCompletion(VerdictPass)
	report.Key, report.Entry, report.Commit, report.Body = "reviewer-rerun", 2, "h4", `{"head":"h4"}`
	next, effects := rrStep(t, s, NewReport(400, report))
	if !rrSpent(next, report.Key) || !rrEndsAt(effects, 4) || len(next.Tasks[0].Reruns) != 0 || next.PullRequest.Approval != (Approval{Yes: true, Head: "h4"}) {
		t.Fatalf("the preserved rerun did not complete at h4: approval=%+v, reruns=%v, effects=%v", next.PullRequest.Approval, next.Tasks[0].Reruns, effectKinds(effects))
	}
}

func TestReviewRerunTakesTheReadHeadAfterAForwardMergeOfMain(t *testing.T) {
	t.Parallel()
	s, effects := rrReviewerAfterHeadMove(t, abAtMerge(abYes("h2")))
	owe := rrOwed(effects, Reviewer, 4)
	if owe == 0 {
		t.Fatal("new work did not start the review rerun")
	}
	s, _ = rrStep(t, s, NewDelivered(260, owe))
	s.PullRequest.MergeForward = MergeForward{Head: "h3", Base: "main", Role: Merger, Phase: Merging}
	landed := abGitHub("h4")
	landed.MergeForward = s.PullRequest.MergeForward
	landed.MergeForward.Landed = landed.Head
	s, effects = rrStep(t, s, abChange(landed, "synchronize", false))
	original, present := entryRun(s.Runs, "a", 4, Reviewer)
	if !present || original.Entry != 2 || rrOwed(effects, Reviewer, 4) != 0 || s.PullRequest.MergeForward.Landed != "h4" {
		t.Fatalf("the merger-requested forward merge must keep the delivered review entry: run %+v, effects %+v", original, effects)
	}
	task := &s.Tasks[0]
	task.PullHead, task.PullState = "h4", PullRequestOpen
	s.Attests = true
	task.PassedHead, task.JoinedHead = "h3", "h3"
	task.Line[3].Attests = true
	report := reviewerCompletion(VerdictPass)
	report.Key, report.Entry, report.Commit, report.Body = "reviewer-rerun-original", 2, "h3", `{"head":"h3"}`
	report.Read = AttestationRead{Task: "a", Position: 4, Entry: 2, Head: "h3", Inputs: []Input{{Key: "a", Head: "h3"}}}
	merge := Report{Key: "merge-after-rerun", Claim: cMerger, Role: Merger, Task: "a", Generation: 3, Serving: 3, Entry: 1, Commit: "h4", Summary: "ready to merge"}
	assertPassed := func(t *testing.T, next State, effects []Effect) {
		t.Helper()
		evidence, found := evidenceOf(next.Evidence, "a", "a", 4)
		if refusalOf(effects) != "" || !rrSpent(next, report.Key) || !rrEndsAt(effects, 4) ||
			len(next.Tasks[0].Reruns) != 0 || next.PullRequest.Approval != (Approval{Yes: true, Head: "h3"}) ||
			rrOwed(effects, Reviewer, 4) != 0 || !found || evidence.Verdict != VerdictPass || evidence.ReadHead != "h3" {
			t.Fatalf("the original review did not pass across the merger's forward merge: refusal %q, approval %+v, reruns %v, effects %+v",
				refusalOf(effects), next.PullRequest.Approval, next.Tasks[0].Reruns, effectKinds(effects))
		}
		if merged, effects := Step(next, NewReport(402, merge)); refusalOf(effects) != "" || !rrSpent(merged, merge.Key) {
			t.Fatalf("the original review passed but the merger's report still waits: %q", refusalOf(effects))
		}
	}
	for _, tc := range []struct {
		name    string
		forward Forward
		pending bool
		passes  bool
	}{
		{name: "comparison not answered", pending: true},
		{name: "only main merges", forward: Forward{From: "h3", To: "h4", Carries: true}, passes: true},
		{name: "new work", forward: Forward{From: "h3", To: "h4"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := with(s, func(s *State) { s.Tasks[0].Forward = tc.forward })
			next, effects := Step(input, NewReport(400, report))
			if tc.passes {
				assertPassed(t, next, effects)
				return
			}
			wantsRead := slices.ContainsFunc(effects, func(e Effect) bool {
				return e.Kind == EffectReadForward && e.Forward == (ReadForward{Task: "a", From: "h3", To: "h4",
					Rerun: ForwardRerun{Place: 4, Entry: 2, Role: Reviewer, Claim: cReviewer}})
			})
			want := "REVIEW_HEAD_MOVED: "
			if tc.pending {
				want = "REVIEW_HEAD_CHECK_PENDING: "
			}
			kept, found := entryRun(next.Runs, "a", 4, Reviewer)
			if rrSpent(next, report.Key) || !strings.HasPrefix(refusalOf(effects), want) || wantsRead != tc.pending ||
				!slices.Equal(next.Tasks[0].Reruns, []int64{4}) || rrOwed(effects, Reviewer, 4) != 0 ||
				!found || kept.Entry != original.Entry || !kept.Given {
				_, blocked := Step(next, NewReport(401, merge))
				t.Fatalf("the pending review must be refused unspent and keep its original entry: refusal %q, spent %t, read %t, run %+v, merger %q",
					refusalOf(effects), rrSpent(next, report.Key), wantsRead, kept, refusalOf(blocked))
			}
			if _, blocked := Step(next, NewReport(401, merge)); !strings.HasPrefix(refusalOf(blocked), "STALE_STEPS_PENDING: ") {
				t.Fatalf("the merger should wait for the outstanding review: %q", refusalOf(blocked))
			}
			if tc.pending {
				// Apply the worker's comparison to the record and resend the same report.
				// A spent refusal would make this retry inert and leave the merger waiting.
				next.Tasks[0].Forward = Forward{From: "h3", To: "h4", Carries: true}
				retried, effects := Step(next, NewReport(402, report))
				assertPassed(t, retried, effects)
			}
		})
	}
}

func TestTesterRerunKeepsItsReadAfterTheMergersForwardMerge(t *testing.T) {
	t.Parallel()
	s, effects := rrStep(t, abAtMerge(abYes("h2")), abChange(abGitHub("h3"), "synchronize", true))
	owe := rrOwed(effects, Tester, 3)
	if owe == 0 {
		t.Fatal("new work did not start the tester rerun")
	}
	s, _ = rrStep(t, s, NewDelivered(260, owe))
	landed := abGitHub("h4")
	landed.MergeForward = MergeForward{Head: "h3", Landed: "h4", Base: "main", Role: Merger, Phase: Merging}
	s, _ = rrStep(t, s, abChange(landed, "synchronize", false))
	s.Tasks[0].PullHead, s.Tasks[0].PullState = "h4", PullRequestOpen
	report := testerPass()
	report.Key, report.Entry, report.Commit, report.Body = "tester-rerun-original", 2, "h3", `{"head":"h3"}`
	waiter := ForwardRerun{Place: 3, Entry: 2, Role: Tester, Claim: cTester}
	read := ReadForward{Task: "a", From: "h3", To: "h4", Rerun: waiter}
	pending, effects := Step(s, NewReport(400, report))
	asked := slices.ContainsFunc(effects, func(e Effect) bool {
		return e.Kind == EffectReadForward && e.Forward == read
	})
	if rrSpent(pending, report.Key) || !asked || refusalOf(effects) == "" || rrOwed(effects, Tester, 3) != 0 {
		t.Fatalf("the tester's report should wait unspent for the comparison without reopening the run: refusal %q, spent %t, effects %v",
			refusalOf(effects), rrSpent(pending, report.Key), effectKinds(effects))
	}
	pending.OpenRuns = []OpenRun{{Generation: pending.Generation, Task: "a", Place: 3, Role: Tester, Claim: cTester, Entry: 2}}
	answer := Event{Kind: EventForwardAnswered, At: 401, ForwardAnswer: read}
	newWork := with(pending, func(s *State) { s.Tasks[0].Forward = Forward{From: "h3", To: "h4"} })
	replaced, changes := Step(newWork, answer)
	if rrOwed(changes, Tester, 3) == 0 || replaced.Tasks[0].At != pending.Tasks[0].At ||
		!slices.Equal(replaced.Tasks[0].Reruns, []int64{3, 4}) {
		t.Fatalf("a non-carry answer must restart the tester without moving the task past its merge: task %+v, effects %v",
			replaced.Tasks[0], effectKinds(changes))
	}
	pending.Tasks[0].Forward = Forward{From: "h3", To: "h4", Carries: true}
	woken, notices := Step(pending, answer)
	if !slices.ContainsFunc(notices, func(e Effect) bool {
		return e.Kind == EffectTell && e.Tell.Claim == cTester && e.Tell.Task == "a"
	}) || rrOwed(notices, Tester, 3) != 0 {
		t.Fatalf("a carry answer must tell only the waiting tester to retry, without reopening the run: %v", notices)
	}
	next, effects := Step(woken, NewReport(402, report))
	if refusalOf(effects) != "" || !rrSpent(next, report.Key) || !rrEndsAt(effects, 3) ||
		rrOwed(effects, Tester, 3) != 0 || !slices.Equal(next.Tasks[0].Reruns, []int64{4}) {
		t.Fatalf("the original tester rerun did not pass after the forward merge: refusal %q, reruns %v, effects %v",
			refusalOf(effects), next.Tasks[0].Reruns, effectKinds(effects))
	}
}

func TestAcceptanceRerunKeepsSignOffAcrossAForwardMergeOfMain(t *testing.T) {
	t.Parallel()
	const owner = "LEG-7/architect"
	s := State{Issue: "LEG-7", Owner: owner, Generation: 3, Tasks: []Task{{
		ID: "a", At: 3, State: TaskRunning, PassedHead: "h3", JoinedHead: "h3", PullHead: "h4",
		PullState: PullRequestOpen, Reruns: []int64{2}, Line: []LineStep{
			{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true},
			{Phase: Accepting, Role: "acceptance", Claim: owner, Owner: true},
			{Phase: Merging, Role: Merger, Claim: cMerger},
		},
	}}}
	e := NewSignOff(400, "a")
	e.SignOffHead = "h3"
	for _, tc := range []struct {
		name    string
		forward Forward
		pending bool
		passes  bool
	}{
		{name: "comparison not answered", pending: true},
		{name: "only main merges", forward: Forward{From: "h3", To: "h4", Carries: true}, passes: true},
		{name: "new work", forward: Forward{From: "h3", To: "h4"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := with(s, func(s *State) { s.Tasks[0].Forward = tc.forward })
			next, effects := Step(input, e)
			if tc.passes {
				refusal, accepted := SignOffJudgement(input, "a", "h3")
				if refusal != nil || accepted != "a" || refusalOf(effects) != "" || len(next.Tasks[0].Reruns) != 0 ||
					next.Tasks[0].At != 3 || !rrEndsAt(effects, 2) {
					t.Fatalf("sign-off of h3 should satisfy the acceptance at h4: preflight %v, accepted %q, effects %v, task %+v",
						refusal, accepted, effects, next.Tasks[0])
				}
				return
			}
			wantsRead := slices.ContainsFunc(effects, func(e Effect) bool {
				return e.Kind == EffectReadForward && e.Forward == (ReadForward{Task: "a", From: "h3", To: "h4"})
			})
			if refusalOf(effects) == "" || wantsRead != tc.pending || !slices.Equal(next.Tasks[0].Reruns, []int64{2}) {
				t.Fatalf("sign-off without proven carry must leave acceptance owed and ask only for an unknown comparison: %v", effects)
			}
		})
	}
}

func TestAGitHubDismissalDoesNotReplaceAnUndeliveredReviewRerun(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{false, true} {
		name := "start owed"
		if held {
			name = "start held for a busy reviewer"
		}
		t.Run(name, func(t *testing.T) {
			start := abAtMerge(abYes("h2"))
			if held {
				start.Tasks = append(start.Tasks, Task{ID: "m", At: 1, State: TaskRunning,
					Line: []LineStep{{Phase: Reviewing, Role: Reviewer, Claim: cReviewer}}})
			}
			s, effects := rrReviewerAfterHeadMove(t, start)
			if held {
				if len(s.AgentWaiters) != 1 || s.AgentWaiters[0].Task != "a" || s.AgentWaiters[0].Place != 4 || s.AgentWaiters[0].Role != Reviewer {
					t.Fatalf("the busy reviewer did not get a held start at place 4: %+v", s.AgentWaiters)
				}
			} else if rrOwed(effects, Reviewer, 4) == 0 || len(rrOwedAt(s, Reviewer, 4)) != 1 {
				t.Fatalf("the tester's rerun did not owe the reviewer one start at place 4: %v", effectKinds(effects))
			}
			assertReviewChangesNothing(t, s, abPerson(23, DecisionApproved, "h3"))
			assertReviewChangesNothing(t, s, abPerson(23, ReviewDismissed, "h3"))
		})
	}
}

func TestANewCommitReplacesTheOwedTestingRerun(t *testing.T) {
	t.Parallel()
	s, effects := rrStep(t, abAtMerge(abYes("h2")), abChange(abGitHub("h3"), "synchronize", true))
	old := rrOwed(effects, Tester, 3)
	if old == 0 {
		t.Fatalf("the first ordinary push owed no tester at place 3: %v", effectKinds(effects))
	}
	s, effects = rrStep(t, s, abChange(abGitHub("h4"), "synchronize", true))
	owes := rrOwedAt(s, Tester, 3)
	withdrawn := slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectMoot && e.Moot.Episode == int64(old) })
	if !withdrawn || !slices.Equal(s.Tasks[0].Reruns, []int64{3, 4}) || len(owes) != 1 || owes[0].Effect == old ||
		rrOwed(effects, Tester, 3) == 0 || rrEndsAt(effects, 3) || endsFailed(effects) {
		t.Fatalf("after the second ordinary push: reruns=%v, tester starts=%+v, effects=%v; want the old start withdrawn and one new start owed",
			s.Tasks[0].Reruns, owes, effectKinds(effects))
	}
}

func rrBusyTesterAtMerge() State {
	return with(abAtMerge(abYes("h2")), func(s *State) {
		s.Tasks = append(s.Tasks, Task{ID: "m", At: 1, State: TaskRunning, Line: []LineStep{{Phase: Testing, Role: Tester, Claim: cTester}}})
	})
}

func TestANewCommitReplacesTheHeldTestingRerun(t *testing.T) {
	t.Parallel()
	s, effects := rrStep(t, rrBusyTesterAtMerge(), abChange(abGitHub("h3"), "synchronize", true))
	if len(s.AgentWaiters) != 1 || s.AgentWaiters[0].Task != "a" || s.AgentWaiters[0].Place != 3 {
		t.Fatalf("the first ordinary push did not hold the tester's busy claim: waits=%+v, effects=%v", s.AgentWaiters, effectKinds(effects))
	}
	old := s.AgentWaiters[0].Episode
	s, effects = rrStep(t, s, abChange(abGitHub("h4"), "synchronize", true))
	if !slices.Equal(s.Tasks[0].Reruns, []int64{3, 4}) || len(s.AgentWaiters) != 1 || s.AgentWaiters[0].Task != "a" ||
		s.AgentWaiters[0].Place != 3 || s.AgentWaiters[0].Episode == old || len(rrOwedAt(s, Tester, 3)) != 0 {
		t.Fatalf("after the second ordinary push: reruns=%v, waits=%+v, effects=%v; want exactly one new held tester start",
			s.Tasks[0].Reruns, s.AgentWaiters, effectKinds(effects))
	}
}

// rrHoldAndRelease holds task a (the engine's holdTask), steps the settle and the agent_available
// of the generation that the hold's fact settles with, releases it (the engine's releaseTask) with
// free applied, and steps the settle and the agent_available of the release's fact. It answers the
// state and every effect of the four events.
func rrHoldAndRelease(t *testing.T, s State, free func(*State)) (State, []Effect) {
	t.Helper()
	var all []Effect
	apply := func(e Event) {
		var effects []Effect
		s, effects = rrStep(t, s, e)
		all = append(all, effects...)
	}
	s = with(s, func(s *State) { s.Tasks[0].State = TaskHeld })
	apply(NewSettle(300))
	apply(NewAgentAvailable(310, s.Generation))
	s = with(s, func(s *State) {
		s.Tasks[0].State = TaskRunning
		free(s)
	})
	apply(NewSettle(320))
	apply(NewAgentAvailable(330, s.Generation))
	return s, all
}

// A hold of a task at its merge keeps its first rerun's start held for a busy agent, as it keeps a
// step's (final review of #11469 at 08819779, M4): task a at its merge owes the tester's step again
// after a new commit, and the tester's start waits for its agent, busy with task m. The hold's settle
// hands on the agents (agent_available with no work point), which withdrew that held start as
// superseded (rerunWaits read only a running task), and after the release nothing started the tester
// again: the release restarts the merge's role alone, and the settle read the tester's run before
// the merge as one that starts the rerun (rerunStarted), so the merger held for good. Now the held
// start outlives the hold, starts nothing while the task is held (agentWaitReady), and starts the
// tester at place 3 once the task runs again and its agent is free.
//
// The controls: a step's own held start (task a at its review step waiting for the reviewer's agent)
// through the same hold and release, which starts it; and a rerun whose start was delivered and
// whose run is open: the hold ends no run of a stale step that runs again at the merge (runOver),
// so the release owes no second start, and the run carries on.
func TestARerunsHeldStartOutlivesAHoldOfItsTaskAtItsMerge(t *testing.T) {
	t.Parallel()
	freeM := func(s *State) { s.Tasks[1].State = TaskDone }
	headMove := abChange(abGitHub("h3"), "synchronize", true)
	headMove.At = 200
	t.Run("the first rerun's start held for its busy agent", func(t *testing.T) {
		t.Parallel()
		start := with(abAtMerge(abYes("h2")), func(s *State) {
			s.Tasks = append(s.Tasks, Task{ID: "m", At: 1, State: TaskRunning, Line: []LineStep{{Phase: Testing, Role: Tester, Claim: cTester}}})
		})
		s, effects := rrStep(t, start, headMove)
		if !slices.ContainsFunc(s.AgentWaiters, func(w AgentWaiter) bool { return w.Task == "a" && w.Place == 3 }) || !slices.Equal(s.Tasks[0].Reruns, []int64{3, 4}) {
			t.Fatalf("the head move did not hold the tester's start at place 3 for its busy agent (reruns %v): %v", s.Tasks[0].Reruns, effectKinds(effects))
		}
		s, effects = rrHoldAndRelease(t, s, freeM)
		if rrOwed(effects, Tester, 3) == 0 || !slices.Equal(s.Tasks[0].Reruns, []int64{3, 4}) {
			t.Fatalf("after the hold and the release the tester's start at place 3 owed %v, reruns %v; want it started with reruns [3 4]: %v",
				rrOwed(effects, Tester, 3) != 0, s.Tasks[0].Reruns, effectKinds(effects))
		}
	})
	t.Run("control: a step's own held start", func(t *testing.T) {
		t.Parallel()
		_, effects := rrHoldAndRelease(t, waitsForReviewer(busyReviewer("")), freeM)
		if rrOwed(effects, Reviewer, 4) == 0 {
			t.Fatalf("after the hold and the release the reviewer's held start at place 4 was not started: %v", effectKinds(effects))
		}
	})
	t.Run("control: a delivered rerun's open run", func(t *testing.T) {
		t.Parallel()
		s, effects := rrStep(t, abAtMerge(abYes("h2")), headMove)
		owe := rrOwed(effects, Tester, 3)
		if owe == 0 {
			t.Fatalf("the head move owed no tester's start at place 3: %v", effectKinds(effects))
		}
		s, _ = rrStep(t, s, NewDelivered(210, owe))
		s.OpenRuns = []OpenRun{{Generation: s.Generation, Task: "a", Place: 3, Role: Tester, Claim: cTester, Entry: 2}}
		s, effects = rrHoldAndRelease(t, s, func(*State) {})
		ended := slices.ContainsFunc(effects, func(f Effect) bool { return f.Kind == EffectEndStep && f.Step.Place == 3 })
		if ended || rrOwed(effects, Tester, 3) != 0 || len(s.OpenRuns) != 1 {
			t.Fatalf("through the hold and the release the tester's run at place 3 ended %v, a second start owed %v, open runs %+v; want the run kept and no second start: %v",
				ended, rrOwed(effects, Tester, 3) != 0, s.OpenRuns, effectKinds(effects))
		}
	})
}

// A lingering tree starts no rerun (oweCarriedReruns, the final review of 812105851f9e): where its
// merge cannot land, the settle ends the run of task a's first rerun (runOver) and owes no new start
// of it, at that settle or the next one. Where the merge can land, the run is kept and nothing is
// owed either.
func TestALingeringTreeStartsNoRerunItsRunEndEnded(t *testing.T) {
	t.Parallel()
	headMove := abChange(abGitHub("h3"), "synchronize", true)
	headMove.At = 200
	s, effects := rrStep(t, abAtMerge(abYes("h2")), headMove)
	owe := rrOwed(effects, Tester, 3)
	if owe == 0 {
		t.Fatalf("the head move owed no tester's start at place 3: %v", effectKinds(effects))
	}
	s, _ = rrStep(t, s, NewDelivered(210, owe))
	s.OpenRuns = []OpenRun{{Generation: s.Generation, Task: "a", Place: 3, Role: Tester, Claim: cTester, Entry: 2}}
	for _, c := range []struct {
		name       string
		cannotLand bool
		open       int
	}{
		{name: "the merge cannot land: the run ends", cannotLand: true},
		{name: "control: the merge can land: the run is kept", open: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := with(s, func(s *State) { s.Lingers, s.MergeCannotLand = true, c.cannotLand })
			for _, at := range []core.Time{300, 310} {
				var effects []Effect
				s, effects = rrStep(t, s, NewSettle(at))
				ended := slices.ContainsFunc(effects, func(f Effect) bool { return f.Kind == EffectEndStep && f.Step.Place == 3 })
				wantEnded := c.cannotLand && at == 300
				if ended != wantEnded || rrOwed(effects, Tester, 3) != 0 || len(s.OpenRuns) != c.open {
					t.Fatalf("the settle at %d ended the tester's run at place 3 %v (want %v), owed a new start %v, left open runs %+v; want no start owed: %v",
						at, ended, wantEnded, rrOwed(effects, Tester, 3) != 0, s.OpenRuns, effectKinds(effects))
				}
			}
		})
	}
}

// A reset before a task stands at its merge leaves its approval no with the reset's reason, and no
// round stands at the merge to set it yes again (final review of #11469 at 08819779, M1): the
// merger was told to hold at the first fact at the merge (tellMerger) and nothing could lift it. The
// stale steps now run again in place when the task enters its merge, or, for a task held at its
// merge, once it is released:
//   - (a) a new commit that is no merge of main while task a stands at its retro; the retro's
//     completion moves it into its merge;
//   - (b) a new commit while the task is held at its merge: the hold keeps its place, so the reset
//     binds the reruns, and the settle after the release starts the first.
//
// Each owes the tester's step at place 3 first, then the reviewer's (the core keeps no cause of an
// earlier reset, so a new commit's stale steps), and the merger holds told why. The control: a merge
// of main at the retro keeps the approval yes, so the entry owes nothing again and tells no hold.
func TestAResetBeforeTheMergeRunsItsStaleStepsAgainThere(t *testing.T) {
	t.Parallel()
	atRetroApproved := with(atRetro(), func(s *State) {
		s.PullRequest = abYes("h2")
		s.PullRequest.MergerTold = ""
		s.Rows[3] = completedReviewRow(VerdictPass, DecisionApproved)
	})
	retroAt := func(commit string) Event {
		r := retroReport(4, "fit")
		r.Commit = commit
		return NewReport(320, r)
	}
	push := func(newWork bool) Event {
		e := abChange(abGitHub("h3"), "synchronize", newWork)
		e.At = 250
		return e
	}
	stale := func(t *testing.T, s State, effects []Effect, why, head string) {
		t.Helper()
		a := s.Tasks[0]
		if a.At != 6 || !slices.Equal(a.Reruns, []int64{3, 4}) || a.RerunWhy != why || rrOwed(effects, Tester, 3) == 0 ||
			s.PullRequest.Approval.Yes || s.PullRequest.MergerTold != "hold@"+head {
			t.Fatalf("task a at %d owes reruns %v for %q (tester's start at place 3 owed %v), the approval yes %v, the merger's mark %q; want it at its merge 6 owing [3 4] for %q, the tester's start owed, the approval no and hold@%s: %v",
				a.At, a.Reruns, a.RerunWhy, rrOwed(effects, Tester, 3) != 0, s.PullRequest.Approval.Yes, s.PullRequest.MergerTold, why, head,
				effectKinds(effects))
		}
	}
	t.Run("(a) a new commit at the retro", func(t *testing.T) {
		t.Parallel()
		s, _ := rrStep(t, atRetroApproved, push(true))
		if s.PullRequest.Approval.Yes || s.PullRequest.ResetWhy != abWhyNewWork || len(s.Tasks[0].Reruns) != 0 {
			t.Fatalf("the new commit at the retro left the approval yes %v for %q, reruns %v; want no for %q and none bound before the merge",
				s.PullRequest.Approval.Yes, s.PullRequest.ResetWhy, s.Tasks[0].Reruns, abWhyNewWork)
		}
		s, effects := rrStep(t, s, retroAt("h3"))
		stale(t, s, effects, abWhyNewWork, "h3")
		if told := rpMerger(effects); !slices.Equal(told, []string{abReadsNo(abWhyNewWork)}) {
			t.Fatalf("the entry told the merger %q, want once to hold: %q", told, abReadsNo(abWhyNewWork))
		}
	})
	t.Run("control: a dismissal does not decide the review or reset approval", func(t *testing.T) {
		t.Parallel()
		start := atRetroApproved
		s, effects := rrStep(t, start, abReview(start, abPerson(99, ReviewDismissed, "h2")))
		if s.Tasks[0].At != start.Tasks[0].At || !s.PullRequest.Approval.Yes ||
			s.PullRequest.ResetWhy != "" || len(s.Tasks[0].Reruns) != 0 || len(effects) != 0 {
			t.Fatalf("the dismissal changed task a or its recorded approval: task %+v; pull request %+v; effects %v",
				s.Tasks[0], s.PullRequest, effectKinds(effects))
		}
	})
	t.Run("(b) a new commit while the task is held at its merge", func(t *testing.T) {
		t.Parallel()
		start := with(abAtMerge(abYes("h2")), func(s *State) { s.Tasks[0].State = TaskHeld })
		s, effects := rrStep(t, start, push(true))
		if a := s.Tasks[0]; !slices.Equal(a.Reruns, []int64{3, 4}) || a.RerunWhy != abWhyNewWork || rrOwed(effects, Tester, 3) != 0 || s.PullRequest.Approval.Yes {
			t.Fatalf("the new commit to the held task bound reruns %v for %q (tester's start owed %v), the approval yes %v; want [3 4] bound for %q, no start while held, the approval no: %v",
				a.Reruns, a.RerunWhy, rrOwed(effects, Tester, 3) != 0, s.PullRequest.Approval.Yes, abWhyNewWork, effectKinds(effects))
		}
		s = with(s, func(s *State) { s.Tasks[0].State = TaskRunning })
		s, effects = rrStep(t, s, NewSettle(300))
		if a := s.Tasks[0]; rrOwed(effects, Tester, 3) == 0 || !slices.Equal(a.Reruns, []int64{3, 4}) {
			t.Fatalf("the settle after the release owed the tester's start at place 3 %v with reruns %v; want it owed with [3 4]: %v",
				rrOwed(effects, Tester, 3) != 0, a.Reruns, effectKinds(effects))
		}
	})
	t.Run("control: a merge of main at the retro", func(t *testing.T) {
		t.Parallel()
		s, _ := rrStep(t, atRetroApproved, push(false))
		s, effects := rrStep(t, s, retroAt("h3"))
		if a := s.Tasks[0]; a.At != 6 || len(a.Reruns) != 0 || rrOwed(effects, Tester, 3) != 0 || !s.PullRequest.Approval.Yes || len(rpMerger(effects)) != 0 {
			t.Fatalf("task a at %d owes reruns %v (tester owed %v), the approval yes %v, the merger told %q; want it at its merge 6 owing nothing, the approval yes, no hold: %v",
				a.At, a.Reruns, rrOwed(effects, Tester, 3) != 0, s.PullRequest.Approval.Yes, rpMerger(effects), effectKinds(effects))
		}
	})
}

// A reset withdraws a held rerun start using the same rule as a task start: a wait with no
// episode emits no moot; a wait from an earlier generation ends with the run.
func TestAResetWithdrawsAHeldRerunStartAsTheTaskWithdrawsIt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		change func(w *AgentWaiter, s State)
		want   []core.Withdrawal
	}{
		{"a held start loaded with no episode is removed with no moot", func(w *AgentWaiter, _ State) { w.Episode = 0 }, nil},
		{"a held start of an earlier generation is mooted as its run's end", func(w *AgentWaiter, s State) { w.Generation = s.Generation - 1 },
			[]core.Withdrawal{core.RunEnd}},
	} {
		s, effects := rrStep(t, rrBusyTesterAtMerge(), abChange(abGitHub("h3"), "synchronize", true))
		held := slices.IndexFunc(s.AgentWaiters, func(w AgentWaiter) bool { return w.Task == "a" && w.Place == 3 && w.Role == Tester })
		if held < 0 {
			t.Fatalf("%s: the first ordinary push did not hold the tester's busy claim: %v", c.name, effectKinds(effects))
		}
		s.AgentWaiters = slices.Clone(s.AgentWaiters)
		c.change(&s.AgentWaiters[held], s)
		subject := agentWaitSubject(s.Issue, s.AgentWaiters[held])
		_, effects = rrStep(t, s, abChange(abGitHub("h4"), "synchronize", true))
		var got []core.Withdrawal
		for _, f := range effects {
			if f.Kind == EffectMoot && f.Moot.Kind == "start" && f.Moot.Subject == subject {
				got = append(got, f.Moot.By)
			}
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: the reset withdrew the held start with moots %v; want %v", c.name, got, c.want)
		}
	}
}

func rrReviewerAfterHeadMove(t *testing.T, start State) (State, []Effect) {
	t.Helper()
	move := abChange(abGitHub("h3"), "synchronize", true)
	move.At = 200
	s, effects := rrStep(t, start, move)
	owe := rrOwed(effects, Tester, 3)
	if owe == 0 {
		t.Fatalf("the head move owed no tester's start at place 3: %v", effectKinds(effects))
	}
	s, _ = rrStep(t, s, NewDelivered(210, owe))
	pass := testerPass()
	pass.Key, pass.Entry, pass.Commit, pass.Body = "tester-rerun-h3", 2, "h3", `{"head":"h3","verdict":"pass"}`
	return rrStep(t, s, NewReport(220, pass))
}

// A task waiting to rejoin repeats the attesting steps without also saving reruns at its merge.
func TestAResetJoinsNoRerunsToATaskWaitingForItsJoin(t *testing.T) {
	t.Parallel()
	waiting := with(abAtMerge(abYes("h2")), func(s *State) {
		s.Tasks[0].At, s.Tasks[0].Wait, s.Tasks[0].Reruns = 3, WaitJoin, nil
	})
	s, effects := rrStep(t, waiting, abChange(abGitHub("h3"), "synchronize", true))
	if s.PullRequest.Approval.Yes {
		t.Fatalf("a new commit to a task waiting for its join left the approval yes; want it reset to no")
	}
	if a := s.Tasks[0]; len(a.Reruns) != 0 || rrOwed(effects, Tester, 3) != 0 {
		t.Fatalf("a new commit to a task waiting for its join at place 3 joined the reruns %v (start owed at 3: %v); want none: %v",
			a.Reruns, rrOwed(effects, Tester, 3) != 0, effectKinds(effects))
	}
	atMerge, effects := rrStep(t, abAtMerge(abYes("h2")), abChange(abGitHub("h3"), "synchronize", true))
	if a := atMerge.Tasks[0]; len(a.Reruns) == 0 || rrOwed(effects, Tester, 3) == 0 || atMerge.PullRequest.Approval.Yes {
		t.Fatalf("the control: a new commit to the task at its merge joined the reruns %v, owed the tester at 3 %v and left the approval %v; want reruns joined, that start owed and the approval no",
			a.Reruns, rrOwed(effects, Tester, 3) != 0, atMerge.PullRequest.Approval.Yes)
	}
}

// The last rerun passes while the task's own pull request is already merged to main: the merge is
// taken then (CHECK's S3OnMain stall of 2026-12-20 22:09Z, Main's ruling). A task idle at its merge
// whose pull request a person merged by hand while its stale step ran again takes that merge where
// the move into the merge would have (takesMergeNow), since that move ran before the merge: the
// pass ends the run, drops the rerun and emits take_merge, with the task in verifying. Before the
// fix nothing moved it: the pass dropped the rerun, oweRerun owed nothing on empty reruns, and
// tellMerger tells nothing of a pull request no longer open.
//
// Its controls: with the pull request still open the same pass tells the merger it may merge and
// takes nothing, and with the reviewer's step still stale it owes that rerun's start and takes
// nothing. The merge taken is the one the task's merge is bound to (Task.MergePull; finding 1 of the
// reviews of #11469 at be92baa2): bound to the merged pull request the pass takes it, and a merged
// replacement the merge is not bound to yet (ReplacedAtMerge) is taken by nothing until its reset.
func TestTheLastRerunsPassTakesAMergeAlreadyMade(t *testing.T) {
	t.Parallel()
	tmAtMerge := func(change func(*State)) State {
		return with(abAtMerge(abYes("h2")), func(s *State) {
			s.PullRequest.Approval = Approval{}
			s.PullRequest.ResetWhy, s.PullRequest.MergerTold = abWhyNewWork, "hold@h2"
			s.Tasks[0].Reruns = []int64{3}
			s.Runs = append(s.Runs, run(3, Tester, cTester, 2))
			s.LastEffect = 3
			change(s)
		})
	}
	byHand := func(s *State) {
		s.PullRequest.State, s.PullRequest.Repo, s.PullRequest.Number = PullRequestMerged, "o/r", 7
		s.Tasks[0].PullState, s.Tasks[0].PullRepo, s.Tasks[0].PullNumber = PullRequestMerged, "o/r", 7
	}
	report := testerPass()
	report.Key, report.Entry = "tester-rerun", 2
	for _, c := range []struct {
		name       string
		start      State
		takes      bool
		toldMerger bool
		owes       int64
	}{
		{name: "the pull request merged by hand while the rerun ran", start: tmAtMerge(byHand), takes: true},
		{name: "the merge bound to the pull request merged by hand", start: tmAtMerge(func(s *State) {
			byHand(s)
			s.Tasks[0].MergePull = 7
		}), takes: true},
		{name: "control: a merged replacement the merge is not bound to", start: tmAtMerge(func(s *State) {
			byHand(s)
			s.Tasks[0].MergePull = 6
		})},
		{name: "control: the pull request still open", start: tmAtMerge(func(s *State) { s.PullRequest.Approval = Approval{Yes: true, Head: "h2"} }), toldMerger: true},
		{name: "control: the reviewer's step still stale", start: tmAtMerge(func(s *State) {
			byHand(s)
			s.Tasks[0].Reruns = []int64{3, 4}
		}), owes: 4},
	} {
		got, effects := rrStep(t, c.start, NewReport(400, report))
		takes := slices.ContainsFunc(effects, func(f Effect) bool { return f.Kind == EffectTakeMerge })
		told := slices.ContainsFunc(effects, func(f Effect) bool {
			return f.Kind == EffectRoleMessage && f.Message.Role == Merger && strings.HasPrefix(f.Message.Body, abMergeWords)
		})
		owed := c.owes != 0 && rrOwed(effects, Reviewer, c.owes) != 0
		want := TaskRunning
		if c.takes {
			want = TaskVerifying
		}
		a := got.Tasks[0]
		if takes != c.takes || told != c.toldMerger || owed != (c.owes != 0) || !rrEndsAt(effects, 3) || a.State != want {
			t.Errorf("%s: took the merge %v, told the merger it may merge %v, owed place %d %v, ended the rerun %v, task %s; want taken %v, told %v, owed %v, ended, task %s: %v",
				c.name, takes, told, c.owes, owed, rrEndsAt(effects, 3), a.State, c.takes, c.toldMerger, c.owes != 0, want,
				effectKinds(effects))
		}
	}
}
