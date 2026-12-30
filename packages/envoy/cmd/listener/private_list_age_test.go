package main

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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

func TestAnUnchangedPrivateListIsListedAgainAfterALostUpdate(t *testing.T) {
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
	for age := time.Second; age < bus.PrivateProjectsListedFor; age += time.Second {
		offset.Store(int64(age))
		rig.read(t)
		if got, known := rig.private.current(); !known || !slices.Equal(got, []string{"OLD"}) {
			t.Fatalf("control at %s: list = %v, known %t; want the unchanged reading [OLD]", age, got, known)
		}
	}
	offset.Store(int64(bus.PrivateProjectsListedFor))
	rig.read(t)
	if got, known := rig.private.current(); !known || !slices.Equal(got, []string{"LOST", "OLD"}) {
		t.Fatalf("at %s the lost update is still absent: list = %v, known %t", bus.PrivateProjectsListedFor, got, known)
	}
}

func TestARefusedReadOfThePrivateProjectsIsAskedAgainOnlyAfterAMinute(t *testing.T) {
	t.Parallel()
	if privateProjectsRefusalBackoff != time.Minute {
		t.Fatalf("privateProjectsRefusalBackoff = %s, want a minute", privateProjectsRefusalBackoff)
	}
	seed, public := testnats.User(t)
	server := testnats.StartNkeyGranted(t, public, "_INBOX.>")
	client, err := bus.Connect([]string{server.URL}, bus.WithEnvironment(testnats.SeedOnly(seed)))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	cid, err := conn.GetClientID()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	copied := newPrivateProjects(func() *natsgo.Conn { return conn }, logging.New("test"))
	copied.now = func() time.Time { return now }
	refused := func() int { return refusedBucketReads(server.Log(), cid, bus.PrivateProjectsBucket) }
	copied.refresh(t.Context())
	testwait.Eventually(t, "the first refused read in the server's trace", func() bool { return refused() >= 1 })
	if got := refused(); got != 1 {
		t.Fatalf("the first read was refused %d times, want once", got)
	}
	if projects, ok := copied.current(); ok {
		t.Errorf("the refused copy acts on %v, want no list", projects)
	}
	now = now.Add(privateProjectsRefusalBackoff - time.Second)
	copied.refresh(t.Context())
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	if got := refused(); got != 1 {
		t.Errorf("a second short of the minute the server refused %d reads, want 1", got)
	}
	now = now.Add(2 * time.Second)
	before := refused()
	copied.refresh(t.Context())
	testwait.Eventually(t, "a refused read past the minute", func() bool { return refused() > before })
	if got := refused(); got != 2 {
		t.Errorf("past the minute the server refused %d reads in all, want 2", got)
	}
}
