package access

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestARepeatedVisibilityWritesNoRowAndNoEvent(t *testing.T) {
	database := seedAccess(t)
	for _, visibility := range []string{model.ProjectPublic, model.ProjectPrivate, model.ProjectPublic} {
		if err := inTx(t, database, func(tx pgx.Tx) error {
			_, _, err := SetVisibility(t.Context(), tx, events.NewBroker(), "PUB", visibility, model.Actor{Kind: "user", ID: olga})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		before := switchesOf(t, database, "PUB")
		if err := inTx(t, database, func(tx pgx.Tx) error {
			_, event, err := SetVisibility(t.Context(), tx, events.NewBroker(), "PUB", visibility, model.Actor{Kind: "user", ID: olga})
			if event.ID != 0 {
				t.Errorf("a repeated %s click appended event %d", visibility, event.ID)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if after := switchesOf(t, database, "PUB"); !slices.Equal(before, after) {
			t.Fatalf("a repeated %s click changed %v to %v", visibility, before, after)
		}
	}
}

func TestFinishSwitchRequiresItsOwnRowAndEveryCondition(t *testing.T) {
	for _, name := range []string{"ready", "stale", "public", "checks unavailable", "nil check", "additional check missing", "stores unavailable", "store missing", "old acknowledgement", "entry changed", "confirmation unavailable", "confirmation failed", "confirmation late"} {
		t.Run(name, func(t *testing.T) {
			database := seedAccess(t)
			setSwitches(t, database, name != "public", []storedSwitch{{5, "preparing", olga}})
			if name != "store missing" {
				revision := 5
				if name == "old acknowledgement" {
					_, err := database.Pool.Exec(t.Context(), `insert into project_privacy_preparations values ('PUB', 4, 'preparing', $1, now())`, olga)
					if err != nil {
						t.Fatal(err)
					}
					revision = 4
				}
				_, err := database.Pool.Exec(t.Context(), `insert into project_privacy_acks values ('PUB', $1, 'sessions', 'held', now())`, revision)
				if err != nil {
					t.Fatal(err)
				}
			}
			conditions := SwitchConditions{
				Events: events.NewBroker(), Stores: []string{"sessions"},
				Checks: []SwitchCondition{func(_ context.Context, _ pgx.Tx, key string, revision int64) (string, error) {
					if key != "PUB" || revision != 5 && name != "stale" {
						t.Errorf("condition got %s revision %d", key, revision)
					}
					return "", nil
				}},
				Confirm: func(context.Context) (bool, error) { return true, nil },
			}
			var unconfirmed error
			switch name {
			case "checks unavailable":
				conditions.Checks = nil
			case "nil check":
				conditions.Checks = append(conditions.Checks, nil)
			case "additional check missing":
				conditions.Checks = append(conditions.Checks, func(context.Context, pgx.Tx, string, int64) (string, error) {
					return "session-use decisions", nil
				})
			case "stores unavailable":
				conditions.Stores = nil
			case "entry changed":
				conditions.Confirm = func(context.Context) (bool, error) { return false, nil }
				unconfirmed = errEntryChanged
			case "confirmation unavailable":
				conditions.Confirm = nil
			case "confirmation failed":
				unconfirmed = errors.New("unread store")
				conditions.Confirm = func(context.Context) (bool, error) { return false, unconfirmed }
			case "confirmation late":
				unconfirmed = context.DeadlineExceeded
				conditions.Confirm = func(ctx context.Context) (bool, error) {
					<-ctx.Done()
					return true, nil
				}
			}
			revision := int64(5)
			if name == "stale" {
				revision = 4
			}
			var result FinishedSwitch
			if err := inTx(t, database, func(tx pgx.Tx) error {
				var err error
				result, err = FinishSwitch(t.Context(), tx, "PUB", revision, conditions)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			want := name == "ready"
			if result.Finished != want || (result.Event.ID != 0) != want {
				t.Fatalf("FinishSwitch = %+v, want finished %t", result, want)
			}
			if superseded := name == "stale" || name == "public"; result.Superseded != superseded || superseded && len(result.Missing) != 0 {
				t.Fatalf("FinishSwitch = %+v, want superseded %t, with nothing missing where it is", result, superseded)
			}
			if !errors.Is(result.Unconfirmed, unconfirmed) {
				t.Fatalf("FinishSwitch says %v for an entry that was not confirmed, want %v", result.Unconfirmed, unconfirmed)
			}
			rows := switchesOf(t, database, "PUB")
			if want {
				if len(rows) != 2 || rows[0].State != "preparing" || rows[1].State != "committed" || rows[1].Revision <= 5 {
					t.Fatalf("FinishSwitch replaced its preparation: %v", rows)
				}
			} else if rows[len(rows)-1].State != "preparing" {
				t.Fatalf("an unmet condition committed the switch: %v", rows)
			}
		})
	}
}
