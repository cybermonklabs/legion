package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestAReassertLeavesItsRecordedIssueInTheWorkflow(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 1, "LEGION", quietLogger())
	ctx := context.Background()

	for _, tc := range []struct {
		name  string
		key   string
		wrote string
	}{
		{name: "a session closed its own issue", key: "LEGION-771", wrote: "done"},
		{name: "a session parked its own issue to backlog", key: "LEGION-772", wrote: "backlog"},
		{name: "a session parked its own issue to icebox", key: "LEGION-773", wrote: "icebox"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			putOutboxIssue(t, pool, records, record.Issue{
				Key: tc.key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: tc.key, Title: tc.key, Phase: phase.Implementing,
				Generation: 1, Status: "in_progress",
			})

			shown := dispatch.Issue{Key: tc.key, Status: tc.wrote, Title: tc.key, Rank: "A",
				Labels: []string{dispatch.LegionLabel}, HandedOver: true, ResolvedRepo: "acme/widgets", LastSeq: 4}
			reread := shown
			reread.LastSeq = shown.LastSeq + 1
			client := &refusedOnceDispatch{outboxDispatch: outboxDispatch{issue: shown}, reread: reread}
			runner := &outbox{pool: pool, records: records, dispatch: client,
				handlers: []intake.Handler{engine, admission}, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, tc.key, record.ReassertStatusWrite("in_progress", tc.wrote, shown.LastSeq), time.Now()))

			if err := runner.execute(ctx, row); err != nil {
				t.Fatalf("execute the re-assert: %v", err)
			}
			if _, err := pool.Exec(ctx, "delete from outbox where id = $1", row.ID); err != nil {
				t.Fatalf("finish the re-assert row %d: %v", row.ID, err)
			}

			stored := storedIssueOf(t, ctx, pool, records, tc.key)
			if !workflow.InWorkflow(*stored) {
				t.Fatalf("the recorded issue is out of the workflow at phase %q status %q, want it still in: "+
					"the retry's read reached the engine and the session's own %s was taken for a person's",
					stored.Phase, stored.Status, tc.wrote)
			}
			if stored.Phase != phase.Implementing {
				t.Errorf("recorded phase = %q, want %q unchanged", stored.Phase, phase.Implementing)
			}
			if rows := outboxRowsOf(t, pool, tc.key); rows != 0 {
				t.Errorf("%d rows left for %s, want none: a linger would have queued its own", rows, tc.key)
			}
		})
	}
}

func TestQueuedLegacyReassertCannotReopenAnA2Issue(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"a1", "a2"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			const key = "LEGION-774"
			putOutboxIssue(t, pool, records, record.Issue{
				Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: key, Title: key, Phase: phase.Implementing,
				Generation: 1, Status: "in_progress",
			})
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := record.PutEngineIssue(ctx, tx, record.EngineIssue{
					IssueKey: key, Project: "LEGION", Status: "in_progress", Mode: mode,
					RunEpoch: 1, ModeEpoch: 1, Revision: 3, AppliedEventSeq: 3,
				})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			shown := dispatch.Issue{Key: key, Status: "done", Title: key, Rank: "A",
				Labels: []string{dispatch.LegionLabel}, HandedOver: true, ResolvedRepo: "acme/widgets", LastSeq: 4}
			client := &outboxDispatch{issue: shown}
			runner := &outbox{pool: pool, records: records, dispatch: client, log: quietLogger(),
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, key,
				record.ReassertStatusWrite("in_progress", "done", shown.LastSeq), time.Now()))
			if err := runner.execute(ctx, row); err != nil {
				t.Fatal(err)
			}
			if mode == "a2" {
				if len(client.statuses) != 0 {
					t.Fatalf("queued legacy row wrote %v over the A2 close", client.statuses)
				}
			} else if len(client.statuses) != 1 || client.statuses[0] != "in_progress" {
				t.Fatalf("A1 reassert wrote %v, want one in_progress", client.statuses)
			}
		})
	}
}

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
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, key, record.OrdinaryStatusWrite("testing", "in_progress", ""), time.Now()))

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
