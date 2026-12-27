package main

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func capture(ctx context.Context, c *cluster, t target) (facts migrationFacts, catalog savedCatalog, err error) {
	facts.Migration = t.migration.Name
	if err := verifyRecorded(ctx, c.admin, t.before); err != nil {
		return facts, catalog, err
	}
	if err := checkCatalogForms(ctx, c.admin); err != nil {
		return facts, catalog, fmt.Errorf("the prefix's schema: %w", err)
	}
	if catalog, err = readCatalog(ctx, c.admin); err != nil {
		return facts, catalog, err
	}
	record := recordTransaction
	if t.migration.NonTransactional {
		record = recordConcurrent
	}
	if err := record(ctx, c, t, catalog, &facts); err != nil {
		return facts, catalog, err
	}
	return facts, catalog, verifyRecorded(ctx, c.admin, t.through)
}

func recordTransaction(ctx context.Context, c *cluster, t target, catalog savedCatalog, facts *migrationFacts) error {
	run, err := apply(ctx, c, t, inspection{})
	if err != nil {
		return err
	}
	if err := run.finish(); err != nil {
		return err
	}
	if err := run.complete(t); err != nil {
		return err
	}
	elapsedFrom := run.attempt.started
	if t.migration.Name == documentBlockPositionMigration {
		if run.attempt.began.IsZero() {
			return fmt.Errorf("migration %s observation incomplete: the start of its transaction before the runner's pre-SQL lock was not seen", t.migration.Name)
		}
		elapsedFrom = run.attempt.began
		facts.ElapsedFromBegin = true
	}
	facts.AttemptBegan = run.attempt.began
	facts.AttemptStarted = run.attempt.started
	facts.AttemptEnded = run.attempt.ended
	facts.LockTimeout = run.observation.Timeout.LockTimeout
	facts.StatementTimeout = &run.observation.Timeout.StatementTimeout
	facts.Elapsed = run.attempt.ended.Sub(elapsedFrom)
	facts.Transactions = []transactionFact{{
		Label:            "transaction",
		Locks:            catalog.existing(run.observation.Transaction.Locks),
		ForeignKeys:      changedForeignKeys(catalog.foreignKeys, run.observation.Transaction.ForeignKeys),
		StatementTimeout: &run.observation.Timeout.StatementTimeout,
	}}
	return nil
}

func inspectTransaction(ctx context.Context, c *cluster, t target) (elapsed, reading time.Duration, err error) {
	run, err := apply(ctx, c, t, inspection{transaction: func(ctx context.Context, tx pgx.Tx) error { return checkCatalogForms(ctx, tx) }})
	if err != nil {
		return 0, 0, err
	}
	if err := run.finish(); err != nil {
		return 0, 0, err
	}
	return run.attempt.ended.Sub(run.attempt.started), run.observing, run.complete(t)
}

const installWitness = `
	create schema migration_witness;
	create table migration_witness.held (pid integer, tag text, xid text, dropped oid, relation oid, mode text);
	create function migration_witness.record() returns event_trigger language plpgsql security definer set search_path = pg_catalog as $$
	begin
		insert into migration_witness.held
		select pid, tg_tag, pg_current_xact_id()::text, null, relation, mode from pg_locks
		where pid = pg_backend_pid() and locktype = 'relation' and granted
			and database in (0, (select oid from pg_database where datname = current_database()));
	end $$;
	create function migration_witness.record_drop() returns event_trigger language plpgsql security definer set search_path = pg_catalog as $$
	begin
		insert into migration_witness.held
		select pg_backend_pid(), tg_tag, pg_current_xact_id()::text, objid, null, null from pg_event_trigger_dropped_objects()
		where object_type = 'index' and original;
	end $$;
	create event trigger migration_witness_held on ddl_command_end when tag in ('CREATE INDEX', 'DROP INDEX')
		execute function migration_witness.record();
	create event trigger migration_witness_dropped on sql_drop when tag in ('DROP INDEX')
		execute function migration_witness.record_drop();`

const removeWitness = `
	drop event trigger migration_witness_held;
	drop event trigger migration_witness_dropped;
	drop schema migration_witness cascade`

const buildTag = "CREATE INDEX"

type witnessRow struct {
	Tag      string
	XID      string
	Dropped  *uint32
	Relation *uint32
	Mode     *string
}

func recordConcurrent(ctx context.Context, c *cluster, t target, catalog savedCatalog, facts *migrationFacts) error {
	before, err := readIndexes(ctx, c.admin)
	if err != nil {
		return err
	}
	if _, err := c.admin.Exec(ctx, installWitness); err != nil {
		return fmt.Errorf("install the witness of the concurrent operation's locks: %w", err)
	}
	var witnessed []witnessRow
	run, err := apply(ctx, c, t, inspection{concurrent: func(ctx context.Context, conn *pgx.Conn) error {
		rows, err := c.admin.Query(ctx, "select tag, xid, dropped, relation, mode from migration_witness.held where pid = $1", int32(conn.PgConn().PID()))
		if err != nil {
			return err
		}
		if witnessed, err = pgx.CollectRows(rows, pgx.RowToStructByPos[witnessRow]); err != nil {
			return fmt.Errorf("read the witness of the concurrent operation's locks: %w", err)
		}
		if _, err := c.admin.Exec(ctx, removeWitness); err != nil {
			return fmt.Errorf("remove the witness of the concurrent operation's locks: %w", err)
		}
		return checkCatalogForms(ctx, conn)
	}})
	if err != nil {
		return err
	}
	if err := run.finish(); err != nil {
		return err
	}
	if err := run.complete(t); err != nil {
		return err
	}
	if len(witnessed) == 0 {
		return fmt.Errorf("migration %s observation incomplete: its concurrent operation left no record of its locks", t.migration.Name)
	}
	after, err := readIndexes(ctx, c.admin)
	if err != nil {
		return err
	}
	facts.LockTimeout = pgmigrate.IndexBuildLockTimeout
	facts.Elapsed = run.attempt.answered.Sub(run.attempt.started)
	facts.Transactions = concurrentTransactions(witnessed, catalog, after)
	if facts.Indexes, err = indexChanges(before, after); err != nil {
		return err
	}
	if unseenBuild(witnessed, *facts, catalog) {
		return fmt.Errorf("migration %s observation incomplete: its concurrent build made no index and left no lock on an existing table, so no session was held on the table that it names", t.migration.Name)
	}
	return nil
}

func unseenBuild(witnessed []witnessRow, facts migrationFacts, catalog savedCatalog) bool {
	return len(touched(facts, catalog)) == 0 && slices.ContainsFunc(witnessed, func(row witnessRow) bool { return row.Tag == buildTag })
}

func concurrentTransactions(witnessed []witnessRow, catalog savedCatalog, after map[uint32]indexState) []transactionFact {
	held := map[string][]relationLock{}
	dropped := map[string]uint32{}
	for _, row := range witnessed {
		switch {
		case row.Relation != nil && row.Mode != nil:
			held[row.XID] = append(held[row.XID], relationLock{OID: *row.Relation, Mode: *row.Mode})
		case row.Dropped != nil:
			if _, remains := after[*row.Dropped]; !remains {
				dropped[row.XID] = *row.Dropped
			}
		}
	}
	var transactions []transactionFact
	for _, xid := range slices.Sorted(maps.Keys(held)) {
		transactions = append(transactions, transactionFact{Label: "concurrent operation's transaction " + xid, DroppedIndex: dropped[xid], Locks: catalog.existing(held[xid])})
	}
	return transactions
}

type indexState struct {
	OID    uint32
	Table  uint32
	Name   string
	Usable bool
}

func readIndexes(ctx context.Context, q pgmigrate.Querier) (map[uint32]indexState, error) {
	rows, err := q.Query(ctx, `select c.oid, i.indrelid, n.nspname || '.' || c.relname, i.indisvalid and i.indisready and i.indislive
		from pg_index i join pg_class c on c.oid = i.indexrelid join pg_namespace n on n.oid = c.relnamespace`)
	if err != nil {
		return nil, fmt.Errorf("read the schema's indexes: %w", err)
	}
	states, err := pgx.CollectRows(rows, pgx.RowToStructByPos[indexState])
	if err != nil {
		return nil, fmt.Errorf("read the schema's indexes: %w", err)
	}
	indexes := make(map[uint32]indexState, len(states))
	for _, state := range states {
		indexes[state.OID] = state
	}
	return indexes, nil
}

func indexChanges(before, after map[uint32]indexState) ([]indexChange, error) {
	var changes []indexChange
	for oid, index := range before {
		if _, remains := after[oid]; !remains {
			changes = append(changes, indexChange{OID: oid, TableOID: index.Table, Name: index.Name})
		}
	}
	for oid, index := range after {
		if _, existed := before[oid]; existed {
			continue
		}
		if !index.Usable {
			return nil, fmt.Errorf("the concurrent operation left the index %s, oid %d, INVALID", index.Name, oid)
		}
		changes = append(changes, indexChange{OID: oid, TableOID: index.Table, Name: index.Name, Created: true})
	}
	slices.SortFunc(changes, func(a, b indexChange) int { return cmp.Compare(a.OID, b.OID) })
	return changes, nil
}

func touched(facts migrationFacts, catalog savedCatalog) []savedRelation {
	named := map[uint32]savedRelation{}
	for _, tx := range facts.Transactions {
		for _, lock := range tx.Locks {
			named[lock.Relation.OID] = lock.Relation
			if lock.Relation.Workload.OID != 0 {
				if owner, saved := catalog.relations[lock.Relation.Workload.OID]; saved {
					named[owner.OID] = owner
				}
			}
		}
	}
	for _, index := range facts.Indexes {
		if table, saved := catalog.relations[index.TableOID]; saved {
			named[table.OID] = table
		}
	}
	maps.DeleteFunc(named, func(_ uint32, relation savedRelation) bool { return !relation.holdable() })
	return slices.SortedFunc(maps.Values(named), func(a, b savedRelation) int { return cmp.Compare(a.OID, b.OID) })
}

type scenario struct {
	relation savedRelation
	covers   []existingLock
}

func scenarios(facts migrationFacts, catalog savedCatalog, transactional bool) []scenario {
	var planned []scenario
	for _, table := range touched(facts, catalog) {
		planned = append(planned, scenario{relation: table})
	}
	if !transactional {
		return planned
	}
	byOwner := map[uint32][]existingLock{}
	for _, lock := range facts.strongLocks() {
		if lock.Relation.isIndex() && catalog.relations[lock.Relation.TableOID].holdable() {
			byOwner[lock.Relation.TableOID] = append(byOwner[lock.Relation.TableOID], lock)
		}
	}
	for _, owner := range slices.Sorted(maps.Keys(byOwner)) {
		locks := byOwner[owner]
		planned = append(planned, scenario{relation: locks[0].Relation, covers: locks[1:]})
	}
	return planned
}
