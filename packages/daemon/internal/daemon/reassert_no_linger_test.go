package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
	"github.com/jackc/pgx/v5"
)

func TestTheCloseEventTakesTheIssueOutAfterItsWriteWasRefused(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Linger: time.Hour, Clock: func() time.Time { return time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC) }}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 1, "LEGION", quietLogger())
	ctx := context.Background()
	const key = "LEGION-781"

	putOutboxIssue(t, pool, records, record.Issue{
		Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: key, Title: key, Phase: phase.Implementing,
		Generation: 1, Status: "in_progress", Rank: "A", LastDispatchSeq: 1,
	})

	shown := dispatch.Issue{Key: key, Status: "done", Title: key, Rank: "A",
		Labels: []string{dispatch.LegionLabel}, HandedOver: true, ResolvedRepo: "acme/widgets", LastSeq: 4}
	reread := shown
	reread.LastSeq = shown.LastSeq + 1
	client := &refusedOnceDispatch{outboxDispatch: outboxDispatch{issue: shown}, reread: reread}
	runner := &outbox{pool: pool, records: records, dispatch: client,
		handlers: []intake.Handler{engine, admission}, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, key, record.OrdinaryStatusWrite("retro", "in_progress", ""), time.Now()))

	if err := runner.execute(ctx, row); err != nil {
		t.Fatalf("execute the status write: %v", err)
	}
	if len(client.statuses) != 0 {
		t.Fatalf("status writes = %v, want none: the issue left the workflow under the write", client.statuses)
	}
	if before := storedIssueOf(t, ctx, pool, records, key); !workflow.InWorkflow(*before) {
		t.Fatalf("the record is already out of the workflow at phase %q before the close event, "+
			"so what follows would prove nothing about the event", before.Phase)
	}

	result, err := intake.ApplyFact(ctx, pool, "dispatch", "close:"+key,
		intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: 9, Type: "issue.closed",
			Status: "done", Title: key, Rank: "A"}, engine, admission)
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply the close event = %#v, %v", result, err)
	}

	stored := storedIssueOf(t, ctx, pool, records, key)
	if workflow.InWorkflow(*stored) {
		t.Fatalf("the recorded issue is still in the workflow at phase %q, want the close's own event to have taken it out",
			stored.Phase)
	}
}

func storedIssueOf(t *testing.T, ctx context.Context, pool *store.Pool, records record.Store, key string) *record.Issue {
	t.Helper()
	var stored *record.Issue
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stored, err = records.Issue(ctx, tx, key)
		return err
	}); err != nil {
		t.Fatalf("read the recorded issue %s: %v", key, err)
	}
	if stored == nil {
		t.Fatalf("%s is not recorded at all, want it recorded", key)
	}
	return stored
}
