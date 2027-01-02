package store

import (
	"context"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const pluginContractFloorDroppedVersion = 20270102064009

func TestMigrationDropsTheLeastPluginContractOfAQueuedStart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, pluginContractFloorDroppedVersion-1)
	execAll(t, store,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		 values ('LEGION-208', 'LEGION-208', 'LEGION', 'root', 'admitted', 1, 'todo', 'A', 1)`)
	for _, row := range []struct{ kind, payload string }{
		{"notice", `{"kind":"refresh-held","role":"tester","claim":"legion-legion-legion-208-tester","heldSince":"2027-01-01T00:00:00Z","reason":"a turn"}`},
		{"notice", `{"kind":"worker-died","role":"implementer"}`},
		{"supervise", `{"op":"start","tree":"LEGION-208","role":"implementer","generation":1,"task":"t1","minPluginContract":481}`},
		{"supervise", `{"op":"start","tree":"LEGION-208","role":"tester","generation":1}`},
		{"dispatch_message", `{"kind":"refresh-held","minPluginContract":481,"body":"unrelated row"}`},
	} {
		if _, err := store.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, 'LEGION-208', $2, 0, now(), '')`, row.kind, row.payload); err != nil {
			t.Fatalf("seed a %s row: %v", row.kind, err)
		}
	}
	outbox := func() []string {
		t.Helper()
		return rowsAsText(t, store, `select kind || ' ' || payload::text from outbox order by id`)
	}
	want := []string{
		`notice {"kind": "worker-died", "role": "implementer"}`,
		`supervise {"op": "start", "role": "implementer", "task": "t1", "tree": "LEGION-208", "generation": 1}`,
		`supervise {"op": "start", "role": "tester", "tree": "LEGION-208", "generation": 1}`,
		`dispatch_message {"body": "unrelated row", "kind": "refresh-held", "minPluginContract": 481}`,
	}

	if applied := migrateThrough(t, store, pluginContractFloorDroppedVersion); applied != 1 {
		t.Fatalf("the migration applied %d migrations, want it alone", applied)
	}
	if got := outbox(); !reflect.DeepEqual(got, want) {
		t.Fatalf("outbox after the migration = %v, want %v", got, want)
	}
	block, err := migrations.WayBack(pluginContractFloorDroppedVersion)
	if err != nil {
		t.Fatalf("read the way back of %d: %v", pluginContractFloorDroppedVersion, err)
	}
	if err := runWayBack(t, store, block); err != nil {
		t.Fatalf("run the way back of %d: %v", pluginContractFloorDroppedVersion, err)
	}
	if applied := migrateThrough(t, store, pluginContractFloorDroppedVersion); applied != 1 {
		t.Fatalf("the roll forward after the way back applied %d migrations, want the migration alone", applied)
	}
	if got := outbox(); !reflect.DeepEqual(got, want) {
		t.Fatalf("outbox after the roll forward = %v, want %v", got, want)
	}
}
