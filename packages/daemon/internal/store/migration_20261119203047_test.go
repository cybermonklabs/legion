package store

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

const designNewsVersion = 20261119203047

func TestTheDesignNewsSeedOwesNobodyWhatTheRecordShowsTakenWith20261119203047(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, designNewsVersion-1)

	issue := func(key, tree, phase, status string) string {
		return `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('` + key + `', '` + tree + `', 'LEGION', '` + key + `', '` + phase + `', 1, '` + status + `', '` + key + `', 1)`
	}
	held := func(key, tree, from string) string {
		return `insert into issues (key, tree, project, title, phase, held_from, generation, status, rank, last_dispatch_seq)
			values ('` + key + `', '` + tree + `', 'LEGION', '` + key + `', 'held', '` + from + `', 1, 'in_progress', '` + key + `', 1)`
	}
	for _, seed := range []string{
		issue("LEGION-100", "LEGION-100", "admitted", "in_progress"),
		issue("LEGION-101", "LEGION-100", "implementing", "in_progress"),
		issue("LEGION-102", "LEGION-100", "done", "done"),
		issue("LEGION-103", "LEGION-100", "admitted", "todo"),
		held("LEGION-104", "LEGION-100", "implementing"),
		held("LEGION-105", "LEGION-100", "admitted"),
		`insert into design_gates (issue, step, artifact_id, latest_version, approved_version, ever_opened)
			values ('LEGION-100', 'spec', 'doc-100', 4, 4, true)`,
		issue("LEGION-200", "LEGION-200", "admitted", "in_progress"),
		issue("LEGION-201", "LEGION-200", "implementing", "in_progress"),
		`insert into design_gates (issue, step, artifact_id, latest_version, approved_version, ever_opened,
			told_changes_version, told_changes_reason)
			values ('LEGION-200', 'spec', 'doc-200', 4, null, true, 4, 'Name the rollback.')`,
		issue("LEGION-300", "LEGION-300", "admitted", "in_progress"),
		issue("LEGION-301", "LEGION-300", "reviewing", "needs_review"),
		`insert into design_gates (issue, step, artifact_id, latest_version, approved_version, ever_opened)
			values ('LEGION-300', 'spec', 'doc-300', 5, 4, true)`,
		issue("LEGION-500", "LEGION-500", "admitted", "in_progress"),
		issue("LEGION-501", "LEGION-500", "admitted", "todo"),
		`insert into design_gates (issue, step, artifact_id, latest_version, approved_version, ever_opened)
			values ('LEGION-500', 'spec', 'doc-500', 2, 2, true)`,
		issue("LEGION-400", "LEGION-400", "admitted", "in_progress"),
		issue("LEGION-401", "LEGION-400", "admitted", "todo"),
		`insert into design_gates (issue, step, artifact_id, latest_version, approved_version, ever_opened)
			values ('LEGION-400', 'spec', 'doc-400', 1, null, false)`,
	} {
		if _, err := store.Pool().Exec(ctx, seed); err != nil {
			t.Fatalf("record before the migration: %v", err)
		}
	}
	if _, err := store.Pool().Exec(ctx, "select 1 from design_news_told"); err == nil || !strings.Contains(err.Error(), "design_news_told") {
		t.Fatalf("reading the told rows before the migration = %v, want the table to be unknown", err)
	}
	if _, err := store.Pool().Exec(ctx, "select 1 from design_history_unread"); err == nil || !strings.Contains(err.Error(), "design_history_unread") {
		t.Fatalf("reading the unread histories before the migration = %v, want the table to be unknown", err)
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the design news: %v", err)
	}

	rows, err := store.Pool().Query(ctx, `select issue, audience, versions, opening_owed, told_at is not null
		from design_news_told order by issue, audience`)
	if err != nil {
		t.Fatalf("read the seeded told rows: %v", err)
	}
	defer rows.Close()
	got := map[string]map[string]int{}
	for rows.Next() {
		var issue, audience string
		var versions []byte
		var owed, told bool
		if err := rows.Scan(&issue, &audience, &versions, &owed, &told); err != nil {
			t.Fatalf("scan a seeded told row: %v", err)
		}
		if owed || !told {
			t.Fatalf("%s's %s row owes the opening %t and was told %t, want no opening owed and a time it was taken", issue, audience, owed, told)
		}
		var steps map[string]int
		if err := json.Unmarshal(versions, &steps); err != nil {
			t.Fatalf("decode %s's %s versions %s: %v", issue, audience, versions, err)
		}
		got[issue+"/"+audience] = steps
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the seeded told rows: %v", err)
	}
	at4, at2, unknown := map[string]int{"spec": 4}, map[string]int{"spec": 2}, map[string]int{}
	want := map[string]map[string]int{
		"LEGION-100/architect": at4, "LEGION-101/holder": at4, "LEGION-104/holder": at4,
		"LEGION-200/architect": unknown, "LEGION-201/holder": unknown,
		"LEGION-300/architect": at4, "LEGION-301/holder": at4,
		"LEGION-500/architect": at2,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the seeded told rows = %v, want %v: a holder row at version 4 for each member at work or held from a phase with work under an approval and an architect row for its root, none for a member or root at admitted or held from it, rows that know no version for the tree a changes request closed, an architect row alone for the tree that opened with no member started, none for the tree that never opened, and none for the done member", got, want)
	}

	if _, err := store.Pool().Exec(ctx, `insert into design_changes (artifact_id, from_version, to_version, state, reason, read_at)
		values ('doc-100', 4, 5, 'unavailable', 'dispatch has no changes route', now())`); err != nil {
		t.Fatalf("record an unreadable change set after the migration: %v", err)
	}
	if _, err := store.Pool().Exec(ctx, `insert into design_changes (artifact_id, from_version, to_version, state, reason, read_at)
		values ('doc-100', 5, 6, 'unavailable', '', now())`); err == nil {
		t.Fatal("recording an unreadable change set with no reason was taken, want it refused")
	}
	if _, err := store.Pool().Exec(ctx, `insert into design_changes (artifact_id, from_version, to_version, state, unchanged, read_at)
		values ('doc-100', 6, 7, 'read', true, now())`); err != nil {
		t.Fatalf("record an unchanged change set after the migration: %v", err)
	}
	for _, refused := range []string{
		`insert into design_changes (artifact_id, from_version, to_version, state, unchanged, reason, read_at)
			values ('doc-100', 7, 8, 'unavailable', true, 'dispatch has no changes route', now())`,
		`insert into design_changes (artifact_id, from_version, to_version, state, decision_only, unchanged, read_at)
			values ('doc-100', 7, 8, 'read', true, true, now())`,
	} {
		if _, err := store.Pool().Exec(ctx, refused); err == nil || !strings.Contains(err.Error(), "violates check constraint") {
			t.Fatalf("%s = %v, want an unchanged change set that is unavailable, or ask-only, refused by a check", refused, err)
		}
	}
	if _, err := store.Pool().Exec(ctx, `insert into design_history_unread (artifact_id, to_version, reason, read_at)
		values ('doc-100', 5, 'Dispatch failed 3 reads of it, the last with: 502 BAD_GATEWAY', now())`); err != nil {
		t.Fatalf("record an unread review history after the migration: %v", err)
	}
	for _, refused := range []string{
		`insert into design_history_unread (artifact_id, to_version, reason, read_at) values ('doc-100', 6, '', now())`,
		`insert into design_history_unread (artifact_id, to_version, reason, read_at) values ('doc-100', 0, 'a failed read', now())`,
	} {
		if _, err := store.Pool().Exec(ctx, refused); err == nil {
			t.Fatalf("%s was taken, want an unread history with no reason, or of no version, refused", refused)
		}
	}
	if _, err := store.Pool().Exec(ctx, "select design_news, carried_news, news_only from pending_task_deliveries"); err != nil {
		t.Fatalf("read the news a delivery carries, the copy its prompt carried and its news-only mark after the migration: %v", err)
	}
	if _, err := store.Pool().Exec(ctx, "select opening_seq from design_news_told"); err != nil {
		t.Fatalf("read the told rows' opening numbers after the migration: %v", err)
	}
}
