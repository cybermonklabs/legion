package store

import (
	"context"
	"strings"
	"testing"
)

// answerToolCallsCallIDVersion is the version of the migration this file tests, so the test can
// migrate through everything before it whatever lands beside it.
const answerToolCallsCallIDVersion = 20261202200309

// 20261202200309 gives answer_tool_calls the id of the tool call Oh My Pi handed over: a call
// recorded after it reads its id back, alone and among its answer's calls, a row recorded before
// it reads an empty id, and an insert after it that names no id is refused, so the column keeps
// no default. The negative control is the call recorded before the migration, which the table has
// no column for. The rows written with SQL name the columns of the schema each statement finds.
func TestMigrationAnswerToolCallsCallID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, answerToolCallsCallIDVersion-1)
	call := AnswerToolCall{Question: "dispatch:m-1", Seq: 2, CallID: "toolu_02", Tool: ToolGH, Args: []string{"pr", "view", "7"}, App: "review", Owner: "acme", StartedAt: at(2)}
	if err := store.StartAnswerToolCall(ctx, call); err == nil || !strings.Contains(err.Error(), `column "call_id"`) {
		t.Fatalf("a call recorded before the migration: %v; want the table to have no call_id to record", err)
	}
	if _, err := store.Pool().Exec(ctx, `insert into answer_tool_calls (question, seq, tool, args, app, owner, started_at)
		values ('dispatch:m-1', 1, 'gh', '["pr","view","5"]', 'review', 'acme', $1)`, at(1)); err != nil {
		t.Fatalf("record a call before the migration: %v", err)
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the call_id column: %v", err)
	}

	if err := store.StartAnswerToolCall(ctx, call); err != nil {
		t.Fatalf("a call recorded after the migration: %v", err)
	}
	if got, ok, err := store.AnswerToolCall(ctx, "dispatch:m-1", 2); err != nil || !ok || got.CallID != "toolu_02" {
		t.Errorf("the call read alone = %+v, %t, %v; want its call id toolu_02", got, ok, err)
	}
	if calls, err := store.AnswerToolCalls(ctx, "dispatch:m-1"); err != nil || len(calls) != 2 || calls[0].CallID != "" || calls[1].CallID != "toolu_02" {
		t.Errorf("the answer's calls = %+v, %v; want the earlier call with no call id, then the call with toolu_02", calls, err)
	}
	if _, err := store.Pool().Exec(ctx, `insert into answer_tool_calls (question, seq, tool, args, app, owner, started_at)
		values ('dispatch:m-1', 3, 'gh', '["pr","view","9"]', 'review', 'acme', $1)`, at(3)); err == nil ||
		!strings.Contains(err.Error(), `null value in column "call_id"`) {
		t.Errorf("a call recorded after the migration with no call_id: %v; want the column to have no default to fill it", err)
	}
}
