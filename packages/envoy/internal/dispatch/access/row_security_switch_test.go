package access

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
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

// TestAFirstEnrollmentLimitsNobodyBeforeRowSecurityIsOn: a first passkey enrollment that would make a
// listed person restricted, one with no row yet, is refused while row security is off, as
// SetMemberKind refuses; the rollback leaves no row and the link unused. Once it is on, the same
// enrollment makes them restricted. A full member no admin registered is ErrFullMemberStays either
// way and stays full. The control is a later sign-in of a full member an admin registered, whose
// passkey account exists, which changes no kind and goes on while row security is off.
func TestAFirstEnrollmentLimitsNobodyBeforeRowSecurityIsOn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := seedAccess(t)
	const newcomer, keeper = "newcomer@example.com", "keeper@example.com"
	if _, err := database.Pool.Exec(ctx, `
		insert into people (email, member_kind, passkey_handle, registered_at) values ('keeper@example.com', 'full', decode(repeat('ab', 16), 'hex'), now());
		insert into project_access (project_key, principal_kind, principal, added_by) values
			('PRIV', 'person', 'newcomer@example.com', '{"kind":"user","id":"olga@example.com"}'),
			('PRIV', 'person', 'keeper@example.com', '{"kind":"user","id":"olga@example.com"}');
	`); err != nil {
		t.Fatalf("list a person with no row and a full member with a passkey account on PRIV: %v", err)
	}
	links := map[string][32]byte{}
	for _, email := range []string{newcomer, carol} {
		links[email] = sha256.Sum256([]byte(email + "'s first passkey link"))
		if err := inTx(t, database, func(tx pgx.Tx) error {
			_, _, err := store.MakeLinkTx(ctx, tx, links[email], email, olga)
			return err
		}); err != nil {
			t.Fatalf("make %s's passkey link: %v", email, err)
		}
	}
	enroll := func(email string) error {
		link := links[email]
		return inTx(t, database, func(tx pgx.Tx) error {
			listed, err := PrepareInvitedMember(ctx, tx, email, func(ctx context.Context, tx pgx.Tx) error {
				return store.LockPasskeyLink(ctx, tx, link)
			})
			if err != nil {
				return err
			}
			if !listed {
				return fmt.Errorf("PrepareInvitedMember answered that no project names %s", email)
			}
			_, err = store.NewPgPasskeys(database.Pool).EnrollTx(ctx, tx, link, email, store.PasskeyCredential{
				ID: []byte(email + "'s passkey"), UserHandle: []byte(email[:4] + "456789abcdef"), PublicKey: []byte("cose-public-key"),
				Transports: []string{"internal"}, Flags: 5,
			})
			return err
		})
	}
	state := func(email string) string {
		t.Helper()
		link := links[email]
		var kind, account, used string
		err := database.Pool.QueryRow(ctx, `select
			coalesce((select member_kind::text from people where email = $1), 'no row'),
			coalesce((select case when passkey_handle is null then 'no passkey account' else 'a passkey account' end from people where email = $1), 'no passkey account'),
			coalesce((select case when used_at is null then 'link unused' else 'link used' end from passkey_links where token_sha256 = $2), 'no link')`,
			email, link[:]).Scan(&kind, &account, &used)
		if err != nil {
			t.Fatalf("read %s's row and link: %v", email, err)
		}
		return kind + ", " + account + ", " + used
	}

	if _, err := database.Pool.Exec(ctx, `update row_security_switch set turned_on_at = null, seen_at = null`); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ email, want string }{
		{newcomer, "no row, no passkey account, link unused"},
	} {
		if err := enroll(row.email); !errors.Is(err, store.ErrRowSecurityNotReady) {
			t.Errorf("%s's first enrollment while row security is off is answered %v, want %v", row.email, err, store.ErrRowSecurityNotReady)
		}
		if got := state(row.email); got != row.want {
			t.Errorf("after %s's refused enrollment: %s, want %s", row.email, got, row.want)
		}
	}
	if err := enroll(carol); !errors.Is(err, ErrFullMemberStays) {
		t.Errorf("carol's first enrollment while row security is off is answered %v, want %v", err, ErrFullMemberStays)
	}
	if got, want := state(carol), "full, no passkey account, link unused"; got != want {
		t.Errorf("after carol's refused enrollment while row security is off: %s, want %s", got, want)
	}
	if err := inTx(t, database, func(tx pgx.Tx) error {
		listed, err := PrepareInvitedMember(ctx, tx, keeper, nil)
		if err == nil && !listed {
			err = errors.New("PrepareInvitedMember answered that no project names keeper")
		}
		return err
	}); err != nil {
		t.Errorf("the later sign-in of a full member with a passkey account while row security is off: %v", err)
	}
	if got := state(keeper); got != "full, a passkey account, no link" {
		t.Errorf("after keeper's later sign-in: %s, want full, a passkey account, no link", got)
	}

	storetest.TurnRowSecurityOn(t, database)
	if err := enroll(carol); !errors.Is(err, ErrFullMemberStays) {
		t.Errorf("carol's first enrollment while row security is on is answered %v, want %v", err, ErrFullMemberStays)
	}
	if got, want := state(carol), "full, no passkey account, link unused"; got != want {
		t.Errorf("after carol's refused enrollment while row security is on: %s, want %s", got, want)
	}
	for _, email := range []string{newcomer} {
		if err := enroll(email); err != nil {
			t.Errorf("%s's first enrollment once row security is on: %v", email, err)
		}
		if got, want := state(email), "restricted, a passkey account, link used"; got != want {
			t.Errorf("after %s's enrollment once row security is on: %s, want %s", email, got, want)
		}
	}
}
