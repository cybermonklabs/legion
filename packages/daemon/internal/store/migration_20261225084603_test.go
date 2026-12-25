package store

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

const retiredArchitectCopiesVersion = 20261225084603

func TestTheReleaseDeletesTheQueuedArchitectEscalationAndStallCopies(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, retiredArchitectCopiesVersion-1)
	rows := []struct{ issue, payload string }{
		{"LEGION-208", `{"kind":"architect-escalation","role":"architect","reason":"stop the implementer of LEGION-208: it rewrites the schema the spec keeps"}`},
		{"LEGION-208", `{"kind":"stall-stopped","role":"architect","reason":"the architect of LEGION-208 has a ` + "`bash`" + ` call call_abc that its stall watch cannot recover from on its own"}`},
		{"LEGION", `{"kind":"tick"}`},
		{"LEGION-208", `{"kind":"production-check-held","role":"architect","reason":"the production check of LEGION-208 holds"}`},
		{"CIVIC-9", `{"kind":"architect-escalation","role":"architect","reason":"another project's copy"}`},
	}
	insert := func(issue, payload string) {
		t.Helper()
		row := record.OutboxRow{Kind: record.OutboxKindControllerNotice, Issue: issue, Payload: []byte(payload), NextAt: time.Now()}
		if _, err := record.DecodeOutboxPayload(row); err != nil {
			t.Fatalf("the row legion-v34.1.0 writes, %s, does not decode: %v", payload, err)
		}
		if _, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('controller_notice', $1, $2::jsonb, 0, now(), '')`, issue, payload); err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range rows {
		insert(row.issue, row.payload)
	}
	if _, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('notice', 'LEGION-208', '{"kind":"architect-escalation","role":"architect","reason":"not a controller copy"}', 0, now(), '')`); err != nil {
		t.Fatal(err)
	}
	const queued = `select kind || ' ' || issue || ' ' || (payload->>'kind') from outbox order by id`
	assertQueued := func(when string, want ...string) {
		t.Helper()
		if got := rowsAsText(t, st, queued); !slices.Equal(got, want) {
			t.Fatalf("%s the queue holds %q; want %q", when, got, want)
		}
	}
	kept := []string{"controller_notice LEGION tick", "controller_notice LEGION-208 production-check-held", "notice LEGION-208 architect-escalation"}

	migrateThrough(t, st, retiredArchitectCopiesVersion)
	assertQueued("after the release's migration,", kept...)

	if _, err := st.Pool().Exec(ctx, wayBackOf(t, retiredArchitectCopiesVersion, "the release that deletes the queued architect-escalation and stall copies")); err != nil {
		t.Fatal(err)
	}
	insert("LEGION-208", rows[0].payload)
	migrateThrough(t, st, retiredArchitectCopiesVersion)
	assertQueued("after a rollback wrote a copy and the release came back,", kept...)
}
