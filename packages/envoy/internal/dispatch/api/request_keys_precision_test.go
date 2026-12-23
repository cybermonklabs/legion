package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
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

// INFRA-258. A transaction that only locked rows - a claim's SELECT ... FOR UPDATE - is given a
// transaction id as a write is, and wrote nothing: its commit marks no key. A request whose write
// failed after such a commit made nothing, so its next attempt runs the request again rather than
// being told KEY_COMMITTED for a write that never landed.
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

// A request-write step locks a row as the controller recheck of a settings write does (FOR SHARE),
// which gives the transaction an id as a write does. A keyed write whose statement changed no row,
// committed with such a step, marks no key and makes nothing durable, so a request that failed
// after it runs again on its next attempt.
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

// A COMMIT that fails after the mark - a deferred constraint the write broke - rolls the mark back
// with the write: the key is not marked committed, and the next attempt runs the request again. A
// mark taken in a statement of its own before the COMMIT would stay, and every repeat would be told
// KEY_COMMITTED for a write that never landed.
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
		// The first run inserts one value twice, which the deferred constraint refuses only at
		// COMMIT, after the commit step has marked the key in this very transaction.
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

// The 24-hour window through the loop that keeps it: a pass of the maintenance loop deletes a key
// past IdempotencyKeyTTL and keeps one inside it, so a repeat of a day-old press is still answered
// from its key and one past the window is a new write.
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
	// The loop runs at the production interval on a fake, which the test moves to the loop's
	// first tick, one interval after it starts, once the loop has armed it.
	fake := clocktest.New(time.Now())
	first := fake.Now().Add(MaintenanceSweepInterval)
	// The lease pool is opened here, on the test goroutine, where a failure to open it may stop
	// the test.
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

// A replay carries every header the first answer's handler set, not its Content-Type alone, so a
// header a write answers with (a Location) reaches the client that asks again too.
func TestAReplayCarriesTheFirstAnswersHeaders(t *testing.T) {
	t.Parallel()
	rig := newKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "/test/a/writes/1")
		answerRun(run, w, r)
	})
	first := rig.send(t, "a", nil, "alice", "located")
	again := rig.send(t, "a", nil, "alice", "located")
	for name, response := range map[string]*httptest.ResponseRecorder{"first": first, "the replay": again} {
		if response.Header().Get("Location") != "/test/a/writes/1" || !strings.HasPrefix(response.Header().Get("Content-Type"), "application/json") {
			t.Fatalf("%s: headers %v, want the handler's Location and Content-Type", name, response.Header())
		}
	}
	if !replayed(again) || again.Header().Get(contracts.IdempotencyKeyHeader) != "located" {
		t.Fatalf("the replay: headers %v, want it replayed under its key", again.Header())
	}
}

// A write that committed its recovery point and then answered a refusal - a delivery Dispatch could
// not record, say - is replayed as the resource it made, and nothing of the refusal's body is
// merged into it: only the members a write's answer carries beside the resource (its advice) are
// ever kept from the first answer.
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

// A replay that reads a recovered create's resource again (writeRefreshed) answers the audience its
// first answer stored read again, and keeps one that answer called unknown: the events that answer
// named need not be every event the write reached its audience through, so a known audience read
// from them alone would tell the client those events' recipients, or nobody, were all it reached.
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

// request_keys holds its rows to their states: an answered key holds no lease, and nothing of an
// answer is stored without its status.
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

// Every route the keyed layer's side tables name is a route the server registers and keys
// (keyedMethod): a pattern spelled wrong would silently turn its rule off.
func TestEveryKeyedRouteTableNamesARoute(t *testing.T) {
	t.Parallel()
	registered := map[string]bool{}
	for _, route := range (&server{}).routes() {
		if keyedMethod(route) {
			registered[route.Method+" "+route.Pattern] = true
		}
	}
	tables := map[string][]string{}
	for route := range answerHoldsSecret {
		tables["answerHoldsSecret"] = append(tables["answerHoldsSecret"], route)
	}
	for route := range keyedRereads {
		tables["keyedRereads"] = append(tables["keyedRereads"], route)
	}
	for route := range keyedUploads {
		tables["keyedUploads"] = append(tables["keyedUploads"], route)
	}
	tables["handoffWriteRoute"] = []string{handoffWriteRoute}
	tables["markdownRoundTripRoute"] = []string{markdownRoundTripRoute}
	tables["fileRoundTripRoute"] = []string{fileRoundTripRoute}
	for table, routes := range tables {
		for _, route := range routes {
			if !registered[route] {
				t.Errorf("%s names %q, which is no registered route the server keys", table, route)
			}
		}
	}
}
