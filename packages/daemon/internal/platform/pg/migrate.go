package pg

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/lockobserve"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// Migrate applies each migration of all this database has not recorded, in the order of all, and
// reports how many it applied. A migration and its schema_version row commit together, so a
// half-applied schema is not a state the daemon can boot into. It runs in the boot class, whatever
// class ctx names.
//
// It reads every version schema_version records once, in one read-only transaction
// (recordedVersions), and applies only a migration that read does not show. A boot of a database
// that records every migration therefore opens that one transaction and none for any migration. An
// apply for each migration would spend a connection, a transaction, the lock and a session reset on
// each of them. The read is part of boot, so a row an operator deleted before boot, as a
// migration's way back does to re-arm it (20261111225552_phase_entry.up.sql), reads as missing, and
// its migration is applied. A migration the read shows missing still goes through applyMigration,
// which takes the lock and checks the version inside its own transaction: when two daemons boot
// beside each other and both read a migration as missing, the one that takes the lock second finds
// the version recorded, so no migration is applied twice.
func (p *Pool) Migrate(ctx context.Context, all []migrations.Migration) (int, error) {
	ctx = InClass(ctx, ClassBoot)
	var recorded map[int]bool
	var readErr error
	err := TransactRaw(ctx, begins{p}, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		recorded, readErr = recordedVersions(ctx, tx)
		return readErr
	})
	switch {
	case readErr != nil:
		// recordedVersions names the step that failed; only the transaction's own errors get one.
		return 0, readErr
	case err != nil:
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

// recordedVersions is every version schema_version records: the set Migrate reads once, before it
// applies anything. A database without the schema_version table records none: migration 1 is what
// creates it. The cast holds the result at bigint whichever type the column has, so a connection
// that read the versions before a timestamped migration widened the column is not left with a
// cached plan whose result type changed.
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

// applyMigration runs one migration unless the database already records it, and reports whether it
// ran. The check, the migration and the record share one transaction on a session of its own
// (Session.Migrate), which holds the migration lock to its end and resets the session before its
// connection goes back. A failed reset does not change the answer: the migration has already
// committed or rolled back, and the connection is closed, not pooled.
func (p *Pool) applyMigration(ctx context.Context, migration migrations.Migration) (bool, error) {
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

// MigrationTx is the transaction of one migration (Session.Migrate). Its statements are a
// migration's own text and the schema_version reads and writes around it, and they pass the
// argument rule.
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

// Migrate runs fn in one transaction on the session's connection, after it takes the migration
// lock (KeyMigrate), which the transaction holds to its end. The session is then reset before its
// connection goes back (Release): a migration's own text can run a SET without LOCAL, and its
// stored code can call set_config(..., false), and either stays on the session after the commit.
func (s *Session) Migrate(ctx context.Context, fn func(ctx context.Context, tx *MigrationTx) error) error {
	s.reset = true
	locks := lockobserve.NewScope(s.pool.lockObserver)
	ctx = lockobserve.WithScope(ctx, locks)
	defer locks.EndFrom(0)
	return pgx.BeginFunc(ctx, s.conn, func(tx pgx.Tx) error {
		if err := TakeLock(ctx, tx, KeyMigrate); err != nil {
			return fmt.Errorf("lock the schema: %w", err)
		}
		return fn(ctx, &MigrationTx{tx: tx})
	})
}

// widenSchemaVersion makes schema_version.version a bigint when it is still the integer 0001_init
// created: a 14-digit timestamp version is past int4's 2147483647, so the first such migration a
// database takes widens the column in its own transaction, before its row goes in. A column already
// widened is left alone, so this runs once however many timestamped migrations follow, and a
// database that has yet to create the table (migration 1 is what creates it) has nothing to widen.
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

// versionRecorded answers whether this database has already taken a migration. A database without
// the schema_version table has taken none: migration 1 is what creates it. The parameter is a
// bigint whatever the column still is: a 14-digit version has to reach the comparison to answer
// that it was never applied, which is what makes the widening run.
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

// SchemaVersionExists reports whether the schema_version table exists, which migration 1 creates.
func SchemaVersionExists(ctx context.Context, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}) (bool, error) {
	var exists bool
	if err := q.QueryRow(ctx, "select to_regclass('schema_version') is not null").Scan(&exists); err != nil {
		return false, fmt.Errorf("look for schema_version: %w", err)
	}
	return exists, nil
}
