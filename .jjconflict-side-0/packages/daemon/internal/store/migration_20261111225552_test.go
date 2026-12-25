package store

import (
	"context"
	"strings"
	"testing"
	"time"
)

const phaseEntryVersion = 20261111225552

func TestThePhaseEntryColumnsReplaceTheAssignmentColumnsWith20261111225552(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, phaseEntryVersion-1)

	const owedTask = "Implement the change. Issue: LEGION-208. Phase: implementing."
	for _, seed := range []string{
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('LEGION-208', 'LEGION-208', 'LEGION', 'root', 'implementing', 1, 'in_progress', 'A', 1)`,
		`insert into phases (issue, role, claim, handoff_commit, rounds, verdict, assignment)
			values ('LEGION-208', 'implementer', 'legion-LEGION-208-implementer', '', 0, '', 'A1')`,
		`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, serving_assignment)
			values ('legion-LEGION-208-implementer', 'legion', 'LEGION-208', 'LEGION-208', 'implementer', 1, 'ses_i', '',
				'working', 0, 0, 0, 0, 1, 'A1')`,
		`insert into pending_task_deliveries (claim_token, delivery_id, task, phase, generation, queued_at, marked_by, interrupted, assignment)
			values ('legion-LEGION-208-implementer', 'outbox:7', 'Implement the change.', 'implementing', 1, now(), '', false, 'A1')`,
	} {
		if _, err := store.Pool().Exec(ctx, seed); err != nil {
			t.Fatalf("record before the migration: %v", err)
		}
	}
	var owedRow, owedMark int64
	if err := store.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('supervise', 'LEGION-208', $1, 0, now(), '') returning id, write_mark`,
		`{"op":"start","tree":"LEGION-208","role":"implementer","phase":"implementing","generation":1,"assignment":"A1","needsSlot":true,"task":"`+owedTask+`"}`,
	).Scan(&owedRow, &owedMark); err != nil {
		t.Fatalf("enqueue the start LEGION-208 owes its implementer: %v", err)
	}
	if _, err := store.Pool().Exec(ctx, `update claims set delivered_rows = array[$1::bigint]
		where token = 'legion-LEGION-208-implementer'`, owedRow); err != nil {
		t.Fatalf("record the row the claim queued a task from: %v", err)
	}

	_, err := store.Pool().Exec(ctx, "update phases set entry = 1 where issue = 'LEGION-208' and role = 'implementer'")
	if err == nil || !strings.Contains(err.Error(), "entry") {
		t.Fatalf("raising a phases row's entry before the migration = %v, want the column to be unknown", err)
	}
	t.Logf("before the migration the entry write is refused: %v", err)
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the phase entry: %v", err)
	}

	for _, gone := range []struct {
		what  string
		query string
	}{
		{"the phases row's assignment", "select assignment from phases where issue = 'LEGION-208' and role = 'implementer'"},
		{"the claim's serving assignment", "select serving_assignment from claims where token = 'legion-LEGION-208-implementer'"},
		{"the pending delivery's assignment", "select assignment from pending_task_deliveries where delivery_id = 'outbox:7'"},
	} {
		var held string
		err := store.Pool().QueryRow(ctx, gone.query).Scan(&held)
		if err == nil || !strings.Contains(err.Error(), "does not exist") {
			t.Fatalf("reading %s after the migration = %q, %v; want the column gone: the entry replaced it and no reader finds two models",
				gone.what, held, err)
		}
	}

	var entry int64
	var entryTask string
	var raisedAt *time.Time
	if err := store.Pool().QueryRow(ctx, `select entry, entry_task, entry_raised_at from phases
		where issue = 'LEGION-208' and role = 'implementer'`).Scan(&entry, &entryTask, &raisedAt); err != nil {
		t.Fatalf("read the implementer's phases row after the migration: %v", err)
	}
	if entry != 1 || entryTask != owedTask || raisedAt == nil {
		t.Fatalf("the implementer's phases row = entry %d raised at %v with task %q, want entry 1 raised at the migration's own moment, "+
			"carrying the task of the start the issue owes it: a role the release before this one handed work is at entry 1", entry, raisedAt, entryTask)
	}
	var given, served int64
	if err := store.Pool().QueryRow(ctx, `select given_entry, served_entry from claims
		where token = 'legion-LEGION-208-implementer'`).Scan(&given, &served); err != nil {
		t.Fatalf("read the implementer's claim after the migration: %v", err)
	}
	if given != 1 || served != 1 {
		t.Fatalf("the claim was given entry %d and served entry %d, want 1 and 1: its worker took the work its phases row names", given, served)
	}
	var delivered int64
	if err := store.Pool().QueryRow(ctx, `select entry from pending_task_deliveries where delivery_id = 'outbox:7'`).Scan(&delivered); err != nil {
		t.Fatalf("read the pending delivery after the migration: %v", err)
	}
	if delivered != 1 {
		t.Fatalf("the delivery in flight carries entry %d, want 1: the retirement that records what its worker took needs an entry to record", delivered)
	}

	var mark int64
	var needsSlot string
	if err := store.Pool().QueryRow(ctx, `select write_mark, payload->>'needsSlot' from outbox where id = $1`,
		owedRow).Scan(&mark, &needsSlot); err != nil {
		t.Fatalf("read the owed start after the migration: %v", err)
	}
	if mark != owedMark {
		t.Fatalf("the owed start's write mark = %d, want the %d it took: admit's stopOutlivedStart weighs it against the mark a retirement stamps on the claim",
			mark, owedMark)
	}
	if needsSlot != "true" {
		t.Fatalf("the owed start's needsSlot flag = %q, want \"true\": the admission cap and the waiting line are read from it", needsSlot)
	}
	var rows []int64
	if err := store.Pool().QueryRow(ctx, `select delivered_rows from claims where token = 'legion-LEGION-208-implementer'`).Scan(&rows); err != nil {
		t.Fatalf("read the rows the claim queued a task from after the migration: %v", err)
	}
	if len(rows) != 1 || rows[0] != owedRow {
		t.Fatalf("the claim records rows %v as queued, want the one row %d: a person's recorded decision is held to the claim by them, "+
			"and a delivery that carries no entry is guarded against a second queueing by them", rows, owedRow)
	}
}
