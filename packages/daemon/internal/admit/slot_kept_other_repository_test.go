package admit

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A linked acme/deploy#42 is not the sjawhar/legion#42 whose approval binds the issue's slot.
// Recording it must end the binding without moving the retro or replacing its queued start,
// and release the slot to the waiting issue.
func TestANewPullRequestOfAnotherRepositoryWithTheBoundNumberEndsTheBinding(t *testing.T) {
	t.Parallel()
	const work, competitor, own, deploy = pathsChild, "LEGION-300", "sjawhar/legion", "acme/deploy"
	pool, admission := migratedPool(t), pwAdmission(t, 1)
	kept := reviewedRoot(t, pool, work, 0)
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		if changed, err := records.CorrectIssueRepository(t.Context(), tx, work, own, "main", own, fixedNow); err != nil || !changed {
			t.Fatalf("seed %s in %s: changed %t, error %v", work, own, changed, err)
		}
		if err := records.MovePullRequest(t.Context(), tx, "acme/widgets", 42, own); err != nil {
			t.Fatalf("seed %s's pull request as %s#42: %v", work, own, err)
		}
	})
	competing(t, pool, competitor)
	approval := pwReview("APPROVED", "the change is right")
	approval.Repo = own
	pwApplied(t, pool, admission, "github", "approval-"+work, approval)
	standsIn(t, pool, work, phase.Accepting, "the approval of the own pull request moves it to acceptance")
	assertLiveApproval(t, pool, work, record.SlotBinding{Tree: work, Generation: 1, Task: "default", PullRequest: 42, Head: "head-42",
		ReviewEntry: 1, ApprovedAt: fixedNow})
	assertSlots(t, pool, []record.Slot{kept})
	assertBindingEndsStartHeld(t, pool, competitor)
	signOffForKeptSlot(t, pool, admission, work)
	id, marked := keptWorkerStart(t, pool, work, claim.RoleImplementer)
	if !marked || !keptDue(t, pool, work, id) {
		t.Fatalf("retro start %d before the link: marked %t, want marked and due on the approved slot", id, marked)
	}
	assertSlots(t, pool, []record.Slot{kept})

	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().ReplacePullRequestLinks(t.Context(), tx, work, []record.PullRequestLink{{Repo: deploy, Number: 42}}); err != nil {
			t.Fatalf("link %s#42 on %s: %v", deploy, work, err)
		}
	})
	pwApplied(t, pool, admission, "github", "linked-42-read", intake.PullRequestLinkReadDone{Issue: work, PullRequestObservation: intake.PullRequestObservation{
		Repo: deploy, Number: 42, State: record.PullRequestOpen, HeadSHA: "deploy-head-42", HeadRepo: deploy, BaseRepo: deploy,
		Branch: "fix-deploy", Base: "main", URL: "https://github.com/acme/deploy/pull/42", UpdatedAt: fixedNow.Add(time.Minute)}})
	standsIn(t, pool, work, phase.Retro, "recording a linked pull request does not move the task")
	if pr := pullRequestOf(t, pool, deploy, 42); pr == nil || pr.Issue != work || pr.HeadSHA != "deploy-head-42" {
		t.Fatalf("recorded %s#42 = %+v, want %s's linked pull request at deploy-head-42", deploy, pr, work)
	}
	if pr := pullRequestOf(t, pool, own, 42); pr == nil || pr.Issue != work || pr.HeadSHA != "head-42" {
		t.Fatalf("%s#42 after the link = %+v, want %s's own at head-42", own, pr, work)
	}
	assertEndedApproval(t, pool, work, "the linked pull request of the bound number in another repository was recorded")
	if got, _ := keptWorkerStart(t, pool, work, claim.RoleImplementer); got != id {
		t.Fatalf("retro starts after the link: got %d, want original start %d unmarked in place", got, id)
	}
	assertBindingEndsStart(t, pool, work, phase.Retro, false)
	assertSlots(t, pool, []record.Slot{{Issue: competitor, Index: 0, AdmittedAt: fixedNow}})
	assertBindingEndsStart(t, pool, competitor, phase.Implementing, true)
}

// pullRequestOf is the record's pull request number of repo, nil for none.
func pullRequestOf(t *testing.T, pool *pgxpool.Pool, repo string, number int) *record.PullRequest {
	t.Helper()
	var pr *record.PullRequest
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		if pr, err = record.NewStore().PullRequestByNumber(t.Context(), tx, repo, number); err != nil {
			t.Fatalf("read pull request %s#%d: %v", repo, number, err)
		}
	})
	return pr
}
