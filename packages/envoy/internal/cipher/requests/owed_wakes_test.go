package requests

import (
	"crypto/ecdsa"
	"fmt"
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

// An adoption moves a box's requests to the enrollment that replaces it in one transaction, its
// requests past their deadline too, and the sweep takes no fence, so the sweep's expiry can wait
// on a request the adoption holds and then end it under the new enrollment. Its wake is for the
// session of the enrollment the request hangs off once the adoption commits, even though that
// enrollment did not exist when the expiry's statement began.
func TestAnExpiryThatWaitsOnAnAdoptionWakesTheAdoptingEnrollmentsSession(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	m, old, oldKey, _ := newFixture(t)
	m.Wakes = &wake.Wakes{Pool: m.Store.Pool, OnLane: true}
	m.PendingTTL = -time.Hour
	if _, err := m.Store.Pool.Exec(ctx, `update enrollments set session_id = 'ses-' || id where id = $1`, old); err != nil {
		t.Fatalf("name the enrollment's session: %v", err)
	}
	req, err := m.Create(ctx, fixturePrincipal(t, m, old), signRequest(t, m, oldKey, "names another session", "DEEL_API_KEY"), "ses-the-request-names")
	if err != nil || req.State != "pending" {
		t.Fatalf("Create = %+v, %v; want it pending", req, err)
	}

	adoption, err := m.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer adoption.Rollback(ctx)
	var adopter, adoptionPID string
	if err := adoption.QueryRow(ctx, `insert into enrollments (id, kind, runtime_id, operator, thumbprint, subject, launcher_credential_id, lease_expires_at, session_id)
		select gen_random_uuid(), kind, runtime_id || '-next', operator, gen_random_uuid()::text, subject, launcher_credential_id, now() + interval '1 hour', 'ses-of-the-adopter'
		from enrollments where id = $1
		returning id::text, pg_backend_pid()::text`, old).Scan(&adopter, &adoptionPID); err != nil {
		t.Fatalf("insert the adopting enrollment: %v", err)
	}
	if tag, err := adoption.Exec(ctx, `update requests set enrollment_id = $2 where enrollment_id = $1`, old, adopter); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("move the request to the adopting enrollment: %v (%d rows)", err, tag.RowsAffected())
	}

	expired := make(chan error, 1)
	go func() {
		n, err := m.ExpirePending(ctx, time.Now())
		if err == nil && n != 1 {
			err = fmt.Errorf("ExpirePending ended %d requests; want 1", n)
		}
		expired <- err
	}()
	testwait.UntilPolling(t, 20*time.Millisecond, "the expiry to wait on the request the adoption holds", func() (int, bool) {
		var waiting int
		if err := m.Store.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity where $1::int = any(pg_blocking_pids(pid))`, adoptionPID).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting > 0
	})
	if err := adoption.Commit(ctx); err != nil {
		t.Fatalf("commit the adoption: %v", err)
	}
	if err := testwait.Receive(t, "the expiry to end", expired); err != nil {
		t.Fatal(err)
	}

	rows, err := m.Store.Pool.Query(ctx, `select request_id::text, session_id from session_wakes`)
	if err != nil {
		t.Fatalf("read the owed wakes: %v", err)
	}
	owed, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Request, Session string }])
	if err != nil {
		t.Fatalf("read the owed wakes: %v", err)
	}
	if len(owed) != 1 || owed[0].Request != req.ID || owed[0].Session != "ses-of-the-adopter" {
		t.Fatalf("the expiry recorded %+v; want one wake of request %s for ses-of-the-adopter, the session of the enrollment the adoption moved it to", owed, req.ID)
	}
}
