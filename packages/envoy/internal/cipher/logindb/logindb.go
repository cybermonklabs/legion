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

	"github.com/jackc/pgx/v5"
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

// Database is the login's tables, which stand in Schema of the database behind Pool. Its methods know
// the login's list of migrations alone, never the broker's.
type Database struct {
	Pool   *pgxpool.Pool
	Schema string

	store *store.Store
}

// In is the login's tables in schema of st, a database that is open already. Whoever opened st closes it.
func In(st *store.Store, schema string) *Database {
	return &Database{Pool: st.Pool, Schema: schema, store: st}
}

// MigrationDue says whether Migrate has something to do or to refuse. It waits for no lock of a broker
// that is migrating.
func (d *Database) MigrationDue(ctx context.Context) (bool, error) {
	migrations, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		return false, fmt.Errorf("the migrations of the NATS login: %w", err)
	}
	recorded, err := pgmigrate.ReadRecorded(ctx, d.Pool, versionTable)
	if err != nil {
		return false, fmt.Errorf("read which tables of the NATS login are made: %w", err)
	}
	check := pgmigrate.CheckRecorded(migrations, recorded)
	return len(check.Pending)+len(check.Backfills)+len(check.Refusals) > 0, nil
}

// Migrate makes the login's tables, and takes the ones that are there as they are. A Migrate that ctx
// ends leaves none of its changes, and the next one makes them all. That one can wait 15 seconds for
// the lock of the migrations, since pgx closes a connection that gives no answer only then.
func (d *Database) Migrate(ctx context.Context) error {
	if err := d.store.MigrateSet(ctx, Migrations()); err != nil {
		return fmt.Errorf("migrate the tables of the NATS login: %w", err)
	}
	return nil
}

// CheckVersions reads what the login's database records against this release's list, and writes nothing.
func (d *Database) CheckVersions(ctx context.Context) (*pgmigrate.VersionCheck, error) {
	return d.store.CheckSetVersions(ctx, Migrations())
}

// LabelKey reads the key of the connections' labels. Its error wraps pgx.ErrNoRows where the key's row
// is missing.
func (d *Database) LabelKey(ctx context.Context) ([]byte, error) {
	var key []byte
	if err := d.Pool.QueryRow(ctx, `select key from `+pgx.Identifier{d.Schema, "connection_label_key"}.Sanitize()).Scan(&key); err != nil {
		return nil, fmt.Errorf("read the key of the connections' labels: %w", err)
	}
	return key, nil
}

// Close closes the database that Open answered.
func (d *Database) Close() { d.store.Close() }

const defaultSchema = "public"

// Open answers the database at databaseURL without a connection to it, so that the broker starts while
// it is away, and names setting in each error. The schema of its tables is the one search_path of the
// URL, or else public. No attempt to connect lasts longer than dial, unless the URL sets a
// connect_timeout.
func Open(ctx context.Context, setting, databaseURL string, dial time.Duration, opts ...store.Option) (*Database, error) {
	var schema string
	var fault error
	st, err := store.New(ctx, setting, databaseURL, append(opts, func(pool *pgxpool.Config) {
		if pool.ConnConfig.ConnectTimeout <= 0 {
			pool.ConnConfig.ConnectTimeout = dial
		}
		schema, fault = pinSchema(setting, pool.ConnConfig.RuntimeParams)
	})...)
	if err != nil {
		return nil, err
	}
	if fault != nil {
		st.Close()
		return nil, fault
	}
	return In(st, schema), nil
}

func pinSchema(setting string, params map[string]string) (string, error) {
	schema := defaultSchema
	for name, value := range params {
		if strings.EqualFold(name, "search_path") {
			schema = value
		}
	}
	if schema == "" || schema != strings.ToLower(schema) || strings.ContainsAny(schema, `", $`) {
		return "", fmt.Errorf("%s: its search_path is not the name of one schema in small letters and without quotes, in which the tables of the NATS login stand", setting)
	}
	pgdsn.SetRuntimeParam(params, "search_path", schema)
	return schema, nil
}
