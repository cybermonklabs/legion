package store

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// Daemons of several projects share one database and run the same migrations, so a migration that
// deleted the queued architect-escalation and stall-stopped copies took the rows of a project whose
// own daemon still sends them. Each project retires its own rows through its sender instead.
func TestNoMigrationAfterTheBaseDeletesAQueuedEscalationOrStallCopy(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base := migrationsAtBase(t)
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	st := emptyStore(t)
	var afterTheBase []migrations.Migration
	for _, migration := range all {
		if base[migration.Name] {
			if _, err := st.apply(ctx, migration); err != nil {
				t.Fatalf("apply %s: %v", migration.Name, err)
			}
			continue
		}
		afterTheBase = append(afterTheBase, migration)
	}
	for _, row := range []struct{ issue, payload string }{
		{"LEGION-208", `{"kind":"architect-escalation","role":"architect","reason":"stop the implementer of LEGION-208: it rewrites the schema the spec keeps"}`},
		{"LEGION-208", `{"kind":"stall-stopped","role":"architect","reason":"the architect of LEGION-208 has a ` + "`bash`" + ` call call_abc that its stall watch cannot recover from on its own"}`},
		{"CIVIC-9", `{"kind":"architect-escalation","role":"architect","reason":"another project's architect, whose daemon this release has not reached"}`},
		{"CIVIC-9", `{"kind":"stall-stopped","role":"architect","reason":"another project's stopped stall watch"}`},
		{"LEGION", `{"kind":"tick"}`},
	} {
		queued := record.OutboxRow{Kind: record.OutboxKindControllerNotice, Issue: row.issue, Payload: []byte(row.payload), NextAt: time.Now()}
		if _, err := record.DecodeOutboxPayload(queued); err != nil {
			t.Fatalf("the row legion-v34.1.0 writes, %s, does not decode: %v", row.payload, err)
		}
		if _, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('controller_notice', $1, $2::jsonb, 0, now(), '')`, row.issue, row.payload); err != nil {
			t.Fatal(err)
		}
	}
	const queued = `select project || ' ' || issue || ' ' || (payload->>'kind') from outbox order by id`
	before := rowsAsText(t, st, queued)
	if len(before) != 5 {
		t.Fatalf("the queue before the migrations holds %q, want the five rows seeded", before)
	}

	if len(afterTheBase) == 0 {
		t.Fatal("no migrations to apply after the base")
	}
	for _, migration := range afterTheBase {
		if _, err := st.apply(ctx, migration); err != nil {
			t.Fatalf("apply %s: %v", migration.Name, err)
		}
	}

	if after := rowsAsText(t, st, queued); !slices.Equal(after, before) {
		t.Fatalf("after the migrations of this release the queue holds %q; want every seeded row, %q", after, before)
	}
}
