package workflow

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// GitHub's server-side "Rebase stack", which it also runs by itself when the pull request below in
// a stack merges, replaces the head of each pull request above with new commits and, where the
// bottom one merged, retargets its base. A rebase is no merge of the base (R13), so past the review
// it ends the approval of the old head, whether the synchronize comes alone, after its push or
// before it. Until Dispatch answers whether the new commits only merge the base, the task holds
// where it stands. On the answer that they do more, the work changed, so the task returns to the
// step that tests it, from its merge too, and the tester and the reviewer run again at the new
// head. No round is counted, and the daemon reads GitHub's merge state of the new head, as for
// any moved head.
func TestAStackRebasePastTheReviewNeedsANewApproval(t *testing.T) {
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
				seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
					Number: 42, Branch: "legion/LEGION-208", Base: "legion/LEGION-207", HeadSHA: "head",
					CheckedHead: "head", CheckRuns: []record.AttemptRun{{Name: acceptingCheck, ID: 1}}, Failing: []string{}})
				seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim", HandoffCommit: "head"})
				seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: "review-claim", HandoffRecord: "review-1",
					HandoffVersion: 1, Summary: "reviewed", Decision: &record.ReviewDecision{State: "approved", Head: "head", Base: "legion/LEGION-207"}})
				engine := mergingEngine()
				var reads []PullRequestKey
				engine.cfg.ReadMergeState = func(pr PullRequestKey) { reads = append(reads, pr) }
				applyRefusingNothing(t, pool, engine, tc.facts...)
				if !slices.Contains(reads, PullRequestKey{Repo: "sjawhar/legion", Number: 42}) {
					t.Fatalf("after the rebase the daemon asked a merge-state read of %v, want sjawhar/legion#42", reads)
				}
				// Until Dispatch answers, the approval reads pending and the task holds where it stands.
				read := recordedPR(t, pool, "LEGION-208").ForwardRead
				if read == nil || read.Answer != nil || read.From != "head" || read.Head != "rebased" {
					t.Fatalf("after the rebase the forward read is %+v, want one on its way from head to rebased", read)
				}
				if got := issuePhase(t, pool); got != at.phase {
					t.Fatalf("with the comparison on its way the issue is in %s, want %s", got, at.phase)
				}
				applyRefusingNothing(t, pool, engine, intake.ForwardMergeComputed{Issue: "LEGION-208", Read: read.ForwardMergeRead,
					Answer: dispatch.ForwardMergeAnswer{Read: true, From: "head", To: "rebased", ConflictMerges: []string{}}})
				applyRefusingNothing(t, pool, engine, intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main",
					HeadSHA: "rebased", Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean})

				pr := recordedPR(t, pool, "LEGION-208")
				if got := pr; got.HeadSHA != "rebased" || got.Base != "main" || got.MergeForward != nil {
					t.Fatalf("after the rebase the pull request is at %q on %q with merge forward %+v, want rebased on main and no merge-forward ask", got.HeadSHA, got.Base, got.MergeForward)
				}
				// A rebase changes the task's work (R13): the task returns to the step that tests it
				// (approvalReturn).
				if got := issuePhase(t, pool); got != phase.Testing {
					t.Fatalf("after Dispatch's answer the issue is in %s, want testing: a rebase changes the work", got)
				}
				if got := returnCountsOf(t, pool, "LEGION-208"); got.Rounds != 0 || got.ConflictRounds != 0 {
					t.Fatalf("after the rebase the task counts %d rounds and %d conflict rounds, want none", got.Rounds, got.ConflictRounds)
				}
				if got := outboxKinds(t, pool); !slices.Contains(got, "supervise") {
					t.Fatalf("after the rebase the outbox holds %v, want the tester's new assignment", got)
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
