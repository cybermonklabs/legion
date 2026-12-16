package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The merge moves the issue from merging into verifying while the retro beside the merge is open,
// and the retro goes on there: the merge leaves the run's run_retros row open and drops nothing of
// the retro, so the start of the retro the sign-off queued for the implementer is still queued
// after the merge, with the same task. The retro's report is then taken while the issue verifies:
// it ends the row passed by the report, and the issue stays in verifying. That such a start still
// reaches the implementer while the issue verifies is the daemon's to show, where the outbox's
// fence of the start runs (internal/daemon's
// TestARetroStartReachesTheImplementerWhileTheIssueVerifies).
func TestARetroBesideTheMergeKeepsItsTaskWhileTheIssueVerifies(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	r := newRetroRig(t)
	r.root(t, phase.Admitted)
	r.runTo(t, key, phase.Merging)
	starts := retroStartsOf(supervisesSince(t, r.pool, key, 0))
	if len(starts) != 1 || starts[0].Role != claim.RoleImplementer || starts[0].RetroRun != 1 {
		t.Fatalf("starts of the retro at the sign-off = %+v, want the implementer's one of run 1", starts)
	}

	r.apply("merged-42", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42"})
	verifying := issueRecord(t, r.pool, key)
	if verifying.Phase != phase.Verifying {
		t.Fatalf("%s after its merge stands in %s, want verifying: the merge moves it there while the retro runs", key, verifying.Phase)
	}
	if row, _ := runRetroOf(t, r.pool, key, 1); !row.open() {
		t.Fatalf("the run_retros row after the merge = %+v, want the retro beside the merge still open", row)
	}
	if again := retroStartsOf(supervisesSince(t, r.pool, key, 0)); len(again) != 1 || again[0].Task != starts[0].Task {
		t.Fatalf("starts of the retro after the merge = %+v, want the sign-off's one, still queued", again)
	}

	if result := r.report(t, key, 1); result.Refusal != nil {
		t.Fatalf("the retro's report while %s verifies was refused: %+v", key, result.Refusal)
	}
	if row, _ := runRetroOf(t, r.pool, key, 1); row.ended == nil || row.outcome != record.RetroOutcomePassed || row.endedBy != record.RetroEndReport {
		t.Fatalf("the run_retros row after the report = %+v, want it ended passed by the report", row)
	}
	issueStandsIn(t, r.pool, key, phase.Verifying)
}

// A next change started while run 1's retro beside the merge is open ends that retro stopped by
// its own cause, the next change's start (EndOpenRetro with record.RetroEndNextChange), as a
// todo that takes the issue into a new run ends one: the change is new work of generation 2, whose
// issue takes no task of run 1's retro, so the retro does not stay open beside it until its bound.
// LEGION-208 walks into merging, which opens the retro of run 1, merges into verifying with the
// retro still open, and a check that fails after the merge starts the next change at the read an
// hour after the merge (changeDue). Generation 2 then holds no open retro of run 1, or of any run,
// and a late report of run 1's retro is refused naming its end in the cause's words. Its control:
// StartNextChange without its call of EndOpenRetro, under which run 1's retro is still open
// in generation 2.
func TestANextChangeEndsTheOpenRetroBesideTheMergeOfTheRunBefore(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	r := newRetroRig(t)
	r.root(t, phase.Admitted)
	// The merge's base branch is what a read's basis is held to (record.CloseFacts).
	seedPR(t, r.pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/" + key, Base: "main", HeadSHA: headOne, Failing: []string{}})
	r.runTo(t, key, phase.Merging)
	r.apply("merged-42", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42", HeadSHA: headOne, MergedAt: retroOpened})
	issueStandsIn(t, r.pool, key, phase.Verifying)
	if row, _ := runRetroOf(t, r.pool, key, 1); !row.open() {
		t.Fatalf("the run_retros row of run 1 in verifying = %+v, want the retro beside the merge open", row)
	}

	r.at(time.Hour + time.Minute)
	r.readChecks("read-the-fail:"+key, key, 1, failing("c-after", "merge-42"))
	if changed := issueRecord(t, r.pool, key); changed.Generation != 2 || changed.NextChange != 2 {
		t.Fatalf("%s after the read of the failed check = generation %d, next change %d; want the next change, generation 2", key,
			changed.Generation, changed.NextChange)
	}
	row, found := runRetroOf(t, r.pool, key, 1)
	if !found || row.open() || row.outcome != record.RetroOutcomeStopped || row.endedBy != record.RetroEndNextChange {
		t.Fatalf("the run_retros row of run 1 after the next change = %+v (found %t), want its retro ended stopped by %q", row, found, record.RetroEndNextChange)
	}
	for _, run := range runRetrosOf(t, r.pool, key) {
		if run.open() {
			t.Fatalf("the run_retros rows of %s in generation 2 = %+v, want no open retro", key, runRetrosOf(t, r.pool, key))
		}
	}
	const words = "when a next change of the issue started"
	if result := r.report(t, key, 1); refusalCode(result) != "RETRO_NOT_OPEN" || !strings.Contains(result.Refusal.Message, words) {
		t.Fatalf("a late report of run 1's retro after the next change = %+v, want RETRO_NOT_OPEN naming its end %q", result.Refusal, words)
	}
}
