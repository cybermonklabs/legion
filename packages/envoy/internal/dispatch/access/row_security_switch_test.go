package access

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// TestAProjectMadePrivateAndAMemberLimitedAtOneTimeBothEnd: each write takes the locks that its route takes, and the
// second one waits for the first at the project's lock. In the control the member's write takes the project's row before
// that lock, and PostgreSQL ends one of the two for a deadlock.
func TestAProjectMadePrivateAndAMemberLimitedAtOneTimeBothEnd(t *testing.T) {
	type step func(context.Context, pgx.Tx) error
	lock := func(ctx context.Context, tx pgx.Tx) error {
		_, err := LockForAccessWrite(ctx, tx, "PUB", "", "")
		return err
	}
	hide := func(ctx context.Context, tx pgx.Tx) error {
		_, _, err := SetVisibility(ctx, tx, events.NewBroker(), "PUB", model.ProjectPrivate, model.Actor{Kind: "user", ID: olga})
		return err
	}
	limit := func(ctx context.Context, tx pgx.Tx) error {
		_, err := SetMemberKind(ctx, tx, "dave@example.com", model.MemberRestricted)
		return err
	}
	takeRow := func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select from projects where key = 'PUB' for share`)
		return err
	}
	for _, row := range []struct {
		name              string
		held, then, other []step
		deadlocks         int
	}{
		{"the project's write first", []step{lock}, []step{hide}, []step{limit}, 0},
		{"the member's write first", []step{limit}, nil, []step{lock, hide}, 0},
		{"control: the member's write takes the project's row first", []step{lock}, []step{hide}, []step{takeRow, limit}, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			database := seedAccess(t)
			run := func(tx pgx.Tx, steps []step) error {
				for _, step := range steps {
					if err := step(ctx, tx); err != nil {
						return err
					}
				}
				return nil
			}
			first, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer first.Rollback(context.Background())
			if err := run(first, row.held); err != nil {
				t.Fatal(err)
			}
			ended := make(chan error, 1)
			go func() {
				ended <- pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error { return run(tx, row.other) })
			}()
			testwait.UntilBeforeAnswer(t, "the second write to wait for the first", "the second write", ended, func() (bool, bool) {
				var waits bool
				if err := first.QueryRow(ctx, `select exists (select from pg_locks where not granted and pg_backend_pid() = any(pg_blocking_pids(pid)))`).Scan(&waits); err != nil {
					t.Fatal(err)
				}
				return waits, waits
			})
			if err = run(first, row.then); err == nil {
				err = first.Commit(ctx)
			} else if err := first.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			second := testwait.Receive(t, "the second write", ended)
			deadlocks := 0
			for _, end := range []error{err, second} {
				if store.ReadSQLState(end).Is(pgerrcode.DeadlockDetected) {
					deadlocks++
				} else if end != nil {
					t.Errorf("a write ends with %v, want none but a deadlock in the control", end)
				}
			}
			if deadlocks != row.deadlocks {
				t.Errorf("PostgreSQL ended %d of the two writes for a deadlock, want %d (the first: %v, the second: %v)", deadlocks, row.deadlocks, err, second)
			}
			if row.deadlocks > 0 {
				return
			}
			var stands string
			if err := database.Pool.QueryRow(ctx, `select (select visibility from projects where key = 'PUB') || ' ' || (select member_kind from people where email = 'dave@example.com')`).Scan(&stands); err != nil || stands != "private restricted" {
				t.Errorf("after both writes the project and the member stand as %q (%v), want %q", stands, err, "private restricted")
			}
		})
	}
}

// TestNobodyIsLimitedBeforeRowSecurityIsOn: the controls are the writes that limit nobody, which go on while it is off, one
// that makes a project private among them, and the same write once it is on.
func TestNobodyIsLimitedBeforeRowSecurityIsOn(t *testing.T) {
	database := seedAccess(t)
	broker := events.NewBroker()
	by := model.Actor{Kind: "user", ID: olga}
	visibility := func(key, visibility string) func(pgx.Tx) error {
		return func(tx pgx.Tx) error {
			_, _, err := SetVisibility(context.Background(), tx, broker, key, visibility, by)
			return err
		}
	}
	kind := func(email string, kind model.MemberKind) func(pgx.Tx) error {
		return func(tx pgx.Tx) error {
			_, err := SetMemberKind(context.Background(), tx, email, kind)
			return err
		}
	}
	held := func() (held string) {
		t.Helper()
		if err := database.Pool.QueryRow(context.Background(), `select
			(select string_agg(key || ' ' || visibility, ', ' order by key) from projects) || '; ' ||
			(select string_agg(email || ' ' || member_kind, ', ' order by email) from people) || '; ' ||
			(select count(*) from events)`).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	}
	limitDave := kind("dave@example.com", model.MemberRestricted)

	if _, err := database.Pool.Exec(context.Background(), `update row_security_switch set turned_on_at = null, seen_at = null`); err != nil {
		t.Fatal(err)
	}
	before := held()
	if err := inTx(t, database, limitDave); !errors.Is(err, store.ErrRowSecurityNotReady) {
		t.Errorf("limit dave while row security is off is answered %v, want %v", err, store.ErrRowSecurityNotReady)
	}
	if after := held(); after != before {
		t.Errorf("the refused write left %q, want %q", after, before)
	}
	for _, row := range []struct {
		name  string
		write func(pgx.Tx) error
	}{
		{"make PUB private", visibility("PUB", model.ProjectPrivate)},
		{"make PRIV public", visibility("PRIV", model.ProjectPublic)},
		{"free bob", kind("bob@other.example", model.MemberFull)},
	} {
		if err := inTx(t, database, row.write); err != nil {
			t.Errorf("%s while row security is off: %v", row.name, err)
		}
	}
	if err := inTx(t, database, limitDave); !errors.Is(err, store.ErrRowSecurityNotReady) {
		t.Errorf("limit dave beside a private project while row security is off is answered %v, want %v", err, store.ErrRowSecurityNotReady)
	}

	storetest.TurnRowSecurityOn(t, database)
	if err := inTx(t, database, limitDave); err != nil {
		t.Errorf("limit dave once row security is on: %v", err)
	}
}
