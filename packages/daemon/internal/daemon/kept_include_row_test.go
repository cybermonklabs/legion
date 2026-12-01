package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The tester's red tests of INFRA-4730 at 58c85f51 (c070af925): an include row the drop keeps
// (record.Store.DropStatusWrites) writes over a later stop of its issue, and its echo takes the issue
// back into Legion's work. R20: "R19's rule that nothing a person stopped starts by itself holds";
// DropStatusWrites: "It writes over no move that would have dropped it". At 5f847898 the row was
// dropped at the person's move.

// keptShown is an option row's key-rule Dispatch whose read of each issue of shown answers the
// status shown names for it, and records each such read; every other read and write is the
// key-rule Dispatch's.
type keptShown struct {
	*keyRuleDispatch
	shown map[string]string
	read  []string
}

func (d *keptShown) GetIssue(ctx context.Context, key string) (dispatch.Issue, error) {
	status, moved := d.shown[key]
	if !moved {
		return d.keyRuleDispatch.GetIssue(ctx, key)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.read = append(d.read, key)
	return dispatch.Issue{Key: key, Project: "LEGION", Status: status, LastSeq: 100}, nil
}

// keptEngine is a workflow engine over records.
func keptEngine(records record.Store) *workflow.Engine {
	return workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger())
}

// keptSeed is key counted at status while Dispatch shows shown, past every event of the captured
// answers.
func keptSeed(key, status, shown string) record.Issue {
	return record.Issue{Key: key, Status: status, DispatchStatus: shown, LastDispatchSeq: 100, SeenSeq: 100}
}

// keptQueueFenced queues write on issue with fence and returns its option row over a key-rule Dispatch.
// keptQueueFenced queues write as issue's status row on pool at fence, over a key-rule Dispatch
// giving script, with handlers applying the facts the row makes (queueStatusRow at a fence the
// test names).
func keptQueueFenced(t *testing.T, pool *store.Pool, records record.Store, issue string, write record.StatusWrite, fence record.Fence,
	handlers []intake.Handler, script ...keyAnswer) *optionRow {
	t.Helper()
	queued, err := record.NewOutboxRow(issue, record.Fenced(write, fence), time.Now())
	if err != nil {
		t.Fatalf("new outbox row: %v", err)
	}
	enqueueOutbox(t, pool, records, queued)
	var id int64
	if err := pool.QueryRow(context.Background(), "select id from outbox where issue = $1 and kind = 'dispatch_status'", issue).Scan(&id); err != nil {
		t.Fatalf("read the id of the row of %s: %v", issue, err)
	}
	client := newKeyRuleDispatch(t, dispatch.Issue{Key: issue, Status: "in_progress", LastSeq: 10}, script...)
	logs := &syncBuffer{}
	runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: client, handlers: handlers,
		now: time.Now, log: slog.New(slog.NewJSONHandler(logs, nil))}
	return &optionRow{t: t, pool: pool, runner: runner, client: client, issue: issue, id: id, logs: logs}
}

// Attack (c), a kept row over a person's later move, through the real outbox. The state is the
// one the controller's todo with parent include on LEGION-46 (Dispatch backlog, under LEGION-45 at
// backlog) leaves: the todo counted as a return, which raised LEGION-46's phase entry (fence
// {1 2}), and the in_progress counted on LEGION-45. Before the row runs, a person moves LEGION-46 to
// icebox and back to backlog, the status the row observed; the engine takes both (a stop raises no
// entry). c070af925 keeps the row at the drop. The row must write nothing over the person's
// backlog (record.Store.DropStatusWrites: "It writes over no move that would have dropped it";
// workflow's applyStatus: "no status write the daemon queued before it lands over it").
func TestAKeptIncludeTodoRowIsNotWrittenOverAPersonsLaterBacklog(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	seedRecord(t, pool, keptSeed("LEGION-46", "todo", "backlog"))
	seedRecord(t, pool, keptSeed("LEGION-45", "in_progress", "backlog"))
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: "LEGION-46", Role: claim.RolePlanner, Claim: "planner-claim", Entry: 1})
	}); err != nil {
		t.Fatalf("raise the phase entry of LEGION-46: %v", err)
	}
	engine := keptEngine(records)
	write := record.OrdinaryStatusWrite("todo", "backlog", "")
	write.IncludeParent, write.Controller, write.DispatchStatus = true, true, "backlog"
	write.Moved = &[]record.MovedStatus{{Issue: "LEGION-45", Status: "in_progress"}}
	row := keptQueueFenced(t, pool, records, "LEGION-46", write, record.Fence{Generation: 1, Entry: 2}, []intake.Handler{engine},
		keyAnswer{file: "status_change_include_parent.http"})
	row.client.issue.Status = "backlog"
	d := &keptShown{keyRuleDispatch: row.client, shown: map[string]string{"LEGION-45": "backlog"}}
	row.runner.dispatch = d

	for i, status := range []string{"icebox", "backlog"} {
		fact := intake.DispatchIssue{Key: "LEGION-46", ResolvedRepo: "acme/widgets", Seq: int64(101 + i), Type: "issue.updated", Status: status,
			Title: "LEGION-46", Rank: "U", HandedOver: true}
		if result, err := intake.ApplyFact(context.Background(), pool, "dispatch", fmt.Sprintf("kept-person-%s", status), fact, engine); err != nil || result.Refusal != nil {
			t.Fatalf("apply the person's %s on LEGION-46: %+v, %v", status, result.Refusal, err)
		}
	}
	got := recordOf(t, pool, records, "LEGION-46")
	var fence record.Fence
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		fence, err = record.ReadFence(ctx, tx, records, "LEGION-46", false)
		return err
	}); err != nil {
		t.Fatalf("read the fence of LEGION-46: %v", err)
	}
	t.Logf("LEGION-46 after the person's icebox and backlog: phase %s status %s dispatch %s seen %d fence %+v; status rows %d",
		got.Phase, got.Status, got.DispatchStatus, got.SeenSeq, fence, statusRowsOf(t, pool, "LEGION-46"))
	if record.InLegionsWork(got) || got.DispatchStatus != "backlog" {
		t.Fatalf("premise: LEGION-46 after the person's moves reads %s in %s (Dispatch %s), want it out of work with Dispatch at backlog", got.Status, got.Phase, got.DispatchStatus)
	}
	if statusRowsOf(t, pool, "LEGION-46") == 0 {
		t.Logf("the controller's row was dropped at the person's move: nothing goes over it")
		return
	}
	row.run()
	t.Logf("keys sent %v; moved issues read %v; queued %t", row.client.keys(), d.read, row.queued())
	if keys := row.client.keys(); len(keys) != 0 {
		t.Errorf("the outbox sent %v: the controller's todo with include_parent on LEGION-46, queued before the person's icebox and backlog, went to Dispatch over the person's backlog", keys)
	}
}

// Attack (c), a kept row over the controller's own later backlog, through the real outbox. The
// controller's todo with parent include on LEGION-46 (Dispatch backlog) was counted as a return
// (fence {1 2}) and then its backlog on LEGION-46 was counted (a stop, no new entry), whose drop
// kept the include row; the backlog's own row (over the backlog the copy shows) is queued after
// it. Dispatch shows the backlog both rows observed. The include row must write nothing: the
// controller's later backlog is what it asked for last.
func TestAKeptIncludeTodoRowIsNotWrittenOverTheControllersLaterBacklog(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	seedRecord(t, pool, keptSeed("LEGION-46", "backlog", "backlog"))
	seedRecord(t, pool, keptSeed("LEGION-45", "in_progress", "backlog"))
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: "LEGION-46", Role: claim.RolePlanner, Claim: "planner-claim", Entry: 1})
	}); err != nil {
		t.Fatalf("raise the phase entry of LEGION-46: %v", err)
	}
	engine := keptEngine(records)
	write := record.OrdinaryStatusWrite("todo", "backlog", "")
	write.IncludeParent, write.Controller, write.DispatchStatus = true, true, "backlog"
	write.Moved = &[]record.MovedStatus{{Issue: "LEGION-45", Status: "in_progress"}}
	row := keptQueueFenced(t, pool, records, "LEGION-46", write, record.Fence{Generation: 1, Entry: 2}, []intake.Handler{engine},
		keyAnswer{file: "status_change_include_parent.http"})
	later := record.OrdinaryStatusWrite("backlog", "backlog", "")
	later.Controller, later.DispatchStatus = true, "backlog"
	queued, err := record.NewOutboxRow("LEGION-46", record.Fenced(later, record.Fence{Generation: 1, Entry: 2}), time.Now())
	if err != nil {
		t.Fatalf("new outbox row: %v", err)
	}
	enqueueOutbox(t, pool, records, queued)
	row.client.issue.Status = "backlog"
	row.client.changedTo = "todo"
	d := &keptShown{keyRuleDispatch: row.client, shown: map[string]string{"LEGION-45": "backlog"}}
	row.runner.dispatch = d
	row.run()
	if err := row.runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the outbox again: %v", err)
	}
	got := recordOf(t, pool, records, "LEGION-46")
	t.Logf("keys sent %v; moved issues read %v; status rows left %d; LEGION-46 phase %s status %s dispatch %s",
		row.client.keys(), d.read, statusRowsOf(t, pool, "LEGION-46"), got.Phase, got.Status, got.DispatchStatus)
	if keys := row.client.keys(); len(keys) != 0 {
		t.Errorf("the outbox sent %v: the controller's todo with include_parent on LEGION-46 went to Dispatch after the controller's own later backlog", keys)
	}
}

// TestAKeptIncludeTodoRowIsNotWrittenOverAPersonsLaterBacklog, carried one step on: the todo
// the outbox wrote over the person's backlog comes back as Dispatch's event with the daemon's
// actor; no row of LEGION-46 is queued any more, so the engine takes it as any other
// (workflow's dispatchIssue). R20 holds "R19's rule that nothing a person stopped starts by
// itself": LEGION-46, which the person left at backlog, must not stand in Legion's work after it.
func TestAKeptIncludeTodoRowOverAPersonsBacklogDoesNotTakeTheIssueBackIntoWorkAtItsEcho(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	seedRecord(t, pool, keptSeed("LEGION-46", "todo", "backlog"))
	seedRecord(t, pool, keptSeed("LEGION-45", "in_progress", "backlog"))
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: "LEGION-46", Role: claim.RolePlanner, Claim: "planner-claim", Entry: 1})
	}); err != nil {
		t.Fatalf("raise the phase entry of LEGION-46: %v", err)
	}
	engine := keptEngine(records)
	write := record.OrdinaryStatusWrite("todo", "backlog", "")
	write.IncludeParent, write.Controller, write.DispatchStatus = true, true, "backlog"
	write.Moved = &[]record.MovedStatus{{Issue: "LEGION-45", Status: "in_progress"}}
	row := keptQueueFenced(t, pool, records, "LEGION-46", write, record.Fence{Generation: 1, Entry: 2}, []intake.Handler{engine},
		keyAnswer{file: "status_change_include_parent.http"})
	row.client.issue.Status = "backlog"
	row.runner.dispatch = &keptShown{keyRuleDispatch: row.client, shown: map[string]string{"LEGION-45": "in_progress"}}
	apply := func(seq int64, status string, daemon bool) {
		t.Helper()
		fact := intake.DispatchIssue{Key: "LEGION-46", ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated", Status: status,
			Title: "LEGION-46", Rank: "U", HandedOver: true, DaemonActor: daemon}
		if result, err := intake.ApplyFact(context.Background(), pool, "dispatch", fmt.Sprintf("kept3-%d-%s", seq, status), fact, engine); err != nil || result.Refusal != nil {
			t.Fatalf("apply the %s of LEGION-46 at %d: %+v, %v", status, seq, result.Refusal, err)
		}
	}
	apply(101, "icebox", false)
	apply(102, "backlog", false)
	stopped := recordOf(t, pool, records, "LEGION-46")
	t.Logf("LEGION-46 after the person's icebox and backlog: phase %s status %s dispatch %s", stopped.Phase, stopped.Status, stopped.DispatchStatus)
	row.run()
	t.Logf("keys sent %v; status rows left %d", row.client.keys(), statusRowsOf(t, pool, "LEGION-46"))
	if len(row.client.keys()) == 0 {
		t.Logf("the outbox wrote nothing over the person's backlog")
		return
	}
	apply(103, "todo", true)
	got := recordOf(t, pool, records, "LEGION-46")
	t.Logf("LEGION-46 after the echo of the daemon's todo: phase %s status %s dispatch %s in work %t", got.Phase, got.Status, got.DispatchStatus, record.InLegionsWork(got))
	if record.InLegionsWork(got) {
		t.Errorf("LEGION-46 stands in Legion's work (%s, %s) after the echo of the todo the outbox wrote over the person's backlog: a person stopped it, and it started again by itself", got.Phase, got.Status)
	}
}
