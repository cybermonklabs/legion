package access

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestASwitchToPrivateRecordsEachSessionWhoseTokenListedIt: a session whose broker-issued token
// listed PUB while it was public (RecordListedProjects) is recorded as having reached PUB by the
// switch of PUB to private itself, an SQL statement alone, with no request of the session after
// it: its credential still reads PUB. A session whose list does not name PUB is not.
//
// Control: drop the list arm of record_project_made_private (migration
// 20261216085345_session_listed_projects), and ses_listed is not recorded.
func TestASwitchToPrivateRecordsEachSessionWhoseTokenListedIt(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	if err := RecordListedProjects(ctx, database.Pool, "ses_listed", []string{"PUB", "OTHER"}); err != nil {
		t.Fatalf("record ses_listed's list: %v", err)
	}
	if err := RecordListedProjects(ctx, database.Pool, "ses_other", []string{"OTHER"}); err != nil {
		t.Fatalf("record ses_other's list: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'PUB'`); err != nil {
		t.Fatalf("make PUB private: %v", err)
	}
	reached := func(session string) bool {
		t.Helper()
		var held bool
		if err := database.Pool.QueryRow(ctx, `
			select exists (select 1 from session_reached_projects where session_id = $1 and project_key = 'PUB')
		`, session).Scan(&held); err != nil {
			t.Fatalf("read whether %s reached PUB: %v", session, err)
		}
		return held
	}
	if !reached("ses_listed") {
		t.Errorf("after PUB turned private, ses_listed, whose token listed PUB, has not reached it")
	}
	if reached("ses_other") {
		t.Errorf("after PUB turned private, ses_other, whose token did not list PUB, has reached it")
	}
}

// TestATokenListAndASwitchToPrivateAreOrdered: a list's insert (RecordListedProjects) and a
// switch's trigger (record_project_made_private) take the project's listed-projects lock, the
// list's shared and the switch's exclusive, so neither misses the other. A list inserted while a
// switch of its project holds the lock waits for the switch to commit; a switch that commits while
// a list holds the lock waits for the list to commit, and then reads it.
//
// Control: drop the lock from RecordListedProjects, and the list answers before it queues; drop
// it from the switch's trigger, and the switch commits before it queues.
func TestATokenListAndASwitchToPrivateAreOrdered(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('ALSO', 'Also', 'olga@example.com')`); err != nil {
		t.Fatalf("seed a second public project: %v", err)
	}

	// A switch of PUB holds the lock: the list waits for it.
	switching, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the switch: %v", err)
	}
	defer func() { _ = switching.Rollback(ctx) }()
	if _, err := switching.Exec(ctx, lock, "PUB"); err != nil {
		t.Fatalf("take PUB's lock as a switch does: %v", err)
	}
	listing, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the list: %v", err)
	}
	defer func() { _ = listing.Rollback(ctx) }()
	listPID := listing.Conn().PgConn().PID()
	listed := make(chan error, 1)
	go func() { listed <- RecordListedProjects(ctx, listing, "ses_late", []string{"PUB"}) }()
	if answer, early := storetest.WaitForQueuedBehind(t, switching, listPID, listed); early {
		t.Fatalf("the list answered %v before it queued behind the switch holding PUB's lock", answer)
	}
	if err := switching.Commit(ctx); err != nil {
		t.Fatalf("commit the switch: %v", err)
	}
	if err := <-listed; err != nil {
		t.Fatalf("record ses_late's list: %v", err)
	}
	if err := listing.Commit(ctx); err != nil {
		t.Fatalf("commit the list: %v", err)
	}
	// A list of ALSO holds the lock: the switch of ALSO waits for it.
	holding, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the list: %v", err)
	}
	defer func() { _ = holding.Rollback(ctx) }()
	if _, err := holding.Exec(ctx, shared, "ALSO"); err != nil {
		t.Fatalf("take ALSO's lock shared as a list does: %v", err)
	}
	switchAlso, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the switch of ALSO: %v", err)
	}
	defer func() { _ = switchAlso.Rollback(ctx) }()
	switchPID := switchAlso.Conn().PgConn().PID()
	if _, err := switchAlso.Exec(ctx, `update projects set visibility = 'private' where key = 'ALSO'`); err != nil {
		t.Fatalf("make ALSO private: %v", err)
	}
	switched := make(chan error, 1)
	go func() { switched <- switchAlso.Commit(ctx) }()
	if answer, early := storetest.WaitForQueuedBehind(t, holding, switchPID, switched); early {
		t.Fatalf("the switch of ALSO committed (%v) before it queued behind a list holding ALSO's lock", answer)
	}
	if err := holding.Commit(ctx); err != nil {
		t.Fatalf("commit the list: %v", err)
	}
	if err := <-switched; err != nil {
		t.Fatalf("commit the switch of ALSO: %v", err)
	}
}
