package store

import (
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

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
	if !slices.Equal(refused.Pending, migrations.LossyVersions) {
		t.Fatalf("the refusal names pending versions %v, want every lossy version %v", refused.Pending, migrations.LossyVersions)
	}
	if after := rowsAsText(t, st, `select version::text from schema_version order by version`); !slices.Equal(after, before) {
		t.Fatalf("the refused check changed schema_version from %d rows to %d", len(before), len(after))
	}
}

func TestTheCompatibilityCheckRefusesWhereOnlyOneLossyVersionIsPending(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	last := migrations.LossyVersions[len(migrations.LossyVersions)-1]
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
	st := migratedStore(t)
	execAll(t, st, wayBackOf(t, migrations.UpgradeRepair, "upgrade repair"),
		`delete from schema_version where version = 20261225235356`)
	var refused *LossyUpgradeError
	if err := st.RefuseLossyUpgrade(t.Context()); !errors.As(err, &refused) {
		t.Fatalf("the check of a reversed store with a lossy version pending = %v, want a refusal", err)
	}
}
