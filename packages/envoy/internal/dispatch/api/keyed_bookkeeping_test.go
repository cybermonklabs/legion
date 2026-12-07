package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Each bookkeeping operation waits on its own request_keys row past the wall-clock allowance,
// while the server's fake clock stands still. A loaded machine must not end that work early:
// after the hold is released, the claim exists, the answer is stored, or the key is deleted.
// Each call has a one-connection store, so only its own backend can satisfy the lock wait.
func TestKeyedBookkeepingWaitsForItsRowsOnTheServerClock(t *testing.T) {
	t.Parallel()
	for _, operation := range []string{"claim", "settlement", "release"} {
		t.Run(operation, func(t *testing.T) {
			t.Parallel()
			epoch := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
			fake := clocktest.New(epoch)
			_, database, deps := newTestServer(t, testServerOptions{clock: fake})
			callStore, pid := oneConnectionStore(t, deps)
			deps.Store = callStore
			served := directServer(deps)
			ctx := context.Background()
			const key = "held-bookkeeping"
			const seed = `
				insert into request_keys (login, idempotency_key, request_digest, method, path)
				values ('alice', 'held-bookkeeping', 'digest', 'POST', '/test/a/writes')
			`
			if operation != "claim" {
				if _, err := database.Pool.Exec(ctx, seed); err != nil {
					t.Fatalf("seed the key: %v", err)
				}
			}
			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(ctx) }()
			if operation == "claim" {
				// An uncommitted insert holds the claim's unique-index check. Rolling it back
				// below leaves the claim free to insert the key itself.
				if _, err := holder.Exec(ctx, seed); err != nil {
					t.Fatalf("hold the claim's key: %v", err)
				}
			} else {
				var held string
				if err := holder.QueryRow(ctx, `
					select idempotency_key from request_keys
					where login = 'alice' and idempotency_key = $1 for update
				`, key).Scan(&held); err != nil {
					t.Fatalf("hold the %s's key: %v", operation, err)
				}
			}
			// Client cancellation must still be detached, independently of the clock used
			// for the bookkeeping deadline.
			client, cancel := context.WithCancel(ctx)
			cancel()
			request := httptest.NewRequestWithContext(client, http.MethodPost, "/test/a/writes", nil)
			response := httptest.NewRecorder()
			claim := requestKeyClaim{login: "alice", key: key, attempt: 1}
			var answered bool
			finished := make(chan struct{})
			go func() {
				defer close(finished)
				switch operation {
				case "claim":
					claim, answered = served.claimRequestKey(response, request, "alice", key, "digest", keyedRoute{})
				case "settlement":
					answer := &keyedAnswer{w: response}
					answer.Header().Set("Content-Type", "text/plain")
					answer.WriteHeader(http.StatusCreated)
					_, _ = answer.Write([]byte("kept answer"))
					served.settleRequestKey(client, request, claim, answer, true)
				case "release":
					served.releaseRequestKey(client, claim)
				}
			}()
			if _, early := storetest.WaitForQueuedBehind(t, holder, pid, finished); early {
				t.Fatalf("%s returned before its backend queued behind its held key", operation)
			}
			testwait.Span(t, keyedBookkeeping+300*time.Millisecond,
				"The defect is a deadline on the machine's clock while the server's clock stands still. "+
					"The hold must outlast keyedBookkeeping and pgx's asynchronous delivery of cancellation; "+
					"neither the fake clock nor a later database write proves that wall-clock span, and synctest cannot reach the PostgreSQL socket.")
			if now := fake.Now(); !now.Equal(epoch) {
				t.Fatalf("the server clock moved from %v to %v during the hold", epoch, now)
			}
			select {
			case <-finished:
				t.Errorf("%s bookkeeping returned while its key was held and the server clock had not moved", operation)
			default:
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("release the %s's key: %v", operation, err)
			}
			testwait.Receive(t, operation+" to finish once its key is released", finished)
			switch operation {
			case "claim":
				if answered || claim.attempt != 1 {
					t.Errorf("claim after the hold: answered=%t attempt=%d status=%d body=%s, want a new claim",
						answered, claim.attempt, response.Code, response.Body.String())
				}
				var digest string
				var attempt int
				var leased bool
				if err := database.Pool.QueryRow(ctx, `
					select request_digest, attempt, leased_at is not null from request_keys
					where login = 'alice' and idempotency_key = $1
				`, key).Scan(&digest, &attempt, &leased); err != nil {
					t.Fatalf("claim bookkeeping database result: %v", err)
				}
				if digest != "digest" || attempt != 1 || !leased {
					t.Errorf("claim bookkeeping database result: digest=%q attempt=%d leased=%t, want digest, 1, true", digest, attempt, leased)
				}
			case "settlement":
				var stored bool
				if err := database.Pool.QueryRow(ctx, `
					select coalesce(status = $2 and response = $3 and headers->'Content-Type'->>0 = 'text/plain'
					       and leased_at is null, false)
					from request_keys where login = 'alice' and idempotency_key = $1
				`, key, http.StatusCreated, []byte("kept answer")).Scan(&stored); err != nil {
					t.Fatalf("settlement bookkeeping database result: %v", err)
				}
				if !stored {
					t.Error("settlement bookkeeping database result: want the 201, header and body stored and the lease released")
				}
			case "release":
				var exists bool
				if err := database.Pool.QueryRow(ctx, `
					select exists (select 1 from request_keys where login = 'alice' and idempotency_key = $1)
				`, key).Scan(&exists); err != nil {
					t.Fatalf("release bookkeeping database result: %v", err)
				}
				if exists {
					t.Error("release bookkeeping database result: want the uncommitted key deleted")
				}
			}
		})
	}
}
