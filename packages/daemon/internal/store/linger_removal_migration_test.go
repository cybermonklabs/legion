package store

import (
	"context"
	"reflect"
	"testing"
)

const (
	noLingerVersion = 20261219224228
	noLingerRelease = "the linger removal"
)

// The old expiry row must become due on upgrade, while the existing post-retro wake window
// remains intact. A pending hand-over must not be decoded by the new daemon.
func TestLingerRemovalExpeditesQueuedClose(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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

// The step's run witness (step_run_witness) answers on this release's schema, which holds no linger
// deadline: its lingers key reads whether the tree's root has left the workflow (record.Stopped,
// its phase done or a status out of the workflow), and is false under a root that runs or that the
// record does not hold. The way back gives every done root a deadline again and writes the witness
// as 20261204000400_tree_run wrote it, so after it the key reads that deadline, and the store is the
// one the release before migrated, the witness's definition included.
func TestTheStepRunWitnessAnswersOnEverySchema(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
		('ACME-1', 'ACME-1', 'ACME', 'a closed root', 'done', 2, 'done', 'A', 1),
		('ACME-2', 'ACME-1', 'ACME', 'its member', 'implementing', 1, 'in_progress', 'B', 1),
		('ACME-3', 'ACME-3', 'ACME', 'a root moved to the backlog', 'implementing', 1, 'backlog', 'C', 1),
		('ACME-4', 'ACME-3', 'ACME', 'its member', 'implementing', 1, 'in_progress', 'D', 1),
		('ACME-5', 'ACME-5', 'ACME', 'a running root', 'implementing', 1, 'in_progress', 'E', 1),
		('ACME-6', 'ACME-5', 'ACME', 'its member', 'implementing', 1, 'in_progress', 'F', 1),
		('ACME-7', 'ACME-9', 'ACME', 'a member of a root the record does not hold', 'implementing', 1, 'in_progress', 'G', 1)`)
	const lingers = `select issue || ' ' || (step_run_witness(issue, tree) ->> 'lingers')
		from (values ('ACME-2', 'ACME-1'), ('ACME-4', 'ACME-3'), ('ACME-6', 'ACME-5'), ('ACME-7', 'ACME-9')) as w (issue, tree) order by issue`
	if got, want := rowsAsText(t, st, lingers), []string{"ACME-2 true", "ACME-4 true", "ACME-6 false", "ACME-7 false"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the witness's lingers on this release's schema = %q, want %q", got, want)
	}

	if _, err := st.Pool().Exec(ctx, wayBackOf(t, noLingerVersion, noLingerRelease)); err != nil {
		t.Fatalf("the way back: %v", err)
	}
	if got, want := rowsAsText(t, st, lingers), []string{"ACME-2 true", "ACME-4 false", "ACME-6 false", "ACME-7 false"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the witness's lingers after the way back = %q, want %q: only the done root has a deadline", got, want)
	}
	released := emptyStore(t)
	migrateThrough(t, released, noLingerVersion-1)
	if got, want := schemaShape(t, st), schemaShape(t, released); !reflect.DeepEqual(got, want) {
		extra, missing := shapeDiff(got, want)
		t.Fatalf("the store after the way back is not the store the release before migrated:\nit holds besides: %q\nit lacks: %q", extra, missing)
	}
}
