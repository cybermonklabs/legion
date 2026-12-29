package requests

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/wake"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The end of a request and the wake its session is owed are one write: after the expiry alone, with
// nothing sent, each wake stands in session_wakes for the session it is for, the request's own
// session_id before its enrollment's, on the path the broker's setting names, and a request that no
// session made owes none. Where the wake cannot be recorded, the request stays pending.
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
	first := pending(named, signRequest(t, m, namedKey, "names its own session", "DEEL_API_KEY"), "ses-of-the-request", "ses-of-the-request")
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
