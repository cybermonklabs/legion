package record

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// A task_branch row names the generation and the task whose branch it makes on GitHub, runs on the
// lifecycle lane beside the issue's own branch row, and reads back as it was queued, with the
// commit each need's branch stood at once its first run kept it. A row that names no task makes no
// branch, and a kept head that is no branch's full commit id merges nothing a retry can trust, so
// each is refused where it is queued.
func TestATaskBranchRowNamesItsTask(t *testing.T) {
	now := time.Date(2026, 11, 17, 20, 0, 0, 0, time.UTC)
	row, err := NewOutboxRow("LEGION-208", TaskBranch{Generation: 2, Task: "b"}, now)
	must(t, err)
	if row.Kind != OutboxKindTaskBranch || string(row.Kind) != "task_branch" {
		t.Fatalf("row kind = %q, want task_branch", row.Kind)
	}
	payload, err := DecodeOutboxPayload(row)
	must(t, err)
	if want := (TaskBranch{Generation: 2, Task: "b"}); !reflect.DeepEqual(payload, want) {
		t.Fatalf("decoded %#v, want %#v", payload, want)
	}
	if lane := LaneOf(OutboxKindTaskBranch); lane != LaneLifecycle {
		t.Fatalf("LaneOf(task_branch) = %q, want the lifecycle lane, beside issue_branch", lane)
	}
	if _, err := NewOutboxRow("LEGION-208", TaskBranch{Generation: 2}, now); err == nil {
		t.Fatal("a task_branch row that names no task was queued, want it refused")
	}
	const head = "0123456789abcdef0123456789abcdef01234567"
	kept := TaskBranch{Generation: 2, Task: "d", Heads: map[string]string{"legion/LEGION-208.a": head}}
	row, err = NewOutboxRow("LEGION-208", kept, now)
	must(t, err)
	if payload, err := DecodeOutboxPayload(row); err != nil || !reflect.DeepEqual(payload, kept) {
		t.Fatalf("decoded %#v, %v; want %#v with the need's head it keeps", payload, err, kept)
	}
	for _, heads := range []map[string]string{{"legion/LEGION-208.a": "main"}, {"legion/LEGION-208.a": strings.ToUpper(head)}, {"": head}} {
		if _, err := NewOutboxRow("LEGION-208", TaskBranch{Generation: 2, Task: "d", Heads: heads}, now); err == nil {
			t.Errorf("a task_branch row keeping heads %v was queued, want it refused: each is a need's branch and the full commit id it stood at", heads)
		}
	}
}

func TestTheOutboxDoesNotRetargetATaskBranchRow(t *testing.T) {
	st := migratedStore(t)
	inTx(t, st, func(tx pgx.Tx) {
		ctx := t.Context()
		records := NewStore()
		putTasks(t, tx, planIssue, 1, 1, "b")
		_, err := tx.Exec(ctx, `update plan_tasks set branch_allocation = 18 where issue = $1 and task = 'b'`, planIssue)
		must(t, err)
		const branch, head = "legion/LEGION-208.a", "0123456789abcdef0123456789abcdef01234567"
		current, err := NewOutboxRow(planIssue, TaskBranch{Generation: 1, Task: "b", Attempt: 3, Allocation: 18,
			Heads: map[string]string{branch: head}}, time.Now())
		must(t, err)
		currentID, err := records.EnqueueID(ctx, tx, current)
		must(t, err)
		row, err := NewOutboxRow(planIssue, TaskBranch{Generation: 1, Task: "b", Attempt: 3, Allocation: 17}, time.Now())
		must(t, err)
		id, err := records.EnqueueID(ctx, tx, row)
		must(t, err)
		var allocation int64
		must(t, tx.QueryRow(ctx, `select (payload->>'allocation')::bigint from outbox where id = $1`, id).Scan(&allocation))
		if allocation != 17 {
			t.Errorf("queued allocation = %d, want 17 from the producer, not 18 from the current task", allocation)
		}
		var checkpoint string
		must(t, tx.QueryRow(ctx, `select coalesce(payload->'heads'->>$2, '') from outbox where id = $1`, currentID, branch).Scan(&checkpoint))
		if checkpoint != head {
			t.Errorf("the new allocation's kept head = %q, want %s even after the stale row queues", checkpoint, head)
		}
	})
}

// A start of an issue's role waits for no task_branch row of its issue: a task's branch serves the
// steps of that task alone, so a branch GitHub keeps refusing holds no start of the issue, as the
// issue's own branch row does. While the row runs, the lifecycle lane holds the start behind it, as
// it holds each lifecycle row of the issue behind the one that runs; once the row waits on its
// backoff, the start is due. A start of another issue waits for nothing of this one.
//
// The control: the start of a role of an issue waits for each older task_branch row of its issue,
// as it waits for the issue's own branch row, where the start stays behind the row on its backoff.
func TestAStartWaitsForNoTaskBranchRowOfItsIssue(t *testing.T) {
	t.Run("queued, leased and backed off", func(t *testing.T) {
		ctx := context.Background()
		st := migratedStore(t)
		records := NewStore()
		now := time.Now().UTC().Truncate(time.Microsecond)
		enqueue := func(tx pgx.Tx, issue string, payload OutboxPayload) {
			t.Helper()
			row, err := NewOutboxRow(issue, payload, now)
			must(t, err)
			must(t, records.Enqueue(ctx, tx, row))
		}
		start := func(issue string) SuperviseRequest {
			return SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleImplementer, Generation: 1}
		}
		inTx(t, st, func(tx pgx.Tx) {
			enqueue(tx, "LEGION-208", TaskBranch{Generation: 1, Task: "b"})
			enqueue(tx, "LEGION-208", start("LEGION-208"))
			enqueue(tx, "LEGION-209", start("LEGION-209"))
		})
		var branch OutboxRow
		inTx(t, st, func(tx pgx.Tx) {
			due, err := records.DueRows(ctx, tx, "LEGION", "", nil, now.Add(time.Hour))
			must(t, err)
			if keys, want := outboxKeys(due), []string{"task_branch:LEGION-208", "supervise:LEGION-208:start", "supervise:LEGION-209:start"}; !reflect.DeepEqual(keys, want) {
				t.Fatalf("due rows = %v, want %v: LEGION-208's start waits for no task's branch row", keys, want)
			}
			leased, ok, err := records.ClaimRow(ctx, tx, due[0].ID, now, time.Minute)
			must(t, err)
			if !ok {
				t.Fatal("the task_branch row was not claimed")
			}
			branch = leased
		})
		inTx(t, st, func(tx pgx.Tx) {
			held, err := records.HeldRows(ctx, tx, "LEGION", "LEGION-208", now)
			must(t, err)
			if len(held) != 1 || held[0].Kind != OutboxKindSupervise || held[0].WaitsOn != branch.ID {
				t.Fatalf("held rows of LEGION-208 = %#v, want its start, waiting on the running task_branch row %d", held, branch.ID)
			}
			must(t, records.RetryOutbox(ctx, tx, branch.ID, branch.LeaseToken, now.Add(time.Minute), "GitHub answered 500", nil))
		})
		inTx(t, st, func(tx pgx.Tx) {
			due, err := records.DueRows(ctx, tx, "LEGION", "LEGION-208", nil, now)
			must(t, err)
			if keys, want := outboxKeys(due), []string{"supervise:LEGION-208:start"}; !reflect.DeepEqual(keys, want) {
				t.Fatalf("due rows of LEGION-208 while its task's branch row waits on its backoff = %v, want %v", keys, want)
			}
		})
	})
	t.Run("a start is due while the branch row backs off", func(t *testing.T) {
		ctx := context.Background()
		st := migratedStore(t)
		records := NewStore()
		now := time.Now().UTC().Truncate(time.Microsecond)
		inTx(t, st, func(tx pgx.Tx) {
			row, err := NewOutboxRow("LEGION-208", TaskBranch{Generation: 1, Task: "b"}, now)
			must(t, err)
			id, err := records.EnqueueID(ctx, tx, row)
			must(t, err)
			start, err := NewOutboxRow("LEGION-208", SuperviseRequest{
				Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 1,
			}, now)
			must(t, err)
			must(t, records.Enqueue(ctx, tx, start))
			branch, ok, err := records.ClaimRow(ctx, tx, id, now, time.Minute)
			must(t, err)
			if !ok {
				t.Fatal("the task_branch row was not claimed")
			}
			must(t, records.RetryOutbox(ctx, tx, branch.ID, branch.LeaseToken, now.Add(time.Minute), "GitHub answered 500", nil))
		})
		inTx(t, st, func(tx pgx.Tx) {
			due, err := records.DueRows(ctx, tx, "LEGION", "LEGION-208", nil, now)
			must(t, err)
			if keys, want := outboxKeys(due), []string{"supervise:LEGION-208:start"}; !reflect.DeepEqual(keys, want) {
				t.Fatalf("due rows of LEGION-208 while its task's branch row waits on its backoff = %v, want %v", keys, want)
			}
		})
	})
}
