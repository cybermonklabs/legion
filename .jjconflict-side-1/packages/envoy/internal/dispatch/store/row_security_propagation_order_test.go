//go:build testhooks

package store

import (
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	orderedFile        = "95000000-0000-4000-8000-000000000001"
	orderedFirstBlock  = "agent/conversation/file#b1"
	orderedSecondBlock = "agent/conversation/file#b2"
)

func seedConversationBlocks(t *testing.T, database *Store, inKeyOrder bool) {
	t.Helper()
	for _, project := range []string{"ALPHA", "BETA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	changeRow(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by)
		values ($1, 'conversation', 'file', 'File', 'file', '{"kind":"user","id":"carol","project":"ALPHA"}')`, orderedFile)
	blocks := []string{orderedFirstBlock, orderedSecondBlock}
	if !inKeyOrder {
		slices.Reverse(blocks)
	}
	for _, block := range blocks {
		changeRow(t, database, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ('block', $1, 'block', 'project', 'live', now(), '{"kind":"user","id":"carol"}', 0)`, block)
	}
	requireConversationBlocks(t, database, "ALPHA")
	if t.Failed() {
		t.FailNow()
	}
}

func requireConversationBlocks(t *testing.T, database *Store, project string) {
	t.Helper()
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from artifacts t where id = $1`, orderedFile),
		`{"subject_project":"`+project+`", "owner":null, "parties":null}`)
	for _, id := range []string{orderedFirstBlock, orderedSecondBlock} {
		requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from graph_nodes t where kind = 'block' and id = $1`, id),
			`{"subject_project":"`+project+`", "owner":null, "subject_parties":null}`)
	}
}

func TestAnEditUnderAnotherCredentialTakesTheRowsBelowItInTheirKeyOrder(t *testing.T) {
	t.Parallel()
	const statesAFact = `insert into graph_tuples (seq, from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ($1, 'block', $2, 'state', 'value', 'live', now(), '{"kind":"user","id":"dave"}', 0)`
	for _, inKeyOrder := range []bool{true, false} {
		t.Run(map[bool]string{true: "stored in key order", false: "stored against key order"}[inKeyOrder], func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := openTestStore(t)
			installPropagation(t, database, graphPropagationClasses(), graphRowSecurityTables...)
			seedConversationBlocks(t, database, inKeyOrder)

			holder, holderPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			if _, err := holder.Exec(ctx, statesAFact, 900000001, orderedFirstBlock); err != nil {
				t.Fatal(err)
			}
			editor, editorPID := beginCredentialTransaction(t, ctx, database, "carol", "BETA")
			for _, setting := range append([]string{"set local enable_indexscan = off", "set local enable_indexonlyscan = off",
				"set local enable_bitmapscan = off"}, explaintest.NestedLoopsOnly...) {
				if _, err := editor.Exec(ctx, setting); err != nil {
					t.Fatal(err)
				}
			}
			edited := startRowSecurityStatement(t, ctx, editor, `insert into artifact_versions (artifact_id, number, authors)
				values ($1, 1, '[{"kind":"user","id":"carol"}]')`, orderedFile)
			if err, early := awaitBlockedBy(t, database, holderPID, editorPID, edited); early {
				t.Fatalf("the edit did not wait for a row that the other request holds: %v", err)
			}
			_, holderErr := holder.Exec(ctx, statesAFact, 900000002, orderedSecondBlock)
			if holderErr == nil {
				holderErr = holder.Commit(ctx)
			} else if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			editErr := testwait.Receive(t, "the edit after the other request ends", edited)
			if editErr == nil {
				editErr = editor.Commit(ctx)
			}
			if holderErr != nil || editErr != nil {
				t.Fatalf("two requests that take the same two rows cannot both commit: the other request %v, the edit %v", holderErr, editErr)
			}
			requireConversationBlocks(t, database, "BETA")
		})
	}
}

func orderedItemClasses(shared string) RowSecurityList {
	return RowSecurityList{
		"order_roots": {Class: RowSecurityOwned, KeyOrder: []string{"id"}, LockOrder: 100},
		"order_items": {Class: RowSecurityLink, EachTarget: true, KeyOrder: []string{"id"}, LockOrder: 200,
			Parents: from{rowOf("order_roots", "p.id = t.first_root")},
			Targets: from{rowOf("order_roots", "p.id = t.second_root")}},
		shared: {Class: RowSecurityLink, Key: "subject_project", Parties: "subject_parties", EachTarget: true,
			KeyOrder: []string{"kind", "id"}, LockOrder: 300,
			Parents: from{rowOf("order_items", "t.kind = 'invented_order_item' and p.id = t.id")},
			Targets: from{rowOf("order_roots", "t.kind = 'invented_order_item' and p.id = t.attributes ->> 'root'")}},
	}
}

func TestAPropagationTakesAnItemBeforeTheRowThatTheItemPassesItsKeysTo(t *testing.T) {
	t.Parallel()
	for _, shared := range []string{"graph_nodes", "order_facts"} {
		t.Run(shared, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database, classes := openTestStore(t), orderedItemClasses(shared)
			changeRow(t, database, `create table order_roots (id text primary key, project_key text, owner text, parties text[]);
				create table order_items (id text primary key, first_root text, second_root text);
				create table order_facts (kind text, id text, attributes jsonb, primary key (kind, id))`)
			names := []string{"order_roots", "order_items", shared}
			statements, err := rowSecuritySQL(classes, names)
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range names {
				changeRow(t, database, statements.Columns[name])
			}
			changeRow(t, database, statements.Stamps)
			changeRow(t, database, `insert into order_roots values ('first', null, 'session:first', '{}'), ('second', null, 'session:second', '{}');
				insert into order_items (id, first_root, second_root) values ('item', 'first', 'second')`)
			if shared == "graph_nodes" {
				changeRow(t, database, `insert into graph_nodes (kind, id, attributes, supertag, visibility, state, made_at, made_by, source_event)
					values ('invented_order_item', 'item', '{"root":"first"}', 'invented_order_item', 'project', 'live', now(), '{"kind":"user","id":"carol"}', 0)`)
			} else {
				changeRow(t, database, `insert into order_facts (kind, id, attributes) values ('invented_order_item', 'item', '{"root":"first"}')`)
			}
			changeRow(t, database, `create function order_gate() returns trigger language plpgsql as $$
				begin
				  if current_setting('order_test.gate', true) = 'on' then perform pg_advisory_xact_lock(95); end if;
				  return null;
				end $$;
				create trigger zzz_order_gate after update on `+shared+` for each row execute function order_gate()`)

			gate, gatePID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock(95)`); err != nil {
				t.Fatal(err)
			}
			first, firstPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			if _, err := first.Exec(ctx, `select set_config('order_test.gate', 'on', true)`); err != nil {
				t.Fatal(err)
			}
			const placed = `update order_roots set project_key = $1, owner = null, parties = null where id = $2`
			firstAnswered := startRowSecurityStatement(t, ctx, first, placed, "ALPHA", "first")
			if err, early := awaitBlockedBy(t, database, gatePID, firstPID, firstAnswered); early {
				t.Fatalf("the first request did not stop after it wrote the shared row: %v", err)
			}
			second, secondPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			secondAnswered := startRowSecurityStatement(t, ctx, second, placed, "BETA", "second")
			if err, early := awaitBlockedBy(t, database, firstPID, secondPID, secondAnswered); early {
				t.Fatalf("the second request did not wait for the first: %v", err)
			}
			if err := gate.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			finish := func(request string, tx pgx.Tx, answered <-chan error) error {
				err := testwait.Receive(t, "the "+request+" request after the gate opens", answered)
				if err == nil {
					return tx.Commit(ctx)
				}
				if rolled := tx.Rollback(ctx); rolled != nil {
					t.Fatal(rolled)
				}
				return fmt.Errorf("the %s request: %w", request, err)
			}
			firstErr := finish("first", first, firstAnswered)
			secondErr := finish("second", second, secondAnswered)
			if firstErr != nil || secondErr != nil {
				t.Fatalf("a source and an item of it cannot both pass their keys on: %v, %v", firstErr, secondErr)
			}
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from order_items t`),
				`{"project_key":"ALPHA", "target_project_keys":["BETA"]}`)
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from `+shared+` t where id = 'item'`),
				`{"subject_project":"ALPHA", "target_project_keys":["ALPHA"]}`)
		})
	}
}
