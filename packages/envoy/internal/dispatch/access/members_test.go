package access

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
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

// TestSetMemberKindRecordsTheRegistration: every write of a member kind by an admin registers the
// person, whose registration then invites them (Invited): a new row, a change of kind, and a write
// of the kind a signed-in row holds already each record registered_at, report a write and keep the
// row's sign-in; a repeat once the registration stands writes nothing and reports nothing written.
// A person a request header or the dev sign-in names (PgPeopleStore.Record) is registered by no
// one.
func TestSetMemberKindRecordsTheRegistration(t *testing.T) {
	ctx := t.Context()
	database := storetest.Open(t)
	type row struct {
		kind                   model.MemberKind
		registered, signedInAt *time.Time
	}
	read := func(t *testing.T, email string) row {
		t.Helper()
		var r row
		if err := database.Pool.QueryRow(ctx, `select member_kind, registered_at, signed_in_at from people where email = $1`, email).Scan(&r.kind, &r.registered, &r.signedInAt); err != nil {
			t.Fatalf("read %s's row: %v", email, err)
		}
		return r
	}
	set := func(t *testing.T, email string, kind model.MemberKind) bool {
		t.Helper()
		var changed bool
		if err := inTx(t, database, func(tx pgx.Tx) error {
			var err error
			_, changed, err = SetMemberKind(ctx, tx, noBucket(), email, kind)
			return err
		}); err != nil {
			t.Fatalf("set %s %s: %v", email, kind, err)
		}
		return changed
	}
	signedIn := func(t *testing.T, email string) row {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `insert into people (email, member_kind) values ($1, 'full')`, email); err != nil {
			t.Fatalf("sign %s in: %v", email, err)
		}
		before := read(t, email)
		if before.registered != nil || before.signedInAt == nil {
			t.Fatalf("%s before the write: %+v, want a signed-in row with no registration", email, before)
		}
		return before
	}

	t.Run("new_row", func(t *testing.T) {
		const email = "new@outside.example"
		if !set(t, email, model.MemberRestricted) {
			t.Fatal("a new row reported nothing written")
		}
		if got := read(t, email); got.kind != model.MemberRestricted || got.registered == nil || got.signedInAt != nil {
			t.Fatalf("the new row: %+v, want restricted, registered, never signed in", got)
		}
	})
	t.Run("change_of_kind", func(t *testing.T) {
		const email = "change@example.com"
		before := signedIn(t, email)
		if !set(t, email, model.MemberRestricted) {
			t.Fatal("a change of kind reported nothing written")
		}
		if got := read(t, email); got.kind != model.MemberRestricted || got.registered == nil || !got.signedInAt.Equal(*before.signedInAt) {
			t.Fatalf("after a change of kind: %+v, want restricted, registered, signed in at %v", got, *before.signedInAt)
		}
	})
	t.Run("same_kind_on_a_signed_in_row", func(t *testing.T) {
		const email = "same@example.com"
		before := signedIn(t, email)
		if !set(t, email, model.MemberFull) {
			t.Fatal("a registration of the kind the row holds reported nothing written")
		}
		if got := read(t, email); got.kind != model.MemberFull || got.registered == nil || !got.signedInAt.Equal(*before.signedInAt) {
			t.Fatalf("after the kind the row holds: %+v, want full, registered, signed in at %v", got, *before.signedInAt)
		}
	})
	for _, owner := range []struct{ name, project, group string }{
		{name: "same_kind_on_a_limited_project_owner", project: "OWNED"},
		{name: "same_kind_on_a_limited_group_owner", group: "owned"},
	} {
		t.Run(owner.name, func(t *testing.T) {
			email := owner.name + "@outside.example"
			signedIn(t, email)
			if owner.project != "" {
				if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ($1, 'Owned', $2)`, owner.project, email); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := database.Pool.Exec(ctx, `insert into access_groups (name, owner) values ($1, $2)`, owner.group, email); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := database.Pool.Exec(ctx, `update people set member_kind = 'restricted' where email = $1`, email); err != nil {
				t.Fatal(err)
			}
			before := read(t, email)
			if before.kind != model.MemberRestricted || before.registered != nil {
				t.Fatalf("before registering a limited owner: %+v, want restricted with no registration", before)
			}
			ownership := func() ([]string, []string) {
				t.Helper()
				var projects, groups []string
				if err := database.Pool.QueryRow(ctx, `select
					array(select key from projects where owner = $1 order by key),
					array(select name from access_groups where owner = $1 order by name)`, email).Scan(&projects, &groups); err != nil {
					t.Fatal(err)
				}
				return projects, groups
			}
			projects, groups := ownership()
			if !set(t, email, model.MemberRestricted) {
				t.Fatal("registering a limited owner at their own kind reported nothing written")
			}
			first := read(t, email)
			if first.kind != model.MemberRestricted || first.registered == nil || !first.signedInAt.Equal(*before.signedInAt) {
				t.Fatalf("after registering a limited owner: %+v, want limited, registered, with the same sign-in", first)
			}
			if gotProjects, gotGroups := ownership(); !slices.Equal(gotProjects, projects) || !slices.Equal(gotGroups, groups) {
				t.Fatalf("registration changed ownership from %v / %v to %v / %v", projects, groups, gotProjects, gotGroups)
			}
			if set(t, email, model.MemberRestricted) {
				t.Fatal("repeating a limited owner's registration reported a write")
			}
			if err := inTx(t, database, func(tx pgx.Tx) error {
				return RemoveRegistration(ctx, tx, noBucket(), email, model.MemberRestricted)
			}); !errors.Is(err, ErrMemberOwns) {
				t.Fatalf("removing a limited owner's registration = %v, want MEMBER_OWNS", err)
			}
			if got := read(t, email); got.kind != first.kind || got.registered == nil || !got.registered.Equal(*first.registered) {
				t.Fatalf("refused removal changed the kind or registration: %+v, want %+v", got, first)
			}
			set(t, email, model.MemberFull)
			if err := inTx(t, database, func(tx pgx.Tx) error {
				_, _, err := SetMemberKind(ctx, tx, noBucket(), email, model.MemberRestricted)
				return err
			}); !errors.Is(err, ErrMemberOwns) {
				t.Fatalf("changing a full owner to limited = %v, want MEMBER_OWNS", err)
			}
			if got := read(t, email); got.kind != model.MemberFull || got.registered == nil || !got.registered.Equal(*first.registered) {
				t.Fatalf("refused downgrade changed the kind or registration: %+v, want full and the same registration", got)
			}
			if gotProjects, gotGroups := ownership(); !slices.Equal(gotProjects, projects) || !slices.Equal(gotGroups, groups) {
				t.Fatalf("refused writes changed ownership from %v / %v to %v / %v", projects, groups, gotProjects, gotGroups)
			}
		})
	}
	t.Run("repeat_writes_nothing", func(t *testing.T) {
		const email = "repeat@example.com"
		signedIn(t, email)
		if !set(t, email, model.MemberFull) {
			t.Fatal("the first registration reported nothing written")
		}
		first := read(t, email)
		if set(t, email, model.MemberFull) {
			t.Fatal("a repeat of a standing registration reported a write")
		}
		if got := read(t, email); got.kind != model.MemberFull || got.registered == nil || !got.registered.Equal(*first.registered) {
			t.Fatalf("after the repeat: %+v, want full, registered at %v as before", got, *first.registered)
		}
	})
	t.Run("header_and_dev_records_register_nobody", func(t *testing.T) {
		const email = "header@example.com"
		people := store.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("signing-key"), nil)
		if err := people.Record(ctx, email); err != nil {
			t.Fatalf("record %s: %v", email, err)
		}
		if got := read(t, email); got.kind != model.MemberFull || got.registered != nil || got.signedInAt == nil {
			t.Fatalf("a recorded person: %+v, want full, signed in, with no registration", got)
		}
	})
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
