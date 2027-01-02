package store

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fault"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

const setBackSequenceVersion = 20261120012547

const setBackSequenceRelease = "the release that lets the owning architect's status stand"

type statusWriteBeforeTheSequence struct {
	Kind            string `json:"kind"`
	Status          string `json:"status"`
	ObservedStatus  string `json:"observedStatus"`
	Reason          string `json:"reason,omitempty"`
	HandOverTree    string `json:"handOverTree,omitempty"`
	HandOverLinger  uint64 `json:"handOverLinger,omitempty"`
	CloseGeneration uint64 `json:"closeGeneration,omitempty"`
}

func decodedBeforeTheSequence(payload []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	var value statusWriteBeforeTheSequence
	return decoder.Decode(&value)
}

func TestTheSetBackSequenceWayBackLeavesWhatTheReleaseBeforeReads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, setBackSequenceVersion)
	stopped := time.Date(2026, 11, 20, 1, 30, 0, 0, time.UTC)
	queued := []struct {
		name      string
		issue     string
		kind      string
		payload   string
		after     string
		attempts  int
		lastError string
	}{
		{name: "the set-back of a worker's backlog", issue: "LEGION-2", kind: "dispatch_status",
			payload: `{"kind":"reassert","status":"in_progress","observedStatus":"backlog","observedSeq":14}`,
			after:   `{"kind":"reassert","status":"in_progress","observedStatus":"backlog"}`, attempts: 2,
			lastError: "set Dispatch issue LEGION-2 to in_progress: it changed under each of the 3 reads this attempt made"},
		{name: "a set-back an earlier release queued", issue: "LEGION-3", kind: "dispatch_status",
			payload: `{"kind":"reassert","status":"retro","observedStatus":"done"}`},
		{name: "a phase status write", issue: "LEGION-2", kind: "dispatch_status",
			payload: `{"kind":"ordinary","status":"testing","observedStatus":"in_progress"}`},
		{name: "a close with its reason", issue: "LEGION-4", kind: "dispatch_status",
			payload: `{"kind":"close","status":"done","observedStatus":"merging","reason":"Merged as #42.","closeGeneration":3}`},
		{name: "a message", issue: "LEGION-2", kind: "dispatch_message", payload: `{"body":"Pull request checks are blocked."}`},
		{name: "another project's set-back", issue: "OTHER-7", kind: "dispatch_status",
			payload: `{"kind":"reassert","status":"in_progress","observedStatus":"done","observedSeq":9}`},
	}
	type retryState struct {
		attempts  int
		nextAt    time.Time
		lastError string
	}
	ids := make([]int64, len(queued))
	inserted := make([]retryState, len(queued))
	for i, q := range queued {
		state := retryState{attempts: q.attempts, nextAt: stopped, lastError: q.lastError}
		for attempt := range q.attempts {
			state.nextAt = state.nextAt.Add(fault.Backoff(attempt))
		}
		if err := store.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, $2, $3, $4, $5, $6) returning id`, q.kind, q.issue, q.payload, state.attempts, state.nextAt, state.lastError).Scan(&ids[i]); err != nil {
			t.Fatalf("insert %s: %v", q.name, err)
		}
		inserted[i] = state
		if q.kind != string(record.OutboxKindDispatchStatus) {
			continue
		}
		carries := strings.Contains(q.payload, `"observedSeq"`)
		if err := decodedBeforeTheSequence([]byte(q.payload)); carries != (err != nil) {
			t.Fatalf("the release before's decode of %s = %v; the control wants it to refuse the set-backs that carry a sequence alone, or this test cannot see the rows the way back exists for",
				q.name, err)
		}
	}

	block := strings.ReplaceAll(wayBackOf(t, setBackSequenceVersion, setBackSequenceRelease), rollingBackProject, "LEGION")
	if _, err := store.Pool().Exec(ctx, block, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("run the way back the header of migration %d carries: %v", setBackSequenceVersion, err)
	}

	for i, q := range queued {
		var kind, issue string
		var payload []byte
		var got retryState
		if err := store.Pool().QueryRow(ctx, `select kind, issue, payload, attempts, next_at, last_error from outbox where id = $1`, ids[i]).
			Scan(&kind, &issue, &payload, &got.attempts, &got.nextAt, &got.lastError); err != nil {
			t.Errorf("read %s (row %d) after the way back: %v", q.name, ids[i], err)
			continue
		}
		want := q.after
		if want == "" {
			want = q.payload
		}
		if !sameJSON(t, payload, []byte(want)) {
			t.Errorf("%s reads %s after the way back, want %s", q.name, payload, want)
		}
		if w := inserted[i]; got.attempts != w.attempts || !got.nextAt.Equal(w.nextAt) || got.lastError != w.lastError {
			t.Errorf("%s stands after the way back with %d attempts, due at %s, after %q; want its %d, %s and %q as they were",
				q.name, got.attempts, got.nextAt.UTC(), got.lastError, w.attempts, w.nextAt, w.lastError)
		}
		if kind != string(record.OutboxKindDispatchStatus) || !strings.HasPrefix(issue, "LEGION-") {
			continue
		}
		if err := decodedBeforeTheSequence(payload); err != nil {
			t.Errorf("the release before refuses %s after the way back, and retries it at every attempt: %v", q.name, err)
		}
	}
	if rows := rowsAsText(t, store, `select id::text from outbox`); len(rows) != len(queued) {
		t.Errorf("the outbox holds %d rows after the way back, want the %d it held: %v", len(rows), len(queued), rows)
	}
}
