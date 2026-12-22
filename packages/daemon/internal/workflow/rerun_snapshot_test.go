package workflow

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAReplacementAtTheMergeDoesNotStrandTheTesterStart(t *testing.T) {
	t.Parallel()
	const key, repo = "LEGION-208", "sjawhar/legion"
	r := newRetroRig(t)
	r.root(t, phase.Admitted)
	seedStepsPlan(t, r.pool, key, 1, "implementer", "tester", "reviewer")
	r.runTo(t, key, phase.Reviewing)
	approvesReviewOf(t, r.pool, r.engine, key)
	issueStandsIn(t, r.pool, key, phase.Merging)
	binding := issueOf(t, r.pool, r.engine, key).LiveSlotBinding()
	if binding == nil || binding.PullRequest != 42 || binding.Head != headOne {
		t.Fatalf("before replacing #42, binding = %+v; want the approval at %s", binding, headOne)
	}
	msEndMergeRun(t, r, key)
	seedRecord(t, r.pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `update pull_requests set state = 'closed' where repo = $1 and number = 42`, repo)
		return err
	})
	before := taskOf(t, r.pool, r.engine, key)
	old := taskRoleRun(t, r.pool, r.engine, key, before.Task, claim.RoleTester)
	r.at(time.Hour)
	mustSpend(t, "#43 opened at a new head", r.apply("replacement-opened", intake.PullRequestOpened{
		Repo: repo, Number: 43, Branch: claim.IssueBranch(key), Base: "main", HeadSHA: headTwo, UpdatedAt: r.engine.Now(),
	}))
	after := taskOf(t, r.pool, r.engine, key)
	if after.Place != before.Place || after.MergePull != 43 || len(after.Reruns) == 0 || after.Reruns[0] != 2 {
		t.Fatalf("after replacing #42 with #43, task = %+v; want the same merge with the tester first in the rerun", after)
	}
	assertClaimableTesterRerun(t, r, key, old.Entry.Entry)
}

func TestAMergeRerunAfterAPlanRevisionDoesNotWaitForTheOldApprovalSlot(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	r := approvedAtItsMerge(t, key)
	issue := issueOf(t, r.pool, r.engine, key)
	if issue.LiveSlotBinding() == nil {
		t.Fatal("the original plan reached its merge without an approval slot binding")
	}
	mustTake(t, "the owner stops task a", r.apply("stop", ownersStop(t, issue, "a")))
	change := ownersPlan(t, key, issue.Generation, 3, givenTask(t, "Build the widget.", "implementer", "tester"))
	change.Plan.ArtifactID = "plan-artifact"
	mustTake(t, "the owner replaces task a's review step with testing", r.apply("version-3", change))
	if got := taskOf(t, r.pool, r.engine, key); got.PlanVersion != 3 || got.Place != stepPlace(1) {
		t.Fatalf("task after changing its plan = %+v; want version 3 at implementation", got)
	}
	r.walkTo(t, key, phase.Merging)
	old := taskRoleRun(t, r.pool, r.engine, key, "a", claim.RoleTester)
	moveHeadAtMerge(t, r)
	assertClaimableTesterRerun(t, r, key, old.Entry.Entry)
}

func TestAMergeRerunAfterAReviewFailureOnMainDoesNotWaitForAnApprovalSlot(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	r := newRetroRig(t)
	r.root(t, phase.Admitted)
	seedStepsPlan(t, r.pool, key, 1, "implementer", "tester", "reviewer")
	r.runTo(t, key, phase.Reviewing)
	linkDeploy(t, r.pool, r.apply, key, "", 2, "fix/deploy")
	pr := recordedPR(t, r.pool, key)
	pr.State = record.PullRequestMerged
	seedPR(t, r.pool, pr)
	report := reviewCompletion(t, r.pool, key, headOne, "fail")
	report.Report = "The merged widget fails."
	mustTake(t, "the reviewer reports a failure of merged work", r.apply("failed-on-main", report))
	issueStandsIn(t, r.pool, key, phase.Merging)
	old := taskRoleRun(t, r.pool, r.engine, key, "a", claim.RoleTester)
	seedRecord(t, r.pool, func(tx pgx.Tx) error {
		return r.engine.store.SetTaskReruns(t.Context(), tx, key, 1, "a", []int64{2}, "the checks changed")
	})
	applyInTx(t, r.pool, r.engine, func(ctx context.Context, tx pgx.Tx) error {
		return r.engine.coreEvents.Settle(ctx, tx, key, "resume-stale-test")
	})
	assertClaimableTesterRerun(t, r, key, old.Entry.Entry)
}

func assertClaimableTesterRerun(t *testing.T, r *retroRig, key string, previousEntry int64) {
	t.Helper()
	issueStandsIn(t, r.pool, key, phase.Merging)
	if binding := issueOf(t, r.pool, r.engine, key).LiveSlotBinding(); binding != nil {
		t.Fatalf("issue still has a slot binding: %+v", binding)
	}
	for _, row := range rowsSince(t, r.pool, key, string(record.OutboxKindSupervise), 0) {
		start := decodeSupervise(t, row)
		if start.Op != "start" || start.Role != claim.RoleTester || start.Entry <= previousEntry {
			continue
		}
		branches := issueOutboxOf(t, r.pool, key, string(record.OutboxKindIssueBranch))
		seedRecord(t, r.pool, func(tx pgx.Tx) error {
			// The test's pull request already supplies the branch that the outbox would create.
			for _, branch := range branches {
				if err := r.engine.store.FinishOutbox(t.Context(), tx, branch.id, ""); err != nil {
					return err
				}
			}
			// The engine fixture has no admission pass. Take back the slot as admission does.
			if err := r.engine.store.ReleaseSlot(t.Context(), tx, key); err != nil {
				return err
			}
			_, claimed, err := r.engine.store.ClaimRow(t.Context(), tx, row.id, row.nextAt, time.Minute)
			if err != nil {
				return err
			}
			if start.Phase != phase.Testing || start.NeedsSlot || !claimed {
				t.Fatalf("tester rerun %d: phase=%s needsSlot=%t claimed=%t; want testing and claimable without a slot", row.id, start.Phase, start.NeedsSlot, claimed)
			}
			return nil
		})
		return
	}
	t.Fatalf("no tester start for an entry after %d", previousEntry)
}

func TestAReviewerRerunTakesTheNewPullRequestHead(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	r := newRetroRig(t)
	if _, err := r.pool.Exec(t.Context(), `alter table run_retros alter column task_attestations set default true`); err != nil {
		t.Fatalf("enable attestations for new runs in this fixture: %v", err)
	}
	r.root(t, phase.Admitted)
	seedStepsPlan(t, r.pool, key, 1, "implementer", "reviewer")
	r.runTo(t, key, phase.Reviewing)
	assertAttestationRun(t, r.pool, key, 1)
	approvesReviewOf(t, r.pool, r.engine, key)
	issueStandsIn(t, r.pool, key, phase.Merging)
	before := taskOf(t, r.pool, r.engine, key)
	old := taskRoleRun(t, r.pool, r.engine, key, before.Task, claim.RoleReviewer)
	if before.JoinedHead != headOne || !slices.Equal(old.AttestationPulls, []record.AttestationPull{{Repo: "sjawhar/legion", Number: 42, Head: headOne}}) {
		t.Fatalf("the original review did not read %s: task joined head = %q, launch snapshot = %+v", headOne, before.JoinedHead, old.AttestationPulls)
	}
	starts := len(startsIn(t, r.pool, key, claim.RoleReviewer, phase.Reviewing))

	moveHeadAtMerge(t, r)

	after := taskOf(t, r.pool, r.engine, key)
	if after.Place != before.Place || !slices.Equal(after.Reruns, []int64{2}) {
		t.Fatalf("after moving the head, task stands at %+v with reruns %v; want the same merge %+v with the review step rerunning", after.Place, after.Reruns, before.Place)
	}
	if after.JoinedHead != before.JoinedHead || after.PassedHead != before.PassedHead {
		t.Errorf("moving the head changed the task's joined/passed heads from %q/%q to %q/%q", before.JoinedHead, before.PassedHead, after.JoinedHead, after.PassedHead)
	}
	run := taskRoleRun(t, r.pool, r.engine, key, before.Task, claim.RoleReviewer)
	if run.Entry.Entry <= old.Entry.Entry {
		t.Fatalf("reviewer entry = %d; want a new entry after %d", run.Entry.Entry, old.Entry.Entry)
	}
	want := []record.AttestationPull{{Repo: "sjawhar/legion", Number: 42, Head: headTwo}}
	if !slices.Equal(run.AttestationPulls, want) {
		t.Errorf("reviewer rerun snapshot = %+v, want %+v", run.AttestationPulls, want)
	}
	got := startsIn(t, r.pool, key, claim.RoleReviewer, phase.Reviewing)
	if len(got) != starts+1 {
		t.Fatalf("reviewer starts = %d, want %d after the head move", len(got), starts+1)
	}
	if work := got[starts].Task; !strings.Contains(work, "sjawhar/legion#42 at "+headTwo) || strings.Contains(work, "sjawhar/legion#42 at "+headOne) {
		t.Errorf("reviewer rerun task did not name #42 at %s only: %q", headTwo, work)
	}
}

func TestAResumedMergerNeedsACompletionForALinkedPullRequest(t *testing.T) {
	t.Parallel()
	const key, repo, number = "LEGION-208", "acme/widgets", 77
	for _, tc := range []struct {
		name     string
		decision record.ReviewDecision
		merges   bool
	}{
		{name: "no entry", decision: record.ReviewDecision{Head: headOne}},
		{name: "GitHub review", decision: record.ReviewDecision{Head: headOne, Entry: 7, Review: 901}},
		{name: "person", decision: record.ReviewDecision{Head: headOne, Entry: 7, Person: true}},
		{name: "completion at a stale head", decision: record.ReviewDecision{Head: headTwo, Entry: 7}},
		{name: "completion at this head", decision: record.ReviewDecision{Head: headOne, Entry: 7}, merges: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := approvedAtItsMerge(t, key)
			tc.decision.State = "approved"
			seedPR(t, r.pool, record.PullRequest{Issue: key, Repo: repo, Number: number, Branch: "fix/side",
				Base: "main", State: record.PullRequestOpen, HeadSHA: headOne, ReviewDecision: &tc.decision})
			seedRecord(t, r.pool, func(tx pgx.Tx) error {
				return record.NewStore().ReplacePullRequestLinks(t.Context(), tx, key, []record.PullRequestLink{{Repo: repo, Number: number}})
			})

			work := resumeOf(t, r.pool, r.engine, key)
			_, linked, found := strings.Cut(work, "acme/widgets#77 (")
			instruction, _, ended := strings.Cut(linked, ")")
			if !found || !ended || strings.Contains(instruction, "merge it too") != tc.merges ||
				strings.Contains(instruction, "do not merge it") == tc.merges {
				t.Fatalf("resumed merger task = %q; want linked pull request acme/widgets#77 with merge allowed = %t", work, tc.merges)
			}
		})
	}
}
