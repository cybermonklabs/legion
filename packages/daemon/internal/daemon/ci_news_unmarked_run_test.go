package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The issue and the head of the unmarked run's settlement below: runnerIn's own issue, the number
// of its pull request and the commit the settlement is of. They are written here rather than
// taken from the executor's own tests, because each of those holds a whole daemon and takes its
// outbox from the boot (overrides.outbox), while this one drives the outbox runner alone.
const (
	unmarkedIssue = "LEGION-208"
	unmarkedRepo  = "acme/widgets"
	unmarkedPR    = 42
	unmarkedHead  = "c1c1000000000000000000000000000000000009"
)

// unmarkedSettlementNews is the row the workflow queues for a run that takes no fix: a settlement
// of the task's head reaches a recipient for whom Legion has a next act — the testing move
// waiting for Dispatch's states, which #6589 gives every run — so the settlement is told as a
// report of the runs it observed (tellChecks, internal/workflow/review.go) rather than as a
// settlement message. It names no reader, so it is a role message in all but kind. tellChecks
// reads the run's mark (record.Store.RunFixesCI) and hands a run that takes a fix to reportRuns,
// so this row is the one a run that takes none queues: a run started before this release, since
// the first plan of a run started in this one is marked (takeFirstPlan).
func unmarkedSettlementNews(t *testing.T) record.CINews {
	t.Helper()
	return record.CINews{
		Purpose: record.CINewsRuns, Role: string(mustClaimToken(t, unmarkedIssue, claim.RoleReviewer)),
		Generation: 1, Task: "default", Repo: unmarkedRepo, PullRequest: unmarkedPR, Head: unmarkedHead,
		Next: record.CINextTestingMove,
		Runs: []record.CIRun{{Name: "unit", ID: 9, Head: unmarkedHead, Conclusion: "success"}},
		Body: "Pull request #42: CI run unit passed. Legion moves the task on once Dispatch holds the states.",
	}
}

// A CI news row of a run that takes no fix is delivered, and the row behind it on its lane is
// delivered after it.
//
// The row is the one tellChecks queues for such a run (unmarkedSettlementNews). The kind rides
// the role-message lane (record.LaneRoleMessage), so the release that queues the kind must carry
// its executor, the arm `case record.CINews` of the outbox's payload switch and the outbox's
// ciNews behind it, and this test is what says it does.
//
// Its control is that arm taken out of the payload switch: the lane then answers the row
// `outbox row %d: no executor for %T`, publishes nothing of the settlement and keeps the row for
// its backoff, so the report reaches nobody. The hook prompt behind it is published in the same
// pass all the same, because the lane goes on to the next row that is due rather than stopping at
// a row that failed; what a failed row holds up is its own retries and whatever comes due while
// it waits.
func TestAnUnmarkedRunsCINewsIsDelivered(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	publisher := &holderPublisher{}
	runner, _, pool := runnerIn(t, phase.Reviewing, "in_progress", publisher, quietLogger())
	reviewer := mustClaimToken(t, unmarkedIssue, claim.RoleReviewer)
	news := unmarkedSettlementNews(t)
	start := time.Now()
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, unmarkedIssue, news, start.Add(-time.Minute)))
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, unmarkedIssue, firedHook, start.Add(-30*time.Second)))

	runner.now = func() time.Time { return start.Add(time.Minute) }
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the outbox over the issue's role-message lane: %v", err)
	}

	_, delivered := publisher.snapshot()
	reviewerTopic := notify.RoleTopicPrefix + string(reviewer)
	implementerTopic := notify.RoleTopicPrefix + string(mustClaimToken(t, unmarkedIssue, claim.RoleImplementer))
	if len(delivered) != 2 {
		t.Fatalf("the lane delivered %d publishes, want two: the CI news and the hook prompt behind it: %+v", len(delivered), delivered)
	}
	if delivered[0].topic != reviewerTopic || delivered[0].message != news.Body {
		t.Fatalf("the first publish = %+v, want the settlement's report to the reviewer at %s", delivered[0], reviewerTopic)
	}
	if delivered[1].topic != implementerTopic || delivered[1].message != firedHook.Message(unmarkedIssue) {
		t.Fatalf("the second publish = %+v, want the hook prompt to the implementer at %s", delivered[1], implementerTopic)
	}
	if left, behind := outboxRowsOfKindAnywhere(t, pool, record.OutboxKindCINews), outboxRowsOfKindAnywhere(t, pool, record.OutboxKindHookPrompt); left != 0 || behind != 0 {
		t.Fatalf("the lane left %d CI news rows and %d hook prompts, want both finished", left, behind)
	}
}
