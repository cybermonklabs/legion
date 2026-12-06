package access

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A committed kind change wakes access readers once. Rolling back or repeating a write does not.
func TestMemberKindAnnouncesOnlyCommittedChanges(t *testing.T) {
	ctx := t.Context()
	database := storetest.Open(t)
	const email = "member@example.com"
	conn, err := database.Pool.Listener(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(ctx, `listen `+store.AccessChangedChannel); err != nil {
		t.Fatal(err)
	}
	write := func(tx pgx.Tx, kind model.MemberKind, wantChanged bool) error {
		t.Helper()
		_, changed, err := SetMemberKind(ctx, tx, noBucket(), email, kind)
		if err == nil && changed != wantChanged {
			t.Errorf("set kind %q: changed=%t, want %t", kind, changed, wantChanged)
		}
		return err
	}
	next := func(want string) {
		t.Helper()
		got, err := conn.WaitForNotification(testwait.Context(t))
		if err != nil || got.Payload != want {
			t.Fatalf("notification = %+v (%v), want payload %q", got, err, want)
		}
	}
	marker := func() {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `select pg_notify($1, 'marker')`, store.AccessChangedChannel); err != nil {
			t.Fatal(err)
		}
		next("marker")
	}
	if err := inTx(t, database, func(tx pgx.Tx) error { return write(tx, model.MemberRestricted, true) }); err != nil {
		t.Fatal(err)
	}
	next("")
	marker()
	if err := inTx(t, database, func(tx pgx.Tx) error { return write(tx, model.MemberRestricted, false) }); err != nil {
		t.Fatal(err)
	}
	marker()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := write(tx, model.MemberFull, true); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	marker()
	var kind model.MemberKind
	if err := database.Pool.QueryRow(ctx, `select member_kind from people where email = $1`, email).Scan(&kind); err != nil || kind != model.MemberRestricted {
		t.Fatalf("after rollback: kind %q (%v), want restricted", kind, err)
	}
}

// TestOwnerGrantAndMemberDowngradeSerialize checks both orders. The private project is not in
// the downgrade's initial lock set, so the wait and refusal have to come from the people row.
func TestOwnerGrantAndMemberDowngradeSerialize(t *testing.T) {
	for _, name := range []string{"project grant first", "group grant first", "downgrade first"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			database := seedAccess(t)
			broker := events.NewBroker()
			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(ctx)
			waiter, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			grant := func(tx pgx.Tx) error {
				if name == "group grant first" {
					_, _, err := PutGroup(ctx, tx, noBucket(), broker, "new-crew", alice, nil, cookie(alice))
					return err
				}
				_, _, err := SetOwner(ctx, tx, noBucket(), broker, "PRIV", alice, cookie(olga))
				return err
			}
			downgrade := func(tx pgx.Tx) error {
				_, _, err := SetMemberKind(ctx, tx, noBucket(), alice, model.MemberRestricted)
				return err
			}
			first, second := grant, downgrade
			if name == "downgrade first" {
				first, second = downgrade, grant
			}
			if err := first(holder); err != nil {
				_ = waiter.Rollback(ctx)
				t.Fatal(err)
			}
			pid := waiter.Conn().PgConn().PID()
			answered := make(chan error, 1)
			go func() {
				err := second(waiter)
				if err == nil {
					err = waiter.Commit(ctx)
				} else {
					_ = waiter.Rollback(ctx)
				}
				answered <- err
			}()
			if err, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
				t.Fatalf("the second write answered before waiting on the first: %v", err)
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			err = testwait.Receive(t, "the second write's refusal", answered)
			wantKind := model.MemberFull
			if name == "downgrade first" {
				wantKind = model.MemberRestricted
				if !errors.Is(err, ErrOwnerNotAllowed) {
					t.Fatalf("grant after downgrade: %v, want ErrOwnerNotAllowed", err)
				}
				if _, _, owner := ownerChanges(t, database, "PRIV"); owner != olga {
					t.Fatalf("project owner = %q, want %q", owner, olga)
				}
			} else {
				var owned *MemberOwns
				if !errors.As(err, &owned) {
					t.Fatalf("downgrade after grant: %v, want a MemberOwns error", err)
				}
				var projects, groups []string
				if name == "group grant first" {
					groups = []string{"new-crew"}
				} else {
					projects = []string{"PRIV"}
				}
				if !slices.Equal(owned.Projects, projects) || !slices.Equal(owned.Groups, groups) {
					t.Fatalf("ownership refusal = %+v, want projects %v and groups %v", owned, projects, groups)
				}
			}
			var kind model.MemberKind
			if err := database.Pool.QueryRow(ctx, `select member_kind from people where email = $1`, alice).Scan(&kind); err != nil || kind != wantKind {
				t.Fatalf("member kind = %q (%v), want %q", kind, err, wantKind)
			}
		})
	}
}

func TestLastGrantRemovalAndMemberDowngradeSerialize(t *testing.T) {
	for _, grant := range []struct{ project, kind, name, person string }{
		{"PRIV", PrincipalPerson, carol, carol},
		{"OTHER", PrincipalGroup, "crew", dave},
	} {
		for _, order := range []string{"removal first", "downgrade first"} {
			t.Run(grant.kind+"/"+order, func(t *testing.T) {
				ctx := t.Context()
				database := seedAccess(t)
				broker := events.NewBroker()
				by := cookie(olga)
				// With no public projects, only the removal can owe a revocation.
				if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'PUB'`); err != nil {
					t.Fatal(err)
				}
				remove := func(tx pgx.Tx) error {
					var group, removed string
					if grant.kind == PrincipalGroup {
						group = grant.name
						if err := LockGroupRemovalApprovals(ctx, tx, group, grant.project, nil); err != nil {
							return err
						}
					} else {
						removed = grant.name
					}
					if _, err := LockForAccessWrite(ctx, tx, grant.project, group, removed); err != nil {
						return err
					}
					_, _, err := RemovePrincipal(ctx, tx, noBucket(), broker, grant.project, grant.kind, grant.name, by)
					return err
				}
				downgrade := func(tx pgx.Tx) error {
					_, _, err := SetMemberKind(ctx, tx, noBucket(), grant.person, model.MemberRestricted)
					return err
				}
				first, second := remove, downgrade
				wantDebt := order == "downgrade first"
				if wantDebt {
					first, second = downgrade, remove
				}
				holder, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer holder.Rollback(ctx)
				waiter, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if err := first(holder); err != nil {
					_ = waiter.Rollback(ctx)
					t.Fatal(err)
				}
				pid := waiter.Conn().PgConn().PID()
				answered := make(chan error, 1)
				go func() {
					if err := second(waiter); err != nil {
						_ = waiter.Rollback(ctx)
						answered <- err
						return
					}
					answered <- waiter.Commit(ctx)
				}()
				if err, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
					t.Fatalf("second write answered without waiting for the people row: %v", err)
				}
				if err := holder.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				if err := testwait.Receive(t, "the second write", answered); err != nil {
					t.Fatal(err)
				}
				if answer, err := Answer(ctx, database.Pool, grant.project, grant.person); err != nil ||
					answer.Visible || answer.MemberKind != model.MemberAnswerRestricted {
					t.Fatalf("after removal and downgrade: access answer = %+v (%v), want limited and no access", answer, err)
				}
				var debt bool
				if err := database.Pool.QueryRow(ctx, `select exists(select 1 from machine_login_revocations where email = $1 and done_at is null)`, grant.person).Scan(&debt); err != nil || debt != wantDebt {
					t.Fatalf("machine-login revocation pending = %t (%v), want %t", debt, err, wantDebt)
				}
			})
		}
	}
}
