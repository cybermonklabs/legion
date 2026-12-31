package access

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
	stored = requireAdded(append(stored, storedSwitch{ahead, "preparing", carol}), "committed")
	set(model.ProjectPublic)
	stored = requireAdded(stored, "cancelled")
	newest := stored[len(stored)-1].Revision

	prepare(newest + 1)
	set(model.ProjectPublic)
	requireAdded(append(stored, storedSwitch{newest + 1, "preparing", carol}), "cancelled")
}

func TestAnEqualSwitchWritesOnlyWhereTheNewestSwitchSaysAnother(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	for _, row := range []struct {
		name    string
		private bool
		newest  string
		added   string
	}{
		{"public with no switch", false, "", ""},
		{"public with a cancelled switch", false, "cancelled", ""},
		{"public with a committed switch", false, "committed", "cancelled"},
		{"public with a preparing switch", false, "preparing", "cancelled"},
		{"private with a committed switch", true, "committed", ""},
		{"private with no switch", true, "", "committed"},
		{"private with a preparing switch", true, "preparing", "committed"},
		{"private with a cancelled switch", true, "cancelled", "committed"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var before []storedSwitch
			var want []string
			if row.newest != "" {
				before, want = []storedSwitch{{5, row.newest, carol}}, []string{row.newest + " by " + carol}
			}
			setSwitches(t, database, row.private, before)
			visibility := model.ProjectPublic
			if row.private {
				visibility = model.ProjectPrivate
			}
			wantEvents, wantRecords, _ := ownerChanges(t, database, "PUB")
			if row.added != "" {
				want = append(want, row.added+" by "+olga)
			}
			committed(t, database, func(tx pgx.Tx) error {
				access, event, err := SetVisibility(ctx, tx, events.NewBroker(), "PUB", visibility, model.Actor{Kind: "user", ID: olga})
				if err == nil && (access.Project != "PUB" || access.Visibility != visibility || event.ID != 0) {
					t.Errorf("it answers %s, %s, with event %d; want PUB, %s, with no event", access.Project, access.Visibility, event.ID, visibility)
				}
				return err
			})
			if appended, records, _ := ownerChanges(t, database, "PUB"); appended != wantEvents || records != wantRecords {
				t.Errorf("PUB has %d events and %d records of its access, want %d and %d", appended, records, wantEvents, wantRecords)
			}
			var switches []string
			for _, stored := range switchesOf(t, database, "PUB") {
				switches = append(switches, stored.State+" by "+stored.AskedBy)
			}
			if !slices.Equal(switches, want) {
				t.Errorf("PUB's switches are %q, want %q", switches, want)
			}
		})
	}
}

func TestADatabaseThatWentBackGivesAnotherSwitchAnotherRevision(t *testing.T) {
	database := seedAccess(t)
	ctx := context.Background()
	setSwitches(t, database, false, []storedSwitch{{time.Now().Add(time.Hour).UnixMicro(), "cancelled", olga}})
	wentBack := errors.New("back to the backup")
	var given []int64
	for range 2 {
		err := inTx(t, database, func(tx pgx.Tx) error {
			if _, _, err := SetVisibility(ctx, tx, events.NewBroker(), "PUB", model.ProjectPrivate, model.Actor{Kind: "user", ID: olga}); err != nil {
				return err
			}
			var revision int64
			if err := tx.QueryRow(ctx, `select max(revision) from project_privacy_preparations where project_key = 'PUB'`).Scan(&revision); err != nil {
				return err
			}
			given = append(given, revision)
			return wentBack
		})
		if !errors.Is(err, wentBack) {
			t.Fatalf("make PUB private: %v", err)
		}
	}
	if given[0] == given[1] {
		t.Fatalf("two switches from one backup have the revision %d", given[0])
	}
}

func TestAProjectsOwnSwitchesExplainItAndItsKey(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	for _, row := range []struct {
		name      string
		private   bool
		rows      []storedSwitch
		key       int64
		explained bool
	}{
		{"public, turning private", false, []storedSwitch{{5, "preparing", olga}}, 0, true},
		{"public with a committed switch", false, []storedSwitch{{5, "committed", olga}}, 0, false},
		{"private with a committed switch", true, []storedSwitch{{5, "committed", olga}}, 0, true},
		{"private with no switch", true, nil, 0, false},
		{"private with a preparing switch", true, []storedSwitch{{5, "preparing", olga}}, 0, false},
		{"private with a cancelled switch", true, []storedSwitch{{5, "cancelled", olga}}, 0, false},
		{"a key of the newest switch", true, []storedSwitch{{5, "committed", olga}}, 5, true},
		{"a key of a switch that a newer one cancels", false, []storedSwitch{{5, "committed", olga}, {6, "cancelled", olga}}, 5, true},
		{"a key of a preparing switch", false, []storedSwitch{{5, "preparing", olga}}, 5, true},
		{"a key of no switch", false, nil, 5, false},
		{"a key of no switch, and a newer cancelled one", false, []storedSwitch{{6, "cancelled", olga}}, 5, false},
		{"a key of no switch, and a newer preparing one", false, []storedSwitch{{6, "preparing", olga}}, 5, false},
		{"a private project's key of no switch", true, []storedSwitch{{3, "committed", olga}}, 5, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			setSwitches(t, database, row.private, row.rows)
			named := map[string]int64{"NOSUCH": 5}
			if row.key != 0 {
				named["PUB"] = row.key
			}
			projects, err := ReadPrivacy(ctx, database.Pool, named)
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if says, read := projects["PUB"]; !read || says.Explained() != row.explained {
				t.Errorf("explained is %t of %+v, read %t, want %t", says.Explained(), says, read, row.explained)
			}
			if missing, read := projects["NOSUCH"]; read || missing.Explained() {
				t.Errorf("a project that the database does not have reads as %+v", missing)
			}
		})
	}
}

func setSwitches(t *testing.T, database *store.Store, private bool, rows []storedSwitch) {
	t.Helper()
	ctx := context.Background()
	visibility := model.ProjectPublic
	if private {
		visibility = model.ProjectPrivate
	}
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = $1 where key = 'PUB'`, visibility); err != nil {
		t.Fatalf("make PUB %s: %v", visibility, err)
	}
	if _, err := database.Pool.Exec(ctx, `delete from project_privacy_preparations where project_key = 'PUB'`); err != nil {
		t.Fatalf("clear PUB's switches: %v", err)
	}
	for _, row := range rows {
		if _, err := database.Pool.Exec(ctx, `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
			values ('PUB', $1, $2, $3, now())`, row.Revision, row.State, row.AskedBy); err != nil {
			t.Fatalf("seed a switch: %v", err)
		}
	}
}

func TestTheRepairWritesTheLostSwitchAndANewerOneOverAPersonsWrite(t *testing.T) {
	ctx := context.Background()
	const lost = 1000
	for _, row := range []struct {
		name    string
		state   string
		private bool
		rows    []storedSwitch
		want    []string
		did     Restoration
	}{
		{"no row", "committed", false, nil, []string{"1000 committed"}, PrivacyRestored},
		{"no row of a preparing key", "preparing", false, nil, []string{"1000 preparing", "newer committed"}, PrivacyRestored},
		{"an older row prepares", "committed", false, []storedSwitch{{lost - 1, "preparing", carol}}, []string{"999 preparing", "1000 committed"}, PrivacyRestored},
		{"a person made the project public since", "committed", false, []storedSwitch{{lost + 1, "cancelled", olga}}, []string{"1000 committed", "1001 cancelled", "newer committed"}, PrivacyRestored},
		{"another process wrote the row", "committed", false, []storedSwitch{{lost, "committed", "repairer"}, {lost + 1, "cancelled", olga}}, []string{"1000 committed", "1001 cancelled"}, PrivacyStands},
		{"the key's row prepares", "preparing", false, []storedSwitch{{lost, "preparing", carol}}, []string{"1000 preparing"}, PrivacyStands},
		{"a statement made the project public", "committed", false, []storedSwitch{{lost, "committed", olga}}, []string{"1000 committed", "newer committed"}, PrivacyRestored},
		{"a private project lost its key's row", "committed", true, []storedSwitch{{lost - 1, "committed", olga}}, []string{"999 committed", "1000 committed"}, PrivacyRestored},
		{"a statement made the project private", "committed", true, []storedSwitch{{lost, "cancelled", olga}}, []string{"1000 cancelled", "newer committed"}, PrivacyRecorded},
		{"a private project's key by hand", "", true, []storedSwitch{{lost - 1, "committed", olga}}, []string{"999 committed", "1000 committed"}, PrivacyRecorded},
		{"a key by hand", "", false, []storedSwitch{{lost - 1, "cancelled", olga}}, []string{"999 cancelled", "1000 committed"}, PrivacyRestored},
	} {
		t.Run(row.name, func(t *testing.T) {
			database := seedAccess(t)
			setSwitches(t, database, row.private, row.rows)
			var restored Restored
			if err := inTx(t, database, func(tx pgx.Tx) error {
				var err error
				restored, err = RestorePrivate(ctx, tx, events.NewBroker(), LostPrivacy{Project: "PUB", Revision: lost, State: row.state}, nil)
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
			if restored.Did != row.did || !slices.Equal(got, row.want) || (restored.Event.ID != 0) != (row.did == PrivacyRestored && !row.private) {
				t.Errorf("the repair did %d with event %d and left %v, want %d and %v", restored.Did, restored.Event.ID, got, row.did, row.want)
			}
			visibility := model.ProjectPublic
			if row.private || row.did == PrivacyRestored {
				visibility = model.ProjectPrivate
			}
			if access, err := ReadProject(ctx, database.Pool, "PUB", viewerArg(t, *model.ServerViewer)); err != nil || access.Visibility != visibility {
				t.Errorf("PUB is %s, %v, want %s", access.Visibility, err, visibility)
			}
		})
	}
}

func TestARepairLeavesAProjectThatNeitherStoreHasAnyMore(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	if err := inTx(t, database, func(tx pgx.Tx) error {
		restored, err := RestorePrivate(ctx, tx, events.NewBroker(), LostPrivacy{Project: "GONE"}, []string{olga})
		if err == nil && restored.Did != PrivacyStands {
			t.Errorf("the repair did %d, want %d", restored.Did, PrivacyStands)
		}
		return err
	}); err != nil {
		t.Fatalf("repair a private project that had no key and that a restore took since the pass read it: %v", err)
	}
}

// Each repair announces the access change, so that open sockets read their access again.
func TestEachRepairAnnouncesTheAccessChange(t *testing.T) {
	ctx := context.Background()
	for _, row := range []struct {
		name string
		lost LostPrivacy
	}{
		{"a project made private again", LostPrivacy{Project: "PUB", Revision: 1000, State: "committed"}},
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
