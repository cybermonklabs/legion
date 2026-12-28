// Package logindb is the database of the login at the NATS hub: the writer hold of
// internal/cipher/natshold, the mail paths of internal/cipher/sessionpath and the key of the
// connections' labels. A stack names it with BROKER_NATS_LOGIN_DATABASE_URL, and without that its
// tables stand in the broker's own database.
//
// The login leaves the broker in a later release, so no statement reads a table of both: each table
// here has to work where the broker's own tables are not.
package logindb

import (
	"context"
	"embed"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/pgdsn"
)

const versionTable = "nats_login_schema_migrations"

//go:embed all:migrations
var migrationFiles embed.FS

// Migrations is the list that the login's database records, apart from the broker's own list also
// where both stand in one database.
func Migrations() store.MigrationSet {
	return store.MigrationSet{Files: migrationFiles, Table: versionTable}
}

// Migrate makes the login's tables in st, and takes the ones that are there as they are.
func Migrate(ctx context.Context, st *store.Store) error {
	if err := st.MigrateSet(ctx, Migrations()); err != nil {
		return fmt.Errorf("migrate the tables of the NATS login: %w", err)
	}
	return nil
}

// CheckVersions is store.Store.CheckVersions for the login's list.
func CheckVersions(ctx context.Context, st *store.Store) (*pgmigrate.VersionCheck, error) {
	return st.CheckSetVersions(ctx, Migrations())
}

const defaultSchema = "public"

// Open answers the database at databaseURL without a connection to it, so that the broker starts while
// it is away, and names setting in each error. The schema of its tables is the one search_path of the
// URL, or else public. No attempt to connect lasts longer than dial, unless the URL sets a
// connect_timeout.
func Open(ctx context.Context, setting, databaseURL string, dial time.Duration, opts ...store.Option) (*store.Store, string, error) {
	var schema string
	var fault error
	st, err := store.New(ctx, setting, databaseURL, append(opts, func(pool *pgxpool.Config) {
		if pool.ConnConfig.ConnectTimeout <= 0 {
			pool.ConnConfig.ConnectTimeout = dial
		}
		schema, fault = pinSchema(setting, pool.ConnConfig.RuntimeParams)
	})...)
	if err != nil {
		return nil, "", err
	}
	if fault != nil {
		st.Close()
		return nil, "", fault
	}
	return st, schema, nil
}

func pinSchema(setting string, params map[string]string) (string, error) {
	schema := defaultSchema
	for name, value := range params {
		if strings.EqualFold(name, "search_path") {
			schema = value
		}
	}
	if schema == "" || strings.ContainsAny(schema, `", $`) {
		return "", fmt.Errorf("%s: its search_path is not the name of one schema, in which the tables of the NATS login stand", setting)
	}
	pgdsn.SetRuntimeParam(params, "search_path", schema)
	return schema, nil
}
