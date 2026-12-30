package access

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestFinishSwitchChecksBeforeItsLockAndConfirmsUnderIt(t *testing.T) {
	database := seedAccess(t)
	setSwitches(t, database, true, []storedSwitch{{5, "preparing", olga}})
	if _, err := database.Pool.Exec(t.Context(), `insert into project_privacy_acks values ('PUB', 5, 'sessions', 'none', now())`); err != nil {
		t.Fatal(err)
	}
	tryProject := func(ctx context.Context) bool {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.WithoutCancel(ctx))
		held, err := store.TryLockOwners(ctx, tx, store.ProjectOwner("PUB"))
		if err != nil {
			t.Fatal(err)
		}
		return len(held) != 0
	}
	checked, confirmed := false, false
	var result FinishedSwitch
	if err := inTx(t, database, func(tx pgx.Tx) error {
		var err error
		result, err = FinishSwitch(t.Context(), tx, "PUB", 5, SwitchConditions{
			Events: events.NewBroker(), Stores: []string{"sessions"},
			Checks: []SwitchCondition{func(ctx context.Context, _ pgx.Tx, _ string, _ int64) (string, error) {
				checked = true
				if !tryProject(ctx) {
					t.Error("the database prerequisite ran after the project's lock")
				}
				return "", nil
			}},
			Confirm: func(ctx context.Context) (bool, error) {
				confirmed = true
				if tryProject(ctx) {
					t.Error("final entry confirmation ran without the project's lock")
				}
				deadline, bounded := ctx.Deadline()
				if !bounded || time.Until(deadline) > time.Second {
					t.Error("final entry confirmation has more than one second")
				}
				return true, nil
			},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !checked || !confirmed || !result.Finished {
		t.Fatalf("completion skipped a check: database=%t, entry=%t, result=%+v", checked, confirmed, result)
	}
}

func TestFinishSwitchDoesNotReplaceAPublicDecisionWhileWaitingForItsLock(t *testing.T) {
	database := seedAccess(t)
	setSwitches(t, database, true, []storedSwitch{{5, "preparing", olga}})
	if _, err := database.Pool.Exec(t.Context(), `insert into project_privacy_acks values ('PUB', 5, 'sessions', 'held', now())`); err != nil {
		t.Fatal(err)
	}
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.WithoutCancel(t.Context()))
	if err := store.LockOwner(t.Context(), holder, store.ProjectOwner("PUB")); err != nil {
		t.Fatal(err)
	}
	var result FinishedSwitch
	confirmed := false
	done := make(chan error, 1)
	go func() {
		done <- pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			var err error
			result, err = FinishSwitch(t.Context(), tx, "PUB", 5, SwitchConditions{
				Events: events.NewBroker(), Stores: []string{"sessions"},
				Checks: []SwitchCondition{func(context.Context, pgx.Tx, string, int64) (string, error) { return "", nil }},
				Confirm: func(context.Context) (bool, error) {
					confirmed = true
					return true, nil
				},
			})
			return err
		})
	}()
	if early, answered, xid := storetest.AwaitOwnerLockWaiter(t, database, "FinishSwitch", done); answered || xid != 0 {
		t.Fatalf("completion did not wait without writing: answered=%t, error=%v, xid=%d", answered, early, xid)
	}
	if _, _, err := SetVisibility(t.Context(), holder, events.NewBroker(), "PUB", model.ProjectPublic, model.Actor{Kind: "user", ID: olga}); err != nil {
		t.Fatal(err)
	}
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "completion after the public decision", done); err != nil {
		t.Fatal(err)
	}
	if result.Finished || !result.Superseded || result.Event.ID != 0 || confirmed {
		t.Fatalf("completion after the public decision = %+v, confirmed=%t, want it superseded and unconfirmed", result, confirmed)
	}
	rows := switchesOf(t, database, "PUB")
	if len(rows) != 2 || rows[0].State != "preparing" || rows[1].State != "cancelled" {
		t.Fatalf("completion replaced the public decision: %v", rows)
	}
}

func TestAConfirmationFailureLeavesItsPreparationAndNoEvent(t *testing.T) {
	database := seedAccess(t)
	setSwitches(t, database, true, []storedSwitch{{5, "preparing", olga}})
	if _, err := database.Pool.Exec(t.Context(), `insert into project_privacy_acks values ('PUB', 5, 'sessions', 'held', now())`); err != nil {
		t.Fatal(err)
	}
	var result FinishedSwitch
	if err := inTx(t, database, func(tx pgx.Tx) error {
		var err error
		result, err = FinishSwitch(t.Context(), tx, "PUB", 5, SwitchConditions{
			Events: events.NewBroker(), Stores: []string{"sessions"},
			Checks:  []SwitchCondition{func(context.Context, pgx.Tx, string, int64) (string, error) { return "", nil }},
			Confirm: func(context.Context) (bool, error) { return false, nil },
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if result.Finished || result.Event.ID != 0 || len(switchesOf(t, database, "PUB")) != 1 {
		t.Fatalf("failed confirmation changed the preparation: %+v", result)
	}
	var count int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where project_key = 'PUB' and type = 'project.access_changed'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("failed confirmation appended %d events", count)
	}
}
