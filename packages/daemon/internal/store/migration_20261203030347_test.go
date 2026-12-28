package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
)

const outboxKindsRelease = "the release that keeps the outbox's kinds in a table"

const outboxKindKey = "outbox_kind_fkey"

const outboxConstraintCount = `select count(*)::text from pg_constraint where conrelid = 'outbox'::regclass and conname = $1`

func refusedForItsKind(err error) bool {
	return refusedBy(err, "23503", outboxKindKey)
}

func withoutTheKindCheck(shape []string) []string {
	return slices.DeleteFunc(slices.Clone(shape), func(line string) bool {
		return strings.HasPrefix(line, "constraint ") && strings.Contains(line, ".outbox_kind_check ")
	})
}

func TestMigrationOutboxKindsKeepsEveryRowAndAdmitsTheKindsOfTheTable(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, migrations.OutboxKinds-1)
	named := admittedOutboxKinds(t, store)
	if len(named) != 41 {
		t.Fatalf("the check below the migration names %d kinds, want the 41 of 20261202072600: %v", len(named), named)
	}
	queueOnIssues(t, store, 300, named)
	before := rowsAsText(t, store, pendingRows)

	migrateThrough(t, store, migrations.OutboxKinds)
	if got := rowsAsText(t, store, pendingRows); !slices.Equal(got, before) {
		t.Fatalf("the pending rows after the migration = %v, want the release before's rows whole: %v", got, before)
	}
	held := rowsAsText(t, store, `select kind from outbox_kinds`)
	slices.Sort(held)
	if want := slices.Sorted(slices.Values(named)); !slices.Equal(held, want) {
		t.Fatalf("outbox_kinds after the migration holds %v, want the kinds the check named: %v", held, want)
	}
	const check = `select count(*)::text from pg_constraint where conrelid = 'outbox'::regclass and conname = 'outbox_kind_check'`
	if got := rowsAsText(t, store, check); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("outbox_kind_check after the migration = %v constraints, want none: the foreign key stands in its place", got)
	}
	if err := queueRowOfKind(store, "nope"); !refusedForItsKind(err) {
		t.Fatalf("queueing a row of a kind that is none = %v, want the foreign key to refuse it (23503)", err)
	}
}

func TestTheOutboxKindsWayBackWritesTheCheckFromTheTableAndTheMigrationAppliesAgain(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, migrations.OutboxKinds-1)
	released := withoutTheKindCheck(schemaShape(t, store))
	migrateThrough(t, store, migrations.OutboxKinds)
	fresh := schemaShape(t, store)
	const later = "a_later_releases_kind"
	execAll(t, store,
		`insert into outbox_kinds (kind) values ('`+later+`') on conflict do nothing`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('issue_branch', 'LEGION-208', '{"generation": 1}', 0, now(), '')`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('`+later+`', 'LEGION-208', '{}', 0, now(), '')`,
	)
	held := rowsAsText(t, store, `select kind from outbox_kinds`)
	slices.Sort(held)
	if len(held) < 42 || !slices.Contains(held, later) {
		t.Fatalf("outbox_kinds before the way back holds %v, want the migration's 41 kinds and %s", held, later)
	}

	execAll(t, store, wayBackOf(t, migrations.OutboxKinds, outboxKindsRelease))
	admitted := admittedOutboxKinds(t, store)
	slices.Sort(admitted)
	if !slices.Equal(admitted, held) {
		t.Fatalf("the check after the way back admits %v, want exactly the kinds the table held: %v", admitted, held)
	}
	for _, gone := range []struct {
		what   string
		stands bool
	}{
		{what: "the table outbox_kinds", stands: tableExists(t, store, "outbox_kinds")},
		{what: "the foreign key " + outboxKindKey, stands: !slices.Equal(rowsAsText(t, store, outboxConstraintCount, outboxKindKey), []string{"0"})},
		{what: "the version row", stands: timesRecorded(t, store, migrations.OutboxKinds) != 0},
	} {
		if gone.stands {
			t.Fatalf("%s stands after the way back, want it gone", gone.what)
		}
	}
	const queued = `select kind || ' ' || issue from outbox order by id`
	if got, want := rowsAsText(t, store, queued), []string{"issue_branch LEGION-208", later + " LEGION-208"}; !slices.Equal(got, want) {
		t.Fatalf("the queued rows after the way back = %v, want %v: the way back deletes no row", got, want)
	}
	if err := queueRowOfKind(store, "nope"); !refusedBy(err, "23514", "outbox_kind_check") {
		t.Fatalf("queueing a row of a kind that is none after the way back = %v, want the check to refuse it (23514), as the release before's does", err)
	}
	if got := withoutTheKindCheck(schemaShape(t, store)); !slices.Equal(got, released) {
		extra, missing := shapeDiff(got, released)
		t.Fatalf("the store after the way back is not the store the release before migrated:\nit holds besides: %q\nit lacks: %q", extra, missing)
	}

	execAll(t, store, `delete from outbox where kind = '`+later+`'`)
	migrateThrough(t, store, migrations.OutboxKinds)
	if got := timesRecorded(t, store, migrations.OutboxKinds); got != 1 {
		t.Fatalf("the version rows after the roll forward = %d, want it recorded again", got)
	}
	if got := schemaShape(t, store); !slices.Equal(got, fresh) {
		extra, missing := shapeDiff(got, fresh)
		t.Fatalf("the store after the roll forward is not the store the migration left:\nit holds besides: %q\nit lacks: %q", extra, missing)
	}
	if got, want := rowsAsText(t, store, queued), []string{"issue_branch LEGION-208"}; !slices.Equal(got, want) {
		t.Fatalf("the queued rows after the roll forward = %v, want %v", got, want)
	}
	if err := queueRowOfKind(store, "nope"); !refusedForItsKind(err) {
		t.Fatalf("queueing a row of a kind that is none after the roll forward = %v, want the foreign key to refuse it (23503)", err)
	}
}
