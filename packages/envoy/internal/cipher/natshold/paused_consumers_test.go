package natshold_test

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/cipher/natshold"
)

func TestTheHoldReadAnswersTheRowsPausedConsumers(t *testing.T) {
	pool, schema := testPool(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `insert into nats_hold (id, gen, phase, hold_id, reason, updated_at, updated_by, signed_at, sig)
		values (1, 7, 'held', 'h-1', 'r', now(), 'operator', now(), 'c2ln')`); err != nil {
		t.Fatal(err)
	}
	listed := []signedrecord.PausedConsumer{{Stream: "s", Consumer: "a"}, {Stream: "s", Consumer: "b"}}
	for _, row := range []struct {
		name, column string
		want         []signedrecord.PausedConsumer
	}{
		{"NULL", `null`, nil},
		{"an empty array", `'[]'`, nil},
		{"two consumers", `'[{"stream": "s", "consumer": "a"}, {"stream": "s", "consumer": "b"}]'`, listed},
	} {
		if _, err := pool.Exec(ctx, `update nats_hold set paused_consumers = `+row.column); err != nil {
			t.Fatal(err)
		}
		got, found, err := natshold.Read(ctx, pool, schema)
		if err != nil || !found || !slices.Equal(got.PausedConsumers, row.want) {
			t.Errorf("%s: Read answered %v, found %v, %v; want %v", row.name, got.PausedConsumers, found, err, row.want)
		}
	}
	if _, err := pool.Exec(ctx, `update nats_hold set paused_consumers = '{"stream": "s"}'`); err != nil {
		t.Fatal(err)
	}
	if got, _, err := natshold.Read(ctx, pool, schema); err == nil {
		t.Errorf("a column that holds no array was read as %+v, want an error", got)
	}
}
