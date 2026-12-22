package workflow

import (
	"reflect"
	"slices"
	"testing"
)

func refusalOf(effects []Effect) string {
	for _, e := range effects {
		if e.Kind == EffectRefuse {
			return e.Refuse.Code + ": " + e.Refuse.Words
		}
	}
	return ""
}

func endsFailed(effects []Effect) bool {
	return slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectEndStep && e.Step.Result == ResultFailed })
}

func mergedAtMerge() State {
	return with(abAtMerge(abYes("h2")), func(s *State) {
		s.Tasks[0].PullState = PullRequestMerged
	})
}

func TestAReviewRerunFailureDoesNotReturnWorkOnMain(t *testing.T) {
	t.Parallel()
	fail := reviewerCompletion(VerdictFail)
	fail.Key, fail.Entry = "reviewer-rerun", 2
	for _, tc := range []struct {
		name     string
		state    string
		onBranch bool
		intoBase bool
		wantKeep bool
	}{
		{name: "open", state: PullRequestOpen},
		{name: "merged outside Legion", state: PullRequestOpen, onBranch: true, wantKeep: true},
		{name: "merged into another issue", state: PullRequestMerged, intoBase: true},
		{name: "own pull request merged to main", state: PullRequestMerged, wantKeep: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := with(abRerunOwed(), func(s *State) {
				task := &s.Tasks[0]
				task.PullState, task.PullHead, task.PullMergedIntoIssueBase = tc.state, "h2", tc.intoBase
				task.PullRepo, task.PullNumber = "o/r", 7
				task.PassedHead, task.PassedHeadOnMain = "h2", tc.onBranch
				s.PullRequest.State, s.PullRequest.MergedIntoIssueBase = tc.state, tc.intoBase
			})
			next, effects := Step(start, NewReport(400, fail))
			task := next.Tasks[0]
			if tc.wantKeep {
				toldReviewer := slices.ContainsFunc(effects, func(e Effect) bool {
					return e.Kind == EffectRoleMessage && e.Message.To == cReviewer && e.Message.Role == Reviewer
				})
				toldOwner := slices.ContainsFunc(effects, func(e Effect) bool {
					n := e.Notice
					return e.Kind == EffectNotice && n.Kind == NoticeReviewFailureOnMain && n.To == start.Owner &&
						n.Task == "a" && n.Place == 4 && n.Role == Reviewer && n.ReviewFailure != nil &&
						n.ReviewFailure.Pull == (PullRead{Repo: "o/r", Number: 7, Head: "h2"}) &&
						slices.Equal(n.ReviewFailure.FailedTasks, []string{"a"})
				})
				tookMerge := slices.ContainsFunc(effects, func(e Effect) bool {
					return e.Kind == EffectTakeMerge && e.Step.Task == "a" && e.Step.Place == 6 &&
						e.Merge == (PullRequestKey{Repo: "o/r", Number: 7})
				})
				wantState := TaskVerifying
				wantEffects := []EffectKind{EffectNotice, EffectRoleMessage, EffectEndStep, EffectTakeMerge}
				if tc.onBranch {
					wantState, wantEffects[3] = TaskRunning, EffectRoleMessage
					if next.PullRequest.MergerTold != "merge@h2" {
						t.Errorf("open pull request whose work is on main: merger mark = %q, want merge@h2", next.PullRequest.MergerTold)
					}
				}
				if task.At != 6 || task.State != wantState || task.Pass != 0 || len(task.Reruns) != 0 ||
					!slices.Equal(effectKinds(effects), wantEffects) ||
					effects[2].Step.Place != 4 || effects[2].Step.Result != ResultFailed || effects[2].Step.Entry != 2 ||
					effects[2].Step.ReturnedTo != 0 || !toldOwner || !toldReviewer || tookMerge == tc.onBranch {
					t.Errorf("failed review of work on main: place=%d, state=%s, returns=%d, effects=%v; want no return, a failed rerun, notices to the owner and reviewer, and effects %v",
						task.At, task.State, task.Pass, effectKinds(effects), wantEffects)
				}
			} else {
				if task.At != 2 || task.State != TaskRunning || task.Pass != 1 || !endsFailed(effects) {
					t.Errorf("failed review of work not on main: place=%d, state=%s, returns=%d, effects=%v; want return to implementation and a failed run",
						task.At, task.State, task.Pass, effectKinds(effects))
				}
				if slices.ContainsFunc(effects, func(e Effect) bool {
					return e.Kind == EffectNotice && e.Notice.Kind == NoticeReviewFailureOnMain
				}) {
					t.Error("a failure off main sent a notice that the work was on main")
				}
			}
		})
	}
}

func TestAReviewFailureDoesNotReturnAnInputMergedToMainAtAnotherHead(t *testing.T) {
	t.Parallel()
	start := msIntegration(PullRequestMerged, ReviewDecision{}, nil)
	start.Tasks[0].PullHead = "a2"
	fail := msReviewerReport("c", "c1", "review-old-input", VerdictFail)
	next, effects := Step(start, NewReport(200, fail))
	if input := next.Tasks[0]; input.State != TaskPassed || input.Pass != 0 || !endsFailed(effects) {
		t.Fatalf("input state %s at pass %d and effects %v; want it still passed without a return when the review failed a1 and its pull request merged to main at a2",
			input.State, input.Pass, effectKinds(effects))
	}
}

func TestAMixedReviewFailureReturnsOnlyTheInputNotOnMain(t *testing.T) {
	t.Parallel()
	start := msIntegration(PullRequestOpen, ReviewDecision{}, nil)
	a, c := start.Tasks[0], start.Tasks[1]
	a.PassedHeadOnMain = true
	b := msDoneInput("b", "ib", "b1", PullRequestMerged)
	b.PullHead, b.PullMergedIntoIssueBase = "b1", true
	c.Needs = []string{"a", "b"}
	c.JoinedInputs = append(c.JoinedInputs, Input{Key: "b", Head: "b1"})
	start.Tasks = []Task{a, b, c}
	fail := msReviewerReport("c", "c1", "review-mixed-inputs", VerdictFail)
	fail.FailedTasks = []string{"a", "b"}
	next, effects := Step(start, NewReport(200, fail))
	if refusalOf(effects) != "" || !endsFailed(effects) {
		t.Fatalf("review refused %q; effects = %v, want a failed run", refusalOf(effects), effectKinds(effects))
	}
	if a := taskIn(t, next, "a"); a.State != TaskPassed || a.Pass != 0 {
		t.Errorf("input merged outside Legion: state=%s, returns=%d; want passed without a return", a.State, a.Pass)
	}
	if b := taskIn(t, next, "b"); b.State != TaskRunning || b.Pass != 1 {
		t.Errorf("input merged into another issue: state=%s, returns=%d; want running after one return", b.State, b.Pass)
	}
}

func TestReviewCompletionAtAnotherHeadOfAClosedOrMergedPullRequestIsRefused(t *testing.T) {
	t.Parallel()
	for _, state := range []string{PullRequestClosed, PullRequestMerged} {
		t.Run(state, func(t *testing.T) {
			start := reviewing(ReviewDecision{}, pull(func(pr *PullRequest) { pr.State = state }))
			start.Tasks[0].PullState = state
			if state == PullRequestMerged {
				start = with(abRerunOwed(), func(s *State) {
					s.PullRequest.State, s.Tasks[0].PullState = PullRequestMerged, PullRequestMerged
					s.Tasks[0].PullRepo, s.Tasks[0].PullNumber = "o/r", 7
				})
			}
			report := reviewerCompletion(VerdictFail)
			report.Commit = "unrelated"
			if state == PullRequestMerged {
				report.Entry = 2
			}
			want := refused(start, start.LastEffect+1)
			next, effects := Step(start, NewReport(400, report))
			if !slices.Equal(effectKinds(effects), []EffectKind{EffectRefuse}) ||
				effects[0].Refuse.Status != 409 || effects[0].Refuse.Code != "REVIEW_HEAD_MOVED" {
				t.Fatalf("changes at an unrelated head: refusal %q, effects %v, task at %d; want 409 REVIEW_HEAD_MOVED only",
					refusalOf(effects), effectKinds(effects), next.Tasks[0].At)
			}
			if !reflect.DeepEqual(next, want) {
				t.Fatal("the refused verdict changed the state or spent its key")
			}
		})
	}
}

func TestAFailedReviewRerunReturnsOnlyBeforeItsOwnPlace(t *testing.T) {
	t.Parallel()
	start := with(abRerunOwed(), func(s *State) {
		s.Tasks[0].Line[4] = LineStep{Phase: StepPhase, Role: "checker", Claim: "LEG-7/checker", Type: TypeTesting}
	})
	report := reviewerCompletion(VerdictFail)
	report.Key, report.Entry, report.ReturnTo = "reviewer-rerun", 2, 5
	want := spent(start, start.LastEffect+1, report)
	next, effects := Step(start, NewReport(400, report))
	if !slices.Equal(effectKinds(effects), []EffectKind{EffectRefuse}) ||
		effects[0].Refuse.Status != 409 || effects[0].Refuse.Code != "RETURN_REFUSED" {
		t.Fatalf("review at step 4 naming return to step 5: refusal %q, effects %v, task at %d; want 409 RETURN_REFUSED only",
			refusalOf(effects), effectKinds(effects), next.Tasks[0].At)
	}
	if !reflect.DeepEqual(next, want) {
		t.Fatal("the refused return changed workflow state beyond recording its spent key")
	}

	report.ReturnTo = 3
	next, effects = Step(start, NewReport(400, report))
	if next.Tasks[0].At != 3 || !endsFailed(effects) || refusalOf(effects) != "" {
		t.Fatalf("review at step 4 naming return to step 3: refusal %q, effects %v, task at %d; want a failed run and return to step 3",
			refusalOf(effects), effectKinds(effects), next.Tasks[0].At)
	}
}

func TestAFailingRerunAtTheMergeOnWorkOnMainPassesTheRun(t *testing.T) {
	t.Parallel()
	start := with(mergedAtMerge(), func(s *State) {
		s.Tasks[0].Reruns = []int64{3}
		s.Runs = append(s.Runs, run(3, Tester, cTester, 2))
	})
	fail := testerPass()
	fail.Key, fail.Entry, fail.Verdict, fail.Summary = "tester-rerun", 2, VerdictFail, "fails"
	next, effects := Step(start, NewReport(500, fail))
	task := next.Tasks[0]
	passed := slices.ContainsFunc(effects, func(e Effect) bool {
		return e.Kind == EffectEndStep && e.Step.Result == ResultPassed && e.Step.Place == 3
	})
	if task.At != 6 || len(task.Reruns) != 0 || !passed || endsFailed(effects) {
		t.Fatalf("after the failing rerun on merged work the task is at %d with reruns %v, emitting %v (refused %q); want it at its merge (6), no reruns, and the tester's run ended passed",
			task.At, task.Reruns, effectKinds(effects), refusalOf(effects))
	}
}

func TestAWidenedEventOfAPassedTaskOnMainMovesNothing(t *testing.T) {
	t.Parallel()
	start := with(atReviewing("", ""), func(s *State) {
		s.Tasks[0].State, s.Tasks[0].PullState = TaskPassed, PullRequestMerged
		s.Rows[3] = completedReviewRow(VerdictPass, DecisionApproved)
		s.PullRequest.Approval = Approval{Yes: true, Head: "h2"}
	})
	next, effects := Step(start, NewPullRequest(600, PullRequestEvent{Task: "a", PullRequest: start.PullRequest, Cause: "synchronize"}))
	before, task := start.Tasks[0], next.Tasks[0]
	if task.At != before.At || task.State != before.State || task.Pass != before.Pass {
		t.Fatalf("after the widened event the passed task on main is at %d, %s, pass %d, emitting %v; want it as it was: at %d, %s, pass %d",
			task.At, task.State, task.Pass, effectKinds(effects), before.At, before.State, before.Pass)
	}
}
