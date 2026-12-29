package api

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func rankedDatabase(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	seedExec(t, database, "the projects as the build before the cutover leaves them", `
		with created as (
			insert into projects (key, name, default_assignee) values ('ALPHA', 'Alpha', 'alice'), ('OMEGA', 'Omega', 'alice')
		)
		insert into project_rank_orders (project_key, rank_order) values ('ALPHA', 'priority_first'), ('OMEGA', null)`)
	return database
}

func cutOver(ctx context.Context, database *store.Store) error {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	committed, err := DeliveryRankCutover(Deps{Store: database, Events: events.NewBroker()}, "6648664866486648664866486648664866486648")(ctx, tx)
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if committed != nil {
		committed()
	}
	return nil
}

const cutoverAttempts = 40

func cutOverBehind(t *testing.T, database *store.Store, owner store.Owner, waiting func(attempt int)) error {
	t.Helper()
	ctx := testwait.Context(t)
	caller := storetest.SingleConnection(t, database)
	var pid uint32
	if err := caller.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the cutover's backend: %v", err)
	}
	for attempt := range cutoverAttempts {
		holder := beginGateHold(t, database, owner.LockKey())
		if err := store.LockOwner(ctx, holder.tx, owner); err != nil {
			t.Fatalf("hold %s: %v", owner.LockKey(), err)
		}
		answered := make(chan error, 1)
		go func() { answered <- cutOver(ctx, caller) }()
		err, ended := storetest.WaitForQueuedBehind(t, holder.tx, pid, answered)
		if !ended {
			holds := holdsTransactionID(t, holder.tx, pid)
			queued, readErr := storetest.QueuedBehind(ctx, holder.tx, pid)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if queued && holds {
				t.Fatalf("the cutover waits for %s with a transaction id already open", owner.LockKey())
			}
			if queued {
				waiting(attempt)
			}
			holder.release()
			err = testwait.Receive(t, "the cutover to answer", answered)
			if queued && !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
				return err
			}
		}
		holder.release()
		if !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
			t.Fatalf("the cutover ended with %v before it was seen to wait for %s", err, owner.LockKey())
		}
	}
	t.Fatalf("none of %d cutovers was seen to wait for %s inside its lock wait", cutoverAttempts, owner.LockKey())
	return nil
}

func requireCutOver(t *testing.T, database *store.Store, want string) {
	t.Helper()
	var got string
	if err := database.Pool.QueryRow(t.Context(), `
		select string_agg(format('%s=%s with %s events', p.key, coalesce(r.rank_order, 'null'),
			(select count(*) from events e where e.project_key = p.key and e.type = 'project.updated')), ', ' order by p.key)
		from projects p join project_rank_orders r on r.project_key = p.key
	`).Scan(&got); err != nil {
		t.Fatalf("read the projects' rank orders: %v", err)
	}
	if got != want {
		t.Fatalf("the projects hold %s, want %s", got, want)
	}
}

func TestTheDeliveryRankCutoverWaitsForEachProjectHoldingNoTransactionID(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"ALPHA", "OMEGA"} {
		t.Run(key, func(t *testing.T) {
			t.Parallel()
			database := rankedDatabase(t)
			if err := cutOverBehind(t, database, store.ProjectOwner(key), func(int) {}); err != nil {
				t.Fatalf("the cutover once %s was released: %v", key, err)
			}
			requireCutOver(t, database, "ALPHA=one_board_order with 1 events, OMEGA=one_board_order with 1 events")
		})
	}
}

func TestADeliveryRankCutoverThatAProjectJoinsWhileItWaitsLeavesTheCutoverToTheNextPass(t *testing.T) {
	t.Parallel()
	database := rankedDatabase(t)
	joined, before, after := "", "", ""
	err := cutOverBehind(t, database, store.ProjectOwner("ALPHA"), func(attempt int) {
		joined = fmt.Sprintf("LATE%02d", attempt)
		seedExec(t, database, joined, `
			with created as (insert into projects (key, name, default_assignee) values ($1, 'Late', 'alice'))
			insert into project_rank_orders (project_key, rank_order) values ($1, 'board_rank_alone')`, joined)
		before += joined + "=board_rank_alone with 0 events, "
		after += joined + "=one_board_order with 1 events, "
	})
	if err == nil || !strings.Contains(err.Error(), "the projects changed") {
		t.Fatalf("the cutover that %s joined ended with %v, want a refusal that names the change", joined, err)
	}
	requireCutOver(t, database, "ALPHA=priority_first with 0 events, "+before+"OMEGA=null with 0 events")
	if err := cutOver(t.Context(), database); err != nil {
		t.Fatalf("the next pass's cutover: %v", err)
	}
	requireCutOver(t, database, "ALPHA=one_board_order with 1 events, "+after+"OMEGA=one_board_order with 1 events")
}
