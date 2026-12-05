package daemon

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The paths of the drop of an include row (record.Store.DropStatusWrites; workflow's
// dropStatusWrites) that the tester's red tests in kept_include_row_test.go do not reach: they
// show the row gone at a person's stop and nothing written over it, but nothing of the issues the
// row moved, nor of a row the stop drops while its run is on (the architect's ruling
// dispatch://INFRA-4730/comment/efdda221-2d06-4e83-8a3a-9288833d3024, item k30).

// keptIncludeTodo is the controller's todo with parent include on LEGION-46, over the backlog
// Dispatch shows, which the record counted on each issue of moved.
func keptIncludeTodo(moved ...record.MovedStatus) record.StatusWrite {
	write := record.OrdinaryStatusWrite("todo", "backlog", "")
	write.IncludeParent, write.Controller, write.DispatchStatus = true, true, "backlog"
	write.Moved = &moved
	return write
}

// keptPersonsMove applies a person's move of LEGION-46 to status at seq through engine, as
// Dispatch's event brings it.
func keptPersonsMove(t *testing.T, pool *store.Pool, engine intake.Handler, seq int64, status string) {
	t.Helper()
	fact := intake.DispatchIssue{Key: "LEGION-46", ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated", Status: status,
		Title: "LEGION-46", Rank: "U", HandedOver: true}
	if result, err := intake.ApplyFact(context.Background(), pool, "dispatch", fmt.Sprintf("dropped-person-%d-%s", seq, status), fact, engine); err != nil || result.Refusal != nil {
		t.Fatalf("apply the person's %s on LEGION-46 at %d: %+v, %v", status, seq, result.Refusal, err)
	}
}

// The controller's todo with parent include on LEGION-46 counted in_progress on LEGION-44 and on
// LEGION-45 under it, the issues its option moves, while Dispatch shows LEGION-45 at backlog; a
// person's icebox of LEGION-44 took it out of work since, and Dispatch shows that icebox. A
// person's icebox on LEGION-46 drops the row, which never reached Dispatch, so it takes back each
// count the row put that still stands: LEGION-45 takes the backlog Dispatch shows of it and leaves
// Legion's work, and LEGION-44, whose record no longer holds the in_progress the row counted, is
// left at its icebox.
// Negative control, run when this was written and then reverted: with the drop keeping the row
// (c070af925), the row stayed queued after the person's icebox and nothing took back LEGION-45's
// count.
func TestAStopThatDropsAnIncludeRowTakesBackEachCountTheRowPutOnTheIssuesItMoves(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	seedRecord(t, pool, keptSeed("LEGION-46", "todo", "backlog"))
	seedRecord(t, pool, keptSeed("LEGION-45", "in_progress", "backlog"))
	seedRecord(t, pool, keptSeed("LEGION-44", "icebox", "icebox"))
	engine := keptEngine(records)
	keptQueueFenced(t, pool, records, "LEGION-46",
		keptIncludeTodo(record.MovedStatus{Issue: "LEGION-44", Status: "in_progress"}, record.MovedStatus{Issue: "LEGION-45", Status: "in_progress"}),
		record.Fence{Generation: 1, Entry: 2}, []intake.Handler{engine})

	keptPersonsMove(t, pool, engine, 101, "icebox")

	if rows := statusRowsOf(t, pool, "LEGION-46"); rows != 0 {
		t.Fatalf("LEGION-46 keeps %d status rows after the person's icebox, want the include row dropped", rows)
	}
	if parent := recordOf(t, pool, records, "LEGION-45"); record.InLegionsWork(parent) || parent.Status != "backlog" {
		t.Errorf("LEGION-45 after the drop reads %s in %q (in work %t), want the backlog Dispatch shows, out of Legion's work: the dropped row moved nothing",
			parent.Status, parent.Phase, record.InLegionsWork(parent))
	}
	if above := recordOf(t, pool, records, "LEGION-44"); above.Status != "icebox" {
		t.Errorf("LEGION-44 after the drop reads %s, want the icebox a later event left it at", above.Status)
	}
}

// A stop that drops the controller's todo on LEGION-46 while the row's run is on. The row has read
// Dispatch, which already holds a person's icebox and backlog of LEGION-46 and so shows the
// backlog the row observed. Held at that read (statusRowRead), the record takes the person's two
// moves: the icebox drops the row, and takes back LEGION-45's count where the row's parent include
// put one. The run goes on from memory, and the row's fence passes, since a stop raises no phase
// entry, and so would Dispatch's sequence fence, since the row's read came after the moves. The
// record holds LEGION-46 out of Legion's work, where the todo would take it in, so the row sends
// nothing (readStands, writeStands): its todo would land over the person's backlog, and its echo,
// which no queued row holds back, would take LEGION-46 back into Legion's work
// (TestAKeptIncludeTodoRowOverAPersonsBacklogDoesNotTakeTheIssueBackIntoWorkAtItsEcho). A todo
// with no option is written at the read's sequence (dispatch.Client.SetStatusAt); one with parent
// include goes through the status-change route, whose attempt is recorded under the row's lease
// before it is sent (putAttempt), which a row the drop deleted no longer holds.
// Negative control, run when this was written and then reverted: with readStands asking the
// record nothing past the fence, the outbox wrote the todo with no option over the person's
// backlog; the include row's attempt failed at its record, sending nothing.
func TestATodoAStopDropsWhileItRunsWritesNothingOverTheStop(t *testing.T) {
	t.Parallel()
	plain := record.OrdinaryStatusWrite("todo", "backlog", "")
	plain.Controller, plain.DispatchStatus = true, "backlog"
	for _, tc := range []struct {
		name  string
		write record.StatusWrite
		moved bool
	}{
		{name: "a todo with no option", write: plain},
		{name: "a todo with parent include", write: keptIncludeTodo(record.MovedStatus{Issue: "LEGION-45", Status: "in_progress"}), moved: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
			row := keptQueueFenced(t, pool, records, "LEGION-46", tc.write, record.Fence{Generation: 1, Entry: 2}, []intake.Handler{engine},
				keyAnswer{file: "status_change_include_parent.http"})
			row.client.issue.Status = "backlog"
			row.runner.dispatch = &keptShown{keyRuleDispatch: row.client, shown: map[string]string{"LEGION-45": "backlog"}}
			held := false
			row.runner.statusRowRead = func(_ context.Context, read record.OutboxRow, _ int64) {
				if held || read.Issue != "LEGION-46" {
					return
				}
				held = true
				keptPersonsMove(t, pool, engine, 101, "icebox")
				keptPersonsMove(t, pool, engine, 102, "backlog")
			}

			row.run()

			if !held {
				t.Fatalf("premise: the row never reached its read; logs: %s", row.logs.String())
			}
			if rows := statusRowsOf(t, pool, "LEGION-46"); rows != 0 {
				t.Fatalf("premise: LEGION-46 keeps %d status rows after the person's icebox, want the todo dropped under its run", rows)
			}
			if sent := append(row.client.keys(), row.client.statuses...); len(sent) != 0 {
				t.Errorf("the outbox sent %v: the controller's todo on LEGION-46, dropped by the person's icebox while it ran, went to Dispatch over the person's backlog", sent)
			}
			if got := recordOf(t, pool, records, "LEGION-46"); record.InLegionsWork(got) {
				t.Errorf("LEGION-46 stands in Legion's work (%s, %s) after the run: a person stopped it", got.Phase, got.Status)
			}
			if parent := recordOf(t, pool, records, "LEGION-45"); tc.moved && record.InLegionsWork(parent) {
				t.Errorf("LEGION-45 stands in Legion's work at %s after the run, want the backlog Dispatch shows: the dropped row moved nothing", parent.Status)
			}
		})
	}
}
