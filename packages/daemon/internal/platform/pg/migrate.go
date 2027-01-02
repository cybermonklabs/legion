package pg

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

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
		return 0, readErr
	case err != nil:
		return 0, fmt.Errorf("read schema_version: %w", err)
	}
	applied := 0
	for _, migration := range all {
		if recorded[migration.Version] {
			continue
		}
		added, err := p.applyMigration(ctx, migration)
		if err != nil {
			return applied, fmt.Errorf("apply migration %s: %w", migration.Name, err)
		}
		applied += added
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

func (p *Pool) applyMigration(ctx context.Context, migration migrations.Migration) (int, error) {
	session, err := p.Session(ctx)
	if err != nil {
		return 0, err
	}
	defer session.release(ctx, migration.Name)
	var added int
	err = session.MigrateUngated(ctx, func(ctx context.Context, tx *MigrationTx) error {
		recorded, err := versionRecorded(ctx, tx, migration.Version)
		if err != nil || recorded {
			return err
		}
		if migration.Version == migrations.RetainedTaskHistory {
			if _, err := tx.Exec(ctx, `select set_config('legion.migrating_project', $1, true)`, p.GateProject()); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, migration.SQL); err != nil {
			return err
		}
		if migration.Version > math.MaxInt32 || migration.SatisfiesVersion > math.MaxInt32 {
			if err := widenSchemaVersion(ctx, tx); err != nil {
				return err
			}
		}
		added, err = recordVersion(ctx, tx, migration.Version)
		if err != nil || migration.SatisfiesVersion == 0 {
			return err
		}
		recorded, err = versionRecorded(ctx, tx, migration.SatisfiesVersion)
		if err != nil || recorded {
			return err
		}
		satisfied, err := recordVersion(ctx, tx, migration.SatisfiesVersion)
		added += satisfied
		return err
	})
	if err != nil {
		return 0, err
	}
	return added, nil
}

func recordVersion(ctx context.Context, tx *MigrationTx, version int) (int, error) {
	tag, err := tx.Exec(ctx, "insert into schema_version (version) values ($1::bigint)", version)
	if err != nil {
		return 0, fmt.Errorf("record version %d: %w", version, err)
	}
	return int(tag.RowsAffected()), nil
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

// MigrateUngated runs fn in one read-committed transaction under the schema lock, on the session's
// own connection. Where the server answers its COMMIT with an ERROR, the error wraps
// ErrCommitRefused. Where the reply to its commit is lost, it reads once whether the transaction
// committed: nil where it did, an error where it did not, and an error that wraps
// ErrCommitOutcomeUnknown where the store cannot say.
func (s *Session) MigrateUngated(ctx context.Context, fn func(ctx context.Context, tx *MigrationTx) error) error {
	s.reset = true
	tx, err := s.conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := TakeLock(ctx, tx, KeyMigrate); err != nil {
		return fmt.Errorf("lock the schema: %w", err)
	}
	if err := fn(ctx, &MigrationTx{tx: tx}); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var xid string
	if err := tx.QueryRow(ctx, `select coalesce(pg_current_xact_id_if_assigned()::text, '')`).Scan(&xid); err != nil {
		return fmt.Errorf("read the transaction's id before its commit: %w", err)
	}
	lost := tx.Commit(ctx)
	var answer *pgconn.PgError
	switch {
	case lost == nil:
		return nil
	case errors.As(lost, &answer) && fault.TransactCommitReply(lost) == fault.CommitAnswered:
		return &commitRefusedError{err: lost}
	case fault.TransactCommitReply(lost) != fault.CommitAmbiguous:
		return lost
	case xid == "":
		// The transaction wrote nothing, so whether it committed changes nothing.
		return nil
	}
	pool := begins{s.pool}
	reading, cancel := context.WithTimeout(ForConcurrentWorker(context.WithoutCancel(ctx)), outcomeReadBound)
	defer cancel()
	switch result, statusErr := readOutcome(reading, pool, xid); result {
	case outcomeCommitted:
		logOf(pool).Warn("store: a commit's reply was lost; the store says the transaction committed", "transaction", xid, "error", lost)
		return nil
	case outcomeAborted:
		return &notCommittedError{xid: xid, lost: lost}
	default:
		return &outcomeUnknownError{xid: xid, lost: lost, status: statusErr}
	}
}

// ErrCommitRefused says that the server answered a transaction's COMMIT with an ERROR: the
// transaction rolled back.
var ErrCommitRefused = errors.New("the server refused the commit")

type commitRefusedError struct{ err error }

func (e *commitRefusedError) Error() string { return e.err.Error() }

func (e *commitRefusedError) Is(target error) bool { return target == ErrCommitRefused }

func (e *commitRefusedError) Unwrap() error { return e.err }

// TransactionOfUnknownOutcome is the ID of the transaction whose outcome err says the store could
// not say, and "" where err says no such thing.
func TransactionOfUnknownOutcome(err error) string {
	var unknown *outcomeUnknownError
	if errors.As(err, &unknown) {
		return unknown.xid
	}
	return ""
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
