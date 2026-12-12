package pgplan

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type ioCounts struct{ hits, reads int64 }

type ioPlanCounts struct {
	Hits  int64 `json:"Shared Hit Blocks"`
	Reads int64 `json:"Shared Read Blocks"`
}

type ioDiagnostic struct {
	t        testing.TB
	observer *pgxpool.Conn
	label    string
	before   map[string]ioCounts
}

func (d *ioDiagnostic) snapshot(ctx context.Context) (map[string]ioCounts, error) {
	if _, err := d.observer.Exec(ctx, "select pg_stat_force_next_flush(), pg_stat_clear_snapshot()", pgx.QueryExecModeSimpleProtocol); err != nil {
		return nil, err
	}
	rows, err := d.observer.Query(ctx, `select 'table:' || schemaname || '.' || relname, heap_blks_hit, heap_blks_read
		from pg_statio_all_tables
		union all
		select 'index:' || schemaname || '.' || indexrelname, idx_blks_hit, idx_blks_read
		from pg_statio_all_indexes`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[string]ioCounts{}
	for rows.Next() {
		var key string
		var count ioCounts
		if err := rows.Scan(&key, &count.hits, &count.reads); err != nil {
			return nil, err
		}
		result[key] = count
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(result) == 0 {
		return nil, fmt.Errorf("I/O diagnostic saw no relations")
	}
	return result, nil
}

func (d *ioDiagnostic) warm(ctx context.Context) error {
	for range 2 {
		if _, err := d.snapshot(ctx); err != nil {
			return err
		}
	}
	return nil
}

func (d *ioDiagnostic) start(ctx context.Context, q queryer) error {
	if _, err := q.Exec(ctx, "select pg_stat_force_next_flush()", pgx.QueryExecModeSimpleProtocol); err != nil {
		return err
	}
	var err error
	d.before, err = d.snapshot(ctx)
	return err
}

func (d *ioDiagnostic) finish(ctx context.Context, q queryer, phase string) (map[string]ioCounts, error) {
	if _, err := q.Exec(ctx, "select pg_stat_force_next_flush()", pgx.QueryExecModeSimpleProtocol); err != nil {
		return nil, err
	}
	after, err := d.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	delta := map[string]ioCounts{}
	for _, key := range slices.Sorted(maps.Keys(after)) {
		now, before := after[key], d.before[key]
		change := ioCounts{hits: now.hits - before.hits, reads: now.reads - before.reads}
		if change.hits < 0 || change.reads < 0 {
			return nil, fmt.Errorf("I/O diagnostic counters fell for %s: %v -> %v", key, before, now)
		}
		if change.hits != 0 || change.reads != 0 {
			delta[key] = change
			d.t.Logf("IO-DIAG %s %s %s hits=%d reads=%d", d.label, phase, key, change.hits, change.reads)
		}
	}
	if len(delta) == 0 && phase != "blank-control" {
		return nil, fmt.Errorf("I/O diagnostic saw no changed relation counters")
	}
	return delta, nil
}

func (d *ioDiagnostic) control(ctx context.Context, q queryer, token any) error {
	if err := d.warm(ctx); err != nil {
		return err
	}
	if err := d.start(ctx, q); err != nil {
		return err
	}
	if _, err := q.Exec(ctx, "select 1", pgx.QueryExecModeSimpleProtocol); err != nil {
		return err
	}
	blank, err := d.finish(ctx, q, "blank-control")
	if err != nil {
		return err
	}
	for _, key := range []string{"table:public.claims", "index:public.claims_pkey"} {
		if value := blank[key]; value.hits != 0 || value.reads != 0 {
			return fmt.Errorf("blank control touched %s: %+v", key, value)
		}
	}
	if err := d.start(ctx, q); err != nil {
		return err
	}
	var failure, name string
	if err := q.QueryRow(ctx, "select failure from claims where token = $1", token).Scan(&failure); err != nil {
		return err
	}
	if err := q.QueryRow(ctx, "select relname::text from pg_class where oid = 'claims'::regclass").Scan(&name); err != nil {
		return err
	}
	if name != "claims" {
		return fmt.Errorf("positive control read pg_class row %q", name)
	}
	positive, err := d.finish(ctx, q, "positive-control")
	if err != nil {
		return err
	}
	for _, key := range []string{"table:public.claims", "index:public.claims_pkey", "table:pg_catalog.pg_class"} {
		if value, baseline := positive[key], blank[key]; value.hits+value.reads <= baseline.hits+baseline.reads {
			return fmt.Errorf("positive control did not exceed blank for %s: blank %+v, positive %+v", key, baseline, value)
		}
	}
	return nil
}

// ioProbe measures one autocommitted write on a new backend after the same preparation as
// measureOn. Its disposable database is the write pair's private copy.
func (m *Meter) ioProbe(ctx context.Context, pool *pgxpool.Pool, statement *Statement, form Form, expected Measurement) error {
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
	simple := pgx.QueryExecModeSimpleProtocol
	if _, err := observer.Exec(ctx, "set track_io_timing = off; set stats_fetch_consistency = none", simple); err != nil {
		return err
	}
	if _, err := target.Exec(ctx, "set track_io_timing = off", simple); err != nil {
		return err
	}
	arm := "base"
	if strings.Contains(statement.SQL, "wake_place") {
		arm = "head"
	}
	d := &ioDiagnostic{t: m.t, observer: observer, label: arm + " " + form.String()}
	if err := d.warm(ctx); err != nil {
		return err
	}
	name := "diag_" + strconv.Itoa(int(form))
	if _, err := target.Exec(ctx, "prepare "+name+" as "+statement.SQL, simple); err != nil {
		return fmt.Errorf("prepare: %w", err)
	}
	var types []string
	if err := target.QueryRow(ctx, "select coalesce(parameter_types::text[], '{}') from pg_prepared_statements where name = $1", name).Scan(&types); err != nil {
		return err
	}
	if len(types) != len(statement.Args) {
		return fmt.Errorf("I/O diagnostic needs %d arguments, got %d", len(types), len(statement.Args))
	}
	literals := make([]string, len(types))
	for i, arg := range statement.Args {
		var quoted string
		if err := target.QueryRow(ctx, "select quote_nullable($1::"+types[i]+")", arg).Scan(&quoted); err != nil {
			return err
		}
		literals[i] = quoted + "::" + types[i]
	}
	if _, err := target.Exec(ctx, "set stats_fetch_consistency = none", simple); err != nil {
		return err
	}
	if _, err := otherBackends(ctx, target); err != nil {
		return err
	}
	if _, err := target.Exec(ctx, "begin; lock table claims in access share mode; commit", simple); err != nil {
		return err
	}
	if _, err := otherBackends(ctx, target); err != nil {
		return err
	}
	execute := "execute " + name
	if len(literals) != 0 {
		execute += "(" + strings.Join(literals, ", ") + ")"
	}
	if form == Generic {
		if _, err := target.Exec(ctx, "set plan_cache_mode = force_generic_plan", simple); err != nil {
			return err
		}
	} else {
		custom := name + "_custom"
		if _, err := target.Exec(ctx, "prepare "+custom+" as "+withLiterals(statement.SQL, literals), simple); err != nil {
			return err
		}
		execute = "execute " + custom
	}
	if _, err := target.Exec(ctx, "explain (format json) "+execute, simple); err != nil {
		return err
	}
	if _, err := sample(ctx, target, m.relation); err != nil {
		return err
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
	if err := d.start(ctx, target); err != nil {
		return err
	}
	var raw []byte
	if err := target.QueryRow(ctx, "explain (analyze, buffers, format json) "+execute, simple).Scan(&raw); err != nil {
		return err
	}
	var top []struct {
		Plan ioPlanCounts `json:"Plan"`
	}
	if err := json.Unmarshal(raw, &top); err != nil || len(top) != 1 {
		return fmt.Errorf("decode I/O diagnostic plan: %v", err)
	}
	m.t.Logf("IO-DIAG %s cold-plan hits=%d reads=%d", d.label, top[0].Plan.Hits, top[0].Plan.Reads)
	var original ioPlanCounts
	if err := json.Unmarshal(expected.Plan, &original); err != nil {
		return fmt.Errorf("decode original measured plan: %w", err)
	}
	m.t.Logf("IO-DIAG %s original-cold-plan hits=%d reads=%d", d.label, original.Hits, original.Reads)
	if _, err := d.finish(ctx, target, "cold"); err != nil {
		return err
	}
	if len(statement.Args) == 0 {
		return fmt.Errorf("I/O diagnostic upsert has no claim token")
	}
	if err := d.control(ctx, target, statement.Args[0]); err != nil {
		return err
	}
	if got, want := top[0].Plan.Hits+top[0].Plan.Reads, original.Hits+original.Reads; got != want {
		return fmt.Errorf("I/O diagnostic cold plan used %d blocks; original measurement used %d", got, want)
	}
	return nil
}
