package access

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

type storedSwitch struct {
	Revision int64
	State    string
	AskedBy  string
}

func switchesOf(t *testing.T, database *store.Store, key string) []storedSwitch {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select revision, state, asked_by from project_privacy_preparations where project_key = $1 order by revision`, key)
	if err != nil {
		t.Fatalf("read %s's switches: %v", key, err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowToStructByPos[storedSwitch])
	if err != nil {
		t.Fatalf("read %s's switches: %v", key, err)
	}
	return stored
}

func TestAPersonsSwitchIsRecordedAsARowOfItsOwn(t *testing.T) {
	database := seedAccess(t)
	ctx := context.Background()
	set := func(visibility string) {
		t.Helper()
		if err := inTx(t, database, func(tx pgx.Tx) error {
			_, _, err := SetVisibility(ctx, tx, events.NewBroker(), "PUB", visibility, model.Actor{Kind: "user", ID: olga})
			return err
		}); err != nil {
			t.Fatalf("make PUB %s: %v", visibility, err)
		}
	}
	prepare := func(revision int64) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
			values ('PUB', $1, 'preparing', $2, now())`, revision, carol); err != nil {
			t.Fatalf("prepare PUB's switch: %v", err)
		}
	}
	requireAdded := func(before []storedSwitch, state string) []storedSwitch {
		t.Helper()
		after := switchesOf(t, database, "PUB")
		if len(after) != len(before)+1 || !slices.Equal(after[:len(before)], before) || after[len(before)].State != state || after[len(before)].AskedBy != olga {
			t.Fatalf("the switches are %v, want %v and a newer one, %s by %s", after, before, state, olga)
		}
		return after
	}

	clock := time.Now().Add(-time.Minute).UnixMicro()
	set(model.ProjectPrivate)
	stored := requireAdded(nil, "committed")
	if stored[0].Revision < clock || stored[0].Revision > time.Now().Add(time.Minute).UnixMicro() {
		t.Fatalf("the first revision is %d, want the database's clock in microseconds, near %d", stored[0].Revision, clock)
	}
	set(model.ProjectPublic)
	stored = requireAdded(stored, "cancelled")

	ahead := time.Now().Add(time.Hour).UnixMicro()
	prepare(ahead)
	set(model.ProjectPrivate)
	stored = append(stored, storedSwitch{ahead, "committed", carol})
	if got := switchesOf(t, database, "PUB"); !slices.Equal(got, stored) {
		t.Fatalf("a switch to private left %v, want the open preparation committed in place: %v", got, stored)
	}
	set(model.ProjectPublic)
	stored = requireAdded(stored, "cancelled")
	if newest := stored[len(stored)-1].Revision; newest != ahead+1 {
		t.Fatalf("the revision after %d is %d, want the next one: it may not fall back to the clock", ahead, newest)
	}

	prepare(ahead + 2)
	stored = append(stored, storedSwitch{ahead + 2, "preparing", carol})
	set(model.ProjectPublic)
	requireAdded(stored, "cancelled")
}

func TestTheRepairWritesTheLostSwitchAndANewerOneOverAPersonsWrite(t *testing.T) {
	ctx := context.Background()
	const lost = 1000
	for _, row := range []struct {
		name  string
		state string
		rows  []storedSwitch
		want  []string
		did   Restoration
	}{
		{"no row", "committed", nil, []string{"1000 committed"}, PrivacyRestored},
		{"the row still prepares", "committed", []storedSwitch{{lost, "preparing", carol}}, []string{"1000 committed"}, PrivacyRestored},
		{"a person cancelled the lost switch since", "committed", []storedSwitch{{lost + 1, "cancelled", olga}}, []string{"1000 committed", "1001 cancelled", "newer committed"}, PrivacyRestored},
		{"another process wrote the row", "committed", []storedSwitch{{lost, "committed", "repairer"}, {lost + 1, "cancelled", olga}}, []string{"1000 committed", "1001 cancelled"}, PrivacyStands},
		{"a preparing key's row is there", "preparing", []storedSwitch{{lost, "preparing", carol}}, []string{"1000 preparing"}, PrivacyStands},
	} {
		t.Run(row.name, func(t *testing.T) {
			database := seedAccess(t)
			for _, stored := range row.rows {
				if _, err := database.Pool.Exec(ctx, `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
					values ('PUB', $1, $2, $3, now())`, stored.Revision, stored.State, stored.AskedBy); err != nil {
					t.Fatalf("seed a switch: %v", err)
				}
			}
			var restored Restored
			if err := inTx(t, database, func(tx pgx.Tx) error {
				var err error
				restored, err = RestorePrivate(ctx, tx, events.NewBroker(), LostPrivacy{Project: "PUB", Revision: lost, State: row.state, Read: ProjectPrivacy{Exists: true, Newest: 7}}, nil)
				return err
			}); err != nil {
				t.Fatalf("restore: %v", err)
			}
			var got []string
			for _, stored := range switchesOf(t, database, "PUB") {
				if stored.Revision > lost+1 {
					got = append(got, "newer "+stored.State)
					continue
				}
				got = append(got, fmt.Sprint(stored.Revision, " ", stored.State))
			}
			if restored.Did != row.did || !slices.Equal(got, row.want) || (restored.Event.ID != 0) != (row.did == PrivacyRestored) {
				t.Errorf("the repair did %d with event %d and left %v, want %d and %v", restored.Did, restored.Event.ID, got, row.did, row.want)
			}
			visibility := model.ProjectPublic
			if row.did == PrivacyRestored {
				visibility = model.ProjectPrivate
			}
			if access, err := ReadProject(ctx, database.Pool, "PUB", viewerArg(t, *model.ServerViewer)); err != nil || access.Visibility != visibility {
				t.Errorf("PUB is %s, %v, want %s", access.Visibility, err, visibility)
			}
		})
	}
}

// Each repair announces the access change, so that open sockets read their access again.
func TestEachRepairAnnouncesTheAccessChange(t *testing.T) {
	ctx := context.Background()
	for _, row := range []struct {
		name string
		lost LostPrivacy
	}{
		{"a project made private again", LostPrivacy{Project: "PUB", Revision: 1000, State: "committed", Read: ProjectPrivacy{Exists: true}}},
		{"a project made again", LostPrivacy{Project: "LOST", Revision: 1000, State: "committed"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			database := seedAccess(t)
			conn, err := database.Pool.Listener(ctx)
			if err != nil {
				t.Fatalf("open the LISTEN connection: %v", err)
			}
			t.Cleanup(func() { _ = conn.Close(context.Background()) })
			if _, err := conn.Exec(ctx, `listen `+store.AccessChangedChannel); err != nil {
				t.Fatalf("listen: %v", err)
			}
			if err := inTx(t, database, func(tx pgx.Tx) error {
				_, err := RestorePrivate(ctx, tx, events.NewBroker(), row.lost, []string{olga})
				return err
			}); err != nil {
				t.Fatalf("restore: %v", err)
			}
			if _, err := database.Pool.Exec(ctx, `select pg_notify($1, 'marker')`, store.AccessChangedChannel); err != nil {
				t.Fatalf("send the marker: %v", err)
			}
			if notification, err := conn.WaitForNotification(testwait.Context(t)); err != nil || notification.Payload != "" {
				t.Fatalf("the first notification is %+v, %v, want the repair's own before the marker", notification, err)
			}
		})
	}
}
