package requests

import (
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipher/wake"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The end of a request and the wake its session is owed are one write: after the expiry alone, with
// nothing sent, each wake stands in session_wakes for the request's session as the broker holds it
// (storedRequestSession), on the path the broker's setting names. That is the session the
// requesting enrollment records, whatever the request named; for an enrollment that records none,
// as a person's sign-in on a machine records none, the session the request named. A request that
// names none from an enrollment that records none owes no wake. A revoked enrollment's request
// owes none either, whatever it named, unless the enrollment ended dormant: a box whose lease
// lapsed leaves its pending request standing for its session, which is still owed the wake. Where
// the wake cannot be recorded, the request stays pending.
func TestAnExpiryRecordsTheWakeItsSessionIsOwed(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	m, named, namedKey, _ := newFixture(t)
	m.Wakes = &wake.Wakes{Pool: m.Store.Pool, OnLane: true}
	m.PendingTTL = -time.Hour
	enrolled, enrolledKey := newEnrollment(t, m.Store, "session", "box-enrolled-"+t.Name(), new(fixtureOperator), nil)
	nobody, nobodyKey := newEnrollment(t, m.Store, "session", "box-nobody-"+t.Name(), new(fixtureOperator), nil)
	signIn, signInKey := newEnrollment(t, m.Store, "session", "box-sign-in-"+t.Name(), new(fixtureOperator), nil)
	revoked, revokedKey := newEnrollment(t, m.Store, "session", "box-revoked-"+t.Name(), new(fixtureOperator), nil)
	dormant, dormantKey := newEnrollment(t, m.Store, "session", "box-dormant-"+t.Name(), new(fixtureOperator), nil)
	if _, err := m.Store.Pool.Exec(ctx, `update enrollments set session_id = 'ses-' || id where id = any($1::uuid[])`, []string{named, enrolled, revoked, dormant}); err != nil {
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
	pending(signIn, signRequest(t, m, signInKey, "a session signed in on the machine", "DEEL_API_KEY"), "ses-signed-in-on-the-machine", "ses-signed-in-on-the-machine")
	pending(revoked, signRequest(t, m, revokedKey, "names another session and is revoked", "DEEL_API_KEY"), "ses-the-revoked-request-names", "")
	if _, err := m.Store.Pool.Exec(ctx, `update enrollments set revoked_at = now() where id = $1`, revoked); err != nil {
		t.Fatalf("revoke the enrollment: %v", err)
	}
	pending(dormant, signRequest(t, m, dormantKey, "names another session and its box's lease lapsed", "DEEL_API_KEY"), "ses-the-dormant-request-names", sessionOf(dormant))
	endDormant(t, m, dormant)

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

	if n, err := m.ExpirePending(ctx, time.Now()); err != nil || n != 6 {
		t.Fatalf("ExpirePending = %d, %v; want all 6 expired", n, err)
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

// A session name stored before the broker held every writer to exchange.ReceiptSession can be a
// name Envoy's listener refuses as the target of the broker's receipt: one holding a '.', takeover,
// or a task subagent address. The expiry records no wake for it, on either of the broker's paths,
// and logs one WARN line for each such request instead, whether the name is the enrollment's or,
// for an enrollment that records none, the request's own. A session the listener takes still gets
// its wake, which shows the read below sees a recorded wake.
func TestAnExpiryRecordsNoWakeForAStoredSessionTheListenerRefuses(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	m, named, namedKey, _ := newFixture(t)
	capture := &logtest.Recorder{}
	m.Log = slog.New(capture)
	m.Wakes = &wake.Wakes{Pool: m.Store.Pool, OnLane: true}
	m.PendingTTL = -time.Hour
	if _, err := m.Store.Pool.Exec(ctx, `update enrollments set session_id = 'ses-' || id where id = $1`, named); err != nil {
		t.Fatalf("name the enrollment's session: %v", err)
	}
	woken, err := m.Create(ctx, fixturePrincipal(t, m, named), signRequest(t, m, namedKey, "its session takes a wake", "DEEL_API_KEY"), "")
	if err != nil || woken.State != "pending" {
		t.Fatalf("Create = %+v, %v; want it pending", woken, err)
	}
	unwakeable := map[string]string{}
	for _, session := range []string{"legacy.dotted", "takeover", "subagent~YQ~worker"} {
		enrollment, key := newEnrollment(t, m.Store, "session", "box-"+session+"-"+t.Name(), new(fixtureOperator), nil)
		if _, err := m.Store.Pool.Exec(ctx, `update enrollments set session_id = $1 where id = $2`, session, enrollment); err != nil {
			t.Fatalf("store the session %s: %v", session, err)
		}
		req, err := m.Create(ctx, fixturePrincipal(t, m, enrollment), signRequest(t, m, key, "its enrollment's session is "+session, "DEEL_API_KEY"), "")
		if err != nil || req.State != "pending" {
			t.Fatalf("Create under the session %s = %+v, %v; want it pending", session, req, err)
		}
		unwakeable[req.ID] = session
	}
	signIn, signInKey := newEnrollment(t, m.Store, "session", "box-sign-in-"+t.Name(), new(fixtureOperator), nil)
	own, err := m.Create(ctx, fixturePrincipal(t, m, signIn), signRequest(t, m, signInKey, "names its own session", "DEEL_API_KEY"), "ses-its-own")
	if err != nil || own.State != "pending" {
		t.Fatalf("Create naming its own session = %+v, %v; want it pending", own, err)
	}
	if _, err := m.Store.Pool.Exec(ctx, `update requests set session_id = 'request.dotted' where id = $1`, own.ID); err != nil {
		t.Fatalf("store the request's own session: %v", err)
	}
	unwakeable[own.ID] = "request.dotted"

	if n, err := m.ExpirePending(ctx, time.Now()); err != nil || n != 5 {
		t.Fatalf("ExpirePending = %d, %v; want all 5 expired", n, err)
	}
	rows, err := m.Store.Pool.Query(ctx, `select request_id::text, session_id from session_wakes`)
	if err != nil {
		t.Fatalf("read the owed wakes: %v", err)
	}
	owed, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Request, Session string }])
	if err != nil {
		t.Fatalf("read the owed wakes: %v", err)
	}
	if len(owed) != 1 || owed[0].Request != woken.ID || owed[0].Session != sessionOf(named) {
		t.Fatalf("the expiry recorded the wakes %+v; want the one of request %s for %s alone, and none for %v", owed, woken.ID, sessionOf(named), unwakeable)
	}
	logged := map[string]string{}
	for _, record := range capture.Records() {
		if record.Message != unwakeableSessionMessage {
			continue
		}
		attrs := map[string]string{}
		record.Attrs(func(a slog.Attr) bool {
			attrs[a.Key] = a.Value.String()
			return true
		})
		if record.Level != slog.LevelWarn {
			t.Errorf("the line %q for request %s is at %s, want WARN", record.Message, attrs["request"], record.Level)
		}
		if attrs["state"] != "expired" {
			t.Errorf("the line %q names the state %q, want expired", record.Message, attrs["state"])
		}
		if _, again := logged[attrs["request"]]; again {
			t.Errorf("the expiry logged the line %q for request %s more than once", record.Message, attrs["request"])
		}
		logged[attrs["request"]] = attrs["session"]
	}
	if !maps.Equal(logged, unwakeable) {
		t.Fatalf("the expiry logged no wake for the requests and sessions %v; want %v", logged, unwakeable)
	}
}

// A broker with no wake path, neither its own lane nor a listener, records no wake for any session
// (wake.Wakes.Recording), so a stored session name the listener refuses costs it no wake either, and
// it logs no line that says one was left out.
func TestABrokerThatRecordsNoWakesLogsNoWakeLeftOut(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	m, enrollment, key, _ := newFixture(t)
	capture := &logtest.Recorder{}
	m.Log = slog.New(capture)
	m.Wakes = &wake.Wakes{Pool: m.Store.Pool}
	m.PendingTTL = -time.Hour
	if _, err := m.Store.Pool.Exec(ctx, `update enrollments set session_id = 'legacy.dotted' where id = $1`, enrollment); err != nil {
		t.Fatalf("store the session: %v", err)
	}
	req, err := m.Create(ctx, fixturePrincipal(t, m, enrollment), signRequest(t, m, key, "its enrollment's session is legacy.dotted", "DEEL_API_KEY"), "")
	if err != nil || req.State != "pending" {
		t.Fatalf("Create = %+v, %v; want it pending", req, err)
	}
	if n, err := m.ExpirePending(ctx, time.Now()); err != nil || n != 1 {
		t.Fatalf("ExpirePending = %d, %v; want the request expired", n, err)
	}
	var owed int
	if err := m.Store.Pool.QueryRow(ctx, `select count(*) from session_wakes`).Scan(&owed); err != nil || owed != 0 {
		t.Fatalf("session_wakes holds %d rows (%v), want none", owed, err)
	}
	for _, record := range capture.Records() {
		if record.Message == unwakeableSessionMessage {
			t.Fatalf("a broker that records no wakes logged %q", record.Message)
		}
	}
}

// The sweep that sends the owed wakes is judged on what it sent: with the listener down, a tick that
// has no wake due writes no recovery, and the first tick whose wake the listener stored writes one.
func TestATickWithNoWakeDueIsNoRecovery(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	m, named, namedKey, _ := newFixture(t)
	var up atomic.Bool
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !up.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"event_id":"stored"}`))
	}))
	t.Cleanup(listener.Close)
	capture := &logtest.Recorder{}
	m.Log, m.PendingTTL = slog.New(capture), -time.Hour
	m.Wakes = &wake.Wakes{Pool: m.Store.Pool, Log: m.Log,
		Listener: &wake.Envoy{URL: listener.URL, Account: listenerToken{}, HTTP: listener.Client()}}
	if _, err := m.Create(ctx, fixturePrincipal(t, m, named), signRequest(t, m, namedKey, "outlives the listener", "DEEL_API_KEY"), "ses-of-the-request"); err != nil {
		t.Fatalf("Create: %v", err)
	}
	sweeper := sweeperOf(t, m)
	tick := func(name string, want ...string) {
		t.Helper()
		before := len(capture.Records())
		sweeper.Tick(ctx)
		if got := sweepLines(capture.Records()[before:]); !slices.Equal(got, want) {
			t.Fatalf("%s logged %q, want %q", name, got, want)
		}
	}
	due := func() {
		t.Helper()
		if tag, err := m.Store.Pool.Exec(ctx, `update session_wakes set send_after = recorded_at`); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("make the owed wake due: %v, %v", tag, err)
		}
	}

	tick("the tick whose wake the listener failed", "WARN "+sweeps[sweepOwedWakes].failed+" sweep="+sweeps[sweepOwedWakes].name)
	tick("a tick with no wake due")
	due()
	tick("the tick of a second failed send")
	up.Store(true)
	tick("a tick with no wake due, the listener back")
	due()
	tick("the tick whose wake the listener stored", "INFO "+SweepRecoveredMessage+" sweep="+sweeps[sweepOwedWakes].name)
}

// An adoption moves a box's requests to the enrollment that replaces it in one transaction, its
// requests past their deadline too, and the sweep takes no fence, so the sweep's expiry can wait
// on a request the adoption holds and then end it under the new enrollment. Its wake is for the
// session of the enrollment the request hangs off once the adoption commits, even though that
// enrollment did not exist when the expiry's statement began. The expiry runs on a pool whose
// transactions begin at REPEATABLE READ unless they name a level
// (storetest.RepeatableReadByDefault), since ExpirePending names READ COMMITTED: on that pool an
// expiry that read the session in its own statement finds none, and one at the pool's default
// fails with SQLSTATE 40001. The adoption rolls back in a defer, not a cleanup, so a failed run
// ends it before the cleanups close the REPEATABLE READ pool, whose close waits for the expiry,
// which waits for the adoption; and the cleanup that puts the server's pool back waits for the
// expiry to return first, since the expiry reads the pool that cleanup writes. The wake is
// recorded at the time the expiry was given, however long it waited.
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

	serverDefault := m.Store.Pool
	adoption, err := serverDefault.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer adoption.Rollback(ctx)
	var adopter string
	if err := adoption.QueryRow(ctx, `insert into enrollments (id, kind, runtime_id, operator, thumbprint, subject, launcher_credential_id, lease_expires_at, session_id)
		select gen_random_uuid(), kind, runtime_id || '-next', operator, gen_random_uuid()::text, subject, launcher_credential_id, now() + interval '1 hour', 'ses-of-the-adopter'
		from enrollments where id = $1
		returning id::text`, old).Scan(&adopter); err != nil {
		t.Fatalf("insert the adopting enrollment: %v", err)
	}
	if tag, err := adoption.Exec(ctx, `update requests set enrollment_id = $2 where enrollment_id = $1`, old, adopter); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("move the request to the adopting enrollment: %v (%d rows)", err, tag.RowsAffected())
	}

	m.Store.Pool = storetest.RepeatableReadByDefault(t, m.Store)
	expiredAt := time.Now().Add(-time.Minute).Truncate(time.Microsecond)
	expired := make(chan error, 1)
	returned := make(chan struct{})
	t.Cleanup(func() {
		<-returned
		m.Store.Pool = serverDefault
	})
	go func() {
		defer close(returned)
		n, err := m.ExpirePending(ctx, expiredAt)
		if err == nil && n != 1 {
			err = fmt.Errorf("ExpirePending ended %d requests; want 1", n)
		}
		expired <- err
	}()
	storetest.AwaitLockWaiters(t, serverDefault, adoption, 1)
	if err := adoption.Commit(ctx); err != nil {
		t.Fatalf("commit the adoption: %v", err)
	}
	if err := testwait.Receive(t, "the expiry to end", expired); err != nil {
		t.Fatal(err)
	}

	rows, err := serverDefault.Query(ctx, `select request_id::text, session_id, recorded_at from session_wakes`)
	if err != nil {
		t.Fatalf("read the owed wakes: %v", err)
	}
	owed, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct {
		Request, Session string
		Recorded         time.Time
	}])
	if err != nil {
		t.Fatalf("read the owed wakes: %v", err)
	}
	if len(owed) != 1 || owed[0].Request != req.ID || owed[0].Session != "ses-of-the-adopter" {
		t.Fatalf("the expiry recorded %+v; want one wake of request %s for ses-of-the-adopter, the session of the enrollment the adoption moved it to", owed, req.ID)
	}
	if !owed[0].Recorded.Equal(expiredAt) {
		t.Fatalf("the wake was recorded at %s; want %s, when the request expired", owed[0].Recorded, expiredAt)
	}
}
