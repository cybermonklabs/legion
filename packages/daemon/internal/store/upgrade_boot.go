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
// boot refused, newest first: by applied_at descending, then by version descending. Where the
// store records every version of 6ca8f1c4, RollbackTarget is RollbackTo6ca8f1c4 and Rollback is
// RollbackPlan's answer for it over RecordedVersions; otherwise RollbackTarget is "" and Rollback
// is empty. Both come from the store, so a second boot that applies nothing names the same.
// Unrecognised is the recorded versions this build does not embed, which make the store's version
// set one no conversion recognises.
type UpgradeRefusedError struct {
	Result           UpgradePrecheck
	Version          int64
	Applied          int
	LastApplied      int64
	AppliedVersions  []int64
	RecordedVersions []int64
	RollbackTarget   RollbackTarget
	Rollback         []RollbackStep
	Unrecognised     []int
}

const rollbackGuide = "docs/kubernetes/the-ways-back-a-rollback-runs.md"

const rollbackPages = "docs/rollbacks"

// Stopped says where the boot stopped, what this boot applied, the count of versions
// schema_version records and the rule for a release that may start on the store, the rollback to
// 6ca8f1c4 step by step, newest first, the rollback to any other release, and that nothing here
// runs a rollback. It is the refusal's one text: Error and the boot's log line both carry it.
func (e *UpgradeRefusedError) Stopped() string {
	var text strings.Builder
	if e.Version == 0 {
		text.WriteString("the upgrade precheck stopped the boot before its first migration")
	} else {
		fmt.Fprintf(&text, "the upgrade precheck stopped the boot inside the transaction of migration %d", e.Version)
	}
	if e.Applied == 0 {
		text.WriteString("; this boot applied no migration, and a store this boot did not change needs no rollback for this boot")
	} else {
		applied := make([]string, 0, len(e.AppliedVersions))
		for _, version := range e.AppliedVersions {
			applied = append(applied, strconv.FormatInt(version, 10))
		}
		fmt.Fprintf(&text, "; before that, this boot applied %s, %s in that order, the last of them %d, and they stay applied",
			counted(e.Applied, "migration"), strings.Join(applied, " "), e.LastApplied)
	}
	fmt.Fprintf(&text, "; schema_version records %s, and a release may start on this store only where each version it records "+
		"is one that release holds or one that stands for it", counted(len(e.RecordedVersions), "version"))
	text.WriteString(e.rollbackTo6ca8f1c4())
	text.WriteString("; for any other release, take back, with every daemon stopped, each version the store records and that release lacks, " +
		"newest first, as the command in " + rollbackGuide + ` ("The command that prints them") prints for its tag; ` +
		"this build proves for no other release that it runs with a version that carries no way back")
	text.WriteString("; before each way back, read the header of its migration and " + rollbackPages + "/<migration>.md where the repository holds one, " +
		`as the guide's "How to run them" says; this boot runs no rollback`)
	return text.String()
}

func (e *UpgradeRefusedError) rollbackTo6ca8f1c4() string {
	const named = "6ca8f1c4 (the migrations of legion-v34.1.0)"
	switch {
	case e.RollbackTarget != RollbackTo6ca8f1c4:
		return "; the store does not record every version of " + named + ", so this build names no rollback to it"
	case len(e.Rollback) == 0:
		return "; " + named + " holds every version the store records, so a rollback to it takes nothing back"
	}
	var text strings.Builder
	text.WriteString("; to take the store back to " + named + ", with every daemon stopped, newest first, where way_back runs the last " +
		"paragraph of the migration's header, standing leaves the version recorded and unknown means nothing proves 6ca8f1c4 runs with it recorded:")
	var unknown []string
	for i, step := range e.Rollback {
		if i > 0 {
			text.WriteString(",")
		}
		name := step.Migration
		if name == "" {
			name = strconv.FormatInt(step.Version, 10)
		}
		text.WriteString(" " + name + " " + string(step.Action))
		if step.Reason != "" {
			text.WriteString(" (" + step.Reason + ")")
		}
		if step.Action == RollbackUnknown {
			unknown = append(unknown, strconv.FormatInt(step.Version, 10))
		}
	}
	if len(unknown) > 0 {
		fmt.Fprintf(&text, "; 6ca8f1c4 may not start while %s is recorded: remove the stop the findings name and boot this release again",
			strings.Join(unknown, " or "))
	}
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

const unrecognisedCondition = "the store records a version this build does not embed, so no conversion recognises its version set"

// MigrateForBoot applies every pending migration, as Migrate does, except that it refuses an
// upgrade that would lose why work was stopped. A database that records no version yet, and one
// with no guarded version pending and nothing to convert, migrate with no check. A store whose
// standing upgrade_cutover row is neither converted nor native, with a lossy version pending,
// converts in one transaction when every version it records is one this build embeds: the writer
// census, legacy_agent_waits and obsolete_holds refuse it before the conversion and again under its
// locks, a check that could not read the store stops it as it stops every other boot, and the
// conversion captures what suspension_preservation counts. Such a store that records a version
// this build does not embed stops before any schema change. A conversion commits all of it or
// none, so its refusal names no version applied, and the versions it names as recorded, with the
// rollback it plans from them, are the pre-check's snapshot. Every other store is read by the
// precheck once before the first pending migration, and each pending guarded version is checked
// again inside its own transaction (RecheckUpgradeVersion), where a share lock holds back a writer
// that could still make the loss between the two reads. A refusal answers an
// *UpgradeRefusedError. On that per-file path each migration commits in its own transaction, so a
// refusal inside version V leaves applied every pending version the boot reached before V: the
// error names them in the order the boot applied them, and the versions from V onwards stay
// unapplied. The versions the error names as recorded, and the rollback it plans from them, are
// those the refusing read saw: the pre-check's snapshot, or V's transaction, which holds the
// migration lock from its read of schema_version to its end.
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
	guarded := UpgradeGuardedVersions()
	if !decision.attempts() && !slices.ContainsFunc(pending, func(version int64) bool { return slices.Contains(guarded, version) }) {
		return s.pool.pg.Migrate(ctx, all)
	}
	var result UpgradePrecheck
	var checked []int64
	if err := pg.TransactRaw(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead},
		func(ctx context.Context, tx pgx.Tx) error {
			var err error
			if checked, err = recordedNewestFirstOf(ctx, tx); err != nil {
				return err
			}
			result = PrecheckUpgrade(ctx, tx, project)
			return nil
		}); err != nil {
		return 0, err
	}
	if decision.attempts() {
		if refused := conversionRefusal(result, pending, decision.unrecognised); refused != nil {
			refused.AppliedVersions, refused.RecordedVersions = []int64{}, checked
			return 0, withRollback(refused)
		}
		applied, err := s.convertForBoot(ctx, project, all, steps)
		if refused := (*UpgradeRefusedError)(nil); errors.As(err, &refused) {
			refused.AppliedVersions, refused.RecordedVersions = []int64{}, checked
			return applied, withRollback(refused)
		}
		return applied, err
	}
	if upgradeStopsTheBoot(result, pending) {
		return 0, withRollback(&UpgradeRefusedError{Result: result, AppliedVersions: []int64{}, RecordedVersions: checked})
	}
	committed := []int64{}
	var passed int64
	applied, err := s.pool.pg.MigrateGuarded(ctx, all, func(ctx context.Context, tx *pg.MigrationTx, version int) error {
		if passed != 0 {
			committed = append(committed, passed)
			passed = 0
		}
		if slices.Contains(guarded, int64(version)) {
			recordedNow, err := recordedNewestFirstOf(ctx, tx)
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
		return applied, withRollback(refused)
	}
	return applied, err
}

func withRollback(refused *UpgradeRefusedError) error {
	refused.RollbackTarget, refused.Rollback = "", []RollbackStep{}
	recorded := make(map[int64]bool, len(refused.RecordedVersions))
	for _, version := range refused.RecordedVersions {
		recorded[version] = true
	}
	for _, version := range RollbackTargetVersions(RollbackTo6ca8f1c4) {
		if !recorded[version] {
			return refused
		}
	}
	steps, err := rollbackPlanOf(refused.RecordedVersions, RollbackTo6ca8f1c4)
	if err != nil {
		return errors.Join(refused, fmt.Errorf("plan the rollback to %s: %w", RollbackTo6ca8f1c4, err))
	}
	refused.RollbackTarget, refused.Rollback = RollbackTo6ca8f1c4, steps
	return refused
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
