package pg

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

func TestTheEngineKeyDiffersFromEveryOtherKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, testdb.PlainDatabase(t, "legion_engine_lock_namespace"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	keys := Keys()
	if i := slices.Index(keys, KeyEngine); i <= 0 || keys[i-1] != KeyBarrier {
		t.Fatal("the engine key must follow the project barrier in the registry")
	}
	if problems := keyCollisions(t, ctx, conn, keys); len(problems) != 0 {
		t.Errorf("registry collisions: %s", strings.Join(problems, "; "))
	}
	for _, stmt := range []Statement{Lock(KeyEngine, "tree/probe"), LockEngineKeys([]string{"tree/probe"})} {
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if err := stmt.refusal(); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatal(err)
		}
		var namespace string
		if err := tx.QueryRow(ctx, `select classid::text from pg_locks
			where pid = pg_backend_pid() and locktype = 'advisory' and objsubid = 2
			and objid = hashtext('tree/probe')::oid and granted`).Scan(&namespace); err != nil {
			t.Fatal(err)
		}
		if namespace != KeyEngine.namespace {
			t.Errorf("statement %q took namespace %s, want the engine's %s", stmt.sql, namespace, KeyEngine.namespace)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

func TestEveryKeyOfMainKeepsItsValue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := testdb.PlainDatabase(t, "legion_lock_registry")
	first, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = first.Close(context.Background()) })
	second, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = second.Close(context.Background()) })
	raw, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	counted := Wrap(raw)
	t.Cleanup(counted.Close)
	expression := func(statement, function string) string {
		t.Helper()
		prefix := "select " + function + "("
		if !strings.HasPrefix(statement, prefix) || !strings.HasSuffix(statement, ")") {
			t.Fatalf("cannot read %s expression from %q", function, statement)
		}
		return strings.TrimSuffix(strings.TrimPrefix(statement, prefix), ")")
	}
	values := []struct {
		name, registry, legacy string
		args, legacyArgs       []any
	}{
		{"give up", expression(takeGiveUp, "pg_advisory_xact_lock"), `hashtext('legion.intake_give_up_notice:' || $1::text)`, []any{"INFRA"}, []any{"INFRA"}},
		{"lifecycle", expression(takeLifecycle, "pg_advisory_xact_lock"), `hashtext('legion.outbox.lifecycle:' || $1::text)`, []any{"LEGION-1"}, []any{"LEGION-1"}},
		{"catch up", expression(takeCatchUp, "pg_advisory_xact_lock"), `hashtext('legion.outbox.catch-up:' || $1::text)`, []any{"LEGION-1"}, []any{"LEGION-1"}},
		{"hook prompts", expression(takeHookPrompts, "pg_advisory_xact_lock"), `hashtextextended($1, 0)`, []any{"LEGION-1", "implementer"}, []any{"hook-prompts-message:LEGION-1:implementer"}},
		{"merge read", expression(tryMergeRead, "pg_try_advisory_lock"), `hashtext('legion.merge_read')`, nil, nil},
		{"migrate", expression(takeMigrate, "pg_advisory_xact_lock"), `1208001`, nil, nil},
	}
	daemonExpr, ok := strings.CutPrefix(tryDaemon, "select key, pg_try_advisory_lock(key), pg_backend_pid() from ")
	if !ok || !strings.HasSuffix(daemonExpr, " as key") {
		t.Fatal("cannot read daemon key expression")
	}
	values = append(values, struct {
		name, registry, legacy string
		args, legacyArgs       []any
	}{"daemon", strings.TrimSuffix(daemonExpr, " as key"), `hashtextextended('legion.daemon:' || $1::text, 0)`, []any{"INFRA"}, []any{"INFRA"}})
	for _, row := range values {
		t.Run(row.name+" value", func(t *testing.T) {
			var got, want int64
			if err := first.QueryRow(ctx, "select ("+row.registry+")::bigint", row.args...).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if err := second.QueryRow(ctx, "select ("+row.legacy+")::bigint", row.legacyArgs...).Scan(&want); err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Fatalf("registry key = %d, main key = %d", got, want)
			}
		})
	}
	t.Run("pause value", func(t *testing.T) {
		var firstHalf, secondHalf, oldFirst, oldSecond int32
		if err := first.QueryRow(ctx, "select "+expression(takePause, "pg_advisory_xact_lock"), "LEGION-1").Scan(&firstHalf, &secondHalf); err != nil {
			t.Fatal(err)
		}
		if err := second.QueryRow(ctx, `select hashtext('legion.pause.issue'), hashtext($1::text)`, "LEGION-1").Scan(&oldFirst, &oldSecond); err != nil {
			t.Fatal(err)
		}
		if firstHalf != oldFirst || secondHalf != oldSecond {
			t.Fatalf("registry pair = (%d,%d), main pair = (%d,%d)", firstHalf, secondHalf, oldFirst, oldSecond)
		}
	})
	cases := []struct {
		name       string
		key        Key
		parameters []any
		probe      string
		probeArgs  []any
	}{
		{"give up", KeyIntakeGiveUpNotice, []any{"INFRA"}, `select pg_try_advisory_xact_lock(hashtext('legion.intake_give_up_notice:' || $1::text))`, []any{"INFRA"}},
		{"lifecycle", KeyOutboxLifecycle, []any{"LEGION-1"}, `select pg_try_advisory_xact_lock(hashtext('legion.outbox.lifecycle:' || $1::text))`, []any{"LEGION-1"}},
		{"catch up", KeyOutboxCatchUp, []any{"LEGION-1"}, `select pg_try_advisory_xact_lock(hashtext('legion.outbox.catch-up:' || $1::text))`, []any{"LEGION-1"}},
		{"hook prompts", KeyHookPromptsMessage, []any{"LEGION-1", "implementer"}, `select pg_try_advisory_xact_lock(hashtextextended($1, 0))`, []any{"hook-prompts-message:LEGION-1:implementer"}},
		{"pause", KeyPauseIssue, []any{"LEGION-1"}, `select pg_try_advisory_xact_lock(hashtext('legion.pause.issue'), hashtext($1::text))`, []any{"LEGION-1"}},
		{"worker order", KeyWorkerOrder, []any{"LEGION-1"}, `select pg_try_advisory_xact_lock_shared(hashtext('legion.worker.order'), hashtext($1::text))`, []any{"LEGION-1"}},
		{"migrate", KeyMigrate, nil, `select pg_try_advisory_xact_lock(1208001)`, nil},
		{"session evidence table", KeyEvidenceTable, nil, `select pg_try_advisory_xact_lock(hashtext('public.legion_session_evidence'))`, nil},
	}
	for _, row := range cases {
		t.Run(row.name, func(t *testing.T) {
			tx, err := first.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := tx.Rollback(ctx); err != nil {
					t.Errorf("rollback: %v", err)
				}
			})
			if err := TakeLock(ctx, tx, row.key, row.parameters...); err != nil {
				t.Fatal(err)
			}
			var acquired bool
			if err := second.QueryRow(ctx, row.probe, row.probeArgs...).Scan(&acquired); err != nil {
				t.Fatal(err)
			}
			if acquired {
				t.Fatal("main's key was not held by the registry")
			}
		})
	}

	if _, err := first.Exec(ctx, `create table outbox (id bigint, kind text, issue text, payload jsonb);
		insert into outbox values
		(1, 'lifecycle', 'LEGION-1', '{}'),
		(2, 'notice', 'LEGION-1', '{"kind":"catch-up"}')`); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, probe string
		key         Key
		args        []any
	}{
		{"lifecycle row", `select pg_try_advisory_xact_lock(hashtext('legion.outbox.lifecycle:' || 'LEGION-1'))`, KeyOutboxLifecycle, []any{int64(1), []string{"lifecycle"}}},
		{"catch-up row", `select pg_try_advisory_xact_lock(hashtext('legion.outbox.catch-up:' || 'LEGION-1'))`, KeyOutboxCatchUp, []any{int64(2), "notice"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			tx, err := first.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := tx.Rollback(ctx); err != nil {
					t.Errorf("rollback: %v", err)
				}
			})
			if err := TakeLockEach(ctx, tx, row.key, row.args...); err != nil {
				t.Fatal(err)
			}
			var acquired bool
			if err := second.QueryRow(ctx, row.probe).Scan(&acquired); err != nil {
				t.Fatal(err)
			}
			if acquired {
				t.Fatal("row selection did not take main's lock")
			}
		})
		t.Run(row.name+" absent", func(t *testing.T) {
			tx, err := first.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := tx.Rollback(ctx); err != nil {
					t.Errorf("rollback: %v", err)
				}
			})
			args := append([]any(nil), row.args...)
			args[0] = int64(999)
			if err := TakeLockEach(ctx, tx, row.key, args...); err != nil {
				t.Fatal(err)
			}
			var acquired bool
			if err := second.QueryRow(ctx, row.probe).Scan(&acquired); err != nil {
				t.Fatal(err)
			}
			if !acquired {
				t.Fatal("an absent row took a lock")
			}
		})
	}

	t.Run("merge read", func(t *testing.T) {
		took, err := TryLock(ctx, first, KeyMergeRead)
		if err != nil || !took {
			t.Fatalf("take registry lock: took %t, error %v", took, err)
		}
		var other bool
		if err := second.QueryRow(ctx, `select pg_try_advisory_lock(hashtext('legion.merge_read'))`).Scan(&other); err != nil || other {
			t.Fatalf("main's lock: took %t, error %v", other, err)
		}
		if unlocked, err := Unlock(ctx, first, KeyMergeRead); err != nil || !unlocked {
			t.Fatalf("unlock: %t, %v", unlocked, err)
		}
	})
	t.Run("claim index build", func(t *testing.T) {
		took, err := TryLock(ctx, first, KeyClaimIndexBuild)
		if err != nil || !took {
			t.Fatalf("take registry lock: took %t, error %v", took, err)
		}
		var other bool
		if err := second.QueryRow(ctx, `select pg_try_advisory_lock($1::bigint)`, int64(0x434C41494D494458)).Scan(&other); err != nil || other {
			t.Fatalf("main's lock: took %t, error %v", other, err)
		}
		if unlocked, err := Unlock(ctx, first, KeyClaimIndexBuild); err != nil || !unlocked {
			t.Fatalf("unlock: %t, %v", unlocked, err)
		}
	})
	t.Run("daemon", func(t *testing.T) {
		tx, err := first.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		key, took, _, err := TryLockDaemon(ctx, tx, "INFRA")
		if err != nil || !took {
			t.Fatalf("take registry lock: took %t, error %v", took, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		var expected int64
		if err := second.QueryRow(ctx, `select hashtextextended('legion.daemon:' || $1::text, 0)`, "INFRA").Scan(&expected); err != nil {
			t.Fatal(err)
		}
		if key != expected {
			t.Fatalf("daemon key = %d, want %d", key, expected)
		}
		var other bool
		if err := second.QueryRow(ctx, `select pg_try_advisory_lock($1::bigint)`, expected).Scan(&other); err != nil || other {
			t.Fatalf("main's lock: took %t, error %v", other, err)
		}
		if unlocked, err := Unlock(ctx, first, KeyDaemon, "INFRA"); err != nil || !unlocked {
			t.Fatalf("unlock: %t, %v", unlocked, err)
		}
	})
}

func TestAgentSessionWorkspaceLock(t *testing.T) {
	t.Parallel()
	pool := classPool(t, 2)
	ctx := t.Context()
	const probe = `select pg_try_advisory_xact_lock(hashtext('legion.agentsession.workspace'), hashtext($1::text))`
	try := func(ctx context.Context, executor string, want bool) error {
		var took bool
		if err := pool.pool.QueryRow(ctx, probe, executor).Scan(&took); err != nil {
			return err
		}
		if took != want {
			return fmt.Errorf("workspace lock probe on %s: acquired %t, want %t", executor, took, want)
		}
		return nil
	}
	if err := pool.Write(ctx, func(ctx context.Context, tx Tx) error {
		if _, err := tx.Exec(ctx, Lock(KeyAgentSessionWorkspace, "executor-1")); err != nil {
			return err
		}
		if err := try(ctx, "executor-1", false); err != nil {
			return err
		}
		return try(ctx, "executor-2", true)
	}); err != nil {
		t.Fatal(err)
	}
	if err := try(ctx, "executor-1", true); err != nil {
		t.Fatalf("after the transaction: %v", err)
	}
}
