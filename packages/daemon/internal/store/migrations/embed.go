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

type Migration struct {
	Version int
	Name    string
	SQL     string
}

func All() ([]Migration, error) {
	return Load(files)
}

const StepRecordsRollForward = 20261117064152

const TaskCopies = 20261202072600

const OutboxKinds = 20261203030347

const GatewayClass = 20261204093820

const PhaseCompletedAtBackfill = 20261221145941

const ExplicitNonMergingTasks = 20261224173145

const TaskRetros = 20261224173806

const RetainedTaskHistory = 20261225051501

const MergeHeadConfirmation = 20261225095322

// UpgradeRepair is the migration of the upgrade repair's records and of the leader_admission fence.
const UpgradeRepair = 20261227053450

// LossyVersions are the migrations whose statements destroy a fact the upgrade repair keeps: the boot
// converts a store with any of them pending and no converted or native upgrade cutover in one
// transaction that captures those facts, or refuses it before any write when it records a version
// this build does not embed.
var LossyVersions = []int{
	20261223231252, 20261224031636, 20261224031758, 20261225235258, 20261225235259,
	20261225235300, 20261225235301, 20261225235302, 20261225235303, 20261225235304, 20261225235305,
	20261225235306, 20261225235355, 20261225235356,
}

var ErrNoWayBack = errors.New("the migration carries no way back")

const noWayBack = "carries no way back"

func WayBack(version int) (string, error) {
	all, err := All()
	if err != nil {
		return "", err
	}
	return wayBack(all, version)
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
