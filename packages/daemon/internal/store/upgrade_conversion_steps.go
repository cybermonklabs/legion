package store

import (
	"context"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

var survivalVersions = []int{
	20261223231252, 20261224031636, 20261224031758,
	20261225235258, 20261225235259, 20261225235300, 20261225235301, 20261225235302, 20261225235303,
	20261225235304, 20261225235305, 20261225235306, 20261225235355, 20261225235356,
}

type upgradeConversion struct {
	id       string
	project  string
	recorded map[int]bool
	pending  []migrations.Migration
}

type conversionSteps struct {
	before func(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion, version int) error
	after  func(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion, version int) error
	repair func(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion) error
	verify func(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion) error
}

func conversionRecognises(recorded map[int]bool, all []migrations.Migration) (pending []migrations.Migration, unknown []int) {
	known := make(map[int]bool, len(all))
	for _, migration := range all {
		known[migration.Version] = true
		if !recorded[migration.Version] {
			pending = append(pending, migration)
		}
	}
	for version := range recorded {
		if !known[version] {
			unknown = append(unknown, version)
		}
	}
	slices.Sort(unknown)
	return pending, unknown
}

func survivalPending(pending []migrations.Migration) bool {
	return slices.ContainsFunc(pending, func(migration migrations.Migration) bool {
		return slices.Contains(survivalVersions, migration.Version)
	})
}
