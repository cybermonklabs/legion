package main

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

type relationIdentity struct {
	OID      uint32
	Schema   string
	Name     string
	Kind     string
	Owner    string
	TableOID uint32
}

func readRelationIdentity(ctx context.Context, q pgmigrate.Querier, name string) (relationIdentity, error) {
	var identity relationIdentity
	err := q.QueryRow(ctx, `select c.oid, n.nspname, c.relname, c.relkind::pg_catalog.text,
		pg_catalog.pg_get_userbyid(c.relowner), coalesce(i.indrelid, 0::pg_catalog.oid)
		from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		left join pg_catalog.pg_index i on i.indexrelid = c.oid
		where c.oid = pg_catalog.to_regclass($1)`, name).Scan(
		&identity.OID, &identity.Schema, &identity.Name, &identity.Kind, &identity.Owner, &identity.TableOID)
	if err != nil {
		return relationIdentity{}, fmt.Errorf("save relation %s identity: %w", name, err)
	}
	return identity, nil
}

type relationLock struct {
	OID  uint32
	Mode string
}

func grantedRelationLocks(ctx context.Context, q pgmigrate.Querier, pid uint32) ([]relationLock, error) {
	rows, err := q.Query(ctx, `select relation, mode from pg_catalog.pg_locks
		where pid = $1 and locktype = 'relation' and granted
		and database in (0, (select oid from pg_catalog.pg_database where datname = pg_catalog.current_database()))
		order by relation, mode`, pid)
	if err != nil {
		return nil, fmt.Errorf("read backend %d granted relation locks: %w", pid, err)
	}
	locks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (relationLock, error) {
		var lock relationLock
		err := row.Scan(&lock.OID, &lock.Mode)
		return lock, err
	})
	if err != nil {
		return nil, fmt.Errorf("decode backend %d granted relation locks: %w", pid, err)
	}
	return locks, nil
}

type migrationTimeout struct {
	Version          int
	Identity         pgmigrate.Identity
	PID              uint32
	LockTimeout      time.Duration
	StatementTimeout time.Duration
}

func readMigrationTimeout(ctx context.Context, tx pgx.Tx, migration pgmigrate.Migration) (*migrationTimeout, error) {
	var lockMilliseconds, statementMilliseconds int64
	if err := tx.QueryRow(ctx, `select
		(pg_catalog.extract('epoch', pg_catalog.current_setting('lock_timeout')::pg_catalog.interval) * 1000)::pg_catalog.int8,
		(pg_catalog.extract('epoch', pg_catalog.current_setting('statement_timeout')::pg_catalog.interval) * 1000)::pg_catalog.int8`).Scan(&lockMilliseconds, &statementMilliseconds); err != nil {
		return nil, fmt.Errorf("read migration %s effective lock_timeout and statement_timeout: %w", migration.Name, err)
	}
	return &migrationTimeout{
		Version: migration.Version, Identity: migration.Identity(), PID: tx.Conn().PgConn().PID(),
		LockTimeout: time.Duration(lockMilliseconds) * time.Millisecond, StatementTimeout: time.Duration(statementMilliseconds) * time.Millisecond,
	}, nil
}

type migrationTransaction struct {
	Version     int
	Identity    pgmigrate.Identity
	PID         uint32
	Locks       []relationLock
	ForeignKeys map[uint32]foreignKey
}

func captureMigrationTransaction(ctx context.Context, tx pgx.Tx, migration pgmigrate.Migration) (*migrationTransaction, error) {
	if _, err := tx.Exec(ctx, "set constraints all immediate"); err != nil {
		return nil, fmt.Errorf("drain migration %s deferred constraints: %w", migration.Name, err)
	}
	pid := tx.Conn().PgConn().PID()
	locks, err := grantedRelationLocks(ctx, tx, pid)
	if err != nil {
		return nil, fmt.Errorf("capture migration %s: %w", migration.Name, err)
	}
	keys, err := readForeignKeys(ctx, tx)
	if err != nil {
		return nil, fmt.Errorf("capture migration %s: %w", migration.Name, err)
	}
	return &migrationTransaction{Version: migration.Version, Identity: migration.Identity(), PID: pid, Locks: locks, ForeignKeys: keys}, nil
}

type migrationObservation struct {
	Timeout     *migrationTimeout
	Transaction *migrationTransaction
}

func (o migrationObservation) complete(migration pgmigrate.Migration) error {
	if o.Timeout == nil {
		return fmt.Errorf("migration %s observation incomplete: no pre-reset timeout capture", migration.Name)
	}
	if o.Transaction == nil {
		return fmt.Errorf("migration %s observation incomplete: no after-record transaction capture", migration.Name)
	}
	if o.Transaction.ForeignKeys == nil {
		return fmt.Errorf("migration %s observation incomplete: no after-record foreign-key catalog capture", migration.Name)
	}
	if o.Timeout.Version != migration.Version || o.Timeout.Identity != migration.Identity() ||
		o.Transaction.Version != migration.Version || o.Transaction.Identity != migration.Identity() ||
		o.Timeout.PID != o.Transaction.PID {
		return fmt.Errorf("migration %s observation incomplete: captures do not identify the same applying migration and backend", migration.Name)
	}
	return nil
}
