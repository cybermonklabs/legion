package requests

import (
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/enroll"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/wake"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

type wakeCall struct {
	sessionID, requestID, state string
}

func sessionOf(enrollmentID string) string { return "ses-" + enrollmentID }

type listenerToken struct{}

func (listenerToken) Read() (string, error) { return "listener-token", nil }

func (listenerToken) Forget() {}

func wakesOf(t *testing.T, m *Machine) func() []wakeCall {
	t.Helper()
	if _, err := m.Store.Pool.Exec(t.Context(), `update enrollments set session_id = 'ses-' || id where session_id is null`); err != nil {
		t.Fatalf("name the enrollments' sessions: %v", err)
	}
	var mu sync.Mutex
	var sent []wakeCall
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body listenerwire.SendRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Payload == nil {
			t.Errorf("the listener was sent a body it cannot read: %+v, %v", body, err)
			return
		}
		var payload struct {
			RequestID string `json:"request_id"`
			State     string `json:"state"`
		}
		if err := json.Unmarshal([]byte(*body.Payload), &payload); err != nil {
			t.Errorf("the wake's payload %s: %v", *body.Payload, err)
		}
		mu.Lock()
		defer mu.Unlock()
		sent = append(sent, wakeCall{body.TargetSession, payload.RequestID, payload.State})
		_, _ = w.Write([]byte(`{"event_id":"stored"}`))
	}))
	t.Cleanup(listener.Close)
	m.Wakes = &wake.Wakes{Pool: m.Store.Pool, Log: slog.New(slog.DiscardHandler),
		Listener: &wake.Envoy{URL: listener.URL, Account: listenerToken{}, HTTP: listener.Client()}}
	return func() []wakeCall {
		mu.Lock()
		defer mu.Unlock()
		read := sent
		sent = nil
		return read
	}
}

// TestSweeperTickExpiresPendingRequestsAndMachineLogins exercises one Tick's whole contract: an
// overdue pending agent_secret request is expired and its owner woken exactly once, a request
// still inside its deadline is left alone and never woken, an overdue pending machine login
// gets its own 'expired' event, and spent OAuth state is deleted (oauthstore's own tests pin
// which rows count as spent).
// If this test fails because it is brittle, delete it.
func TestSweeperTickExpiresPendingRequestsAndMachineLogins(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newFixture(t)
	ctx := context.Background()

	m.PendingTTL = -time.Hour
	overdue, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "need it", "DEEL_API_KEY"), "")
	if err != nil || overdue.State != "pending" {
		t.Fatalf("Create(overdue) = %+v, %v, want state pending", overdue, err)
	}

	enr2, key2 := newEnrollment(t, m.Store, "session", "box-b-"+t.Name(), new(fixtureOperator), nil)
	overdue2, err := m.Create(ctx, fixturePrincipal(t, m, enr2), signRequest(t, m, key2, "need it too", "DEEL_API_KEY"), "")
	if err != nil || overdue2.State != "pending" {
		t.Fatalf("Create(overdue2) = %+v, %v, want state pending", overdue2, err)
	}

	enr3, key3 := newEnrollment(t, m.Store, "session", "box-c-"+t.Name(), new(fixtureOperator), nil)
	m.PendingTTL = time.Hour
	fresh, err := m.Create(ctx, fixturePrincipal(t, m, enr3), signRequest(t, m, key3, "not yet", "DEEL_API_KEY"), "")
	if err != nil || fresh.State != "pending" {
		t.Fatalf("Create(fresh) = %+v, %v, want state pending", fresh, err)
	}

	loginRecordID := "login-" + t.Name()
	if _, err := m.Store.Pool.Exec(ctx, `insert into credential_requests (id, body, kind, approver, expires_at) values ($1,'body','launcher_credential',$2,$3)`,
		loginRecordID, fixtureOperator, time.Now().Add(-time.Hour)); err != nil {
		t.Fatalf("insert overdue machine login: %v", err)
	}
	if _, err := m.Store.Pool.Exec(ctx, `insert into oauth_device_codes (signature, user_code_signature, request, expires_at)
		values ($1, $1, '{}', now() - interval '2 hours')`, "device-"+t.Name()); err != nil {
		t.Fatalf("insert a spent device code: %v", err)
	}

	woken := wakesOf(t, m)
	sweeper := &Sweeper{
		Enrollments:   enrollments(t, m.Store),
		Machine:       m,
		MachineLogins: machineLogins(t, m),
		OAuth:         oauthstore.New(m.Store.Pool),
	}

	sweeper.Tick(ctx)

	got, err := m.Get(ctx, overdue.ID)
	if err != nil || got.State != "expired" {
		t.Fatalf("overdue request state = %+v, %v, want expired", got, err)
	}
	got2, err := m.Get(ctx, overdue2.ID)
	if err != nil || got2.State != "expired" {
		t.Fatalf("overdue2 request state = %+v, %v, want expired", got2, err)
	}
	gotFresh, err := m.Get(ctx, fresh.ID)
	if err != nil || gotFresh.State != "pending" {
		t.Fatalf("fresh request state = %+v, %v, want still pending", gotFresh, err)
	}

	calls := woken()
	if len(calls) != 2 {
		t.Fatalf("woken = %+v, want exactly 2 calls (one per request that left pending)", calls)
	}
	wantSessions := map[string]string{overdue.ID: sessionOf(enr), overdue2.ID: sessionOf(enr2)}
	for _, w := range calls {
		if w.state != "expired" {
			t.Fatalf("wake state = %q, want expired", w.state)
		}
		wantSession, ok := wantSessions[w.requestID]
		if !ok {
			t.Fatalf("woken for unexpected request %q", w.requestID)
		}
		if w.sessionID != wantSession {
			t.Fatalf("wake for request %q went to session %q, want %q", w.requestID, w.sessionID, wantSession)
		}
		delete(wantSessions, w.requestID)
	}

	var loginEvent string
	if err := m.Store.Pool.QueryRow(ctx, `select event from credential_request_events where record_id=$1`, loginRecordID).Scan(&loginEvent); err != nil {
		t.Fatalf("read machine login expiry event: %v", err)
	}
	if loginEvent != "expired" {
		t.Fatalf("machine login event = %q, want expired", loginEvent)
	}
	var devices int
	if err := m.Store.Pool.QueryRow(ctx, `select count(*) from oauth_device_codes where signature=$1`, "device-"+t.Name()).Scan(&devices); err != nil || devices != 0 {
		t.Fatalf("spent device codes after the tick = %d (%v), want 0", devices, err)
	}
}

// TestSweeperTickDeletesExpiredBrowserSessions pins that one Tick deletes a browser session whose
// expiry has passed and keeps a live one signed in.
// If this test fails because it is brittle, delete it.
func TestSweeperTickDeletesExpiredBrowserSessions(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newFixture(t)
	ctx := context.Background()
	expired, live := sha256.Sum256([]byte("expired "+t.Name())), sha256.Sum256([]byte("live "+t.Name()))
	account := store.IssuerSubject{Issuer: "https://accounts.google.com", Subject: "sub-ada@example.com"}
	for _, s := range []store.BrowserSignIn{
		{Hash: expired, Login: "ada@example.com", Account: account, Expires: time.Now().Add(-time.Minute)},
		{Hash: live, Login: "ada@example.com", Account: account, Expires: time.Now().Add(time.Hour)},
	} {
		if err := m.Store.CreateBrowserSession(ctx, s); err != nil {
			t.Fatalf("create the session expiring at %v: %v", s.Expires, err)
		}
	}

	sweeper := &Sweeper{Enrollments: enrollments(t, m.Store), Machine: m, MachineLogins: machineLogins(t, m), OAuth: oauthstore.New(m.Store.Pool)}
	sweeper.Tick(ctx)

	rowOf := func(hash [sha256.Size]byte) bool {
		t.Helper()
		var present bool
		if err := m.Store.Pool.QueryRow(ctx, `select exists (select 1 from browser_sessions where secret_hash = $1)`, hash[:]).Scan(&present); err != nil {
			t.Fatalf("read browser_sessions: %v", err)
		}
		return present
	}
	if rowOf(expired) {
		t.Fatal("the expired browser session's row is still there after the tick")
	}
	if !rowOf(live) {
		t.Fatal("the tick deleted the live browser session")
	}
	if login, err := m.Store.BrowserSession(ctx, live, time.Now()); err != nil || login != "ada@example.com" {
		t.Fatalf("the live session after the tick = %q, %v; want ada@example.com", login, err)
	}
}

// TestSweeperDeletesOnlyExpiredGoogleAccountTokens: the sweep deletes each expired record, a
// released token's and a reservation still pending alike, and keeps each live one of both kinds.
func TestSweeperDeletesOnlyExpiredGoogleAccountTokens(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newFixture(t)
	if _, err := m.Store.Pool.Exec(t.Context(), `insert into google_account_live_tokens (account, grant_id, reservation_id, released, expires_at)
		values ('expired@example-project.iam.gserviceaccount.com', gen_random_uuid(), gen_random_uuid(), true, clock_timestamp() - interval '1 minute'),
		       ('expired-pending@example-project.iam.gserviceaccount.com', gen_random_uuid(), gen_random_uuid(), false, clock_timestamp() - interval '1 second'),
		       ('live@example-project.iam.gserviceaccount.com', gen_random_uuid(), gen_random_uuid(), true, clock_timestamp() + interval '1 hour'),
		       ('live-pending@example-project.iam.gserviceaccount.com', gen_random_uuid(), gen_random_uuid(), false, clock_timestamp() + interval '1 minute')`); err != nil {
		t.Fatal(err)
	}
	sweeper := &Sweeper{Enrollments: enrollments(t, m.Store), Machine: m, MachineLogins: machineLogins(t, m), OAuth: oauthstore.New(m.Store.Pool)}
	sweeper.Tick(t.Context())
	var accounts []string
	if err := m.Store.Pool.QueryRow(t.Context(), `select array_agg(account) from google_account_live_tokens`).Scan(&accounts); err != nil {
		t.Fatal(err)
	}
	slices.Sort(accounts)
	if want := []string{"live-pending@example-project.iam.gserviceaccount.com", "live@example-project.iam.gserviceaccount.com"}; !slices.Equal(accounts, want) {
		t.Fatalf("accounts after sweep = %v; want only the live ones, %v", accounts, want)
	}
}

// TestSweeperDeletesOrdinaryGradeObservationsNoReaderCanUse: a Tick deletes an expired observation
// of a retired admission and keeps the same admission's ticket that has not expired.
// store.Store.SweepOrdinaryGradeObservations holds the whole rule, and its own test checks it.
func TestSweeperDeletesOrdinaryGradeObservationsNoReaderCanUse(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newFixture(t)
	ctx := t.Context()
	run := "0123456789abcdef0123456789abcdef"
	if _, err := m.Store.Pool.Exec(ctx, `insert into ordinary_grade_install_bindings
		(run_uuid, experiment_id, mlflow_experiment_id, repository, repository_id, ref)
		values ($1, 'example-run', 1, 'example/experiment', 1, 'refs/heads/main')`, run); err != nil {
		t.Fatal(err)
	}
	var admission string
	if err := m.Store.Pool.QueryRow(ctx, `insert into ordinary_grade_installs
		(run_uuid, operation_id, mode, repository_id, event_id, pushed_at, actor, install, installation_id,
		protected_workflow, protected_workflow_ref, event_type)
		values ($1, 'example-operation', 'pod_migration', 1, 1, clock_timestamp() - interval '1 hour', '{}', '{}', 1,
		'example/grader/.github/workflows/grade.yml', 'refs/tags/reviewed', 'push')
		returning admission_id`, run).Scan(&admission); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Store.Pool.Exec(ctx, `insert into ordinary_grade_install_retirements (admission_id) values ($1)`, admission); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Store.Pool.Exec(ctx, `insert into ordinary_grade_observations (observation_id, admission_id, scope, envelope, expires_at)
		values ('expired', $1, '{}'::bytea, '{}'::bytea, clock_timestamp() - interval '1 minute'),
		       ('live', $1, '{}'::bytea, '{}'::bytea, clock_timestamp() + interval '1 hour')`, admission); err != nil {
		t.Fatal(err)
	}
	sweeper := &Sweeper{Enrollments: enrollments(t, m.Store), Machine: m, MachineLogins: machineLogins(t, m), OAuth: oauthstore.New(m.Store.Pool)}
	sweeper.Tick(ctx)
	var observations []string
	if err := m.Store.Pool.QueryRow(ctx, `select array_agg(observation_id) from ordinary_grade_observations`).Scan(&observations); err != nil {
		t.Fatal(err)
	}
	if want := []string{"live"}; !slices.Equal(observations, want) {
		t.Fatalf("observations after the sweep = %v; want only the live one, %v", observations, want)
	}
}

// sweepsOfATick is how many sweeps one Tick runs, each with a failure line of its own: the count
// TestSweeperLogsEachSweepsFailureOnceUntilItSucceedsAgain drives and fails under, held apart from
// the table in sweeper.go, so a sweep dropped from that table fails the test rather than
// shrinking it.
const sweepsOfATick = 11

// sweepLines renders the sweeps' own lines among records, each sweep's failure line and
// SweepRecoveredMessage, as "LEVEL message sweep=<name>", leaving out a failure's error, whose
// text is the pool's.
func sweepLines(records []slog.Record) []string {
	ours := map[string]bool{SweepRecoveredMessage: true}
	for _, sw := range sweeps {
		ours[sw.failed] = true
	}
	var lines []string
	for _, r := range records {
		if !ours[r.Message] {
			continue
		}
		line := r.Level.String() + " " + r.Message
		r.Attrs(func(a slog.Attr) bool {
			if a.Key == "sweep" {
				line += " sweep=" + a.Value.String()
			}
			return true
		})
		lines = append(lines, line)
	}
	return lines
}

// TestSweeperLogsEachSweepsFailureOnceUntilItSucceedsAgain holds Tick to a change of state, not a
// beat: over a store that fails every sweep, the first Tick writes each sweep's failure line once
// and a second Tick writes none of them again; once the store answers, the next Tick writes
// SweepRecoveredMessage once for each sweep, and the Tick after it writes nothing. The store that
// fails is a pool on the fixture's own database, closed before it runs a statement, so each sweep
// fails at its first statement as against a database that stopped answering; the store that
// answers is the fixture's own, set on the same Sweeper, which is what holds each sweep's state.
// If this test fails because it is brittle, delete it.
func TestSweeperLogsEachSweepsFailureOnceUntilItSucceedsAgain(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newFixture(t)
	ctx := context.Background()
	closed, err := pgxpool.NewWithConfig(ctx, m.Store.Pool.Config())
	if err != nil {
		t.Fatalf("open the pool the failing store closes: %v", err)
	}
	closed.Close()
	down := &store.Store{Pool: closed}
	capture := &logtest.Recorder{}
	m.Wakes = &wake.Wakes{Pool: m.Store.Pool}
	sweeper := &Sweeper{Enrollments: enrollments(t, down), Machine: &Machine{Store: down, Wakes: &wake.Wakes{Pool: closed}}, MachineLogins: machineLogins(t, &Machine{Store: down}), OAuth: oauthstore.New(closed), Interval: time.Hour, Log: slog.New(capture)}

	var failed, recovered []string
	for _, sw := range sweeps {
		failed = append(failed, "WARN "+sw.failed+" sweep="+sw.name)
		recovered = append(recovered, "INFO "+SweepRecoveredMessage+" sweep="+sw.name)
	}
	tick := func(name string, want []string) int {
		t.Helper()
		before := len(capture.Records())
		sweeper.Tick(ctx)
		got := sweepLines(capture.Records()[before:])
		if !slices.Equal(got, want) {
			t.Fatalf("%s logged %q, want %q", name, got, want)
		}
		return len(got)
	}

	if driven := tick("the first tick over a store that fails", failed); driven < sweepsOfATick {
		t.Fatalf("the first tick over a store that fails drove the failure lines of %d sweeps, want all %d", driven, sweepsOfATick)
	}
	tick("a second tick over the store that fails", nil)
	sweeper.Enrollments, sweeper.Machine = enrollments(t, m.Store), m
	sweeper.MachineLogins, sweeper.OAuth = machineLogins(t, m), oauthstore.New(m.Store.Pool)
	tick("the first tick once the store answers", recovered)
	tick("a second tick over the store that answers", nil)
}

// TestSweeperEndsLapsedEnrollments pins that one Tick ends an enrollment whose lease has lapsed,
// as a launcher's revoke ends one: its live grant is revoked, its pending request is cancelled and
// its record closed, so the approver's pending list (GET /v1/pending) stops offering it. That
// request is past its own deadline too, and is still cancelled rather than expired, with no wake:
// Tick ends lapsed enrollments before it expires requests. An enrollment still within its lease
// keeps its grant and its pending request, and a second Tick changes nothing.
func TestSweeperEndsLapsedEnrollments(t *testing.T) {
	t.Parallel()
	m, gone, goneKey, approver := newFixture(t)
	ctx := context.Background()
	live, liveKey := newEnrollment(t, m.Store, "session", "box-live-"+t.Name(), new(fixtureOperator), nil)

	type session struct{ grantID, pendingID, recordID string }
	open := func(enr string, key *ecdsa.PrivateKey) session {
		t.Helper()
		granted, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "automatic", "AUTO_TOKEN"), "")
		if err != nil || granted.GrantID == nil {
			t.Fatalf("Create(AUTO_TOKEN) = %+v, %v, want a grant", granted, err)
		}
		pending, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "needs approval", "DEEL_API_KEY"), "")
		if err != nil || pending.State != "pending" || pending.RecordID == nil {
			t.Fatalf("Create(DEEL_API_KEY) = %+v, %v, want pending with a record", pending, err)
		}
		return session{grantID: *granted.GrantID, pendingID: pending.ID, recordID: *pending.RecordID}
	}
	goneSession, liveSession := open(gone, goneKey), open(live, liveKey)
	if _, err := m.Store.Pool.Exec(ctx, `update enrollments set lease_expires_at = now() - interval '1 second' where id=$1`, gone); err != nil {
		t.Fatalf("lapse the lease: %v", err)
	}
	if _, err := m.Store.Pool.Exec(ctx, `update requests set pending_expires_at = now() - interval '1 second' where id=$1`, goneSession.pendingID); err != nil {
		t.Fatalf("pass the lapsed session's request deadline: %v", err)
	}

	woken := wakesOf(t, m)
	sweeper := &Sweeper{Enrollments: enrollments(t, m.Store), Machine: m, MachineLogins: machineLogins(t, m), OAuth: oauthstore.New(m.Store.Pool)}
	sweeper.Tick(ctx)
	if calls := woken(); len(calls) != 0 {
		t.Fatalf("Tick woke %+v; a request its ended enrollment cancelled wakes no one", calls)
	}

	var revoked bool
	var expiredAudits int
	if err := m.Store.Pool.QueryRow(ctx, `select revoked_at is not null,
		(select count(*) from audit where kind='enrollment.expired' and enrollment_id=$1 and actor='broker')
		from enrollments where id=$1`, gone).Scan(&revoked, &expiredAudits); err != nil {
		t.Fatalf("read the lapsed enrollment: %v", err)
	}
	if !revoked || expiredAudits != 1 {
		t.Fatalf("lapsed enrollment: revoked=%v, enrollment.expired audit rows=%d; want revoked with one", revoked, expiredAudits)
	}
	grantLive := func(id string) bool {
		t.Helper()
		var live bool
		if err := m.Store.Pool.QueryRow(ctx, `select revoked_at is null from grants where id=$1`, id).Scan(&live); err != nil {
			t.Fatalf("read grant %s: %v", id, err)
		}
		return live
	}
	if grantLive(goneSession.grantID) {
		t.Fatal("the lapsed enrollment's grant is still live")
	}
	if got, err := m.Get(ctx, goneSession.pendingID); err != nil || got.State != "cancelled" || got.DecidedBy == nil || *got.DecidedBy != "broker" {
		t.Fatalf("the lapsed enrollment's pending request = %+v, %v; want cancelled by broker", got, err)
	}
	if !grantLive(liveSession.grantID) {
		t.Fatal("the live enrollment's grant was revoked")
	}
	if got, err := m.Get(ctx, liveSession.pendingID); err != nil || got.State != "pending" {
		t.Fatalf("the live enrollment's pending request = %+v, %v; want still pending", got, err)
	}
	pendingList, err := m.PendingForApprover(ctx, approver, PendingStates{})
	if err != nil || len(pendingList) != 1 || pendingList[0].RecordID != liveSession.recordID {
		t.Fatalf("PendingForApprover = %+v, %v; want only the live enrollment's record %s", pendingList, err, liveSession.recordID)
	}

	snapshot := func() [4]int {
		t.Helper()
		var s [4]int
		if err := m.Store.Pool.QueryRow(ctx, `select (select count(*) from audit), (select count(*) from credential_request_events),
			(select count(*) from grants where revoked_at is null), (select count(*) from enrollments where revoked_at is null)`).
			Scan(&s[0], &s[1], &s[2], &s[3]); err != nil {
			t.Fatalf("snapshot: %v", err)
		}
		return s
	}
	before := snapshot()
	sweeper.Tick(ctx)
	if after := snapshot(); after != before {
		t.Fatalf("a second Tick changed audit/events/live grants/live enrollments from %v to %v", before, after)
	}
}

// endedState reads what an enrollment holds: whether it has ended, its pending requests, and its
// live grants.
func endedState(t *testing.T, m *Machine, enrollmentID string) (ended bool, pending, liveGrants int) {
	t.Helper()
	if err := m.Store.Pool.QueryRow(context.Background(), `select revoked_at is not null,
		(select count(*) from requests where enrollment_id=$1 and state='pending'),
		(select count(*) from grants where enrollment_id=$1 and revoked_at is null)
		from enrollments where id=$1`, enrollmentID).Scan(&ended, &pending, &liveGrants); err != nil {
		t.Fatalf("read enrollment %s: %v", enrollmentID, err)
	}
	return ended, pending, liveGrants
}

// TestCreateWritesNothingOnAnEnrollmentTheSweepEnded is a request racing the lapse sweep, one step
// at a time: Create reads the enrollment live, its lease then lapses and a Tick ends it, and only
// then does Create write. Create refuses as not live (pgx.ErrNoRows), for a request that needs
// approval and for an automatic grant alike, and the ended enrollment holds no pending request
// and no live grant.
func TestCreateWritesNothingOnAnEnrollmentTheSweepEnded(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"DEEL_API_KEY", "AUTO_TOKEN"} {
		t.Run(name, func(t *testing.T) {
			m, enr, key, _ := newFixture(t)
			ctx := context.Background()
			sweeper := &Sweeper{Enrollments: enrollments(t, m.Store), Machine: m, MachineLogins: machineLogins(t, m), OAuth: oauthstore.New(m.Store.Pool)}
			replay := m.Replay
			m.Replay = func(ctx context.Context, jti string, expires time.Time) (bool, error) {
				if _, err := m.Store.Pool.Exec(ctx, `update enrollments set lease_expires_at = now() - interval '1 second' where id=$1`, enr); err != nil {
					return false, err
				}
				sweeper.Tick(ctx)
				return replay(ctx, jti, expires)
			}
			req, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "racing the sweep", name), "")
			if !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("Create after the sweep ended its enrollment = %+v, %v; want pgx.ErrNoRows", req, err)
			}
			if ended, pending, liveGrants := endedState(t, m, enr); !ended || pending != 0 || liveGrants != 0 {
				t.Fatalf("enrollment ended=%v with %d pending requests and %d live grants; want ended with none", ended, pending, liveGrants)
			}
		})
	}
}

// TestCreateWaitsOutTheSweepItRaces is the same race with the two transactions overlapping:
// Create's write transaction begins while the lease is still ahead, the lease lapses, the sweep
// locks the enrollment and is held part-way through ending it, and Create's write reaches the
// enrollment while the sweep holds it. Create waits for the sweep and, once the sweep commits,
// refuses as not live rather than committing a pending request on the enrollment the sweep ended.
func TestCreateWaitsOutTheSweepItRaces(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newFixture(t)
	ctx := context.Background()
	granted, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "a grant the sweep revokes", "AUTO_TOKEN"), "")
	if err != nil || granted.GrantID == nil {
		t.Fatalf("Create(AUTO_TOKEN) = %+v, %v, want a grant", granted, err)
	}
	connect := func() *pgx.Conn {
		t.Helper()
		conn, err := pgx.ConnectConfig(ctx, m.Store.Pool.Config().ConnConfig)
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(func() { conn.Close(context.Background()) })
		return conn
	}
	watch := connect()

	advisory := connect()
	holdAdvisory, err := advisory.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if err := lockPendingNames(ctx, holdAdvisory, enr, []string{"DEEL_API_KEY"}); err != nil {
		t.Fatalf("hold the advisory locks: %v", err)
	}
	signed := signRequest(t, m, key, "racing the sweep", "DEEL_API_KEY")
	createDone := make(chan struct{})
	var created Request
	var createErr error
	go func() {
		defer close(createDone)
		created, createErr = m.Create(ctx, fixturePrincipal(t, m, enr), signed, "")
	}()
	createPID := storetest.AwaitLockWaiters(t, watch, holdAdvisory, 1)[0]

	if tag, err := watch.Exec(ctx, `update enrollments set lease_expires_at = started + (clock_timestamp() - started) / 2
		from (select xact_start as started from pg_stat_activity where pid = $2) create_tx where id = $1`, enr, int32(createPID)); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("lapse the lease between Create's transaction and the sweep's = %v, %v; want one enrollment updated", tag, err)
	}
	grantHolder := connect()
	holdGrant, err := grantHolder.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if _, err := holdGrant.Exec(ctx, `select 1 from grants where id=$1 for update`, *granted.GrantID); err != nil {
		t.Fatalf("hold the grant row: %v", err)
	}
	sweepDone := make(chan struct{})
	var ended []enroll.LapsedEnrollment
	var sweepErr error
	sweep := enrollments(t, m.Store)
	go func() {
		defer close(sweepDone)
		ended, sweepErr = sweep.EndLapsed(ctx)
	}()
	sweepPID := storetest.AwaitLockWaiters(t, watch, holdGrant, 1)[0]

	if err := holdAdvisory.Rollback(ctx); err != nil {
		t.Fatalf("release the advisory lock: %v", err)
	}
	if waiting := storetest.AwaitLockWaiters(t, watch, holdGrant, 2); len(waiting) != 2 || !slices.Contains(waiting, sweepPID) || !slices.Contains(waiting, createPID) {
		t.Fatalf("backends %v wait behind the grant row; want the sweep's %d and, behind it, Create's %d", waiting, sweepPID, createPID)
	}
	if err := holdGrant.Rollback(ctx); err != nil {
		t.Fatalf("release the grant row: %v", err)
	}
	testwait.Receive(t, "the sweep to return once the grant row is let go", sweepDone)
	testwait.Receive(t, "Create to return behind the sweep", createDone)

	if sweepErr != nil || len(ended) != 1 || ended[0].ID != enr {
		t.Fatalf("EndLapsed = %+v, %v; want it to end %s", ended, sweepErr, enr)
	}
	if !errors.Is(createErr, pgx.ErrNoRows) {
		t.Fatalf("Create racing the sweep = %+v, %v; want pgx.ErrNoRows", created, createErr)
	}
	if gone, pending, liveGrants := endedState(t, m, enr); !gone || pending != 0 || liveGrants != 0 {
		t.Fatalf("enrollment ended=%v with %d pending requests and %d live grants; want ended with none", gone, pending, liveGrants)
	}
}

// TestSweeperRetiresIssuerKeysApartFromSpentOAuthState verifies that Sweeper.Tick retires unused
// issuer keys in its own step beside spent OAuth state: a failure deleting spent tokens does not
// skip issuer-key retirement, and a failure retiring keys does not skip deleting spent tokens.
func TestSweeperRetiresIssuerKeysApartFromSpentOAuthState(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newFixture(t)
	ctx := context.Background()
	oauthStore := oauthstore.New(m.Store.Pool)
	if _, err := oauthStore.Secret(ctx); err != nil {
		t.Fatalf("Secret: %v", err)
	}
	stageAndActivate := func() string {
		t.Helper()
		id, err := oauthStore.AddIssuerKey(ctx)
		if err != nil {
			t.Fatalf("AddIssuerKey: %v", err)
		}
		if _, err := m.Store.Pool.Exec(ctx, `update oauth_issuer_keys set eligible_at = clock_timestamp() where id = $1`, id); err != nil {
			t.Fatalf("make key eligible: %v", err)
		}
		if err := oauthStore.ActivateIssuerKey(ctx, id); err != nil {
			t.Fatalf("ActivateIssuerKey: %v", err)
		}
		return id
	}
	keyState := func(id string) string {
		t.Helper()
		var state string
		if err := m.Store.Pool.QueryRow(ctx, `select state from oauth_issuer_keys where id = $1`, id).Scan(&state); err != nil {
			t.Fatalf("read key %s state: %v", id, err)
		}
		return state
	}
	if _, err := m.Store.Pool.Exec(ctx, `create function test_fail_sweep() returns trigger language plpgsql as $$ begin raise exception 'injected sweep failure'; end $$`); err != nil {
		t.Fatalf("create trigger function: %v", err)
	}

	capture := &logtest.Recorder{}
	sweeper := &Sweeper{
		Enrollments:   enrollments(t, m.Store),
		Machine:       m,
		MachineLogins: machineLogins(t, m),
		OAuth:         oauthStore,
		Interval:      time.Hour,
		Log:           slog.New(capture),
	}

	secondKey := stageAndActivate()
	if _, err := m.Store.Pool.Exec(ctx, `insert into oauth_dpop_proofs (jti, htu, expires_at) values ('expired-jti', 'https://broker.example/token', now() - interval '1 second')`); err != nil {
		t.Fatalf("seed expired DPoP proof: %v", err)
	}
	if _, err := m.Store.Pool.Exec(ctx, `create trigger fail_dpop_delete before delete on oauth_dpop_proofs for each row execute function test_fail_sweep()`); err != nil {
		t.Fatalf("install dpop delete trigger: %v", err)
	}
	before := len(capture.Records())
	sweeper.Tick(ctx)
	lines := sweepLines(capture.Records()[before:])
	if want := []string{"WARN " + sweeps[sweepSpentOAuthState].failed + " sweep=" + sweeps[sweepSpentOAuthState].name}; !slices.Equal(lines, want) {
		t.Fatalf("tick with failing spent-oauth-state logged %q, want %q", lines, want)
	}
	if state := keyState("initial"); state != "retired" {
		t.Fatalf("initial key state after spent-oauth-state failed = %q, want retired", state)
	}
	if _, err := m.Store.Pool.Exec(ctx, `drop trigger fail_dpop_delete on oauth_dpop_proofs`); err != nil {
		t.Fatalf("drop dpop delete trigger: %v", err)
	}

	_ = stageAndActivate()
	if _, err := m.Store.Pool.Exec(ctx, `insert into oauth_access_tokens (signature, request_id, request, expires_at) values ('expired-access', 'r', '{}', now() - interval '1 second')`); err != nil {
		t.Fatalf("seed expired access token: %v", err)
	}
	if _, err := m.Store.Pool.Exec(ctx, `create trigger fail_key_retire before update on oauth_issuer_keys for each row execute function test_fail_sweep()`); err != nil {
		t.Fatalf("install key retire trigger: %v", err)
	}
	before = len(capture.Records())
	sweeper.Tick(ctx)
	lines = sweepLines(capture.Records()[before:])
	wantCase2 := []string{
		"INFO " + SweepRecoveredMessage + " sweep=" + sweeps[sweepSpentOAuthState].name,
		"WARN " + sweeps[sweepRetireIssuerKeys].failed + " sweep=" + sweeps[sweepRetireIssuerKeys].name,
	}
	if !slices.Equal(lines, wantCase2) {
		t.Fatalf("tick with failing retire-issuer-keys logged %q, want %q", lines, wantCase2)
	}
	var proofsLeft, tokensLeft int
	if err := m.Store.Pool.QueryRow(ctx, `select (select count(*) from oauth_dpop_proofs), (select count(*) from oauth_access_tokens)`).Scan(&proofsLeft, &tokensLeft); err != nil {
		t.Fatalf("count spent rows: %v", err)
	}
	if proofsLeft != 0 || tokensLeft != 0 {
		t.Fatalf("spent rows left after retire-issuer-keys failed = (%d proofs, %d tokens), want (0, 0)", proofsLeft, tokensLeft)
	}
	if state := keyState(secondKey); state != "verifying" {
		t.Fatalf("second key state while retirement failed = %q, want verifying", state)
	}

	if _, err := m.Store.Pool.Exec(ctx, `drop trigger fail_key_retire on oauth_issuer_keys`); err != nil {
		t.Fatalf("drop key retire trigger: %v", err)
	}
	before = len(capture.Records())
	sweeper.Tick(ctx)
	lines = sweepLines(capture.Records()[before:])
	if want := []string{"INFO " + SweepRecoveredMessage + " sweep=" + sweeps[sweepRetireIssuerKeys].name}; !slices.Equal(lines, want) {
		t.Fatalf("recovery tick logged %q, want %q", lines, want)
	}
	if state := keyState(secondKey); state != "retired" {
		t.Fatalf("second key state after recovery tick = %q, want retired", state)
	}
}

func TestASweepThatCannotKeepATokensFactsDeletesNothingAndIsReported(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	m, _, _, _ := newFixture(t)
	capture := &logtest.Recorder{}
	sweeper := &Sweeper{
		Enrollments:   enrollments(t, m.Store),
		Machine:       m,
		MachineLogins: machineLogins(t, m),
		OAuth:         oauthstore.New(m.Store.Pool),
		Interval:      time.Hour,
		Log:           slog.New(capture),
	}
	if _, err := m.Store.Pool.Exec(ctx, `insert into oauth_access_tokens (signature, request_id, request, expires_at)
		values ('expired', 'r', '{"session":{"extra":{"session":"one-session"}}}', now() - interval '1 second');
		alter table oauth_token_facts add constraint planted check (false) not valid`); err != nil {
		t.Fatalf("seed an expired token whose facts cannot be kept: %v", err)
	}
	for _, step := range []struct {
		name, line    string
		tokens, facts int
	}{
		{"while no facts can be kept", "WARN " + sweeps[sweepSpentOAuthState].failed + " sweep=" + sweeps[sweepSpentOAuthState].name, 1, 0},
		{"once facts can be kept", "INFO " + SweepRecoveredMessage + " sweep=" + sweeps[sweepSpentOAuthState].name, 0, 1},
	} {
		before := len(capture.Records())
		sweeper.Tick(ctx)
		if lines := sweepLines(capture.Records()[before:]); !slices.Equal(lines, []string{step.line}) {
			t.Errorf("%s, the tick logged %q, want %q", step.name, lines, step.line)
		}
		var tokens, facts int
		if err := m.Store.Pool.QueryRow(ctx, `select (select count(*) from oauth_access_tokens), (select count(*) from oauth_token_facts)`).Scan(&tokens, &facts); err != nil || tokens != step.tokens || facts != step.facts {
			t.Errorf("%s, the tick left %d tokens and %d facts (%v), want %d and %d", step.name, tokens, facts, err, step.tokens, step.facts)
		}
		if _, err := m.Store.Pool.Exec(ctx, `alter table oauth_token_facts drop constraint if exists planted`); err != nil {
			t.Fatal(err)
		}
	}
}
