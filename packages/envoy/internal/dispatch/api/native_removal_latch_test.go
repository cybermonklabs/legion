package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/stretchr/testify/require"
)

const turnOnRecordCommit = "0123456789abcdef0123456789abcdef01234567"

type latchFrame struct {
	handler  http.Handler
	served   *server
	latch    *Latch
	key      string
	session  string
	listener *fakeListener
}

func newLatchFrame(t *testing.T, database, served *store.Store) latchFrame {
	t.Helper()
	return newLatchFrameWith(t, database, served, NewLatch(served.Pool, false, false, "", clock.Real(), nil), nil)
}

func newLatchFrameWith(t *testing.T, database, served *store.Store, latch *Latch, remover NativeRemoval) latchFrame {
	t.Helper()
	key := createTestIssue(t, newSubscribersHandler(t, database, ""), "TEST", "Issue")
	const session = "planner"
	envoyURL, listener := newFakeListener(t, map[string][]string{
		session: {"notifications.dispatch.issue." + key, "notifications.dispatch.issue." + key + ".>"},
	}, nil)
	handler, server := newSubscribersHandlerWith(t, served, envoyURL, latch, remover)
	return latchFrame{
		handler: handler, served: server, latch: latch,
		key: key, session: session, listener: listener,
	}
}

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

func storeOfRoleWithout(t *testing.T, database *store.Store, revoked string) *store.Store {
	t.Helper()
	ctx := t.Context()
	role := "native_removal_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	password := strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := database.Pool.Exec(ctx, "create role "+role+" login password '"+password+"'"); err != nil {
		t.Fatalf("create role %s: the database refused it (%v); this test needs a login that may create roles (CREATEROLE) or a superuser", role, err)
	}
	testcleanup.Add(t, func() {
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
// server's read of the record, and, from its read of the turn-off record, which no start of it
// wrote, the turn-off record absent. Before its minute tick has read the record of unproven session
// removals, that member reads unread, and nothing is pending.
func TestARemovalWaitsForCatchUpWhileTheTurnOnRecordExists(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	recorded := writeTurnOnRecord(t, database)
	_, uri := testnats.Start(t)
	frame := newLatchFrameWith(t, database, database, NewLatch(database.Pool, false, false, "", clock.Real(), nil), busNativeRemoval(t, uri, nil))
	response := dispatchRequest(t, frame.handler, http.MethodDelete, "/api/v1/issues/"+frame.key+"/subscribers/"+frame.session, nil, "alice")
	requireAnswer(t, "the removal while the record exists", response, http.StatusServiceUnavailable, apicode.EnvoyUnavailable.Name())
	requireRemovalPending(t, frame, database)

	state, err := frame.latch.ReadStep(t.Context(), database.Pool)
	if err != nil {
		t.Fatalf("read the turn-on record: %v", err)
	}
	got := healthzObject(t, frame.latch.Healthz(RecordRead{State: state, Read: true, TurnOffRead: true}))
	want := map[string]any{
		"setting": false, "turned_on_at": recorded.TurnedOnAt.UTC().Format(time.RFC3339Nano), "record": "present", "step": true,
		"turn_off_record": "absent", "served_read": nil,
	}
	unread, _ := got["unproven_session_removals"].(map[string]any)
	pending, listed := got["pending"].([]any)
	unfollowProbe, _ := got["probe"].(map[string]any)
	transferProbe, _ := got["transfer_read_probe"].(map[string]any)
	if len(got) != len(want)+4 || unread["state"] != "unread" || !listed || len(pending) != 0 ||
		unfollowProbe["result"] != probeUnknown || transferProbe["result"] != probeUnknown {
		t.Fatalf("native_removal = %v, want %v, pending [], unproven_session_removals unread and both probes unknown", got, want)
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
// versions, asks the listener nothing and records no event of it. Its sweep cannot read the record
// for a pending removal's attempt either, so the removal stays pending, with no listener call. A
// completion whose own read of the record fails, for a database user that loses select on the
// record's table after the request's first reads, answers 503 ENVOY_UNAVAILABLE with Retry-After,
// never 500, and leaves the removal pending.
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

	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the pending removal: %v", err)
	}
	actor := model.Actor{Kind: "user", ID: "alice", Proven: true}
	if _, err := frame.served.appendEvent(ctx, tx, issueOwner(frame.key).event("subscription.remove_requested", actor,
		subscriptionRemovedPayload{SessionID: frame.session, By: actor, Topics: []string{issueSubscriberBase(frame.key) + ".>"}, Pending: true})); err != nil {
		t.Fatalf("append the pending removal: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the pending removal: %v", err)
	}
	maintenancePass(ctx, database.Pool, nil, frame.served.resumePendingRemovals)
	requireRemovalPending(t, frame, database)
	if calls := frame.listener.unsubscribeCalls(); len(calls) != 0 {
		t.Fatalf("the sweep made listener calls %#v, want none", calls)
	}

	completing := storetest.Open(t)
	served := storeOfRoleWithout(t, completing, "insert on native_removal_latch")
	var role string
	if err := served.Pool.QueryRow(ctx, `select current_user`).Scan(&role); err != nil {
		t.Fatalf("read the served store's role: %v", err)
	}
	late := newLatchFrame(t, completing, served)
	late.served.removalHooks.beforeCompletion = func(context.Context, pendingRemoval) {
		if _, err := completing.Pool.Exec(context.Background(), "revoke select on native_removal_latch from "+role); err != nil {
			t.Errorf("revoke the completion's read of the turn-on record: %v", err)
		}
	}
	response := dispatchRequest(t, late.handler, http.MethodDelete, "/api/v1/issues/"+late.key+"/subscribers/"+late.session, nil, "alice")
	if response.Code != http.StatusServiceUnavailable || responseCode(t, response) != apicode.EnvoyUnavailable.Name() || response.Header().Get("Retry-After") == "" {
		t.Fatalf("DELETE whose completion cannot read the record: status=%d Retry-After=%q body=%s, want 503 ENVOY_UNAVAILABLE with Retry-After",
			response.Code, response.Header().Get("Retry-After"), response.Body.String())
	}
	requireRemovalPending(t, late, completing)
}

func requireRemovalPending(t *testing.T, frame latchFrame, database *store.Store) {
	t.Helper()
	records, err := frame.served.pendingSubscriptionRemovals(t.Context(), database.Pool, issueOwner(frame.key), frame.session, nil)
	if err != nil {
		t.Fatalf("read the pending removals: %v", err)
	}
	if removed := countEventsOfType(t, database, "subscription.removed"); len(records) != 1 || removed != 0 {
		t.Fatalf("%d removals pending and %d subscription.removed, want the removal pending and none", len(records), removed)
	}
}

func requireNothingRecorded(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code != http.StatusServiceUnavailable || responseCode(t, response) != apicode.EnvoyUnavailable.Name() ||
		!strings.Contains(response.Body.String(), "nothing was recorded; ask again") || response.Header().Get("Retry-After") == "" {
		t.Fatalf("%s: status=%d Retry-After=%q body=%s, want 503 ENVOY_UNAVAILABLE saying nothing was recorded",
			what, response.Code, response.Header().Get("Retry-After"), response.Body.String())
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
		latch := NewLatch(store.NewPool(closed), false, false, "", fake, nil)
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
// never from the setting alone. Each row runs a server on a database of its own, whose latch holds
// the setting off unless the row says otherwise.
func TestTheTurnOnRecordDecidesEachRemoval(t *testing.T) {
	t.Parallel()

	t.Run("row_02", func(t *testing.T) {
		t.Parallel()
		frame := newRemovalFrame(t, removalFrameOptions{})
		frame.failingListener(true)
		frame.follow("planner")
		requireAnswer(t, "the older pending removal", frame.remove(t, "v1", "planner"), http.StatusBadGateway, "")
		frame.failingListener(false)
		writeTurnOnRecord(t, frame.database)
		_, uri := testnats.Start(t)
		frame.served.deps.NativeRemoval = busNativeRemoval(t, uri, frame.registry)
		before := frame.open(t, "planner")[0].change()
		frame.sweep(t)
		requireAnswer(t, "the client's retry", frame.remove(t, "v1", "planner"), http.StatusServiceUnavailable, apicode.EnvoyUnavailable.Name())
		require.Equal(t, before, frame.open(t, "planner")[0].change())
	})
	t.Run("row_04", func(t *testing.T) {
		t.Parallel()
		frame := newRemovalFrame(t, removalFrameOptions{stepOn: true})
		_, uri := testnats.Start(t)
		frame.served.deps.NativeRemoval = busNativeRemoval(t, uri, frame.registry)
		requireAnswer(t, "no legacy follow", frame.remove(t, "v1", "planner"), http.StatusServiceUnavailable, apicode.EnvoyUnavailable.Name())
		records := frame.open(t, "planner")
		require.Len(t, records, 1)
		var topics []string
		for _, base := range issueSubscriberBases("TEST", frame.key) {
			topics = append(topics, base, base+".>")
		}
		require.ElementsMatch(t, topics, records[0].Topics)
	})
	t.Run("row_12", func(t *testing.T) {
		t.Parallel()
		frame := newRemovalFrame(t, removalFrameOptions{stepOn: true})
		_, uri := testnats.Start(t)
		newUnfollowResponder(t, uri)
		frame.served.deps.NativeRemoval = busNativeRemoval(t, uri, frame.registry)
		record := frame.seedRequest(t, "planner", aliceActor, true)
		tx, err := frame.database.Pool.Begin(t.Context())
		require.NoError(t, err)
		_, err = frame.served.appendEvent(t.Context(), tx, record.Owner.event("subscription.removed", aliceActor,
			map[string]any{"session_id": "planner", "request_event_id": record.RequestID}))
		_ = tx.Rollback(t.Context())
		var refusal *pgconn.PgError
		require.ErrorAs(t, err, &refusal)
		require.Equal(t, pgerrcode.CheckViolation, refusal.Code)
		require.Len(t, frame.open(t, "planner"), 1)
		frame.sweep(t)
		removed := frame.removed(t, "planner")
		require.Len(t, removed, 1)
		require.Equal(t, 1, removed[0].NativeRemovalProtocol)
	})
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

	t.Run("row_03", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		writeTurnOnRecord(t, database)
		frame := newLatchFrame(t, database, database)
		response := dispatchRequest(t, frame.handler, http.MethodDelete, "/api/v1/issues/"+frame.key+"/subscribers/"+frame.session, nil, "alice")
		if response.Code != http.StatusServiceUnavailable || responseCode(t, response) != apicode.EnvoyUnavailable.Name() {
			t.Fatalf("DELETE with no catch-up removal call: status=%d body=%s, want 503 ENVOY_UNAVAILABLE", response.Code, response.Body.String())
		}
		requireRemovalPending(t, frame, database)
	})

	t.Run("row_05", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		_, uri := testnats.Start(t)
		remover := busNativeRemoval(t, uri, nil)
		frame := newLatchFrameWith(t, database, database, NewLatch(database.Pool, false, false, "", clock.Real(), nil), remover)
		frame.served.removalHooks.beforeCompletion = func(context.Context, pendingRemoval) {
			if len(frame.listener.unsubscribeCalls()) == 1 {
				writeTurnOnRecord(t, database)
			}
		}
		response := dispatchRequest(t, frame.handler, http.MethodDelete, "/api/v1/issues/"+frame.key+"/subscribers/"+frame.session, nil, "alice")
		if response.Code != http.StatusServiceUnavailable || responseCode(t, response) != apicode.EnvoyUnavailable.Name() {
			t.Fatalf("DELETE whose completion finds the record: status=%d body=%s, want 503 ENVOY_UNAVAILABLE", response.Code, response.Body.String())
		}
		requireRemovalPending(t, frame, database)
		if done := countEventsOfType(t, database, "subscription.remove_legacy_done"); done != 1 {
			t.Errorf("the store holds %d subscription.remove_legacy_done, want the request's legacy part recorded once", done)
		}
		maintenancePass(context.Background(), database.Pool, nil, frame.served.resumePendingRemovals)
		if calls := frame.listener.unsubscribeCalls(); len(calls) != 1 {
			t.Fatalf("listener unsubscribe calls = %#v, want the request's one alone", calls)
		}
		requireRemovalPending(t, frame, database)
		if removed := countEventsOfType(t, database, "subscription.removed"); removed != 0 {
			t.Fatalf("after no responders the store holds %d subscription.removed, want none", removed)
		}
	})

	t.Run("row_10", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		unread := newLatchFrame(t, database, storeOfRoleWithout(t, database, "select on native_removal_latch"))
		response := dispatchRequest(t, unread.handler, http.MethodDelete, "/api/v1/issues/"+unread.key+"/subscribers/"+unread.session, nil, "alice")
		requireNothingRecorded(t, "the DELETE whose first read failed", response)

		stepOn := storetest.Open(t)
		writeTurnOnRecord(t, stepOn)
		frame := newLatchFrameWith(t, stepOn, stepOn, NewLatch(stepOn.Pool, false, false, "", clock.Real(), nil), &fakeRemoval{})
		frame.listener.mu.Lock()
		frame.listener.refuseInterest = func(w http.ResponseWriter) bool {
			w.WriteHeader(http.StatusInternalServerError)
			return true
		}
		frame.listener.mu.Unlock()
		response = dispatchRequest(t, frame.handler, http.MethodDelete, "/api/v1/issues/"+frame.key+"/subscribers/"+frame.session, nil, "alice")
		requireNothingRecorded(t, "the DELETE whose read of the follow failed", response)
		for _, held := range []*store.Store{database, stepOn} {
			if recorded := countEventsOfType(t, held, "subscription.remove_requested"); recorded != 0 {
				t.Fatalf("the store holds %d subscription.remove_requested, want none", recorded)
			}
		}
		_, uri := testnats.Start(t)
		recorded := storetest.Open(t)
		writeTurnOnRecord(t, recorded)
		pending := newLatchFrameWith(t, recorded, recorded, NewLatch(recorded.Pool, false, false, "", clock.Real(), nil), busNativeRemoval(t, uri, nil))
		response = dispatchRequest(t, pending.handler, http.MethodDelete, "/api/v1/issues/"+pending.key+"/subscribers/"+pending.session, nil, "alice")
		requireAnswer(t, "the pending removal", response, http.StatusServiceUnavailable, apicode.EnvoyUnavailable.Name())
		require.Contains(t, response.Body.String(), "pending")
		requireRemovalPending(t, pending, recorded)
	})

	t.Run("row_13", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		_, uri := testnats.Start(t)
		frame := newLatchFrameWith(t, database, database, NewLatch(database.Pool, false, false, "", clock.Real(), nil), busNativeRemoval(t, uri, nil))
		frame.listener.mu.Lock()
		frame.listener.failUnsubscribe = true
		frame.listener.mu.Unlock()
		response := dispatchRequest(t, frame.handler, http.MethodDelete, "/api/v1/issues/"+frame.key+"/subscribers/"+frame.session, nil, "alice")
		if response.Code != http.StatusBadGateway {
			t.Fatalf("the DELETE the listener refuses: status=%d body=%s, want the listener failure's 502", response.Code, response.Body.String())
		}
		frame.listener.mu.Lock()
		frame.listener.failUnsubscribe = false
		frame.listener.mu.Unlock()
		frame.served.removalHooks.beforeCompletion = func(context.Context, pendingRemoval) {
			if len(frame.listener.unsubscribeCalls()) == 1 {
				writeTurnOnRecord(t, database)
			}
		}
		maintenancePass(context.Background(), database.Pool, nil, frame.served.resumePendingRemovals)
		if calls := frame.listener.unsubscribeCalls(); len(calls) != 1 {
			t.Fatalf("the pass made listener calls %v, want its legacy part's one", calls)
		}
		requireRemovalPending(t, frame, database)
		maintenancePass(context.Background(), database.Pool, nil, frame.served.resumePendingRemovals)
		requireRemovalPending(t, frame, database)
	})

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
			t.Fatalf("the DELETE whose listener read failed: status=%d body=%s, want 503 ENVOY_UNAVAILABLE", failed.Code, failed.Body.String())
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

	t.Run("row_11", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		seedFactsHeld(t, database)
		tmux := seedUnprovenRemoval(t, database, unprovenRemovalTmux, time.Hour)
		frame := newTurnOnFrame(t, database, database, held)
		frame.serving.tick(t)
		requireTurnOnRecord(t, database, false, "with a tmux DELETE an hour old")
		requireHealthz(t, "with a tmux DELETE an hour old", turnOnHealthz(t, frame.latch, database), false,
			TurnOnFact{Fact: turnOnFactUnprovenRemoval, Kind: unprovenRemovalTmux, At: &tmux})

		follow := issueSubscriberBase(frame.key) + ".>"
		frame.listener.mu.Lock()
		frame.listener.interests[frame.session] = []string{follow}
		frame.listener.mu.Unlock()
		path := "/api/v1/issues/" + frame.key + "/subscribers/" + frame.session
		response := agentRequest(t, frame.handler, http.MethodDelete, path, namingSession(frame.session, nil), "agent-token")
		frame.listener.mu.Lock()
		kept := slices.Contains(frame.listener.interests[frame.session], follow)
		frame.listener.mu.Unlock()
		if response.Code != http.StatusNoContent || kept {
			t.Fatalf("DELETE %s by the shared token naming the path's session while the turn-on is pending: status=%d body=%s, follow kept %t; want 204 with the legacy follow gone",
				path, response.Code, response.Body.String(), kept)
		}
	})

	t.Run("row_17", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		seedFactsHeld(t, database)
		ctx := t.Context()
		instance := uuid.NewString()
		if err := registerOlderBuild(ctx, database.Pool, instance); err != nil {
			t.Fatalf("register an older build: %v", err)
		}
		if _, err := database.Pool.Exec(ctx, `
			update server_processes set heartbeat_at = now() - interval '10 seconds' where instance = $1`, instance); err != nil {
			t.Fatalf("date the older row's heartbeat 10 seconds back: %v", err)
		}
		begun := make(chan uint32, 1)
		options := held
		options.hooks = turnOnHooks{begun: func(pid uint32) { begun <- pid }}
		frame := newTurnOnFrame(t, database, database, options)

		renewal, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the renewal: %v", err)
		}
		testcleanup.Add(t, func() { _ = renewal.Rollback(context.Background()) })
		if err := processes.LockRegistry(ctx, renewal); err != nil {
			t.Fatalf("the renewal: %v", err)
		}
		var live bool
		if err := renewal.QueryRow(ctx, `
			select heartbeat_at > clock_timestamp() - make_interval(secs => $2) from server_processes where instance = $1`,
			instance, processes.LiveWindow.Seconds()).Scan(&live); err != nil || !live {
			t.Fatalf("the renewal read the older row live %t (%v), want it live", live, err)
		}
		testwait.Until(t, "the older row's heartbeat to pass the live window", func() (bool, bool) {
			var lapsed bool
			if err := database.Pool.QueryRow(ctx, `
				select heartbeat_at <= now() - make_interval(secs => $2) from server_processes where instance = $1`,
				instance, processes.LiveWindow.Seconds()).Scan(&lapsed); err != nil {
				t.Fatalf("read the older row's heartbeat: %v", err)
			}
			return lapsed, lapsed
		})

		move := moveToTicks(t, frame.serving.fake, 1)
		pid := testwait.Receive(t, "the turn-on write to begin its transaction", begun)
		testwait.Until(t, "the turn-on write to wait on the registry's lock, or to commit the record", func() (string, bool) {
			if waitsOnAdvisoryLock(t, database, pid) {
				return "waiting", true
			}
			var recorded bool
			if err := database.Pool.QueryRow(ctx, `select exists (select from native_removal_latch)`).Scan(&recorded); err != nil {
				t.Fatalf("read the turn-on record: %v", err)
			}
			return "recorded", recorded
		})
		if _, err := renewal.Exec(ctx, `update server_processes set heartbeat_at = now() where instance = $1`, instance); err != nil {
			t.Fatalf("renew the older row: %v", err)
		}
		if err := renewal.Commit(ctx); err != nil {
			t.Fatalf("commit the renewal: %v", err)
		}
		move.awaitDone(t)
		requireTurnOnRecord(t, database, false, "after the write raced the renewal")
		requireNoRecordBesideALiveOlderRow(t, database)
	})
}
