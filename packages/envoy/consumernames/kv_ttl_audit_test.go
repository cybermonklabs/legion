package consumernames

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
)

// The TTL audit reads every key of the session bucket and names each session's and listener
// durable's record whose last message the stream keeps for good: one written with no Nats-TTL, as
// an older build wrote every record, one whose Nats-TTL is "never", and a delete marker written
// with none. It counts the sentinel and the barrier as the system keys they are and a dotted key no
// writer makes as another key, and passes a record written with RecordTTL. RewriteWithTTL then gives
// each named record RecordTTL at the revision the audit read, keeping its value and, for the
// marker, its KV-Operation, so a second audit names none; a rewrite at a revision written since is
// ErrConflict and writes nothing, the sentinel is refused as no record's key, and a bucket that
// does not exist is Absent. Run with an audit that reads no header every planted record passes;
// with a rewrite that drops the marker's KV-Operation the marker row fails; with an unconditional
// rewrite the conflict row does.
func TestTheTTLAuditNamesEachUntimedRecordAndTheRewriteGivesItTheTTL(t *testing.T) {
	t.Parallel()
	live := newLiveStore(t, testnats.URL(t), &StoreState{Cutover: CutoverDone, Boundary: 1})
	ctx := context.Background()
	untimed := func(key string) {
		t.Helper()
		if _, err := live.store.put(ctx, key, mustEncode(t, Record{Key: key, Start: 4}), 0, 0); err != nil {
			t.Fatalf("plant %s with no TTL: %v", key, err)
		}
	}
	if _, err := live.store.put(ctx, HoldBarrierKey, []byte("hold-1"), 0, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := live.store.Write(ctx, "ses-live", Record{Start: 3}, 0); err != nil {
		t.Fatal(err)
	}
	untimed("ses-old")
	untimed(DurableKey("listener-old"))
	untimed("ses-gone")
	never := &natsgo.Msg{Subject: live.store.subject("ses-never"), Header: natsgo.Header{}, Data: mustEncode(t, Record{Key: "ses-never", Start: 6})}
	never.Header.Set(jetstream.MsgTTLHeader, "never")
	if _, err := live.js.PublishMsg(ctx, never); err != nil {
		t.Fatalf("plant ses-never with the Nats-TTL never: %v", err)
	}
	kv, err := live.js.KeyValue(ctx, SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	if err := kv.Delete(ctx, "ses-gone"); err != nil {
		t.Fatalf("delete ses-gone with a marker of no TTL: %v", err)
	}
	if _, err := live.store.put(ctx, "x.y", []byte("{}"), 0, 0); err != nil {
		t.Fatal(err)
	}

	audit, err := live.store.AuditTTL(ctx)
	if err != nil {
		t.Fatalf("the audit: %v", err)
	}
	keys := func(stored []StoredKey) []string {
		var out []string
		for _, k := range stored {
			out = append(out, k.Key)
		}
		return out
	}
	if want := []string{DurableKey("listener-old"), "ses-gone", "ses-never", "ses-old"}; !slices.Equal(keys(audit.Untimed), want) {
		t.Fatalf("the audit named %v untimed, want %v", keys(audit.Untimed), want)
	}
	if want := []string{SentinelKey, HoldBarrierKey}; !slices.Equal(keys(audit.System), want) {
		t.Errorf("the audit read the system keys %v, want %v", keys(audit.System), want)
	}
	if !slices.Equal(keys(audit.Other), []string{"x.y"}) {
		t.Errorf("the audit read the other keys %v, want [x.y]", keys(audit.Other))
	}
	if audit.Absent || audit.Counts[KindSession] != 4 || audit.Counts[KindDurable] != 1 {
		t.Errorf("the audit read absent %v, %d session records and %d durable records; want present, 4 and 1",
			audit.Absent, audit.Counts[KindSession], audit.Counts[KindDurable])
	}
	if marker := audit.Untimed[1]; marker.Marker != kvDelete {
		t.Errorf("the audit read ses-gone's marker as %q, want %s", marker.Marker, kvDelete)
	}
	stream, err := live.js.Stream(ctx, "KV_"+SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	values := map[string][]byte{}
	for _, k := range audit.Untimed {
		msg, err := stream.GetLastMsgForSubject(ctx, live.store.subject(k.Key))
		if err != nil {
			t.Fatal(err)
		}
		values[k.Key] = msg.Data
	}

	for _, k := range audit.Untimed {
		if _, err := live.store.RewriteWithTTL(ctx, k.Key, k.Revision); err != nil {
			t.Fatalf("rewrite %s at revision %d: %v", k.Key, k.Revision, err)
		}
		if got := live.storedTTL(t, k.Key); !slices.Equal(got, []string{RecordTTL.String()}) {
			t.Errorf("the rewrite of %s stored the Nats-TTL %q, want %s", k.Key, got, RecordTTL)
		}
		msg, err := stream.GetLastMsgForSubject(ctx, live.store.subject(k.Key))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(msg.Data, values[k.Key]) || msg.Header.Get(kvOperationHeader) != k.Marker {
			t.Errorf("the rewrite of %s stored the value %q with KV-Operation %q, want %q with %q",
				k.Key, msg.Data, msg.Header.Get(kvOperationHeader), values[k.Key], k.Marker)
		}
	}
	again, err := live.store.AuditTTL(ctx)
	if err != nil || len(again.Untimed) != 0 {
		t.Fatalf("the audit after the rewrites named %v untimed (%v), want none", keys(again.Untimed), err)
	}

	old := audit.Untimed[3]
	if _, err := live.store.RewriteWithTTL(ctx, old.Key, old.Revision); !errors.Is(err, ErrConflict) {
		t.Errorf("a rewrite of %s at the revision written since = %v, want ErrConflict", old.Key, err)
	}
	if _, err := live.store.RewriteWithTTL(ctx, SentinelKey, audit.System[0].Revision); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("a rewrite of the sentinel = %v, want ErrInvalidKey", err)
	}
	if got := live.storedTTL(t, SentinelKey); len(got) != 0 {
		t.Errorf("the sentinel carries the Nats-TTL %q after the refused rewrite, want none", got)
	}
	absent, err := newKVStore("envoy_session_consumers_absent", ConnRequester{live.conn}).AuditTTL(ctx)
	if err != nil || !absent.Absent {
		t.Errorf("the audit of a bucket that does not exist = absent %v, %v; want absent and no error", absent.Absent, err)
	}
}
