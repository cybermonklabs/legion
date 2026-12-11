package record

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// A step_author row keeps the read's generation, task, position, join attempt, candidate and
// fence through the outbox's JSON encoding, stored row, lease and strict decoder. It shares the
// lifecycle lane with task_branch, without executing a read or starting a step in this unit.
// One-site control in outbox.go:
// old: 	case OutboxKindStepAuthor:
// new: 	case OutboxKind("unused_step_author"):
// The decode assertion fails with "step_author must decode after the stored row round trip".
func TestStepAuthorPayloadRoundTripsThroughTheOutboxRow(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	at := time.Date(2026, 12, 11, 14, 3, 45, 0, time.UTC)
	payload := StepAuthor{Generation: 3, Task: "check", Position: 2, Attempt: 4,
		Candidate: "legion-legion-legion-208-reviewer", Fence: "fence-a"}
	row, err := NewOutboxRow(planIssue, payload, at)
	must(t, err)
	if row.Kind != OutboxKindStepAuthor || string(row.Kind) != "step_author" {
		t.Fatalf("a step_author row must keep its own kind: %q", row.Kind)
	}
	unfenced := payload
	unfenced.Fence = ""
	if _, err := NewOutboxRow(planIssue, unfenced, at); err == nil {
		t.Fatal("a step_author row with no fence must be refused where it is queued")
	}
	var wire map[string]any
	must(t, json.Unmarshal(row.Payload, &wire))
	wantWire := map[string]any{"generation": float64(3), "task": "check", "position": float64(2), "attempt": float64(4),
		"candidate": "legion-legion-legion-208-reviewer", "fence": "fence-a"}
	if !reflect.DeepEqual(wire, wantWire) {
		t.Fatalf("the authorship read must use its stored JSON field names: %v", wire)
	}
	if LaneOf(OutboxKindStepAuthor) != LaneOf(OutboxKindTaskBranch) || LaneOf(OutboxKindStepAuthor) != LaneLifecycle {
		t.Fatal("step_author must share the lifecycle lane with task_branch")
	}
	inTx(t, st, func(tx pgx.Tx) { must(t, records.Enqueue(ctx, tx, row)) })
	var claimed OutboxRow
	inTx(t, st, func(tx pgx.Tx) {
		rows, err := records.DueRows(ctx, tx, "LEGION", planIssue, []OutboxKind{OutboxKindStepAuthor}, at)
		must(t, err)
		if len(rows) != 1 {
			t.Fatalf("the queued authorship read must be the one due row: %+v", rows)
		}
		var ok bool
		claimed, ok, err = records.ClaimRow(ctx, tx, rows[0].ID, at, time.Minute)
		must(t, err)
		if !ok {
			t.Fatal("the queued authorship read must be leased")
		}
	})
	decoded, err := DecodeOutboxPayload(claimed)
	if err != nil {
		t.Fatalf("step_author must decode after the stored row round trip: %v", err)
	}
	if !reflect.DeepEqual(decoded, payload) {
		t.Fatalf("the stored authorship payload must round-trip unchanged: got %+v, want %+v", decoded, payload)
	}
}

// A queued authorship read belongs to exactly one issue, generation, task, position, join
// attempt and fence, even while its next delivery is in the future. Another attempt or fence
// must not suppress the read that the current start needs (R24).
// One-site controls in outbox_step_author.go:
// old: 		and (payload->>'position')::int = $4 and (payload->>'attempt')::int = $5
// new: 		and (payload->>'position')::int = $4 and $5::int >= 0
// The attempt assertion fails with "a different attempt must not match the queued authorship read".
// old: 		and payload->>'fence' = $6)`,
// new: 		and $6::text is not null)`,
// The fence assertion fails with "a different fence must not match the queued authorship read".
func TestStepAuthorQueuedMatchesTheAttemptAndFence(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	at := time.Date(2026, 12, 11, 14, 3, 45, 0, time.UTC)
	payload := StepAuthor{Generation: 3, Task: "check", Position: 2, Attempt: 4,
		Candidate: "legion-legion-legion-208-reviewer", Fence: "fence-a"}
	inTx(t, st, func(tx pgx.Tx) {
		queued, err := records.StepAuthorQueued(ctx, tx, planIssue, payload)
		must(t, err)
		if queued {
			t.Fatal("an absent authorship read must not be queued")
		}
		row, err := NewOutboxRow(planIssue, payload, at.Add(24*time.Hour))
		must(t, err)
		must(t, records.Enqueue(ctx, tx, row))
	})
	inTx(t, st, func(tx pgx.Tx) {
		queued, err := records.StepAuthorQueued(ctx, tx, planIssue, payload)
		must(t, err)
		if !queued {
			t.Fatal("the exact authorship read must be queued even before it is due")
		}
		cases := []struct {
			name   string
			issue  string
			change func(*StepAuthor)
		}{
			{"issue", "LEGION-209", func(*StepAuthor) {}},
			{"generation", planIssue, func(read *StepAuthor) { read.Generation++ }},
			{"task", planIssue, func(read *StepAuthor) { read.Task = "another-check" }},
			{"position", planIssue, func(read *StepAuthor) { read.Position++ }},
			{"attempt", planIssue, func(read *StepAuthor) { read.Attempt++ }},
			{"fence", planIssue, func(read *StepAuthor) { read.Fence = "fence-b" }},
		}
		for _, tc := range cases {
			read := payload
			tc.change(&read)
			queued, err := records.StepAuthorQueued(ctx, tx, tc.issue, read)
			must(t, err)
			if queued {
				t.Fatalf("a different %s must not match the queued authorship read", tc.name)
			}
		}
	})
}
