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

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// keyedBookkeepingKey is alice's key, the one every case of
// TestKeyedBookkeepingWaitsForItsRowsOnTheServerClock holds.
const keyedBookkeepingKey = "held-bookkeeping"

// keyedBookkeepingSeed inserts alice's key as a claim leaves it: attempt 1, leased now, with no
// answer, no recovery point and no committed mark.
const keyedBookkeepingSeed = `
	insert into request_keys (login, idempotency_key, request_digest, method, path)
	values ('alice', $1, 'digest', 'POST', '/test/a/writes')
`

// keyedBookkeepingEnd is what one bookkeeping operation returned: claimRequestKey's claim and
// whether it answered the request itself, and the zero value for the settlement and the release.
type keyedBookkeepingEnd struct {
	claim    requestKeyClaim
	answered bool
}

// keyedBookkeepingOperation is one of the keyed layer's three bookkeeping operations, as
// TestKeyedBookkeepingWaitsForItsRowsOnTheServerClock runs it. seed commits the row the operation
// finds, and is nil where it finds none; hold takes, in holder, the lock that the operation's
// statement waits on; call runs the operation for request, whose client has gone away. freed reads
// what the operation did once the key was released before its deadline. expired reads what it
// answered once its deadline came with the key still held, and is nil where the row alone tells.
type keyedBookkeepingOperation struct {
	name    string
	seed    func(t *testing.T, database *store.Store)
	hold    func(t *testing.T, holder pgx.Tx)
	call    func(served *server, response *httptest.ResponseRecorder, request *http.Request) keyedBookkeepingEnd
	freed   func(t *testing.T, database *store.Store, end keyedBookkeepingEnd, response *httptest.ResponseRecorder)
	expired func(t *testing.T, end keyedBookkeepingEnd, response *httptest.ResponseRecorder)
}

// The keyed layer's bookkeeping - the claim before the handler, and the settlement or the release
// of the key after it - runs on past a client that went away, bounded by keyedBookkeeping on the
// server's clock. Each case holds the request_keys row its operation writes, cancels the client's
// context, and starts the operation on a store of one connection, so the wait for that
// connection's backend to queue behind the hold (WaitForQueuedBehind) watches that call alone, and
// a call that returns before it queues fails. The operation arms its deadline before its statement,
// so once its backend has queued the deadline is already pending on the fake standing still, and
// the case reads it there at once: a deadline on another clock is never pending on the fake, and
// waiting for one would only delay that failure to the test binary's deadline.
//
// In the freed cases the holder releases the key, the operation makes its write, and its end
// cancels its deadline, so nothing is left pending on the fake. In the expired cases the fake moves
// to the deadline while the key is still held, and the operation ends without its write. pgx then
// cancels the backend's statement with a CancelRequest that can reach the server before or after
// the call has returned, so the holder keeps the key until that backend has left the queue, and the
// row is read again after the holder's rollback: a statement that still waited then would have made
// its write.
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

// runKeyedBookkeepingCase runs the case name of TestKeyedBookkeepingWaitsForItsRowsOnTheServerClock:
// operation with its key held, then the key released before the operation's deadline or, where
// expire is set, the server's clock moved to that deadline with the key still held.
func runKeyedBookkeepingCase(t *testing.T, name string, operation keyedBookkeepingOperation, expire bool) {
	ctx := context.Background()
	fake := clocktest.New(fakeClockEpoch)
	deadline := fakeClockEpoch.Add(keyedBookkeeping)
	database := storetest.Open(t)
	// The operation runs on a request store of one connection, whose backend is the one the wait
	// watches (requestBackend).
	oneConnection, _ := oneConnectionStore(t, Deps{System: database})
	callStore := testDeps(t, oneConnection).Store
	pid := requestBackend(t, callStore)
	served := directServer(Deps{Store: callStore, System: database, Clock: fake})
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

	// The request is alice's, under the viewer her browser resolves to, as the keyed layer's
	// statements run on the request store under the caller's viewer.
	client, cancel := context.WithCancel(store.WithViewer(ctx, personViewer(t, database, "alice")))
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

// keyedBookkeepingOperations is the claim, the settlement and the release, each as
// TestKeyedBookkeepingWaitsForItsRowsOnTheServerClock runs it.
func keyedBookkeepingOperations() []keyedBookkeepingOperation {
	seed := func(t *testing.T, database *store.Store) {
		t.Helper()
		if _, err := database.Pool.Exec(context.Background(), keyedBookkeepingSeed, keyedBookkeepingKey); err != nil {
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
	seeded := requestKeyClaim{login: "alice", key: keyedBookkeepingKey, attempt: 1}
	return []keyedBookkeepingOperation{
		{
			name: "claim",
			// An uncommitted insert of the same key holds the claim's insert on the key's unique
			// index until the holder ends; its rollback leaves the claim free to insert the key.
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
			// its own goes through writeAuthenticationError to writeHandlerError: a 500 INTERNAL.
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

// requestKeyRow is the row of alice's key in database, every column of it as one JSON text, or ""
// where the key has no row.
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

// requireRequestKeyRow fails t unless alice's key holds the row it held before the operation ran
// (requestKeyRow): no row where it held none, and every column as it was.
func requireRequestKeyRow(t *testing.T, database *store.Store, before, when string) {
	t.Helper()
	if row := requestKeyRow(t, database); row != before {
		t.Errorf("%s: the key holds %q, want %q, as before the call", when, row, before)
	}
}
