package workflow

import (
	"slices"
	"testing"
)

func TestAStuckReviewThatDoesNotRestartNotifiesTheOwner(t *testing.T) {
	t.Parallel()
	start := reviewing(ReviewDecision{}, pull(func(pr *PullRequest) {
		pr.MergeState, pr.Checks = "behind", headChecksLine
	}))
	next, effects := Step(start, NewReport(200, reviewerCompletion(VerdictPass)))
	if next.Tasks[0].At != 4 || !slices.ContainsFunc(effects, func(e Effect) bool {
		return e.Kind == EffectNotice && e.Notice.Kind == NoticeReviewStuck && e.Notice.To == start.Owner && e.Notice.Task == "a"
	}) {
		t.Fatalf("blocked review at place %d emitted %v; want a review-stuck notice to the owner", next.Tasks[0].At, effectKinds(effects))
	}
	if slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectOweTask && e.Owe.Role == Reviewer }) {
		t.Fatalf("blocked review emitted a new review start: %v", effectKinds(effects))
	}
}

func TestNewWorkRaisesANewReviewRunBeforeTheRoundCanEnd(t *testing.T) {
	t.Parallel()
	start := reviewing(ReviewDecision{}, pull(func(pr *PullRequest) { pr.MergeState = MergeStateUnknown }))
	report := reviewerCompletion(VerdictPass)
	approved, effects := Step(start, NewReport(200, report))
	if refusalOf(effects) != "" || approved.Tasks[0].At != 4 || approved.PullRequest.Approval.Head != "h2" {
		t.Fatalf("first report did not approve h2 and wait in review: approval %+v, effects %v", approved.PullRequest.Approval, effectKinds(effects))
	}
	pending := abGitHub("h2")
	pending.MergeState = MergeStateUnknown
	pending.Pushes = []Push{{Before: "h2", SHA: "h3"}}
	inFlight, effects := Step(approved, abChange(pending, CausePush, false))
	if len(effects) != 0 || inFlight.PullRequest.Head != "h2" {
		t.Fatalf("a push before its head arrived advanced the round: head %s, effects %v", inFlight.PullRequest.Head, effectKinds(effects))
	}
	next, effects := Step(inFlight, abChange(abGitHub("h3"), "synchronize", true))
	entry := requireReviewRestart(t, next, effects)

	stale := keyed(report, "old-entry-at-new-head")
	stale.Commit = "h3"
	if _, effects := Step(next, NewReport(350, stale)); !slices.Equal(refusalCodes(effects), []string{"HANDOFF_STALE_ENTRY"}) {
		t.Fatalf("old entry at h3: got %v, want HANDOFF_STALE_ENTRY", refusalCodes(effects))
	}
	report = keyed(report, "new-review")
	report.Entry, report.Commit = entry, "h3"
	settled, effects := Step(next, NewReport(400, report))
	row := rowAt(settled.Rows, "a", 4, Reviewer)
	if refusalOf(effects) != "" || settled.Tasks[0].At != 5 || row.Decision.Head != "h3" || row.Decision.Entry != entry {
		t.Fatalf("new run did not approve h3 and advance: decision %+v, place %d, effects %v", row.Decision, settled.Tasks[0].At, effectKinds(effects))
	}
}

func TestMissingOrMovedLinkedReadRaisesANewReviewRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, launchHead string
		moveAfterReport  bool
	}{
		{name: "no launch snapshot"},
		{name: "link moved before report", launchHead: "l1"},
		{name: "link moved after report", launchHead: "l1", moveAfterReport: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			linked := PullRequest{State: PullRequestOpen, Repo: "o/r", Number: 9, Head: "l2", MergeState: MergeStateClean}
			start := reviewing(ReviewDecision{}, pull(nil))
			if tc.moveAfterReport {
				linked.Head, linked.MergeState = "l1", MergeStateUnknown
			}
			start.Linked = []PullRequest{linked}
			if tc.launchHead != "" {
				initial := run(4, Reviewer, cReviewer, 1)
				initial.LinkedPulls = []PullRead{{Repo: "o/r", Number: 9, Head: tc.launchHead}}
				start.Runs = putRun(start.Runs, initial)
			}
			report := reviewerCompletion(VerdictPass)
			next, effects := Step(start, NewReport(200, report))
			if tc.moveAfterReport {
				if next.Tasks[0].At != 4 || next.Linked[0].Decision.Head != "l1" || refusalOf(effects) != "" {
					t.Fatalf("the report did not approve l1 and wait on its merge state: decision %+v, effects %v", next.Linked[0].Decision, effectKinds(effects))
				}
				linked.Head, linked.MergeState = "l2", MergeStateClean
				next, effects = Step(next, abChange(linked, "synchronize", true))
			}
			entry := requireReviewRestart(t, next, effects)
			if next.Linked[0].Decision.Head != "" {
				t.Fatalf("new run inherited a linked decision: %+v", next.Linked[0].Decision)
			}
			launched, ok := entryRun(next.Runs, "a", 4, Reviewer)
			if !ok || launched.Entry != entry {
				t.Fatalf("raised review entry %d but kept run %+v", entry, launched)
			}
			launched.LinkedPulls = []PullRead{{Repo: "o/r", Number: 9, Head: "l2"}}
			next.Runs = putRun(next.Runs, launched)
			report = keyed(report, "new-linked-review")
			report.Entry = entry
			settled, effects := Step(next, NewReport(400, report))
			d := settled.Linked[0].Decision
			if refusalOf(effects) != "" || settled.Tasks[0].At != 5 || d.Head != "l2" || d.Entry != entry || d.State != DecisionApproved {
				t.Fatalf("new run did not approve the linked head and advance: decision %+v, place %d, effects %v", d, settled.Tasks[0].At, effectKinds(effects))
			}
		})
	}
}

func requireReviewRestart(t *testing.T, s State, effects []Effect) int64 {
	t.Helper()
	if s.Tasks[0].At != 4 || refusalOf(effects) != "" {
		t.Fatalf("stale approval did not stay in review: place %d, effects %v", s.Tasks[0].At, effectKinds(effects))
	}
	var entry int64
	for _, e := range effects {
		if e.Kind != EffectOweTask || e.Owe.Role != Reviewer {
			continue
		}
		if entry != 0 || e.Owe.Entry <= 1 || e.Owe.Task != "a" || e.Owe.Place != 4 {
			t.Fatalf("review start %+v is not one new entry of task a at place 4", e.Owe)
		}
		entry = e.Owe.Entry
	}
	if entry == 0 {
		t.Fatalf("stale approval raised no new review start: effects %v", effectKinds(effects))
	}
	if slices.ContainsFunc(effects, func(e Effect) bool {
		return e.Kind == EffectNotice && e.Notice.Kind == NoticeReviewStuck
	}) {
		t.Fatalf("restarting the review emitted a review-stuck notice: %v", effectKinds(effects))
	}
	return entry
}

func TestReviewFailureOnMainNotifiesTheArchitect(t *testing.T) {
	t.Parallel()
	start := reviewing(ReviewDecision{}, pull(func(pr *PullRequest) { pr.State = PullRequestMerged }))
	start.Tasks[0].PullNumber, start.Tasks[0].PullState, start.Tasks[0].PullHead = 7, PullRequestMerged, "h2"
	start.Tasks[0].PullRepo = "o/r"
	next, effects := Step(start, NewReport(200, reviewerCompletion(VerdictFail)))
	if refusalOf(effects) != "" || next.Tasks[0].At != 5 {
		t.Fatalf("the merged failure did not advance without returning work: place %d, effects %v", next.Tasks[0].At, effectKinds(effects))
	}
	var notices []Notice
	for _, e := range effects {
		if e.Kind == EffectNotice && e.Notice.Kind == "review-failure-on-main" {
			notices = append(notices, e.Notice)
		}
	}
	if len(notices) != 1 || notices[0].To != owner || notices[0].Task != "a" || notices[0].Place != 4 {
		t.Fatalf("architect's review-failure-on-main notices = %+v, want exactly one for task a at place 4", notices)
	}
	failure := notices[0].ReviewFailure
	if failure == nil || failure.Pull != (PullRead{Repo: "o/r", Number: 7, Head: "h2"}) ||
		!slices.Equal(failure.FailedTasks, []string{"a"}) {
		t.Fatalf("review failure = %+v, want o/r#7 at h2 with failed task a", failure)
	}
}
