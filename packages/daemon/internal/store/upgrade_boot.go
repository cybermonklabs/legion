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

// UpgradeRefusedError is the boot's refusal to migrate: the precheck that stopped it, the version
// whose own transaction refused, which is zero where the refusal came before the first pending
// migration, and the recorded versions this build does not embed, which make the store's version
// set one no conversion recognises.
type UpgradeRefusedError struct {
	Result       UpgradePrecheck
	Version      int64
	Unrecognised []int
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

// FindingLines names each finding's migration, condition, row count, issues and projects, and each
// recorded version this build does not embed, for the same line.
func (e *UpgradeRefusedError) FindingLines() []string {
	lines := make([]string, 0, len(e.Result.Findings)+len(e.Unrecognised))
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
	for _, version := range e.Unrecognised {
		lines = append(lines, "migration "+strconv.Itoa(version)+" condition "+unrecognisedCondition)
	}
	return lines
}

const unrecognisedCondition = "the store records a version this build does not embed, so no conversion recognises its version set"

// MigrateForBoot applies every pending migration, except that it refuses an upgrade that would
// lose why work was stopped. A database that records no version yet migrates with no check. A
// store whose standing upgrade_cutover row is neither converted nor native, with a lossy version
// pending, converts in one transaction when every version it records is one this build embeds:
// the writer census, legacy_agent_waits and obsolete_holds refuse it before the conversion and
// again under its locks, and the conversion captures what suspension_preservation counts. Such a
// store that records a version this build does not embed stops before any schema change. Every
// other store with a guarded version pending is checked once before the first pending migration,
// and each pending guarded version again inside its own transaction. A refusal answers an
// *UpgradeRefusedError and applies nothing from the version that refused onwards.
func (s *Store) MigrateForBoot(ctx context.Context, project string) (int, error) {
	return s.migrateForBoot(ctx, project, preservationSteps())
}

func (s *Store) migrateForBoot(ctx context.Context, project string, steps conversionSteps) (int, error) {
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
	decision, err := s.conversionAtBoot(ctx, recorded, all)
	if err != nil {
		return 0, err
	}
	guarded := UpgradeGuardedVersions()
	if !decision.attempts() && !slices.ContainsFunc(pending, func(version int64) bool { return slices.Contains(guarded, version) }) {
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
	if decision.attempts() {
		if refused := conversionRefusal(result, pending, decision.unrecognised); refused != nil {
			return 0, refused
		}
		return s.convertForBoot(ctx, project, all, steps)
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

// upgradeConversionDecision is what this build does with a store's version set: whether a
// migration the conversion carries is pending, whether a cutover row already settles the store,
// and which recorded versions this build does not embed. The boot and the precheck read the same
// decision, so the check the precheck lifts is lifted exactly for the stores the boot converts.
type upgradeConversionDecision struct {
	unrecognised []int
	survival     bool
	settled      bool
}

func conversionDecisionOf(recorded map[int]bool, all []migrations.Migration, standing string) upgradeConversionDecision {
	pending, unrecognised := conversionRecognises(recorded, all)
	return upgradeConversionDecision{
		unrecognised: unrecognised,
		survival:     survivalPending(pending),
		settled:      standing == cutoverConverted || standing == cutoverNative,
	}
}

func (d upgradeConversionDecision) attempts() bool { return d.survival && !d.settled }

func (d upgradeConversionDecision) converts() bool { return d.attempts() && len(d.unrecognised) == 0 }

func (s *Store) conversionAtBoot(ctx context.Context, recorded map[int]bool, all []migrations.Migration) (upgradeConversionDecision, error) {
	var standing string
	if err := pg.TransactRaw(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		standing, err = readStandingCutover(ctx, tx)
		return err
	}); err != nil {
		return upgradeConversionDecision{}, err
	}
	return conversionDecisionOf(recorded, all, standing), nil
}

func upgradeStopsTheBoot(result UpgradePrecheck, pending []int64) bool {
	if !result.Stops() {
		return false
	}
	for _, check := range result.Checks {
		switch check.Status {
		case UpgradeRefused:
			return true
		case UpgradeUnknown, CheckUninitialized:
			if !checkWaitsForItsOwnVersion(check, pending) {
				return true
			}
		}
	}
	return false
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
