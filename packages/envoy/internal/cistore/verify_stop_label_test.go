package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// afterLeaderKV is a legacy handle whose reads from the stream's leader (bus.LeaderReads) go
// through leader, the bucket's own handle: before runs ahead of each such read, and after once
// each read has answered.
type afterLeaderKV struct {
	natsgo.KeyValue
	leader        bus.KeyValue
	before, after func(key string)
}

func (kv *afterLeaderKV) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	if kv.before != nil {
		kv.before(key)
	}
	entry, err := kv.leader.NewestFromLeader(ctx, key)
	if kv.after != nil {
		kv.after(key)
	}
	return entry, err
}

// CarriesHead labels the stop it answers with the stream it read before its leader read of the
// record, so a bucket deleted and created again just after that leader read, whose new stream
// holds the same stopped record at the same revision, cannot be cleared by the old read: the
// clear meets the old stream's identity and refuses. A reader that takes the stream after the
// leader read labels the old stop with the new stream, and its clear empties the new stream's stop.
func TestCarriesHeadLabelsItsStopWithTheStreamReadBeforeTheLeaderRead(t *testing.T) {
	h := retiringHead(t, time.Hour, 0)
	stopped, _ := h.retire(t)
	h.deleteRequest(t)
	_, oldRevision := recordRunsStored(t, h.s)
	if oldRevision < 2 {
		t.Fatalf("the stopped record is at revision %d; the schedule needs one past 1 to pad the new stream", oldRevision)
	}
	base := h.writer.store.kv()
	oldStream := streamOf(t, h.writer)
	body, err := json.Marshal(stopped)
	if err != nil {
		t.Fatalf("encode the stopped record: %v", err)
	}
	js, err := h.conn.JetStream()
	if err != nil {
		t.Fatalf("bind JetStream: %v", err)
	}
	recreated := false
	var madeRevision uint64
	wrapped := &afterLeaderKV{KeyValue: base.Legacy(), leader: base, after: func(key string) {
		if key != verifyRecordKey || recreated {
			return
		}
		recreated = true
		if err := js.DeleteKeyValue(bus.CIStateBucket); err != nil {
			t.Fatalf("delete the bucket after the leader read: %v", err)
		}
		kv := testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{
			Bucket: bus.CIStateBucket, Replicas: 1, Storage: natsgo.FileStorage, TTL: time.Hour,
		})
		for i := uint64(1); i < oldRevision; i++ {
			if _, err := kv.Put("padding", []byte("{}")); err != nil {
				t.Fatalf("pad the new stream: %v", err)
			}
		}
		if madeRevision, err = kv.Put(verifyRecordKey, body); err != nil {
			t.Fatalf("store the same stop in the new stream: %v", err)
		}
	}}
	h.writer.store.kv = func() bus.KeyValue {
		return bus.NewKeyValue(wrapped, base.WatchHandle(), base.Streams())
	}

	carriage, readErr := h.writer.CarriesHead(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA)

	if !recreated {
		t.Fatal("the schedule never replaced the bucket after the leader read: the case tested nothing")
	}
	if madeRevision != oldRevision {
		t.Fatalf("the new stream holds the stop at revision %d, want the old %d", madeRevision, oldRevision)
	}
	h.writer.store.kv = func() bus.KeyValue { return base }
	stream, err := base.ReadStreamState(testnats.Context(t))
	if err != nil || stream.Created.UnixNano() == oldStream {
		t.Fatalf("the schedule did not establish a new stream: %+v, %v", stream, err)
	}
	if readErr != nil || !carriage.Stopped {
		t.Fatalf("CarriesHead answered %+v, %v, want a stopped carriage and no error: the case tested no clear", carriage, readErr)
	}
	cleared, err := h.writer.ClearVerifyStop(t.Context(), verifyHead, carriage.Stop, carriage.Stream)
	if cleared {
		t.Fatalf("the stop read before the recreation cleared the new stream's stop: stream %d (old %d, new %d), stop %+v",
			carriage.Stream, oldStream, stream.Created.UnixNano(), carriage.Stop)
	}
	if err != nil && !errors.Is(err, errStreamChanged) {
		t.Fatalf("the clear failed with %v, want a refusal", err)
	}
	after, revision, held := heldRecord(t, h.s)
	if !held || revision != madeRevision || !reflect.DeepEqual(after, stopped) {
		t.Fatalf("the new stream's stop changed: %+v at %d (held %v), want %+v at %d", after, revision, held, stopped, madeRevision)
	}
}
