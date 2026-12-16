package access

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestASwitchToPrivateRunsOnlyUnderReadCommitted: record_project_made_private takes the
// listed-projects lock and reads the token lists in a later statement, which sees a list committed
// while it waited only under READ COMMITTED. So a switch of PUB to private in a REPEATABLE READ
// transaction is refused at its commit (object_not_in_prerequisite_state, 55000), and PUB stays
// public; the same switch under READ COMMITTED commits.
//
// Control: drop the isolation check from the function (both copies), and the REPEATABLE READ
// switch commits.
func TestASwitchToPrivateRunsOnlyUnderReadCommitted(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatalf("begin a REPEATABLE READ switch: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `update projects set visibility = 'private' where key = 'PUB'`); err != nil {
		t.Fatalf("make PUB private: %v", err)
	}
	err = tx.Commit(ctx)
	var refusal *pgconn.PgError
	if !errors.As(err, &refusal) || refusal.Code != "55000" {
		t.Fatalf("committing a REPEATABLE READ switch of PUB to private answered %v, want object_not_in_prerequisite_state (55000)", err)
	}
	var visibility string
	if err := database.Pool.QueryRow(ctx, `select visibility from projects where key = 'PUB'`).Scan(&visibility); err != nil {
		t.Fatalf("read PUB's visibility: %v", err)
	}
	if visibility != "public" {
		t.Fatalf("after the refused switch PUB is %s, want public", visibility)
	}
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'PUB'`); err != nil {
		t.Fatalf("the same switch under READ COMMITTED: %v", err)
	}
}

// reachedPair is whether session_reached_projects holds (session, project).
func reachedPair(t *testing.T, database *store.Store, session, project string) bool {
	t.Helper()
	var held bool
	if err := database.Pool.QueryRow(context.Background(), `
		select exists (select 1 from session_reached_projects where session_id = $1 and project_key = $2)
	`, session, project).Scan(&held); err != nil {
		t.Fatalf("read whether %s reached %s: %v", session, project, err)
	}
	return held
}

// TestASwitchToPrivateRecordsEachSessionWhoseTokenListedIt: a session whose broker-issued token
// listed PUB while it was public (RecordListedProjects) is recorded as having reached PUB by the
// switch of PUB to private itself, an SQL statement alone, with no request of the session after
// it. A session whose list does not name PUB is not. The list records only keys a project holds,
// and answers them.
//
// Control: drop the list arm of record_project_made_private (migration
// 20261216085345_session_listed_projects), and ses_listed is not recorded.
func TestASwitchToPrivateRecordsEachSessionWhoseTokenListedIt(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	held, err := RecordListedProjects(ctx, database.Pool, "ses_listed", []string{"PUB", "OTHER", "NONE"})
	if err != nil {
		t.Fatalf("record ses_listed's list: %v", err)
	}
	if want := []string{"OTHER", "PUB"}; !slices.Equal(held, want) {
		t.Errorf("recording ses_listed's list answered %v, want the keys a project holds %v", held, want)
	}
	if _, err := RecordListedProjects(ctx, database.Pool, "ses_other", []string{"OTHER"}); err != nil {
		t.Fatalf("record ses_other's list: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'PUB'`); err != nil {
		t.Fatalf("make PUB private: %v", err)
	}
	if !reachedPair(t, database, "ses_listed", "PUB") {
		t.Errorf("after PUB turned private, ses_listed, whose token listed PUB, has not reached it")
	}
	if reachedPair(t, database, "ses_other", "PUB") {
		t.Errorf("after PUB turned private, ses_other, whose token did not list PUB, has reached it")
	}
}

// TestAListThatWaitsForASwitchRecordsItsReach: a switch of PUB to private whose trigger has run
// (set immediate, so it runs before the commit, as at the commit) holds the listed-projects lock;
// a list naming PUB waits for the switch to commit, and the reach the request sends after it reads
// PUB as private and records it.
//
// Controls: drop the lock from RecordListedProjects, and the list answers before it queues; send
// the reach in the list's own statement, and it reads PUB as public and records nothing.
func TestAListThatWaitsForASwitchRecordsItsReach(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	switching, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the switch: %v", err)
	}
	defer func() { _ = switching.Rollback(ctx) }()
	if _, err := switching.Exec(ctx, `set constraints all immediate`); err != nil {
		t.Fatalf("run the switch's trigger at its statement: %v", err)
	}
	if _, err := switching.Exec(ctx, `update projects set visibility = 'private' where key = 'PUB'`); err != nil {
		t.Fatalf("make PUB private: %v", err)
	}
	listing, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the list's connection: %v", err)
	}
	defer listing.Release()
	listPID := listing.Conn().PgConn().PID()
	listed := make(chan error, 1)
	go func() {
		_, err := RecordListedProjects(ctx, listing, "ses_late", []string{"PUB"})
		listed <- err
	}()
	if answer, early := storetest.WaitForQueuedBehind(t, switching, listPID, listed); early {
		t.Fatalf("the list answered %v before it queued behind the switch of PUB", answer)
	}
	if err := switching.Commit(ctx); err != nil {
		t.Fatalf("commit the switch: %v", err)
	}
	if err := <-listed; err != nil {
		t.Fatalf("record ses_late's list: %v", err)
	}
	if reachedPair(t, database, "ses_late", "PUB") {
		t.Fatalf("the switch recorded ses_late, whose list it could not have read")
	}
	if err := RecordListedReach(ctx, database.Pool, "ses_late", []string{"PUB"}); err != nil {
		t.Fatalf("record ses_late's reach: %v", err)
	}
	if !reachedPair(t, database, "ses_late", "PUB") {
		t.Errorf("after its list waited for the switch of PUB, ses_late's reach did not record PUB")
	}
}

// TestASwitchThatWaitsForAListRecordsIt: a list naming ALSO, in a transaction still open, holds
// the listed-projects lock shared; a switch of ALSO to private waits at its commit for the list to
// commit, and then records ses_open, whose list it reads, as having reached ALSO.
//
// Controls: drop the lock from the switch's trigger, and the switch commits before it queues;
// read the lists before the lock, and ses_open is not recorded.
func TestASwitchThatWaitsForAListRecordsIt(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('ALSO', 'Also', 'olga@example.com')`); err != nil {
		t.Fatalf("seed a public project: %v", err)
	}
	listing, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the list: %v", err)
	}
	defer func() { _ = listing.Rollback(ctx) }()
	if _, err := RecordListedProjects(ctx, listing, "ses_open", []string{"ALSO"}); err != nil {
		t.Fatalf("record ses_open's list: %v", err)
	}
	switching, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the switch of ALSO: %v", err)
	}
	defer func() { _ = switching.Rollback(ctx) }()
	switchPID := switching.Conn().PgConn().PID()
	if _, err := switching.Exec(ctx, `update projects set visibility = 'private' where key = 'ALSO'`); err != nil {
		t.Fatalf("make ALSO private: %v", err)
	}
	switched := make(chan error, 1)
	go func() { switched <- switching.Commit(ctx) }()
	if answer, early := storetest.WaitForQueuedBehind(t, listing, switchPID, switched); early {
		t.Fatalf("the switch of ALSO committed (%v) before it queued behind the open list of ALSO", answer)
	}
	if err := listing.Commit(ctx); err != nil {
		t.Fatalf("commit the list: %v", err)
	}
	if err := <-switched; err != nil {
		t.Fatalf("commit the switch of ALSO: %v", err)
	}
	if !reachedPair(t, database, "ses_open", "ALSO") {
		t.Errorf("the switch of ALSO, which waited for ses_open's list, did not record ses_open as having reached ALSO")
	}
}
