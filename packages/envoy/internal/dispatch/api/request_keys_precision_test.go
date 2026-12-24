package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestALockOnlyTransactionMarksNothing(t *testing.T) {
	t.Parallel()
	var rig *keyedRig
	rig = newKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
		tx, err := rig.database.Pool.Begin(r.Context())
		if err != nil {
			t.Errorf("begin: %v", err)
			return
		}
		defer tx.Rollback(r.Context())
		if _, err := tx.Exec(r.Context(), `select n from keyed_rig_locked for update`); err != nil {
			t.Errorf("lock: %v", err)
		}
		if err := tx.Commit(r.Context()); err != nil {
			t.Errorf("commit the lock: %v", err)
		}
		if run == 1 {
			WriteJSON(w, http.StatusInternalServerError, errorBody{Code: "AFTER_THE_LOCK", Error: "failed after the lock"})
			return
		}
		answerRun(run, w, r)
	})
	if _, err := rig.database.Pool.Exec(context.Background(),
		`create table keyed_rig_locked (n integer); insert into keyed_rig_locked values (0)`); err != nil {
		t.Fatal(err)
	}
	if first := rig.send(t, "a", nil, "alice", "locked"); first.Code != http.StatusInternalServerError {
		t.Fatalf("first: status=%d body=%s", first.Code, first.Body.String())
	}
	if again := rig.send(t, "a", nil, "alice", "locked"); again.Code != http.StatusCreated || replayed(again) || rig.runs.Load() != 2 {
		t.Fatalf("the next attempt after a lock-only commit: status=%d body=%s runs=%d, want the request run again",
			again.Code, again.Body.String(), rig.runs.Load())
	}
}

func TestARequestWriteStepsLockMarksNoWriteThatChangedNothing(t *testing.T) {
	t.Parallel()
	var lockedWithAnID, attempted, madeDurable atomic.Bool
	var rig *keyedRig
	rig = newKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
		ctx := store.WithBeforeRequestWriteCommit(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `select n from keyed_rig_rechecked for share`); err != nil {
				return err
			}
			var assigned bool
			if err := tx.QueryRow(ctx, `select txid_current_if_assigned() is not null`).Scan(&assigned); err != nil {
				return err
			}
			lockedWithAnID.Store(assigned)
			return nil
		})
		tx, err := rig.database.Pool.Begin(ctx)
		if err != nil {
			t.Errorf("begin: %v", err)
			return
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `update keyed_rig_rechecked set n = n + 1 where n < 0`); err != nil {
			t.Errorf("update no row: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Errorf("commit the write that changed nothing: %v", err)
		}
		if run == 1 {
			if attempt := store.AttemptFrom(ctx); attempt != nil {
				attempted.Store(true)
				madeDurable.Store(attempt.MadeDurable())
			}
			WriteJSON(w, http.StatusInternalServerError, errorBody{Code: "AFTER_THE_COMMIT", Error: "failed after the commit"})
			return
		}
		answerRun(run, w, r)
	})
	if _, err := rig.database.Pool.Exec(context.Background(),
		`create table keyed_rig_rechecked (n integer); insert into keyed_rig_rechecked values (0)`); err != nil {
		t.Fatal(err)
	}
	if first := rig.send(t, "a", nil, "alice", "rechecked"); first.Code != http.StatusInternalServerError {
		t.Fatalf("first: status=%d body=%s", first.Code, first.Body.String())
	}
	if !lockedWithAnID.Load() {
		t.Fatal("the request-write step did not run, or its lock gave the transaction no id")
	}
	if !attempted.Load() || madeDurable.Load() {
		t.Errorf("the first run's commit: attempt seen=%t, made durable=%t; want its attempt made durable in nothing",
			attempted.Load(), madeDurable.Load())
	}
	var marked int
	if err := rig.database.Pool.QueryRow(context.Background(),
		`select count(*) from request_keys where committed_at is not null`).Scan(&marked); err != nil || marked != 0 {
		t.Fatalf("request_keys holds %d marked keys (error %v) after a write that changed nothing, want none", marked, err)
	}
	if again := rig.send(t, "a", nil, "alice", "rechecked"); again.Code != http.StatusCreated || replayed(again) || rig.runs.Load() != 2 {
		t.Fatalf("the next attempt: status=%d body=%s runs=%d, want the request run again",
			again.Code, again.Body.String(), rig.runs.Load())
	}
}

func TestACommitThatFailsAfterTheMarkLeavesNoMark(t *testing.T) {
	t.Parallel()
	var rig *keyedRig
	rig = newKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
		tx, err := rig.database.Pool.Begin(r.Context())
		if err != nil {
			t.Errorf("begin: %v", err)
			return
		}
		defer tx.Rollback(r.Context())
		values := []int32{run}
		if run == 1 {
			values = []int32{7, 7}
		}
		for _, value := range values {
			if _, err := tx.Exec(r.Context(), `insert into keyed_rig_deferred (n) values ($1)`, value); err != nil {
				t.Errorf("insert %d: %v", value, err)
			}
		}
		if err := tx.Commit(r.Context()); err != nil {
			WriteJSON(w, http.StatusInternalServerError, errorBody{Code: "COMMIT_FAILED", Error: err.Error()})
			return
		}
		answerRun(run, w, r)
	})
	if _, err := rig.database.Pool.Exec(context.Background(),
		`create table keyed_rig_deferred (n integer unique deferrable initially deferred)`); err != nil {
		t.Fatal(err)
	}
	first := rig.send(t, "a", nil, "alice", "deferred")
	if first.Code != http.StatusInternalServerError || !strings.Contains(first.Body.String(), "COMMIT_FAILED") {
		t.Fatalf("first: status=%d body=%s, want the COMMIT refused", first.Code, first.Body.String())
	}
	if rows := rig.rows(t); rows != 0 {
		t.Fatalf("request_keys holds %d rows after a refused COMMIT, want the key released: its mark rolled back with the write", rows)
	}
	again := rig.send(t, "a", nil, "alice", "deferred")
	if again.Code != http.StatusCreated || replayed(again) || rig.runs.Load() != 2 {
		t.Fatalf("the next attempt: status=%d body=%s runs=%d, want the request run again", again.Code, again.Body.String(), rig.runs.Load())
	}
	var stored int
	if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from keyed_rig_deferred`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != 1 {
		t.Fatalf("keyed_rig_deferred holds %d rows, want the second run's one", stored)
	}
}

// If this test fails because it is brittle, delete it.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestTheMaintenanceLoopKeepsAKeyForItsWholeWindow(t *testing.T) {
	rig := newKeyedRig(t, answerRun)
	for _, key := range []string{"inside", "past"} {
		if response := rig.send(t, "a", nil, "alice", key); response.Code != http.StatusCreated {
			t.Fatalf("%s: status=%d", key, response.Code)
		}
	}
	if _, err := rig.database.Pool.Exec(context.Background(), `
		update request_keys set created_at = now() - case idempotency_key
			when 'inside' then interval '23 hours' else interval '25 hours' end
	`); err != nil {
		t.Fatal(err)
	}
	logs := &storetest.LockedLog{}
	logtest.SetDefault(t, slog.NewTextHandler(logs, nil))
	fake := clocktest.New(time.Now())
	first := fake.Now().Add(MaintenanceSweepInterval)
	leases := sweepLeases(t, rig.database)
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runMaintenanceSweepOn(ctx, fake, rig.database.Pool, MaintenanceSweepInterval, leases, nil)
	}()
	fake.AwaitArmedAt(t, "the maintenance loop's first tick", first)
	fake.Set(first)
	testwait.Until(t, "the maintenance loop's first leased pass (the lease lines it logged)", func() (string, bool) {
		return logs.Lines("lease="), countLeaseLines(logs, "dispatch duty: leased pass ran", maintenanceLease) > 0
	})
	stop()
	testwait.Receive(t, "the maintenance loop to return once stopped", done)
	var keys []string
	rows, err := rig.database.Pool.Query(context.Background(), `select idempotency_key from request_keys order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatal(err)
		}
		keys = append(keys, key)
	}
	if !equalStrings(keys, []string{"inside"}) {
		t.Fatalf("after the loop's pass the keys are %v, want the 23-hour-old one kept and the 25-hour-old one gone", keys)
	}
	if inside := rig.send(t, "a", nil, "alice", "inside"); !replayed(inside) {
		t.Fatalf("a repeat of the 23-hour-old press: status=%d body=%s, want it replayed", inside.Code, inside.Body.String())
	}
}

func TestAReplayCarriesTheFirstAnswersHeaders(t *testing.T) {
	t.Parallel()
	rig := newKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "/test/a/writes/1")
		answerRun(run, w, r)
	})
	// The connection age limit (maxConnAgeHandler) on a connection past its age.
	aged := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Connection", "close")
		rig.handler.ServeHTTP(w, r)
	})
	first := keyedRequest(t, aged, http.MethodPost, "/test/a/writes", nil, "alice", "located")
	again := rig.send(t, "a", nil, "alice", "located")
	for name, response := range map[string]*httptest.ResponseRecorder{"first": first, "the replay": again} {
		if response.Header().Get("Location") != "/test/a/writes/1" || !strings.HasPrefix(response.Header().Get("Content-Type"), "application/json") {
			t.Fatalf("%s: headers %v, want the handler's Location and Content-Type", name, response.Header())
		}
	}
	if !replayed(again) || again.Header().Get(contracts.IdempotencyKeyHeader) != "located" {
		t.Fatalf("the replay: headers %v, want it replayed under its key", again.Header())
	}
	if sent := first.Result().Header.Get("Connection"); sent != "close" {
		t.Fatalf("first: Connection %q, want the close its connection's age set", sent)
	}
	var stored http.Header
	if err := rig.database.Pool.QueryRow(context.Background(),
		`select headers from request_keys where login = 'alice' and idempotency_key = 'located'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if values, kept := stored["Connection"]; kept || stored.Get("Location") != "/test/a/writes/1" {
		t.Errorf("the stored headers = %v, want the Location and no Connection (kept %q)", stored, values)
	}
	if values, sent := again.Result().Header["Connection"]; sent {
		t.Errorf("the replay sent Connection %q, the first answer's connection's", values)
	}
	if repeat := keyedRequest(t, aged, http.MethodPost, "/test/a/writes", nil, "alice", "located"); !replayed(repeat) || repeat.Result().Header.Get("Connection") != "close" {
		t.Errorf("a replay on a connection past its age: headers %v, want it replayed with its own Connection: close", repeat.Result().Header)
	}

	t.Run("a row that holds the connection headers", func(t *testing.T) {
		if _, err := rig.database.Pool.Exec(context.Background(), `
			update request_keys set headers = headers || $1::jsonb
			where login = 'alice' and idempotency_key = 'located'
		`, http.Header{
			"Connection": {"close, X-Hop"}, "X-Hop": {"1"}, "Keep-Alive": {"timeout=5"},
			"Proxy-Authenticate": {"stand-in"}, "Proxy-Authorization": {"stand-in"}, "Proxy-Connection": {"keep-alive"},
			"Te": {"trailers"}, "Trailer": {"X-Trail"}, "Transfer-Encoding": {"chunked"}, "Upgrade": {"websocket"},
		}); err != nil {
			t.Fatalf("store the connection headers in the row: %v", err)
		}
		held := rig.send(t, "a", nil, "alice", "located")
		if got, want := held.Result().Header, again.Result().Header; !replayed(held) || !maps.EqualFunc(got, want, slices.Equal[[]string]) {
			t.Fatalf("the replay sent %v, want %v, as before the row held them", got, want)
		}
	})

	t.Run("a row with mixed-case connection headers", func(t *testing.T) {
		if _, err := rig.database.Pool.Exec(t.Context(), `
			update request_keys set headers = $1::jsonb
			where login = 'alice' and idempotency_key = 'located'
		`, http.Header{
			"connection": {"close, X-Foo"}, "CoNnEcTiOn": {"x-bar"},
			"x-FOO": {"1"}, "X-bAR": {"2"}, "keep-alive": {"timeout=5"}, "TE": {"trailers"},
			"Content-Type": {"application/json"}, "location": {"/test/a/writes/1"},
			"Idempotency-Key": {"located"},
		}); err != nil {
			t.Fatal(err)
		}
		held := rig.send(t, "a", nil, "alice", "located")
		if got, want := held.Result().Header, again.Result().Header; !replayed(held) || !maps.EqualFunc(got, want, slices.Equal[[]string]) {
			t.Fatalf("the replay sent %v, want %v; field names are case-insensitive", got, want)
		}
	})
}

func TestAKeyedWriteOmitsMixedCaseConnectionFieldsFromStorage(t *testing.T) {
	t.Parallel()
	metadata := []string{"original", "unused capacity"}
	wire := http.Header{
		"Connection": {"x-first"}, "coNNection": {"close, X-Second"},
		"x-fIRst": {"one"}, "X-SECOND": {"two"}, "TE": {"trailers"},
		"X-Meta": metadata[:1], "x-mEta": {"alias"},
	}
	rig := newKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
		maps.Copy(w.Header(), wire)
		answerRun(run, w, r)
	})
	const key = "mixed-live"
	first := rig.send(t, "a", nil, "alice", key)
	for name, values := range wire {
		if got := first.Result().Header[name]; !slices.Equal(got, values) {
			t.Errorf("the first answer's %q = %q, want %q", name, got, values)
		}
	}
	if metadata[1] != "unused capacity" {
		t.Fatal("filtering the stored copy wrote into the first answer's header values")
	}
	var stored http.Header
	if err := rig.database.Pool.QueryRow(t.Context(),
		`select headers from request_keys where login = 'alice' and idempotency_key = $1`, key).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	for name := range stored {
		switch http.CanonicalHeaderKey(name) {
		case "Connection", "Te", "X-First", "X-Second":
			t.Errorf("the stored answer kept connection field %q", name)
		}
	}
	if want := []string{"original", "alias"}; !slices.Equal(stored.Values("X-Meta"), want) {
		t.Errorf("the stored metadata = %q, want %q", stored.Values("X-Meta"), want)
	}
}

// If this test fails because it is brittle, delete it.
func TestARecoveredReplayKeepsNothingOfARefusal(t *testing.T) {
	t.Parallel()
	stored := []byte(`{"code":"MESSAGE_TARGET_CHANGED","error":"the target moved","advice":{"kept":true}}`)
	refused := http.StatusConflict
	held := heldRequestKey{status: &refused, response: stored, kept: true}
	if body := held.storedSuccess(); body != nil {
		t.Fatalf("a refusal's stored body = %s, want none handed to the replay", body)
	}
	created := http.StatusCreated
	held.status = &created
	if body := held.storedSuccess(); string(body) != string(stored) {
		t.Fatalf("a success's stored body = %s, want it handed to the replay", body)
	}
	response := httptest.NewRecorder()
	(&server{}).writeRefreshed(response, nil, http.StatusCreated, stored, map[string]any{"id": "m1"})
	var answer map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	if _, merged := answer["code"]; merged || string(answer["advice"]) != `{"kept":true}` || string(answer["id"]) != `"m1"` {
		t.Fatalf("the refreshed answer = %s, want the resource and the first answer's advice alone", response.Body.String())
	}
}

// If this test fails because it is brittle, delete it.
func TestARecoveredReplayKeepsAnUnknownAudience(t *testing.T) {
	t.Parallel()
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	for _, known := range []bool{false, true} {
		stored, err := json.Marshal(map[string]any{"id": "m1", "write_recipients": model.WriteRecipients{
			Known: known, Items: []model.WriteRecipient{}, EventIDs: []int64{},
		}})
		if err != nil {
			t.Fatal(err)
		}
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/api/v1/messages", nil)
		served.writeRefreshed(response, request, http.StatusCreated, stored, map[string]any{"id": "m1"})
		var answer writeRecipientFields
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
			t.Fatal(err)
		}
		if answer.Recipients == nil || answer.Recipients.Known != known {
			t.Errorf("the replay of a first answer whose audience was known=%v answered %s, want known=%v", known, response.Body.String(), known)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestARequestKeysRowIsOneOfItsStates(t *testing.T) {
	t.Parallel()
	rig := newKeyedRig(t, answerRun)
	for name, statement := range map[string]string{
		"an answer under a lease": `insert into request_keys (login, idempotency_key, request_digest, method, path, status)
			values ('alice', 'a', 'd', 'POST', '/p', 201)`,
		"a body with no status": `insert into request_keys (login, idempotency_key, request_digest, method, path, response)
			values ('alice', 'b', 'd', 'POST', '/p', ''::bytea)`,
		"attempt zero": `insert into request_keys (login, idempotency_key, request_digest, method, path, attempt)
			values ('alice', 'c', 'd', 'POST', '/p', 0)`,
	} {
		if _, err := rig.database.Pool.Exec(context.Background(), statement); err == nil {
			t.Errorf("%s: stored, want the row refused", name)
		}
	}
}
