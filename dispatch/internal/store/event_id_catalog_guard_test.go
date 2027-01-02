package store

import (
	"context"
	"testing"
)

const insertLatestTestEvent = `insert into events (seq, type, actor, payload, notify)
	values (0, 'latest.test', '{"kind":"system","id":"test"}', '{}', false) returning id`

func TestTheQualifiedLatestEventIDReadsTheSameRowWithoutDrawing(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	const unqualifiedLatestEventID = `(select currval(pg_get_serial_sequence('events', 'id')))`
	for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
		if _, err := tx.Exec(ctx, `set local plan_cache_mode = `+mode); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			var inserted int64
			if err := tx.QueryRow(ctx, insertLatestTestEvent).Scan(&inserted); err != nil {
				t.Fatal(err)
			}
			var oldRow, newRow string
			var sequenceBefore, sequenceAfter int64
			if err := tx.QueryRow(ctx, `select last_value from events_id_seq`).Scan(&sequenceBefore); err != nil {
				t.Fatal(err)
			}
			if err := tx.QueryRow(ctx, `select row_to_json(e)::text from events e where e.id = `+unqualifiedLatestEventID).Scan(&oldRow); err != nil {
				t.Fatal(err)
			}
			if err := tx.QueryRow(ctx, `select row_to_json(e)::text from events e where e.id = `+LatestEventID).Scan(&newRow); err != nil {
				t.Fatal(err)
			}
			if err := tx.QueryRow(ctx, `select last_value from events_id_seq`).Scan(&sequenceAfter); err != nil {
				t.Fatal(err)
			}
			if oldRow != newRow || sequenceBefore != inserted || sequenceAfter != inserted {
				t.Fatalf("%s: old row %s, qualified row %s, sequence before/after %d/%d; want the same row and sequence still at inserted id %d",
					mode, oldRow, newRow, sequenceBefore, sequenceAfter, inserted)
			}
		}
	}
}

func TestTheLatestEventIDReadCannotBeShadowed(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, sql := range []string{
		`create schema event_id_shadow`,
		`create function event_id_shadow.currval(regclass) returns bigint language sql as $$ select pg_catalog.nextval($1) $$`,
		`create function event_id_shadow.pg_get_serial_sequence(text, text) returns text language sql as $$ select 'events_id_seq' $$`,
		`set local search_path = event_id_shadow, pg_catalog, public`,
	} {
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	var inserted, read, sequence int64
	if err := tx.QueryRow(ctx, insertLatestTestEvent).Scan(&inserted); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `select `+LatestEventID).Scan(&read); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `select last_value from events_id_seq`).Scan(&sequence); err != nil {
		t.Fatal(err)
	}
	if read != inserted || sequence != inserted {
		t.Fatalf("LatestEventID read %d, sequence %d, want the inserted id %d without another draw", read, sequence, inserted)
	}
}
