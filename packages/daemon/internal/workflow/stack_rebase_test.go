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
	"github.com/sjawhar/legion/daemon/internal/record"
)

// GitHub's server-side "Rebase stack", which it also runs by itself when the pull request below
// in a stack merges, replaces the head of each pull request above with new commits and, where
// the bottom one merged, retargets its base; it keeps the approvals when the diff does not change
// (docs.github.com/en/pull-requests/reference/stacked-pull-requests, "Rebasing a stack"). Once
// the issue is past its review, that move sends nothing back: the head is recorded, the phase
// stays, no pass or move back is counted and the architect is told nothing. The move reaches the
// daemon as a synchronize whose push may arrive before it, after it, or never. The daemon then
// reads GitHub's merge state of the new head, as it does for any moved head, and a clean answer
// moves nothing either; in merging, the merge GitHub then reports at the rebased head closes the
// issue. The rebase's commits are new work, no merge of main, so it resets the approval
// (INFRA-3570 spec v117, R13): in merging, where the approval is read, the review runs again in
// place at the merge (R24) and the merger, told to merge the approved head, is told once to hold
// (A8). Before the merge nothing reads the approval yet, so the rebase queues nothing.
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
				seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: "review-claim", HandoffRecord: "review-1",
					HandoffVersion: 1, Summary: "reviewed", Decision: &record.ReviewDecision{State: "approved", Head: "head"}})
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
				// The approval is yes or no, and nothing compares a forward merge any more
				// (INFRA-3570 spec v117 R13; S3 deleted the forward-merge read), so the rebase
				// queues no forward read in any phase.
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
				// In merging, the reset runs the review again in place at the merge (the core's
				// obligation points, the rerun's run and the reviewer's start) and tells the merger
				// once to hold; it queues nothing else. Before the merge it queues nothing.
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
				applyRefusingNothing(t, pool, engine, intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42", HeadSHA: "rebased"})
				if got := issuePhase(t, pool); got != phase.Verifying {
					t.Fatalf("after the merge at the rebased head the issue is in %s, want verifying: its close waits for its checks", got)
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
