package migrations

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestEachMigrationCarriesItsWayBackOrSaysItCarriesNone(t *testing.T) {
	t.Parallel()
	all, err := RollbackInventory()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	if len(all) == 0 {
		t.Fatal("no migration is embedded, so this test would pass while reading none")
	}
	var missing []string
	for _, migration := range all {
		if _, err := wayBackOf(migration); err != nil && !errors.Is(err, ErrNoWayBack) {
			missing = append(missing, fmt.Sprintf("version %d, %s: %v", migration.Version, migration.Name, err))
		}
	}
	if len(missing) > 0 {
		t.Errorf("%d of %d migrations carry no way back in their header and do not say they carry none; end "+
			"each header with its way back, or with a paragraph that says the migration %s and why:\n%s",
			len(missing), len(all), noWayBack, strings.Join(missing, "\n"))
	}
}

func TestTheEmergencyBaseOutcomesWayBackIsNotAForwardMigration(t *testing.T) {
	t.Parallel()
	const emergencyVersion = 20261225192954
	forward, err := All()
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range forward {
		if migration.Version == emergencyVersion {
			t.Fatal("the ordinary daemon could run the published emergency migration as a forward migration")
		}
	}
	block, err := WayBack(emergencyVersion)
	if err != nil || !strings.Contains(block, "order by target.position") ||
		!strings.Contains(block, "delete from schema_version where version = 20261225192954;") {
		t.Fatalf("the emergency migration's way back = %q, %v; want its ordered payload restoration and ledger cleanup", block, err)
	}
	rollback, err := RollbackInventory()
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range rollback {
		if migration.Version == emergencyVersion && migration.RetainsHistoricalVersion() {
			return
		}
	}
	t.Fatal("the ordinary release does not declare that it retains an already-applied emergency version")
}

func TestAWayBackIsTheLastParagraphOfItsHeader(t *testing.T) {
	const version = 20990101000001
	for _, header := range []struct {
		shape string
		sql   []string
		want  string
	}{
		{"a block that deletes its own version row", []string{
			"-- 20990101000001_example.up.sql — what the migration does.",
			"--",
			"-- The way back below re-arms it: run it with the daemon stopped.",
			"--",
			"-- insert into kept (issue) select key from issues;",
			"-- delete from schema_version where version = 20990101000001;",
			"insert into applied (issue) values ('LEGION-1');",
		}, "insert into kept (issue) select key from issues;\ndelete from schema_version where version = 20990101000001;"},
		{"a block of SQL with no row delete, below a paragraph of prose", []string{
			"-- 20990101000001_example.up.sql — what the migration does.",
			"--",
			"-- A rollback deletes the rows of the kind first: the way back is the block below.",
			"--",
			"-- -- The rows of the kind.",
			"-- delete from outbox where kind = 'example';",
			"alter table outbox add column example text;",
		}, "-- The rows of the kind.\ndelete from outbox where kind = 'example';"},
		{"a block of one statement that deletes no row", []string{
			"-- 20990101000001_example.up.sql — what the migration does.",
			"--",
			"-- insert into kept (issue) select key from issues;",
			"select 1;",
		}, "insert into kept (issue) select key from issues;"},
		{"a comment after the first statement", []string{
			"-- 20990101000001_example.up.sql — what the migration does.",
			"--",
			"-- select 1;",
			"insert into applied (issue) values ('LEGION-1');",
			"-- delete from schema_version where version = 20990101000001;",
		}, "select 1;"},
	} {
		set := []Migration{{Version: version, Name: "20990101000001_example.up.sql", SQL: strings.Join(header.sql, "\n")}}
		if got, err := wayBack(set, version); err != nil || got != header.want {
			t.Errorf("%s: the way back of %d = %q, %v; want its header's last paragraph alone:\n%s", header.shape, version, got, err,
				header.want)
		}
	}
}

func TestAWayBackThatIsNotThereIsAnError(t *testing.T) {
	set := []Migration{{Version: 20990101000002, Name: "20990101000002_no_way_back.up.sql",
		SQL: "-- 20990101000002_no_way_back.up.sql — nothing to undo.\n--\n" +
			"-- delete from schema_version where version = 20990101000002;\n--\n" +
			"-- Nothing above is a way back: a rollback leaves this migration's change in place.\nselect 1;\n"}}
	for _, tc := range []struct {
		version int
		names   string
	}{
		{20990101000002, "20990101000002_no_way_back.up.sql"},
		{20990101000003, "20990101000003"},
	} {
		got, err := wayBack(set, tc.version)
		if err == nil || got != "" || !strings.Contains(err.Error(), tc.names) || errors.Is(err, ErrNoWayBack) {
			t.Errorf("the way back of %d = %q, %v; want no block and an error naming %s that is not ErrNoWayBack", tc.version, got, err, tc.names)
		}
	}
}

func TestAHeaderThatSaysItCarriesNoWayBackHasNone(t *testing.T) {
	t.Parallel()
	for _, last := range []string{
		"-- It carries no way back: a release before this one reads the table the same with the index in place.",
		"-- It carries no\n--   way back: a release before this one reads the table the same with the index in place.",
	} {
		set := []Migration{{Version: 20990101000004, Name: "20990101000004_an_index.up.sql",
			SQL: "-- 20990101000004_an_index.up.sql — an index.\n--\n" + last + "\ncreate index on issues (tree);\n"}}
		got, err := wayBack(set, 20990101000004)
		if got != "" || !errors.Is(err, ErrNoWayBack) || !strings.Contains(err.Error(), "20990101000004_an_index.up.sql") {
			t.Errorf("the way back of a header whose last paragraph is %q = %q, %v; want no block and ErrNoWayBack naming the file", last, got, err)
		}
	}
}

func TestTheWaysBackAboveAVersionRunNewestFirst(t *testing.T) {
	t.Parallel()
	migration := func(version int, last string) Migration {
		name := fmt.Sprintf("%d_example.up.sql", version)
		return Migration{Version: version, Name: name, SQL: "-- " + name + " — what it does.\n--\n" + last + "\nselect 1;\n"}
	}
	deleteOf := func(version int) string {
		return fmt.Sprintf("delete from schema_version where version = %d;", version)
	}
	below := migration(20990101000010, "-- "+deleteOf(20990101000010))
	older := migration(20990101000011, "-- "+deleteOf(20990101000011))
	none := migration(20990101000012, "-- It carries no way back: a rollback leaves its index standing.")
	newer := migration(20990101000013, "-- "+deleteOf(20990101000013))
	missing := migration(20990101000014, "-- A rollback leaves its column standing.")

	chain, err := waysBackAbove([]Migration{below, older, none, newer}, below.Version)
	var got []string
	for _, step := range chain {
		got = append(got, step.Name+": "+step.Block)
	}
	if want := []string{newer.Name + ": " + deleteOf(newer.Version), older.Name + ": " + deleteOf(older.Version)}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("the ways back above %d = %q, %v; want %q, newest first, and none of %s, which carries none",
			below.Version, got, err, want, none.Name)
	}

	chain, err = waysBackAbove([]Migration{below, older, none, newer, missing}, below.Version)
	if chain != nil || err == nil || !strings.Contains(err.Error(), fmt.Sprintf("version %d", missing.Version)) || !strings.Contains(err.Error(), missing.Name) {
		t.Fatalf("the ways back above %d with %s missing its way back = %v, %v; want no chain and an error naming its version and its file",
			below.Version, missing.Name, chain, err)
	}
}
