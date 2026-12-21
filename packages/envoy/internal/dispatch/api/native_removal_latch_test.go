package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// turnOnRecordCommit is the commit the turn-on records these tests write name.
const turnOnRecordCommit = "0123456789abcdef0123456789abcdef01234567"

// latchFrame is a removal test's server of the native removal step: an issue, a session that
// follows it at the listener (a legacy follow, the listener's interest), and a server whose latch
// holds the setting off.
type latchFrame struct {
	handler  http.Handler
	latch    *Latch
	key      string
	session  string
	listener *fakeListener
}

// newLatchFrame builds the frame's issue through database and its server on served, a store on
// database's own database that may be one of a database user with fewer grants.
func newLatchFrame(t *testing.T, database, served *store.Store) latchFrame {
	t.Helper()
	key := createTestIssue(t, newSubscribersHandler(t, database, ""), "TEST", "Issue")
	const session = "planner"
	envoyURL, listener := newFakeListener(t, map[string][]string{
		session: {"notifications.dispatch.issue." + key, "notifications.dispatch.issue." + key + ".>"},
	}, nil)
	latch := NewLatch(served.Pool, false, false, "", clock.Real())
	return latchFrame{
		handler: newSubscribersHandlerWith(t, served, envoyURL, latch), latch: latch,
		key: key, session: session, listener: listener,
	}
}

// writeTurnOnRecord writes the turn-on record through WriteTurnOnRecord, in a transaction of its
// own, and answers it as its table then holds it.
func writeTurnOnRecord(t *testing.T, database *store.Store) TurnOnRecord {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the turn-on record's write: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := WriteTurnOnRecord(ctx, tx, turnOnRecordCommit); err != nil {
		t.Fatalf("write the turn-on record: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the turn-on record: %v", err)
	}
	var written TurnOnRecord
	if err := database.Pool.QueryRow(ctx, `select turned_on_at, build_commit from native_removal_latch`).
		Scan(&written.TurnedOnAt, &written.Commit); err != nil {
		t.Fatalf("read the written turn-on record: %v", err)
	}
	return written
}

// storeOfRoleWithout is a store on database's own database as a login role of the test's own, no
// superuser, since a revoke does not bind a superuser: it may use and create in schema public,
// take every privilege on every table and read every sequence, but not revoked, a privilege on a
// table as a revoke names it ("select on native_removal_latch"). A database that refuses to create
// the role fails the test. The role's cleanup, registered as soon as it exists, runs after the
// store and the server on it close and before the database's own drop: on the login that made the
// grants it revokes each of them, which a drop of the role needs, and drops the role.
func storeOfRoleWithout(t *testing.T, database *store.Store, revoked string) *store.Store {
	t.Helper()
	ctx := t.Context()
	role := "native_removal_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	password := strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := database.Pool.Exec(ctx, "create role "+role+" login password '"+password+"'"); err != nil {
		t.Fatalf("create role %s: the database refused it (%v); this test needs a login that may create roles (CREATEROLE) or a superuser", role, err)
	}
	t.Cleanup(func() {
		for _, statement := range []string{
			"revoke all on all tables in schema public from " + role,
			"revoke all on all sequences in schema public from " + role,
			"revoke all on schema public from " + role,
			"drop role " + role,
		} {
			if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
				t.Errorf("%s: %v", statement, err)
			}
		}
	})
	for _, statement := range []string{
		"grant usage, create on schema public to " + role,
		"grant all on all tables in schema public to " + role,
		"grant usage, select on all sequences in schema public to " + role,
		"revoke " + revoked + " from " + role,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	return storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.User, config.ConnConfig.Password = role, password
	})
}

// healthzObject is the /healthz object o answers, as its JSON members.
func healthzObject(t *testing.T, o NativeRemovalState) map[string]any {
	t.Helper()
	encoded, err := json.Marshal(o)
	if err != nil {
		t.Fatalf("encode the native removal object: %v", err)
	}
	var members map[string]any
	if err := json.Unmarshal(encoded, &members); err != nil {
		t.Fatalf("decode the native removal object %s: %v", encoded, err)
	}
	return members
}

// A present turn-on record means the native removal step is on, whatever the setting says: a
// server whose setting is off, on a database that holds the record, reports the step on, the record
// present and its time on /healthz, which a test of this package reads as Latch.Healthz given the
// server's read of the record. Before its minute tick has read the record of unproven session
// removals, that member reads
// unread.
func TestARemovalWaitsForCatchUpWhileTheTurnOnRecordExists(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	recorded := writeTurnOnRecord(t, database)
	frame := newLatchFrame(t, database, database)

	state, err := frame.latch.ReadStep(t.Context(), database.Pool)
	if err != nil {
		t.Fatalf("read the turn-on record: %v", err)
	}
	got := healthzObject(t, frame.latch.Healthz(RecordRead{State: state, Read: true}))
	want := map[string]any{
		"setting": false, "turned_on_at": recorded.TurnedOnAt.UTC().Format(time.RFC3339Nano), "record": "present", "step": true,
	}
	unread, _ := got["unproven_session_removals"].(map[string]any)
	if len(got) != len(want)+1 || unread["state"] != "unread" {
		t.Fatalf("native_removal = %v, want %v and unproven_session_removals unread", got, want)
	}
	for member, value := range want {
		if got[member] != value {
			t.Fatalf("native_removal = %v, want %v", got, want)
		}
	}
}

// A removal decides its path from the turn-on record, never from the setting alone, so a read of
// the record that fails answers 503 ENVOY_UNAVAILABLE and never falls back to the setting: a server
// whose setting is off, whose database user may not read the record's table while every other read
// and write answers, refuses a person's subscriber DELETE of a session's legacy follow on both
// versions, asks the listener nothing and records no event of it.
func TestARemovalWhoseRecordReadFailsAnswers503(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	frame := newLatchFrame(t, database, storeOfRoleWithout(t, database, "select on native_removal_latch"))

	for _, path := range []string{
		"/api/v1/issues/" + frame.key + "/subscribers/" + frame.session,
		"/api/v2/issues/" + frame.key + "/subscribers/" + frame.session,
	} {
		response := dispatchRequest(t, frame.handler, http.MethodDelete, path, nil, "alice")
		if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"code":"ENVOY_UNAVAILABLE"`) {
			t.Fatalf("DELETE %s: status=%d body=%s, want 503 ENVOY_UNAVAILABLE", path, response.Code, response.Body.String())
		}
	}
	if calls := frame.listener.unsubscribeCalls(); len(calls) != 0 {
		t.Fatalf("listener unsubscribe calls = %#v, want none", calls)
	}
	var recorded int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where type like 'subscription.%'`).Scan(&recorded); err != nil {
		t.Fatalf("count the subscription events: %v", err)
	}
	if recorded != 0 {
		t.Fatalf("the store holds %d subscription events, want none", recorded)
	}
}

// The latch's tick makes no pass before the process serves: in a synctest bubble, once Run is
// durably blocked it has armed nothing on its clock, and a move of that clock fires nothing. Once
// serving closes it waits before each pass, the first included, more than 54 seconds and at most a
// minute on the latch's clock, and arms its next wait once a pass is done. Its pool is closed, so
// each statement of a pass fails at once with no connection, which a bubble cannot wait on.
func TestTheLatchTicksOnlyOnceTheProcessServes(t *testing.T) {
	t.Parallel()
	config, err := pgxpool.ParseConfig("postgres://latch@127.0.0.1:1/latch")
	if err != nil {
		t.Fatalf("parse the closed pool's configuration: %v", err)
	}
	closed, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatalf("make the closed pool: %v", err)
	}
	closed.Close()
	testwait.Bubble(t, func(t testing.TB) {
		fake := clocktest.New(time.Date(2026, time.December, 21, 9, 0, 0, 0, time.UTC))
		latch := NewLatch(store.NewPool(closed), false, false, "", fake)
		latch.logger = slog.New(slog.DiscardHandler)
		serving := make(chan struct{})
		ctx, cancel := context.WithCancel(t.Context())
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			latch.Run(ctx, serving)
		}()
		defer func() {
			cancel()
			<-stopped
		}()

		synctest.Wait()
		fake.Advance(time.Hour)
		synctest.Wait()
		if arms := fake.Arms(); arms != 0 {
			t.Fatalf("before serving closed the latch armed %d waits on its clock (%v pending), want none", arms, fake.Armed())
		}
		close(serving)
		synctest.Wait()
		first := requireLatchWait(t, fake, fake.Now(), 1, "once serving closed")
		fake.Set(first)
		synctest.Wait()
		requireLatchWait(t, fake, first, 2, "after the first pass")
	})
}

// requireLatchWait requires the latch's clock to hold one pending wait, the arms-th it armed, more
// than 54 seconds and at most a minute past from, and answers its deadline.
func requireLatchWait(t testing.TB, fake *clocktest.Fake, from time.Time, arms int, when string) time.Time {
	t.Helper()
	armed := fake.Armed()
	if len(armed) != 1 || fake.Arms() != arms || armed[0].Sub(from) <= 54*time.Second || armed[0].Sub(from) > time.Minute {
		t.Fatalf("%s the latch's clock holds %v after %d arms, want its wait number %d, more than 54 s and at most 60 s past %s",
			when, armed, fake.Arms(), arms, from.Format(time.RFC3339Nano))
	}
	return armed[0]
}

// Each subscriber DELETE decides its path from the request's one read of the turn-on record, and
// never from the setting alone. Each row runs a server whose latch holds the setting off, on a
// database of its own.
func TestTheTurnOnRecordDecidesEachRemoval(t *testing.T) {
	t.Parallel()

	// The setting is off and the record exists: the shared agent token, whose body's actor names
	// the path's session, is refused 403 OAUTH_SCOPE_REQUIRED on both versions, and nothing is
	// recorded of a removal or asked of the listener.
	t.Run("row_01", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		writeTurnOnRecord(t, database)
		frame := newLatchFrame(t, database, database)
		for _, version := range []string{"v1", "v2"} {
			path := "/api/" + version + "/issues/" + frame.key + "/subscribers/" + frame.session
			response := agentRequest(t, frame.handler, http.MethodDelete, path, namingSession(frame.session, nil), "agent-token")
			if response.Code != http.StatusForbidden || responseCode(t, response) != apicode.OAuthScopeRequired.Name() {
				t.Fatalf("DELETE %s by the shared token naming the path's session: status=%d body=%s, want 403 OAUTH_SCOPE_REQUIRED",
					path, response.Code, response.Body.String())
			}
		}
		if recorded := countEventsOfType(t, database, "subscription.remove_requested"); recorded != 0 {
			t.Fatalf("the store holds %d subscription.remove_requested, want none", recorded)
		}
		if calls := frame.listener.unsubscribeCalls(); len(calls) != 0 {
			t.Fatalf("listener unsubscribe calls = %#v, want none", calls)
		}
	})

	// The setting is off and no record exists. A keyed /api/v2 DELETE by the shared agent token,
	// whose body's actor names the path's session, whose read of the listener's follow fails once,
	// answers as main does, 503 ENVOY_UNAVAILABLE before any removal record, with the record's time of the
	// kind transition already written beside the request's transactions. The key is left
	// released, so a repeat under it runs the removal again and answers 204, never 409
	// KEY_COMMITTED, and writes that time again.
	t.Run("row_16", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		frame := newLatchFrame(t, database, database)
		refused := false
		frame.listener.mu.Lock()
		frame.listener.refuseInterest = func(w http.ResponseWriter) bool {
			if refused {
				return false
			}
			refused = true
			w.WriteHeader(http.StatusInternalServerError)
			return true
		}
		frame.listener.mu.Unlock()
		path := "/api/v2/issues/" + frame.key + "/subscribers/" + frame.session
		const key = "row-16-removal"

		failed := keyedSessionRequest(t, frame.handler, http.MethodDelete, path, namingSession(frame.session, nil), key)
		if failed.Code != http.StatusServiceUnavailable || responseCode(t, failed) != apicode.EnvoyUnavailable.Name() {
			t.Fatalf("the DELETE whose listener read failed: status=%d body=%s, want 503 ENVOY_UNAVAILABLE as at main", failed.Code, failed.Body.String())
		}
		if recorded := countEventsOfType(t, database, "subscription.remove_requested"); recorded != 0 {
			t.Fatalf("the failed DELETE recorded %d subscription.remove_requested, want none", recorded)
		}
		first, written := unprovenRemovalTimes(t, database)["transition"]
		if !written {
			t.Fatal("the failed DELETE wrote no time of the kind transition")
		}

		repeat := keyedSessionRequest(t, frame.handler, http.MethodDelete, path, namingSession(frame.session, nil), key)
		if repeat.Code != http.StatusNoContent || replayed(repeat) {
			t.Fatalf("the repeat under the same key: status=%d replayed=%t body=%s, want the removal run again and 204",
				repeat.Code, replayed(repeat), repeat.Body.String())
		}
		if calls := frame.listener.unsubscribeCalls(); len(calls) != 1 || calls[0].sessionID != frame.session {
			t.Fatalf("listener unsubscribe calls = %#v, want the repeat's one removal", calls)
		}
		if again := unprovenRemovalTimes(t, database)["transition"]; !again.After(first) {
			t.Fatalf("the repeat left the kind transition's time at %s, want it written again after %s",
				again.Format(time.RFC3339Nano), first.Format(time.RFC3339Nano))
		}
	})
}
