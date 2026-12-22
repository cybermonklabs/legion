package workflow

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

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
// (dispatch://INFRA-5910/spec#b-d1, rows b3 and b4; pull_request_key_test.go holds b1 and b2).
func TestEachReadByBranchTakesEveryOpenPullRequestOnIt(t *testing.T) {
	t.Parallel()

	t.Run("b3 the merge-state reads a fact of the branch asks for", func(t *testing.T) {
		rig := func(t *testing.T, linked bool) (*pgxpool.Pool, *Engine, *[]string) {
			t.Helper()
			pool := migratedPool(t)
			seedMergeStateRound(t, pool, record.MergeStateBlocked)
			seedTwoOnTheBranch(t, pool, headOne, func(pr *record.PullRequest) {
				pr.Cancelled, pr.Mergeability, pr.MergeState = []string{}, record.MergeabilityMergeable, record.MergeStateBlocked
			})
			const key, repo = "LEGION-208", "sjawhar/legion"
			var asked []string
			engine := testEngine(config.DesignGateRootIssues, nil)
			want := []string{"sjawhar/legion#42"}
			if linked {
				mustSpend(t, "link the second pull request", applyFacts(t, pool, engine)("link-43",
					linkEvent(t, pool, key, "", 2, intake.PullRequestLink{Repo: repo, Number: 43})))
				recordReviewLaunch(t, pool, key, record.AttestationPull{Repo: repo, Number: 43, Head: headOne})
				want = append(want, "sjawhar/legion#43")
			}
			engine.cfg.ReadMergeState = func(pr PullRequestKey) { asked = append(asked, prName(pr.Repo, pr.Number)) }
			apply := applyFacts(t, pool, engine)
			mustTake(t, "approve the review's launch heads", apply("complete-review", reviewCompletion(t, pool, key, headOne, "pass")))
			if !slices.Equal(asked, want) {
				t.Fatalf("completion asked for reads of %v, want %v for the pull requests it reviewed", asked, want)
			}
			asked = nil
			return pool, engine, &asked
		}

		pool, engine, asked := rig(t, true)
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
		// stands. #43 is another open pull request on the task's branch: where the issue does not
		// link it, no round reviews it (the core's round holds the task's own pull request and its
		// links), so GitHub's answer about it can end no round, and no read of it is owed; where the
		// review's completion also approved it, its read is owed too.
		for _, tc := range []struct {
			name   string
			linked bool
			want   []string
		}{
			{"the second pull request is not reviewed", false, []string{"sjawhar/legion#42"}},
			{"the review also approved the second pull request", true, []string{"sjawhar/legion#42", "sjawhar/legion#43"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				pool, engine, asked := rig(t, tc.linked)
				mustSpend(t, "the push of the branch", applyFacts(t, pool, engine)("push", intake.Push{
					Repo: "sjawhar/legion", Branch: sharedBranch, Before: headEarlier, After: headOne, Pusher: "a-writer", Sender: "a-writer"}))
				slices.Sort(*asked)
				if !slices.Equal(*asked, tc.want) {
					t.Errorf("the push of %s asked for reads of %v, want %v", sharedBranch, *asked, tc.want)
				}
			})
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
