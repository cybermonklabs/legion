package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// unmarkedSettlementNews is the row the workflow queues for a run that takes no fix: a settlement
// of the task's head reaches a recipient for whom Legion has a next act — the testing move
// waiting for Dispatch's states, which #6589 gives every run — so the settlement is told as a
// report of the runs it observed (tellChecks, internal/workflow/review.go) rather than as a
// settlement message. It names no reader, so it is a role message in all but kind. No mark is
// read on that path, so every run of this release queues such a row before ON turns the fix on.
func unmarkedSettlementNews(t *testing.T) record.CINews {
	t.Helper()
	return record.CINews{
		Purpose: record.CINewsRuns, Role: string(mustClaimToken(t, ciIssue, claim.RoleReviewer)),
		Generation: 1, Task: "default", Repo: "acme/widgets", PullRequest: 42, Head: ciHeadX,
		Next: record.CINextTestingMove,
		Runs: []record.CIRun{{Name: "unit", ID: 9, Head: ciHeadX, Conclusion: "success"}},
		Body: "Pull request #42: CI run unit passed. Legion moves the task on once Dispatch holds the states.",
	}
}

// A CI news row of a run that takes no fix is delivered, and the row behind it on its lane is
// delivered after it.
//
// The row is the one tellChecks queues for an unmarked run (unmarkedSettlementNews), which is
// every run until ON writes the mark. The kind rides the role-message lane
// (record.LaneRoleMessage), one row at a time for an issue, so a row no executor runs fails, is
// kept for its backoff, and holds every later row of that lane behind it: the hook prompt here,
// and in production the update round's ask, the merge queue's reads and the phase's end. The
// release that queues this kind must therefore carry its executor (case record.CINews, the
// outbox's ciNews), and this test is what says it does.
//
// Its control is the executor taken out of the payload switch at the head of the slice that
// queues the row: the news then finishes no row, the hook prompt behind it is published to
// nobody, and both rows are still queued.
func TestAnUnmarkedRunsCINewsIsDeliveredAndHoldsNoLaterRoleMessage(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, phase.Reviewing)
	r.entry(claim.RoleReviewer, 4)
	news := unmarkedSettlementNews(t)
	enqueueOutbox(t, r.pool, r.runner.records, mustOutboxRow(t, ciIssue, news, r.start.Add(-time.Minute)))
	enqueueOutbox(t, r.pool, r.runner.records, mustOutboxRow(t, ciIssue, firedHook, r.start.Add(-30*time.Second)))

	r.attempt(time.Minute)

	_, delivered := r.publisher.snapshot()
	reviewer := ciTopic(t, claim.RoleReviewer)
	implementer := notify.RoleTopicPrefix + string(mustClaimToken(t, ciIssue, claim.RoleImplementer))
	if len(delivered) != 2 {
		t.Fatalf("the lane delivered %d publishes, want two: the CI news and the hook prompt behind it: %+v", len(delivered), delivered)
	}
	if delivered[0].topic != reviewer || delivered[0].message != news.Body {
		t.Fatalf("the first publish = %+v, want the settlement's report to the reviewer at %s", delivered[0], reviewer)
	}
	if delivered[1].topic != implementer || delivered[1].message != firedHook.Message(ciIssue) {
		t.Fatalf("the second publish = %+v, want the hook prompt to the implementer at %s", delivered[1], implementer)
	}
	if left, behind := r.left(record.OutboxKindCINews), r.left(record.OutboxKindHookPrompt); left != 0 || behind != 0 {
		t.Fatalf("the lane left %d CI news rows and %d hook prompts, want both finished", left, behind)
	}
}
