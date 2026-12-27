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
// refused before the first pending migration. Applied is how many migrations this boot applied
// before the refusal; each committed in its own transaction and stays applied. LastApplied is the
// newest version schema_version records at the refusal: a release that does not ship it must not
// start on the store. Unrecognised is the recorded versions this build does not embed, which make
// the store's version set one no conversion recognises.
type UpgradeRefusedError struct {
	Result       UpgradePrecheck
	Version      int64
	Applied      int
	LastApplied  int64
	Unrecognised []int
}

// Error says where the boot stopped, how many migrations it applied first and the newest version
// the store records, then the precheck's status, its error code and each finding. It names nothing
// of the connection, the server or the database.
func (e *UpgradeRefusedError) Error() string {
	var text strings.Builder
	last := strconv.FormatInt(e.LastApplied, 10)
	switch {
	case e.Version == 0:
		text.WriteString("the upgrade precheck stopped the boot before its first migration, and this boot applied none")
	case e.Applied == 0:
		fmt.Fprintf(&text, "the upgrade precheck stopped the boot inside the transaction of migration %d, before this boot applied any migration", e.Version)
	default:
		applied := strconv.Itoa(e.Applied) + " migrations"
		if e.Applied == 1 {
			applied = "1 migration"
		}
		fmt.Fprintf(&text, "the upgrade precheck stopped the boot inside the transaction of migration %d, after this boot applied %s, the last of them %s; "+
			"they stay applied, so the release that ran before must not start on this store", e.Version, applied, last)
	}
	fmt.Fprintf(&text, "; the store records migrations through %s, and no release that lacks migration %s may start on it", last, last)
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

// MigrateForBoot applies every pending migration, as Migrate does, except that it refuses an
// upgrade that would lose why work was stopped. A database that records no version yet, and one
// with no guarded version pending and nothing to convert, migrate with no check. A store whose
// standing upgrade_cutover row is neither converted nor native, with a lossy version pending,
// converts in one transaction when every version it records is one this build embeds: the writer
// census, legacy_agent_waits and obsolete_holds refuse it before the conversion and again under its
// locks, a check that could not read the store stops it as it stops every other boot, and the
// conversion captures what suspension_preservation counts. Such a store that records a version
// this build does not embed stops before any schema change. Every other store is read by the
// precheck once before the first pending migration, and each pending guarded version is checked
// again inside its own transaction (RecheckUpgradeVersion), where a share lock holds back a writer
// that could still make the loss between the two reads. A refusal answers an
// *UpgradeRefusedError. On that per-file path each migration commits in its own transaction, so a
// refusal inside version V leaves every pending version below V applied: the error counts them and
// names the newest version the store records, and the versions from V onwards stay unapplied.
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
	decision, err := s.conversionAtBoot(ctx, recorded, all)
	if err != nil {
		return 0, err
	}
	pending := versionsOf(decision.pending)
	var newest int64
	for version := range recorded {
		newest = max(newest, int64(version))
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
			refused.LastApplied = newest
			return 0, refused
		}
		applied, err := s.convertForBoot(ctx, project, all, steps)
		if refused := (*UpgradeRefusedError)(nil); errors.As(err, &refused) {
			refused.LastApplied = newest
		}
		return applied, err
	}
	if upgradeStopsTheBoot(result, pending) {
		return 0, &UpgradeRefusedError{Result: result, LastApplied: newest}
	}
	var cleared int64
	applied, err := s.pool.pg.MigrateGuarded(ctx, all, func(ctx context.Context, tx *pg.MigrationTx, version int) error {
		newest = max(newest, cleared)
		cleared = int64(version)
		if !slices.Contains(guarded, int64(version)) {
			return nil
		}
		again := RecheckUpgradeVersion(ctx, tx, project, int64(version))
		if again.Stops() {
			return &UpgradeRefusedError{Result: again, Version: int64(version), LastApplied: newest}
		}
		return nil
	})
	var refused *UpgradeRefusedError
	if errors.As(err, &refused) {
		refused.Applied = applied
		return applied, refused
	}
	return applied, err
}

type upgradeConversionDecision struct {
	pending      []migrations.Migration
	unrecognised []int
	survival     bool
	settled      bool
}

func conversionDecisionOf(recorded map[int]bool, all []migrations.Migration, standing string) upgradeConversionDecision {
	pending, unrecognised := conversionRecognises(recorded, all)
	return upgradeConversionDecision{
		pending:      pending,
		unrecognised: unrecognised,
		survival:     survivalPending(pending),
		settled:      standing == cutoverConverted || standing == cutoverNative,
	}
}

func (d upgradeConversionDecision) attempts() bool { return d.survival && !d.settled }

func (d upgradeConversionDecision) converts() bool { return d.attempts() && len(d.unrecognised) == 0 }

func (s *Store) conversionAtBoot(ctx context.Context, recorded map[int]bool, all []migrations.Migration) (upgradeConversionDecision, error) {
	var cutover cutoverRow
	if err := pg.TransactRaw(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		cutover, err = readCutover(ctx, tx)
		return err
	}); err != nil {
		return upgradeConversionDecision{}, err
	}
	return conversionDecisionOf(recorded, all, cutover.state), nil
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
