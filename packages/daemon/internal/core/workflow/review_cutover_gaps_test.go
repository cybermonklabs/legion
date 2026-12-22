package workflow

import (
	"slices"
	"testing"
)

func TestReviewFailureOnMainAdvancesWithoutReturningWork(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		start  State
		report Report
		place  int64
	}{
		{
			name: "built-in review of own work",
			start: with(reviewing(ReviewDecision{}, pull(func(pr *PullRequest) { pr.State = PullRequestMerged })), func(s *State) {
				s.Tasks[0].PullState, s.Tasks[0].PullHead = PullRequestMerged, s.PullRequest.Head
			}),
			report: reviewerCompletion(VerdictFail), place: 5,
		},
		{
			name: "configured review of own work merged outside Legion",
			start: with(trReviewStep(true), func(s *State) {
				s.Attests = true
				s.Tasks[0].Line[1].Attests = true
				s.Tasks[0].PassedHead, s.Tasks[0].PassedHeadOnMain = "h2", true
				s.Tasks[0].PullState, s.Tasks[0].PullHead = PullRequestOpen, "h2"
				s.PullRequest = msOwnPull(PullRequestOpen, "r", "h2")
			}),
			report: trCriticReport("h2"), place: 3,
		},
		{
			name: "review of another task",
			start: with(msIntegration(PullRequestMerged, ReviewDecision{}, nil), func(s *State) {
				task := &s.Tasks[1]
				task.JoinedInputs = []Input{{Key: "a", Head: "a1"}, {Key: "head:c", Head: "c1"}}
				task.ReadCompared, task.ReadComparedKnown = []Input{{Key: "a", Head: "a1"}}, true
			}),
			report: msReviewerReport("c", "c1", "merged-input-review", VerdictFail), place: 2,
		},
		{
			name: "in-place review",
			start: with(abRerunOwed(), func(s *State) {
				s.Tasks[0].PullState, s.Tasks[0].PullRepo, s.Tasks[0].PullNumber = PullRequestMerged, "o/r", 7
				s.Tasks[0].PullHead = s.PullRequest.Head
				s.PullRequest.State = PullRequestMerged
			}),
			report: keyed(reviewerCompletion(VerdictFail), "review-rerun-on-main"), place: 6,
		},
	}
	cases[2].report.FailedTasks = []string{"a"}
	cases[3].report.Entry = 2
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fail := tc.report
			fail.Verdict = VerdictFail
			next, effects := Step(tc.start, NewReport(400, fail))
			if reason := refusalOf(effects); reason != "" {
				t.Fatalf("failure on main was refused: %s", reason)
			}
			before, after := taskIn(t, tc.start, fail.Task), taskIn(t, next, fail.Task)
			reviewPlace := before.At
			if len(before.Reruns) > 0 {
				reviewPlace = before.Reruns[0]
			}
			row := rowAt(next.Rows, fail.Task, reviewPlace, fail.Role)
			if row.Verdict != VerdictFail || row.Decision.State != DecisionChangesRequested || row.Decision.Head != fail.Commit || row.Completed != 400 {
				t.Errorf("review row = %+v; want completed changes at %s", row, fail.Commit)
			}
			if after.At != tc.place || after.Pass != before.Pass || after.Wait != "" || len(after.Reruns) != 0 {
				t.Errorf("reviewing task = %+v; want place %d, unchanged return count and no wait or rerun", after, tc.place)
			}
			if i := slices.IndexFunc(effects, func(e Effect) bool { return e.Kind == EffectEndStep && e.Step.Role == fail.Role }); i < 0 {
				t.Errorf("no review step end in %v", effectKinds(effects))
			} else if end := effects[i].Step; end.Result != ResultFailed || end.ReturnedTo != 0 || end.Commit != fail.Commit {
				t.Errorf("review step ended %+v; want failed at %s with no return", end, fail.Commit)
			}
			for _, old := range tc.start.Tasks {
				if got := taskIn(t, next, old.ID); got.Pass != old.Pass {
					t.Errorf("task %s returned: count changed from %d to %d", old.ID, old.Pass, got.Pass)
				}
			}
		})
	}
}

func TestARecordedFailureOfInputsMergedOutsideLegionDoesNotHoldTheMerge(t *testing.T) {
	t.Parallel()
	start := onMainFact(msIntegration(PullRequestOpen, ReviewDecision{}, nil), true, "a")
	task := &start.Tasks[1]
	task.Wait, task.PassedHead = WaitAttestation, "c1"
	task.JoinedInputs = []Input{{Key: "a", Head: "a1"}, {Key: "head:c", Head: "c1"}}
	task.ReadCompared, task.ReadComparedKnown = []Input{{Key: "a", Head: "a1"}}, true
	start.Rows[0] = Row{Task: "c", Place: 1, Role: Reviewer, Commit: "c1", Verdict: VerdictFail, Completed: 200,
		Decision: ReviewDecision{State: DecisionChangesRequested, Head: "c1", Entry: 1}}
	start.Evidence = []Attestation{{Task: "a", Attester: "c", Position: 1, Entry: 1, Attempt: 1,
		SourceHead: "a1", ReadHead: "c1", Verdict: VerdictFail}}
	start.PullRequest.ResetWhy = "the reviewer requested changes"
	got, effects := Step(start, NewSettle(300))
	if c := taskIn(t, got, "c"); c.At != 2 || c.Wait != "" || c.Pass != 0 || len(c.Reruns) != 0 ||
		got.PullRequest.Approval.Yes || got.PullRequest.MergerTold != "merge@c1" || !endsFailed(effects) {
		t.Fatalf("settling the review: place %d, wait %q, returns %d, reruns %v, approval %+v, merger told %q, effects %v; want the failed review to stand and the merge to proceed",
			c.At, c.Wait, c.Pass, c.Reruns, got.PullRequest.Approval, got.PullRequest.MergerTold, effectKinds(effects))
	}
}

func TestNewWorkAtMergeRequiresNewOwnerAcceptance(t *testing.T) {
	t.Parallel()
	for _, attests := range []bool{false, true} {
		name := "typed steps"
		if attests {
			name = "attestation gate"
		}
		t.Run(name, func(t *testing.T) {
			start := with(abAtMerge(abYes("h2")), func(s *State) {
				s.Attests = attests
				s.Tasks[0].Line[2] = LineStep{Phase: Planning, Role: Planner}
				s.Tasks[0].Line[4] = LineStep{Phase: Accepting, Role: Architect, Owner: true}
				s.Rows = append(s.Rows, Row{Task: "a", Place: 5, Role: Architect, Completed: 250})
			})
			forward, _ := Step(start, abChange(abGitHub("h3"), "synchronize", false))
			if len(forward.Tasks[0].Reruns) != 0 || rowAt(forward.Rows, "a", 5, Architect).Completed != 250 {
				t.Fatalf("forward merge made the acceptance stale: reruns %v, rows %+v", forward.Tasks[0].Reruns, forward.Rows)
			}
			next, _ := Step(start, abChange(abGitHub("h3"), "synchronize", true))
			if got := next.Tasks[0]; !slices.Equal(got.Reruns, []int64{4, 5}) || got.At != 6 || next.PullRequest.MergerTold != "hold@h3" {
				t.Fatalf("ordinary push: place %d, reruns %v, merger told %q; want merge (6) waiting for reviewer (4) and acceptance (5)", got.At, got.Reruns, next.PullRequest.MergerTold)
			}
			review := reviewerCompletion(VerdictPass)
			review.Commit, review.Entry = "h3", 2
			next, effects := Step(next, NewReport(400, review))
			if refusalOf(effects) != "" || !slices.Equal(next.Tasks[0].Reruns, []int64{5}) || next.PullRequest.MergerTold != "hold@h3" {
				t.Fatalf("after review: reruns %v, merger told %q, effects %v; want merge still waiting for acceptance", next.Tasks[0].Reruns, next.PullRequest.MergerTold, effectKinds(effects))
			}
			if rowAt(next.Rows, "a", 5, Architect).Completed != 0 || rrOwed(effects, Architect, 5) != 0 {
				t.Fatalf("owner acceptance retained its old sign-off or was queued as worker work: rows %+v, effects %v", next.Rows, effectKinds(effects))
			}
			if !slices.ContainsFunc(effects, func(e Effect) bool {
				return e.Kind == EffectNotice && e.Notice.To == owner && e.Notice.Place == 5
			}) {
				t.Fatalf("owner did not get the new acceptance: effects %v", effectKinds(effects))
			}
			next, effects = Step(next, NewSignOff(500, "a"))
			if got := next.Tasks[0]; got.At != 6 || got.Pass != 0 || len(got.Reruns) != 0 || next.PullRequest.MergerTold != "merge@h3" || refusalOf(effects) != "" {
				t.Fatalf("after owner signed off: place %d, return count %d, reruns %v, merger told %q, refusal %q; want merge at h3 without a return", got.At, got.Pass, got.Reruns, next.PullRequest.MergerTold, refusalOf(effects))
			}
		})
	}
}

func TestAcceptanceIgnoresAReviewHeadWithoutCompletionProvenance(t *testing.T) {
	t.Parallel()
	for _, legacy := range []bool{false, true} {
		row := Row{Task: "a", Place: 1, Role: Reviewer, Commit: "h2", Verdict: VerdictPass, Completed: 100,
			Decision: ReviewDecision{State: DecisionApproved, Head: "h2", Entry: 1}}
		want := "h2"
		if legacy {
			row.Commit = ""
			row.Decision.Review = 42
			want = "h3"
		}
		s := msBase()
		s.Rows = []Row{row}
		s.Tasks = []Task{{ID: "a", At: 2, State: TaskRunning, PullState: PullRequestOpen, PullHead: "h3", Line: []LineStep{
			{Phase: Reviewing, Role: Reviewer, Type: TypeReview},
			{Phase: Accepting, Role: Architect, Owner: true},
		}}}
		next, effects := Step(s, NewSignOff(200, "a"))
		if got := next.Tasks[0]; got.State != TaskPassed || got.PassedHead != want {
			t.Errorf("legacy=%t: after sign-off task is %s at head %q; want passed at %s (effects %v)", legacy, got.State, got.PassedHead, want, effectKinds(effects))
		}
	}
}

func TestLegacyRejectionCannotAttachACompletionAtAnOldHead(t *testing.T) {
	t.Parallel()
	start := lateReportState(false, true)
	start.Rows[0].Decision.Entry, start.Rows[0].Decision.Review = 1, 42
	start.PullRequest.Head, start.Tasks[1].PullHead = "c2", "c2"
	for _, verdict := range []string{VerdictPass, VerdictFail} {
		t.Run(verdict, func(t *testing.T) {
			report := msReviewerReport("c", "c1", "review-"+verdict, verdict)
			next, effects := Step(start, NewReport(200, report))
			if len(effects) != 1 || effects[0].Kind != EffectRefuse || effects[0].Refuse.Code != "REVIEW_HEAD_MOVED" || rrSpent(next, report.Key) {
				t.Fatalf("old-head verdict: refused %q, spent %t, effects %v; want only REVIEW_HEAD_MOVED", refusalOf(effects), rrSpent(next, report.Key), effectKinds(effects))
			}
		})
	}
}
