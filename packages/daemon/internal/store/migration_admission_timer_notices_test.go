package store

import (
	"context"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const admissionTimerNoticesDroppedVersion = 20261228153529

func TestMigrationDropsTheAdmissionTimersNoticesAndTheTicksLists(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, admissionTimerNoticesDroppedVersion-1)
	execAll(t, store,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		 values ('LEGION-208', 'LEGION-208', 'LEGION', 'root', 'admitted', 1, 'todo', 'A', 1)`)
	for _, row := range []struct{ kind, payload string }{
		{"notice", `{"kind":"design-gate-overdue","role":"architect","treeGeneration":1,"reason":"overdue"}`},
		{"controller_notice", `{"kind":"tree-stalled","reason":"LEGION-208 has stopped"}`},
		{"controller_notice", `{"kind":"tick","silent":[{"issue":"LEGION-208","role":"implementer","lastStep":"2026-12-24T00:00:00Z","silent":"30m0s"}],"stalledMerges":[{"issue":"LEGION-208","task":"default","repo":"acme/widgets","number":7}]}`},
		{"controller_notice", `{"kind":"tick","held":[]}`},
		{"notice", `{"kind":"worker-died","role":"implementer"}`},
		{"dispatch_message", `{"kind":"tree-stalled","body":"unrelated row"}`},
		{"check_bound", `{"openedAt":"2026-12-24T00:00:00Z"}`},
	} {
		if _, err := store.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, 'LEGION-208', $2, 0, now(), '')`, row.kind, row.payload); err != nil {
			t.Fatalf("seed a %s row: %v", row.kind, err)
		}
	}
	outbox := func() []string {
		t.Helper()
		return rowsAsText(t, store, `select kind || ':' || coalesce(payload->>'kind', '') || ':' || (payload ? 'silent')::text || ':' ||
			(payload ? 'stalledMerges')::text from outbox order by id`)
	}
	want := []string{
		"controller_notice:tick:false:false",
		"controller_notice:tick:false:false",
		"notice:worker-died:false:false",
		"dispatch_message:tree-stalled:false:false",
		"check_bound::false:false",
	}

	if applied := migrateThrough(t, store, admissionTimerNoticesDroppedVersion); applied != 1 {
		t.Fatalf("the migration applied %d migrations, want it alone", applied)
	}
	if got := outbox(); !reflect.DeepEqual(got, want) {
		t.Fatalf("outbox after the migration = %v, want %v: every queued design-gate-overdue and tree-stalled notice deleted, "+
			"each queued tick without its silent and stalledMerges lists, nothing else touched", got, want)
	}

	block, err := migrations.WayBack(admissionTimerNoticesDroppedVersion)
	if err != nil {
		t.Fatalf("read the way back of %d: %v", admissionTimerNoticesDroppedVersion, err)
	}
	if err := runWayBack(t, store, block); err != nil {
		t.Fatalf("run the way back of %d: %v", admissionTimerNoticesDroppedVersion, err)
	}
	if got := outbox(); !reflect.DeepEqual(got, want) {
		t.Fatalf("outbox after the way back = %v, want %v: the rows the migration deleted do not come back", got, want)
	}
	if applied := migrateThrough(t, store, admissionTimerNoticesDroppedVersion); applied != 1 {
		t.Fatalf("the roll forward after the way back applied %d migrations, want the migration alone", applied)
	}
	if got := outbox(); !reflect.DeepEqual(got, want) {
		t.Fatalf("outbox after the roll forward = %v, want %v", got, want)
	}
}
