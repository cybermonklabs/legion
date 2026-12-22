package oauthstore_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
)

// childPrincipal is the principal of the pods the child-session tests trade for, and
// takerPrincipal one that is not theirs.
const (
	childPrincipal = "account:system:serviceaccount:example:worker"
	takerPrincipal = "account:system:serviceaccount:example:taker"
	childID        = "01a299ee-7628-77dd-a6b9-5dfdbed18b7b"
)

// childTrade opens a transaction as the token exchange does and admits pod's trade under childID
// as a child (PodSessionChild), failing the test unless it is admitted. It answers the
// transaction's context; claim makes the exchange's claim in it and commits it.
func childTrade(t *testing.T, s *oauthstore.Store, pod string) (ctx context.Context, claim func()) {
	t.Helper()
	ctx, err := s.BeginTX(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Rollback(ctx) })
	registrar, _, _, err := s.PodSessionChild(ctx, childPrincipal, pod, childID)
	if err != nil || registrar == "" {
		t.Fatalf("PodSessionChild for %s under %s = %q, %v; want the parent's registrar", pod, childID, registrar, err)
	}
	return ctx, func() {
		t.Helper()
		if _, err := s.BindExchangeSession(ctx, oauthstore.ExchangeClaim{
			Session: childID, Principal: childPrincipal, Expires: time.Now().Add(time.Hour), Registrar: registrar, Own: true,
		}); err != nil {
			t.Fatalf("the child's claim on %s: %v", childID, err)
		}
		if err := s.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

// claimsOf is every claim on session as principal, in no order.
func claimsOf(t *testing.T, pool *pgxpool.Pool, session string) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select principal from oauth_session_bindings where session = $1`, session)
	if err != nil {
		t.Fatal(err)
	}
	var claims []string
	for rows.Next() {
		var principal string
		if err := rows.Scan(&principal); err != nil {
			t.Fatal(err)
		}
		claims = append(claims, principal)
	}
	return claims
}

// TestARegistrationWaitsForAChildsTradeInFlightThenFreesItsClaim: pod P, registered for S with no
// key, makes its child C's first trade and commits it. P's next trade of C reads C's binding as a
// child and, before it claims C, a registrar's registration of pod Q for C begins. The registration
// does not commit while the trade is in flight: its trigger waits on the binding the trade read.
// Once the trade claims C and commits, the registration commits too, clearing the child marks and
// freeing the claim the trade wrote, so no claim on C is left for Q's first trade to meet. Without
// the trade's lock, the registration would commit first and the trade would claim C again after it,
// keeping C from Q.
func TestARegistrationWaitsForAChildsTradeInFlightThenFreesItsClaim(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	const p, q, parent = "pod-uid-p", "pod-uid-q", "session-p"
	if _, err := s.RegisterPodSession(ctx, registrarA, registeredAccount, p, parent, "", 0); err != nil {
		t.Fatal(err)
	}
	_, claim := childTrade(t, s, p)
	claim()

	_, claimAgain := childTrade(t, s, p)
	registered := make(chan error, 1)
	go func() {
		_, err := s.RegisterPodSession(ctx, registrarA, registeredAccount, q, childID, "", 0)
		registered <- err
	}()
	// The registration must reach a lock wait, read from pg_stat_activity in the test's own
	// database, where it is the one session that can wait on a lock, and not commit first: a
	// reading rather than a pause, so a slow host cannot pass a registration that never waits.
	for waiting := false; !waiting; {
		select {
		case err := <-registered:
			t.Fatalf("the registration of %s for %s committed (%v) while %s's child trade of it was in flight; want it to wait for the trade", q, childID, err, p)
		case <-time.After(50 * time.Millisecond):
		}
		if err := pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity
			where datname = current_database() and wait_event_type = 'Lock')`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	claimAgain()
	select {
	case err := <-registered:
		if err != nil {
			t.Fatalf("the registration of %s for %s: %v", q, childID, err)
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("the registration of %s for %s did not commit within 30 s of the child trade's commit", q, childID)
	}
	if claims := claimsOf(t, pool, childID); len(claims) != 0 {
		t.Fatalf("oauth_session_bindings holds %v for %s once the registration committed, want no claim: the registration frees the claim the child's trade wrote", claims, childID)
	}
}

// TestARegistrationFreesOnlyTheChildsOwnClaim: pod P binds C as its child and claims it. Another
// principal then holds the claim on C, as one that took it once the child's hold lapsed would. A
// registrar's registration of pod Q for C clears the child marks and leaves that principal's claim
// as it is: the trigger frees only a claim the child's own principal holds.
func TestARegistrationFreesOnlyTheChildsOwnClaim(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	const p, q, parent = "pod-uid-p", "pod-uid-q", "session-p"
	if _, err := s.RegisterPodSession(ctx, registrarA, registeredAccount, p, parent, "", 0); err != nil {
		t.Fatal(err)
	}
	_, claim := childTrade(t, s, p)
	claim()
	if _, err := pool.Exec(ctx, `update oauth_session_bindings set principal = $2 where session = $1`, childID, takerPrincipal); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RegisterPodSession(ctx, registrarA, registeredAccount, q, childID, "", 0); err != nil {
		t.Fatal(err)
	}
	if claims := claimsOf(t, pool, childID); !slices.Equal(claims, []string{takerPrincipal}) {
		t.Fatalf("oauth_session_bindings holds %v for %s after the registration, want %s's claim kept", claims, childID, takerPrincipal)
	}
	var marks string
	if err := pool.QueryRow(ctx, `select coalesce(child_pod_uid, '-') || ' ' || coalesce(child_principal, '-') from pod_session_registrars where session_name = $1`, childID).Scan(&marks); err != nil || marks != "- -" {
		t.Fatalf("the binding of %s after the registration reads %q, %v; want no child marks", childID, marks, err)
	}
}

// TestAReleaseWaitsForAChildsTradeInFlightThenRefusesTheNext: pod P, registered for S with no
// key, opens a trade of its child C, which reads its parent registration. A release of S by its
// registrar then waits, read as a lock wait in pg_stat_activity, and does not commit while the
// trade is in flight. Once the trade claims C and commits, the release commits, and P's next child
// trade is refused: the trade holds its parent registration until it commits, so a release never
// lands between a trade's check of the parent and its mint.
func TestAReleaseWaitsForAChildsTradeInFlightThenRefusesTheNext(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	const p, parent = "pod-uid-p", "session-p"
	if _, err := s.RegisterPodSession(ctx, registrarA, registeredAccount, p, parent, "", 0); err != nil {
		t.Fatal(err)
	}
	_, claim := childTrade(t, s, p)
	released := make(chan error, 1)
	go func() {
		_, err := s.ReleasePodSessions(ctx, registrarA, []string{parent})
		released <- err
	}()
	for waiting := false; !waiting; {
		select {
		case err := <-released:
			t.Fatalf("the release of %s committed (%v) while %s's child trade under it was in flight; want it to wait for the trade", parent, err, p)
		case <-time.After(50 * time.Millisecond):
		}
		if err := pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity
			where datname = current_database() and wait_event_type = 'Lock')`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	claim()
	select {
	case err := <-released:
		if err != nil {
			t.Fatalf("the release of %s: %v", parent, err)
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("the release of %s did not commit within 30 s of the child trade's commit", parent)
	}
	next, err := s.BeginTX(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Rollback(next) }()
	if registrar, _, _, err := s.PodSessionChild(next, childPrincipal, p, childID); registrar != "" || err != nil {
		t.Fatalf("PodSessionChild for %s under %s after the release of %s = %q, %v; want no registrar: the parent is released", p, childID, parent, registrar, err)
	}
}
