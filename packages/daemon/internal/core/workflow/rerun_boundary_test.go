package workflow

import (
	"slices"
	"testing"
)

// R24: a failure of an integration task's attesting step returns each input it names. The same
// failure is applied once at the task's step (control) and once as the stale step's rerun while
// the task stays at its merge (probe).
func TestIntegrationRerunFailureAtMergeReturnsTheInput(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, role, claim string
		phase             Phase
		atMerge           bool
	}{
		{"tester_at_its_step", Tester, cTester, Testing, false},
		{"tester_at_its_merge", Tester, cTester, Testing, true},
		{"reviewer_at_its_step", Reviewer, cReviewer, Reviewing, false},
		{"reviewer_at_its_merge", Reviewer, cReviewer, Reviewing, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := attesting()
			s.Tasks[0].State, s.Tasks[1].State = TaskDone, TaskDone
			c := &s.Tasks[2]
			c.AttestationTargets = []string{"a", "b"}
			c.Line = []LineStep{{Phase: tc.phase, Role: tc.role, Claim: tc.claim, Attests: true}, {Phase: Merging, Role: Merger, Claim: cMerger}}
			c.JoinedHead, c.JoinedInputs, c.PullHead = "c2", slices.Clone(bothInputs), "c2"
			s.PullRequest.Head = "c2"
			s.Runs[2].Role, s.Runs[2].Claim, s.Runs[2].Entry = tc.role, tc.claim, 2
			if tc.atMerge {
				c.At, c.Reruns = 2, []int64{1}
				s.Runs = append(s.Runs, Run{Task: "c", Place: 2, Role: Merger, Claim: cMerger, Entry: 1, Given: true})
			}
			r := cReport(func(r *Report) {
				cFail(r)
				r.Role, r.Claim = tc.role, tc.claim
				r.Entry, r.Commit, r.FailedTasks = 2, "c2", []string{"a"}
				r.Read = AttestationRead{Task: "c", Position: 1, Entry: 2, Attempt: 1, Head: "c2", Inputs: slices.Clone(bothInputs)}
			})
			got, effects := Step(s, NewReport(300, r))
			for _, e := range effects {
				if e.Kind == EffectRefuse {
					t.Fatalf("the failure was refused: %+v", e.Refuse)
				}
			}
			if a := got.Tasks[0]; a.State != TaskRunning || a.At != 1 || a.Pass != 1 {
				t.Errorf("input a after c's failure naming it = %s at %d with %d returns; want it returned once to its implementation step (R24)",
					a.State, a.At, a.Pass)
			}
			if c := got.Tasks[2]; c.Pass != 0 {
				t.Errorf("c after its failure of a = %s at %d with %d returns, reruns %v; want no return of c itself", c.State, c.At, c.Pass, c.Reruns)
			}
		})
	}
}

// R13/R24: a forward merge of main makes no pass stale. A passed task with no merge of its own
// whose last implementation step passed at m2, after its tester passed at h1, may only have merged
// main. Its tester must not run again before Legion knows that m2 holds new work.
func TestAForwardMergeOfMainKeepsAPassedTasksTesterPass(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		forward Forward
		starts  bool
	}{
		{"probe_read_never_answered", Forward{}, false},
		{"control_answered_only_merges_of_main", Forward{From: "h1", To: "m2", Carries: true}, false},
		{"control_answered_new_work", Forward{From: "h1", To: "m2"}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := State{Issue: "LEG-12", Generation: 1, Attests: true,
				Tasks: []Task{{ID: "a", At: 3, State: TaskPassed, PassedHead: "m2", JoinedHead: "m2",
					PullHead: "m2", PullState: PullRequestOpen, Forward: c.forward,
					Line: []LineStep{
						{Phase: Implementing, Role: Implementer, Claim: "first", Implements: true},
						{Phase: Testing, Role: Tester, Claim: "tester", Type: TypeTesting, Attests: true},
						{Phase: Implementing, Role: Implementer, Claim: "last", Implements: true},
					}}},
				Runs: []Run{
					{Task: "a", Place: 2, Role: Tester, Claim: "tester", Entry: 1, Given: true},
					{Task: "a", Place: 3, Role: Implementer, Claim: "last", Entry: 1, Given: true},
				},
				Rows: []Row{{Task: "a", Place: 2, Role: Tester, Claim: "tester", Completed: 1, Commit: "h1", Verdict: VerdictPass}},
			}
			_, effects := Step(s, NewSettle(2))
			started, asked := false, false
			for _, e := range effects {
				started = started || e.Kind == EffectOweTask && e.Owe.Task == "a" && e.Owe.Place == 2
				asked = asked || e.Kind == EffectReadForward && e.Forward == ReadForward{Task: "a", From: "h1", To: "m2"}
			}
			if started != c.starts || asked != (c.forward == (Forward{})) {
				t.Errorf("tester started again = %v, read of h1..m2 asked = %v; want %v and %v", started, asked, c.starts, c.forward == (Forward{}))
			}
		})
	}
}

// R13: the merger merges only once each stale step passed again at the new head. A merger that
// names a head Legion has not read yet cannot be told the passes stand there.
func TestAMergerCannotReportAHeadLegionHasNotRead(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		reruns  []int64
		commit  string
		refused string
	}{
		{"stale_step_owed", []int64{2}, "m1", "STALE_STEPS_PENDING"},
		{"recorded_head", nil, "m1", ""},
		{"head_not_yet_read", nil, "m2", "HANDOFF_MERGE_HEAD_UNREAD"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := mergingTask()
			m := &s.Tasks[0]
			m.At, m.Reruns = 4, slices.Clone(c.reruns)
			s.Runs = append(s.Runs, Run{Task: "m", Place: 4, Role: Merger, Claim: cMerger, Entry: 1, Given: true})
			s.Rows = []Row{{Task: "m", Place: 2, Role: Tester, Claim: cTester, Completed: 50, Commit: "m1", Verdict: VerdictPass}}
			r := Report{Key: "merge-" + c.commit, Claim: cMerger, Role: Merger, Task: "m", Generation: 3, Serving: 3, Entry: 1,
				Commit: c.commit, Summary: "ready to merge"}
			next, effects := Step(s, NewReport(300, r))
			var code string
			for _, e := range effects {
				if e.Kind == EffectRefuse {
					code = e.Refuse.Code
				}
			}
			if code != c.refused || rrSpent(next, r.Key) != (c.refused == "") {
				t.Errorf("merger at %s with reruns %v: refusal %q and spent %v; want refusal %q, spent %v",
					c.commit, c.reruns, code, rrSpent(next, r.Key), c.refused, c.refused == "")
			}
		})
	}
}

// R13: a rebase or force-push replaces the task's own work, and the stale step attests the
// replacement. At an open merge the rerun's read names the new head (26db9699). A passed task with
// no merge of its own takes the same push through roundEvent.
func TestARewriteOfAPassedTaskIsReadAtTheReplacement(t *testing.T) {
	t.Parallel()
	line := func(merges bool) []LineStep {
		l := []LineStep{
			{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true},
			{Phase: Testing, Role: Tester, Claim: cTester, Type: TypeTesting, Attests: true},
		}
		if merges {
			l = append(l, LineStep{Phase: Retro, Role: Implementer, Claim: cImplementer}, LineStep{Phase: Merging, Role: Merger, Claim: cMerger})
		}
		return l
	}
	for _, merges := range []bool{true, false} {
		name := "control_at_an_open_merge"
		if !merges {
			name = "probe_passed_without_a_merge"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			open := PullRequest{Task: "a", Repo: "o/r", Number: 7, State: PullRequestOpen, Head: "h1"}
			a := Task{ID: "a", Line: line(merges), PassedHead: "h1", JoinedHead: "h1", PullRepo: "o/r", PullNumber: 7,
				PullHead: "h1", PullState: PullRequestOpen}
			if merges {
				a.At, a.State = 4, TaskRunning
			} else {
				a.At, a.State = 2, TaskPassed
			}
			s := State{Issue: "LEG-12", Generation: 1, Attests: true, PullRequest: open, Tasks: []Task{a},
				Runs: []Run{
					{Task: "a", Place: 1, Role: Implementer, Claim: cImplementer, Entry: 1, Given: true},
					{Task: "a", Place: 2, Role: Tester, Claim: cTester, Entry: 1, Given: true},
				},
				Rows: []Row{{Task: "a", Place: 2, Role: Tester, Claim: cTester, Completed: 1, Commit: "h1", Verdict: VerdictPass}},
			}
			if merges {
				s.Runs = append(s.Runs, Run{Task: "a", Place: 4, Role: Merger, Claim: cMerger, Entry: 1, Given: true})
			}
			open.Head = "r2"
			got, _ := Step(s, NewPullRequest(2, PullRequestEvent{Task: "a", PullRequest: open, NewWork: true, Cause: byPush}))
			if reruns := got.Tasks[0].Reruns; len(reruns) == 0 || reruns[0] != 2 {
				t.Fatalf("reruns after the rewrite = %v, want the tester first", reruns)
			}
			inputs, ready := CompletionReadOverride(got, got.Tasks[0], 2, Row{}, Report{Role: Tester, Verdict: VerdictPass})
			own := ""
			for _, in := range inputs {
				if in.Key == "a" {
					own = in.Head
				}
			}
			if !ready || own != "r2" {
				t.Errorf("the rerun's read of its own work = %q (ready %v, inputs %v); want the replacement r2, not the pre-rewrite h1, which a rewrite does not contain", own, ready, inputs)
			}
		})
	}
}
