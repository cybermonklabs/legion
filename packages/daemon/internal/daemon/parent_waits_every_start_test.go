package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// waitingParentsAsk is the ask an older daemon queued for the implementer of LEGION-208 when it
// confirmed a conflict in testing, before the admission pass stopped its tester into
// awaiting_children: the merge forward of main onto sha-1, asked because the base's rules were
// unread. The daemon asks no merge forward during a tester's round now, but a row that daemon
// queued is still delivered by this one.
var waitingParentsAsk = record.MergeForwardMessage{Role: claim.RoleImplementer, Step: record.MergeForwardAsk, Head: "sha-1",
	Base: "main", Phase: phase.Testing, PullRequest: 86, Why: record.ConflictRulesUnread}

// waitingParentRunner seeds a stored wait left by an older daemon, with the pull request's
// merge-forward ask already dropped but the ask still queued for delivery.
func waitingParentRunner(t *testing.T, publisher outboxNotices) (*outbox, *supervisor, *store.Pool, *syncBuffer) {
	t.Helper()
	runner, sup, pool, logs := mergeForwardRunner(t, publisher, nil)
	waited := time.Now().UTC().Add(-time.Minute)
	putOutboxIssue(t, pool, runner.records, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.AwaitingChildren,
		Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 5, ChildrenWaitedAt: &waited,
		ChildrenWait: &record.ChildrenWait{Start: phase.Testing, Task: "Continue Workflow. Issue: LEGION-208. Phase: testing.",
			Reason: "LEGION-209 (todo) holds the start of testing", Since: waited}})
	return runner, sup, pool, logs
}

// A queued merge-forward ask that no longer stands finishes undelivered, without waking the
// released implementer of a parent with a stored child wait.
func TestParentWaitsHoldsEveryPhaseStart(t *testing.T) {
	t.Parallel()
	t.Run("the implementer's merge-forward ask still queued once the pass dropped the merge forward finishes undelivered, waking no role", func(t *testing.T) {
		publisher := &holderPublisher{}
		runner, sup, pool, logs := waitingParentRunner(t, publisher)
		implementer := releasedClaim(t, sup, claim.RoleImplementer)
		enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", waitingParentsAsk, time.Now().Add(-time.Minute)))

		drainAt(t, runner, 0, "the ask's attempt")

		if attempts, _ := publisher.snapshot(); attempts != 0 || outboxRows(t, pool) != 0 {
			t.Fatalf("the ask made %d publishes and %d rows are left, want the row finished with nothing published", attempts, outboxRows(t, pool))
		}
		if lines := loggedLines(t, logs.String(), mergeForwardLeftLine); len(lines) != 1 || lines[0]["why"] != "the record holds no merge forward" {
			t.Fatalf("the ask logged %v, want one line naming why: the record holds no merge forward", lines)
		}
		if held := implementer.Claim(); !held.Released() {
			t.Fatalf("the implementer is %s by %s, want it still released: the ask woke no role", held.State, held.SuspendedBy)
		}
		if resumes := podResumes(t, pool, "LEGION-208"); resumes != 0 {
			t.Fatalf("recorded wakes = %d, want none: the ask woke no role", resumes)
		}
	})
}
