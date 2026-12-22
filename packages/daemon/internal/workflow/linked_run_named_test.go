package workflow

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// personLink is a person's pull request that LEGION-208 links, on a branch no run of its plan works
// on: no run names it, so it is not Legion's work (R30).
var personLink = intake.PullRequestLink{Repo: deployLink.Repo, Number: 7001}

const (
	personPR   = "acme/deploy#7001"
	personHead = "7001700170017001700170017001700170017001"
)

// linkBoth links deployLink on the run's own branch, as a run of the plan opens a pull request in
// a second repository, and personLink on a person's branch, and reads both open.
func linkBoth(t *testing.T, apply func(string, intake.Fact) intake.Result, linkEvent intake.DispatchIssue, key string) {
	t.Helper()
	mustSpend(t, "the links of "+linkedPR+" and "+personPR, apply("linked", linkEvent))
	named := linkRead(key, deployLink.Repo, deployLink.Number, record.PullRequestOpen, claim.IssueBranch(key))
	named.HeadSHA = reviewLinkedHead
	mustSpend(t, "the read of "+linkedPR, apply("read-named", named))
	person := linkRead(key, personLink.Repo, personLink.Number, record.PullRequestOpen, "fix/person")
	person.HeadSHA = personHead
	mustSpend(t, "the read of "+personPR, apply("read-person", person))
}

// Only a linked pull request that a run of the issue's plan names takes part in its review round,
// its merge and its close (R30; the Design's "A review round"). The run works on the issue's own
// branch, so the link on that branch in acme/deploy is the run's, and a person's link on another
// branch is read into no round, is not merged and holds no close. The cases catch a launch that
// gives the reviewer a person's pull request, a completion that decides it, a round that waits on
// it, a merger told of it and a close it holds.
func TestOnlyLinkedRunNamedPullRequestsMakeTheRound(t *testing.T) {
	t.Parallel()

	t.Run("the reviewer reads and decides only the named link", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		seedAt(t, pool, reviewRoot(), phase.Testing)
		const key = "LEGION-208"
		root := issueRecord(t, pool, key)
		seedPR(t, pool, record.PullRequest{Issue: key, Repo: root.Repo, Number: 42, State: record.PullRequestOpen,
			Branch: claim.IssueBranch(key), Base: root.DefaultBranch, HeadSHA: headOne, Failing: []string{}})
		apply := applyFacts(t, pool, noCheckEngine())
		linkBoth(t, apply, linkEvent(t, pool, key, "", 2, deployLink, personLink), key)
		engine, apply := entersRoundOne(t, pool)
		var run record.Run
		seedRecord(t, pool, func(tx pgx.Tx) error {
			var found bool
			var err error
			run, found, err = engine.store.LatestRun(t.Context(), tx, key, placeOf("step", 4))
			if err != nil || !found || run.Mark != record.RunOpen || run.Ref.Starts() == 0 {
				t.Fatalf("the tester's pass opened no counted reviewer run: %v, found=%t, mark=%v, %v", run.Ref, found, run.Mark, err)
			}
			return nil
		})
		want := []record.AttestationPull{{Repo: root.Repo, Number: 42, Head: headOne}, reviewLinkRead(reviewLinkedHead)}
		if !slices.Equal(run.AttestationPulls, want) {
			t.Fatalf("the reviewer was launched on %+v, want its own pull request and the named link alone: %+v", run.AttestationPulls, want)
		}
		if strings.Contains(run.Entry.Task, personPR) {
			t.Fatalf("the reviewer's task names the person's pull request %s: %q", personPR, run.Entry.Task)
		}
		cleanMergeState(t, pool, deployLink.Repo, deployLink.Number)
		mustTake(t, "the reviewer passes", apply("review-complete", reviewCompletionOfRun(key, run, headOne, "pass")))
		decisionOf(t, pool, deployLink.Repo, deployLink.Number, "approved", reviewLinkedHead, "the review completion")
		decisionOf(t, pool, personLink.Repo, personLink.Number, "", "", "the review completion")
		stillOpen(t, pool, key, phase.Accepting, "the review of the own pull request and the named link")
	})

	t.Run("a person's link holds no round, is not merged and holds no close", func(t *testing.T) {
		t.Parallel()
		pool, engine := migratedPool(t), noCheckEngine()
		root := stepRoot(t, pool, phase.Reviewing)
		seedAt(t, pool, root, phase.Reviewing)
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
			Branch: claim.IssueBranch(root.Key), HeadSHA: headOne, Failing: []string{}})
		seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
		seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: "implement-claim"})
		apply := applyFacts(t, pool, engine)
		linkBoth(t, apply, linkEvent(t, pool, root.Key, "", 2, deployLink, personLink), root.Key)
		cleanMergeState(t, pool, deployLink.Repo, deployLink.Number)
		recordReviewLaunch(t, pool, root.Key, reviewLinkRead(reviewLinkedHead))
		mustTake(t, "the reviewer passes", apply("review-complete", reviewCompletion(t, pool, root.Key, headOne, "pass")))
		stillOpen(t, pool, root.Key, phase.Accepting, "the reviewer passed the own pull request and the named link")
		decisionOf(t, pool, personLink.Repo, personLink.Number, "", "", "the review completion")

		finished := noticesOf(t, pool, root.Key, "phase-finished")
		if len(finished) == 0 {
			t.Fatal("the approved round sent no acceptance notice")
		}
		if accept := finished[len(finished)-1].Reason; !strings.Contains(accept, linkedPR) || strings.Contains(accept, personPR) {
			t.Fatalf("the acceptance notice = %q, want %s and not the person's %s", accept, linkedPR, personPR)
		}
		mustSpend(t, "sign-off", apply("sign-off", intake.SignOff{Issue: root.Key, Generation: 1,
			By: claim.Token(treeRoleToken(t, root.Key, claim.RoleArchitect)), Entry: record.StepEntry{Place: placeOf("step", 5), Starts: 1}}))
		mustSpend(t, "retro completes", apply("retro-done", intake.HandoffComplete{Issue: root.Key, Generation: 1,
			Role: claim.RoleImplementer, Claim: claim.Token(treeRoleToken(t, root.Key, claim.RoleImplementer)), Summary: "retro done", Commit: headOne}))
		merger := lastStart(t, pool, root.Key, claim.RoleMerger)
		if clause := clauseAfter(merger, linkedPR); !strings.Contains(clause, "merge it too") {
			t.Fatalf("the merger's task classes %s as %q, want it merged with the own pull request: %q", linkedPR, clause, merger)
		}
		if strings.Contains(merger, personPR) {
			t.Fatalf("the merger's task names the person's pull request %s: %q", personPR, merger)
		}

		mustSpend(t, "P merges", apply("merged-own", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, HeadSHA: headOne, MergeSHA: "merge-42"}))
		stillOpen(t, pool, root.Key, phase.Merging, "P merged while the named link is open")
		mustSpend(t, "the named link merges", apply("merged-named", intake.PullRequestMerged{Repo: deployLink.Repo, Number: deployLink.Number,
			HeadSHA: reviewLinkedHead, MergeSHA: "merge-6990"}))
		if reads := branchReadsOf(t, pool, root.Key); len(reads) != 0 {
			t.Fatalf("the last pull request merged, but %s queued a branch read for an unmerged close: %+v", root.Key, reads)
		}
		closedAtRead(t, pool, apply, root.Key, "P and the named link merged while the person's link stays open")
		if holds := noticesOf(t, pool, root.Key, "pr-holds-close"); slices.ContainsFunc(holds, func(n record.Notice) bool { return strings.Contains(n.Reason, personPR) }) {
			t.Fatalf("pr-holds-close = %+v, want none naming the person's %s", holds, personPR)
		}
	})
}
