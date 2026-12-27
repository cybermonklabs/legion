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
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const keyedBookkeepingKey = "held-bookkeeping"

const keyedBookkeepingSeed = `
	insert into request_keys (login, idempotency_key, request_digest, method, path)
	values ('alice', $1, 'digest', 'POST', '/test/a/writes')
`

type keyedBookkeepingEnd struct {
	claim    requestKeyClaim
	answered bool
}

type keyedBookkeepingOperation struct {
	name    string
	seed    func(t *testing.T, database *store.Store)
	hold    func(t *testing.T, holder pgx.Tx)
	call    func(served *server, response *httptest.ResponseRecorder, request *http.Request, seeded requestKeyClaim) keyedBookkeepingEnd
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
	var seeded requestKeyClaim
	if operation.seed != nil {
		operation.seed(t, database)
		seeded = requestKeyClaimOf(t, database, "alice", keyedBookkeepingKey)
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
	go func() { finished <- operation.call(served, response, request, seeded) }()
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
	return []keyedBookkeepingOperation{
		{
			name: "claim",
			hold: func(t *testing.T, holder pgx.Tx) {
				t.Helper()
				if _, err := holder.Exec(context.Background(), keyedBookkeepingSeed, keyedBookkeepingKey); err != nil {
					t.Fatalf("hold the claim's key: %v", err)
				}
			},
			call: func(served *server, response *httptest.ResponseRecorder, request *http.Request, _ requestKeyClaim) keyedBookkeepingEnd {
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
			call: func(served *server, response *httptest.ResponseRecorder, request *http.Request, seeded requestKeyClaim) keyedBookkeepingEnd {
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
			call: func(served *server, _ *httptest.ResponseRecorder, request *http.Request, seeded requestKeyClaim) keyedBookkeepingEnd {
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

func TestAClaimReachesNoRowOfAnotherHolderAtItsAttempt(t *testing.T) {
	t.Parallel()
	inTransaction := func(call func(ctx context.Context, tx pgx.Tx) error) func(*testing.T, *server, requestKeyClaim) bool {
		return func(t *testing.T, served *server, claim requestKeyClaim) bool {
			t.Helper()
			ctx := context.WithValue(t.Context(), requestKeyClaimKey{}, claim)
			tx, err := served.begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer tx.Rollback(context.WithoutCancel(ctx))
			if err := call(ctx, tx); errors.Is(err, errRequestKeyTakenOver) {
				return false
			} else if err != nil {
				t.Fatalf("call: %v", err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit: %v", err)
			}
			return true
		}
	}
	for _, statement := range []struct {
		name, row string
		reaches   func(t *testing.T, served *server, claim requestKeyClaim) bool
	}{
		{
			name: "lease renewal",
			row:  `leased_at = now() - interval '1 second'`,
			reaches: func(_ *testing.T, served *server, claim requestKeyClaim) bool {
				return served.renewRequestKey(claim)
			},
		},
		{
			name: "recovery point",
			row:  `leased_at = now()`,
			reaches: inTransaction(func(ctx context.Context, tx pgx.Tx) error {
				return recoveryHandle[definitionRecovery]{}.bind(ctx, tx, definitionRecovery{DefinitionID: "a"})
			}),
		},
		{
			name: "step of a status change",
			row:  `leased_at = now()`,
			reaches: inTransaction(func(ctx context.Context, tx pgx.Tx) error {
				claim, _ := ctx.Value(requestKeyClaimKey{}).(requestKeyClaim)
				batch := store.NewWriteBatch(ctx)
				var events []int64
				if err := queueStatusChangeStep(recoveryHandle[statusChangeRecovery]{}, &batch,
					&issueWriteCallStep{named: "TEST-1", claim: &claim}, []statusChangeEntry{{}}, nil, 0, false, nil, &events); err != nil {
					return err
				}
				return batch.Send(ctx, tx)
			}),
		},
		{
			name: "end of a status change",
			row:  `leased_at = now(), recovery = '{}'`,
			reaches: inTransaction(func(ctx context.Context, tx pgx.Tx) error {
				return markStatusChangeFinished(recoveryHandle[statusChangeRecovery]{}, ctx, tx, model.Issue{Key: "TEST-1"})
			}),
		},
		{
			name: "read of the recovery point",
			row:  `leased_at = now(), recovery = '{"definition_id": "a"}'`,
			reaches: func(t *testing.T, served *server, claim requestKeyClaim) bool {
				raw, err := readRequestKeyRecovery(t.Context(), served.deps.Store.Pool, claim)
				if err != nil && !errors.Is(err, pgx.ErrNoRows) {
					t.Fatalf("read the recovery point: %v", err)
				}
				return len(raw) != 0
			},
		},
	} {
		t.Run(statement.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			served := directServer(Deps{Store: database})
			if _, err := database.Pool.Exec(t.Context(), keyedBookkeepingSeed, keyedBookkeepingKey); err != nil {
				t.Fatalf("seed the key: %v", err)
			}
			if _, err := database.Pool.Exec(t.Context(), `update request_keys set `+statement.row); err != nil {
				t.Fatalf("set up the holder's row: %v", err)
			}
			holder := requestKeyClaimOf(t, database, "alice", keyedBookkeepingKey)
			other := holder
			other.holder--
			before := requestKeyRow(t, database)
			if statement.reaches(t, served, other) {
				t.Errorf("a claim of attempt %d reached the row of another holder at the same attempt", other.attempt)
			}
			requireRequestKeyRow(t, database, before, "after the other claim's call")
			if !statement.reaches(t, served, holder) {
				t.Error("the row's own holder did not reach it")
			}
		})
	}
}
