package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const keyedBookkeepingKey = "held-bookkeeping"

const keyedBookkeepingSeed = `
	insert into request_keys (login, idempotency_key, request_digest, method, path)
	values ('alice', $1, 'digest', 'POST', '/test/a/writes')
`

func readSeededRequestKeyClaim(t *testing.T, database *store.Store, login, key string, attempt int) requestKeyClaim {
	t.Helper()
	claim := requestKeyClaim{login: login, key: key, attempt: attempt}
	if err := database.Pool.QueryRow(t.Context(), `
		select created_at from request_keys where login = $1 and idempotency_key = $2
	`, login, key).Scan(&claim.createdAt); err != nil {
		t.Fatalf("read the seeded key generation: %v", err)
	}
	return claim
}

func TestExpiredReportClaimCannotBindOrReleaseItsReplacement(t *testing.T) {
	t.Parallel()
	_, database, deps := newTestServer(t, testServerOptions{})
	ctx := t.Context()
	const key = "recreated-report-key"
	seed := func(digest string, age time.Duration) requestKeyClaim {
		t.Helper()
		claim := requestKeyClaim{login: "alice", key: key, attempt: 2}
		err := database.Pool.QueryRow(ctx, `
			insert into request_keys (login, idempotency_key, request_digest, method, path, attempt, created_at)
			values ($1, $2, $3, 'PUT', '/api/v2/issues/A-1/runs/1/reports', 2, now() - make_interval(secs => $4))
			returning created_at`, claim.login, key, digest, age.Seconds()).Scan(&claim.createdAt)
		if err != nil {
			t.Fatalf("seed the report claim: %v", err)
		}
		return claim
	}
	original := seed("old report digest", 48*time.Hour)
	deleted, err := database.Pool.Exec(ctx, `
		delete from request_keys where login = $1 and idempotency_key = $2 and `+requestKeyExpired("$3")+`
	`, original.login, key, (24 * time.Hour).Seconds())
	if err != nil || deleted.RowsAffected() != 1 {
		t.Fatalf("expire the original claim: %v (%v)", deleted, err)
	}
	replacement := seed("new report digest", 0)
	if original.createdAt.Equal(replacement.createdAt) {
		t.Fatal("the replacement has the original generation")
	}
	served := directServer(deps)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	stale := context.WithValue(ctx, requestKeyClaimKey{}, original)
	if err := (recoveryHandle[runReportRecovery]{}).bind(stale, tx, runReportRecovery{Receipt: "old"}); !errors.Is(err, errRequestKeyTakenOver) {
		t.Fatalf("the expired claim bound the replacement key: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if served.renewRequestKey(original) {
		t.Fatal("the expired claim renewed the replacement key")
	}
	served.releaseRequestKey(ctx, original)
	if !served.renewRequestKey(replacement) {
		t.Fatal("the current claim could not renew after the expired claim released")
	}
}

type keyedBookkeepingEnd struct {
	claim    requestKeyClaim
	answered bool
}

type keyedBookkeepingOperation struct {
	name    string
	seed    func(t *testing.T, database *store.Store)
	hold    func(t *testing.T, holder pgx.Tx)
	call    func(served *server, response *httptest.ResponseRecorder, request *http.Request) keyedBookkeepingEnd
	freed   func(t *testing.T, database *store.Store, end keyedBookkeepingEnd, response *httptest.ResponseRecorder)
	expired func(t *testing.T, end keyedBookkeepingEnd, response *httptest.ResponseRecorder)
}

func TestKeyedBookkeepingWaitsForItsRowsOnTheServerClock(t *testing.T) {
	t.Parallel()
	for _, operation := range keyedBookkeepingOperations() {
		t.Run(operation.name, func(t *testing.T) {
			t.Parallel()
			for _, outcome := range []string{"freed", "expired"} {
				t.Run(outcome, func(t *testing.T) {
					t.Parallel()
					runKeyedBookkeepingCase(t, operation.name+"/"+outcome, operation, outcome == "expired")
				})
			}
		})
	}
}

func runKeyedBookkeepingCase(t *testing.T, name string, operation keyedBookkeepingOperation, expire bool) {
	ctx := context.Background()
	fake := clocktest.New(fakeClockEpoch)
	deadline := fakeClockEpoch.Add(keyedBookkeeping)
	database := storetest.Open(t)
	callStore, pid := oneConnectionStore(t, Deps{Store: database})
	served := directServer(Deps{Store: callStore, Clock: fake})
	if operation.seed != nil {
		operation.seed(t, database)
	}
	before := requestKeyRow(t, database)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("%s: begin the holder's transaction: %v", name, err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	operation.hold(t, holder)

	client, cancel := context.WithCancel(ctx)
	cancel()
	request := httptest.NewRequestWithContext(client, http.MethodPost, "/test/a/writes", nil)
	response := httptest.NewRecorder()
	finished := make(chan keyedBookkeepingEnd, 1)
	go func() { finished <- operation.call(served, response, request) }()
	if end, early := storetest.WaitForQueuedBehind(t, holder, pid, finished); early {
		t.Fatalf("%s returned before its backend queued behind the held key: answered=%t attempt=%d status=%d",
			name, end.answered, end.claim.attempt, response.Code)
	}
	if armed, arms := fake.Armed(), fake.Arms(); len(armed) != 1 || !armed[0].Equal(deadline) || arms != 1 {
		t.Fatalf("%s: want one bookkeeping deadline armed on the server clock, at %s after one arm; it holds %v after %d arm(s)",
			name, deadline.Format(time.RFC3339Nano), armed, arms)
	}

	if !expire {
		if err := holder.Rollback(ctx); err != nil {
			t.Fatalf("%s: release the held key: %v", name, err)
		}
		end := testwait.Receive(t, name+" to end once its key was released", finished)
		if armed, arms := fake.Armed(), fake.Arms(); len(armed) != 0 || arms != 1 {
			t.Errorf("%s: its bookkeeping deadline is still pending on the server clock after the call ended: it holds %v after %d arm(s)",
				name, armed, arms)
		}
		operation.freed(t, database, end, response)
		return
	}

	fake.Set(deadline)
	end := testwait.Receive(t, name+" to end once the server clock reached its bookkeeping deadline", finished)
	if operation.expired != nil {
		operation.expired(t, end, response)
	}
	requireRequestKeyRow(t, database, before, name+" ended at its deadline with its key still held")
	testwait.Until(t, fmt.Sprintf("backend %d of %s to leave the queue behind the held key", pid, name), func() (bool, bool) {
		queued, err := storetest.QueuedBehind(ctx, holder, pid)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return queued, !queued
	})
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("%s: release the held key: %v", name, err)
	}
	requireRequestKeyRow(t, database, before, name+" after the holder's rollback")
}

func keyedBookkeepingOperations() []keyedBookkeepingOperation {
	seededAt := time.Now().UTC().Truncate(time.Microsecond)
	seed := func(t *testing.T, database *store.Store) {
		t.Helper()
		if _, err := database.Pool.Exec(context.Background(), `
			insert into request_keys (login, idempotency_key, request_digest, method, path, created_at)
			values ('alice', $1, 'digest', 'POST', '/test/a/writes', $2)
		`, keyedBookkeepingKey, seededAt); err != nil {
			t.Fatalf("seed the key: %v", err)
		}
	}
	lockSeed := func(t *testing.T, holder pgx.Tx) {
		t.Helper()
		var held string
		if err := holder.QueryRow(context.Background(), `
			select idempotency_key from request_keys
			where login = 'alice' and idempotency_key = $1 for update
		`, keyedBookkeepingKey).Scan(&held); err != nil {
			t.Fatalf("lock the seeded key: %v", err)
		}
	}
	seeded := requestKeyClaim{login: "alice", key: keyedBookkeepingKey, attempt: 1, createdAt: seededAt}
	return []keyedBookkeepingOperation{
		{
			name: "claim",
			hold: func(t *testing.T, holder pgx.Tx) {
				t.Helper()
				if _, err := holder.Exec(context.Background(), keyedBookkeepingSeed, keyedBookkeepingKey); err != nil {
					t.Fatalf("hold the claim's key: %v", err)
				}
			},
			call: func(served *server, response *httptest.ResponseRecorder, request *http.Request) keyedBookkeepingEnd {
				claim, answered := served.claimRequestKey(response, request, "alice", keyedBookkeepingKey, "digest", keyedRoute{})
				return keyedBookkeepingEnd{claim: claim, answered: answered}
			},
			freed: func(t *testing.T, database *store.Store, end keyedBookkeepingEnd, response *httptest.ResponseRecorder) {
				t.Helper()
				if end.answered || end.claim.attempt != 1 {
					t.Errorf("claim/freed: answered=%t attempt=%d status=%d body=%s, want the key claimed at attempt 1",
						end.answered, end.claim.attempt, response.Code, response.Body.String())
				}
				var digest string
				var attempt int
				var leased bool
				if err := database.Pool.QueryRow(context.Background(), `
					select request_digest, attempt, leased_at is not null from request_keys
					where login = 'alice' and idempotency_key = $1
				`, keyedBookkeepingKey).Scan(&digest, &attempt, &leased); err != nil {
					t.Fatalf("claim/freed: read the claimed key: %v", err)
				}
				if digest != "digest" || attempt != 1 || !leased {
					t.Errorf("claim/freed: the key holds digest=%q attempt=%d leased=%t, want digest, 1, true", digest, attempt, leased)
				}
			},
			// The failed insert is answered through refuseKeyed, which for a route with no refusal of
			expired: func(t *testing.T, end keyedBookkeepingEnd, response *httptest.ResponseRecorder) {
				t.Helper()
				if !end.answered || end.claim.attempt != 0 || response.Code != http.StatusInternalServerError ||
					responseCode(t, response) != "INTERNAL" {
					t.Errorf("claim/expired: answered=%t attempt=%d status=%d body=%s, want the request answered 500 INTERNAL with no claim",
						end.answered, end.claim.attempt, response.Code, response.Body.String())
				}
			},
		},
		{
			name: "settlement",
			seed: seed,
			hold: lockSeed,
			call: func(served *server, response *httptest.ResponseRecorder, request *http.Request) keyedBookkeepingEnd {
				answer := &keyedAnswer{w: response}
				answer.Header().Set("Content-Type", "text/plain")
				answer.WriteHeader(http.StatusCreated)
				_, _ = answer.Write([]byte("kept answer"))
				served.settleRequestKey(request.Context(), request, seeded, answer, true, false)
				return keyedBookkeepingEnd{}
			},
			freed: func(t *testing.T, database *store.Store, _ keyedBookkeepingEnd, _ *httptest.ResponseRecorder) {
				t.Helper()
				var status *int
				var contentType *string
				var body []byte
				var leased bool
				if err := database.Pool.QueryRow(context.Background(), `
					select status, headers->'Content-Type'->>0, response, leased_at is not null from request_keys
					where login = 'alice' and idempotency_key = $1
				`, keyedBookkeepingKey).Scan(&status, &contentType, &body, &leased); err != nil {
					t.Fatalf("settlement/freed: read the settled key: %v", err)
				}
				if status == nil || *status != http.StatusCreated || contentType == nil || *contentType != "text/plain" ||
					string(body) != "kept answer" || leased {
					t.Errorf("settlement/freed: the key holds status=%v Content-Type=%v response=%q leased=%t, want 201, text/plain, the kept answer and no lease",
						status, contentType, body, leased)
				}
			},
		},
		{
			name: "release",
			seed: seed,
			hold: lockSeed,
			call: func(served *server, _ *httptest.ResponseRecorder, request *http.Request) keyedBookkeepingEnd {
				served.releaseRequestKey(request.Context(), seeded)
				return keyedBookkeepingEnd{}
			},
			freed: func(t *testing.T, database *store.Store, _ keyedBookkeepingEnd, _ *httptest.ResponseRecorder) {
				t.Helper()
				if row := requestKeyRow(t, database); row != "" {
					t.Errorf("release/freed: the key holds %s, want it deleted", row)
				}
			},
		},
	}
}

func requestKeyRow(t *testing.T, database *store.Store) string {
	t.Helper()
	var row string
	err := database.Pool.QueryRow(context.Background(), `
		select to_jsonb(k)::text from request_keys k where login = 'alice' and idempotency_key = $1
	`, keyedBookkeepingKey).Scan(&row)
	if errors.Is(err, pgx.ErrNoRows) {
		return ""
	}
	if err != nil {
		t.Fatalf("read the key's row: %v", err)
	}
	return row
}

func requireRequestKeyRow(t *testing.T, database *store.Store, before, when string) {
	t.Helper()
	if row := requestKeyRow(t, database); row != before {
		t.Errorf("%s: the key holds %q, want %q, as before the call", when, row, before)
	}
}
