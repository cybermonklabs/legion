package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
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

type refusedPrivateListStreams struct {
	jetstream.JetStream
	err         error
	reads       *atomic.Int32
	budgetSpent bool
}

func (s refusedPrivateListStreams) Stream(ctx context.Context, _ string) (jetstream.Stream, error) {
	s.reads.Add(1)
	if s.budgetSpent {
		<-ctx.Done()
	}
	return nil, s.err
}

func TestAPrivateListReadRefusedWhereAnotherSendCouldHaveDrawnTheRefusalKeepsTheListAndStartsNoBackoff(t *testing.T) {
	t.Parallel()
	subject := "$JS.API.STREAM.INFO.KV_" + bus.PrivateProjectsBucket
	for _, row := range []struct {
		name        string
		err         error
		denied      bool
		budgetSpent bool
	}{
		{"a read refused where another send could have drawn the refusal", fmt.Errorf("%w: %w", fmt.Errorf("bus: %w to %q: %w: nats: permissions violation: Permissions Violation for Publish to %q",
			bus.ErrPublishUncertain, subject, bus.ErrPublishUnconfirmed, subject), context.DeadlineExceeded), false, true},
		{"control: a read the grant denies", fmt.Errorf("bus: %w to %q: %w", bus.ErrPublishDenied, subject, natsgo.ErrPermissionViolation), true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRigWith(t, privateRigOptions{})
			rig.makePrivate(t, "OLD")
			var reads atomic.Int32
			kv := rig.private.kv
			rig.private.kv = bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), refusedPrivateListStreams{JetStream: kv.Streams(), err: row.err, reads: &reads, budgetSpent: row.budgetSpent})
			refresh := func() {
				ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
				defer cancel()
				rig.private.refresh(ctx)
			}
			refresh()
			if got, known := rig.private.current(); known == row.denied || !row.denied && !slices.Equal(got, []string{"OLD"}) {
				t.Fatalf("after a read that failed with %v the list is %v, known %t; want [OLD] kept unless the grant denied the read", row.err, got, known)
			}
			rig.private.mu.Lock()
			backoff, lastErr := rig.private.refusedOn != nil, rig.private.lastErr
			rig.private.mu.Unlock()
			if backoff != row.denied || !errors.Is(lastErr, row.err) {
				t.Fatalf("after a read that failed with %v the reads back off: %t, with the failure %v; want a backoff only where the grant denied the read, and the failure kept", row.err, backoff, lastErr)
			}
			refresh()
			want := int32(2)
			if row.denied {
				want = 1
			}
			if got := reads.Load(); got != want {
				t.Fatalf("two refreshes after a read that failed with %v read the list %d times, want %d", row.err, got, want)
			}
		})
	}
}
