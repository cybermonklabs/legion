package access

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestASessionsTieWaitsForItsPersonsLockOutsideItsTransaction: another session holds the person's
// SessionOwnerLock exclusive, as a change that takes a project from that person does
// (accessrule.RecordReachedProjects), for storetest.HeldWaitSpan once the tie's backend queues
// behind it. Every sample of that backend shows it waiting on the shared hold's statement with no
// transaction older than storetest.HeldWaitTransactionBound, and the wait and the tie's insert run
// in different virtualtransactions. Once the lock is let go the tie is recorded.
//
//nolint:paralleltest // it holds HeldWaitTransactionBound, a wall-clock bound of 2.25 s, over a hold of 5.5 s.
func TestASessionsTieWaitsForItsPersonsLockOutsideItsTransaction(t *testing.T) {
	database := storetest.Open(t)
	const login = "carol@example.com"
	exclusive := sessionOwnerKey(login)
	held := storetest.HeldWaitLock{
		Take: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, exclusive.Xact, exclusive.Args...)
			return err
		},
		Statement: sessionOwnerSharedKey(login).Session,
	}.Writing("session_owners")
	tieErr, samples := storetest.HoldPastTries(t, database, 0, held, func() error {
		return TieSession(context.Background(), database.Pool, "ses_held", login)
	})
	samples.RequireOutside(t, held.Statement)
	if tieErr != nil {
		t.Fatalf("tie the session once the lock was let go: %v", tieErr)
	}
	var tied int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from session_owners where session_id = 'ses_held' and login = $1`, login).Scan(&tied); err != nil || tied != 1 {
		t.Fatalf("%d ties of the session to %s, %v; want the one", tied, login, err)
	}
}
