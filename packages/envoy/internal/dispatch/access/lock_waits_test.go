package access

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// Each lock an access write takes waits for its holder past the role's default statement_timeout
// and gives its transaction back the bound in force before, as every take of the advisory lock
// registry that waits does (advisorystore's lockwait.go): another write of the same group,
// channel list, owner or person's sessions holds it through its whole transaction
// (storetest.RequireLockWaitsPastTheRolesDefault).
func TestTheAccessWritesLocksWaitPastTheRolesDefault(t *testing.T) {
	// Not parallel: RequireLockWaitsPastTheRolesDefault runs every statement under 200 ms.
	database := storetest.Open(t)
	group := func(ctx context.Context, tx pgx.Tx) error { return LockGroupName(ctx, tx, "operators") }
	owner := func(ctx context.Context, tx pgx.Tx) error { return roomForAGroup(ctx, tx, "owner@example.test") }
	reached := func(ctx context.Context, tx pgx.Tx) error {
		return store.RecordReachedProjects(ctx, tx, []string{"WAIT"}, []string{"reached@example.test"})
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "a group's name (LockGroupName)", Hold: group, Wait: group},
		{Name: "the Slack channels (lockSlackChannels)", Hold: lockSlackChannels, Wait: lockSlackChannels},
		{Name: "an owner's groups (roomForAGroup)", Hold: owner, Wait: owner},
		{Name: "a person's sessions (store.RecordReachedProjects)", Hold: reached, Wait: reached},
	})
}

// TieSession takes its person's session-owner lock shared inside the one statement that writes
// the tie (advisorystore.Take.Embed), so the lock waits under the bound in force for that
// statement, as the write does, and no lift of the role's default reaches it. Behind a change
// that holds the person's sessions exclusive (store.RecordReachedProjects takes them so), a tie
// sent on a bare connection gives up at the role's default with SQLSTATE 57014 and writes no tie.
func TestATieOfASessionWaitsUnderItsStatementsBound(t *testing.T) {
	// Not parallel: it gives the role a default statement_timeout in the test's database.
	const login, roleDefault = "waits@example.test", time.Second
	ctx := context.Background()
	database := storetest.Open(t)
	storetest.SetRoleDefault(t, database, roleDefault)
	tie := storetest.SingleConnection(t, database)
	holding := storetest.Reopened(t, database, func(*pgxpool.Config) {})
	holder, err := holding.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the person's sessions: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if _, err := advisorystore.LockSessionOwners([]string{login}).Exec(ctx, holder); err != nil {
		t.Fatalf("hold %s's sessions: %v", login, err)
	}
	var pid uint32
	if err := tie.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the tie's backend: %v", err)
	}

	started := time.Now()
	answered := make(chan error, 1)
	go func() { answered <- TieSession(ctx, tie.Pool, "ses_waits", login) }()
	if err, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
		t.Fatalf("the tie answered %v before it queued behind the held session-owner lock", err)
	}
	// A wait the statement's bound did not end waits for the holder, which lets the lock go only at
	// the end of the test.
	select {
	case err = <-answered:
	case <-time.After(3 * roleDefault):
		t.Fatalf("the tie still waits behind the held session-owner lock after %s, want SQLSTATE 57014 at its statement's bound of %s", time.Since(started), roleDefault)
	}
	waited := time.Since(started)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "57014" {
		t.Fatalf("the tie answered %v after %s behind the held lock, want SQLSTATE 57014 at its statement's bound of %s", err, waited, roleDefault)
	}
	if waited < roleDefault {
		t.Fatalf("the tie's wait ended after %s, before its statement's bound of %s", waited, roleDefault)
	}
	var count int
	if err := database.Pool.QueryRow(ctx, `select count(*) from session_owners where session_id = 'ses_waits'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("session_owners holds %d ties of ses_waits (%v), want none", count, err)
	}
}
