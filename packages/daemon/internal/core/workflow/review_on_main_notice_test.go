package workflow

import (
	"slices"
	"testing"
)

func TestARecordedReviewFailureOnMainSendsAnInformationalNotice(t *testing.T) {
	t.Parallel()
	start := atReviewing("", "")
	start.Rows[3] = completedReviewRow(VerdictFail, DecisionChangesRequested)
	start.Tasks[0].PullState, start.Tasks[0].PullHead = PullRequestMerged, start.PullRequest.Head
	start.PullRequest.State = PullRequestMerged
	fact := NewPullRequest(300, PullRequestEvent{Task: "a", PullRequest: start.PullRequest, Cause: "synchronize"})
	next, effects := Step(start, fact)
	if got := effectKinds(effects); !slices.Equal(got, []EffectKind{EffectNotice, EffectRoleMessage}) {
		t.Fatalf("recorded review failure on main sent %v, want a notice to the owner and a message to the reviewer", got)
	}
	n := effects[0].Notice
	if n.Kind != NoticeReviewFailureOnMain || n.To != start.Owner || n.Task != "a" || n.Place != 4 ||
		n.ReviewFailure == nil || n.ReviewFailure.Pull != (PullRead{Repo: "o/r", Number: 7, Head: "h2"}) ||
		!slices.Equal(n.ReviewFailure.FailedTasks, []string{"a"}) {
		t.Errorf("owner notice = %+v; want notice of the failed review of o/r#7 at h2 for task a", n)
	}
	if m := effects[1].Message; m.To != cReviewer || m.Role != Reviewer {
		t.Errorf("notice addressed to claim %q role %q, want %q / %q", m.To, m.Role, cReviewer, Reviewer)
	}
	if want := (Told{Kind: ToldFailureOnMain, Key: "LEG-7:3:a:1:0:task a's pull request:h2"}); !slices.Contains(next.Told, want) {
		t.Errorf("told marks = %+v, want %+v", next.Told, want)
	}
	if next.Tasks[0].At != 4 || next.Tasks[0].Pass != 0 {
		t.Errorf("pull request observation moved the task: %+v", next.Tasks[0])
	}
	if _, again := Step(next, fact); len(again) != 0 {
		t.Errorf("repeated observation sent more effects: %v", effectKinds(again))
	}
}

func TestAReviewFailureOnMainDoesNotRejoinItsAttester(t *testing.T) {
	t.Parallel()
	start := msIntegration(PullRequestMerged, ReviewDecision{}, nil)
	start.PullRequest.State = PullRequestMerged
	start.Tasks[1].PullState, start.Tasks[1].PullHead = PullRequestMerged, "c1"
	report := msReviewerReport("c", "c1", "failed-merged-review", VerdictFail)
	report.FailedTasks = []string{"a"}
	next, effects := Step(start, NewReport(300, report))
	if a := taskIn(t, next, "a"); a.State == TaskRunning || a.Pass != 0 {
		t.Errorf("input returned after a failure on main: %+v", a)
	}
	if c := taskIn(t, next, "c"); c.Wait != "" || c.At != 2 || c.State != TaskVerifying || c.JoinAttempt != 1 || c.Pass != 0 {
		t.Errorf("attester on main = %+v; want it to take its merge without another pass or join", c)
	}
	if row := rowAt(next.Rows, "c", 1, Reviewer); row.Completed == 0 || row.Commit != "c1" || row.Verdict != VerdictFail ||
		row.Decision.State != DecisionChangesRequested {
		t.Errorf("review row = %+v; want the completed failure at c1", row)
	}
	if len(next.Evidence) != 0 || slices.Contains(effectKinds(effects), EffectJoin) {
		t.Errorf("a review failure of work already on main should not change the input's attestation or rejoin: evidence=%+v, effects=%v",
			next.Evidence, effectKinds(effects))
	}
	if !slices.ContainsFunc(effects, func(e Effect) bool {
		return e.Kind == EffectNotice && e.Notice.Kind == NoticeReviewFailureOnMain &&
			e.Notice.ReviewFailure != nil && slices.Equal(e.Notice.ReviewFailure.FailedTasks, []string{"c"})
	}) {
		t.Errorf("want an on-main failure notice for attester c, got %v", effectKinds(effects))
	}
}

func TestAnAttesterThatReturnedAnInputCanRejoinAfterMerging(t *testing.T) {
	t.Parallel()
	start := msIntegration(PullRequestOpen, ReviewDecision{}, nil)
	report := msReviewerReport("c", "c1", "failed-open-review", VerdictFail)
	report.FailedTasks = []string{"a"}
	waiting, effects := Step(start, NewReport(300, report))
	i := slices.IndexFunc(effects, func(e Effect) bool { return e.Kind == EffectOweTask && e.Owe.Task == "a" })
	if i < 0 || taskIn(t, waiting, "c").Wait != WaitAttestation {
		t.Fatalf("the open review did not return a and leave c waiting: %v", effectKinds(effects))
	}
	waiting.Tasks[1].PullState = PullRequestMerged
	waiting.PullRequest = msOwnPull(PullRequestOpen, "a", "a1")
	owe := effects[i].Owe
	repair := Report{Key: "a-reported-again", Task: "a", Claim: owe.Claim, Role: Implementer, Generation: 3, Serving: 3,
		Entry: owe.Entry, Commit: "a1", Body: implBody, Record: "rec-a", Version: 1, Session: "s-impl-a"}
	next, effects := Step(waiting, NewReport(400, repair))
	if a := taskIn(t, next, "a"); a.State != TaskPassed || a.PassedHead != "a1" {
		t.Fatalf("input a did not pass again at the same head: %+v", a)
	}
	if !slices.ContainsFunc(effects, func(e Effect) bool {
		return e.Kind == EffectJoin && e.Join.Task == "c" && e.Join.Attempt == 2
	}) {
		t.Errorf("c did not rejoin the input that it had already sent back before merging: %v", effectKinds(effects))
	}
}
