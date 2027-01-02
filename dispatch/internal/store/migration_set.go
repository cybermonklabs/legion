package store

import (
	"sync"

	"github.com/cybermonklabs/legion/internal/pgmigrate"
)

var embeddedMigrations = sync.OnceValues(func() ([]pgmigrate.Migration, error) {
	set, err := pgmigrate.LoadBuilt(Migrations(), "migrations")
	if err != nil {
		return nil, err
	}
	if err := pgmigrate.RecordEarlierTexts(set, pgmigrate.EarlierTexts{FirstText: true}); err != nil {
		return nil, err
	}
	return set, nil
})
