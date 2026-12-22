package workflow

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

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
			seedPR(t, r.pool, record.PullRequest{Issue: key, Repo: repo, Number: number, Branch: claim.IssueBranch(key),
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
