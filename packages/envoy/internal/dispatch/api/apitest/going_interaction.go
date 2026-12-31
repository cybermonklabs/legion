//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type frameValue struct {
	Sequence int             `json:"sequence"`
	Name     string          `json:"name"`
	Data     json.RawMessage `json:"data"`
	who      model.Actor
}

func RunFrameValues(t *testing.T, database *store.Store, run string) []frameValue {
	t.Helper()
	tuples, err := graphstore.History(context.Background(), database.Pool, graphstore.KindInteraction, run, graphstore.AttributeFrame)
	if err != nil {
		t.Fatalf("read the frame values of run %s: %v", run, err)
	}
	values := make([]frameValue, 0, len(tuples))
	for _, tuple := range tuples {
		var value frameValue
		if err := json.Unmarshal([]byte(tuple.ToID), &value); err != nil {
			t.Fatalf("decode the frame value %q of run %s: %v", tuple.ToID, run, err)
		}
		value.who = tuple.Who
		values = append(values, value)
	}
	return values
}

func RequireFramesHeldAsValues(t *testing.T, database *store.Store, run string, want int) {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select sequence, name, data from going_events where request_id = $1::uuid order by sequence`, run)
	if err != nil {
		t.Fatalf("read the frames of run %s: %v", run, err)
	}
	type frameRow struct {
		sequence int
		name     string
		data     json.RawMessage
	}
	var frames []frameRow
	for rows.Next() {
		var frame frameRow
		if err := rows.Scan(&frame.sequence, &frame.name, &frame.data); err != nil {
			t.Fatalf("scan a frame of run %s: %v", run, err)
		}
		frames = append(frames, frame)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the frames of run %s: %v", run, err)
	}
	if len(frames) != want {
		t.Fatalf("run %s holds %d going_events rows, want %d", run, len(frames), want)
	}
	values := RunFrameValues(t, database, run)
	if len(values) != len(frames) {
		t.Fatalf("run %s holds %d frame values for its %d going_events rows: %+v", run, len(values), len(frames), values)
	}
	for position, frame := range frames {
		if frame.sequence != position+1 {
			t.Fatalf("run %s holds frame %d at position %d: the sequences have a gap", run, frame.sequence, position+1)
		}
		held := slices.IndexFunc(values, func(value frameValue) bool { return value.Sequence == frame.sequence })
		if held < 0 {
			t.Fatalf("frame %d of run %s has no frame value", frame.sequence, run)
		}
		value := values[held]
		if value.Name != frame.name || !JsonEqual(t, value.Data, string(frame.data)) || !value.who.SameCredential(graphstore.FrameWriter) {
			t.Fatalf("frame %d of run %s is the row %s %s and the value %+v, want the value to hold the row's name and data, stated by %+v",
				frame.sequence, run, frame.name, frame.data, value, graphstore.FrameWriter)
		}
	}
}
