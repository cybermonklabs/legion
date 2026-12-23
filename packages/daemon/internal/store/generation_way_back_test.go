package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/stateevent"
)

func TestTheGenerationWayBackLeavesStateChangesTheReleaseBeforeDecodes(t *testing.T) {
	t.Parallel()
	const project = "LEGION"
	const other = "LEGIONARY"
	const run = "74454551-20e9-4529-8d0b-2c63459e3788"
	st := migratedStore(t)
	ctx := t.Context()
	generation := record.StateFieldChange{Field: stateevent.FieldGeneration, Old: json.RawMessage(`1`), New: json.RawMessage(`2`)}
	phase := record.StateFieldChange{Field: record.StateFieldPhase, Old: stateevent.Null, New: json.RawMessage(`"admitted"`)}
	tree := record.StateFieldChange{Field: record.StateFieldTree, Old: stateevent.Null, New: json.RawMessage(`"LEGION-1"`)}
	change := func(p, issue string, fields ...record.StateFieldChange) record.StateChange {
		return record.StateChange{Project: p, Issue: issue, Run: run, Changes: fields}
	}
	alreadyCompatible := change(project, "LEGION-3", phase)
	boot := record.StateBoot{Project: project, Run: run, Settings: json.RawMessage(`{}`)}
	fixtures := []struct {
		name, project string
		queued, want  record.OutboxPayload
		refused       bool
	}{
		{"generation only", project, change(project, "LEGION-1", generation), nil, true},
		{"generation and other fields", project, change(project, "LEGION-2", phase, generation, tree), change(project, "LEGION-2", phase, tree), true},
		{"unchanged state change", project, alreadyCompatible, alreadyCompatible, false},
		{"boot", project, boot, boot, false},
		{"other project's generation only", other, change(other, "LEGIONARY-1", generation), nil, true},
		{"other project's mixed change", other, change(other, "LEGIONARY-2", phase, generation), nil, true},
	}

	// For these payloads, the earlier decoder differs only in the fields it accepts.
	unknownGeneration := errors.New("the earlier release does not recognize the generation state field")
	decodeBefore := func(row record.OutboxRow) (record.OutboxPayload, error) {
		payload, err := record.DecodeOutboxPayload(row)
		if change, ok := payload.(record.StateChange); ok && slices.ContainsFunc(change.Changes, func(field record.StateFieldChange) bool {
			return field.Field == "generation"
		}) {
			return nil, unknownGeneration
		}
		return payload, err
	}
	type queuedRow struct {
		record.OutboxRow
		metadata string
	}
	read := func(id int64) (queuedRow, error) {
		row := queuedRow{OutboxRow: record.OutboxRow{ID: id}}
		err := st.Pool().QueryRow(ctx, `select kind, issue, payload, (to_jsonb(outbox) - 'payload')::text from outbox where id = $1`, id).
			Scan(&row.Kind, &row.Issue, &row.Payload, &row.metadata)
		return row, err
	}
	queued := make([]queuedRow, 0, len(fixtures))
	for _, f := range fixtures {
		row, err := record.NewOutboxRow(f.project, f.queued, time.Now().Add(time.Hour))
		if err != nil {
			t.Fatalf("build %s: %v", f.name, err)
		}
		var id int64
		if err := st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, $2, $3, 3, $4, 'retry state') returning id`, row.Kind, row.Issue, row.Payload, row.NextAt).Scan(&id); err != nil {
			t.Fatalf("queue %s: %v", f.name, err)
		}
		before, err := read(id)
		if err != nil {
			t.Fatalf("read %s before the way back: %v", f.name, err)
		}
		if _, err := decodeBefore(before.OutboxRow); f.refused && !errors.Is(err, unknownGeneration) || !f.refused && err != nil {
			t.Fatalf("earlier decoder before the way back: %s = %v; want generation refusal: %t", f.name, err, f.refused)
		}
		queued = append(queued, before)
	}

	block := procedureSQL(t, "generation_way_back.sql", project)
	if _, err := st.Pool().Exec(ctx, block, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("run the way back: %v", err)
	}
	for i, f := range fixtures {
		before := queued[i]
		after, err := read(before.ID)
		if f.project == project && f.want == nil {
			if !errors.Is(err, pgx.ErrNoRows) {
				t.Errorf("read %s after the way back: %v; want no row", f.name, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("read %s after the way back: %v", f.name, err)
			continue
		}
		if after.metadata != before.metadata {
			t.Errorf("metadata for %s changed from %s to %s", f.name, before.metadata, after.metadata)
		}
		if f.project != project {
			if !bytes.Equal(after.Payload, before.Payload) {
				t.Errorf("payload for %s changed from %s to %s", f.name, before.Payload, after.Payload)
			}
			continue
		}
		if got, err := decodeBefore(after.OutboxRow); err != nil || !reflect.DeepEqual(got, f.want) {
			t.Errorf("earlier decoder after the way back: %s = %v, %v; want %v", f.name, got, err, f.want)
		}
	}
}
