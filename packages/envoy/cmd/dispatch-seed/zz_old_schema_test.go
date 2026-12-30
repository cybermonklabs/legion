package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
)

func TestZZStoreQuestionsOnTheSchemaBeforeSearchUpkeep(t *testing.T) {
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	files, err := filepath.Glob("../../internal/dispatch/store/migrations/2026122403*.down.sql")
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	slices.Sort(files)
	slices.Reverse(files)
	for _, file := range files {
		rollback, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := database.Pool.Exec(t.Context(), string(rollback)); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
	}
	var gone bool
	if err := database.Pool.QueryRow(t.Context(), `select to_regproc('public.search_upkeep_touch_slots') is null and to_regclass('public.search_upkeep_window_slots') is null`).Scan(&gone); err != nil || !gone {
		t.Fatalf("gone %t %v", gone, err)
	}
	t.Logf("rolled back %d files", len(files))
	const id, whole = "5eed0000-0000-4000-a000-0000000000c5", "Ship it before the long weekend starts"
	for _, statement := range []string{
		`insert into asks (id, issue_key, author, question, options, multiple, urgency, state, created_at, kind)
		values ('` + id + `', '` + textversionstest.Issue + `', '{"kind": "user", "id": "alice"}'::jsonb, 'Ship it', '[]'::jsonb, false, 'med', 'open', now(), 'question')`,
		`insert into events (issue_key, seq, type, actor, payload, notify)
		values ('` + textversionstest.Issue + `', 2, 'ask.opened', '{"kind": "user", "id": "alice"}'::jsonb, jsonb_build_object('id', '` + id + `', 'question', 'Ship it'), false)`,
		`update ask_block_state set revision = 1, next_block = 2, body_sha256 = 'x', owed_at = null, windows_owed_at = null where ask_id = '` + id + `'`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	line, _ := json.Marshal(storedQuestion{ID: id, Question: whole})
	stored, err := StoreQuestions(t.Context(), database.Pool.Config().ConnString(), bytes.NewReader(line))
	if stored != 1 || err != nil {
		t.Fatalf("StoreQuestions = %d, %v", stored, err)
	}
	var owed bool
	if err := database.Pool.QueryRow(t.Context(), `select windows_owed_at is not null from ask_block_state where ask_id = '`+id+`'`).Scan(&owed); err != nil || !owed {
		t.Fatalf("owed %t %v", owed, err)
	}
}
