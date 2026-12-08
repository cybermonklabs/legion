package store

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/pgmigrate/pgmigratetest"
)

// A superseded transactional migration runs none of its text in the broker's runner, and its
// skip records its identity and the superseding version. The shared harness holds a row lock
// that the text would wait behind and checks that the skip ends within the runner's lock_timeout.
// Its control applies L before N exists and then checks that the full set leaves L's row unchanged.
// A non-transactional file is refused before anything applies, superseded or not.
func TestASupersededMigrationIsSkipped(t *testing.T) {
	// Not parallel: pgmigratetest.RunSupersedeChecks swaps the default logger with logtest.SetDefault and bounds migrate's elapsed time by its lock_timeout.
	pgmigratetest.RunSupersedeChecks(t, versionTable, false, func(t *testing.T, timeout time.Duration) (pgmigratetest.SupersedeDatabase, pgmigratetest.Migrate) {
		store := emptySchemaStore(t)
		store.locking = pgmigrate.Locking{Timeout: timeout}
		return store.Pool, store.migrate
	})
}
