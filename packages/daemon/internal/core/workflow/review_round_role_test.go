package workflow

import "testing"

func TestConfiguredReviewApprovalWaitsForMergeState(t *testing.T) {
	t.Parallel()
	start := reviewStepTask(2)
	start.PullRequest = pull(func(pr *PullRequest) {
		pr.Task = "d"
		pr.MergeState = ""
	})
	next, effects := Step(start, NewReport(200, auditorOn("d", VerdictPass)))
	if code := refusalOf(effects); code != "" {
		t.Fatalf("completion was refused: %s", code)
	}
	if place := next.Tasks[0].At; place != 2 {
		t.Errorf("approval moved to step %d before GitHub gave a merge state; want step 2", place)
	}
	if d := rowAt(next.Rows, "d", 2, "auditor").Decision; d.State != DecisionApproved || d.Head != "h2" {
		t.Errorf("decision = %+v; want approval at h2 while waiting", d)
	}
	if !RoundReadOwed(next, "d", PullRequestKey{Repo: "o/r", Number: 7}) {
		t.Error("the configured review's approval did not owe a merge-state read for o/r#7")
	}
	answer := next.PullRequest
	answer.MergeState = MergeStateClean
	next, effects = Step(next, NewPullRequest(201, PullRequestEvent{Task: "d", PullRequest: answer, Cause: CauseMergeState}))
	if place := next.Tasks[0].At; place != 3 {
		t.Errorf("clean answer left the configured review at step %d; want checker at step 3", place)
	}
	for _, e := range effects {
		if e.Kind == EffectEndStep && e.Step.Task == "d" && e.Step.Place == 2 && e.Step.Role == "auditor" &&
			e.Step.Entry == 1 && e.Step.Result == ResultPassed {
			return
		}
	}
	t.Error("clean answer did not end the auditor's entry with a pass")
}

func TestConfiguredReviewRecordsConflictAnswerDuringVerification(t *testing.T) {
	t.Parallel()
	start := reviewStepTask(2)
	start.PullRequest = pull(func(pr *PullRequest) {
		pr.Task, pr.ConflictingHead = "d", "h2"
		pr.MergeState = "dirty"
	})
	report := auditorOn("d", VerdictPass)
	report.Record, report.Version = "rec-audit", 1
	next, effects := Step(start, NewReport(200, report))
	if code := refusalOf(effects); code != "" {
		t.Fatalf("completion was refused: %s", code)
	}
	key := PullRequestKey{Repo: "o/r", Number: 7}
	asked := false
	for _, e := range effects {
		if e.Kind == EffectReadMergeState && e.Read == key {
			asked = true
		}
	}
	if !asked {
		t.Errorf("confirmed conflict did not request a merge-state read for o/r#7: %v", effectKinds(effects))
	}
	if got := rowAt(next.Rows, "d", 2, "auditor").Decision.Deferred; got.Head != "h2" || got.Record != "rec-audit" {
		t.Fatalf("confirmed conflict deferred %+v; want a read at h2 for rec-audit", got)
	}
	next.Tasks[0].Wait = WaitVerifying
	answer := next.PullRequest
	answer.MergeState, answer.ConflictingHead = MergeStateClean, ""
	notReady, effects := Step(next, NewPullRequest(201, PullRequestEvent{Task: "d", PullRequest: answer, Cause: CauseMergeState}))
	if got := rowAt(notReady.Rows, "d", 2, "auditor").Decision.Deferred; got.Head != "h2" || len(effects) != 0 {
		t.Fatalf("answer without mergeability cleared the deferred read or emitted effects: %+v, %v", got, effectKinds(effects))
	}
	answer.Mergeability = MergeabilityMergeable
	answered, effects := Step(notReady, NewPullRequest(202, PullRequestEvent{Task: "d", PullRequest: answer, Cause: CauseMergeState}))
	if got := rowAt(answered.Rows, "d", 2, "auditor").Decision.Deferred; got != (DeferredStuck{}) {
		t.Errorf("mergeable answer left the read deferred: %+v", got)
	}
	if task := answered.Tasks[0]; task.At != 2 || task.Wait != WaitVerifying || len(effects) != 0 {
		t.Errorf("mergeable answer moved the task during verification: step %d, wait %q, effects %v", task.At, task.Wait, effectKinds(effects))
	}
}

func TestConfiguredReviewDecidesTheLinkedHeadAtLaunch(t *testing.T) {
	t.Parallel()
	start := reviewStepTask(2)
	start.Tasks[0].Line = append(start.Tasks[0].Line, LineStep{Phase: Merging, Role: Merger})
	start.PullRequest = pull(func(pr *PullRequest) { pr.Task = "d" })
	start.Runs[1].LinkedPulls = []PullRead{{Repo: "acme/widgets", Number: 9, Head: "l1"}}
	start.Linked = []PullRequest{{Repo: "acme/widgets", Number: 9, Head: "l2", State: PullRequestOpen, MergeState: MergeStateClean}}
	next, effects := Step(start, NewReport(200, auditorOn("d", VerdictPass)))
	if code := refusalOf(effects); code != "" {
		t.Fatalf("completion was refused: %s", code)
	}
	if d := next.Linked[0].Decision; d.State != "" {
		t.Errorf("the new configured review inherits a linked decision: %+v", d)
	}
	if place := next.Tasks[0].At; place != 2 {
		t.Errorf("review moved to step %d despite the link's different head; want step 2", place)
	}
	for _, e := range effects {
		if e.Kind == EffectOweTask && e.Owe.Role == "auditor" && e.Owe.Task == "d" && e.Owe.Place == 2 && e.Owe.Entry == 2 {
			return
		}
	}
	t.Errorf("the changed link did not start the auditor's entry 2: %v", effectKinds(effects))
}

func TestReviewSnapshotMatchesLinkedRepositoryIgnoringCase(t *testing.T) {
	t.Parallel()
	start := reviewing(ReviewDecision{}, pull(nil))
	start.Runs[len(start.Runs)-1].LinkedPulls = []PullRead{{Repo: "acme/widgets", Number: 9, Head: "l1"}}
	start.Linked = []PullRequest{{Repo: "Acme/Widgets", Number: 9, Head: "l1", State: PullRequestOpen, MergeState: MergeStateClean}}
	next, effects := Step(start, NewReport(200, reviewerCompletion(VerdictPass)))
	if code := refusalOf(effects); code != "" {
		t.Fatalf("completion was refused: %s", code)
	}
	if d := next.Linked[0].Decision; d.State != DecisionApproved || d.Head != "l1" || d.Entry != 1 {
		t.Errorf("Acme/Widgets#9 decision = %+v; want approval at l1 from the acme/widgets#9 launch snapshot", d)
	}
	if phase := standing(next.Tasks[0]); phase != Retro {
		t.Errorf("phase = %s; want retro after the same repository, number and head settle", phase)
	}
}
