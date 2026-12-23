package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestACommandBarRunsCreateWaitsForItsPersonsLockOutsideItsTransaction: another session holds the
// lock of alice's runs (goingrun.PersonKey), as another create of hers does, for
// storetest.HeldWaitSpan once the create's backend queues behind it. Every sample of that backend
// shows it waiting on the hold's statement with no transaction older than
// storetest.HeldWaitTransactionBound, and the wait and the run's insert run in different
// virtualtransactions. Once the lock is let go the run is created.
//
//nolint:paralleltest // it holds HeldWaitTransactionBound, a wall-clock bound of 2.25 s, over a hold of 5.5 s.
func TestACommandBarRunsCreateWaitsForItsPersonsLockOutsideItsTransaction(t *testing.T) {
	handler, database := newTestHandlerWithStore(t)
	key := goingrun.PersonKey("alice")
	held := storetest.HeldWaitLock{
		Take: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, key.Xact, key.Args...)
			return err
		},
		Statement: key.Session,
	}.Writing("going_runs")
	created, samples := storetest.HoldPastTries(t, database, 0, held, func() *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodPost, commandBarRuns, map[string]string{"words": "What changed?"}, "alice")
	})
	samples.RequireOutside(t, held.Statement)
	if created.Code != http.StatusCreated {
		t.Fatalf("create the run once the lock was let go: status=%d body=%s", created.Code, created.Body)
	}
}
