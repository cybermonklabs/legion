package main

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
)

type unchangedPrivateListStreams struct {
	jetstream.JetStream
	info *jetstream.StreamInfo
}

func (s unchangedPrivateListStreams) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	stream, err := s.JetStream.Stream(ctx, name)
	if err != nil {
		return nil, err
	}
	return unchangedPrivateListStream{Stream: stream, info: s.info}, nil
}

type unchangedPrivateListStream struct {
	jetstream.Stream
	info *jetstream.StreamInfo
}

func (s unchangedPrivateListStream) CachedInfo() *jetstream.StreamInfo { return s.info }

func TestAnUnchangedPrivateListIsListedAgainWithinTenSecondsAfterALostUpdate(t *testing.T) {
	t.Parallel()
	base := time.Now()
	var offset atomic.Int64
	rig := newPrivateRigWith(t, privateRigOptions{now: func() time.Time {
		return base.Add(time.Duration(offset.Load()))
	}})
	rig.makePrivate(t, "OLD")
	kv := rig.private.kv
	stream, err := kv.Streams().Stream(t.Context(), "KV_"+bus.PrivateProjectsBucket)
	if err != nil {
		t.Fatal(err)
	}
	rig.private.kv = bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), unchangedPrivateListStreams{
		JetStream: kv.Streams(), info: stream.CachedInfo(),
	})
	if _, err := rig.bucket.Put("LOST", []byte("private")); err != nil {
		t.Fatal(err)
	}
	for second := 1; second < 10; second++ {
		offset.Store(int64(time.Duration(second) * time.Second))
		rig.read(t)
		if got, known := rig.private.current(); !known || !slices.Equal(got, []string{"OLD"}) {
			t.Fatalf("control at second %d: list = %v, known %t; want the unchanged reading [OLD]", second, got, known)
		}
	}
	offset.Store(int64(10 * time.Second))
	rig.read(t)
	if got, known := rig.private.current(); !known || !slices.Equal(got, []string{"LOST", "OLD"}) {
		t.Fatalf("at ten seconds the lost update is still absent: list = %v, known %t", got, known)
	}
}
