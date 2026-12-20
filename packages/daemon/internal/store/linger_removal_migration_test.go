package store

import (
	"context"
	"testing"
)

const (
	noLingerVersion = 20261219224228
	noLingerRelease = "the linger removal"
)

// The old expiry row must become due on upgrade, while the existing post-retro wake window
// remains intact. A pending hand-over must not be decoded by the new daemon.
func TestLingerRemovalExpeditesQueuedClose(t *testing.T) {
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, noLingerVersion-1)
	_, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('linger_close', 'LEGION-208', '{"generation":1}', 0, now() + interval '3 days', ''),
		('linger_close', 'LEGION-209', '{"generation":1,"retrosEnded":"2026-01-01T00:00:00Z"}', 0, now() + interval '1 hour', ''),
		('dispatch_status', 'LEGION-210', '{"kind":"hand-over","status":"todo","observedStatus":"backlog","handOverTree":"LEGION-208","handOverLinger":1}', 0, now(), ''),
		('dispatch_status', 'LEGION-211', '{"kind":"ordinary","status":"todo","observedStatus":"backlog"}', 0, now(), '')`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var expedited, retroUnchanged, handovers, ordinary, columns int
	err = st.Pool().QueryRow(ctx, `select
		(select count(*) from outbox where issue = 'LEGION-208' and kind = 'linger_close' and next_at <= now()),
		(select count(*) from outbox where issue = 'LEGION-209' and kind = 'linger_close' and next_at > now()),
		(select count(*) from outbox where issue = 'LEGION-210'),
		(select count(*) from outbox where issue = 'LEGION-211'),
		(select count(*) from information_schema.columns where table_schema = 'public' and table_name = 'issues' and column_name = 'linger_until')`).Scan(&expedited, &retroUnchanged, &handovers, &ordinary, &columns)
	if err != nil {
		t.Fatal(err)
	}
	if expedited != 1 || retroUnchanged != 1 || handovers != 0 || ordinary != 1 || columns != 0 {
		t.Fatalf("expedited=%d retro pending=%d old handovers=%d ordinary=%d linger columns=%d; want 1,1,0,1,0", expedited, retroUnchanged, handovers, ordinary, columns)
	}
}

func TestLingerRemovalWayBackCanRollForwardAgain(t *testing.T) {
	ctx := context.Background()
	st := emptyStore(t)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	wayBack := wayBackOf(t, noLingerVersion, noLingerRelease)
	if _, err := st.Pool().Exec(ctx, wayBack); err != nil {
		t.Fatalf("restore the old schema: %v", err)
	}
	var column, table, index, version int
	if err := st.Pool().QueryRow(ctx, `select
		(select count(*) from information_schema.columns where table_schema = 'public' and table_name = 'issues' and column_name = 'linger_until'),
		(select count(*) from information_schema.tables where table_schema = 'public' and table_name = 'handovers'),
		(select count(*) from pg_indexes where schemaname = 'public' and indexname = 'issues_lingering_roots'),
		(select count(*) from schema_version where version = $1)`, noLingerVersion).Scan(&column, &table, &index, &version); err != nil {
		t.Fatal(err)
	}
	if column != 1 || table != 1 || index != 1 || version != 0 {
		t.Fatalf("after rollback: column=%d table=%d index=%d version=%d; want 1,1,1,0", column, table, index, version)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("roll forward again: %v", err)
	}
	if err := st.Pool().QueryRow(ctx, `select
		(select count(*) from information_schema.columns where table_schema = 'public' and table_name = 'issues' and column_name = 'linger_until'),
		(select count(*) from information_schema.tables where table_schema = 'public' and table_name = 'handovers'),
		(select count(*) from schema_version where version = $1)`, noLingerVersion).Scan(&column, &table, &version); err != nil {
		t.Fatal(err)
	}
	if column != 0 || table != 0 || version != 1 {
		t.Fatalf("after roll forward: column=%d table=%d version=%d; want 0,0,1", column, table, version)
	}
}
