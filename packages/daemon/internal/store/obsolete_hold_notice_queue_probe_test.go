package store

import (
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// The old writers for resting-root and retro-held both use the ordinary notice lane. Their
// queued rows must not reach the new decoder; other notices and work already queued stay intact.
func TestObsoleteHoldMigrationRetiresOnlyRemovedNotices(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	const issue = "LEGION-208"
	var version int
	for _, migration := range all {
		if strings.HasSuffix(migration.Name, "_obsolete_holds.up.sql") {
			version = migration.Version
			break
		}
	}
	if version != 0 {
		migrateThrough(t, st, version-1)
	} else if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("prepare the predecessor database: %v", err)
	}

	rows := []struct {
		name, kind, payload string
		retire              bool
		id                  int64
		snapshot            string
	}{
		{name: "resting-root", kind: "notice", retire: true, payload: `{"kind":"resting-root","role":"architect","version":2,"ref":"dispatch://LEGION-208/spec","reason":"The dependent root waits on approval of this version."}`},
		{name: "retro-held", kind: "notice", retire: true, payload: `{"kind":"retro-held","role":"implementer","phase":"retro","reason":"The parent is held before its retro while a child is open."}`},
		{name: "basis-ended", kind: "notice", payload: `{"kind":"basis-ended","role":"architect","version":2,"ref":"dispatch://LEGION-208/spec","reason":"The step no longer waits on this approval request."}`},
		{name: "phase-finished", kind: "notice", payload: `{"kind":"phase-finished","role":"tester","phase":"testing","reason":"Testing passed."}`},
		{name: "same-entry start", kind: "supervise", payload: `{"op":"start","tree":"LEGION-208","role":"tester","claim":"legion-legion-legion-208-checks","task":"Test the revised behavior.","planTask":"verify","phase":"testing","generation":2,"entry":7,"resendEntry":true,"needsSlot":true}`},
		{name: "linger close", kind: "linger_close", payload: `{"generation":2}`},
	}
	queue := func(i int) {
		t.Helper()
		row := &rows[i]
		if err := st.Pool().QueryRow(ctx, `insert into outbox (kind,issue,payload,attempts,next_at,last_error)
			values ($1,$2,$3::jsonb,2,now()+interval '1 minute','retry later') returning id,to_jsonb(outbox)::text`,
			row.kind, issue, row.payload).Scan(&row.id, &row.snapshot); err != nil {
			t.Fatalf("queue %s: %v", row.name, err)
		}
		if row.id <= 0 || row.snapshot == "" {
			t.Fatalf("queue %s returned no stored row: %d payload %q", row.name, row.id, row.snapshot)
		}
	}
	for i := range rows {
		queue(i)
	}
	check := func(when string) {
		t.Helper()
		for _, row := range rows {
			var snapshot string
			err := st.Pool().QueryRow(ctx, `select to_jsonb(o)::text from outbox o where o.id=$1`, row.id).Scan(&snapshot)
			if row.retire {
				if !errors.Is(err, pgx.ErrNoRows) {
					t.Errorf("%s: removed %s notice %d is still queued or unreadable: %s (%v)", when, row.name, row.id, snapshot, err)
				}
			} else if err != nil || snapshot != row.snapshot {
				t.Errorf("%s: retained %s %d changed: before %s; after %s (%v)", when, row.name, row.id, row.snapshot, snapshot, err)
			}
		}
	}
	// Later migrations add outbox columns and intentionally make pending linger closes due.
	// Compare whole rows only across the migration that retires these notices.
	if version != 0 {
		if applied := migrateThrough(t, st, version); applied != 1 {
			t.Fatalf("deploy applied %d migrations; want only obsolete holds", applied)
		}
	}
	check("after deploy")
	if version == 0 {
		return // The old release is the control; there is no way-back header to read at that head.
	}
	wayBack, err := migrations.WayBack(version)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, wayBack, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("apply the real migration's way back: %v", err)
	}
	check("after way back")
	for i, row := range rows {
		if row.retire {
			queue(i) // The old release can queue these 2 notice shapes again.
		}
	}
	if applied := migrateThrough(t, st, version); applied != 1 {
		t.Fatalf("roll-forward applied %d migrations; want only the re-armed obsolete holds", applied)
	}
	check("after roll-forward")
}
