package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// UpgradeRefusedError is the boot's refusal to migrate. Result is the precheck that stopped it.
// Version is the migration whose own transaction refused, and zero where the read-only pre-check
// refused before the first pending migration. AppliedVersions is every migration this boot
// committed before the refusal, in the order it applied them; each committed in its own
// transaction and stays applied. Applied counts them, and LastApplied is the last of them, zero
// where the boot applied none. RecordedVersions is every version schema_version recorded when the
// boot refused, ascending. WaysBack names the migration of each version of AppliedVersions, in
// the same order, and whether its header carries a way back.
type UpgradeRefusedError struct {
	Result           UpgradePrecheck
	Version          int64
	Applied          int
	LastApplied      int64
	AppliedVersions  []int64
	RecordedVersions []int64
	WaysBack         []UpgradeWayBack
}

// UpgradeWayBack is a migration the boot applied before it refused: its version, its name
// (<version>_<name>), and whether the last paragraph of its header is its way back. A migration
// that carries no way back is gone past by a restore of the database from a point-in-time clone
// taken before its schema_version.applied_at.
type UpgradeWayBack struct {
	Version   int64  `json:"version"`
	Migration string `json:"migration"`
	WayBack   bool   `json:"way_back"`
}

const rollbackGuide = "docs/kubernetes/the-ways-back-a-rollback-runs.md"

const rollbackPages = "docs/rollbacks"

// Stopped says where the boot stopped and which migrations it applied first, then the rule for the
// release that may start on the store over the versions schema_version records, the rollback that
// lets one start that the rule refuses, and the way back or the restore of each migration this boot
// applied. It is the refusal's one text: Error and the boot's log line both carry it.
func (e *UpgradeRefusedError) Stopped() string {
	var text strings.Builder
	switch {
	case e.Version == 0:
		text.WriteString("the upgrade precheck stopped the boot before its first migration, and this boot applied none")
	case e.Applied == 0:
		fmt.Fprintf(&text, "the upgrade precheck stopped the boot inside the transaction of migration %d, before this boot applied any migration", e.Version)
	default:
		applied := make([]string, 0, len(e.AppliedVersions))
		for _, version := range e.AppliedVersions {
			applied = append(applied, strconv.FormatInt(version, 10))
		}
		fmt.Fprintf(&text, "the upgrade precheck stopped the boot inside the transaction of migration %d, after this boot applied %s, %s in that order, "+
			"the last of them %d; they stay applied", e.Version, counted(e.Applied, "migration"), strings.Join(applied, " "), e.LastApplied)
	}
	fmt.Fprintf(&text, "; schema_version records %s, and no release may start on this store that does not hold every one of them, "+
		"until a rollback takes back the versions that release lacks, with every daemon stopped: the way back of each, newest first, "+
		"or the restore of the database a migration's header requires", counted(len(e.RecordedVersions), "version"))
	for _, way := range e.WaysBack {
		if way.WayBack {
			fmt.Fprintf(&text, "; the way back of %s is the last paragraph of its header", way.Migration)
			continue
		}
		fmt.Fprintf(&text, "; %s carries no way back, so going back past it restores the database from a point-in-time clone "+
			"taken before its schema_version.applied_at", way.Migration)
	}
	text.WriteString("; read " + rollbackPages + "/<migration>.md where the repository holds one, and the sections " +
		`"Which ways back", "In what order" and "How to run them" of ` + rollbackGuide)
	return text.String()
}

func counted(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return strconv.Itoa(n) + " " + noun + "s"
}

// Error is Stopped, then the precheck's status, its error code and each finding. It names nothing
// of the connection, the server or the database.
func (e *UpgradeRefusedError) Error() string {
	var text strings.Builder
	text.WriteString(e.Stopped())
	text.WriteString("; status ")
	text.WriteString(e.Result.Status)
	text.WriteString(", error ")
	text.WriteString(e.Code())
	for _, finding := range e.FindingLines() {
		text.WriteString("; ")
		text.WriteString(finding)
	}
	return text.String()
}

// Code is the precheck's error code, and "none" where the precheck holds none.
func (e *UpgradeRefusedError) Code() string {
	if e.Result.Error == nil {
		return "none"
	}
	return *e.Result.Error
}

// CheckLines names each check and the status it reached, for a log line that prints nothing else.
func (e *UpgradeRefusedError) CheckLines() []string {
	lines := make([]string, 0, len(e.Result.Checks))
	for _, check := range e.Result.Checks {
		lines = append(lines, check.Name+" "+check.Status)
	}
	return lines
}

// FindingLines names each finding's migration, condition, row count, issues and projects, for the
// same line.
func (e *UpgradeRefusedError) FindingLines() []string {
	lines := make([]string, 0, len(e.Result.Findings))
	for _, finding := range e.Result.Findings {
		line := "migration " + strconv.FormatInt(finding.Migration, 10) +
			" condition " + finding.Condition +
			" rows " + strconv.FormatInt(finding.Rows, 10)
		if len(finding.Issues) > 0 {
			line += " issues " + strings.Join(finding.Issues, " ")
		}
		if len(finding.Projects) > 0 {
			line += " projects " + strings.Join(finding.Projects, " ")
		}
		lines = append(lines, line)
	}
	return lines
}

// MigrateForBoot applies every pending migration, as Migrate does, except that it refuses an
// upgrade that would lose why work was stopped. A database that records no version yet, and one
// with no guarded version pending, migrate with no check. Otherwise the precheck reads the store
// once before the first pending migration, and each pending guarded version is checked again
// inside its own transaction (RecheckUpgradeVersion), where a share lock holds back a writer that
// could still make the loss between the two reads. A refusal answers an *UpgradeRefusedError. Each
// migration commits in its own transaction, so a refusal inside version V leaves applied every
// pending version the boot reached before V: the error names them in the order the boot applied
// them, with the way back of each, and the versions from V onwards stay unapplied. The versions
// the error names as recorded are those the refusing read saw: the pre-check's snapshot, or V's
// transaction, which holds the migration lock from its read of schema_version to its end.
func (s *Store) MigrateForBoot(ctx context.Context, project string) (int, error) {
	all, err := migrations.All()
	if err != nil {
		return 0, err
	}
	ctx = pg.InClass(ctx, pg.ClassBoot)
	recorded, held, err := s.pool.pg.RecordedVersions(ctx)
	if err != nil {
		return 0, err
	}
	if !held {
		return s.pool.pg.Migrate(ctx, all)
	}
	var pending []int64
	for _, migration := range all {
		if !recorded[migration.Version] {
			pending = append(pending, int64(migration.Version))
		}
	}
	guarded := UpgradeGuardedVersions()
	if !slices.ContainsFunc(pending, func(version int64) bool { return slices.Contains(guarded, version) }) {
		return s.pool.pg.Migrate(ctx, all)
	}
	var result UpgradePrecheck
	var checked []int64
	if err := pg.TransactRaw(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead},
		func(ctx context.Context, tx pgx.Tx) error {
			var err error
			if checked, err = recordedVersionList(ctx, tx); err != nil {
				return err
			}
			result = PrecheckUpgrade(ctx, tx, project)
			return nil
		}); err != nil {
		return 0, err
	}
	if upgradeStopsTheBoot(result, pending) {
		return 0, &UpgradeRefusedError{Result: result, AppliedVersions: []int64{}, RecordedVersions: checked, WaysBack: []UpgradeWayBack{}}
	}
	committed := []int64{}
	var passed int64
	applied, err := s.pool.pg.MigrateGuarded(ctx, all, func(ctx context.Context, tx *pg.MigrationTx, version int) error {
		if passed != 0 {
			committed = append(committed, passed)
			passed = 0
		}
		if slices.Contains(guarded, int64(version)) {
			recordedNow, err := recordedVersionList(ctx, tx)
			if err != nil {
				return err
			}
			if again := RecheckUpgradeVersion(ctx, tx, project, int64(version)); again.Stops() {
				return &UpgradeRefusedError{Result: again, Version: int64(version), RecordedVersions: recordedNow}
			}
		}
		passed = int64(version)
		return nil
	})
	var refused *UpgradeRefusedError
	if errors.As(err, &refused) {
		refused.AppliedVersions = committed
		refused.Applied = len(committed)
		if len(committed) > 0 {
			refused.LastApplied = committed[len(committed)-1]
		}
		refused.WaysBack = waysBackOf(all, committed)
		return applied, refused
	}
	return applied, err
}

func recordedVersionList(ctx context.Context, q UpgradePrecheckReader) ([]int64, error) {
	rows, err := q.Query(ctx, "select version::bigint from schema_version order by version")
	if err != nil {
		return nil, fmt.Errorf("read schema_version: %w", err)
	}
	versions, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("read schema_version: %w", err)
	}
	return versions, nil
}

func waysBackOf(all []migrations.Migration, versions []int64) []UpgradeWayBack {
	ways := make([]UpgradeWayBack, 0, len(versions))
	for _, version := range versions {
		at := slices.IndexFunc(all, func(migration migrations.Migration) bool { return int64(migration.Version) == version })
		_, err := migrations.WayBack(int(version))
		ways = append(ways, UpgradeWayBack{Version: version, Migration: strings.TrimSuffix(all[at].Name, ".up.sql"), WayBack: err == nil})
	}
	return ways
}

func upgradeStopsTheBoot(result UpgradePrecheck, pending []int64) bool {
	if !result.Stops() {
		return false
	}
	accounted := false
	for _, check := range result.Checks {
		switch check.Status {
		case UpgradeRefused:
			return true
		case UpgradeUnknown, CheckUninitialized:
			if !checkWaitsForItsOwnVersion(check, pending) {
				return true
			}
			accounted = true
		}
	}
	return !accounted
}

func checkWaitsForItsOwnVersion(check UpgradeCheck, pending []int64) bool {
	if check.Code() != PrecheckErrorSchema {
		return false
	}
	versions := UpgradeCheckVersions(check.Name)
	if len(versions) == 0 {
		return false
	}
	first := slices.Min(versions)
	return slices.ContainsFunc(pending, func(version int64) bool { return version < first })
}
