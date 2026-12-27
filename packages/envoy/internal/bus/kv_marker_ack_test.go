//go:build unix

package bus

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestDeleteWithHeaderAckReturnsStoredMarkerRevision(t *testing.T) {
	for _, present := range []bool{false, true} {
		name := "absent_at_zero"
		if present {
			name = "present_at_read_revision"
		}
		t.Run(name, func(t *testing.T) {
			_, kv := leaderReadBucket(t, "marker_ack_"+name)
			ctx := testwait.Context(t)
			const key = "role-marked"
			var read uint64
			if present {
				var err error
				read, err = kv.Put(key, []byte("holder"))
				if err != nil {
					t.Fatal(err)
				}
			}
			header := nats.Header{
				"Envoy-Holder-Epoch": {"1764758400000123"},
				"Envoy-Future":       {"first", "second"},
				"KV-Operation":       {"PUT"},
			}
			before := nats.Header{
				"Envoy-Holder-Epoch": {"1764758400000123"},
				"Envoy-Future":       {"first", "second"},
				"KV-Operation":       {"PUT"},
			}
			ack, err := kv.DeleteWithHeaderAck(ctx, key, read, header)
			if err != nil || ack <= read {
				t.Fatalf("DeleteWithHeaderAck = %d, %v; want an acknowledged revision after %d", ack, err, read)
			}
			stored, err := kv.ReadFromLeader(ctx, key)
			if err != nil || stored.Kind != LeaderMarker || stored.Revision != ack || len(stored.Value) != 0 {
				t.Fatalf("stored marker = %+v, %v; want empty marker at acknowledgement %d", stored, err, ack)
			}
			if stored.Header.Get("KV-Operation") != "DEL" || stored.Header.Get("Envoy-Holder-Epoch") != "1764758400000123" || !reflect.DeepEqual(stored.Header["Envoy-Future"], []string{"first", "second"}) {
				t.Fatalf("stored marker headers = %v", stored.Header)
			}
			if !reflect.DeepEqual(header, before) {
				t.Fatalf("caller headers changed: %v, want %v", header, before)
			}
			for _, stale := range []uint64{read, 0} {
				revision, err := kv.DeleteWithHeaderAck(ctx, key, stale, nil)
				if revision != 0 || !IsCASConflict(err) {
					t.Fatalf("stale marker at %d = %d, %v; want no acknowledgement and CAS refusal", stale, revision, err)
				}
			}
			after, err := kv.ReadFromLeader(ctx, key)
			if err != nil || after.Revision != ack {
				t.Fatalf("stale writes changed marker: %+v, %v; want revision %d", after, err, ack)
			}
		})
	}
}

func TestDeleteWithHeaderAckDoesNotRecoverALostAcknowledgement(t *testing.T) {
	uri, observer := leaderReadBucket(t, "marker_ack_lost")
	proxy := testnats.StartProxy(t, uri)
	writer, err := Connect([]string{proxy.URL()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(writer.Close)
	kv, err := OpenKeyValue(testwait.Context(t), writer.Connection(), writer.JS(), observer.Bucket())
	if err != nil {
		t.Fatal(err)
	}
	info, err := observer.Streams().Stream(testwait.Context(t), "KV_"+observer.Bucket())
	if err != nil {
		t.Fatal(err)
	}
	state, err := info.Info(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	held := proxy.WithholdPublishAck("KV_"+observer.Bucket(), state.State.LastSeq+1)
	t.Cleanup(held.Release)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	type answer struct {
		revision uint64
		err      error
	}
	answered := make(chan answer, 1)
	go func() {
		revision, err := kv.DeleteWithHeaderAck(ctx, "role-lost", 0, nil)
		answered <- answer{revision, err}
	}()
	select {
	case <-held.Held():
	case got := <-answered:
		t.Fatalf("marker returned before its real stored acknowledgement was withheld: %+v", got)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	cancel()
	got := testwait.Receive(t, "the marker with an unknown acknowledgement to return", answered)
	if got.err == nil || got.revision != 0 {
		t.Fatalf("lost acknowledgement = %d, %v; want error and no revision", got.revision, got.err)
	}
	stored, err := observer.ReadFromLeader(testwait.Context(t), "role-lost")
	if err != nil || stored.Kind != LeaderMarker || stored.Revision != state.State.LastSeq+1 {
		t.Fatalf("the unknown write was not stored exactly once: %+v, %v", stored, err)
	}
}

type markerErrorOnlyDeletes struct {
	nats.KeyValue
	calls int
}

func (kv *markerErrorOnlyDeletes) DeleteWithHeader(_ context.Context, key string, revision uint64, _ nats.Header) error {
	kv.calls++
	return kv.KeyValue.Delete(key, nats.LastRevision(revision))
}

func TestDeleteWithHeaderAckRefusesErrorOnlyLegacyImplementation(t *testing.T) {
	_, kv := leaderReadBucket(t, "marker_ack_legacy")
	revision, err := kv.Put("role-legacy", []byte("holder"))
	if err != nil {
		t.Fatal(err)
	}
	legacy := &markerErrorOnlyDeletes{KeyValue: kv.Legacy()}
	kv.legacy = legacy
	ack, err := kv.DeleteWithHeaderAck(testwait.Context(t), "role-legacy", revision, nil)
	if err == nil || ack != 0 || legacy.calls != 0 {
		t.Fatalf("error-only implementation = %d, %v, %d calls; want refusal before writing", ack, err, legacy.calls)
	}
	if err := kv.DeleteWithHeader(testwait.Context(t), "role-legacy", revision, nil); err != nil || legacy.calls != 1 {
		t.Fatalf("existing DeleteWithHeader = %v, %d calls; want legacy behavior unchanged", err, legacy.calls)
	}
}

func TestDeleteWithHeaderAckKeepsRefusedInputsUnwritten(t *testing.T) {
	_, kv := leaderReadBucket(t, "marker_ack_refused")
	for _, key := range []string{"role..bad", "role:bad"} {
		ack, err := kv.DeleteWithHeaderAck(testwait.Context(t), key, 0, nil)
		if err == nil || ack != 0 || !errors.Is(err, ErrRefused) {
			t.Errorf("invalid marker key %q = %d, %v; want refusal and no acknowledgement", key, ack, err)
		}
	}
	ctx, cancel := context.WithCancel(testwait.Context(t))
	cancel()
	ack, err := kv.DeleteWithHeaderAck(ctx, "role-canceled", 0, nil)
	if !errors.Is(err, context.Canceled) || ack != 0 {
		t.Fatalf("canceled marker = %d, %v; want cancellation and no acknowledgement", ack, err)
	}
	stored, err := kv.ReadFromLeader(testwait.Context(t), "role-canceled")
	if err != nil || stored.Kind != LeaderAbsent {
		t.Fatalf("canceled marker changed storage: %+v, %v", stored, err)
	}
}
