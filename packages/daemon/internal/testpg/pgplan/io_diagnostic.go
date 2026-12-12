package pgplan

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The relation I/O probe (LEGION_WAKE_IO_DIAG=1, INFRA-8394) names the relations a measured
// write's shared buffer accesses fall on, the system catalogs included. It is a diagnostic: it
// repeats a write pair on a new backend of a new copy and logs, per relation, what each reading
// read; it changes no measurement.
//
// An observer backend reads pg_statio_all_tables and pg_statio_all_indexes before and after each
// step of a target backend. PostgreSQL moves a backend's counts into those views only when the
// backend is idle outside a transaction, so each step runs in a transaction the target rolls back,
// and the target then runs pg_stat_force_next_flush() outside one. A step whose transaction is
// still open at the second reading is invisible to the observer (the blind control). The
// observer's own catalog reads land in every reading; the blank step, which runs only what every
// measured step runs beside the measured statement, measures them, and each relation's net count
// is the measured step's less the blank's.

const ioSimple = pgx.QueryExecModeSimpleProtocol

type ioCounts struct{ hits, reads int64 }

func (c ioCounts) total() int64 { return c.hits + c.reads }

type ioPlanCounts struct {
	Hits  int64 `json:"Shared Hit Blocks"`
	Reads int64 `json:"Shared Read Blocks"`
}

func (c ioPlanCounts) total() int64 { return c.Hits + c.Reads }

type ioDiagnostic struct {
	t        testing.TB
	observer *pgxpool.Conn
	target   *pgxpool.Conn
	label    string
	// shared names the relations every database shares (pg_database, pg_authid, ...), whose
	// counts any backend of the cluster moves.
	shared map[string]bool
}

// ioResult is what one probe measured, kept on the Meter for its own test.
type ioResult struct {
	label            string
	cold, warm       map[string]ioCounts
	coldNet, warmNet map[string]ioCounts
	plans            [2]ioPlanCounts
}

func (d *ioDiagnostic) snapshot(ctx context.Context) (map[string]ioCounts, error) {
	if _, err := d.observer.Exec(ctx, "select pg_stat_force_next_flush(), pg_stat_clear_snapshot()", ioSimple); err != nil {
		return nil, err
	}
	rows, err := d.observer.Query(ctx, `select 'table:' || s.schemaname || '.' || s.relname, s.heap_blks_hit, s.heap_blks_read, c.relisshared
		from pg_statio_all_tables s join pg_class c on c.oid = s.relid
		union all
		select 'index:' || s.schemaname || '.' || s.indexrelname, s.idx_blks_hit, s.idx_blks_read, c.relisshared
		from pg_statio_all_indexes s join pg_class c on c.oid = s.indexrelid`, ioSimple)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[string]ioCounts{}
	for rows.Next() {
		var key string
		var count ioCounts
		var shared bool
		if err := rows.Scan(&key, &count.hits, &count.reads, &shared); err != nil {
			return nil, err
		}
		result[key] = count
		if shared {
			d.shared[key] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(result) == 0 {
		return nil, fmt.Errorf("I/O diagnostic saw no relations")
	}
	return result, nil
}

// start readies the observer: no I/O timing, no statistics snapshot, and the catalog entries its
// readings need already in its caches, so each reading costs it the same.
func (d *ioDiagnostic) start(ctx context.Context) error {
	d.shared = map[string]bool{}
	if _, err := d.observer.Exec(ctx, "set track_io_timing = off; set stats_fetch_consistency = none", ioSimple); err != nil {
		return err
	}
	if _, err := d.target.Exec(ctx, "set track_io_timing = off", ioSimple); err != nil {
		return err
	}
	for range 3 {
		if _, err := d.snapshot(ctx); err != nil {
			return err
		}
	}
	return nil
}

func (d *ioDiagnostic) flushTarget(ctx context.Context) error {
	_, err := d.target.Exec(ctx, "select pg_stat_force_next_flush()", ioSimple)
	return err
}

// step runs run in a transaction of the target and returns each relation's accesses between a
// reading before that transaction and one after it. The target rolls the transaction back and
// flushes its counts before the second reading; with keepOpen it holds the transaction open
// across that reading, which leaves its counts pending (the blind control).
func (d *ioDiagnostic) step(ctx context.Context, phase string, keepOpen bool, run func() error) (map[string]ioCounts, error) {
	if err := d.flushTarget(ctx); err != nil {
		return nil, err
	}
	before, err := d.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := d.target.Exec(ctx, "begin", ioSimple); err != nil {
		return nil, err
	}
	open := true
	defer func() {
		if open {
			_, _ = d.target.Exec(context.WithoutCancel(ctx), "rollback", ioSimple)
		}
	}()
	if err := run(); err != nil {
		return nil, fmt.Errorf("%s: %w", phase, err)
	}
	if !keepOpen {
		if _, err := d.target.Exec(ctx, "rollback", ioSimple); err != nil {
			return nil, err
		}
		open = false
	}
	if err := d.flushTarget(ctx); err != nil {
		return nil, err
	}
	after, err := d.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	delta := map[string]ioCounts{}
	for _, key := range slices.Sorted(maps.Keys(after)) {
		now, was := after[key], before[key]
		change := ioCounts{hits: now.hits - was.hits, reads: now.reads - was.reads}
		if change.hits < 0 || change.reads < 0 {
			return nil, fmt.Errorf("I/O diagnostic counters fell for %s: %+v -> %+v", key, was, now)
		}
		if change.total() != 0 {
			delta[key] = change
			d.t.Logf("IO-DIAG %s %s %s%s hits=%d reads=%d", d.label, phase, key, d.sharedMark(key), change.hits, change.reads)
		}
	}
	return delta, nil
}

func (d *ioDiagnostic) sharedMark(key string) string {
	if d.shared[key] {
		return " (shared)"
	}
	return ""
}

// blank runs what every measured step runs beside the measured statement: the lock measureOn
// holds over its measured execution.
func (d *ioDiagnostic) blank(ctx context.Context, phase, relation string) (map[string]ioCounts, error) {
	return d.step(ctx, phase, false, func() error {
		if _, err := d.target.Exec(ctx, "lock table "+pgx.Identifier{relation}.Sanitize()+" in access exclusive mode", ioSimple); err != nil {
			return err
		}
		_, err := d.target.Exec(ctx, "select 1", ioSimple)
		return err
	})
}

// positive reads one claim's heap row through claims_pkey and one pg_class row, and fails unless
// the observer saw each of those three relations read more than in blank.
func (d *ioDiagnostic) positive(ctx context.Context, blank map[string]ioCounts, token any, keepOpen bool) error {
	positive, err := d.step(ctx, "positive-control", keepOpen, func() error {
		// No index of claims holds state, so the read takes the heap row through an index scan.
		if _, err := d.target.Exec(ctx, "set local enable_seqscan = off; set local enable_bitmapscan = off; set local enable_indexonlyscan = off", ioSimple); err != nil {
			return err
		}
		var state, name string
		if err := d.target.QueryRow(ctx, "select state from claims where token = $1", token).Scan(&state); err != nil {
			return fmt.Errorf("read the claim: %w", err)
		}
		if err := d.target.QueryRow(ctx, "select relname::text from pg_class where oid = 'claims'::regclass").Scan(&name); err != nil {
			return err
		}
		if name != "claims" {
			return fmt.Errorf("positive control read pg_class row %q", name)
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, key := range []string{"table:public.claims", "index:public.claims_pkey", "table:pg_catalog.pg_class"} {
		if value, baseline := positive[key], blank[key]; value.total() <= baseline.total() {
			return fmt.Errorf("positive control did not exceed blank for %s: blank %+v, positive %+v", key, baseline, value)
		}
	}
	return nil
}

// net is measured less blank, per relation, for every relation either of them moved.
func net(measured, blank map[string]ioCounts) map[string]ioCounts {
	result := map[string]ioCounts{}
	for _, key := range slices.Sorted(maps.Keys(measured)) {
		result[key] = ioCounts{hits: measured[key].hits - blank[key].hits, reads: measured[key].reads - blank[key].reads}
	}
	for _, key := range slices.Sorted(maps.Keys(blank)) {
		if _, ok := measured[key]; !ok {
			result[key] = ioCounts{hits: -blank[key].hits, reads: -blank[key].reads}
		}
	}
	for key, value := range result {
		if value.hits == 0 && value.reads == 0 {
			delete(result, key)
		}
	}
	return result
}

func planCounts(raw []byte) (ioPlanCounts, error) {
	var top []struct {
		Plan ioPlanCounts `json:"Plan"`
	}
	if err := json.Unmarshal(raw, &top); err != nil || len(top) != 1 {
		return ioPlanCounts{}, fmt.Errorf("decode the analyzed plan (%v):\n%s", err, raw)
	}
	return top[0].Plan, nil
}

// prepareProbe readies target as MeasureWriteTwice and measureOn ready the backend of a write
// pair: the replayed statements, then the prepared statement, its parameter literals, the lock,
// the plan-only EXPLAIN that fills the plan cache and a sample of the relation's counters. It
// rolls that transaction back and returns the statement that executes the prepared write.
func (m *Meter) prepareProbe(ctx context.Context, q *pgxpool.Conn, statement *Statement, form Form, replay []sentStatement) (execute string, err error) {
	if _, err := q.Exec(ctx, "begin", ioSimple); err != nil {
		return "", err
	}
	defer func() {
		if _, rollbackErr := q.Exec(context.WithoutCancel(ctx), "rollback", ioSimple); rollbackErr != nil && err == nil {
			err = rollbackErr
		}
	}()
	for _, sent := range replay {
		if _, err := q.Exec(ctx, sent.sql, sent.args...); err != nil {
			return "", fmt.Errorf("replay %q: %w", sent.sql, err)
		}
	}
	if _, err := q.Exec(ctx, "savepoint pgplan_measure", ioSimple); err != nil {
		return "", err
	}
	name := "pgplan_probe"
	if _, err := q.Exec(ctx, "prepare "+name+" as "+statement.SQL, ioSimple); err != nil {
		return "", fmt.Errorf("prepare: %w", err)
	}
	var types []string
	if err := q.QueryRow(ctx, "select coalesce(parameter_types::text[], '{}') from pg_prepared_statements where name = $1", name).Scan(&types); err != nil {
		return "", err
	}
	if len(types) != len(statement.Args) {
		return "", fmt.Errorf("the statement takes %d parameters and was sent %d values", len(types), len(statement.Args))
	}
	literals := make([]string, len(types))
	for i, arg := range statement.Args {
		var quoted string
		if err := q.QueryRow(ctx, "select quote_nullable($1::"+types[i]+")", arg).Scan(&quoted); err != nil {
			return "", err
		}
		literals[i] = quoted + "::" + types[i]
	}
	if _, err := q.Exec(ctx, "set local stats_fetch_consistency = none", ioSimple); err != nil {
		return "", err
	}
	if _, err := otherBackends(ctx, q); err != nil {
		return "", err
	}
	if _, err := q.Exec(ctx, "lock table "+pgx.Identifier{m.relation}.Sanitize()+" in access exclusive mode", ioSimple); err != nil {
		return "", err
	}
	if _, err := otherBackends(ctx, q); err != nil {
		return "", err
	}
	execute = "execute " + name
	if len(literals) != 0 {
		execute += "(" + strings.Join(literals, ", ") + ")"
	}
	if form == Generic {
		// The session's setting, where measureOn sets it for its transaction: the measured steps
		// run after this transaction ends.
		if _, err := q.Exec(ctx, "set plan_cache_mode = force_generic_plan", ioSimple); err != nil {
			return "", err
		}
	} else {
		custom := name + "_custom"
		if _, err := q.Exec(ctx, "prepare "+custom+" as "+withLiterals(statement.SQL, literals), ioSimple); err != nil {
			return "", err
		}
		execute = "execute " + custom
	}
	if _, err := q.Exec(ctx, "explain (format json) "+execute, ioSimple); err != nil {
		return "", err
	}
	if _, err := sample(ctx, q, m.relation); err != nil {
		return "", err
	}
	return execute, nil
}

// ioProbe repeats pair, the two readings MeasureWriteTwice took of statement, on a new backend of
// a new copy after the same preparation, and logs each relation's net share of each reading. It
// fails when either reading's plan total differs from pair's, which would mean the probe's backend
// was not in the measured one's state, and when a control fails.
func (m *Meter) ioProbe(ctx context.Context, statement *Statement, form Form, replay []sentStatement, pair WritePair) error {
	if len(statement.Args) == 0 {
		return fmt.Errorf("I/O diagnostic write has no claim token")
	}
	pool := m.writesOn(m.t)
	observer, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer observer.Release()
	target, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer target.Release()
	if target.Conn().PgConn().PID() == pair.BackendPID {
		return fmt.Errorf("I/O diagnostic target is the write pair's backend %d", pair.BackendPID)
	}
	arm := "base"
	if strings.Contains(statement.SQL, "wake_place") {
		arm = "head"
	}
	d := &ioDiagnostic{t: m.t, observer: observer, target: target, label: arm + " " + form.String()}
	if err := d.start(ctx); err != nil {
		return err
	}
	execute, err := m.prepareProbe(ctx, target, statement, form, replay)
	if err != nil {
		return fmt.Errorf("prepare the probe: %w", err)
	}
	var active int
	if err := observer.QueryRow(ctx, `select count(*) from pg_stat_activity
		where datid = (select oid from pg_database where datname = current_database())
		and pid <> $1 and pid <> pg_backend_pid() and state = 'active'`, target.Conn().PgConn().PID()).Scan(&active); err != nil {
		return err
	}
	if active != 0 {
		return fmt.Errorf("I/O diagnostic saw %d other active backends", active)
	}
	lock := "lock table " + pgx.Identifier{m.relation}.Sanitize() + " in access exclusive mode"
	result := &ioResult{label: d.label}
	measure := func(i int) func() error {
		return func() error {
			if _, err := target.Exec(ctx, lock, ioSimple); err != nil {
				return err
			}
			var raw []byte
			if err := target.QueryRow(ctx, "explain (analyze, buffers, format json) "+execute, ioSimple).Scan(&raw); err != nil {
				return err
			}
			counts, err := planCounts(raw)
			result.plans[i] = counts
			return err
		}
	}
	if result.cold, err = d.step(ctx, "cold", false, measure(0)); err != nil {
		return err
	}
	if result.warm, err = d.step(ctx, "warm", false, measure(1)); err != nil {
		return err
	}
	blank, err := d.blank(ctx, "blank-control", m.relation)
	if err != nil {
		return err
	}
	if err := d.positive(ctx, blank, statement.Args[0], false); err != nil {
		return err
	}
	again, err := d.blank(ctx, "blank-control-again", m.relation)
	if err != nil {
		return err
	}
	for _, key := range slices.Sorted(maps.Keys(blank)) {
		if !d.shared[key] && blank[key] != again[key] {
			return fmt.Errorf("the observer's own reads of %s changed between the two blank steps: %+v, then %+v", key, blank[key], again[key])
		}
	}
	for _, key := range slices.Sorted(maps.Keys(again)) {
		if _, ok := blank[key]; !ok && !d.shared[key] {
			return fmt.Errorf("the second blank step read %s, which the first did not: %+v", key, again[key])
		}
	}
	result.coldNet, result.warmNet = net(result.cold, blank), net(result.warm, blank)
	originals := [2]Measurement{pair.First, pair.Second}
	var mismatch []string
	for i, reading := range []struct {
		name string
		net  map[string]ioCounts
	}{{"cold", result.coldNet}, {"warm", result.warmNet}} {
		var sum ioCounts
		for _, key := range slices.Sorted(maps.Keys(reading.net)) {
			value := reading.net[key]
			sum.hits += value.hits
			sum.reads += value.reads
			m.t.Logf("IO-DIAG %s net %s %s%s hits=%d reads=%d", d.label, reading.name, key, d.sharedMark(key), value.hits, value.reads)
		}
		var original ioPlanCounts
		if err := json.Unmarshal(originals[i].Plan, &original); err != nil {
			return fmt.Errorf("decode the write pair's %s plan: %w", reading.name, err)
		}
		m.t.Logf("IO-DIAG %s sum %s net hits=%d reads=%d total=%d; probe plan hits=%d reads=%d total=%d; write pair plan hits=%d reads=%d total=%d",
			d.label, reading.name, sum.hits, sum.reads, sum.total(), result.plans[i].Hits, result.plans[i].Reads, result.plans[i].total(),
			original.Hits, original.Reads, original.total())
		if result.plans[i].total() != original.total() {
			mismatch = append(mismatch, fmt.Sprintf("%s reading %d blocks, write pair's %d", reading.name, result.plans[i].total(), original.total()))
		}
	}
	m.mu.Lock()
	m.ioResults = append(m.ioResults, result)
	m.mu.Unlock()
	if len(mismatch) != 0 {
		return fmt.Errorf("I/O diagnostic did not repeat the write pair: %s", strings.Join(mismatch, "; "))
	}
	return nil
}
