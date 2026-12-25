package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate/pgmigratetest"
)

//nolint:paralleltest // The shared checks capture the process's default logger.
func TestASupersededMigrationIsSkipped(t *testing.T) {
	pgmigratetest.RunSupersedeChecks(t, versionTable, func(t *testing.T) pgmigratetest.SupersedeDatabase {
		s := emptySchemaStore(t)
		return pgmigratetest.SupersedeDatabase{Database: s.Pool, Migrate: s.migrate, Connect: func(ctx context.Context) (*pgx.Conn, error) {
			return pgx.ConnectConfig(ctx, s.Pool.Config().ConnConfig.Copy())
		}}
	})
}
