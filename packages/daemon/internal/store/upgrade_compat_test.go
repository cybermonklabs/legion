package store

import (
	"errors"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

var survivalTableVersions = []int{
	20261223231252, 20261224031636, 20261224031758, 20261225235258, 20261225235259, 20261225235300, 20261225235301,
	20261225235302, 20261225235303, 20261225235304, 20261225235305, 20261225235306, 20261225235355, 20261225235356,
}

func TestBothCopiesOfTheLossyListNameTheFilesOfTheSurvivalTable(t *testing.T) {
	t.Parallel()
	if !slices.Equal(migrations.LossyVersions, survivalTableVersions) {
		t.Errorf("migrations.LossyVersions = %v, want the files of the survival table %v", migrations.LossyVersions, survivalTableVersions)
	}
	want := make([]string, 0, len(survivalTableVersions))
	for _, version := range survivalTableVersions {
		want = append(want, strconv.Itoa(version))
	}
	got := rowsAsText(t, migratedStore(t), `select key from upgrade_cutover, jsonb_object_keys(capture) key order by key`)
	if !slices.Equal(got, want) {
		t.Errorf("the repair migration's native cutover captures the versions %q, want the files of the survival table %q", got, want)
	}
}

func TestTheCompatibilityCheckRefusesAStoreWithALossyVersionPendingAndNoCutover(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, oldReleaseNewestVersion)
	before := rowsAsText(t, st, `select version::text from schema_version order by version`)
	err := st.RefuseLossyUpgrade(ctx)
	var refused *LossyUpgradeError
	if !errors.As(err, &refused) {
		t.Fatalf("the check of the old release's store = %v, want a LossyUpgradeError", err)
	}
	if !slices.Equal(refused.Pending, survivalTableVersions) {
		t.Fatalf("the refusal names pending versions %v, want every file of the survival table %v", refused.Pending, survivalTableVersions)
	}
	if after := rowsAsText(t, st, `select version::text from schema_version order by version`); !slices.Equal(after, before) {
		t.Fatalf("the refused check changed schema_version from %d rows to %d", len(before), len(after))
	}
}

func TestTheCompatibilityCheckRefusesWhereOnlyOneLossyVersionIsPending(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	last := survivalTableVersions[len(survivalTableVersions)-1]
	if _, err := st.migrate(t.Context(), everyMigrationBut(t, last)); err != nil {
		t.Fatal(err)
	}
	var refused *LossyUpgradeError
	if err := st.RefuseLossyUpgrade(t.Context()); !errors.As(err, &refused) || !slices.Equal(refused.Pending, []int{last}) {
		t.Fatalf("the check with %d pending = %v, want a refusal naming it alone", last, err)
	}
}

func TestTheCompatibilityCheckPassesAnEmptyStoreAnAlreadyUpgradedStoreAndARepairedStore(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	empty := emptyStore(t)
	if err := empty.RefuseLossyUpgrade(ctx); err != nil {
		t.Fatalf("the check of an empty store = %v, want it to bootstrap", err)
	}
	upgraded := emptyStore(t)
	if _, err := upgraded.migrate(ctx, everyMigrationBut(t, migrations.UpgradeRepair)); err != nil {
		t.Fatal(err)
	}
	if err := upgraded.RefuseLossyUpgrade(ctx); err != nil {
		t.Fatalf("the check of a store with every lossy version applied = %v, want it served", err)
	}
	if err := migratedStore(t).RefuseLossyUpgrade(ctx); err != nil {
		t.Fatalf("the check of a repaired store = %v, want it served", err)
	}
}

func TestTheCompatibilityCheckRefusesAReversedStoreWithALossyVersionPending(t *testing.T) {
	t.Parallel()
	const pending = 20261225235356
	for _, tc := range []struct {
		name     string
		reversal string
	}{
		{name: "the cutover row reversed", reversal: `update upgrade_cutover set state = 'reversed'`},
		{name: "the repair's way back run", reversal: wayBackOf(t, migrations.UpgradeRepair, "upgrade repair")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			execAll(t, st, tc.reversal, `delete from schema_version where version = `+strconv.Itoa(pending))
			var refused *LossyUpgradeError
			if err := st.RefuseLossyUpgrade(t.Context()); !errors.As(err, &refused) || !slices.Equal(refused.Pending, []int{pending}) {
				t.Fatalf("the check of a store with %s and %d pending = %v, want a refusal naming it alone", tc.name, pending, err)
			}
		})
	}
}
