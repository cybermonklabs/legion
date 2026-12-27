package pg

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// MigrationGuard answers whether the pending version may apply. It runs inside that version's
// migration transaction, under the migration lock, after the recorded-version read and before the
// version's SQL. An error rolls that transaction back, so the version records nothing and applies
// nothing, and stops the loop before every later version.
type MigrationGuard func(ctx context.Context, tx *MigrationTx, version int) error

func (p *Pool) Migrate(ctx context.Context, all []migrations.Migration) (int, error) {
	return p.MigrateGuarded(ctx, all, nil)
}

// MigrateGuarded applies every pending migration of all, asking guard about each one first.
func (p *Pool) MigrateGuarded(ctx context.Context, all []migrations.Migration, guard MigrationGuard) (int, error) {
	ctx = InClass(ctx, ClassBoot)
	var recorded map[int]bool
	var readErr error
	err := TransactRaw(ctx, begins{p}, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		recorded, readErr = recordedVersions(ctx, tx)
		return readErr
	})
	switch {
	case readErr != nil:
		return 0, readErr
	case err != nil:
		return 0, fmt.Errorf("read schema_version: %w", err)
	}
	applied := 0
	for _, migration := range all {
		if recorded[migration.Version] {
			continue
		}
		ran, err := p.applyMigration(ctx, migration, guard)
		if err != nil {
			return applied, fmt.Errorf("apply migration %s: %w", migration.Name, err)
		}
		if ran {
			applied++
		}
	}
	return applied, nil
}

func recordedVersions(ctx context.Context, tx pgx.Tx) (map[int]bool, error) {
	exists, err := SchemaVersionExists(ctx, tx)
	if err != nil || !exists {
		return nil, err
	}
	rows, err := tx.Query(ctx, "select version::bigint from schema_version")
	if err != nil {
		return nil, fmt.Errorf("read schema_version: %w", err)
	}
	recorded := map[int]bool{}
	var version int
	if _, err := pgx.ForEachRow(rows, []any{&version}, func() error {
		recorded[version] = true
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read schema_version: %w", err)
	}
	return recorded, nil
}

// RecordedVersions answers the migration versions the database records, and whether it holds a
// schema_version at all. A database that holds none is fresh and has lost nothing.
func (p *Pool) RecordedVersions(ctx context.Context) (map[int]bool, bool, error) {
	ctx = InClass(ctx, ClassBoot)
	var recorded map[int]bool
	var held bool
	var readErr error
	err := TransactRaw(ctx, begins{p}, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		held, readErr = SchemaVersionExists(ctx, tx)
		if readErr != nil || !held {
			return readErr
		}
		recorded, readErr = recordedVersions(ctx, tx)
		return readErr
	})
	switch {
	case readErr != nil:
		return nil, false, readErr
	case err != nil:
		return nil, false, fmt.Errorf("read schema_version: %w", err)
	}
	return recorded, held, nil
}

func (p *Pool) applyMigration(ctx context.Context, migration migrations.Migration, guard MigrationGuard) (bool, error) {
	session, err := p.Session(ctx)
	if err != nil {
		return false, err
	}
	defer session.release(ctx, migration.Name)
	ran := false
	err = session.Migrate(ctx, func(ctx context.Context, tx *MigrationTx) error {
		recorded, err := versionRecorded(ctx, tx, migration.Version)
		if err != nil || recorded {
			return err
		}
		if migration.Version == migrations.RetainedTaskHistory {
			if _, err := tx.Exec(ctx, `select set_config('legion.migrating_project', $1, true)`, p.GateProject()); err != nil {
				return err
			}
		}
		if guard != nil {
			if err := guard(ctx, tx, migration.Version); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, migration.SQL); err != nil {
			return err
		}
		if migration.Version > math.MaxInt32 {
			if err := widenSchemaVersion(ctx, tx); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, "insert into schema_version (version) values ($1::bigint)", migration.Version); err != nil {
			return fmt.Errorf("record version %d: %w", migration.Version, err)
		}
		ran = true
		return nil
	})
	if err != nil {
		return false, err
	}
	return ran, nil
}

type MigrationTx struct{ tx pgx.Tx }

func (t *MigrationTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return t.tx.Exec(ctx, sql, storableArgs(args)...)
}

func (t *MigrationTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return t.tx.Query(ctx, sql, storableArgs(args)...)
}

func (t *MigrationTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return t.tx.QueryRow(ctx, sql, storableArgs(args)...)
}

func (s *Session) Migrate(ctx context.Context, fn func(ctx context.Context, tx *MigrationTx) error) error {
	s.reset = true
	return pgx.BeginTxFunc(ctx, s.conn, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := TakeLock(ctx, tx, KeyMigrate); err != nil {
			return fmt.Errorf("lock the schema: %w", err)
		}
		return fn(ctx, &MigrationTx{tx: tx})
	})
}

func widenSchemaVersion(ctx context.Context, tx *MigrationTx) error {
	schema, table, exists, err := schemaVersionSchema(ctx, tx)
	if err != nil || !exists || !table {
		return err
	}
	var dataType string
	err = tx.QueryRow(ctx, `select data_type from information_schema.columns
		where table_schema = $1 and table_name = 'schema_version' and column_name = 'version'`, schema).Scan(&dataType)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the type of schema_version.version: %w", err)
	}
	if dataType != "integer" {
		return nil
	}
	if _, err := tx.Exec(ctx, "alter table "+pgx.Identifier{schema, "schema_version"}.Sanitize()+" alter column version type bigint"); err != nil {
		return fmt.Errorf("widen schema_version.version to bigint: %w", err)
	}
	return nil
}

func versionRecorded(ctx context.Context, tx *MigrationTx, version int) (bool, error) {
	exists, err := SchemaVersionExists(ctx, tx)
	if err != nil || !exists {
		return false, err
	}
	var recorded bool
	if err := tx.QueryRow(ctx, "select exists (select 1 from schema_version where version = $1::bigint)", version).Scan(&recorded); err != nil {
		return false, fmt.Errorf("read schema_version: %w", err)
	}
	return recorded, nil
}

// SchemaVersionExists answers whether a relation named schema_version is in a schema of the search
// path, where an unqualified schema_version resolves. It reads pg_catalog.pg_class, which a
// statement at read committed reads afresh, so under the migration lock it sees a schema_version
// that another process committed while this one waited; to_regclass can answer from this backend's
// catalog cache, which waiting on an advisory lock does not refresh.
func SchemaVersionExists(ctx context.Context, q rowQuerier) (bool, error) {
	_, _, exists, err := schemaVersionSchema(ctx, q)
	return exists, err
}

type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func schemaVersionSchema(ctx context.Context, q rowQuerier) (schema string, table, exists bool, err error) {
	err = q.QueryRow(ctx, `select n.nspname::text, c.relkind in ('r', 'p') from pg_catalog.pg_class c
		join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where c.relname = 'schema_version' and n.nspname = any (current_schemas(true))
		order by array_position(current_schemas(true), n.nspname) limit 1`).Scan(&schema, &table)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, false, nil
	}
	if err != nil {
		return "", false, false, fmt.Errorf("look for schema_version: %w", err)
	}
	return schema, table, true, nil
}
