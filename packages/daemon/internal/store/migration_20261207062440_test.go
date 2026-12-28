package store

import (
	"fmt"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

const dropOutboxKindsVersion = 20261207062440

const dropOutboxKindsRelease = "the release whose outbox kinds are the Go constants alone"

const laterReleasesKind = "a_later_releases_kind"

func queueOnIssues(t *testing.T, store *Store, from int, kinds []string) {
	t.Helper()
	for i, kind := range kinds {
		if _, err := store.Pool().Exec(t.Context(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, $2, jsonb_build_object('pending', $1::text), $3, now() + make_interval(mins => $3), $4)`,
			kind, fmt.Sprintf("LEGION-%d", from+i), i, fmt.Sprintf("attempt %d failed", i)); err != nil {
			t.Fatalf("queue a %s row: %v", kind, err)
		}
	}
}

const pendingRows = `select row(id, kind, issue, payload, attempts, next_at, last_error)::text from outbox order by id`

func TestTheOutboxTakesTheKindsOfTheConstantsOnceTheTableOfKindsGoes(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, dropOutboxKindsVersion-1)
	if err := queueRowOfKind(store, laterReleasesKind); !refusedForItsKind(err) {
		t.Fatalf("queueing a %s row before the migration = %v, want the foreign key to refuse it (23503): the table does not hold the kind",
			laterReleasesKind, err)
	}
	held := rowsAsText(t, store, `select kind from outbox_kinds order by kind`)
	if len(held) == 0 {
		t.Fatal("outbox_kinds below the migration holds no kind, so no pending row tests the migration")
	}
	queueOnIssues(t, store, 300, held)
	before := rowsAsText(t, store, pendingRows)

	migrateThrough(t, store, dropOutboxKindsVersion)
	if got := rowsAsText(t, store, pendingRows); !slices.Equal(got, before) {
		t.Fatalf("the pending rows after the migration = %v, want the release before's rows whole: %v", got, before)
	}
	if tableExists(t, store, "outbox_kinds") {
		t.Fatal("the table outbox_kinds stands after the migration, want it dropped")
	}
	if got := rowsAsText(t, store, outboxConstraintCount, outboxKindKey); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("the foreign key %s after the migration = %v constraints, want none", outboxKindKey, got)
	}
	var constants []string
	for _, lane := range record.OutboxLanes() {
		for _, kind := range record.LaneKinds(lane) {
			constants = append(constants, string(kind))
		}
	}
	queueOnIssues(t, store, 400, constants)
	if err := queueRowOfKind(store, laterReleasesKind); err != nil {
		t.Fatalf("queue a %s row after the migration: %v, want it taken: a kind is its constant alone", laterReleasesKind, err)
	}
}

func TestTheWayBackOfTheDropOfOutboxKindsPutsTheTableAndTheKeyBack(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, dropOutboxKindsVersion-1)
	released := schemaShape(t, store)
	const kinds = `select kind from outbox_kinds order by kind`
	releasedKinds := rowsAsText(t, store, kinds)
	migrateThrough(t, store, dropOutboxKindsVersion)
	fresh := schemaShape(t, store)
	queueOnIssues(t, store, 300, releasedKinds)
	rows := rowsAsText(t, store, pendingRows)

	block := wayBackOf(t, dropOutboxKindsVersion, dropOutboxKindsRelease)
	conn := openWayBackConn(t, store)

	if err := queueRowOfKind(store, laterReleasesKind); err != nil {
		t.Fatalf("queue a %s row, as a release after this one does: %v", laterReleasesKind, err)
	}
	if _, err := conn.run(t, block, ""); !refusedForItsKind(err) {
		t.Fatalf("the way back over a %s row = %v, want the foreign key to refuse it (23503)", laterReleasesKind, err)
	}
	if tableExists(t, store, "outbox_kinds") || timesRecorded(t, store, dropOutboxKindsVersion) != 1 {
		t.Fatal("the refused way back left the table outbox_kinds or took the version row, want the store as it was")
	}
	execAll(t, store, `delete from outbox where kind = '`+laterReleasesKind+`'`)

	for run := 1; run <= 2; run++ {
		if _, err := conn.run(t, block, ""); err != nil {
			t.Fatalf("run %d of the way back: %v", run, err)
		}
		if got := rowsAsText(t, store, kinds); !slices.Equal(got, releasedKinds) {
			t.Fatalf("outbox_kinds after run %d of the way back holds %v, want the kinds it held below the migration: %v", run, got, releasedKinds)
		}
		if got := schemaShape(t, store); !slices.Equal(got, released) {
			extra, missing := shapeDiff(got, released)
			t.Fatalf("the store after run %d of the way back is not the store the release before migrated:\nit holds besides: %q\nit lacks: %q",
				run, extra, missing)
		}
		if got := rowsAsText(t, store, pendingRows); !slices.Equal(got, rows) {
			t.Fatalf("the queued rows after run %d of the way back = %v, want every row kept: %v", run, got, rows)
		}
		if err := queueRowOfKind(store, laterReleasesKind); !refusedForItsKind(err) {
			t.Fatalf("queueing a %s row after run %d of the way back = %v, want the foreign key to refuse it (23503), as the release before's does",
				laterReleasesKind, run, err)
		}
	}

	migrateThrough(t, store, dropOutboxKindsVersion)
	if got := timesRecorded(t, store, dropOutboxKindsVersion); got != 1 {
		t.Fatalf("the version rows after the roll forward = %d, want it recorded again", got)
	}
	if got := schemaShape(t, store); !slices.Equal(got, fresh) {
		extra, missing := shapeDiff(got, fresh)
		t.Fatalf("the store after the roll forward is not the store the migration left:\nit holds besides: %q\nit lacks: %q", extra, missing)
	}
	if got := rowsAsText(t, store, pendingRows); !slices.Equal(got, rows) {
		t.Fatalf("the queued rows after the roll forward = %v, want every row kept: %v", got, rows)
	}
}
