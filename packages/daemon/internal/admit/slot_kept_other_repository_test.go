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

// A linked acme/deploy#42 is distinct from the issue's own sjawhar/legion#42.
// Recording it ends the rollback approval metadata, but keeps the run's permit, counted slot
// and queued retro start while the full ceiling holds a competitor that has never started.
func TestALinkedPullRequestOfAnotherRepositoryKeepsTheRunAndItsStart(t *testing.T) {
	t.Parallel()
	const work, competitor, own, deploy = pathsChild, "LEGION-300", "sjawhar/legion", "acme/deploy"
	pool, admission := migratedPool(t), pwAdmission(t, 1)
	kept := reviewedRoot(t, pool, work, 0)
	started := issue(t, pool, work)
	if !record.Continues(started) {
		t.Fatalf("the reviewed run has permit %+v, want permission for its current generation", started.RunPermit)
	}
	permit := started.RunPermit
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
	wantBinding := record.SlotBinding{Tree: work, Generation: 1, Task: "default", PullRequest: 42,
		Head: "head-42", ReviewEntry: 1, ApprovedAt: fixedNow}
	if got := issue(t, pool, work).LiveSlotBinding(); got == nil || got.Tree != wantBinding.Tree ||
		got.Generation != wantBinding.Generation || got.Task != wantBinding.Task || got.PullRequest != wantBinding.PullRequest ||
		got.Head != wantBinding.Head || got.ReviewEntry != wantBinding.ReviewEntry || !got.ApprovedAt.Equal(wantBinding.ApprovedAt) {
		t.Fatalf("approval binding = %+v, want %+v for rollback readers", got, wantBinding)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		var owed bool
		if err := tx.QueryRow(t.Context(), "select slot_binding_owed from issues where key = $1", work).Scan(&owed); err != nil {
			t.Fatalf("read the approval binding's rollback owed flag: %v", err)
		}
		if owed {
			t.Fatal("the approval binding owes a slot, want false for rollback readers")
		}
	})
	assertSlots(t, pool, []record.Slot{kept})
	unstartedAtCeiling(t, pool, competitor)
	signOffForKeptSlot(t, pool, admission, work)
	id, _ := keptWorkerStart(t, pool, work, claim.RoleImplementer)
	onItsSlot(t, pool, work, claim.RoleImplementer, "the queued retro start runs on the slot the run kept")
	assertSlots(t, pool, []record.Slot{kept})

	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().ReplacePullRequestLinks(t.Context(), tx, work, []record.PullRequestLink{{Repo: deploy, Number: 42}}); err != nil {
			t.Fatalf("link %s#42 on %s: %v", deploy, work, err)
		}
	})
	pwApplied(t, pool, admission, "github", "linked-42-read", intake.PullRequestLinkReadDone{Issue: work, Repo: deploy, Number: 42,
		State: record.PullRequestOpen, HeadSHA: "deploy-head-42", HeadRepo: deploy, BaseRepo: deploy, Branch: "fix-deploy", Base: "main",
		URL: "https://github.com/acme/deploy/pull/42", UpdatedAt: fixedNow.Add(time.Minute)})
	standsIn(t, pool, work, phase.Retro, "recording a linked pull request does not move the task")
	if pr := pullRequestOf(t, pool, deploy, 42); pr == nil || pr.Issue != work || pr.HeadSHA != "deploy-head-42" {
		t.Fatalf("recorded %s#42 = %+v, want %s's linked pull request at deploy-head-42", deploy, pr, work)
	}
	if pr := pullRequestOf(t, pool, own, 42); pr == nil || pr.Issue != work || pr.HeadSHA != "head-42" {
		t.Fatalf("%s#42 after the link = %+v, want %s's own at head-42", own, pr, work)
	}
	if got := issue(t, pool, work).SlotBinding; got != nil {
		t.Fatalf("approval binding after recording the linked pull request = %+v, want cleared for rollback readers", got)
	}
	if got := issue(t, pool, work); !record.Continues(got) || *got.RunPermit != *permit {
		t.Fatalf("the linked pull request changed the run's permit: got %+v, want %+v", got.RunPermit, permit)
	}
	if got, _ := keptWorkerStart(t, pool, work, claim.RoleImplementer); got != id {
		t.Fatalf("retro starts after the link: got %d, want original start %d in place", got, id)
	}
	onItsSlot(t, pool, work, claim.RoleImplementer, "recording a linked pull request leaves the original retro start marked and claimable")
	assertSlots(t, pool, []record.Slot{kept})
	unstartedAtCeiling(t, pool, competitor)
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
