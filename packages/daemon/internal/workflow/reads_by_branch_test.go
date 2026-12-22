package workflow

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// seedTwoOnTheBranch records #42 onto main and then #43 onto secondBase, both open on
// LEGION-208's own branch at head.
func seedTwoOnTheBranch(t *testing.T, pool *pgxpool.Pool, head string, with func(*record.PullRequest)) {
	t.Helper()
	for _, pr := range []record.PullRequest{
		{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: sharedBranch, Base: "main", HeadSHA: head, Failing: []string{}},
		{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 43, Branch: sharedBranch, Base: secondBase, HeadSHA: head, Failing: []string{}},
	} {
		if with != nil {
			with(&pr)
		}
		seedPR(t, pool, pr)
	}
}

func assertStoredBasesMovedByNumber(t *testing.T, pool *pgxpool.Pool, want map[int]string) {
	t.Helper()
	for number, moved := range want {
		pr := storedPullRequest(t, pool, "sjawhar/legion", number)
		if pr == nil || pr.BaseMoved != moved {
			t.Errorf("#%d BaseMoved = %+v, want %q", number, pr, moved)
		}
	}
}

// Every read of the workflow that has only a branch takes each open pull request on it
// (dispatch://INFRA-5910/spec#b-d1, rows b1 to b4).
func TestEachReadByBranchTakesEveryOpenPullRequestOnIt(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)

	t.Run("b1 the synchronize of one of them", func(t *testing.T) {
		pool := migratedPool(t)
		seedTestingRoot(t, pool)
		seedTwoOnTheBranch(t, pool, headOne, nil)
		mustSpend(t, "the synchronize of #42", applyFacts(t, pool, stepEngine(nil))("synchronize-42", intake.PullRequestSynchronized{
			Repo: "sjawhar/legion", Number: 42, Branch: sharedBranch, Base: "main", Before: headOne, HeadSHA: headTwo, Sender: "a-writer", UpdatedAt: at}))
		assertRowsStand(t, pool, "the synchronize of #42", map[int]rowStands{
			42: {state: record.PullRequestOpen, base: "main", head: headTwo},
			43: {state: record.PullRequestOpen, base: secondBase, head: headOne},
		})
	})

	t.Run("b2 a push of the branch", func(t *testing.T) {
		pool := migratedPool(t)
		seedTestingRoot(t, pool)
		seedTwoOnTheBranch(t, pool, headOne, nil)
		mustSpend(t, "the push of the branch", applyFacts(t, pool, stepEngine(nil))("push", intake.Push{
			Repo: "sjawhar/legion", Branch: sharedBranch, Before: headOne, After: headTwo, Pusher: "a-writer", Sender: "a-writer"}))
		assertPushReached(t, pool, "the push of the branch", headOne, headTwo, 42, 43)
		assertRowsStand(t, pool, "the push of the branch", map[int]rowStands{
			42: {state: record.PullRequestOpen, base: "main", head: headOne},
			43: {state: record.PullRequestOpen, base: secondBase, head: headOne},
		})
	})

	t.Run("b3 the merge-state reads a fact of the branch asks for", func(t *testing.T) {
		rig := func(t *testing.T) (*pgxpool.Pool, *Engine, *[]string) {
			t.Helper()
			pool := migratedPool(t)
			seedMergeStateRound(t, pool, record.MergeStateBlocked)
			seedTwoOnTheBranch(t, pool, headOne, func(pr *record.PullRequest) {
				pr.Cancelled, pr.Mergeability, pr.MergeState = []string{}, record.MergeabilityMergeable, record.MergeStateBlocked
			})
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim,
				Decision: &record.ReviewDecision{State: "approved", Head: headOne}})
			var asked []string
			engine := testEngine(config.DesignGateRootIssues, nil)
			engine.cfg.ReadMergeState = func(pr PullRequestKey) { asked = append(asked, prName(pr.Repo, pr.Number)) }
			return pool, engine, &asked
		}

		pool, engine, asked := rig(t)
		apply := applyFacts(t, pool, engine)
		sync := intake.PullRequestSynchronized{
			Repo: "sjawhar/legion", Number: 42, Branch: sharedBranch, Before: headOne, HeadSHA: headTwo, Sender: "a-writer"}
		mustSpend(t, "the synchronize of #42", apply("synchronize-42", sync))
		if want := []string{"sjawhar/legion#42"}; !slices.Equal(*asked, want) {
			t.Errorf("the synchronize of #42 asked the merge-state reads %v; want %v, the read of #42 alone: the fact names its pull request's number", *asked, want)
		}
		*asked = nil
		mustSpend(t, "the redelivery of #42", apply("synchronize-redelivered", sync))
		if len(*asked) != 0 {
			t.Errorf("the unchanged head of #42 asked the merge-state reads %v; want none", *asked)
		}

		// The push reaches both pull requests (b2), and asks a read for each the workflow core's
		// round owes one for (ReadPullRequestMergeState): #42, the task's own, whose approval
		// stands. #43 is another open pull request on the task's branch that the issue does not link: no round
		// reviews it (the core's round holds the task's own pull request and its links), so GitHub's
		// answer about it can end no round, and no read of it is owed.
		pool, engine, asked = rig(t)
		mustSpend(t, "the push of the branch", applyFacts(t, pool, engine)("push", intake.Push{
			Repo: "sjawhar/legion", Branch: sharedBranch, Before: headEarlier, After: headOne, Pusher: "a-writer", Sender: "a-writer"}))
		if want := []string{"sjawhar/legion#42"}; !slices.Equal(*asked, want) {
			t.Errorf("the push of %s asked the merge-state reads %v; want %v, the read of the round's own #42 alone: #43 is on the branch but in no round",
				sharedBranch, *asked, want)
		}
	})

	t.Run("b4 a push onto the base of each", func(t *testing.T) {
		for _, push := range []struct {
			name  string
			fact  intake.BasePush
			moved map[int]string
		}{
			{"onto main", intake.BasePush{Repo: "sjawhar/legion", Branch: "main", After: "main-moved"}, map[int]string{42: "main-moved", 43: ""}},
			{"onto the other base, the repository in another spelling", intake.BasePush{Repo: "SJawhar/Legion", Branch: secondBase, After: "other-moved"},
				map[int]string{42: "", 43: "other-moved"}},
		} {
			t.Run(push.name, func(t *testing.T) {
				pool := migratedPool(t)
				seedTestingRoot(t, pool)
				seedTwoOnTheBranch(t, pool, headOne, nil)
				mustSpend(t, "the push "+push.name, applyFacts(t, pool, stepEngine(nil))("push", push.fact))
				assertStoredBasesMovedByNumber(t, pool, push.moved)
			})
		}
	})
}
