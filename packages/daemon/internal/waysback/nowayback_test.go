package waysback

import (
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

func TestNoWayBackClassifiesEachMigrationThatCarriesNoWayBack(t *testing.T) {
	t.Parallel()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	none := map[int]migrations.Migration{}
	for _, migration := range all {
		if _, err := migrations.WayBackOf(migration); errors.Is(err, migrations.ErrNoWayBack) {
			none[migration.Version] = migration
		}
	}
	if len(none) == 0 {
		t.Fatal("UNKNOWN: no embedded migration carries no way back, so the test compared no entry")
	}
	for version, migration := range none {
		keeping, ok := NoWayBack[version]
		switch {
		case !ok:
			t.Errorf("%s carries no way back and NoWayBack does not classify it: say whether the release before reads the store it leaves (Kept) or a rollback past it restores the database (Restore)", migration.Name)
		case keeping != Kept && keeping != Restore:
			t.Errorf("NoWayBack gives %s the value %d, which is neither Kept nor Restore", migration.Name, keeping)
		}
		if _, asks := asksForRestore(migration.SQL); asks && keeping != Restore {
			t.Errorf("the header of %s asks for a restore, and NoWayBack does not say Restore", migration.Name)
		}
	}
	for version := range NoWayBack {
		if _, ok := none[version]; !ok {
			t.Errorf("NoWayBack classifies %d, which is no migration of this release that carries no way back", version)
		}
	}
	for _, version := range []int{33, 20261105231916} {
		if NoWayBack[version] != Restore {
			t.Errorf("NoWayBack does not say Restore for %d, whose header has the database restored", version)
		}
	}
}
