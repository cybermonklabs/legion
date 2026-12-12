package pg

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// Migrate applies the missing migrations in order. A migration and its version row commit under
// the migration key in the same transaction. Already-recorded versions require one read only.
func (p *Pool) Migrate(ctx context.Context, all []migrations.Migration) (int, error) {
	if ClassOf(ctx) != ClassBoot {
		ctx = InClass(ctx, ClassBoot)
	}
	var recorded map[int]bool
	err := TransactRaw(ctx, begins{p}, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		recorded, err = recordedVersions(ctx, tx)
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("read schema_version: %w", err)
	}
	applied := 0
	for _, migration := range all {
		if recorded[migration.Version] {
			continue
		}
		ran, err := p.applyMigration(ctx, migration)
		if err != nil {
			return applied, fmt.Errorf("apply migration %s: %w", migration.Name, err)
		}
		if ran {
			applied++
		}
	}
	return applied, nil
}

type migrationReader interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

func recordedVersions(ctx context.Context, tx migrationReader) (map[int]bool, error) {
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

func (p *Pool) applyMigration(ctx context.Context, migration migrations.Migration) (bool, error) {
	session, err := p.Session(ctx)
	if err != nil {
		return false, err
	}
	defer session.Release(ctx)
	ran := false
	err = session.Migrate(ctx, func(ctx context.Context, tx *MigrationTx) error {
		recorded, err := versionRecorded(ctx, tx, migration.Version)
		if err != nil || recorded {
			return err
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
	return ran, err
}

func widenSchemaVersion(ctx context.Context, tx *MigrationTx) error {
	var dataType string
	err := tx.QueryRow(ctx, `select data_type from information_schema.columns
		where table_schema = current_schema() and table_name = 'schema_version' and column_name = 'version'`).Scan(&dataType)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the type of schema_version.version: %w", err)
	}
	if dataType != "integer" {
		return nil
	}
	if _, err := tx.Exec(ctx, "alter table schema_version alter column version type bigint"); err != nil {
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

// SchemaVersionExists checks whether schema_version exists in the current schema.
func SchemaVersionExists(ctx context.Context, tx interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) (bool, error) {
	var exists bool
	if err := tx.QueryRow(ctx, "select to_regclass('schema_version') is not null").Scan(&exists); err != nil {
		return false, fmt.Errorf("look for schema_version: %w", err)
	}
	return exists, nil
}
