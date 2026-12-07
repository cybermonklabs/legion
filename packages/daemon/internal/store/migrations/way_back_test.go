package migrations

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// Each embedded migration's header ends with its way back, or with a paragraph that says the
// migration carries none: WayBack answers it a block or ErrNoWayBack, so a rollback past it has
// the block to run or knows it runs nothing for it. A header that does neither is a way back
// missing, and the failure names each such migration by its version and its file, so a new
// migration that leaves its way back out fails here by name.
func TestEachMigrationCarriesItsWayBackOrSaysItCarriesNone(t *testing.T) {
	t.Parallel()
	all, err := All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	if len(all) == 0 {
		t.Fatal("no migration is embedded, so this test would pass while reading none")
	}
	var missing []string
	for _, migration := range all {
		if _, err := wayBack(all, migration.Version); err != nil && !errors.Is(err, ErrNoWayBack) {
			missing = append(missing, fmt.Sprintf("version %d, %s: %v", migration.Version, migration.Name, err))
		}
	}
	if len(missing) > 0 {
		t.Errorf("%d of %d migrations carry no way back in their header and do not say they carry none; end "+
			"each header with its way back, or with a paragraph that says the migration %s and why:\n%s",
			len(missing), len(all), noWayBack, strings.Join(missing, "\n"))
	}
}

// The way back a migration's header carries is the last paragraph of the header: the "-- " lines
// after its last blank "--" line, up to the migration's first statement. The prose paragraphs above
// it are none of it, so the block is the statements an operator runs and nothing else.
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

// A header whose last paragraph is prose that does not say the migration carries no way back is
// missing its way back, even where a paragraph above it is a block, and a version the set does not
// hold has none: each answers an error, which is not ErrNoWayBack, so no caller runs an empty
// block, or a block the header does not offer as its way back, against a store, and no chain
// leaves the migration out as one with nothing to run.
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

// A header whose last paragraph is prose that holds the words "carries no way back", read with its
// lines joined, says the migration has no way back: WayBack answers ErrNoWayBack, naming the file,
// and no block, where the words stand on one line and where a line break splits them.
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

// The ways back above a version are those of the migrations above it, newest first, as a rollback
// runs them: a migration at or below the version is none of them, and one whose header says it
// carries no way back is left out. A migration above the version whose header is missing its way
// back fails the whole chain, by its version and its file, so no chain runs without it. The
// control is the same set without that migration, whose chain is the two blocks above the version.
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

// The roll forward of a rollback of the release that records each step carries its way back in
// its header: two statements on five lines, the insert that keeps each issue's witness and the
// delete of the roll forward's own version row. That last line is what makes the roll forward run
// again, as the newer image's Migrate applies each migration whose row is missing, and WayBack
// reads no statement of a block, so this test is what holds it. StepRecordsRollForward, the
// version every test of that block names, is the version of the roll forward's own file.
func TestTheStepRecordsRollForwardCarriesItsWayBack(t *testing.T) {
	all, err := All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	const file = "_step_starts_roll_forward.up.sql"
	if !slices.ContainsFunc(all, func(m Migration) bool {
		return m.Version == StepRecordsRollForward && m.Name == fmt.Sprint(StepRecordsRollForward)+file
	}) {
		t.Fatalf("no embedded migration is %d%s: StepRecordsRollForward names the roll forward's version", StepRecordsRollForward, file)
	}
	block, err := WayBack(StepRecordsRollForward)
	if err != nil {
		t.Fatalf("read the way back of the step records' roll forward: %v", err)
	}
	lines := strings.Split(block, "\n")
	if len(lines) != 5 || !strings.HasPrefix(lines[0], "insert into step_starts_rollback ") ||
		lines[4] != fmt.Sprintf("delete from schema_version where version = %d;", StepRecordsRollForward) {
		t.Fatalf("the way back of the step records' roll forward is %d lines, want the five from its insert into step_starts_rollback to the delete of its own version row:\n%s",
			len(lines), block)
	}
}
