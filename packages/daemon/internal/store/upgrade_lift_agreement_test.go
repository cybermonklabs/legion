package store

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const liftClass = "claim.suspended.operator"

type classLift string

const (
	classRefused  classLift = "refused"
	classReported classLift = "reported"
	classSilent   classLift = "neither reported nor refused"
)

type bootPath string

const (
	bootConverted      bootPath = "the conversion"
	bootPerFile        bootPath = "the per-file path"
	bootRefusedClass   bootPath = "a refusal over the class"
	bootRefusedUnknown bootPath = "a refusal over a version this build does not embed"
)

func liftCase(t *testing.T) upgradeClassCase {
	t.Helper()
	tc, named := upgradeClassCases()[liftClass]
	if !named || !coldPathStops(t)[liftClass] {
		t.Fatalf("%s is no refusing class of the cold upgrade path, so this test watches no lift", liftClass)
	}
	return tc
}

func seedTheLiftClass(t *testing.T, st *Store) {
	t.Helper()
	tc := liftCase(t)
	recordBoot(t, st, precheckProject)
	execAll(t, st, append(tc.seed(classIssue, "in_progress", 0), tc.quiet...)...)
}

func repairMigration(t *testing.T) migrations.Migration {
	t.Helper()
	all := embedded(t)
	at := slices.IndexFunc(all, func(migration migrations.Migration) bool { return migration.Version == migrations.UpgradeRepair })
	if at < 0 {
		t.Fatalf("this build embeds no migration %d, whose tables hold the cutover row", migrations.UpgradeRepair)
	}
	return all[at]
}

func liftStoreThatConverts(t *testing.T) (*Store, string) {
	t.Helper()
	st, dsn := sOldStore(t)
	seedTheLiftClass(t, st)
	return st, dsn
}

func liftStoreWithAnUnembeddedVersion(t *testing.T) (*Store, string) {
	t.Helper()
	st, dsn := sOldStore(t)
	seedTheLiftClass(t, st)
	return notConverted(t, st), dsn
}

func liftStoreAlreadyConverted(t *testing.T) (*Store, string) {
	t.Helper()
	st, dsn := sOldStore(t)
	seedTheLiftClass(t, st)
	execAll(t, st, repairMigration(t).SQL,
		`insert into upgrade_cutover (state, recorded_versions, admission_contract)
			values ('converted', (select coalesce(array_agg(v.version order by v.version), '{}') from schema_version v),
				'`+pg.LeaderAdmissionContract+`')`)
	return st, dsn
}

func liftStorePastTheSurvivalVersions(t *testing.T) (*Store, string) {
	t.Helper()
	st, dsn := sOldStore(t)
	seedTheLiftClass(t, st)
	if _, err := st.migrate(t.Context(), migrationsThrough(t, migrations.UpgradeRepair-1)); err != nil {
		t.Fatalf("migrate the store over every survival version with no conversion: %v", err)
	}
	return st, dsn
}

func liftOfTheClass(t *testing.T, precheck UpgradePrecheck, version int64) classLift {
	t.Helper()
	findings := findingsOfClass(precheck, version, liftClass)
	reported := slices.ContainsFunc(notesOfClass(precheck, version, liftClass),
		func(note UpgradeNote) bool { return !note.OutOfWorkflow && note.Rows > 0 })
	switch {
	case len(findings) > 0 && reported:
		t.Fatalf("the precheck both refuses %s with %+v and reports its rows; want one of the two", liftClass, findings)
	case len(findings) > 0:
		return classRefused
	case reported:
		return classReported
	}
	return classSilent
}

func bootPathOf(t *testing.T, seed, booted *Store) (bootPath, int) {
	t.Helper()
	before := conversionCutovers(t, seed)
	applied, err := booted.MigrateForBoot(testwait.Context(t), precheckProject)
	var refused *UpgradeRefusedError
	switch {
	case errors.As(err, &refused) && len(refused.Unrecognised) > 0:
		return bootRefusedUnknown, applied
	case errors.As(err, &refused):
		return bootRefusedClass, applied
	case err != nil:
		t.Fatalf("the boot migrated %d: %v", applied, err)
	}
	for _, row := range conversionCutovers(t, seed) {
		if strings.HasSuffix(row, " "+cutoverConverted) && !slices.Contains(before, row) {
			return bootConverted, applied
		}
	}
	return bootPerFile, applied
}

// The precheck lifts a refusing class exactly for the stores the boot converts. Over the same
// rows of one refusing class, the conversion decision, what the precheck does with that class,
// and the path the boot takes agree: the class is reported where the decision converts and the
// boot converts, and refused where the decision does not and the boot refuses or migrates file by
// file. Its control is to make the lift read another predicate of the decision, such as attempts
// rather than converts, which lifts the class of the store recording an unembedded version while
// the boot refuses it.
func TestThePrecheckLiftsARefusingClassExactlyWhereTheBootConverts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		store    func(t *testing.T) (*Store, string)
		converts bool
		lift     classLift
		path     bootPath
		applies  bool
	}{
		{name: "a store the daemon before this build wrote", store: liftStoreThatConverts,
			converts: true, lift: classReported, path: bootConverted, applies: true},
		{name: "a store that records a version this build does not embed", store: liftStoreWithAnUnembeddedVersion,
			lift: classRefused, path: bootRefusedUnknown},
		{name: "a store whose cutover row stands converted", store: liftStoreAlreadyConverted,
			lift: classRefused, path: bootRefusedClass},
		{name: "a store with no survival version pending", store: liftStorePastTheSurvivalVersions,
			lift: classSilent, path: bootPerFile, applies: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			st, dsn := row.store(t)

			decision, err := st.conversionAtBoot(t.Context(), seedRecorded(t, st), embedded(t))
			if err != nil {
				t.Fatalf("read the conversion decision of %s: %v", row.name, err)
			}
			converts := decision.converts()
			lift := liftOfTheClass(t, precheckRead(t, st, precheckProject), liftCase(t).version)
			path, applied := bootPathOf(t, st, bootingStore(t, dsn, precheckProject))

			if converts != row.converts {
				t.Errorf("the conversion decision over %s converts = %t, want %t", row.name, converts, row.converts)
			}
			if lift != row.lift {
				t.Errorf("the precheck over %s leaves %s %s, want it %s", row.name, liftClass, lift, row.lift)
			}
			if path != row.path {
				t.Errorf("the boot of %s took %s and applied %d, want %s", row.name, path, applied, row.path)
			}
			if (applied > 0) != row.applies {
				t.Errorf("the boot of %s applied %d migrations, want applied = %t", row.name, applied, row.applies)
			}
			if converts != (lift == classReported) {
				t.Errorf("over %s the decision converts = %t and the precheck leaves %s %s; the lift and the decision disagree",
					row.name, converts, liftClass, lift)
			}
			if converts != (path == bootConverted) {
				t.Errorf("over %s the decision converts = %t and the boot took %s; the boot and the decision disagree",
					row.name, converts, path)
			}
		})
	}
}
