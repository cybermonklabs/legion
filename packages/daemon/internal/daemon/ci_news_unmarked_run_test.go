package daemon

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The issue and the head of the unmarked run's settlement below: runnerIn's own issue, its open
// pull request, and the commit the settlement is of. They are written here rather than taken from
// the executor's own tests, because those tests stand above this slice: they hold a whole daemon,
// whose boot hands a test its outbox (overrides.outbox), and that hook is the daemon's wiring.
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
// settlement message. It names no reader, so it is a role message in all but kind. No mark is
// read on that path, so every run of this release queues such a row before ON turns the fix on.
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
// The row is the one tellChecks queues for an unmarked run (unmarkedSettlementNews), which is
// every run until ON writes the mark. The kind rides the role-message lane
// (record.LaneRoleMessage), one row at a time for an issue, so a row no executor runs fails, is
// kept for its backoff, and holds every later row of that lane behind it: the hook prompt here,
// and in production the update round's ask, the merge queue's reads and the phase's end. The
// release that queues this kind must therefore carry its executor (case record.CINews, the
// outbox's ciNews), and this test is what says it does.
//
// Its control is the executor taken out of the payload switch at this slice's head: the news
// then finishes no row, the hook prompt behind it is published to nobody, and both rows are
// still queued.
func TestAnUnmarkedRunsCINewsIsDeliveredAndHoldsNoLaterRoleMessage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	publisher := &holderPublisher{}
	runner, _, pool := runnerIn(t, phase.Reviewing, "in_progress", publisher, slog.New(slog.NewJSONHandler(&syncBuffer{}, nil)))
	holdSlot(t, pool, unmarkedIssue)
	reviewer := mustClaimToken(t, unmarkedIssue, claim.RoleReviewer)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := runner.records.PutPullRequest(ctx, tx, record.PullRequest{Issue: unmarkedIssue, Repo: unmarkedRepo,
			Number: unmarkedPR, Branch: "legion/" + unmarkedIssue, HeadSHA: unmarkedHead, State: "open"}); err != nil {
			return err
		}
		return runner.records.PutPhase(ctx, tx, record.PhaseRow{Issue: unmarkedIssue, Role: claim.RoleReviewer,
			Claim: reviewer, Entry: 4, EntryTask: "work", EntryRaisedAt: time.Now().UTC()})
	}); err != nil {
		t.Fatalf("write the issue's pull request and the reviewer's entry: %v", err)
	}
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
	left := func(kind record.OutboxKind) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `select count(*) from outbox where kind = $1`, string(kind)).Scan(&n); err != nil {
			t.Fatalf("count the %s rows: %v", kind, err)
		}
		return n
	}
	if news, behind := left(record.OutboxKindCINews), left(record.OutboxKindHookPrompt); news != 0 || behind != 0 {
		t.Fatalf("the lane left %d CI news rows and %d hook prompts, want both finished", news, behind)
	}
}
