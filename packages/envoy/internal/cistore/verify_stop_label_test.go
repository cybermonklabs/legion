package cistore

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

type afterLeaderKV struct {
	natsgo.KeyValue
	leader bus.KeyValue
	after  func(key string)
}

func (kv *afterLeaderKV) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	entry, err := kv.leader.NewestFromLeader(ctx, key)
	kv.after(key)
	return entry, err
}

func TestReadHeadLabelsItsStopWithTheStreamReadBeforeTheLeaderRead(t *testing.T) {
	t.Parallel()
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
	js, err := h.conn.JetStream(testnats.MaxWait(t))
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

	record, readErr := h.writer.ReadHead(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA)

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
	if readErr != nil || !record.Stopped || record.Stream != oldStream {
		t.Fatalf("ReadHead = %+v (%v), want the old stream's stop labelled with stream %d, not with the new one, %d",
			record.Carriage, readErr, oldStream, stream.Created.UnixNano())
	}
}
