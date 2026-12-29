package oauthstore_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func registeredActorBinding(t *testing.T, s *oauthstore.Store) oauthstore.ActorBinding {
	t.Helper()
	b, _, err := s.RegisterActorBinding(context.Background(), oauthstore.ActorBinding{
		Session: "pilot-session", ActorUID: "actor-uid", Generation: 1, Registrar: registrarA, Owner: "example-session",
		Thumbprint: "key-thumbprint", Person: "ada@example.com", ProjectScope: "named", Projects: []string{"ACME"},
	}, "google:pilot@example.com")
	if err != nil {
		t.Fatalf("register the binding: %v", err)
	}
	return b
}

// TestActorBindingFirstReadsTakeNoRowLock holds the binding's row lock, as a mint transaction
// does, and reads the binding the way a mint and a renewal first read it, before their checks.
func TestActorBindingFirstReadsTakeNoRowLock(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	b := registeredActorBinding(t, s)
	mint, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mint.Rollback(ctx) }()
	if _, err := mint.Exec(ctx, `select 1 from oauth_actor_bindings where id = $1 for update`, b.ID); err != nil {
		t.Fatalf("hold the binding's row lock: %v", err)
	}
	read, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if got, err := s.ActorBindingForSession(read, b.Session); err != nil || got.ID != b.ID {
		t.Errorf("the read by session while a mint holds the row = %+v, %v; want the binding at once", got, err)
	}
	if got, err := s.LiveActorBinding(read, b.ID); err != nil || got.ID != b.ID {
		t.Errorf("the read by ID while a mint holds the row = %+v, %v; want the binding at once", got, err)
	}
}

// TestTheMintLockHoldsOffAnEnd runs an end's write while a mint transaction holds the binding, so
// the end waits, and a short lock_timeout turns that wait into SQLSTATE 55P03.
func TestTheMintLockHoldsOffAnEnd(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	b := registeredActorBinding(t, s)
	mint, err := s.BeginTX(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Rollback(mint) }()
	if _, err := s.LockActorBinding(mint, b.ID); err != nil {
		t.Fatalf("the mint's read of the binding: %v", err)
	}
	end, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = end.Rollback(ctx) }()
	if _, err := end.Exec(ctx, `set local lock_timeout = '200ms'`); err != nil {
		t.Fatal(err)
	}
	_, err = end.Exec(ctx, `update oauth_actor_bindings set ended_at = now() where id = $1 and ended_at is null`, b.ID)
	if err == nil || !strings.Contains(err.Error(), "SQLSTATE 55P03") {
		t.Fatalf("an end's write while the mint holds the binding = %v; want it to wait for the mint's lock (SQLSTATE 55P03)", err)
	}
}

// TestAnEndTurnsOffTheTokenOfAMintItWaitedOn ends the binding while a mint holds it: the end waits
// on the mint's lock, the mint commits its token, and the end must turn that token off. It holds
// under a REPEATABLE READ database default too, since a snapshot taken before the wait would not
// hold the token, and on the first mint, which also marks the binding bootstrapped.
func TestAnEndTurnsOffTheTokenOfAMintItWaitedOn(t *testing.T) {
	for _, isolation := range []string{"read committed", "repeatable read"} {
		for _, first := range []bool{true, false} {
			name := "database default " + isolation + ", a later mint"
			if first {
				name = "database default " + isolation + ", the first mint"
			}
			t.Run(name, func(t *testing.T) {
				ctx := context.Background()
				s, pool := newStoreDefaulting(t, isolation)
				b := registeredActorBinding(t, s)
				// mintToken records an access token on the binding in the mint transaction ctx
				// carries, after the mint's locking read, as a mint does.
				mintToken := func(ctx context.Context, signature string) {
					t.Helper()
					locked, err := s.LockActorBinding(ctx, b.ID)
					if err != nil {
						t.Fatalf("the mint's read of the binding: %v", err)
					}
					tx, _ := oauthstore.TxFrom(ctx)
					if _, err := tx.Exec(ctx, `insert into oauth_access_tokens (signature, request_id, request, expires_at)
						values ($1, $1, '{}', now() + interval '1 hour')`, signature); err != nil {
						t.Fatalf("write the access token %s: %v", signature, err)
					}
					if err := s.TrackActorToken(ctx, locked, signature); err != nil {
						t.Fatalf("record the access token %s on the binding: %v", signature, err)
					}
				}
				if !first {
					earlier, err := s.BeginTX(ctx)
					if err != nil {
						t.Fatal(err)
					}
					mintToken(earlier, "earlier-token")
					if err := s.Commit(earlier); err != nil {
						t.Fatal(err)
					}
				}
				mint, err := s.BeginTX(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = s.Rollback(mint) }()
				mintToken(mint, "raced-token")
				ended := make(chan error, 1)
				go func() { ended <- s.EndActorBinding(ctx, b) }()
				holder, _ := oauthstore.TxFrom(mint)
				storetest.AwaitLockWaiters(t, pool, holder, 1)
				if err := s.Commit(mint); err != nil {
					t.Fatalf("commit the mint: %v", err)
				}
				if err := <-ended; err != nil {
					t.Fatalf("the end that waited on the mint = %v; want it to end the binding", err)
				}
				var active bool
				if err := pool.QueryRow(ctx, `select active from oauth_access_tokens where signature = 'raced-token'`).Scan(&active); err != nil || active {
					t.Errorf("the token the mint committed while the end waited is active=%t (%v); want it turned off", active, err)
				}
			})
		}
	}
}

// TestARegistrationNamesTheHolderItTookTheNameFor records, on the binding, the principal the
// registration held the session name for, so a reservation pass can tell that hold from one
// another principal took later (migration 0077 and ReserveSessions).
func TestARegistrationNamesTheHolderItTookTheNameFor(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	b := registeredActorBinding(t, s)
	holderOf := func(when string) string {
		t.Helper()
		var holder *string
		if err := pool.QueryRow(ctx, `select holder from oauth_actor_bindings where id = $1`, b.ID).Scan(&holder); err != nil {
			t.Fatalf("%s: read the holder of the binding: %v", when, err)
		}
		if holder == nil {
			return ""
		}
		return *holder
	}
	if holder := holderOf("after the registration"); holder != "google:pilot@example.com" {
		t.Errorf("after the registration the binding names holder %q; want google:pilot@example.com", holder)
	}
	if _, err := pool.Exec(ctx, `update oauth_actor_bindings set holder = null where id = $1`, b.ID); err != nil {
		t.Fatalf("take the holder off the binding, as a build before migration 0077 wrote it: %v", err)
	}
	if again := registeredActorBinding(t, s); again.ID != b.ID {
		t.Fatalf("the registration of the same grant again stored %s; want the same row %s", again.ID, b.ID)
	}
	if holder := holderOf("after the same registration again"); holder != "google:pilot@example.com" {
		t.Errorf("after the same registration again the binding names holder %q; want google:pilot@example.com", holder)
	}
}

// TestTheHolderMigrationNamesNoHolderForARowAnEarlierReleaseWrote applies migration 0077 to
// bindings an earlier release registered, each with a hold of its name. None names a holder
// afterwards, a hold with no expiry among them: such a hold does not say that this binding's
// registration took the name, since a pass of a broker from before the rule can give the
// registration's hold an expiry and a broker whose settings fix the name for another principal
// can then take it with no expiry. A holder read from the hold would name that other principal,
// and the pass would make its hold permanent.
func TestTheHolderMigrationNamesNoHolderForARowAnEarlierReleaseWrote(t *testing.T) {
	ctx := context.Background()
	_, pool := newStore(t)
	if _, err := pool.Exec(ctx, `alter table oauth_actor_bindings drop column holder`); err != nil {
		t.Fatalf("put oauth_actor_bindings back to its schema before the migration: %v", err)
	}
	const otherPrincipal = "account:system:serviceaccount:example-ns:example-other"
	for _, row := range []struct {
		session, hold, expiry string
		ended                 bool
	}{
		{session: "held-with-no-expiry", hold: accountPrincipal, expiry: "'infinity'::timestamptz"},
		{session: "held-by-another-with-no-expiry", hold: otherPrincipal, expiry: "'infinity'::timestamptz"},
		{session: "held-with-an-expiry", hold: accountPrincipal, expiry: "now() + interval '90 days'"},
		{session: "held-by-a-lapsed-hold", hold: accountPrincipal, expiry: "now() - interval '1 second'"},
		{session: "held-by-no-one", hold: "", expiry: ""},
		{session: "ended-with-no-expiry", hold: accountPrincipal, expiry: "'infinity'::timestamptz", ended: true},
	} {
		if _, err := pool.Exec(ctx, `insert into oauth_actor_bindings (id, session, actor_uid, generation, registrar, owner, thumbprint, person, project_scope, projects, ended_at)
			values (gen_random_uuid(), $1, 'actor-uid', 1, $2, 'example-session', 'key-thumbprint', 'ada@example.com', 'named', '{ACME}', case when $3 then now() else null end)`,
			row.session, registrarA, row.ended); err != nil {
			t.Fatalf("write the binding of %s: %v", row.session, err)
		}
		if row.hold != "" {
			if _, err := pool.Exec(ctx, `insert into oauth_session_bindings (session, principal, expires_at) values ($1, $2, `+row.expiry+`)`,
				row.session, row.hold); err != nil {
				t.Fatalf("write the hold of %s: %v", row.session, err)
			}
		}
	}
	migration, err := os.ReadFile("../store/migrations/0077_oauth_actor_bindings_holder.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(migration)); err != nil {
		t.Fatalf("apply 0077: %v", err)
	}
	rows, err := pool.Query(ctx, `select session, coalesce(holder, '') from oauth_actor_bindings where holder is not null`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	named := map[string]string{}
	for rows.Next() {
		var session, holder string
		if err := rows.Scan(&session, &holder); err != nil {
			t.Fatal(err)
		}
		named[session] = holder
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(named) != 0 {
		t.Errorf("after the migration these bindings name a holder: %v; want none, since no hold says who registered the name", named)
	}
	var rowsRead int
	if err := pool.QueryRow(ctx, `select count(*) from oauth_actor_bindings`).Scan(&rowsRead); err != nil || rowsRead != 6 {
		t.Fatalf("the migration left %d bindings (%v); want the 6 the test wrote, so the read above read them", rowsRead, err)
	}
}

// TestAReservationLeavesANameALiveBindingHoldsForAnother reserves, for another principal, a name
// whose live actor binding took it for the pilot. The hold the registration made has lapsed, or
// the sweep deleted it, so the reservation's held arm could take the row. It must not: the
// binding is live, and a name a registration holds is not the settings' to give away. A binding
// that names no holder, as an earlier release wrote, does not say the name is the reserving
// principal's either, so it is left as well. The pass takes the name where the binding names the
// principal it reserves for, and where the binding has ended.
func TestAReservationLeavesANameALiveBindingHoldsForAnother(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	const pilot, reserving = accountPrincipal, "account:system:serviceaccount:example-ns:example-reserved"
	for _, row := range []struct {
		name, session, holder string
		ended, swept, taken   bool
	}{
		{name: "a lapsed hold under a live binding of another holder", session: "lapsed-under-binding", holder: pilot},
		{name: "a hold the sweep deleted under a live binding of another holder", session: "swept-under-binding", holder: pilot, swept: true},
		{name: "a lapsed hold under a live binding that names no holder", session: "lapsed-under-legacy-binding", holder: ""},
		{name: "a lapsed hold under a live binding of the reserving principal", session: "lapsed-under-own-binding", holder: reserving, taken: true},
		{name: "a lapsed hold under an ended binding", session: "lapsed-under-ended-binding", holder: pilot, ended: true, taken: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var holder *string
			if row.holder != "" {
				holder = &row.holder
			}
			if _, err := pool.Exec(ctx, `insert into oauth_actor_bindings (id, session, actor_uid, generation, registrar, owner, thumbprint, person, project_scope, projects, holder, ended_at)
				values (gen_random_uuid(), $1, 'actor-uid', 1, $2, 'example-session', 'key-thumbprint', 'ada@example.com', 'named', '{ACME}', $3, case when $4 then now() else null end)`,
				row.session, registrarA, holder, row.ended); err != nil {
				t.Fatalf("write the binding of %s: %v", row.session, err)
			}
			if !row.swept {
				if _, err := pool.Exec(ctx, `insert into oauth_session_bindings (session, principal, expires_at) values ($1, $2, now() - interval '1 second')`,
					row.session, pilot); err != nil {
					t.Fatalf("write the lapsed hold of %s: %v", row.session, err)
				}
			}
			left, err := s.ReserveSessions(ctx, map[string]string{row.session: reserving})
			if err != nil {
				t.Fatalf("the reservation pass: %v", err)
			}
			var principal string
			var forever bool
			err = pool.QueryRow(ctx, `select principal, expires_at = 'infinity'::timestamptz from oauth_session_bindings where session = $1`, row.session).Scan(&principal, &forever)
			if row.taken {
				if err != nil || principal != reserving || !forever {
					t.Fatalf("after the pass %s is held by %q with no expiry = %t (%v); want %s with no expiry", row.session, principal, forever, err, reserving)
				}
				if _, reported := left[row.session]; reported {
					t.Errorf("the pass answered %s as left with %q, and it took the name", row.session, left[row.session])
				}
				return
			}
			if row.swept {
				if !errors.Is(err, pgx.ErrNoRows) {
					t.Fatalf("after the pass %s is held by %q with no expiry = %t (%v); want no hold row at all", row.session, principal, forever, err)
				}
			} else if err != nil || principal != pilot || forever {
				t.Fatalf("after the pass %s is held by %q with no expiry = %t (%v); want %s with its lapsed expiry", row.session, principal, forever, err, pilot)
			}
			want := pilot
			if row.swept {
				want = ""
			}
			if holder, reported := left[row.session]; !reported || holder != want {
				t.Errorf("the pass answered %s left with %q (read %t); want it left with %q, so the broker logs that it did not take the name", row.session, holder, reported, want)
			}
		})
	}
}

// TestAFixedClaimTakesNoNameALiveBindingHoldsForAnother trades a name the settings fix for
// another principal while a live actor binding names its own holder. The claim the settings fix
// takes any name, so without this rule the other principal's trade would hold the name with no
// expiry while the registration's binding is live, whatever the reservation pass did. A binding
// that names no holder refuses the take as well, since it cannot say the name is the claimant's,
// and the claimant here holds nothing of the name.
func TestAFixedClaimTakesNoNameALiveBindingHoldsForAnother(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	const registered, claiming = accountPrincipal, "account:system:serviceaccount:example-ns:example-claiming"
	for _, row := range []struct {
		name, session, holder string
		ended, swept, taken   bool
	}{
		{name: "a live binding of another holder", session: "claim-under-binding", holder: registered},
		{name: "a live binding of another holder with no hold row", session: "claim-under-swept-binding", holder: registered, swept: true},
		{name: "a live binding that names no holder", session: "claim-under-legacy-binding", holder: ""},
		{name: "a live binding of the claiming principal", session: "claim-under-own-binding", holder: claiming, taken: true},
		{name: "an ended binding", session: "claim-under-ended-binding", holder: registered, ended: true, taken: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var holder *string
			if row.holder != "" {
				holder = &row.holder
			}
			if _, err := pool.Exec(ctx, `insert into oauth_actor_bindings (id, session, actor_uid, generation, registrar, owner, thumbprint, person, project_scope, projects, holder, ended_at)
				values (gen_random_uuid(), $1, 'actor-uid', 1, $2, 'example-session', 'key-thumbprint', 'ada@example.com', 'named', '{ACME}', $3, case when $4 then now() else null end)`,
				row.session, registrarA, holder, row.ended); err != nil {
				t.Fatalf("write the binding of %s: %v", row.session, err)
			}
			if !row.swept {
				if _, err := pool.Exec(ctx, `insert into oauth_session_bindings (session, principal, expires_at) values ($1, $2, now() - interval '1 second')`,
					row.session, registered); err != nil {
					t.Fatalf("write the lapsed hold of %s: %v", row.session, err)
				}
			}
			_, err := s.BindSession(ctx, row.session, claiming, true, time.Now().Add(time.Hour))
			var principal string
			var forever bool
			read := pool.QueryRow(ctx, `select principal, expires_at = 'infinity'::timestamptz from oauth_session_bindings where session = $1`, row.session).Scan(&principal, &forever)
			if row.taken {
				if err != nil {
					t.Fatalf("the claim the settings fix = %v; want it to take %s", err, row.session)
				}
				if read != nil || principal != claiming || !forever {
					t.Fatalf("after the claim %s is held by %q with no expiry = %t (%v); want %s with no expiry", row.session, principal, forever, read, claiming)
				}
				return
			}
			if !errors.Is(err, oauthstore.ErrSessionHeld) {
				t.Fatalf("the claim the settings fix = %v; want ErrSessionHeld, since a live binding holds %s for %s", err, row.session, registered)
			}
			if !strings.Contains(err.Error(), row.session) {
				t.Errorf("the refusal %q does not name the session %s", err, row.session)
			}
			if row.swept {
				if !errors.Is(read, pgx.ErrNoRows) {
					t.Fatalf("after the refused claim %s is held by %q (%v); want no hold row at all", row.session, principal, read)
				}
				return
			}
			if read != nil || principal != registered || forever {
				t.Fatalf("after the refused claim %s is held by %q with no expiry = %t (%v); want %s with its lapsed expiry", row.session, principal, forever, read, registered)
			}
		})
	}
}

// TestAFixedClaimWaitingOnARegistrationTakesNoNameItRegistered holds a registration open after it
// has written its binding and taken the name, so a claim the settings fix for another principal
// reads no binding, waits on the hold the registration locked, and runs on once it commits. The
// claim must be refused: it reads the binding again in the write itself, which starts after the
// wait and so sees the registration. One read before the wait takes a snapshot that cannot hold
// the binding. The second row is the same race over a name whose hold the sweep deleted, where
// the claim waits on the registration's insert of the hold.
func TestAFixedClaimWaitingOnARegistrationTakesNoNameItRegistered(t *testing.T) {
	ctx := context.Background()
	const pilot, claiming = accountPrincipal, "account:system:serviceaccount:example-ns:example-claiming"
	for _, row := range []struct {
		name    string
		lapsed  bool
		session string
	}{
		{name: "the name has a lapsed hold", lapsed: true, session: "raced-lapsed"},
		{name: "the sweep left the name no hold", session: "raced-swept"},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, pool := newStore(t)
			if row.lapsed {
				if _, err := pool.Exec(ctx, `insert into oauth_session_bindings (session, principal, expires_at) values ($1, $2, now() - interval '1 second')`,
					row.session, pilot); err != nil {
					t.Fatalf("write the lapsed hold of %s: %v", row.session, err)
				}
			}
			registering, err := s.BeginTX(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Rollback(registering) }()
			if _, _, err := s.RegisterActorBinding(registering, oauthstore.ActorBinding{
				Session: row.session, ActorUID: "actor-uid", Generation: 1, Registrar: registrarA, Owner: "example-session",
				Thumbprint: "key-thumbprint", Person: "ada@example.com", ProjectScope: "named", Projects: []string{"ACME"},
			}, pilot); err != nil {
				t.Fatalf("register the binding of %s: %v", row.session, err)
			}
			claimed := make(chan error, 1)
			go func() {
				_, err := s.BindSession(ctx, row.session, claiming, true, time.Now().Add(time.Hour))
				claimed <- err
			}()
			holder, _ := oauthstore.TxFrom(registering)
			storetest.AwaitLockWaiters(t, pool, holder, 1)
			if err := s.Commit(registering); err != nil {
				t.Fatalf("commit the registration: %v", err)
			}
			if err := <-claimed; !errors.Is(err, oauthstore.ErrSessionHeld) {
				t.Fatalf("the claim that waited on the registration = %v; want ErrSessionHeld", err)
			}
			var principal string
			var forever bool
			if err := pool.QueryRow(ctx, `select principal, expires_at = 'infinity'::timestamptz from oauth_session_bindings where session = $1`,
				row.session).Scan(&principal, &forever); err != nil || principal != pilot || !forever {
				t.Fatalf("after the claim %s is held by %q with no expiry = %t (%v); want %s with no expiry", row.session, principal, forever, err, pilot)
			}
		})
	}
}

// TestNoClaimTakesALapsedNameALiveBindingHolds is the hole the strict reservation rule leaves
// open. A name the settings reserve carries a live binding an earlier release registered, so it
// names no holder; an older broker's pass gave its hold a 90-day expiry and the hold has lapsed.
// The pass of this release leaves such a name alone, since a binding that names no holder cannot
// say the name is the reserved account's, so nothing gives the hold its lack of an expiry back.
// A third identity's trade then meets a lapsed hold, which every claim may take. It must not:
// while a live actor binding of the name names a holder other than the claimant, among them one
// that names none, no claim takes the name, whatever the hold's expiry says. The claimant that
// already holds the name keeps it, and a registrar's own registration again names the holder and
// is the repair. An ended binding holds nothing.
func TestNoClaimTakesALapsedNameALiveBindingHolds(t *testing.T) {
	ctx := context.Background()
	const pilot, third = accountPrincipal, "account:system:serviceaccount:example-ns:example-third"
	for _, row := range []struct {
		name, session, holder, hold string
		ended, swept, reserved      bool
		taken                       bool
	}{
		{name: "the reserved name's live binding names no holder", session: "reserved-legacy", hold: pilot, reserved: true},
		{name: "the live binding names another holder", session: "lapsed-named", holder: pilot, hold: pilot},
		{name: "the sweep left no hold under a binding that names no holder", session: "swept-legacy", swept: true},
		{name: "the claimant holds the lapsed name itself", session: "lapsed-own", hold: third, taken: true},
		{name: "the binding has ended", session: "lapsed-ended", hold: pilot, ended: true, taken: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, pool := newStore(t)
			if row.reserved {
				s.Reserved = map[string]string{row.session: pilot}
			}
			var holder *string
			if row.holder != "" {
				holder = &row.holder
			}
			if _, err := pool.Exec(ctx, `insert into oauth_actor_bindings (id, session, actor_uid, generation, registrar, owner, thumbprint, person, project_scope, projects, holder, ended_at)
				values (gen_random_uuid(), $1, 'actor-uid', 1, $2, 'example-session', 'key-thumbprint', 'ada@example.com', 'named', '{ACME}', $3, case when $4 then now() else null end)`,
				row.session, registrarA, holder, row.ended); err != nil {
				t.Fatalf("write the binding of %s: %v", row.session, err)
			}
			if !row.swept {
				if _, err := pool.Exec(ctx, `insert into oauth_session_bindings (session, principal, expires_at) values ($1, $2, now() - interval '1 second')`,
					row.session, row.hold); err != nil {
					t.Fatalf("write the lapsed hold of %s: %v", row.session, err)
				}
			}
			_, err := s.BindSession(ctx, row.session, third, false, time.Now().Add(time.Hour))
			var principal string
			var lapsed bool
			read := pool.QueryRow(ctx, `select principal, expires_at <= now() from oauth_session_bindings where session = $1`, row.session).Scan(&principal, &lapsed)
			if row.taken {
				if err != nil || read != nil || principal != third || lapsed {
					t.Fatalf("the trade of %s = %v, and the name is held by %q, lapsed = %t (%v); want it taken by %s", row.session, err, principal, lapsed, read, third)
				}
				return
			}
			if !errors.Is(err, oauthstore.ErrSessionHeld) {
				t.Fatalf("the third identity's trade of %s = %v; want ErrSessionHeld while the binding is live", row.session, err)
			}
			if !strings.Contains(err.Error(), row.session) {
				t.Errorf("the refusal %q does not name the session %s", err, row.session)
			}
			if row.swept {
				if !errors.Is(read, pgx.ErrNoRows) {
					t.Fatalf("after the refused trade %s is held by %q (%v); want no hold row at all", row.session, principal, read)
				}
				return
			}
			if read != nil || principal != row.hold || !lapsed {
				t.Fatalf("after the refused trade %s is held by %q, lapsed = %t (%v); want %s with its lapsed expiry", row.session, principal, lapsed, read, row.hold)
			}
		})
	}
}

// TestTheRegistrarsOwnRegistrationRepairsABindingThatNamesNoHolder is the repair the rule above
// leaves: the registrar registers the same generation and key again, which names the holder on the
// binding and holds the name for it with no expiry, where a claim of the same account could not.
func TestTheRegistrarsOwnRegistrationRepairsABindingThatNamesNoHolder(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	const session, holder = "pilot-session", "google:pilot@example.com"
	b := registeredActorBinding(t, s)
	if changed, err := pool.Exec(ctx, `update oauth_actor_bindings set holder = null where id = $1`, b.ID); err != nil || changed.RowsAffected() != 1 {
		t.Fatalf("model the binding an earlier release registered: %d rows, %v", changed.RowsAffected(), err)
	}
	if _, err := pool.Exec(ctx, `update oauth_session_bindings set expires_at = now() - interval '1 second' where session = $1`, session); err != nil {
		t.Fatalf("lapse the hold: %v", err)
	}
	if _, err := s.BindSession(ctx, session, "account:system:serviceaccount:example-ns:example-third", false, time.Now().Add(time.Hour)); !errors.Is(err, oauthstore.ErrSessionHeld) {
		t.Fatalf("a third identity's trade = %v; want ErrSessionHeld", err)
	}
	if _, _, err := s.RegisterActorBinding(ctx, oauthstore.ActorBinding{
		Session: session, ActorUID: "actor-uid", Generation: 1, Registrar: registrarA, Owner: "example-session",
		Thumbprint: "key-thumbprint", Person: "ada@example.com", ProjectScope: "named", Projects: []string{"ACME"},
	}, holder); err != nil {
		t.Fatalf("the registrar's own registration again: %v", err)
	}
	var named, holding string
	if err := pool.QueryRow(ctx, `select coalesce(actor.holder, ''), binding.principal from oauth_actor_bindings actor
		join oauth_session_bindings binding on binding.session = actor.session
		where actor.session = $1 and actor.ended_at is null and binding.expires_at = 'infinity'::timestamptz`, session).Scan(&named, &holding); err != nil {
		t.Fatalf("after the registration the binding and its hold read %v", err)
	}
	if named != holder || holding != holder {
		t.Fatalf("after the registration the binding names %q and the name is held by %q; want %s in both, with no expiry", named, holding, holder)
	}
}

// TestAFixedClaimOfTheHoldingAccountKeepsItsNameUnderAnyLiveBinding records what the guard leaves.
// An account that already holds a name keeps it under any live binding, since keeping moves the
// name to nobody, and a claim the settings fix makes that hold permanent, whether the binding
// names that account or names none. Narrowing the permanence to a binding that names the account
// was tried at 69de07bc and refused the legacy pilot's own bootstrap its hold with no expiry
// (oauth/actor_binding_test.go:1124, run 20261229T135831Z-69de07bc5fc0-3773), which is a release
// day outage, so the hold a row written before this release names stays the account's until its
// registrar registers again.
func TestAFixedClaimOfTheHoldingAccountKeepsItsNameUnderAnyLiveBinding(t *testing.T) {
	ctx := context.Background()
	const claiming = "account:system:serviceaccount:example-ns:example-claiming"
	for _, row := range []struct {
		name, session, holder string
		permanent             bool
	}{
		{name: "the live binding names no holder", session: "keep-under-legacy-binding", holder: "", permanent: true},
		{name: "the live binding names the claiming account", session: "keep-under-own-binding", holder: claiming, permanent: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, pool := newStore(t)
			var holder *string
			if row.holder != "" {
				holder = &row.holder
			}
			if _, err := pool.Exec(ctx, `insert into oauth_actor_bindings (id, session, actor_uid, generation, registrar, owner, thumbprint, person, project_scope, projects, holder)
				values (gen_random_uuid(), $1, 'actor-uid', 1, $2, 'example-session', 'key-thumbprint', 'ada@example.com', 'named', '{ACME}', $3)`,
				row.session, registrarA, holder); err != nil {
				t.Fatalf("write the binding of %s: %v", row.session, err)
			}
			if _, err := pool.Exec(ctx, `insert into oauth_session_bindings (session, principal, expires_at) values ($1, $2, now() + interval '1 hour')`,
				row.session, claiming); err != nil {
				t.Fatalf("write the hold of %s: %v", row.session, err)
			}
			if _, err := s.BindSession(ctx, row.session, claiming, true, time.Now().Add(time.Hour)); err != nil {
				t.Fatalf("the claim the settings fix, by the account that holds %s = %v; want it kept", row.session, err)
			}
			var principal string
			var forever, live bool
			if err := pool.QueryRow(ctx, `select principal, expires_at = 'infinity'::timestamptz, expires_at > now() from oauth_session_bindings where session = $1`,
				row.session).Scan(&principal, &forever, &live); err != nil {
				t.Fatalf("read the hold of %s: %v", row.session, err)
			}
			if principal != claiming || !live || forever != row.permanent {
				t.Fatalf("after the claim %s is held by %q, live = %t, with no expiry = %t; want %s, live, with no expiry = %t",
					row.session, principal, live, forever, claiming, row.permanent)
			}
		})
	}
}

// TestTheRegistrarsRetryTakesBackANamePermanentlyHeldByAnotherAccount gives another account the
// pilot's name with no expiry, the state a pass of a replica configured for that account left
// behind before this release, and retries the pilot's own registration. Where the binding names
// the pilot, both rows name the pilot again: the binding's holder and the hold. Where it names
// none, as an earlier release registered it, the retry is refused and nothing moves: the row
// names no account, so it is evidence for none, and this retry reads the same to the store as
// the same grant retried through a replica configured for the account that holds the name. The
// registrar's way back is the next generation, below.
func TestTheRegistrarsRetryTakesBackANamePermanentlyHeldByAnotherAccount(t *testing.T) {
	ctx := context.Background()
	const session, holder = "pilot-session", "google:pilot@example.com"
	const other = "account:system:serviceaccount:example-ns:example-other"
	for _, row := range []struct {
		name   string
		legacy bool
	}{
		{name: "the binding names the pilot"},
		{name: "the binding an earlier release registered names no holder", legacy: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, pool := newStore(t)
			b := registeredActorBinding(t, s)
			if row.legacy {
				if changed, err := pool.Exec(ctx, `update oauth_actor_bindings set holder = null where id = $1`, b.ID); err != nil || changed.RowsAffected() != 1 {
					t.Fatalf("model the binding an earlier release registered: %d rows, %v", changed.RowsAffected(), err)
				}
			}
			if changed, err := pool.Exec(ctx, `update oauth_session_bindings set principal = $2, expires_at = 'infinity'::timestamptz where session = $1`,
				session, other); err != nil || changed.RowsAffected() != 1 {
				t.Fatalf("give the name to another account with no expiry: %d rows, %v", changed.RowsAffected(), err)
			}
			_, _, err := s.RegisterActorBinding(ctx, oauthstore.ActorBinding{
				Session: session, ActorUID: "actor-uid", Generation: 1, Registrar: registrarA, Owner: "example-session",
				Thumbprint: "key-thumbprint", Person: "ada@example.com", ProjectScope: "named", Projects: []string{"ACME"},
			}, holder)
			want := holder
			if row.legacy {
				want = ""
				if !errors.Is(err, oauthstore.ErrSessionHeld) {
					t.Fatalf("the registrar's own registration again = %v; want ErrSessionHeld under a binding that names no holder", err)
				}
			} else if err != nil {
				t.Fatalf("the registrar's own registration again: %v", err)
			}
			var named, holding string
			if err := pool.QueryRow(ctx, `select coalesce(actor.holder, ''), binding.principal from oauth_actor_bindings actor
				join oauth_session_bindings binding on binding.session = actor.session
				where actor.session = $1 and actor.ended_at is null and binding.expires_at = 'infinity'::timestamptz`, session).Scan(&named, &holding); err != nil {
				t.Fatalf("after the registration the binding and its hold read %v", err)
			}
			if row.legacy {
				if named != "" || holding != other {
					t.Fatalf("after the refused registration the binding names %q and the name is held by %q; want no holder named and %s holding it", named, holding, other)
				}
				return
			}
			if named != holder || holding != holder {
				t.Fatalf("after the registration the binding names %q and the name is held by %q; want %s in both, with no expiry", named, holding, want)
			}
		})
	}
}

// TestTheNextGenerationTakesBackANameUnderALegacyBinding is the registrar's way back from the
// refusal above, and the one the operator guide names: end the generation an earlier release
// registered, which names no holder, and register the next one. The new binding names the
// pilot's account, since every registration from this release names its holder, and holds the
// name with no expiry again, which the account that took it while the binding named none loses.
func TestTheNextGenerationTakesBackANameUnderALegacyBinding(t *testing.T) {
	ctx := context.Background()
	const session, holder = "pilot-session", "google:pilot@example.com"
	const other = "account:system:serviceaccount:example-ns:example-other"
	s, pool := newStore(t)
	b := registeredActorBinding(t, s)
	if changed, err := pool.Exec(ctx, `update oauth_actor_bindings set holder = null where id = $1`, b.ID); err != nil || changed.RowsAffected() != 1 {
		t.Fatalf("model the binding an earlier release registered: %d rows, %v", changed.RowsAffected(), err)
	}
	if changed, err := pool.Exec(ctx, `update oauth_session_bindings set principal = $2, expires_at = 'infinity'::timestamptz where session = $1`,
		session, other); err != nil || changed.RowsAffected() != 1 {
		t.Fatalf("give the name to another account with no expiry: %d rows, %v", changed.RowsAffected(), err)
	}
	if err := s.EndActorBinding(ctx, b); err != nil {
		t.Fatalf("end the generation an earlier release registered: %v", err)
	}
	if _, _, err := s.RegisterActorBinding(ctx, oauthstore.ActorBinding{
		Session: session, ActorUID: "actor-uid", Generation: 2, Registrar: registrarA, Owner: "example-session",
		Thumbprint: "key-thumbprint", Person: "ada@example.com", ProjectScope: "named", Projects: []string{"ACME"},
	}, holder); err != nil {
		t.Fatalf("register the next generation: %v", err)
	}
	var named, holding string
	if err := pool.QueryRow(ctx, `select coalesce(actor.holder, ''), hold.principal from oauth_actor_bindings actor
		join oauth_session_bindings hold on hold.session = actor.session
		where actor.session = $1 and actor.ended_at is null and hold.expires_at = 'infinity'::timestamptz`, session).Scan(&named, &holding); err != nil {
		t.Fatalf("after the next generation the binding and its hold read %v", err)
	}
	if named != holder || holding != holder {
		t.Fatalf("after the next generation the binding names %q and the name is held by %q; want %s in both, with no expiry", named, holding, holder)
	}
}

// TestARetryThroughAReplicaOfAnotherAccountNamesNoHolderOnALegacyBinding retries the registration
// of a binding an earlier release registered — the same registrar, actor, generation, key and
// grant — through a replica whose settings name another pilot account. The binding names no
// holder, and an empty holder column says nothing about which account registered it, so the
// retry is no proof that the name is that replica's: the name's hold, which the first
// registration made, names the account that registered it, and that is the only evidence of it
// the store holds. The retry is refused, the binding still names no holder, and the first
// account keeps the name with no expiry.
func TestARetryThroughAReplicaOfAnotherAccountNamesNoHolderOnALegacyBinding(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	const session, holder = "pilot-session", "google:pilot@example.com"
	const other = "google:other-pilot@example.com"
	b := registeredActorBinding(t, s)
	if changed, err := pool.Exec(ctx, `update oauth_actor_bindings set holder = null where id = $1`, b.ID); err != nil || changed.RowsAffected() != 1 {
		t.Fatalf("model the binding an earlier release registered: %d rows, %v", changed.RowsAffected(), err)
	}
	if _, _, err := s.RegisterActorBinding(ctx, oauthstore.ActorBinding{
		Session: session, ActorUID: "actor-uid", Generation: 1, Registrar: registrarA, Owner: "example-session",
		Thumbprint: "key-thumbprint", Person: "ada@example.com", ProjectScope: "named", Projects: []string{"ACME"},
	}, other); !errors.Is(err, oauthstore.ErrSessionHeld) {
		t.Fatalf("the retry through a replica configured for another account = %v; want ErrSessionHeld", err)
	}
	var named, holding string
	var forever bool
	if err := pool.QueryRow(ctx, `select coalesce(actor.holder, ''), hold.principal, hold.expires_at = 'infinity'::timestamptz
		from oauth_actor_bindings actor join oauth_session_bindings hold on hold.session = actor.session
		where actor.session = $1 and actor.ended_at is null`, session).Scan(&named, &holding, &forever); err != nil {
		t.Fatalf("after the retry the binding and its hold read %v", err)
	}
	if named != "" || holding != holder || !forever {
		t.Fatalf("after the retry the binding names %q and the name is held by %q, with no expiry = %t; want no holder named and %s holding it with no expiry",
			named, holding, forever, holder)
	}
}

// TestARegistrationHoldsTheBindingsRowLockThroughItsClaim ends the binding after the registration
// has read it and before the registration claims the session name. The end holds the binding's
// row lock while the lock of the name's hold holds the registration at the claim, so the end
// commits between the two steps of a registration that reads the binding under no lock. Such a
// registration claims the name under a binding that has ended, which bars no claim any longer:
// it holds the name with no expiry, for the account of the replica that ran it, and answers its
// caller the ended binding's id as a live registration. Reading the binding under its row lock
// joins the read and the claim: the end either waits for the whole registration, or ends the
// binding before the read, which answers the registration that the binding is gone.
func TestARegistrationHoldsTheBindingsRowLockThroughItsClaim(t *testing.T) {
	ctx := context.Background()
	const session, holder = "pilot-session", "google:pilot@example.com"
	const other = "google:other-pilot@example.com"
	for _, row := range []struct {
		name, registering string
		legacy            bool
	}{
		{name: "the registrar's own exact retry", registering: holder},
		{name: "a replica of another account under a binding an earlier release registered", registering: other, legacy: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, pool := newStore(t)
			b := registeredActorBinding(t, s)
			if row.legacy {
				if changed, err := pool.Exec(ctx, `update oauth_actor_bindings set holder = null where id = $1`, b.ID); err != nil || changed.RowsAffected() != 1 {
					t.Fatalf("model the binding an earlier release registered: %d rows, %v", changed.RowsAffected(), err)
				}
			}
			claim, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = claim.Rollback(ctx) }()
			if _, err := claim.Exec(ctx, `select 1 from oauth_session_bindings where session = $1 for update`, session); err != nil {
				t.Fatalf("hold the lock of the name's hold, where the claim waits: %v", err)
			}
			end, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = end.Rollback(ctx) }()
			if ended, err := end.Exec(ctx, `update oauth_actor_bindings set ended_at = now() where id = $1`, b.ID); err != nil || ended.RowsAffected() != 1 {
				t.Fatalf("end the binding under its row lock: %d rows, %v", ended.RowsAffected(), err)
			}
			type answer struct {
				stored oauthstore.ActorBinding
				err    error
			}
			registered := make(chan answer, 1)
			go func() {
				stored, _, err := s.RegisterActorBinding(ctx, oauthstore.ActorBinding{
					Session: session, ActorUID: "actor-uid", Generation: 1, Registrar: registrarA, Owner: "example-session",
					Thumbprint: "key-thumbprint", Person: "ada@example.com", ProjectScope: "named", Projects: []string{"ACME"},
				}, row.registering)
				registered <- answer{stored: stored, err: err}
			}()
			testwait.UntilBeforeAnswer(t, "the registration waits on the end's row lock or on the lock of the name's hold", "the registration", registered,
				func() ([]int32, bool) {
					waiting := append(storetest.LockWaitersBehind(t, pool, end.Conn().PgConn().PID()),
						storetest.LockWaitersBehind(t, pool, claim.Conn().PgConn().PID())...)
					return waiting, len(waiting) > 0
				})
			if err := end.Commit(ctx); err != nil {
				t.Fatalf("commit the end: %v", err)
			}
			if err := claim.Commit(ctx); err != nil {
				t.Fatalf("release the lock of the name's hold: %v", err)
			}
			got := <-registered
			if !errors.Is(got.err, oauthstore.ErrActorBindingUnavailable) || got.stored.ID != "" {
				t.Fatalf("the registration that raced the end = %+v, %v; want no binding and ErrActorBindingUnavailable", got.stored, got.err)
			}
			var holding string
			var forever bool
			if err := pool.QueryRow(ctx, `select principal, expires_at = 'infinity'::timestamptz from oauth_session_bindings where session = $1`,
				session).Scan(&holding, &forever); err != nil {
				t.Fatalf("read the hold after the registration: %v", err)
			}
			if holding != holder {
				t.Fatalf("after the registration %s is held by %q, with no expiry = %t; want %s, the account of the binding that ended",
					session, holding, forever, holder)
			}
		})
	}
}
