package intake

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/logtest"
)

func TestAnEndedOpenLeavesAReaderFreeToClose(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	cutover(t, pool, consumernames.CutoverDone)
	js, _, _ := freshJetStream(t)
	spec := freshSpec(t, &logtest.Buffer{}, js)
	d, err := newDurableNames(js, pool, spec, &remadeFailures{})
	if err != nil {
		t.Fatalf("the daemon's creator: %v", err)
	}
	defer d.close()
	github := githubConsumerConfig(spec, spec.Repositories)
	for i := range 2 {
		if _, err := d.open(context.Background(), github, false); err != nil {
			t.Fatalf("open %d of %s: %v", i+1, github.Durable, err)
		}
	}
	rec := selectionOf(t, pool, github.Durable)
	abandoned := consumernames.FreshName(github.Durable)
	rec.Op = &consumernames.Op{Kind: consumernames.OpCreate, Owner: "another boot", Candidate: abandoned, Native: consumernames.NativeNew, ReservedAt: time.Now().Add(-time.Hour)}
	putRecord(t, pool, github.Durable, rec)
	if _, err := d.info(context.Background(), github.Durable); err != nil {
		t.Fatalf("the reader's info of %s: %v", github.Durable, err)
	}
	if !slices.Contains(selectionOf(t, pool, github.Durable).Retired, abandoned) {
		t.Fatalf("the reader retired nothing of %s, so the row tests nothing", abandoned)
	}
	d.mu.Lock()
	held := slices.Collect(maps.Keys(d.generations))
	count := d.opening[github.Durable]
	d.mu.Unlock()
	if slices.Contains(held, abandoned) || count != 0 {
		t.Fatalf("after two opens ended, opening = %d and the daemon holds %v; want 0 and no connection of %s", count, held, abandoned)
	}
}
