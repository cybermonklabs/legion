package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTheSubWorkflowStateWayBackOnlyRemovesReadinessOfTheStoppedProject(t *testing.T) {
	t.Parallel()
	ctx, st := t.Context(), migratedStore(t)
	const project, otherProject = "LEGION", "OTHER"
	ready := record.StateFieldChange{Field: "subWorkflows", Old: json.RawMessage(`null`),
		New: json.RawMessage(`{"work":{"generation":1,"block_id":"work-block","work_ready":true}}`)}
	phase := record.StateFieldChange{Field: record.StateFieldPhase,
		Old: json.RawMessage(`"planning"`), New: json.RawMessage(`"implementing"`)}
	step := record.StateFieldChange{Field: record.StateFieldStepRole,
		Old: json.RawMessage(`null`), New: json.RawMessage(`"implementer"`)}
	queue := func(project string, changes ...record.StateFieldChange) int64 {
		t.Helper()
		row, err := record.NewOutboxRow(project, record.StateChange{Project: project, Issue: project + "-610",
			Run: "6a1f0d3e-2b4c-4e8f-9a7d-5c3b1e0f2a94", Changes: changes}, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
			values ($1, $2, $3, 0, now(), '', '') returning id`, string(row.Kind), row.Issue, row.Payload).Scan(&row.ID); err != nil {
			t.Fatal(err)
		}
		return row.ID
	}
	read := func(id int64) ([]byte, int64) {
		t.Helper()
		var payload []byte
		var seq int64
		err := st.Pool().QueryRow(ctx, `select payload, state_seq from outbox where id = $1`, id).Scan(&payload, &seq)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatal(err)
		}
		return payload, seq
	}
	readiness, mixed, untouched, other := queue(project, ready), queue(project, phase, ready, step), queue(project, phase), queue(otherProject, ready)
	readyBefore, _ := read(readiness)
	mixedBefore, mixedSeq := read(mixed)
	untouchedBefore, _ := read(untouched)
	otherBefore, _ := read(other)
	if !bytes.Contains(readyBefore, []byte(`"subWorkflows"`)) || !bytes.Contains(mixedBefore, []byte(`"subWorkflows"`)) ||
		len(untouchedBefore) == 0 || !bytes.Contains(otherBefore, []byte(`"subWorkflows"`)) {
		t.Fatal("rollback control could not read the seeded snapshot, mixed and unaffected state rows")
	}
	statement := procedureSQL(t, "sub_workflow_state_way_back.sql", project)
	for range 2 {
		if _, err := st.Pool().Exec(ctx, statement, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatal(err)
		}
		if got, _ := read(readiness); got != nil {
			t.Errorf("snapshot-only state row survived rollback: %s", got)
		}
		got, seq := read(mixed)
		payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: mixed, Kind: record.OutboxKindStateChange, Issue: project, Payload: got})
		if err != nil {
			t.Fatal(err)
		}
		change := payload.(record.StateChange)
		if seq != mixedSeq || len(change.Changes) != 2 || change.Changes[0].Field != phase.Field || change.Changes[1].Field != step.Field {
			t.Errorf("mixed row after rollback is sequence %d, payload %s; want sequence %d with only the phase and step role changes, in order", seq, got, mixedSeq)
		}
		if got, _ := read(untouched); !bytes.Equal(got, untouchedBefore) {
			t.Errorf("unrelated state row after rollback = %s, want %s", got, untouchedBefore)
		}
		if got, _ := read(other); !bytes.Equal(got, otherBefore) {
			t.Errorf("other project's state row after rollback = %s, want %s", got, otherBefore)
		}
	}
}
