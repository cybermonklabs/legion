package oauthstore_test

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
)

const (
	r5kPilotHolder   = "google:pilot@example.com"
	r5kPairPrincipal = "account:system:serviceaccount:example-ns:example-pair"
	r5kPaneHolder    = "account:system:serviceaccount:example-ns:example-pane"
	r5kPaneClaimant  = "account:system:serviceaccount:example-ns:example-second-pane"
)

// r5kGiveTheHoldAnExpiry gives session's hold the expiry the reservation pass of a broker from
// before the rule that keeps a live binding's hold left on it.
func r5kGiveTheHoldAnExpiry(t *testing.T, pool *pgxpool.Pool, session, when string) {
	t.Helper()
	aged, err := pool.Exec(context.Background(), `update oauth_session_bindings set expires_at = now() + interval '90 days' where session = $1`, session)
	if err != nil || aged.RowsAffected() != 1 {
		t.Fatalf("%s: give the hold of %s an expiry: %d rows, %v; want 1", when, session, aged.RowsAffected(), err)
	}
}

// r5kHoldIs reads the hold of session and checks its principal and whether it has no expiry.
func r5kHoldIs(t *testing.T, pool *pgxpool.Pool, session, principal string, forever bool, when string) {
	t.Helper()
	var holder string
	var noExpiry bool
	if err := pool.QueryRow(context.Background(), `select principal, expires_at = 'infinity'::timestamptz
		from oauth_session_bindings where session = $1`, session).Scan(&holder, &noExpiry); err != nil {
		t.Fatalf("%s: read the hold of %s: %v", when, session, err)
	}
	if holder != principal || noExpiry != forever {
		t.Fatalf("%s: %s is held by %q with no expiry = %t; want %q with no expiry = %t", when, session, holder, noExpiry, principal, forever)
	}
}

// r5kHolderOf reads the holder the binding of session names, "" for none.
func r5kHolderOf(t *testing.T, pool *pgxpool.Pool, session, when string) string {
	t.Helper()
	var holder *string
	if err := pool.QueryRow(context.Background(), `select holder from oauth_actor_bindings where session = $1 and ended_at is null`, session).Scan(&holder); err != nil {
		t.Fatalf("%s: read the holder of the binding of %s: %v", when, session, err)
	}
	if holder == nil {
		return ""
	}
	return *holder
}

// r5kPass runs a reservation pass of a broker whose settings fix no name at all, as a replica a
// rollout of the pilot's settings has not reached runs.
func r5kPass(t *testing.T, s *oauthstore.Store, when string) {
	t.Helper()
	if _, err := s.ReserveSessions(context.Background(), map[string]string{}); err != nil {
		t.Fatalf("%s: the reservation pass: %v", when, err)
	}
}

// TestR5KAPassLeavesAPairClaimOfTheBindingsNameAlone gives the hold of a live actor binding's
// session the expiry an older pass left, which is live, and has the principal paired with the
// binding's holder claim the name, as a paired worker's trade does while that hold still has its
// expiry. The pass must not read the live binding as that claim's registration and make the
// claimant's hold permanent: the hold the registration took is the one the row names.
func TestR5KAPassLeavesAPairClaimOfTheBindingsNameAlone(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	b := registeredActorBinding(t, s)
	r5kGiveTheHoldAnExpiry(t, pool, b.Session, "before the pair claim")
	s.SetSessionPairs([][2]string{{r5kPilotHolder, r5kPairPrincipal}})
	take, err := s.BindExchangeSession(ctx, oauthstore.ExchangeClaim{Session: b.Session, Principal: r5kPairPrincipal, Expires: time.Now().Add(time.Hour)})
	if err != nil || take.From != r5kPilotHolder {
		t.Fatalf("the pair claim of %s = %+v, %v; want it taken from %s", b.Session, take, err, r5kPilotHolder)
	}
	r5kHoldIs(t, pool, b.Session, r5kPairPrincipal, false, "after the pair claim")
	r5kPass(t, s, "with the pair's claim on the binding's name")
	r5kHoldIs(t, pool, b.Session, r5kPairPrincipal, false, "after the reservation pass")
	if holder := r5kHolderOf(t, pool, b.Session, "after the reservation pass"); holder != r5kPilotHolder {
		t.Fatalf("after the pass the binding of %s names holder %q; want %s, which the registration wrote", b.Session, holder, r5kPilotHolder)
	}
}

// TestR5KAPassLeavesASamePersonClaimOfTheBindingsNameAlone lets the hold of a live actor
// binding's session lapse, has a pane's trade take the name, and then has a second pane of the
// same person take it from that holder, which only a hold a pane's trade last claimed allows.
// Both holds have an expiry of their own, and the pass must leave the second one as it is.
func TestR5KAPassLeavesASamePersonClaimOfTheBindingsNameAlone(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	b := registeredActorBinding(t, s)
	lapsed, err := pool.Exec(ctx, `update oauth_session_bindings set expires_at = now() - interval '1 second' where session = $1`, b.Session)
	if err != nil || lapsed.RowsAffected() != 1 {
		t.Fatalf("lapse the hold of %s: %d rows, %v; want 1", b.Session, lapsed.RowsAffected(), err)
	}
	if _, err := s.BindExchangeSession(ctx, oauthstore.ExchangeClaim{Session: b.Session, Principal: r5kPaneHolder, Pane: true, Expires: time.Now().Add(time.Hour)}); err != nil {
		t.Fatalf("the pane's claim of %s: %v", b.Session, err)
	}
	r5kHoldIs(t, pool, b.Session, r5kPaneHolder, false, "after the pane's claim")
	take, err := s.BindExchangeSession(ctx, oauthstore.ExchangeClaim{Session: b.Session, Principal: r5kPaneClaimant, Pane: true,
		SamePerson: r5kPaneHolder, Expires: time.Now().Add(time.Hour)})
	if err != nil || take.From != r5kPaneHolder || !take.SamePerson {
		t.Fatalf("the same person's pane claim of %s = %+v, %v; want it taken from %s as the same person", b.Session, take, err, r5kPaneHolder)
	}
	r5kHoldIs(t, pool, b.Session, r5kPaneClaimant, false, "after the same person's pane claim")
	r5kPass(t, s, "with the second pane's claim on the binding's name")
	r5kHoldIs(t, pool, b.Session, r5kPaneClaimant, false, "after the reservation pass")
}

// TestR5KARowAnEarlierReleaseWroteIsRepairedOnlyByItsRegistrarsRegistration takes the holder off
// a live binding, as a build from before migration 0075 registered it, and gives its hold the
// expiry an older pass left. No pass gives that hold back its lack of an expiry, and no
// registration of another registrar names the holder, since such a registration is refused. Only
// the registrar's own registration of the same generation and key again names it and holds the
// name with no expiry, and the pass after that leaves it.
func TestR5KARowAnEarlierReleaseWroteIsRepairedOnlyByItsRegistrarsRegistration(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	b := registeredActorBinding(t, s)
	if _, err := pool.Exec(ctx, `update oauth_actor_bindings set holder = null where id = $1`, b.ID); err != nil {
		t.Fatalf("take the holder off the binding, as a build before migration 0075 wrote it: %v", err)
	}
	r5kGiveTheHoldAnExpiry(t, pool, b.Session, "before the passes")
	r5kPass(t, s, "with the binding naming no holder")
	r5kHoldIs(t, pool, b.Session, r5kPilotHolder, false, "after the pass of a binding that names no holder")
	for _, other := range []struct {
		name       string
		generation int64
	}{{"of the same generation", 1}, {"of a later generation", 2}} {
		_, _, err := s.RegisterActorBinding(ctx, oauthstore.ActorBinding{
			Session: b.Session, ActorUID: "actor-uid", Generation: other.generation, Registrar: registrarB, Owner: "example-session",
			Thumbprint: "key-thumbprint", Person: "ada@example.com", ProjectScope: "named", Projects: []string{"ACME"},
		}, r5kPairPrincipal)
		if !errors.Is(err, oauthstore.ErrActorBindingUnavailable) {
			t.Fatalf("another registrar's registration %s = %v; want ErrActorBindingUnavailable", other.name, err)
		}
		if holder := r5kHolderOf(t, pool, b.Session, "after another registrar's registration "+other.name); holder != "" {
			t.Fatalf("after another registrar's registration %s the binding names holder %q; want none", other.name, holder)
		}
		r5kHoldIs(t, pool, b.Session, r5kPilotHolder, false, "after another registrar's registration "+other.name)
	}
	if again := registeredActorBinding(t, s); again.ID != b.ID {
		t.Fatalf("the registrar's own registration again stored %s; want the same row %s", again.ID, b.ID)
	}
	if holder := r5kHolderOf(t, pool, b.Session, "after the registrar's own registration again"); holder != r5kPilotHolder {
		t.Fatalf("after the registrar's own registration again the binding names holder %q; want %s", holder, r5kPilotHolder)
	}
	r5kHoldIs(t, pool, b.Session, r5kPilotHolder, true, "after the registrar's own registration again")
	r5kPass(t, s, "after the registration named the holder")
	r5kHoldIs(t, pool, b.Session, r5kPilotHolder, true, "after the pass that followed the registration")
}

// TestR5KNoPassRestoresAHoldOfARowMigration0075LeftWithNoHolder applies migration 0075 to
// bindings an earlier release registered, each with a hold of its name, and then runs a
// reservation pass over them. The migration names no holder, so the pass gives no hold back its
// lack of an expiry; a hold that had none keeps it, since a live binding holds the name.
func TestR5KNoPassRestoresAHoldOfARowMigration0075LeftWithNoHolder(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	if _, err := pool.Exec(ctx, `alter table oauth_actor_bindings drop column holder`); err != nil {
		t.Fatalf("put oauth_actor_bindings back to its schema before the migration: %v", err)
	}
	rows := []struct {
		session, hold, expiry string
		forever               bool
	}{
		{session: "r5k-held-with-no-expiry", hold: accountPrincipal, expiry: "'infinity'::timestamptz", forever: true},
		{session: "r5k-held-with-an-expiry", hold: accountPrincipal, expiry: "now() + interval '90 days'"},
		{session: "r5k-held-by-another-with-an-expiry", hold: daemonPrincipal, expiry: "now() + interval '90 days'"},
	}
	for _, row := range rows {
		if _, err := pool.Exec(ctx, `insert into oauth_actor_bindings (id, session, actor_uid, generation, registrar, owner, thumbprint, person, project_scope, projects)
			values (gen_random_uuid(), $1, 'actor-uid', 1, $2, 'example-session', 'key-thumbprint', 'ada@example.com', 'named', '{ACME}')`,
			row.session, registrarA); err != nil {
			t.Fatalf("write the binding of %s: %v", row.session, err)
		}
		if _, err := pool.Exec(ctx, `insert into oauth_session_bindings (session, principal, expires_at) values ($1, $2, `+row.expiry+`)`,
			row.session, row.hold); err != nil {
			t.Fatalf("write the hold of %s: %v", row.session, err)
		}
	}
	migration, err := os.ReadFile("../store/migrations/0075_oauth_actor_bindings_holder.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(migration)); err != nil {
		t.Fatalf("apply 0075: %v", err)
	}
	var named int
	if err := pool.QueryRow(ctx, `select count(*) from oauth_actor_bindings where holder is not null`).Scan(&named); err != nil || named != 0 {
		t.Fatalf("after the migration %d bindings name a holder (%v); want none", named, err)
	}
	r5kPass(t, s, "after the migration")
	for _, row := range rows {
		r5kHoldIs(t, pool, row.session, row.hold, row.forever, "after the pass that followed the migration")
	}
	var read int
	if err := pool.QueryRow(ctx, `select count(*) from oauth_actor_bindings`).Scan(&read); err != nil || read != len(rows) {
		t.Fatalf("the migration left %d bindings (%v); want the %d the test wrote, so the reads above read them", read, err, len(rows))
	}
}
