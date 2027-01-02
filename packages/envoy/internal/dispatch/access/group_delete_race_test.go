//go:build testhooks

package access

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type listWrite func(ctx context.Context, tx pgx.Tx, ev *events.Broker, key, kind, principal string, by model.Actor) (model.ProjectAccess, model.Event, error)

func raceAgainstDelete(t *testing.T, project string, write listWrite) {
	t.Helper()
	ctx := context.Background()
	database := seedAccess(t)
	broker := events.NewBroker()
	by := model.Actor{Kind: "user", ID: olga}

	open, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the list write: %v", err)
	}
	defer open.Rollback(ctx)
	if err := LockGroupName(ctx, open, "crew"); err != nil {
		t.Fatalf("lock the name of crew: %v", err)
	}
	if _, err := LockForAccessWrite(ctx, open, project, ""); err != nil {
		t.Fatalf("lock %s for its list write: %v", project, err)
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the delete of crew: %v", err)
	}
	deletePID := store.ConnForTest(tx).PgConn().PID()
	deleted := make(chan error, 1)
	go func() {
		deleted <- func() error {
			defer tx.Rollback(context.Background())
			if _, err := DeleteGroup(context.Background(), tx, broker, "crew", by); err != nil {
				return err
			}
			return tx.Commit(context.Background())
		}()
	}()
	if err, early := storetest.WaitForQueuedBehind(t, open, deletePID, deleted); early {
		t.Fatalf("the delete of crew finished (%v) while a write naming its group held the group's name lock; want it to wait", err)
	}
	var groupWait bool
	if err := open.QueryRow(ctx, `
		select exists (
			select 1 from pg_locks
			where pid = $1 and not granted and locktype = 'advisory' and objsubid = 1
			  and database = (select oid from pg_database where datname = current_database())
			  and classid = ((hashtextextended('access_group:crew', 0) >> 32) & 4294967295)::oid
			  and objid = (hashtextextended('access_group:crew', 0) & 4294967295)::oid
			  and pg_backend_pid() = any(pg_blocking_pids(pid))
		)`, deletePID).Scan(&groupWait); err != nil {
		t.Fatalf("read whether the delete of crew waits on its group's name lock: %v", err)
	}
	if !groupWait {
		t.Fatalf("the delete of crew on backend %d waits on a lock other than its group's name lock", deletePID)
	}
	if _, _, err := write(ctx, open, broker, project, PrincipalGroup, "crew", by); err != nil {
		t.Fatalf("write crew on %s's list while its delete waits: %v", project, err)
	}
	if err := open.Commit(ctx); err != nil {
		t.Fatalf("commit the list write: %v", err)
	}
	if err := testwait.Receive(t, "the delete of crew to finish after the list write committed", deleted); err != nil {
		t.Fatalf("delete crew after the list write committed: %v", err)
	}

	var rows int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from project_access where principal_kind = 'group' and principal = 'crew'
	`).Scan(&rows); err != nil {
		t.Fatalf("count crew's list rows: %v", err)
	}
	if rows != 0 {
		t.Fatalf("%d access-list rows still name crew after it was deleted, want none", rows)
	}
}

func TestAGroupDeletedWhileAListNamesItLeavesNoRow(t *testing.T) {
	raceAgainstDelete(t, "PUB", AddPrincipal)
}

func TestAGroupDeletedWhileItIsTakenOffAListDeadlocksNothing(t *testing.T) {
	raceAgainstDelete(t, "OTHER", RemovePrincipal)
}

func TestAGroupsDeleteReadsEachProjectAfterItsLock(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	broker := events.NewBroker()
	by := model.Actor{Kind: "user", ID: olga}

	open, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the list write: %v", err)
	}
	defer open.Rollback(ctx)
	if _, err := LockForAccessWrite(ctx, open, "OTHER", ""); err != nil {
		t.Fatalf("lock OTHER for its list write: %v", err)
	}

	type result struct {
		events []model.Event
		err    error
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the delete of crew: %v", err)
	}
	deletePID := store.ConnForTest(tx).PgConn().PID()
	deleted := make(chan result, 1)
	go func() {
		defer tx.Rollback(context.Background())
		appended, err := DeleteGroup(context.Background(), tx, broker, "crew", by)
		if err == nil {
			err = tx.Commit(context.Background())
		}
		deleted <- result{events: appended, err: err}
	}()
	if got, answered := storetest.WaitForQueuedBehind(t, open, deletePID, deleted); answered {
		t.Fatalf("the delete of crew finished (%v) while a write of OTHER's list held OTHER's lock; want it to wait", got.err)
	}
	if _, _, err := SetOwner(ctx, open, broker, "OTHER", carol, by); err != nil {
		t.Fatalf("make %s OTHER's owner while the delete of crew waits: %v", carol, err)
	}
	if err := open.Commit(ctx); err != nil {
		t.Fatalf("commit the list write: %v", err)
	}
	got := testwait.Receive(t, "the delete of crew to finish after the list write committed", deleted)
	if got.err != nil {
		t.Fatalf("delete crew after the list write committed: %v", got.err)
	}
	for _, event := range got.events {
		payload, ok := event.Payload.(model.ProjectAccessEventPayload)
		if !ok || payload.Project != "OTHER" {
			continue
		}
		var owner string
		if err := database.Pool.QueryRow(ctx, `select owner from project_access_changes where event_id = $1`, event.ID).Scan(&owner); err != nil {
			t.Fatalf("read the record of the delete's change on OTHER (event %d): %v", event.ID, err)
		}
		if owner != carol {
			t.Fatalf("the delete recorded OTHER's owner as %q, want %s, whom a write OTHER's lock ordered first made its owner", owner, carol)
		}
		return
	}
	t.Fatalf("the delete of crew appended no project.access_changed on OTHER: %v", got.events)
}
