package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A merge event with no merged_at counts in the run. The head's last update is not its merge
// time. The same accepted merge must remain eligible at a leave, also when it is linked rather
// than the issue's own pull request and has no own merge snapshot.
func TestALinkedMergeWithNoMergeTimeOpensItsCheckAtADone(t *testing.T) {
	t.Parallel()
	const child = "LEGION-209"
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	r.member(t, child, "LEGION-208", phase.Admitted, 43)
	r.runTo(t, child, phase.Merging)
	r.seq++
	mustSpend(t, "the link of "+linkedPR, r.apply("link-6990", linkEvent(t, r.pool, child, "LEGION-208", r.seq, deployLink)))
	mustSpend(t, "the read of "+linkedPR+" open at an older head", r.apply("read-6990", linkRead(child, deployLink.Repo, deployLink.Number, record.PullRequestOpen, "fix/deploy")))

	r.at(time.Hour)
	mustSpend(t, "the merge event without merged_at", r.apply("merge-6990-no-time", deployMerged))
	if pr := storedPullRequest(t, r.pool, deployLink.Repo, deployLink.Number); pr == nil || pr.State != record.PullRequestMerged || !pr.MergedAt.IsZero() {
		t.Fatalf("premise: the event left %+v, want the linked pull request recorded merged without a known merge time", pr)
	}
	r.at(2 * time.Hour)
	r.person(t, child, "done")
	if check := productionCheck(t, r.pool, child); check == nil || check.Repo != deployLink.Repo || check.Number != deployLink.Number || check.MergeSHA != deployMerged.MergeSHA {
		t.Fatalf("after a done with one accepted linked merge and no own merge, check=%+v, want %s at %s; its older head update must not turn the accepted merge into an earlier-run merge", check, linkedPR, deployMerged.MergeSHA)
	}

	t.Run("a persisted legacy merge keeps its ordering fallback", func(t *testing.T) {
		t.Parallel()
		r := newRetroRig(t)
		r.root(t, phase.Implementing)
		r.member(t, child, "LEGION-208", phase.Admitted, 43)
		r.runTo(t, child, phase.Merging)
		legacy := deployLink
		legacy.Number = 6991
		r.seq++
		mustSpend(t, "the links of acme/deploy#6990 and #6991",
			r.apply("linked-merges", linkEvent(t, r.pool, child, "LEGION-208", r.seq, deployLink, legacy)))
		mustSpend(t, "the read of "+linkedPR+" open",
			r.apply("read-6990", linkRead(child, deployLink.Repo, deployLink.Number, record.PullRequestOpen, "fix/deploy")))
		known := deployMerged
		known.MergedAt = retroOpened.Add(time.Hour)
		r.at(time.Hour)
		mustSpend(t, "the competing merge with a known merged_at", r.apply("merged-6990", known))

		// An earlier release persisted this merged row without merged_at. Its later head update
		// orders it after #6990, but supplies no time for deciding whether it belongs to the run.
		changed := retroOpened.Add(2 * time.Hour)
		seedPR(t, r.pool, record.PullRequest{State: record.PullRequestMerged, Issue: child, Repo: legacy.Repo, Number: legacy.Number,
			Branch: "fix/deploy-legacy", Base: "main", HeadSHA: "head-6991", MergeSHA: "merge-6991", HeadUpdatedAt: changed, Failing: []string{}})
		if pr := storedPullRequest(t, r.pool, legacy.Repo, legacy.Number); pr == nil || pr.State != record.PullRequestMerged ||
			!pr.MergedAt.IsZero() || !pr.HeadUpdatedAt.Equal(changed) || !pr.HeadUpdatedAt.After(known.MergedAt) {
			t.Fatalf("premise: persisted legacy merge=%+v, want no merged_at and head_updated_at %s after competing merged_at %s",
				pr, changed, known.MergedAt)
		}
		if issue := issueRecord(t, r.pool, child); issue.Merge.Merged() {
			t.Fatalf("premise: the issue has merge snapshot %+v, want none while its own pull request is still open", issue.Merge)
		}

		r.at(3 * time.Hour)
		r.person(t, child, "done")
		if check := productionCheck(t, r.pool, child); check == nil || check.Repo != legacy.Repo || check.Number != legacy.Number || check.MergeSHA != "merge-6991" {
			t.Fatalf("after a done with competing known-time and legacy merges, check=%+v, want %s#%d at merge-6991; ordering must retain MergeMadeAt's HeadUpdatedAt fallback",
				check, legacy.Repo, legacy.Number)
		}
	})
}
