package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// queueTimelineReadKindVersion is the version of the migration that inserts queue_timeline_read
// into outbox_kinds (20261203151000_outbox_kind_queue_timeline_read.up.sql).
const queueTimelineReadKindVersion = 20261203151000

// queueTimelineReadKindRelease names the release whose way back the migration's header carries, as
// a failure to read that block names it.
const queueTimelineReadKindRelease = "the release that reads each pull request's merge-queue timeline"

// A queue timeline read is the row that reads one pull request's merge-queue timeline for the
// queue signal (record.OutboxKindQueueTimelineRead). Since 20261203030347_outbox_kinds replaced
// outbox_kind_check with a foreign key to outbox_kinds, the outbox refuses a kind that table does
// not hold (SQLSTATE 23503 on outbox_kind_fkey). The negative control is that refusal before this
// migration, on a database migrated through 20261203030347_outbox_kinds. After this migration,
// outbox_kinds holds queue_timeline_read, the outbox takes a row of it and of every other lane
// kind and verifying kind, and still refuses an unknown kind and merge_holds_changed. Its way
// back, the last paragraph of its header (migrations.WayBack), runs twice with no error, deletes
// queued queue_timeline_read rows, deletes the kind from outbox_kinds and deletes the version row,
// so the foreign key refuses queue_timeline_read again and Migrate inserts it again at the roll
// forward.
func TestTheOutboxTakesTheQueueTimelineReadWith20261203151000(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, queueTimelineReadKindVersion-1)
	if err := queueRowOfKind(store, string(record.OutboxKindQueueTimelineRead)); !refusedForItsKind(err) {
		t.Fatalf("queue queue_timeline_read before 20261203151000 = %v, want outbox_kind_fkey (23503) to refuse it", err)
	}

	migrateThrough(t, store, queueTimelineReadKindVersion)
	if err := queueRowOfKind(store, string(record.OutboxKindQueueTimelineRead)); err != nil {
		t.Fatalf("queue queue_timeline_read after 20261203151000: %v", err)
	}
	for _, lane := range record.OutboxLanes() {
		for _, kind := range record.LaneKinds(lane) {
			if kind == record.OutboxKindQueueTimelineRead {
				continue
			}
			if err := queueRowOfKind(store, string(kind)); err != nil {
				t.Errorf("queue %s after 20261203151000: %v", kind, err)
			}
		}
	}
	for _, kind := range verifyingOutboxKinds {
		if err := queueRowOfKind(store, string(kind)); err != nil {
			t.Errorf("queue %s after 20261203151000: %v", kind, err)
		}
	}
	for _, refused := range []string{"not_a_kind", "merge_holds_changed", "ready_merge"} {
		if err := queueRowOfKind(store, refused); !refusedForItsKind(err) {
			t.Errorf("queue %s after 20261203151000 = %v, want outbox_kind_fkey (23503) to refuse it", refused, err)
		}
	}

	wayBack := wayBackOf(t, queueTimelineReadKindVersion, queueTimelineReadKindRelease)
	for run := 1; run <= 2; run++ {
		if _, err := store.Pool().Exec(ctx, wayBack); err != nil {
			t.Fatalf("run the way back of 20261203151000 (run %d): %v", run, err)
		}
	}
	if got := rowsAsText(t, store, `select count(*)::text from outbox where kind = 'queue_timeline_read'`); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("queued queue_timeline_read rows after way back = %v, want none", got)
	}
	if got := rowsAsText(t, store, `select count(*)::text from outbox_kinds where kind = 'queue_timeline_read'`); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("outbox_kinds rows for queue_timeline_read after way back = %v, want none", got)
	}
	if got := timesRecorded(t, store, queueTimelineReadKindVersion); got != 0 {
		t.Fatalf("schema_version rows for 20261203151000 after way back = %d, want 0", got)
	}
	if err := queueRowOfKind(store, string(record.OutboxKindQueueTimelineRead)); !refusedForItsKind(err) {
		t.Fatalf("queue queue_timeline_read after way back = %v, want outbox_kind_fkey (23503) to refuse it", err)
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("roll forward after way back of 20261203151000: %v", err)
	}
	if err := queueRowOfKind(store, string(record.OutboxKindQueueTimelineRead)); err != nil {
		t.Fatalf("queue queue_timeline_read after roll forward: %v", err)
	}
}

// A rollback of a store that the release that admits by signals migrated runs this release's seven
// ways back, newest first, as docs/kubernetes.md's "Rolling back the release that admits by
// signals" orders them: 20261203151000_outbox_kind_queue_timeline_read first, then the six table
// migrations (signal_settings, signal_deadlines, model_requests, approval_asks, queue_events and
// memory_kills), and where the rollback goes on past them, the ways back of main's releases below
// them, newest first: 20261203085337_phase_step_key's, then 20261203030347_outbox_kinds' (its
// header: the way back of a later migration that inserted a kind runs before it). After each chain
// 1 to k and the roll forward (Migrate), the
// outbox must take a row of every lane kind (record.OutboxLanes, record.LaneKinds) and every
// verifying kind (verifyingOutboxKinds), with a row of every one of them queued before the chain.
//
// The two controls check what happens when 20261203151000's way back omits either statement:
// without its delete of the queued queue_timeline_read rows, the foreign key outbox_kind_fkey
// refuses the delete of the kind from outbox_kinds (SQLSTATE 23503); and without its delete of its
// schema_version row, the roll forward skips 20261203151000 and leaves outbox_kinds without
// queue_timeline_read, so the foreign key refuses a queue_timeline_read row after the roll forward.
func TestTheOutboxTakesEveryKindAfterEachRollbackChainOfTheReleaseThatAdmitsBySignalsAndItsRollForward(t *testing.T) {
	t.Parallel()
	type wayBack struct {
		version int
		what    string
	}
	order := []wayBack{
		// "Rolling back the release that admits by signals", steps 1 to 7, newest first.
		{queueTimelineReadKindVersion, queueTimelineReadKindRelease},
		{signalSettingsVersion, signalSettingsRelease},
		{signalDeadlinesVersion, signalDeadlinesRelease},
		{modelRequestsVersion, modelRequestsRelease},
		{approvalAsksVersion, approvalAsksRelease},
		{queueEventsVersion, queueEventsRelease},
		{memoryKillsVersion, memoryKillsRelease},
		// Going on past this release's seven ways back: main's releases below them, newest first.
		{phaseStepKeyVersion, phaseStepKeyRelease},
		{migrations.OutboxKinds, outboxKindsRelease},
	}
	var kinds []record.OutboxKind
	for _, lane := range record.OutboxLanes() {
		kinds = append(kinds, record.LaneKinds(lane)...)
	}
	kinds = append(kinds, verifyingOutboxKinds...)
	if !slices.Contains(kinds, record.OutboxKindQueueTimelineRead) {
		t.Fatalf("no lane runs %s, so no chain here holds the kind 20261203151000 inserts", record.OutboxKindQueueTimelineRead)
	}
	for n := range order {
		chain := order[:n+1]
		name := fmt.Sprintf("ways back 1 to %d, through %s", n+1, chain[n].what)
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			store := migratedStore(t)
			for _, kind := range kinds {
				if err := queueRowOfKind(store, string(kind)); err != nil {
					t.Errorf("%s: before the rollback, an outbox row of kind %s: %v", name, kind, err)
				}
			}
			var at string
			for i, step := range chain {
				at = fmt.Sprintf("%s (%d), step %d of the chain %q", step.what, step.version, i+1, name)
				sql := wayBackOf(t, step.version, at)
				if _, err := store.Pool().Exec(ctx, sql); err != nil {
					t.Fatalf("the way back of %s: %v", at, err)
				}
			}
			if _, err := store.Migrate(ctx); err != nil {
				t.Fatalf("the roll forward after the way back of %s: %v", at, err)
			}
			// gated_steps_publish holds one row for each project, so the rows queued before the
			// rollback go before a row of every kind is queued again.
			if _, err := store.Pool().Exec(ctx, "delete from outbox"); err != nil {
				t.Fatalf("clear the rows queued before the rollback of the chain %q: %v", name, err)
			}
			for _, kind := range kinds {
				if err := queueRowOfKind(store, string(kind)); err != nil {
					t.Errorf("after the way back of %s and the roll forward, an outbox row of kind %s: %v", at, kind, err)
				}
			}
		})
	}

	t.Run("control: leaving queued queue_timeline_read rows makes the foreign key refuse the kind delete", func(t *testing.T) {
		ctx := context.Background()
		store := migratedStore(t)
		if err := queueRowOfKind(store, string(record.OutboxKindQueueTimelineRead)); err != nil {
			t.Fatalf("queue queue_timeline_read: %v", err)
		}
		broken := strings.Replace(wayBackOf(t, queueTimelineReadKindVersion, queueTimelineReadKindRelease),
			"delete from outbox where kind = 'queue_timeline_read';\n", "", 1)
		if err := func() error {
			_, err := store.Pool().Exec(ctx, broken)
			return err
		}(); !refusedForItsKind(err) {
			t.Fatalf("way back without outbox delete = %v, want outbox_kind_fkey (23503) to refuse deleting the kind", err)
		}
	})

	t.Run("control: keeping 20261203151000's schema_version row leaves the roll forward refusing queue_timeline_read", func(t *testing.T) {
		ctx := context.Background()
		store := migratedStore(t)
		if err := queueRowOfKind(store, string(record.OutboxKindQueueTimelineRead)); err != nil {
			t.Fatalf("queue queue_timeline_read: %v", err)
		}
		broken := strings.Replace(wayBackOf(t, queueTimelineReadKindVersion, queueTimelineReadKindRelease),
			"delete from schema_version where version = 20261203151000;\n", "", 1)
		if _, err := store.Pool().Exec(ctx, broken); err != nil {
			t.Fatalf("run broken way back of 20261203151000: %v", err)
		}
		if _, err := store.Pool().Exec(ctx, wayBackOf(t, migrations.OutboxKinds, outboxKindsRelease)); err != nil {
			t.Fatalf("run way back of 20261203030347: %v", err)
		}
		if _, err := store.Migrate(ctx); err != nil {
			t.Fatalf("roll forward: %v", err)
		}
		if err := queueRowOfKind(store, string(record.OutboxKindQueueTimelineRead)); !refusedForItsKind(err) {
			t.Fatalf("queue queue_timeline_read after roll forward with kept version row = %v, want outbox_kind_fkey (23503) to refuse it", err)
		}
	})
}
