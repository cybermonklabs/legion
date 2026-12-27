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

//go:embed *.up.sql *.rollback.sql
var files embed.FS

type Migration struct {
	Version int
	Name    string
	SQL     string
}

// RetainsHistoricalVersion says the release can keep this version when it
// is already recorded; it does not require or apply the version.
func (m Migration) RetainsHistoricalVersion() bool {
	return strings.HasSuffix(m.Name, ".retained.rollback.sql")
}

func All() ([]Migration, error) {
	return Load(files)
}

const StepRecordsRollForward = 20261117064152

const TaskCopies = 20261202072600

const OutboxKinds = 20261203030347

const GatewayClass = 20261204093820

const PhaseCompletedAtBackfill = 20261221145941

var ErrNoWayBack = errors.New("the migration carries no way back")

const noWayBack = "carries no way back"

func WayBack(version int) (string, error) {
	all, err := RollbackInventory()
	if err != nil {
		return "", err
	}
	return wayBack(all, version)
}

// RollbackInventory includes versions from other releases whose ways back
// this release can run. Only All supplies SQL to the forward migrator.
func RollbackInventory() ([]Migration, error) {
	all, err := All()
	if err != nil {
		return nil, err
	}
	archived, err := readMigrations(files, ".rollback.sql")
	if err != nil {
		return nil, err
	}
	all = append(all, archived...)
	return all, sortVersions(all)
}

func wayBack(all []Migration, version int) (string, error) {
	for _, migration := range all {
		if migration.Version != version {
			continue
		}
		return wayBackOf(migration)
	}
	return "", fmt.Errorf("no migration has version %d", version)
}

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

type MigrationWayBack struct {
	Migration
	Block string
}

func WaysBackAbove(version int) ([]MigrationWayBack, error) {
	all, err := All()
	if err != nil {
		return nil, err
	}
	return waysBackAbove(all, version)
}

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

func Load(fsys fs.FS) ([]Migration, error) {
	return load(fsys, migrationid.Check)
}

func load(fsys fs.FS, check func(map[int]string) error) ([]Migration, error) {
	all, err := readMigrations(fsys, ".up.sql")
	if err != nil {
		return nil, err
	}
	if err := sortVersions(all); err != nil {
		return nil, err
	}
	versions := make(map[int]string, len(all))
	for _, migration := range all {
		versions[migration.Version] = migration.Name
	}
	if err := check(versions); err != nil {
		return nil, err
	}
	return all, nil
}

func readMigrations(fsys fs.FS, suffix string) ([]Migration, error) {
	names, err := fs.Glob(fsys, "*"+suffix)
	if err != nil {
		return nil, fmt.Errorf("list migrations: %w", err)
	}
	all := make([]Migration, 0, len(names))
	for _, name := range names {
		version, err := versionOf(name, suffix)
		if err != nil {
			return nil, err
		}
		sql, err := fs.ReadFile(fsys, name)
		if err != nil {
			return nil, fmt.Errorf("read migration %s: %w", name, err)
		}
		if suffix == ".rollback.sql" {
			for line := range strings.SplitSeq(strings.TrimSpace(string(sql)), "\n") {
				if !strings.HasPrefix(line, "--") {
					return nil, fmt.Errorf("rollback-only migration %s contains SQL outside its comment block", name)
				}
			}
		}
		all = append(all, Migration{Version: version, Name: name, SQL: string(sql)})
	}
	return all, nil
}

func sortVersions(all []Migration) error {
	slices.SortFunc(all, func(a, b Migration) int { return cmp.Compare(a.Version, b.Version) })
	for i := 1; i < len(all); i++ {
		if all[i].Version == all[i-1].Version {
			return fmt.Errorf("migrations %s and %s share version %d", all[i-1].Name, all[i].Name, all[i].Version)
		}
	}
	return nil
}

func versionOf(name, suffix string) (int, error) {
	stem, ok := strings.CutSuffix(name, suffix)
	if !ok {
		return 0, fmt.Errorf("migration %q does not end in %s", name, suffix)
	}
	digits, _, ok := strings.Cut(stem, "_")
	if !ok {
		return 0, fmt.Errorf("migration %q is not named <version>_<slug>%s", name, suffix)
	}
	version, err := strconv.Atoi(digits)
	if err != nil || version < 1 {
		return 0, fmt.Errorf("migration %q does not begin with a version number", name)
	}
	return version, nil
}
