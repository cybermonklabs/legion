package bus

import (
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
)

// legacyOpsNoStream drops exactly the selected method's first operation without
// calling the real handle. Later operations go to that real bucket with every
// argument and option unchanged. Its counters establish the fault and resend;
// only reads of the real bucket below establish the operation's result.
type legacyOpsNoStream struct {
	nats.KeyValue
	method string
	sends  int
}

func (l *legacyOpsNoStream) rejectFirst(method string) bool {
	if method != l.method {
		return false
	}
	l.sends++
	return l.sends == 1
}

func (l *legacyOpsNoStream) PutString(key string, value string) (uint64, error) {
	if l.rejectFirst("PutString") {
		return 0, nats.ErrNoStreamResponse
	}
	return l.KeyValue.PutString(key, value)
}

func (l *legacyOpsNoStream) Create(key string, value []byte) (uint64, error) {
	if l.rejectFirst("Create") {
		return 0, nats.ErrNoStreamResponse
	}
	return l.KeyValue.Create(key, value)
}

func (l *legacyOpsNoStream) Update(key string, value []byte, last uint64) (uint64, error) {
	if l.rejectFirst("Update") {
		return 0, nats.ErrNoStreamResponse
	}
	return l.KeyValue.Update(key, value, last)
}

func (l *legacyOpsNoStream) Delete(key string, opts ...nats.DeleteOpt) error {
	if l.rejectFirst("Delete") {
		return nats.ErrNoStreamResponse
	}
	return l.KeyValue.Delete(key, opts...)
}

func (l *legacyOpsNoStream) Purge(key string, opts ...nats.DeleteOpt) error {
	if l.rejectFirst("Purge") {
		return nats.ErrNoStreamResponse
	}
	return l.KeyValue.Purge(key, opts...)
}

func legacyNoStreamBucket(t *testing.T, bucket string) (KeyValue, nats.JetStreamContext) {
	t.Helper()
	base := withinBucket(t, testnats.URL(t), bucket, func(config *nats.KeyValueConfig) {
		config.History = 8
	})
	js, err := base.Conn().JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the proof's raw stream reader: %v", err)
	}
	if _, err := base.Legacy().Put("sentinel", []byte("untouched")); err != nil {
		t.Fatalf("seed the unrelated key: %v", err)
	}
	return base, js
}

func legacyNoStreamHandle(t *testing.T, base KeyValue, method string) (KeyValue, *legacyOpsNoStream) {
	t.Helper()
	legacy := &legacyOpsNoStream{KeyValue: base.Legacy(), method: method}
	kv := NewKeyValue(legacy, base.WatchHandle(), base.Streams())
	// A delayed stream-info answer must not consume the retry before it can be sent.
	deadline, _ := rowWait(t).Deadline()
	kv.noStreamWait = time.Until(deadline)
	return kv, legacy
}

func legacyNoStreamSeed(t *testing.T, raw nats.KeyValue, key, value string) uint64 {
	t.Helper()
	revision, err := raw.Put(key, []byte(value))
	if err != nil {
		t.Fatalf("seed %s with %q: %v", key, value, err)
	}
	return revision
}

func legacyNoStreamEntry(entry nats.KeyValueEntry, err error, bucket, key, value string, revision uint64) bool {
	return err == nil && entry != nil && entry.Bucket() == bucket && entry.Key() == key &&
		entry.Operation() == nats.KeyValuePut && string(entry.Value()) == value && entry.Revision() == revision
}

func legacyNoStreamSentinel(t *testing.T, base KeyValue) {
	t.Helper()
	entry, err := base.Legacy().Get("sentinel")
	if !legacyNoStreamEntry(entry, err, base.Bucket(), "sentinel", "untouched", 1) {
		t.Fatalf("an operation changed the unrelated key: entry %v, error %v", entry, err)
	}
}

// A legacy PutString whose first send draws "no response from stream" is sent again, and the
// bucket holds its string at the revision it returns.
func TestALegacyPutStringNoStreamTookIsSentAgainAndStored(t *testing.T) {
	t.Parallel()
	base, _ := legacyNoStreamBucket(t, "kv_legacy_no_stream_putstring")
	const key = "putstring.target"
	const value = "putstring\x00payload\nwith UTF-8: \u03bb"
	before := legacyNoStreamSeed(t, base.Legacy(), key, "old value")
	kv, fault := legacyNoStreamHandle(t, base, "PutString")
	revision, writeErr := kv.PutString(key, value)
	entry, readErr := base.Legacy().Get(key)
	if writeErr != nil || fault.sends != 2 || revision != before+1 || !legacyNoStreamEntry(entry, readErr, base.Bucket(), key, value, revision) {
		t.Fatalf("L1 PutString: a no-stream write must store its string at the returned revision: revision %d, write %v, sends %d, entry %v, read %v", revision, writeErr, fault.sends, entry, readErr)
	}
	legacyNoStreamSentinel(t, base)
}

// A legacy Create whose first send draws "no response from stream" is sent again and stored at
// the revision it returns, and a Create over the live key it made, whose first send draws the same
// answer, is still refused and leaves the key's value and revision.
func TestALegacyCreateNoStreamTookIsSentAgainAndStillRefusesALiveKey(t *testing.T) {
	t.Parallel()
	base, _ := legacyNoStreamBucket(t, "kv_legacy_no_stream_create")
	const key = "create.target"
	const value = "created\x00payload"
	kv, fault := legacyNoStreamHandle(t, base, "Create")
	revision, writeErr := kv.Create(key, []byte(value))
	entry, readErr := base.Legacy().Get(key)
	if writeErr != nil || fault.sends != 2 || revision != 2 || !legacyNoStreamEntry(entry, readErr, base.Bucket(), key, value, revision) {
		t.Fatalf("L1 Create: a no-stream create must store its value at the returned revision: revision %d, write %v, sends %d, entry %v, read %v", revision, writeErr, fault.sends, entry, readErr)
	}

	// The same retry path must not turn Create into an unconditional overwrite.
	conflicting, conflictFault := legacyNoStreamHandle(t, base, "Create")
	_, conflict := conflicting.Create(key, []byte("must not replace the created value"))
	kept, keptErr := base.Legacy().Get(key)
	if !IsCASConflict(conflict) || conflictFault.sends != 2 || !legacyNoStreamEntry(kept, keptErr, base.Bucket(), key, value, revision) {
		t.Fatalf("L1 Create conflict: retry must refuse a live key and retain its value/revision: conflict %v, sends %d, entry %v, read %v", conflict, conflictFault.sends, kept, keptErr)
	}
	legacyNoStreamSentinel(t, base)
}

// A legacy Update whose first send draws "no response from stream" is sent again with the last
// revision it was given: at the key's current revision it stores its value, and at a stale one
// the server refuses it and the key keeps its current value and revision.
func TestALegacyUpdateNoStreamTookIsSentAgainWithItsLastRevision(t *testing.T) {
	t.Parallel()
	base, _ := legacyNoStreamBucket(t, "kv_legacy_no_stream_update")
	const key = "update.target"
	const value = "updated\x00payload"
	older := legacyNoStreamSeed(t, base.Legacy(), key, "older")
	current := legacyNoStreamSeed(t, base.Legacy(), key, "current")
	kv, fault := legacyNoStreamHandle(t, base, "Update")
	revision, writeErr := kv.Update(key, []byte(value), current)
	entry, readErr := base.Legacy().Get(key)
	if writeErr != nil || fault.sends != 2 || revision != current+1 || !legacyNoStreamEntry(entry, readErr, base.Bucket(), key, value, revision) {
		t.Fatalf("L1 Update: a no-stream update must store its value at the returned revision: revision %d, write %v, sends %d, entry %v, read %v", revision, writeErr, fault.sends, entry, readErr)
	}

	// A stale, nonzero last argument must survive both sends, not become zero or
	// an unconditional put. The server, not a forwarding record, judges it.
	conflicting, conflictFault := legacyNoStreamHandle(t, base, "Update")
	_, conflict := conflicting.Update(key, []byte("must not replace the updated value"), older)
	kept, keptErr := base.Legacy().Get(key)
	if !IsCASConflict(conflict) || conflictFault.sends != 2 || !legacyNoStreamEntry(kept, keptErr, base.Bucket(), key, value, revision) {
		t.Fatalf("L1 Update last: retry must retain the stale revision and leave the current value/revision: conflict %v, sends %d, entry %v, read %v", conflict, conflictFault.sends, kept, keptErr)
	}
	legacyNoStreamSentinel(t, base)
}

// A legacy Delete whose first send draws "no response from stream" is sent again: it writes a DEL
// marker after the key's revisions and the stream keeps them, and a Delete at a stale
// LastRevision is still refused (legacyNoStreamStaleDeleteOption).
func TestALegacyDeleteNoStreamTookIsSentAgainAndKeepsHistory(t *testing.T) {
	t.Parallel()
	base, js := legacyNoStreamBucket(t, "kv_legacy_no_stream_delete")
	const key = "delete.target"
	older := legacyNoStreamSeed(t, base.Legacy(), key, "older")
	current := legacyNoStreamSeed(t, base.Legacy(), key, "current")
	kv, fault := legacyNoStreamHandle(t, base, "Delete")
	writeErr := kv.Delete(key, nats.LastRevision(current))
	_, readErr := base.Legacy().Get(key)
	marker, markerErr := js.GetLastMsg("KV_"+base.Bucket(), "$KV."+base.Bucket()+"."+key, nats.Context(rowWait(t)))
	oldMessage, oldErr := js.GetMsg("KV_"+base.Bucket(), older, nats.Context(rowWait(t)))
	currentMessage, currentErr := js.GetMsg("KV_"+base.Bucket(), current, nats.Context(rowWait(t)))
	if writeErr != nil || fault.sends != 2 || !errors.Is(readErr, nats.ErrKeyNotFound) ||
		markerErr != nil || marker == nil || marker.Sequence != current+1 || marker.Header.Get("KV-Operation") != "DEL" || len(marker.Data) != 0 ||
		oldErr != nil || oldMessage == nil || string(oldMessage.Data) != "older" ||
		currentErr != nil || currentMessage == nil || string(currentMessage.Data) != "current" {
		t.Fatalf("L1 Delete: a no-stream delete must write DEL and retain prior revisions: write %v, sends %d, get %v, marker %v (%v), old %v (%v), current %v (%v)", writeErr, fault.sends, readErr, marker, markerErr, oldMessage, oldErr, currentMessage, currentErr)
	}
	legacyNoStreamStaleDeleteOption(t, base, js, "Delete")
	legacyNoStreamSentinel(t, base)
}

// A legacy Purge whose first send draws "no response from stream" is sent again: it writes a
// PURGE marker with a subject rollup that removes the key's earlier revisions, and a Purge at a
// stale LastRevision is still refused (legacyNoStreamStaleDeleteOption).
func TestALegacyPurgeNoStreamTookIsSentAgainAndRemovesHistory(t *testing.T) {
	t.Parallel()
	base, js := legacyNoStreamBucket(t, "kv_legacy_no_stream_purge")
	const key = "purge.target"
	older := legacyNoStreamSeed(t, base.Legacy(), key, "older")
	current := legacyNoStreamSeed(t, base.Legacy(), key, "current")
	kv, fault := legacyNoStreamHandle(t, base, "Purge")
	writeErr := kv.Purge(key, nats.LastRevision(current))
	_, readErr := base.Legacy().Get(key)
	marker, markerErr := js.GetLastMsg("KV_"+base.Bucket(), "$KV."+base.Bucket()+"."+key, nats.Context(rowWait(t)))
	_, oldErr := js.GetMsg("KV_"+base.Bucket(), older, nats.Context(rowWait(t)))
	_, currentErr := js.GetMsg("KV_"+base.Bucket(), current, nats.Context(rowWait(t)))
	if writeErr != nil || fault.sends != 2 || !errors.Is(readErr, nats.ErrKeyNotFound) ||
		markerErr != nil || marker == nil || marker.Sequence != current+1 || marker.Header.Get("KV-Operation") != "PURGE" || marker.Header.Get("Nats-Rollup") != "sub" || len(marker.Data) != 0 ||
		!errors.Is(oldErr, nats.ErrMsgNotFound) || !errors.Is(currentErr, nats.ErrMsgNotFound) {
		t.Fatalf("L1 Purge: a no-stream purge must write PURGE and remove prior revisions: write %v, sends %d, get %v, marker %v (%v), old %v, current %v", writeErr, fault.sends, readErr, marker, markerErr, oldErr, currentErr)
	}
	legacyNoStreamStaleDeleteOption(t, base, js, "Purge")
	legacyNoStreamSentinel(t, base)
}

// legacyNoStreamStaleDeleteOption sends method, Delete or Purge, at a stale LastRevision through a
// handle whose first send draws "no response from stream". A valid fence alone cannot detect a
// dropped option: an unfenced delete or purge would succeed too. Both real revisions of the key
// stay intact only if the send after the fault still carries LastRevision, which the server
// judges.
func legacyNoStreamStaleDeleteOption(t *testing.T, base KeyValue, js nats.JetStreamContext, method string) {
	t.Helper()
	const key = "fenced.target"
	older := legacyNoStreamSeed(t, base.Legacy(), key, "fenced older")
	current := legacyNoStreamSeed(t, base.Legacy(), key, "fenced current")
	kv, fault := legacyNoStreamHandle(t, base, method)
	var conflict error
	if method == "Delete" {
		conflict = kv.Delete(key, nats.LastRevision(older))
	} else {
		conflict = kv.Purge(key, nats.LastRevision(older))
	}
	entry, readErr := base.Legacy().Get(key)
	oldMessage, oldErr := js.GetMsg("KV_"+base.Bucket(), older, nats.Context(rowWait(t)))
	if !IsCASConflict(conflict) || fault.sends != 2 ||
		!legacyNoStreamEntry(entry, readErr, base.Bucket(), key, "fenced current", current) ||
		oldErr != nil || oldMessage == nil || string(oldMessage.Data) != "fenced older" {
		t.Fatalf("L1 %s LastRevision: retry must refuse a stale fence without changing value, revision or history: conflict %v, sends %d, entry %v (%v), old %v (%v)", method, conflict, fault.sends, entry, readErr, oldMessage, oldErr)
	}
}
