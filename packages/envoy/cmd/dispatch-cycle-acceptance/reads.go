package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze"
)

// The statements collect and the probe run on the instance through the read login. Each names
// the tables it reads as a parameter or a catalog's own column, never as a string literal, so its
// text names no measured index's table, and each reads the catalog, the statistics views, the
// write counts or legion_read.activity(): no row of embeddings or meaning_vectors.
const (
	// sqlSharedAges is each catalog shared by every database, which the check reports and does not
	// judge.
	sqlSharedAges = `select n.nspname || '.' || c.relname, c.relkind::text, age(c.relfrozenxid)::bigint
  from pg_class c join pg_namespace n on n.oid = c.relnamespace
 where c.relisshared and c.relkind = 'r'
 order by 1`
	// sqlActivity is legion_read.activity()'s sessions without their query text.
	sqlActivity = `select pid, coalesce(datname::text, ''), coalesce(usename::text, ''), coalesce(application_name, ''),
       coalesce(state, ''), xact_start, age(backend_xmin)::bigint
  from legion_read.activity()
 order by pid`
	// sqlIndexScans is idx_scan of each index of a table.
	sqlIndexScans = `select s.schemaname || '.' || s.indexrelname, s.indexrelid::bigint, s.idx_scan
  from pg_stat_user_indexes s
 where s.relid = $1::regclass
 order by 1`
	// sqlHNSWIndexes is each HNSW index of a table, its OID, whether it is valid, and its predicate.
	sqlHNSWIndexes = `select n.nspname || '.' || c.relname, c.oid::bigint, i.indisvalid,
       coalesce(pg_get_expr(i.indpred, i.indrelid), ''), pg_get_indexdef(i.indexrelid)
  from pg_index i join pg_class c on c.oid = i.indexrelid join pg_namespace n on n.oid = c.relnamespace
  join pg_am a on a.oid = c.relam
 where i.indrelid = $1::regclass and a.amname = 'hnsw'
 order by 1`
	// sqlIndexInClass and sqlIndexInIndex count an index by its schema and name in pg_class and in
	// pg_index.
	sqlIndexInClass = `select count(*) from pg_class c join pg_namespace n on n.oid = c.relnamespace
 where n.nspname = $1 and c.relname = $2`
	sqlIndexInIndex = `select count(*) from pg_index i join pg_class c on c.oid = i.indexrelid
  join pg_namespace n on n.oid = c.relnamespace
 where n.nspname = $1 and c.relname = $2`
	// sqlTableStats is a table's update, delete and vacuum counters.
	sqlTableStats = `select n_tup_upd, n_tup_del, vacuum_count, autovacuum_count
  from pg_stat_user_tables where relid = $1::regclass`
	// sqlWriteCounts is the committed writes of each class in each UTC hour of a span.
	sqlWriteCounts = `select date_trunc('hour', at, 'UTC'), class, sum(n)::bigint
  from public.embeddings_write_counts
 where at >= $1 and at < $2
 group by 1, 2
 order by 1, 2`
	// sqlWriteCountsCoverage is the triggers' comments, each the time from which the counts cover
	// the table.
	sqlWriteCountsCoverage = `select coalesce(pg_catalog.obj_description(t.oid, 'pg_trigger'), '')
  from pg_catalog.pg_trigger t
 where t.tgrelid = $1::regclass and t.tgname = any($2::text[])`
	// sqlCycleDue is the time the named table's current cycle became due, from the upkeep's record.
	sqlCycleDue = `select cycle_due_at from public.index_upkeep_tables where table_name = $1`
	// sqlExists answers whether a relation or a function is there, so a read of what an older
	// deployment does not hold is told from a read that failed.
	sqlRelationExists = `select to_regclass($1) is not null`
	sqlFunctionExists = `select to_regprocedure($1) is not null`
)

// sqlAges is each relation the freeze may vacuum and the TOAST table of each, with the older of its
// own and its TOAST table's age (hnswfreeze.Age). Its relations are hnswfreeze.FreezePopulation's,
// asked of Dispatch's login ($1) by populationOf, so it holds no temporary table, no shared catalog
// and no relation that login may not vacuum, none of which the freeze vacuums. It names each
// relation as the freeze's lines do, format('%I.%I', schema, name), so a reading and its relation's
// lines share one name, a name that needs quotes included.
var sqlAges = `with population as (
	select c.oid, c.reltoastrelid from pg_catalog.pg_class c where ` + populationOf(hnswfreeze.FreezePopulation) + `)
select pg_catalog.format('%I.%I', n.nspname, c.relname), c.relkind::text, ` + hnswfreeze.Age + `
  from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid = c.relnamespace
  left join pg_catalog.pg_class t on t.oid = c.reltoastrelid
 where c.oid in (select oid from population union all select reltoastrelid from population)
 order by 1`

// populationOf is population, hnswfreeze.FreezePopulation, with each privilege it asks of the
// session's own login asked of the login that $1 names instead: the check reads through the read
// login, and what the freeze may vacuum is what Dispatch's login may.
func populationOf(population string) string {
	for _, call := range []string{"pg_catalog.has_table_privilege(", "pg_catalog.pg_has_role("} {
		population = strings.ReplaceAll(population, call, call+"$1::name, ")
	}
	return population
}

// writeCountsTriggers are the write counts' three triggers, whose comments record their coverage
// start.
var writeCountsTriggers = []string{"embeddings_write_counts_delete", "embeddings_write_counts_insert", "embeddings_write_counts_update"}

// querier is what a read runs on: a connection or a pool of the read login.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// statementLog records each statement the check runs on the instance, at the time it began, and
// marks one that can scan a measured index.
type statementLog struct {
	mu         sync.Mutex
	statements []Statement
	now        func() time.Time
}

func (l *statementLog) record(purpose, sql string) {
	now := time.Now
	if l.now != nil {
		now = l.now
	}
	l.recordAt(now(), purpose, sql)
}

// recordAt records a statement that began at at, for one whose text is known only after it ran.
func (l *statementLog) recordAt(at time.Time, purpose, sql string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.statements = append(l.statements, Statement{At: at.UTC(), Purpose: purpose, SQL: sql, CanScan: canScanMeasuredIndex(sql)})
}

// between is each statement recorded from start to end.
func (l *statementLog) between(start, end time.Time) []Statement {
	l.mu.Lock()
	defer l.mu.Unlock()
	var inside []Statement
	for _, statement := range l.statements {
		if !statement.At.Before(start) && !statement.At.After(end) {
			inside = append(inside, statement)
		}
	}
	return inside
}

func (l *statementLog) all() []Statement {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]Statement(nil), l.statements...)
}

// reader runs the check's reads on q, recording each in log. login is Dispatch's database login,
// whose freeze's relations the daily ages read.
type reader struct {
	q     querier
	log   *statementLog
	login string
}

func (r reader) query(ctx context.Context, purpose, sql string, args ...any) (pgx.Rows, error) {
	r.log.record(purpose, sql)
	return r.q.Query(ctx, sql, args...)
}

func (r reader) queryRow(ctx context.Context, purpose, sql string, args ...any) pgx.Row {
	r.log.record(purpose, sql)
	return r.q.QueryRow(ctx, sql, args...)
}

// ages reads the daily ages: each relation the freeze may vacuum as r.login and its TOAST table,
// and the shared catalogs.
func (r reader) ages(ctx context.Context) (ages, shared []AgeReading, err error) {
	read := func(purpose, sql string, args ...any) ([]AgeReading, error) {
		at := time.Now().UTC()
		rows, err := r.query(ctx, purpose, sql, args...)
		if err != nil {
			return nil, err
		}
		readings, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (AgeReading, error) {
			reading := AgeReading{ReadAt: at}
			return reading, row.Scan(&reading.Relation, &reading.Kind, &reading.Age)
		})
		if err == nil && len(readings) == 0 {
			err = errors.New("the catalog lists no relation")
		}
		return readings, err
	}
	if ages, err = read("daily ages", sqlAges, r.login); err != nil {
		return nil, nil, fmt.Errorf("read the relations' ages: %w", err)
	}
	if shared, err = read("daily shared ages", sqlSharedAges); err != nil {
		return nil, nil, fmt.Errorf("read the shared catalogs' ages: %w", err)
	}
	return ages, shared, nil
}

// activity reads legion_read.activity(); there is none where the function is absent, which only a
// database the read login's setup has not run on lacks.
func (r reader) activity(ctx context.Context) (*ActivityRead, error) {
	var exists bool
	if err := r.queryRow(ctx, "whether legion_read.activity() is there", sqlFunctionExists, "legion_read.activity()").Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, nil
	}
	at := time.Now().UTC()
	rows, err := r.query(ctx, "daily activity", sqlActivity)
	if err != nil {
		return nil, err
	}
	sessions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ActivityRow, error) {
		var session ActivityRow
		return session, row.Scan(&session.PID, &session.Database, &session.User, &session.Application, &session.State, &session.XactStart, &session.XminAge)
	})
	if err != nil {
		return nil, fmt.Errorf("read legion_read.activity(): %w", err)
	}
	return &ActivityRead{ReadAt: at, Rows: sessions}, nil
}

// indexScans reads idx_scan of each index of table.
func (r reader) indexScans(ctx context.Context, purpose, table string) ([]IndexScan, error) {
	at := time.Now().UTC()
	rows, err := r.query(ctx, purpose, sqlIndexScans, table)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (IndexScan, error) {
		reading := IndexScan{ReadAt: at}
		var oid int64
		err := row.Scan(&reading.Index, &oid, &reading.IdxScan)
		reading.OID = uint32(oid)
		return reading, err
	})
}

// hnswIndex is one HNSW index of a table as the catalog lists it.
type hnswIndex struct {
	Name       string `json:"name"`
	OID        uint32 `json:"oid"`
	Valid      bool   `json:"valid"`
	Predicate  string `json:"predicate"`
	Definition string `json:"definition"`
}

// hnswIndexes reads each HNSW index of table.
func (r reader) hnswIndexes(ctx context.Context, purpose, table string) ([]hnswIndex, error) {
	rows, err := r.query(ctx, purpose, sqlHNSWIndexes, table)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (hnswIndex, error) {
		var index hnswIndex
		var oid int64
		err := row.Scan(&index.Name, &oid, &index.Valid, &index.Predicate, &index.Definition)
		index.OID = uint32(oid)
		return index, err
	})
}

// indexPresence reads whether qualified, <schema>.<index>, is in pg_class and in pg_index.
func (r reader) indexPresence(ctx context.Context, qualified string) (inClass, inIndex bool, err error) {
	schema, name, ok := strings.Cut(qualified, ".")
	if !ok {
		return false, false, fmt.Errorf("%q is not <schema>.<index>", qualified)
	}
	var classes, indexes int
	if err := r.queryRow(ctx, "the index in pg_class", sqlIndexInClass, schema, name).Scan(&classes); err != nil {
		return false, false, err
	}
	if err := r.queryRow(ctx, "the index in pg_index", sqlIndexInIndex, schema, name).Scan(&indexes); err != nil {
		return false, false, err
	}
	return classes > 0, indexes > 0, nil
}

// tableStats reads table's update, delete and vacuum counters.
func (r reader) tableStats(ctx context.Context, table string) (updates, deletes, vacuums, autovacuums int64, err error) {
	err = r.queryRow(ctx, "the table's statistics", sqlTableStats, table).Scan(&updates, &deletes, &vacuums, &autovacuums)
	return
}

// writeCountsPresent answers whether the write counts' table is there.
func (r reader) writeCountsPresent(ctx context.Context) (bool, error) {
	var exists bool
	err := r.queryRow(ctx, "whether the write counts are there", sqlRelationExists, "public.embeddings_write_counts").Scan(&exists)
	return exists, err
}

// writeCounts reads the committed writes of each class in each UTC hour from from to to.
func (r reader) writeCounts(ctx context.Context, purpose string, from, to time.Time) ([]ClassHour, error) {
	rows, err := r.query(ctx, purpose, sqlWriteCounts, from, to)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ClassHour, error) {
		var hour ClassHour
		err := row.Scan(&hour.Hour, &hour.Class, &hour.N)
		hour.Hour = hour.Hour.UTC()
		return hour, err
	})
}

// writeCountsCoverage reads the time from which the write counts cover table: the one time all
// three triggers' comments record, or none where a trigger is missing or two disagree.
func (r reader) writeCountsCoverage(ctx context.Context, table string) (*time.Time, error) {
	rows, err := r.query(ctx, "the write counts' coverage start", sqlWriteCountsCoverage, table, writeCountsTriggers)
	if err != nil {
		return nil, err
	}
	comments, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(comments) != len(writeCountsTriggers) {
		return nil, err
	}
	start, err := time.Parse(time.RFC3339Nano, comments[0])
	if err != nil {
		return nil, nil
	}
	for _, comment := range comments[1:] {
		if comment != comments[0] {
			return nil, nil
		}
	}
	start = start.UTC()
	return &start, nil
}

// cycleDue reads the time table's current cycle became due; none where none is due.
func (r reader) cycleDue(ctx context.Context, table string) (*time.Time, error) {
	var due *time.Time
	err := r.queryRow(ctx, "the cycle's due time", sqlCycleDue, table).Scan(&due)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return due, err
}
