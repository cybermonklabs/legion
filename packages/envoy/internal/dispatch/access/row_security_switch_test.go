package access

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAProjectMadePrivateAndAMemberLimitedAtOneTimeBothEnd: each write takes the locks that its route takes. The control
// takes the project's lock before the lock of a restriction, and PostgreSQL ends one of the two writes.
func TestAProjectMadePrivateAndAMemberLimitedAtOneTimeBothEnd(t *testing.T) {
	for name, restrictionFirst := range map[string]bool{"in the order of the routes": true, "control: the project's lock first": false} {
		t.Run(name, func(t *testing.T) {
			ctx := testwait.Context(t)
			database := seedAccess(t)
			project, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer project.Rollback(context.Background())
			if _, err := LockForAccessWrite(ctx, project, "PUB", "", "", restrictionFirst); err != nil {
				t.Fatal(err)
			}
			limited := make(chan error, 1)
			go func() {
				limited <- pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
					_, err := SetMemberKind(ctx, tx, "dave@example.com", model.MemberRestricted, noWaitRestriction)
					return err
				})
			}()
			testwait.UntilBeforeAnswer(t, "the member's write to wait for the project's", "the member's write", limited, func() (bool, bool) {
				var waits bool
				if err := project.QueryRow(ctx, `select exists (select from pg_locks where not granted and pg_backend_pid() = any(pg_blocking_pids(pid)))`).Scan(&waits); err != nil {
					t.Fatal(err)
				}
				return waits, waits
			})
			_, _, err = SetVisibility(ctx, project, events.NewBroker(), "PUB", model.ProjectPrivate, model.Actor{Kind: "user", ID: olga}, noWaitRestriction)
			if err == nil {
				err = project.Commit(ctx)
			} else if err := project.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			other := testwait.Receive(t, "the member's write", limited)
			deadlocked := 0
			for _, ended := range []error{err, other} {
				if store.ReadSQLState(ended).Is(pgerrcode.DeadlockDetected) {
					deadlocked++
				} else if ended != nil {
					t.Errorf("a write ends with %v, want none but a deadlock in the control", ended)
				}
			}
			if want := map[bool]int{true: 0, false: 1}[restrictionFirst]; deadlocked != want {
				t.Errorf("PostgreSQL ended %d of the two writes for a deadlock, want %d (the project's: %v, the member's: %v)", deadlocked, want, err, other)
			}
		})
	}
}

// TestNothingIsHiddenBeforeRowSecurityIsOn: the controls are the writes that hide nothing, which go on while it is off,
// and the same writes once it is on.
func TestNothingIsHiddenBeforeRowSecurityIsOn(t *testing.T) {
	database := seedAccess(t)
	broker := events.NewBroker()
	by := model.Actor{Kind: "user", ID: olga}
	visibility := func(key, visibility string) func(pgx.Tx) error {
		return func(tx pgx.Tx) error {
			_, _, err := SetVisibility(context.Background(), tx, broker, key, visibility, by, noWaitRestriction)
			return err
		}
	}
	kind := func(email string, kind model.MemberKind) func(pgx.Tx) error {
		return func(tx pgx.Tx) error {
			_, err := SetMemberKind(context.Background(), tx, email, kind, noWaitRestriction)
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
	hiding := []struct {
		name  string
		write func(pgx.Tx) error
	}{
		{"make PUB private", visibility("PUB", model.ProjectPrivate)},
		{"limit dave", kind("dave@example.com", model.MemberRestricted)},
	}

	if _, err := database.Pool.Exec(context.Background(), `update row_security_switch set turned_on_at = null, seen_at = null`); err != nil {
		t.Fatal(err)
	}
	before := held()
	for _, row := range hiding {
		if err := inTx(t, database, row.write); !errors.Is(err, store.ErrRowSecurityNotReady) {
			t.Errorf("%s while row security is off is answered %v, want %v", row.name, err, store.ErrRowSecurityNotReady)
		}
	}
	if after := held(); after != before {
		t.Errorf("the refused writes left %q, want %q", after, before)
	}
	for name, write := range map[string]func(pgx.Tx) error{
		"make PRIV public": visibility("PRIV", model.ProjectPublic),
		"free bob":         kind("bob@other.example", model.MemberFull),
	} {
		if err := inTx(t, database, write); err != nil {
			t.Errorf("%s while row security is off: %v", name, err)
		}
	}

	storetest.TurnRowSecurityOn(t, database)
	for _, row := range hiding {
		if err := inTx(t, database, row.write); err != nil {
			t.Errorf("%s once row security is on: %v", row.name, err)
		}
	}
}
