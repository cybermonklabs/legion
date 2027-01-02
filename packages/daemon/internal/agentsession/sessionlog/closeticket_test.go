package sessionlog

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// agentsession_close_launch_ticket closes exactly the right it names, as the executor's own
// login calls it. A handoff closes only a consumed right, against a real child. A replay is taken
// only when it is the same close: reason, detail, child and leaf. A NULL identity never matches.
// A failed exec still closes on its leaf with no child.
//
// Each refusal case was a close the earlier function took: it closed a reserved right, a zero
// child, a replay with another child, and a right named with a NULL launcher, because a NULL
// comparison made its refusal test NULL rather than true.
func TestACloseTakesOnlyTheExactRightItNames(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	dsn := testdb.Database(t, "legion_sessionlog")
	l, _ := openLogAt(t, dsn, time.Minute)
	executor := OpenLoginForTest(t, ctx, l, dsn, "agentsession_executor")

	type right struct {
		sid      uuid.UUID
		reporter ExecutorCredential
		req      LaunchRequest
	}
	open := func(t *testing.T, name string, consume bool) right {
		t.Helper()
		sid, start := registeredToolWorkspace(t, l, name)
		reporter := reporterOf(t, start)
		epoch := acquire(t, l, sid, "driver")
		planCall(t, l, sid, epoch, 1, "c1")
		if consume {
			return right{sid, reporter, reserveAndConsume(t, l, sid, reporter, epoch, "c1")}
		}
		req := LaunchRequest{AttemptID: uuid.New(), LaunchKind: "call", CallID: "c1",
			Generation: 1, CgroupID: 77, LauncherID: uuid.New(), WorkspaceDir: start.WorkspaceDir}
		if _, err := l.ReserveToolAttempt(ctx, sid, reporter, epoch, req); err != nil {
			t.Fatalf("reserve c1: %v", err)
		}
		return right{sid, reporter, req}
	}
	// closeAs calls the function as the executor's login. launcher is a uuid.UUID, or nil for NULL.
	closeAs := func(r right, launcher any, reason, detail string, child Forker, leaf int64) (bool, error) {
		var closed bool
		err := executor.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
			return tx.QueryRow(ctx, pg.Write(`select public.agentsession_close_launch_ticket(
					$1::uuid, $2::text, $3::uuid, $4::text, $5::uuid, $6::uuid, $7::text, $8::text,
					$9::bigint, $10::bigint, $11::text, $12::bigint, $13::bigint, $14::bigint)`,
				r.sid, r.reporter.ExecutorID, r.reporter.Incarnation, r.reporter.Token, r.req.AttemptID, launcher,
				reason, detail, int64(child.PID), child.StartTicks, child.BootID,
				int64(child.PIDNamespace), int64(child.CgroupNamespace), leaf)).Scan(&closed)
		})
		return closed, err
	}
	invalid := func(err error) bool {
		var db *pgconn.PgError
		return errors.As(err, &db) && db.Code == "P1001"
	}
	stays := func(t *testing.T, r right, want string) {
		t.Helper()
		if state, reason := ticketState(t, l, r.req.AttemptID); state != want {
			t.Fatalf("the right is %s/%s; want it still %s", state, reason, want)
		}
	}

	t.Run("a_handoff_from_a_reserved_right", func(t *testing.T) {
		r := open(t, "close-reserved", false)
		if closed, err := closeAs(r, r.req.LauncherID, "handoff", "call c1", testForker(7001), 0); err != nil || closed {
			t.Fatalf("a handoff of a right never consumed answered %v, %v; want false", closed, err)
		}
		stays(t, r, "reserved")
	})
	t.Run("a_handoff_with_a_zero_child", func(t *testing.T) {
		r := open(t, "close-zero-child", true)
		for _, child := range []Forker{{}, {PID: 7002}, {PID: 7002, StartTicks: 1, BootID: "boot-1", PIDNamespace: 1}} {
			if closed, err := closeAs(r, r.req.LauncherID, "handoff", "call c1", child, 0); !invalid(err) {
				t.Fatalf("a handoff to %+v answered %v, %v; want P1001", child, closed, err)
			}
		}
		stays(t, r, "consumed")
	})
	t.Run("a_replay_with_another_child", func(t *testing.T) {
		r := open(t, "close-replay", true)
		if closed, err := closeAs(r, r.req.LauncherID, "handoff", "call c1", testForker(7003), 0); err != nil || !closed {
			t.Fatalf("the handoff answered %v, %v; want it taken", closed, err)
		}
		if closed, err := closeAs(r, r.req.LauncherID, "handoff", "call c1", testForker(7004), 0); err != nil || closed {
			t.Fatalf("a replay naming another child answered %v, %v; want false", closed, err)
		}
		if closed, err := closeAs(r, r.req.LauncherID, "handoff", "call c1", testForker(7003), 0); err != nil || !closed {
			t.Fatalf("the exact replay answered %v, %v; want it taken again", closed, err)
		}
		if closed, err := closeAs(r, r.req.LauncherID, "abort", "call c1", Forker{}, 0); err != nil || closed {
			t.Fatalf("an abort replayed over the handoff answered %v, %v; want false", closed, err)
		}
		if state, reason := ticketState(t, l, r.req.AttemptID); state != "closed" || reason != "handoff" {
			t.Fatalf("the right is %s/%s; want closed/handoff", state, reason)
		}
	})
	t.Run("a_null_launcher", func(t *testing.T) {
		r := open(t, "close-null-launcher", true)
		if closed, err := closeAs(r, nil, "abort", "no clone was made", Forker{}, 0); !invalid(err) {
			t.Fatalf("a close naming a NULL launcher answered %v, %v; want P1001", closed, err)
		}
		if closed, err := closeAs(r, uuid.New(), "abort", "no clone was made", Forker{}, 0); err != nil || closed {
			t.Fatalf("a close naming another launcher answered %v, %v; want false", closed, err)
		}
		stays(t, r, "consumed")
	})
	t.Run("an_abort_that_names_a_child", func(t *testing.T) {
		r := open(t, "close-abort-child", true)
		if closed, err := closeAs(r, r.req.LauncherID, "abort", "no clone was made", testForker(7005), 0); !invalid(err) {
			t.Fatalf("an abort naming a child answered %v, %v; want P1001", closed, err)
		}
		stays(t, r, "consumed")
	})
	t.Run("a_failed_exec_on_its_leaf", func(t *testing.T) {
		r := open(t, "close-exec-failed", true)
		const detail = "call c1 failed its exec: exec format error"
		if closed, err := closeAs(r, r.req.LauncherID, "exec_failed", detail, Forker{}, 99001); err != nil || !closed {
			t.Fatalf("the failed exec answered %v, %v; want it taken", closed, err)
		}
		if closed, err := closeAs(r, r.req.LauncherID, "exec_failed", detail, Forker{}, 99001); err != nil || !closed {
			t.Fatalf("the exact replay of the failed exec answered %v, %v; want it taken again", closed, err)
		}
		if closed, err := closeAs(r, r.req.LauncherID, "exec_failed", detail, Forker{}, 99002); err != nil || closed {
			t.Fatalf("a replay naming another leaf answered %v, %v; want false", closed, err)
		}
		if state, reason := ticketState(t, l, r.req.AttemptID); state != "closed" || reason != "exec_failed" {
			t.Fatalf("the right is %s/%s; want closed/exec_failed", state, reason)
		}
	})
}
