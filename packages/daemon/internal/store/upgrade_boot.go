package store

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// UpgradeRefusedError is the boot's refusal to migrate: the precheck that stopped it, and the
// version whose own transaction refused, which is zero where the read-only pre-check refused
// before the first pending migration.
type UpgradeRefusedError struct {
	Result  UpgradePrecheck
	Version int64
}

// Error names the precheck's status, its error code, the version that refused where one did, and
// each finding. It names nothing of the connection, the server or the database.
func (e *UpgradeRefusedError) Error() string {
	var text strings.Builder
	text.WriteString("the upgrade precheck stopped the boot before any schema change: status ")
	text.WriteString(e.Result.Status)
	text.WriteString(", error ")
	text.WriteString(e.Code())
	if e.Version != 0 {
		text.WriteString(", at migration ")
		text.WriteString(strconv.FormatInt(e.Version, 10))
	}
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
// inside its own transaction, where a share lock holds back a writer that could still make the
// loss between the two reads. A refusal answers an *UpgradeRefusedError and applies nothing from
// the version that refused onwards.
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
	if err := pg.TransactRaw(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead},
		func(ctx context.Context, tx pgx.Tx) error {
			result = PrecheckUpgrade(ctx, tx, project)
			return nil
		}); err != nil {
		return 0, err
	}
	if upgradeStopsTheBoot(result, pending) {
		return 0, &UpgradeRefusedError{Result: result}
	}
	applied, err := s.pool.pg.MigrateGuarded(ctx, all, func(ctx context.Context, tx *pg.MigrationTx, version int) error {
		if !slices.Contains(guarded, int64(version)) {
			return nil
		}
		again := RecheckUpgradeVersion(ctx, tx, project, int64(version))
		if again.Stops() {
			return &UpgradeRefusedError{Result: again, Version: int64(version)}
		}
		return nil
	})
	var refused *UpgradeRefusedError
	if errors.As(err, &refused) {
		return applied, refused
	}
	return applied, err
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
