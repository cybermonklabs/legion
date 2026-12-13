package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheSwitchFloorCountsFromTheClosingStatesVisibility holds the closing commit while a
// membership read still sees the project open. Backdating closing_since stands for holding that
// commit longer than projectaccess.CacheTTL without waiting out the floor on a real clock.
func TestTheSwitchFloorCountsFromTheClosingStatesVisibility(t *testing.T) {
	t.Parallel()
	const key = "CLOSE"
	const accessPath = "/api/v1/projects/" + key + "/access"
	const oldSeconds = float64((developerBoxSettle + time.Second) / time.Second)
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	var counts atomic.Int32
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	broker := &httptest.Server{Listener: listener, Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if answerClosingRegressionFence(t, w, r, false) {
			return
		}
		counts.Add(1)
		WriteJSON(w, http.StatusOK, map[string]any{"project": key, "live_tokens": 0, "last_expires_at": nil, "counted": "outside", "daemon_listed": false})
	})}}
	broker.Start()
	testcleanup.Add(t, broker.Close)

	confirmers := closingRegressionConfirmers()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: database, agentSecretsURL: broker.URL, closingConfirmers: confirmers})
	createSuggestionProject(t, handler, key)
	by := model.Actor{Kind: "user", ID: "alice", Proven: true, Credential: &model.Credential{Scopes: []string{model.ScopePerson}}}
	ownerCtx := store.WithViewer(ctx, personViewer(t, database, by.ID))
	switchPrivate := func() *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(ownerCtx, http.MethodPatch, accessPath, nil)
		response := httptest.NewRecorder()
		served.answerSwitchToPrivate(response, r, key, by)
		return response
	}
	readClosing := func(wantVisibility string) (since, seen *time.Time) {
		t.Helper()
		var visibility string
		err := database.Pool.QueryRow(ctx, `select closing_since, closing_seen_at, visibility from projects where key = $1`, key).
			Scan(&since, &seen, &visibility)
		if err != nil || visibility != wantVisibility {
			t.Fatalf("read %s closing state: visibility %q, error %v; want %q", key, visibility, err, wantVisibility)
		}
		return since, seen
	}

	if _, err := database.Pool.Exec(ctx, `
		create function test_hold_closing_commit() returns trigger language plpgsql as $$
		begin
			perform pg_advisory_xact_lock(hashtextextended('test_hold_closing_commit', 0));
			return null;
		end;
		$$;
		create constraint trigger test_hold_closing_commit after update of closing_since on projects
			deferrable initially deferred for each row
			when (new.key = 'CLOSE' and old.closing_since is null and new.closing_since is not null)
			execute function test_hold_closing_commit();
	`); err != nil {
		t.Fatalf("install the closing commit gate: %v", err)
	}
	testcleanup.Add(t, func() {
		if _, err := database.Pool.Exec(context.Background(), `
			drop trigger test_hold_closing_commit on projects;
			drop function test_hold_closing_commit();
		`); err != nil {
			t.Errorf("remove the closing commit gate: %v", err)
		}
	})
	gate, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(context.Background())
	if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('test_hold_closing_commit', 0))`); err != nil {
		t.Fatalf("hold the closing commit gate: %v", err)
	}
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- switchPrivate() }()
	testwait.Until(t, "the switch's closing commit to wait at the gate", func() (int, bool) {
		select {
		case response := <-first:
			t.Fatalf("the switch answered before its closing commit waited: %d %s", response.Code, response.Body.String())
		default:
		}
		waiters, err := storetest.LockWaiters(ctx, gate)
		if err != nil {
			t.Fatal(err)
		}
		return waiters, waiters > 0
	})
	answer, err := access.Answer(ctx, database.Pool, key, by.ID)
	if err != nil || answer.ClosedToDeveloperBoxes {
		t.Fatalf("membership while closing commit waits = %+v, %v; want open", answer, err)
	}
	var released time.Time
	if err := gate.QueryRow(ctx, `select clock_timestamp()`).Scan(&released); err != nil {
		t.Fatalf("read the database clock just before releasing the commit: %v", err)
	}
	if err := gate.Rollback(ctx); err != nil {
		t.Fatalf("release the closing commit gate: %v", err)
	}
	response := testwait.Receive(t, "the first switch after the closing commit", first)
	since, seen := readClosing(model.ProjectPublic)
	if since == nil || seen == nil || seen.Before(released) {
		t.Fatalf("closing_since = %v, closing_seen_at = %v; want a closing state stamped no earlier than the gate release at %s", since, seen, released)
	}
	wantEarliest := seen.Add(developerBoxSettle).UTC().Format(time.RFC3339Nano)
	expectRefusal(t, "first switch after the closing commit", response, http.StatusConflict, "OUTSIDE_TOKENS_LIVE", key)
	if count := counts.Load(); count != 0 {
		t.Fatalf("the first switch asked the broker %d times before the floor, want none", count)
	}

	if _, err := database.Pool.Exec(ctx, `
		update projects set closing_since = closing_seen_at - make_interval(secs => $2) where key = $1
	`, key, oldSeconds); err != nil {
		t.Fatalf("backdate the closing start but leave its visibility stamp young: %v", err)
	}
	expectRefusal(t, "switch with a young visibility stamp and an old closing start", switchPrivate(), http.StatusConflict, "OUTSIDE_TOKENS_LIVE", wantEarliest)
	readClosing(model.ProjectPublic)
	if count := counts.Load(); count != 0 {
		t.Fatalf("the switch with a young visibility stamp asked the broker %d times, want none", count)
	}

	if _, err := database.Pool.Exec(ctx, `
		update projects set closing_seen_at = statement_timestamp() - make_interval(secs => $2) where key = $1
	`, key, oldSeconds); err != nil {
		t.Fatalf("age the visibility stamp past the floor: %v", err)
	}
	stageClosingRegressionProofs(t, database, key, confirmers)
	if response := switchPrivate(); response.Code != http.StatusOK {
		t.Fatalf("switch after the visibility stamp aged past the floor = %d %s, want 200", response.Code, response.Body.String())
	}
	if since, seen := readClosing(model.ProjectPrivate); since != nil || seen != nil {
		t.Fatalf("switch to private left closing_since = %v, closing_seen_at = %v; want both null", since, seen)
	}
	if count := counts.Load(); count != 1 {
		t.Fatalf("the completing switch asked the broker %d times, want one", count)
	}

	setPublic := func() {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPatch, accessPath, map[string]string{"visibility": model.ProjectPublic}, by.ID)
		if response.Code != http.StatusOK {
			t.Fatalf("switch back to public = %d %s, want 200", response.Code, response.Body.String())
		}
	}
	setPublic()
	if _, err := database.Pool.Exec(ctx, `
		update projects set closing_since = statement_timestamp() - make_interval(secs => $2), closing_seen_at = null where key = $1
	`, key, oldSeconds); err != nil {
		t.Fatalf("leave an old closing state without a visibility stamp: %v", err)
	}
	response = switchPrivate()
	since, seen = readClosing(model.ProjectPublic)
	if since == nil || seen == nil || !seen.After(*since) {
		t.Fatalf("retry left closing_since = %v, closing_seen_at = %v; want a stamp after the closing start", since, seen)
	}
	expectRefusal(t, "switch that found an unset visibility stamp", response, http.StatusConflict, "OUTSIDE_TOKENS_LIVE", seen.Add(developerBoxSettle).UTC().Format(time.RFC3339Nano))
	if count := counts.Load(); count != 1 {
		t.Fatalf("the switch that found an unset visibility stamp raised the broker count requests to %d, want one", count)
	}
	setPublic()
	if since, seen := readClosing(model.ProjectPublic); since != nil || seen != nil {
		t.Fatalf("switch back to public left closing_since = %v, closing_seen_at = %v; want both null", since, seen)
	}
}
