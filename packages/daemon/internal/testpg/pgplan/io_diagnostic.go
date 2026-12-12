package pgplan

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type ioCounts struct{ hits, reads int64 }

type ioDiagnostic struct {
	t        testing.TB
	observer *pgxpool.Conn
	label    string
	before   map[string]ioCounts
	upserts  int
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

func (d *ioDiagnostic) start(ctx context.Context, q queryer) error {
	if _, err := q.Exec(ctx, "select pg_stat_force_next_flush()", pgx.QueryExecModeSimpleProtocol); err != nil {
		return err
	}
	var err error
	d.before, err = d.snapshot(ctx)
	return err
}

func (d *ioDiagnostic) finish(ctx context.Context, q queryer, phase string) (map[string]ioCounts, error) {
	if phase == "upsert" {
		phase = "cold"
		if d.upserts != 0 {
			phase = "warm"
		}
		d.upserts++
	}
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
