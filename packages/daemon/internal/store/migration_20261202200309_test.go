package store

import (
	"context"
	"strings"
	"testing"
	"time"
)

// answerToolCallsCallIDVersion is the version of the migration this file tests, so the test can
// migrate through everything before it whatever lands beside it.
const answerToolCallsCallIDVersion = 20261202200309

// 20261202200309 gives answer_tool_calls the id of the tool call Oh My Pi handed over and the run
// that made it: a call recorded after it reads its id and its run back, alone and among its
// answer's calls, and a row recorded before it reads an empty id and the zero time, a first run's
// name. An insert after it that names no id, or no run, is refused, so neither column keeps a
// default. A second call of one question, run and id is refused by answer_tool_calls_run_call,
// while the same id in another run, and two calls with no id, are taken. The negative control is
// the call recorded before the migration, which the table has no column for. The rows written
// with SQL name the columns of the schema each statement finds.
func TestMigrationAnswerToolCallsCallID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, answerToolCallsCallIDVersion-1)
	run := time.Date(2026, 12, 2, 22, 10, 5, 123456000, time.UTC)
	call := AnswerToolCall{Question: "dispatch:m-1", Seq: 2, CallID: "toolu_02", RunStarted: run, Tool: ToolGH, Args: []string{"pr", "view", "7"}, App: "review", Owner: "acme", StartedAt: at(2)}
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
	if got, ok, err := store.AnswerToolCall(ctx, "dispatch:m-1", 2); err != nil || !ok || got.CallID != "toolu_02" || !got.RunStarted.Equal(run) {
		t.Errorf("the call read alone = %+v, %t, %v; want its call id toolu_02 and its run %s", got, ok, err, run)
	}
	calls, err := store.AnswerToolCalls(ctx, "dispatch:m-1")
	if err != nil || len(calls) != 2 || calls[0].CallID != "" || !calls[0].RunStarted.IsZero() || calls[1].CallID != "toolu_02" || !calls[1].RunStarted.Equal(run) {
		t.Errorf("the answer's calls = %+v, %v; want the earlier call with no call id and the zero time, then toolu_02 of run %s", calls, err, run)
	}
	for _, column := range []struct{ name, insert string }{
		{"call_id", `insert into answer_tool_calls (question, seq, tool, args, app, owner, started_at, run_started)
			values ('dispatch:m-1', 3, 'gh', '["pr","view","9"]', 'review', 'acme', $1, $1)`},
		{"run_started", `insert into answer_tool_calls (question, seq, tool, args, app, owner, started_at, call_id)
			values ('dispatch:m-1', 3, 'gh', '["pr","view","9"]', 'review', 'acme', $1, 'toolu_03')`},
	} {
		if _, err := store.Pool().Exec(ctx, column.insert, at(3)); err == nil || !strings.Contains(err.Error(), `null value in column "`+column.name+`"`) {
			t.Errorf("a call recorded after the migration with no %s: %v; want the column to have no default to fill it", column.name, err)
		}
	}

	again := call
	again.Seq = 3
	if err := store.StartAnswerToolCall(ctx, again); err == nil || !strings.Contains(err.Error(), "answer_tool_calls_run_call") {
		t.Errorf("a second call toolu_02 of run %s: %v; want the index to refuse one id twice in one run", run, err)
	}
	if _, ok, err := store.AnswerToolCall(ctx, "dispatch:m-1", 3); ok || err != nil {
		t.Errorf("the refused call reads as recorded (%t, %v); want no row", ok, err)
	}
	later := again
	later.RunStarted = run.Add(time.Minute)
	if err := store.StartAnswerToolCall(ctx, later); err != nil {
		t.Errorf("call toolu_02 of a later run: %v; want it taken, since an id is unique within its run alone", err)
	}
	for _, seq := range []int{4, 5} {
		if err := store.StartAnswerToolCall(ctx, AnswerToolCall{Question: "dispatch:m-1", Seq: seq, Tool: ToolGH, Args: []string{"pr", "list"}, StartedAt: at(seq)}); err != nil {
			t.Errorf("call %d with no id: %v; want it taken, since the index leaves out an empty id", seq, err)
		}
	}
}
