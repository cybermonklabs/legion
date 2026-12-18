package store

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// closeEntryVersion is the version of the migration this file tests.
const closeEntryVersion = 20261218183712

// closeEntryRelease names the release whose way back the migration's header carries.
const closeEntryRelease = "the release that counts a read of an issue's checks only in the generation its entry was stamped in"

// 20261218183712 stamps, once at the upgrade, the entry of each issue whose close or next change
// waits and that holds no entry of its own generation (CL-18/20; Cores/Close/Rules.lean's
// Migrated, which meets the loader's contract on migrated rows, Loaded): an issue in verifying, or
// on a next change (record.OnNextChange), whose stored wait is missing, names no entry or the zero
// one, or names an entry of another generation, an entry an earlier release stored with no
// generation among them. The stamp is the upgrade's moment in the issue's generation, and every
// other key of the stored wait stays. An issue whose entry is of its generation keeps it, and an
// issue that waits for nothing is not touched. The stored wait still decodes as record.StoredWait.
// Its way back takes the generation of the entry out of every stored wait and deletes the version
// row, and the roll-forward stamps each waiting issue again.
func TestTheUpgradeStampsTheEntryOfEachWaitingIssueWithNoneOfItsGeneration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	for _, migration := range all {
		if migration.Version == closeEntryVersion {
			continue
		}
		if _, err := st.apply(ctx, migration); err != nil {
			t.Fatalf("apply %s without the entry-stamp migration: %v", migration.Name, err)
		}
	}
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	put := func(key, phase string, generation int64, nextChange any, wait any) {
		t.Helper()
		exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, next_change, close_wait)
			values ($1, $1, 'LEGION', $1, $2, $3, 'testing', 'A', 1, $4, $5::jsonb)`, key, phase, generation, nextChange, wait)
	}
	const earlier = `"2026-12-01T00:00:00Z"`
	put("LEGION-1", "verifying", 2, nil, nil)
	put("LEGION-2", "verifying", 3, nil, `{"entered": `+earlier+`, "checks": [{"id": "c1"}]}`)
	put("LEGION-3", "verifying", 2, nil, `{"entered": `+earlier+`, "enteredGeneration": 2}`)
	put("LEGION-4", "implementing", 2, 2, `{"entered": `+earlier+`, "enteredGeneration": 1}`)
	put("LEGION-5", "implementing", 2, nil, nil)
	put("LEGION-6", "verifying", 2, nil, `{"entered": "0001-01-01T00:00:00Z", "enteredGeneration": 2}`)
	before := time.Now().Add(-time.Minute)

	migrateThrough(t, st, closeEntryVersion)
	stored := func(key string) (record.StoredWait, string) {
		t.Helper()
		var raw []byte
		if err := st.Pool().QueryRow(ctx, `select close_wait from issues where key = $1`, key).Scan(&raw); err != nil {
			t.Fatalf("read the stored wait of %s: %v", key, err)
		}
		var wait record.StoredWait
		if raw != nil {
			if err := json.Unmarshal(raw, &wait); err != nil {
				t.Fatalf("decode the stored wait of %s as record.StoredWait: %v (%s)", key, err, raw)
			}
		}
		return wait, string(raw)
	}
	for _, stamped := range []struct {
		key        string
		generation uint64
	}{{"LEGION-1", 2}, {"LEGION-2", 3}, {"LEGION-4", 2}, {"LEGION-6", 2}} {
		wait, raw := stored(stamped.key)
		if wait.Entered.Before(before) || wait.EnteredGeneration != stamped.generation {
			t.Errorf("%s's entry after the upgrade = %s in generation %d (%s), want the upgrade's moment in generation %d",
				stamped.key, wait.Entered, wait.EnteredGeneration, raw, stamped.generation)
		}
	}
	if wait, raw := stored("LEGION-2"); len(wait.Checks) != 1 || wait.Checks[0].ID != "c1" {
		t.Errorf("LEGION-2's stored wait after the upgrade = %s, want its checks kept", raw)
	}
	if wait, raw := stored("LEGION-3"); !wait.Entered.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) || wait.EnteredGeneration != 2 {
		t.Errorf("LEGION-3's stored wait after the upgrade = %s, want its entry of its generation kept", raw)
	}
	if _, raw := stored("LEGION-5"); raw != "" {
		t.Errorf("LEGION-5's stored wait after the upgrade = %s, want none: it waits for nothing", raw)
	}

	exec(wayBackOf(t, closeEntryVersion, closeEntryRelease))
	const generations = `select count(*)::text from issues where close_wait ? 'enteredGeneration'`
	const version = `select count(*)::text from schema_version where version = 20261218183712`
	if got := append(rowsAsText(t, st, generations), rowsAsText(t, st, version)...); !reflect.DeepEqual(got, []string{"0", "0"}) {
		t.Fatalf("after the way back the stored waits naming a generation and the version row = %v, want neither", got)
	}
	migrateThrough(t, st, closeEntryVersion)
	for _, key := range []string{"LEGION-1", "LEGION-2", "LEGION-3", "LEGION-4", "LEGION-6"} {
		if wait, raw := stored(key); wait.EnteredGeneration == 0 || wait.Entered.Before(before) {
			t.Errorf("%s's entry after the roll-forward = %s, want it stamped again", key, raw)
		}
	}
}
