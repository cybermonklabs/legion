//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	values := RunFrameValues(t, database, run)
	if len(values) != want {
		t.Fatalf("run %s holds %d frame values, want %d: %+v", run, len(values), want, values)
	}
	for position, value := range values {
		if value.Sequence != position+1 {
			t.Fatalf("run %s holds frame %d at position %d: the sequences have a gap or a repeat", run, value.Sequence, position+1)
		}
		if value.Name == "" || len(value.Data) == 0 || !value.who.SameCredential(graphstore.FrameWriter) {
			t.Fatalf("frame %d of run %s is %+v, want its name and its data, stated by %+v", value.Sequence, run, value, graphstore.FrameWriter)
		}
	}
}
