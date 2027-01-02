package store

import (
	"context"
	"embed"
	"io/fs"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// Every file in migrations, so pgmigrate.Load judges each one; pgmigratetest.CheckEmbedsEveryFile
// states why the pattern is all:migrations and holds the tree to it.
//
//go:embed all:migrations
var migrationFiles embed.FS

// Store is the broker's own database.
type Store struct {
	*DB
}

const DSNSetting = "BROKER_DATABASE_URL"

func Open(ctx context.Context, databaseURL string, opts ...Option) (*Store, error) {
	db, err := OpenDB(ctx, DSNSetting, databaseURL, opts...)
	if err != nil {
		return nil, err
	}
	return &Store{DB: db}, nil
}

// Over is a Store over a pool that is open already.
func Over(pool *pgxpool.Pool) *Store {
	return &Store{DB: &DB{Pool: pool}}
}

func (s *Store) Migrate(ctx context.Context) error {
	// arch: sends id=broker-pg-schema in="Secrets broker" to="Postgres" via="Postgres wire protocol" crosses="Broker schema and migration records" direction="two-way"
	return s.MigrateSet(ctx, ownMigrations)
}

var ownMigrations = MigrationSet{Files: migrationFiles, Table: versionTable, Earlier: earlierTexts}

var earlierTexts = pgmigrate.EarlierTexts{Versions: map[int]string{
	63: "a499b256c945f6414b8c4beb1d68945f1a515cb369639d45aa1aeed469296201",
}}

func MigrationsDigest() (string, error) { return ownMigrations.Digest() }

const versionTable = "broker_schema_migrations"

func (s *Store) migrate(ctx context.Context, fsys fs.FS) error {
	return s.MigrateSet(ctx, MigrationSet{Files: fsys, Table: versionTable})
}

func (s *Store) CheckVersions(ctx context.Context) (*pgmigrate.VersionCheck, error) {
	return s.CheckSetVersions(ctx, ownMigrations)
}
