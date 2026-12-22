// Package migrations carries the daemon's schema as SQL embedded in the binary,
// so a daemon can migrate a database with nothing but itself. Migrations are
// forward-only: each is applied once, in version order, and never reversed.
//
// A migration's file is named <version>_<slug>.up.sql, and its version is the
// leading digits read as an integer. The numbered versions are the sequence the
// daemon grew up with; each of those files keeps the number it landed with.
// Every migration added since is named for the UTC moment its author created
// it, 14 digits YYYYMMDDHHMMSS (date -u +%Y%m%d%H%M%S), so two branches open at
// the same time cannot both claim one version the way two branches each taking
// the next number did. A timestamp sorts after every numbered migration and
// timestamps sort among themselves by time, and migrationid.Check holds a set
// to that rule: the daemon's numbered series closed at
// 0067_phase_assignment.up.sql (migrationid's closings), so a set holding a
// number above it is refused.
package migrations

import (
	"cmp"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/migrationid"
)

//go:embed *.up.sql
var files embed.FS

// Migration is one forward migration, identified by the version its file name
// carries.
type Migration struct {
	Version int
	Name    string
	SQL     string
}

// All reads every embedded migration in ascending version order.
func All() ([]Migration, error) {
	return Load(files)
}

// StepRecordsRollForward is the version of 20261117064152_step_starts_roll_forward.up.sql, the roll
// forward of a rollback of the release that records each step, whose header carries that
// release's way back (WayBack): the one spelling of it every test that runs, reads or re-arms that
// block names.
const StepRecordsRollForward = 20261117064152

// TaskCopies is the version of 20261202072600_task_copies.up.sql, which gives each task of a plan
// its branch, keeps the names a generation gave to its tasks and admits the outbox's task_branch,
// and whose header carries that release's way back (WayBack). It is the last migration that writes
// outbox_kind_check, above 20261201223438_merged_new_work, the newest before it that writes the
// check, and below OutboxKinds, which replaces the check with a foreign key. So a test that builds
// the database of a release below a migration that writes the check leaves this version out too,
// and OutboxKinds with it.
const TaskCopies = 20261202072600

// OutboxKinds is the version of 20261203030347_outbox_kinds.up.sql, which puts the outbox's kinds
// in the table outbox_kinds, the forty-one of TaskCopies's check, and holds outbox.kind to it by a
// foreign key in place of outbox_kind_check, and whose header carries that release's way back
// (WayBack). It stands above every migration that writes outbox_kind_check, so a test that builds
// the database of a release below one of them leaves this version out too: applied before them,
// it would leave each to write the check again beside the foreign key.
const OutboxKinds = 20261203030347

// GatewayClass is the version of 20261204093820_gateway_class.up.sql, which adds the fencing
// counter issues.gateway_class_seq (default 1) and the unique partial index that keeps one
// unfinished gateway_class outbox row per issue and payload, and whose header carries that
// release's way back (WayBack).
const GatewayClass = 20261204093820

// PhaseCompletedAtBackfill is the version of 20261221145941_phase_completed_at_backfill.up.sql,
// which gives each phases row that holds a completion at the zero time a completion time, and
// whose header carries that release's way back (WayBack): the one spelling of it every test that
// runs the migration's statements or its way back names, in the store, the record, the engine and
// the core's runner.
const PhaseCompletedAtBackfill = 20261221145941

// QualifiedNeeds is the version a fixture must apply before it reads or writes plans through record.
const QualifiedNeeds = 20261222064211

// ErrNoWayBack is what WayBack answers, wrapped with the migration's file name, for a migration
// whose header says it carries no way back: a rollback past it runs nothing for it.
var ErrNoWayBack = errors.New("the migration carries no way back")

// noWayBack is the words by which the last paragraph of a header that is prose says the
// migration carries no way back.
const noWayBack = "carries no way back"

// WayBack is the way back the header of migration version carries, as an operator runs it with
// the daemon stopped: the header's last paragraph, which is its "-- " comment lines after the last
// blank "--" line and before the first line that is no comment, the migration's first statement,
// each without its marker. So the prose paragraphs above it are none of it, and neither is a
// comment among the migration's statements. The paragraph is a block when its last line ends with
// ";". A header whose last paragraph is prose holds no block, and the prose says which of two
// things that is. Where it holds the words "carries no way back", read with its lines joined by
// one space, the migration has no way back, and WayBack answers ErrNoWayBack, naming the file.
// Any other prose is a way back the header is missing, an error that names the file, and so is a
// version not embedded. So no caller runs an empty block, or prose, against a store. That test is
// all this reads: what the block does is held by the test of the migration that runs it.
func WayBack(version int) (string, error) {
	all, err := All()
	if err != nil {
		return "", err
	}
	return wayBack(all, version)
}

// wayBack is WayBack over the set all, which a test crafts.
func wayBack(all []Migration, version int) (string, error) {
	for _, migration := range all {
		if migration.Version != version {
			continue
		}
		return wayBackOf(migration)
	}
	return "", fmt.Errorf("no migration has version %d", version)
}

// wayBackOf is the way back the header of migration carries (WayBack).
func wayBackOf(migration Migration) (string, error) {
	var paragraph []string
	for line := range strings.SplitSeq(migration.SQL, "\n") {
		comment, isComment := strings.CutPrefix(line, "--")
		if !isComment {
			break
		}
		if strings.TrimSpace(comment) == "" {
			paragraph = paragraph[:0]
			continue
		}
		paragraph = append(paragraph, strings.TrimPrefix(comment, " "))
	}
	if len(paragraph) > 0 && strings.HasSuffix(strings.TrimSpace(paragraph[len(paragraph)-1]), ";") {
		return strings.Join(paragraph, "\n"), nil
	}
	if strings.Contains(strings.Join(strings.Fields(strings.Join(paragraph, " ")), " "), noWayBack) {
		return "", fmt.Errorf("the header of %s says %w", migration.Name, ErrNoWayBack)
	}
	return "", fmt.Errorf("the last paragraph of the header of %s is no way back: its last line ends with no %q, and it does not say the migration %s",
		migration.Name, ";", noWayBack)
}

// MigrationWayBack is a migration and the way back its header carries (WayBack).
type MigrationWayBack struct {
	Migration
	Block string
}

// WaysBackAbove is the way back of each embedded migration above version, highest version first,
// the order a rollback runs them in on a store that applied them in version order, as a store the
// tests migrate does. A migration whose header says it carries no way back (ErrNoWayBack) has none
// to run and is left out. Any other migration above version whose header holds no way back fails
// the whole chain with an error that names its version and its file, so no caller runs a chain
// with a way back missing from it.
func WaysBackAbove(version int) ([]MigrationWayBack, error) {
	all, err := All()
	if err != nil {
		return nil, err
	}
	return waysBackAbove(all, version)
}

// waysBackAbove is WaysBackAbove over the set all, in ascending version order as Load reads it,
// which a test crafts.
func waysBackAbove(all []Migration, version int) ([]MigrationWayBack, error) {
	var chain []MigrationWayBack
	for _, migration := range slices.Backward(all) {
		if migration.Version <= version {
			break
		}
		block, err := wayBackOf(migration)
		if errors.Is(err, ErrNoWayBack) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("the way back of version %d, %s, is missing: %w", migration.Version, migration.Name, err)
		}
		chain = append(chain, MigrationWayBack{Migration: migration, Block: block})
	}
	return chain, nil
}

// Load reads every *.up.sql in fsys in ascending version order. A file whose
// name carries no version, and two files sharing one, are refused by name:
// either would otherwise apply in an order nobody chose or be skipped in
// silence. So is a set migrationid.Check refuses, which is what keeps a daemon
// carrying a version two branches could collide on from booting at all.
func Load(fsys fs.FS) ([]Migration, error) {
	return load(fsys, migrationid.Check)
}

// load is Load with the identifier check given, so a test can read a crafted set
// of its own few numbered migrations against its own closing number
// (migrationid.CheckClosedAt) rather than one shaped like the embedded set.
func load(fsys fs.FS, check func(map[int]string) error) ([]Migration, error) {
	names, err := fs.Glob(fsys, "*.up.sql")
	if err != nil {
		return nil, fmt.Errorf("list migrations: %w", err)
	}
	all := make([]Migration, 0, len(names))
	for _, name := range names {
		version, err := versionOf(name)
		if err != nil {
			return nil, err
		}
		sql, err := fs.ReadFile(fsys, name)
		if err != nil {
			return nil, fmt.Errorf("read migration %s: %w", name, err)
		}
		all = append(all, Migration{Version: version, Name: name, SQL: string(sql)})
	}
	slices.SortFunc(all, func(a, b Migration) int { return cmp.Compare(a.Version, b.Version) })
	versions := make(map[int]string, len(all))
	for i, migration := range all {
		if i > 0 && migration.Version == all[i-1].Version {
			return nil, fmt.Errorf("migrations %s and %s share version %d", all[i-1].Name, migration.Name, migration.Version)
		}
		versions[migration.Version] = migration.Name
	}
	if err := check(versions); err != nil {
		return nil, err
	}
	return all, nil
}

func versionOf(name string) (int, error) {
	stem, ok := strings.CutSuffix(name, ".up.sql")
	if !ok {
		return 0, fmt.Errorf("migration %q does not end in .up.sql", name)
	}
	digits, _, ok := strings.Cut(stem, "_")
	if !ok {
		return 0, fmt.Errorf("migration %q is not named <version>_<slug>.up.sql", name)
	}
	version, err := strconv.Atoi(digits)
	if err != nil || version < 1 {
		return 0, fmt.Errorf("migration %q does not begin with a version number", name)
	}
	return version, nil
}
