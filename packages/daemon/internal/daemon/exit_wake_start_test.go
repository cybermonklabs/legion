package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestAStartForARootArchitectWhoseOwnExitEndedItsSessionStartsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		task bool
	}{
		{name: "a message's start"},
		{name: "a task's start", task: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			token := exitedRootArchitect(t, sup)
			machine, _ := sup.Machine(token)
			logged := &testlog.Buffer{}
			runner := &outbox{log: slog.New(slog.NewJSONHandler(logged, nil)), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, project: "legion",
				tokens: outboxTokens{}, stateDir: t.TempDir(), now: time.Now,
				acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
					return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-1"}, nil
				}}}
			root := readIssue(t, pool, "LEGION-1")
			taskStart := record.SuperviseRequest{Op: "start", Tree: "LEGION-1", Role: claim.RoleArchitect, Generation: 1, Phase: root.Phase, Task: "review the issue"}
			wakeStart := workflow.SessionWakeRow(*root, pods.WakeRoleMessage, string(token), "event-kept-1", "event-kept-2")
			run := func(start record.SuperviseRequest) record.OutboxRow {
				t.Helper()
				row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, root.Key, start, time.Now()))
				if err := runner.execute(ctx, row); err != nil {
					t.Fatalf("run the start %+v: %v", start, err)
				}
				testwait.Returns(t, "the architect's machine's decisions in flight to end", machine.Wait)
				if tc.task {
					want := fmt.Sprintf("outbox:%d", row.ID)
					var deliveries []string
					if err := pool.QueryRow(ctx, `select deliveries from outbox where id = $1`, row.ID).Scan(&deliveries); err != nil {
						t.Fatalf("read the task's start row %d: %v", row.ID, err)
					}
					if !slices.Equal(deliveries, []string{want}) || machine.Claim().Pending == nil || machine.Claim().Pending.ID != want {
						t.Fatalf("start row %d carries %q and the supervisor has %+v, want task delivery %s in both", row.ID, deliveries, machine.Claim().Pending, want)
					}
					if err := runner.finish(ctx, row, nil); err != nil {
						t.Fatalf("finish the start row %d: %v", row.ID, err)
					}
					return row
				}
				joining, err := pool.BeginTx(ctx, pgx.TxOptions{})
				if err != nil {
					t.Fatal(err)
				}
				defer joining.Rollback(ctx)
				joined, err := records.JoinStartDeliveries(ctx, joining, row.ID, []string{"event-kept-late", "event-kept-2"})
				if err != nil || !joined {
					t.Fatalf("join the wake arriving during the lease = %t, %v", joined, err)
				}
				finished := make(chan error, 1)
				go func() { finished <- runner.finish(ctx, row, nil) }()
				holder := int32(joining.Conn().PgConn().PID())
				testwait.Eventually(t, "outbox finish waits on the transaction joining a late delivery", func() bool {
					var waiting bool
					err := pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity
						where datname = current_database() and $1::int = any(pg_blocking_pids(pid)))`, holder).Scan(&waiting)
					return err == nil && waiting
				})
				if err := joining.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				if err := <-finished; err != nil {
					t.Fatalf("finish the start row %d: %v", row.ID, err)
				}
				return row
			}

			called := len(rt.Calls())
			start := wakeStart
			if tc.task {
				start = taskStart
			}
			row := run(start)
			launches := launchesSince(rt, token, called)
			if len(launches) != 1 || launches[0].Method != "Resume" ||
				(launches[0].Spec.ResumeSessionFile != "/tmp/root.jsonl" && launches[0].Spec.ResumeSession != "ses-root") {
				t.Fatalf("the start launched %+v, want one resume of the session the exit kept, ses-root (/tmp/root.jsonl)", launches)
			}
			if held := machine.Claim(); held.Session != "ses-root" || held.Pending == nil || held.Pending.Task != start.Task {
				t.Fatalf("the started architect records session %q and task %+v; want its kept session ses-root and the start's task %q",
					held.Session, held.Pending, start.Task)
			}
			receipts := jsonLines(t, logged, "outbox start row settled with deliveries")
			if len(receipts) != 1 || receipts[0]["row"] != float64(row.ID) {
				t.Fatalf("settled deliveries = %v, want one record for start row %d", receipts, row.ID)
			}
			want := []any{"event-kept-1", "event-kept-2", "event-kept-late"}
			if tc.task {
				want = []any{fmt.Sprintf("outbox:%d", row.ID)}
			}
			ids, _ := receipts[0]["deliveries"].([]any)
			if !slices.Equal(ids, want) {
				t.Fatalf("start row %d settled with deliveries %v, want %v", row.ID, ids, want)
			}
			if tc.task {
				resume := taskStart
				resume.ResumeTask = true
				next := leasedOutboxRow(t, pool, records, mustOutboxRow(t, root.Key, resume, time.Now()))
				request := taskOfStartRow(next.ID, token, resume)
				if !keepsStartTask(machine.Claim(), &request) {
					t.Fatalf("the resume fixture does not inherit the original pending task: %+v", machine.Claim().Pending)
				}
				if err := runner.execute(ctx, next); err != nil {
					t.Fatalf("resume with the original task still pending: %v", err)
				}
				testwait.Returns(t, "the inherited task's resume to finish", machine.Wait)
				var carried []string
				if err := pool.QueryRow(ctx, `select deliveries from outbox where id = $1`, next.ID).Scan(&carried); err != nil || len(carried) != 0 {
					t.Fatalf("the later resume carries %q (%v), want no delivery of the inherited task", carried, err)
				}
				var start int64
				if err := pool.QueryRow(ctx, `select start_row from architect_start_causes
					where architect = $1 and kind = 'task' and cause = $2`, token, want[0]).Scan(&start); err != nil || start != row.ID {
					t.Fatalf("the task links to start %d (%v), want its original start %d", start, err, row.ID)
				}
				if err := runner.finish(ctx, next, nil); err != nil {
					t.Fatalf("finish the inherited task's resume: %v", err)
				}
			}
		})
	}
}
