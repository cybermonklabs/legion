package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// dropOutboxKindsVersion is the version of the migration this file tests, which drops the outbox's
// foreign key outbox_kind_fkey and the table outbox_kinds it refers to.
const dropOutboxKindsVersion = 20261207062440

// dropOutboxKindsRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const dropOutboxKindsRelease = "the release whose outbox kinds are the Go constants alone"

// laterReleasesKind stands for a kind that a release after this migration adds as a constant of
// record.OutboxKind and nothing more: outbox_kinds never held it, and no lane of this binary runs
// it.
const laterReleasesKind = "a_later_releases_kind"

// queueOnIssues writes one outbox row of each of kinds, the first on LEGION-<from>, the next on
// LEGION-<from+1> and so on, each with a payload, an attempt count, a due time and an error of its
// own. An issue of its own for each row keeps clear of the indexes that hold one row of a kind for
// an issue or a project (gated_steps_publish, design_gates_publish, role_holders_publish and
// project_controller_publish), so a refusal is the kind's.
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

// pendingRows reads every row of the outbox whole, each field as text, in the order of its ids: a
// row that comes through a migration or a way back whole reads the same before and after it.
const pendingRows = `select row(id, kind, issue, payload, attempts, next_at, last_error)::text from outbox order by id`

// 20261207062440 drops the foreign key outbox_kind_fkey and then the table outbox_kinds, so the
// constants of record.OutboxKind are the one list of the outbox's kinds and a new kind needs no
// migration. The store is migrated through every version below it, where the key refuses a row of
// a kind the table does not hold (23503), as it refuses one of a kind a later release adds: that
// refusal is the negative control. A pending row of each kind the table holds comes through the
// migration whole. After it the table and the key are gone, and the outbox takes a row of each kind
// the outbox's lanes run (record.OutboxLanes), read from the constants, and a row of the later
// release's kind.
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

// The way back of 20261207062440, the last paragraph of its header (migrations.WayBack), run as
// an operator runs it, on a connection of its own, puts back the store the release before
// migrated. The store is migrated through every version below this one, whose shape (schemaShape)
// and table of kinds are the release before's, and then through this one, and its outbox holds a
// row of each kind that table held. The way back creates the table again with exactly those
// kinds, adds the foreign key again, which takes every row, and deletes the version row: the store
// is then the store the release before migrated, with every row kept, and the key refuses a row of
// a kind the table does not hold (23503), as that release's does. The header says each statement
// runs again with no error, so the block runs a second time and must leave the store as the first
// run left it. The roll forward then applies this file again: the version is recorded once, and the
// store is the one this migration left, every row kept.
//
// The negative control is a queued row of a kind the table never held, as only a release after
// this one queues: the key refuses it (23503), and the transaction changes nothing, so the table
// stays dropped and the version recorded. Once that row is deleted, as the header says, the way
// back runs.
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
	lines := strings.Split(strings.TrimSpace(block), "\n")
	if len(lines) < 3 || lines[0] != "begin;" || lines[len(lines)-1] != "commit;" {
		t.Fatalf("the way back of %s is not one transaction:\n%s", dropOutboxKindsRelease, block)
	}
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
