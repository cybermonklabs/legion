package requests

import (
	"crypto/ecdsa"
	"maps"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/wake"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The end of a request and the wake its session is owed are one write: after the expiry alone, with
// nothing sent, each wake stands in session_wakes for the session of the enrollment that made the
// request, never the session_id the request itself names, which is not signed, on the path the
// broker's setting names, and a request that no session made owes none. Where the wake cannot be
// recorded, the request stays pending.
func TestAnExpiryRecordsTheWakeItsSessionIsOwed(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	m, named, namedKey, _ := newFixture(t)
	m.Wakes = &wake.Wakes{Pool: m.Store.Pool, OnLane: true}
	m.PendingTTL = -time.Hour
	enrolled, enrolledKey := newEnrollment(t, m.Store, "session", "box-enrolled-"+t.Name(), new(fixtureOperator), nil)
	nobody, nobodyKey := newEnrollment(t, m.Store, "session", "box-nobody-"+t.Name(), new(fixtureOperator), nil)
	if _, err := m.Store.Pool.Exec(ctx, `update enrollments set session_id = 'ses-' || id where id = any($1::uuid[])`, []string{named, enrolled}); err != nil {
		t.Fatalf("name the enrollments' sessions: %v", err)
	}
	want := map[string]string{}
	pending := func(enrollment, compact, session, owed string) string {
		t.Helper()
		req, err := m.Create(ctx, fixturePrincipal(t, m, enrollment), compact, session)
		if err != nil || req.State != "pending" {
			t.Fatalf("Create = %+v, %v; want it pending", req, err)
		}
		if owed != "" {
			want[req.ID] = owed
		}
		return req.ID
	}
	first := pending(named, signRequest(t, m, namedKey, "names its own session", "DEEL_API_KEY"), "ses-of-the-request", sessionOf(named))
	pending(enrolled, signRequest(t, m, enrolledKey, "names none", "DEEL_API_KEY"), "", sessionOf(enrolled))
	pending(nobody, signRequest(t, m, nobodyKey, "no session", "DEEL_API_KEY"), "", "")

	if _, err := m.Store.Pool.Exec(ctx, `alter table session_wakes add constraint none check (false)`); err != nil {
		t.Fatalf("have session_wakes refuse every row: %v", err)
	}
	if n, err := m.ExpirePending(ctx, time.Now()); err == nil {
		t.Fatalf("the expiry ended %d requests with no wake recorded; want its failure", n)
	}
	if got, err := m.Get(ctx, first); err != nil || got.State != "pending" {
		t.Fatalf("a request whose wake could not be recorded = %+v, %v; want it still pending", got, err)
	}
	if _, err := m.Store.Pool.Exec(ctx, `alter table session_wakes drop constraint none`); err != nil {
		t.Fatalf("have session_wakes take rows again: %v", err)
	}

	if n, err := m.ExpirePending(ctx, time.Now()); err != nil || n != 3 {
		t.Fatalf("ExpirePending = %d, %v; want all 3 expired", n, err)
	}
	rows, err := m.Store.Pool.Query(ctx, `select request_id::text, session_id, state, lane from session_wakes`)
	if err != nil {
		t.Fatalf("read the owed wakes: %v", err)
	}
	owed, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct {
		Request, Session, State string
		Lane                    bool
	}])
	if err != nil {
		t.Fatalf("read the owed wakes: %v", err)
	}
	if len(owed) != len(want) {
		t.Fatalf("the expiry recorded %+v; want one wake for each of %v", owed, want)
	}
	for _, row := range owed {
		if row.Session != want[row.Request] || row.State != "expired" || !row.Lane {
			t.Fatalf("the expiry recorded %+v; want an expired wake on the lane for each of %v", row, want)
		}
	}
}

// A person's sign-in on a machine is one enrollment that every session of that person there signs
// as, and it records no session: each request names its session, which Create checks and stores,
// and which the broker then holds as the request's session (storedRequestSession), as a cancel
// and the listings do. So the expiry of a sign-in's request wakes the session the request named.
// An enrollment that records a session wakes that session, whatever its request named, and a
// revoked enrollment wakes nobody, whatever its request named.
func TestAnExpiryWakesTheSessionASignInsRequestNamed(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	m, recorded, recordedKey, _ := newFixture(t)
	m.Wakes = &wake.Wakes{Pool: m.Store.Pool, OnLane: true}
	m.PendingTTL = -time.Hour
	signIn, signInKey := newEnrollment(t, m.Store, "session", "box-sign-in-"+t.Name(), new(fixtureOperator), nil)
	revoked, revokedKey := newEnrollment(t, m.Store, "session", "box-revoked-"+t.Name(), new(fixtureOperator), nil)
	if _, err := m.Store.Pool.Exec(ctx, `update enrollments set session_id = 'ses-' || id where id = any($1::uuid[])`, []string{recorded, revoked}); err != nil {
		t.Fatalf("name the enrollments' sessions: %v", err)
	}
	pending := func(enrollment string, key *ecdsa.PrivateKey, reason, session string) string {
		t.Helper()
		req, err := m.Create(ctx, fixturePrincipal(t, m, enrollment), signRequest(t, m, key, reason, "DEEL_API_KEY"), session)
		if err != nil || req.State != "pending" {
			t.Fatalf("Create = %+v, %v; want it pending", req, err)
		}
		return req.ID
	}
	signInsRequest := pending(signIn, signInKey, "a session signed in on the machine", "ses-signed-in-on-the-machine")
	recordedRequest := pending(recorded, recordedKey, "names another session", "ses-the-request-names")
	revokedRequest := pending(revoked, revokedKey, "names another session and is revoked", "ses-the-revoked-request-names")
	if _, err := m.Store.Pool.Exec(ctx, `update enrollments set revoked_at = now() where id = $1`, revoked); err != nil {
		t.Fatalf("revoke the enrollment: %v", err)
	}

	if n, err := m.ExpirePending(ctx, time.Now()); err != nil || n != 3 {
		t.Fatalf("ExpirePending = %d, %v; want all 3 expired", n, err)
	}
	rows, err := m.Store.Pool.Query(ctx, `select request_id::text, session_id from session_wakes`)
	if err != nil {
		t.Fatalf("read the owed wakes: %v", err)
	}
	owed, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Request, Session string }])
	if err != nil {
		t.Fatalf("read the owed wakes: %v", err)
	}
	want := map[string]string{signInsRequest: "ses-signed-in-on-the-machine", recordedRequest: sessionOf(recorded)}
	got := map[string]string{}
	for _, row := range owed {
		got[row.Request] = row.Session
	}
	if len(owed) != len(want) || !maps.Equal(got, want) {
		t.Fatalf("the expiry recorded %+v; want the sign-in's request %s to wake the session it named and the recorded enrollment's request %s to wake that enrollment's session: %v, and none for the revoked enrollment's request %s",
			owed, signInsRequest, recordedRequest, want, revokedRequest)
	}
}
