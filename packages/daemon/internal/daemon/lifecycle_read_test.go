package daemon

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// closedUnmergedNotices is how many pr-closed-unmerged notices the outbox holds for CAPTURE-1.
func closedUnmergedNotices(t *testing.T, pool *store.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox where kind = 'notice' and issue = 'CAPTURE-1'
		and payload->>'kind' = 'pr-closed-unmerged'`).Scan(&n); err != nil {
		t.Fatalf("count the notices: %v", err)
	}
	return n
}

// closedAt is GitHub's REST answer for pull request 86 closed at head code at updated, merged as
// merged says.
func closedAt(merged bool, updated string) pullAnswer {
	sha := ""
	if merged {
		sha = `,"merge_commit_sha":"merge-86"`
	}
	flag := "false"
	if merged {
		flag = "true"
	}
	return pullAnswer{body: `{"number":86,"state":"closed","merged":` + flag + sha + `,"updated_at":"` + updated +
		`","base":{"ref":"main"},"head":{"ref":"legion/CAPTURE-1","sha":"code"},"mergeable":null,"mergeable_state":"unknown"}`}
}

// A read that finds the recorded open pull request closed, its close webhook lost, applies the
// close as the webhook would (dispatch://INFRA-6565 R4 gap 10): the record holds it closed and the
// architect is told once, though the late webhook comes after; it does not pass the closed answer
// on as an open head's merge state. A read that finds it merged applies the merge.
func TestAReadThatFindsThePullRequestClosedAppliesItsLifecycle(t *testing.T) {
	t.Parallel()
	const updated = "2027-01-01T00:00:00Z"
	t.Run("closed", func(t *testing.T) {
		t.Parallel()
		rig := newReadRig(t, captureInTesting, func(int32) pullAnswer { return closedAt(false, updated) })
		rig.w.readIssuesAtStart(context.Background())
		_, pr := capturePhase(t, rig.pool)
		if pr.State != record.PullRequestClosed || closedUnmergedNotices(t, rig.pool) != 1 {
			t.Fatalf("after the read the pull request is %s with %d close notices, want closed and one", pr.State, closedUnmergedNotices(t, rig.pool))
		}
		at, _ := time.Parse(time.RFC3339, updated)
		if _, err := intake.ApplyFact(context.Background(), rig.pool, "github", "late-close", intake.PullRequestClosed{Repo: "acme/widgets",
			Number: 86, HeadSHA: "code", UpdatedAt: at}, rig.w.handlers...); err != nil {
			t.Fatalf("apply the late close: %v", err)
		}
		if n := closedUnmergedNotices(t, rig.pool); n != 1 {
			t.Fatalf("after the late webhook %d close notices, want one", n)
		}
	})
	t.Run("merged", func(t *testing.T) {
		t.Parallel()
		rig := newReadRig(t, captureInTesting, func(int32) pullAnswer { return closedAt(true, updated) })
		rig.w.readIssuesAtStart(context.Background())
		if _, pr := capturePhase(t, rig.pool); pr.State != record.PullRequestMerged || pr.MergeSHA != "merge-86" {
			t.Fatalf("after the read the pull request is %s at %q, want merged at merge-86", pr.State, pr.MergeSHA)
		}
	})
}

// closedNode is pull request 86 at head-86 as a base's by-number query answers it in GraphQL's
// state, CLOSED or MERGED, with GitHub's updatedAt and its merge commit where given.
func closedNode(state, updated, merge string) map[string]any {
	node := batchNode(86, "head-86", "UNKNOWN", "UNKNOWN")
	node["state"] = state
	if updated != "" {
		node["updatedAt"] = updated
	}
	if merge != "" {
		node["mergeCommit"] = map[string]any{"oid": merge}
	}
	return node
}

// A base's batch that finds a recorded open pull request closed or merged applies its lifecycle
// as a REST read does (dispatch://INFRA-6565 R4 gap 10): the query asks GitHub's updatedAt and
// merge commit, so a close is fenced against a reopen as the webhook's is and told to the architect
// once, though the late webhook comes after, and a merge is applied with its commit. A close older
// than a reopen the record holds changes nothing. A close the answer gives no clock of is applied
// by no batch: a REST read of the pull request stays owed, which reads its updated_at.
func TestABatchThatFindsThePullRequestClosedAppliesItsLifecycle(t *testing.T) {
	t.Parallel()
	const updated = "2027-01-01T00:00:00Z"
	answering := func(node map[string]any) func(int32, []int, http.Header) (int, string) {
		return func(_ int32, asked []int, _ http.Header) (int, string) {
			return http.StatusOK, batchAnswer(t, asked, node)
		}
	}
	t.Run("closed", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		seedOnMain(t, pool, "CAPTURE-1", 86, phase.Testing, "testing", "U")
		rig := newBatchRig(t, pool, answering(closedNode("CLOSED", updated, "")))
		pushOntoMain(t, pool, rig.w, "main-2")
		testwait.Eventually(t, "the batch to apply the close and end", func() bool {
			return recordedPull(t, pool, "CAPTURE-1").State == record.PullRequestClosed && rig.ended()
		})
		at, _ := time.Parse(time.RFC3339, updated)
		applyFact(t, pool, "github", "late-close", intake.PullRequestClosed{Repo: "acme/widgets", Number: 86, HeadSHA: "head-86", UpdatedAt: at}, rig.w.handlers...)
		if n := closedUnmergedNotices(t, pool); n != 1 {
			t.Fatalf("after the batch's close and the late webhook %d close notices, want one", n)
		}
	})
	t.Run("merged", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		seedOnMain(t, pool, "CAPTURE-1", 86, phase.Testing, "testing", "U")
		rig := newBatchRig(t, pool, answering(closedNode("MERGED", updated, "merge-86")))
		pushOntoMain(t, pool, rig.w, "main-2")
		testwait.Eventually(t, "the batch to apply the merge and end", func() bool {
			pr := recordedPull(t, pool, "CAPTURE-1")
			return pr.State == record.PullRequestMerged && pr.MergeSHA == "merge-86" && rig.ended()
		})
	})
	t.Run("a close older than a reopen the record holds", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		seedOnMain(t, pool, "CAPTURE-1", 86, phase.Testing, "testing", "U")
		rig := newBatchRig(t, pool, answering(closedNode("CLOSED", "2027-01-01T00:01:00Z", "")))
		first, _ := time.Parse(time.RFC3339, updated)
		applyFact(t, pool, "github", "close", intake.PullRequestClosed{Repo: "acme/widgets", Number: 86, HeadSHA: "head-86", UpdatedAt: first}, rig.w.handlers...)
		applyFact(t, pool, "github", "reopen", intake.PullRequestOpened{Repo: "acme/widgets", Number: 86, Branch: "legion/CAPTURE-1", Base: "main",
			HeadSHA: "head-86", UpdatedAt: first.Add(2 * time.Minute), Reopened: true}, rig.w.handlers...)
		pushOntoMain(t, pool, rig.w, "main-2")
		testwait.Eventually(t, "the batch to read the reopened pull request and end", func() bool { return len(rig.askedOf()) > 0 && rig.ended() })
		if pr := recordedPull(t, pool, "CAPTURE-1"); pr.State != record.PullRequestOpen || closedUnmergedNotices(t, pool) != 1 {
			t.Fatalf("after a batch's close older than the reopen the pull request is %s with %d close notices, want open and the first close's one",
				pr.State, closedUnmergedNotices(t, pool))
		}
	})
	t.Run("a close with no clock", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		seedOnMain(t, pool, "CAPTURE-1", 86, phase.Testing, "testing", "U")
		rig := newBatchRig(t, pool, answering(closedNode("CLOSED", "", "")))
		pushOntoMain(t, pool, rig.w, "main-2")
		testwait.Eventually(t, "a REST read of the pull request the batch found closed with no clock", func() bool { return rig.rest.Load() > 0 })
		if pr := recordedPull(t, pool, "CAPTURE-1"); pr.State != record.PullRequestOpen {
			t.Fatalf("after a close with no clock the pull request is %s, want open: nothing orders it against a reopen", pr.State)
		}
	})
}
