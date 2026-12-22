package workflow

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A stack rebase is new work, not a forward merge of main. At the merge it makes both the test
// and the review stale, and a GitHub merge at the rebased head does not release those reruns.
func TestAStackRebasePastTheReviewSendsNothingBack(t *testing.T) {
	t.Parallel()
	rebase := intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208",
		Before: "head", Sender: "web-flow", HeadSHA: "rebased", Base: "main"}
	for _, tc := range []struct {
		name  string
		facts []intake.Fact
	}{
		{"the synchronize alone", []intake.Fact{rebase}},
		{"the push, then the synchronize", []intake.Fact{pushedFromTo("head", "rebased", "web-flow"), rebase}},
		{"the synchronize, then the push", []intake.Fact{rebase, pushedFromTo("head", "rebased", "web-flow")}},
	} {
		for _, at := range []struct {
			phase  phase.Phase
			status string
		}{{phase.Accepting, "needs_review"}, {phase.Retro, "retro"}, {phase.Merging, "retro"}} {
			t.Run(tc.name+", in "+string(at.phase), func(t *testing.T) {
				pool := migratedPool(t)
				seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
					Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: at.phase, Generation: 1, Status: at.status, Rank: "U"}, at.phase)
				// The pull request stands on the one below it in the stack, whose merge retargets it
				// to main.
				pr := record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
					Number: 42, Branch: "legion/LEGION-208", Base: "legion/LEGION-207", HeadSHA: "head",
					CheckedHead: "head", CheckRuns: []record.AttemptRun{{Name: acceptingCheck, ID: 1}}, Failing: []string{},
					Approval: &record.Approval{Yes: true, Head: "head"}}
				if at.phase == phase.Merging {
					// The merger entered the merge with the approval reading yes at head.
					pr.Approval.MergerTold = "merge@head"
				}
				seedPR(t, pool, pr)
				seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim", HandoffCommit: "head"})
				seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: seededClaim(t, claim.RoleReviewer),
					HandoffCommit: "head", HandoffRecord: "review-1", HandoffVersion: 1, CompletedAt: reviewTestedAt, Verdict: "pass",
					Decision: &record.ReviewDecision{State: "approved", Head: "head", Entry: 1}})
				engine := mergingEngine()
				var reads []PullRequestKey
				engine.cfg.ReadMergeState = func(pr PullRequestKey) { reads = append(reads, pr) }
				applyRefusingNothing(t, pool, engine, tc.facts...)
				if !slices.Contains(reads, PullRequestKey{Repo: "sjawhar/legion", Number: 42}) {
					t.Fatalf("after the rebase the daemon asked a merge-state read of %v, want sjawhar/legion#42", reads)
				}
				applyRefusingNothing(t, pool, engine, intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main",
					HeadSHA: "rebased", Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean})

				pr = recordedPR(t, pool, "LEGION-208")
				if got := pr; got.HeadSHA != "rebased" || got.Base != "main" || got.MergeForward != nil {
					t.Fatalf("after the rebase the pull request is at %q on %q with merge forward %+v, want rebased on main and no merge-forward ask", got.HeadSHA, got.Base, got.MergeForward)
				}
				if read := pr.ForwardRead; read != nil {
					t.Fatalf("after the rebase in %s the forward read is %+v, want none", at.phase, read)
				}
				if got := issuePhase(t, pool); got != at.phase {
					t.Fatalf("after the rebase the issue is in %s, want it left in %s", got, at.phase)
				}
				if got := returnCountsOf(t, pool, "LEGION-208"); got.Pass != 0 || len(got.BackwardMoves) != 0 {
					t.Fatalf("after the rebase the task counts %d passes and moves %v, want none",
						got.Pass, got.BackwardMoves)
				}
				// In merging, the reset runs the stale steps again in place at the merge (the core's
				// obligation points, the first rerun's run and its start) and tells the merger once to
				// hold; it queues nothing else. Before the merge it queues nothing.
				var wantKinds []string
				if at.phase == phase.Merging {
					wantKinds = []string{"core_point", "core_point", "core_point", "step_record", "supervise", "role_message"}
					told := roleMessagesOf(t, pool, "LEGION-208")
					if len(told) != 1 || told[0].Role != "legion-legion-legion-208-merger" ||
						!strings.Contains(told[0].Body, "Do not merge pull request sjawhar/legion#42 now: its approval reads no") {
						t.Fatalf("after the rebase in merging the role messages are %+v, want the merger told once to hold #42", told)
					}
				}
				if got := outboxKinds(t, pool); !slices.Equal(got, wantKinds) {
					t.Fatalf("after the rebase the outbox holds %v, want %v", got, wantKinds)
				}
				if at.phase != phase.Merging {
					return
				}
				places := todaysPlaces()
				stale := []int64{int64(places[claim.RoleTester]), int64(places[claim.RoleReviewer])}
				const why = "the head changed without a forward merge of main"
				if task := taskOf(t, pool, engine, "LEGION-208"); !slices.Equal(task.Reruns, stale) || task.RerunWhy != why {
					t.Fatalf("after the rebase in merging the task owes %v for %q, want %v for %q", task.Reruns, task.RerunWhy, stale, why)
				}
				mergers := len(startsIn(t, pool, "LEGION-208", claim.RoleMerger, phase.Merging))

				applyRefusingNothing(t, pool, engine, intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42", HeadSHA: "rebased"})
				if got := recordedPR(t, pool, "LEGION-208"); got.State != record.PullRequestMerged || got.MergeSHA != "merge-42" || got.HeadSHA != "rebased" {
					t.Fatalf("after the merge at the rebased head the pull request is %s at %q merged as %q, want it merged at rebased as merge-42",
						got.State, got.HeadSHA, got.MergeSHA)
				}
				if got, reruns := issuePhase(t, pool), taskOf(t, pool, engine, "LEGION-208").Reruns; got != phase.Merging || !slices.Equal(reruns, stale) {
					t.Fatalf("after the merge at the rebased head the issue is in %s with reruns %v, want merging with %v: the merge waits while a stale step has still to pass",
						got, reruns, stale)
				}

				deliverStart(t, pool, "LEGION-208", plan.DefaultTask, claim.RoleTester)
				mustTake(t, "the tester's pass of its rerun at the merged head", complete(t, pool, engine, "rerun-test", intake.HandoffComplete{Generation: 1,
					Issue: "LEGION-208", Role: claim.RoleTester, Claim: seededClaim(t, claim.RoleTester), Summary: "tested again", Verdict: "pass",
					Commit: "rebased", HandoffRecord: "test-2", HandoffVersion: 1}))
				if got, reruns := issuePhase(t, pool), taskOf(t, pool, engine, "LEGION-208").Reruns; got != phase.Merging || !slices.Equal(reruns, stale[1:]) {
					t.Fatalf("after the tester's pass of its rerun the issue is in %s with reruns %v, want merging with %v: the review's rerun has still to pass",
						got, reruns, stale[1:])
				}
				mustTake(t, "a writer's GitHub approval of the merged head", applyFacts(t, pool, engine)("github-approval", intake.PullRequestReview{
					Repo: "sjawhar/legion", Number: 42, ID: 300, State: "approved", CommitID: "rebased",
					Author: "maintainer", AuthorCanWrite: true, SubmittedAt: engine.Now()}))
				if got, reruns := issuePhase(t, pool), taskOf(t, pool, engine, "LEGION-208").Reruns; got != phase.Merging || !slices.Equal(reruns, stale[1:]) {
					t.Fatalf("after the GitHub approval the issue is in %s with reruns %v, want merging with %v until the reviewer completes", got, reruns, stale[1:])
				}
				report := mergeRerunCompletion(t, pool, engine, "LEGION-208", plan.DefaultTask, 42, "rebased")
				mustTake(t, "the reviewer's completion at the merged head", complete(t, pool, engine, "rerun-review", report))
				if got, reruns := issuePhase(t, pool), taskOf(t, pool, engine, "LEGION-208").Reruns; got != phase.Verifying || len(reruns) != 0 {
					t.Fatalf("after the last rerun's pass the issue is in %s with reruns %v, want verifying with none: the pass takes the merge made at the rebased head",
						got, reruns)
				}
				if got := len(startsIn(t, pool, "LEGION-208", claim.RoleMerger, phase.Merging)); got != mergers {
					t.Fatalf("taking the merge made at the rebased head left %d merger starts, want %d: the merge was made, and no merger starts again", got, mergers)
				}
			})
		}
	}
}

// outboxKinds is the kind of every row the outbox holds, in the order queued.
func outboxKinds(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), "select kind from outbox order by id")
	if err != nil {
		t.Fatalf("read the outbox: %v", err)
	}
	kinds, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the outbox: %v", err)
	}
	return kinds
}
