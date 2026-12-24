package consumernames

import (
	"bytes"
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
)

// laterBy is a Names over live's store whose clock reads d past the real one, so a record the
// bucket wrote a moment ago reads as d old (Selection.Written against Config.Now).
func (l *liveStore) laterBy(owner string, d time.Duration) *Names {
	names := l.names(owner)
	names.cfg.Now = func() time.Time { return time.Now().Add(d) }
	return names
}

// storedTTL is the Nats-TTL of key's last message in the session bucket, as the stream stored it.
func (l *liveStore) storedTTL(t *testing.T, key string) []string {
	t.Helper()
	ctx := context.Background()
	stream, err := l.js.Stream(ctx, "KV_"+SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	msg, err := stream.GetLastMsgForSubject(ctx, "$KV."+SessionBucket+"."+key)
	if err != nil {
		t.Fatalf("read %s's last message: %v", key, err)
	}
	return msg.Header.Values(jetstream.MsgTTLHeader)
}

// Every write of a record, a session's and a listener durable's, carries the Nats-TTL RecordTTL,
// 30 days, and the sentinel none, whether create-bucket or a rewrite wrote it; the bucket the
// session bucket's configuration makes allows a per-message TTL with no subject delete-marker TTL
// and no age. Run with the KVStore that writes no TTL, both records fail; with the
// SessionBucketConfig of nats.go's KeyValueConfig, which allows no per-message TTL, every record
// write is refused (10166).
func TestEveryRecordWriteCarriesTheRecordTTLAndTheSentinelNone(t *testing.T) {
	t.Parallel()
	live := newLiveStore(t, testnats.URL(t), &StoreState{Cutover: CutoverDone, Boundary: 1})
	ctx := context.Background()
	stream, err := live.js.Stream(ctx, "KV_"+SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	if config := stream.CachedInfo().Config; !config.AllowMsgTTL || config.SubjectDeleteMarkerTTL != 0 || config.MaxAge != 0 {
		t.Fatalf("the session bucket allows a per-message TTL %v, with a delete-marker TTL %s and an age %s; want true, 0 and 0",
			config.AllowMsgTTL, config.SubjectDeleteMarkerTTL, config.MaxAge)
	}
	want := []string{"720h0m0s"}
	if RecordTTL.String() != want[0] {
		t.Fatalf("RecordTTL is %s, want 30 days", RecordTTL)
	}
	for _, key := range []string{"ses-1", DurableKey("listener-m1")} {
		if _, err := live.store.Write(ctx, key, Record{Start: 3}, 0); err != nil {
			t.Fatalf("write %s: %v", key, err)
		}
		if got := live.storedTTL(t, key); !slices.Equal(got, want) {
			t.Errorf("the record of %s was stored with the Nats-TTL %q, want %q", key, got, want)
		}
	}
	if got := live.storedTTL(t, SentinelKey); len(got) != 0 {
		t.Errorf("create-bucket's sentinel was stored with the Nats-TTL %q, want none", got)
	}
	state, revision, err := live.store.sentinel(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := live.store.WriteSentinel(ctx, state, revision); err != nil {
		t.Fatal(err)
	}
	if got := live.storedTTL(t, SentinelKey); len(got) != 0 {
		t.Errorf("a rewritten sentinel was stored with the Nats-TTL %q, want none", got)
	}
}

// A record whose last write is more than RecordRenewAge old is written again as it is by its
// owner: the relay's floor write (RecordLastFloor) rewrites it even when the floor it records has
// not moved, and Renew, the listener's renewal of its durable's record, rewrites what Resolve
// read. A Renew that meets a write made since its read is that write's renewal, and no error.
// Controls: at the real clock neither writes anything. Run with the RecordLastFloor that skips an
// unmoved floor whatever the record's age, the floor row fails; with a Renew that never writes,
// the Renew row does.
func TestAStaleRecordIsWrittenAgainByItsOwner(t *testing.T) {
	t.Parallel()
	live := newLiveStore(t, testnats.URL(t), &StoreState{Cutover: CutoverDone, Boundary: 1})
	ctx := context.Background()
	current := FreshName("session")
	record := Record{Current: current, Start: 3, LastFloor: &Floor{Floor: 7, Name: current, StreamID: "names-stream"}}
	written, err := live.store.Write(ctx, "ses-1", record, 0)
	if err != nil {
		t.Fatal(err)
	}
	revisionOf := func(key string) uint64 {
		t.Helper()
		_, revision, err := live.store.Read(ctx, key)
		if err != nil {
			t.Fatalf("read %s: %v", key, err)
		}
		return revision
	}
	if err := live.names("relay").RecordLastFloor(ctx, "ses-1", current, 7, "names-stream"); err != nil {
		t.Fatal(err)
	}
	if got := revisionOf("ses-1"); got != written {
		t.Fatalf("control: the floor write of an unmoved floor at the real clock rewrote the record (revision %d, was %d)", got, written)
	}
	stale := live.laterBy("relay", RecordRenewAge+24*time.Hour)
	if err := stale.RecordLastFloor(ctx, "ses-1", current, 7, "names-stream"); err != nil {
		t.Fatal(err)
	}
	renewed, revision, err := live.store.Read(ctx, "ses-1")
	if err != nil {
		t.Fatal(err)
	}
	if revision == written {
		t.Fatalf("the floor write of a record %s old wrote nothing", RecordRenewAge+24*time.Hour)
	}
	record.Key = "ses-1"
	if before, _ := EncodeRecord(record); !bytes.Equal(mustEncode(t, renewed), before) {
		t.Errorf("the renewal changed the record: %+v, was %+v", renewed, record)
	}

	if _, err := live.store.Write(ctx, "ses-2", Record{Start: 4}, 0); err != nil {
		t.Fatal(err)
	}
	sel, err := live.names("listener").Resolve(ctx, "ses-2")
	if err != nil {
		t.Fatal(err)
	}
	if sel.Written.IsZero() {
		t.Fatal("Resolve answered no write time for a record of the KV store")
	}
	if kept, err := live.names("listener").Renew(ctx, sel); err != nil || kept.Revision != sel.Revision || revisionOf("ses-2") != sel.Revision {
		t.Fatalf("control: Renew at the real clock = revision %d, %v; want nothing written at %d", kept.Revision, err, sel.Revision)
	}
	later := live.laterBy("listener", RecordRenewAge+24*time.Hour)
	sel, err = later.Resolve(ctx, "ses-2")
	if err != nil {
		t.Fatal(err)
	}
	next, err := later.Renew(ctx, sel)
	if err != nil {
		t.Fatal(err)
	}
	if next.Revision == sel.Revision || revisionOf("ses-2") != next.Revision {
		t.Fatalf("Renew of a stale record wrote nothing: revision %d, was %d", next.Revision, sel.Revision)
	}

	sel, err = later.Resolve(ctx, "ses-2")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := live.store.Write(ctx, "ses-2", Record{Start: 5}, sel.Revision); err != nil {
		t.Fatal(err)
	}
	if kept, err := later.Renew(ctx, sel); err != nil || kept.Revision != sel.Revision {
		t.Fatalf("Renew over a record another write changed = revision %d, %v; want no error and the selection as it read it", kept.Revision, err)
	}
}

// mustEncode is record's JSON as the store writes it.
func mustEncode(t *testing.T, record Record) []byte {
	t.Helper()
	data, err := EncodeRecord(record)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// A record the bucket dropped at its TTL is a key never written, so the session's next Ensure
// takes the first-create path, which INFRA-4015's spec allows for a session whose record is
// missing: the planted record names a current the server does not hold and a start of 5, and
// once its 1-second TTL has passed, Ensure creates a fresh consumer at the first-create rule's 20
// (below the boundary, 100). The control is the same record while it lives, which Ensure creates
// again at the start it proves, 5. Run with the bucket of nats.go's KeyValueConfig, the planted
// write is refused; with a bucket that keeps a delete marker at expiry (a subject delete-marker
// TTL), the key reads deleted and Ensure is refused.
func TestAnExpiredRecordTakesTheFirstCreatePath(t *testing.T) {
	t.Parallel()
	live := newLiveStore(t, testnats.URL(t), &StoreState{Cutover: CutoverDone, Boundary: 100})
	ctx := context.Background()
	names := live.names("p1")
	plant := func(key string, ttl time.Duration) {
		t.Helper()
		if _, err := live.store.put(ctx, key, mustEncode(t, Record{Key: key, Current: FreshName("session"), Start: 5}), 0, ttl); err != nil {
			t.Fatalf("plant %s: %v", key, err)
		}
	}
	plant("ses-live", RecordTTL)
	sel, _, err := names.Ensure(ctx, "ses-live", CreateRequest{Create: live.family.create("ses-live"), First: first(20)})
	if err != nil || sel.Record.Start != 5 {
		t.Fatalf("control: Ensure of a live record whose current is gone = start %d, %v; want the start it proves, 5", sel.Record.Start, err)
	}

	plant("ses-x", time.Second)
	deadline := time.Now().Add(time.Minute)
	for {
		_, _, err := live.store.Read(ctx, "ses-x")
		if errors.Is(err, ErrNoRecord) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the record planted with a 1-second TTL still reads %v after a minute", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	sel, created, err := names.Ensure(ctx, "ses-x", CreateRequest{Create: live.family.create("ses-x"), First: first(20)})
	if err != nil || !created || sel.Record.Start != 20 {
		t.Fatalf("Ensure after the record expired = start %d, created %v, %v; want a first create at 20", sel.Record.Start, created, err)
	}
}

// The longest record the families write fits MaxRecordBytes, the value bound the topology row's
// record size states, and the KV store writes and reads it back as it was: a listener durable's
// key at its longest (a 223-byte machine id of bytes DurableKey escapes, 686 bytes), every name at
// the server's 255 bytes, an owner of a 232-byte durable, a 64-byte host and a 7-digit pid, the
// most retired names (MaxRetired), each abandoned, a replace in flight, a last floor and a restore,
// every number and time at its widest. A record over the bound is refused (ErrRecordTooLarge) and
// nothing is written; and a retirement past MaxRetired drops the oldest name and its abandoned
// entry. Run with the Write that refuses no length, the oversized row fails; with the retire that
// keeps every name, the cap row does.
func TestTheLongestRecordFitsTheRecordBound(t *testing.T) {
	t.Parallel()
	live := newLiveStore(t, testnats.URL(t), &StoreState{Cutover: CutoverDone, Boundary: 1})
	ctx := context.Background()
	durable := "listener-" + strings.Repeat("#", 223)
	key := DurableKey(durable)
	if len(key) != 686 || len(FreshName(durable)) != 255 {
		t.Fatalf("the longest durable's key is %d bytes and its name %d, want 686 and 255", len(key), len(FreshName(durable)))
	}
	widest := time.Date(9999, 12, 31, 23, 59, 59, 999999999, time.FixedZone("", 5*3600+30*60))
	record := Record{
		Key:     key,
		Current: FreshName(durable),
		Op: &Op{Kind: OpReplace, Owner: durable + "/" + strings.Repeat("h", 64) + "/4194304", Candidate: FreshName(durable), Old: FreshName(durable),
			FloorRecorded: true, StartPending: true, CreateWithin: time.Duration(math.MaxInt64), Native: NativeNew, ReservedAt: widest},
		Start:     math.MaxUint64,
		LastFloor: &Floor{Floor: math.MaxUint64, Name: FreshName(durable), StreamID: strings.Repeat("S", 22)},
		Restore:   &Restore{Target: FreshName(durable), Start: math.MaxUint64, Phase: strings.Repeat("p", 32)},
	}
	for range MaxRetired {
		record = record.abandon(FreshName(durable), widest)
	}
	data := mustEncode(t, record)
	t.Logf("the longest record is %d bytes of %d", len(data), MaxRecordBytes)
	if len(data) > MaxRecordBytes {
		t.Fatalf("the longest record is %d bytes, over MaxRecordBytes %d", len(data), MaxRecordBytes)
	}
	revision, err := live.store.Write(ctx, key, record, 0)
	if err != nil {
		t.Fatalf("write the longest record: %v", err)
	}
	read, _, err := live.store.Read(ctx, key)
	if err != nil || !bytes.Equal(mustEncode(t, read), data) {
		t.Fatalf("the longest record read back as %+v, %v", read, err)
	}

	oversized := record
	oversized.Restore = &Restore{Target: record.Restore.Target, Start: 1, Phase: strings.Repeat("p", MaxRecordBytes)}
	if _, err := live.store.Write(ctx, key, oversized, revision); !errors.Is(err, ErrRecordTooLarge) || IsSelectionStateLost(err) {
		t.Fatalf("the write of a record over MaxRecordBytes = %v, want ErrRecordTooLarge and no lost state", err)
	}
	if _, after, err := live.store.Read(ctx, key); err != nil || after != revision {
		t.Fatalf("the refused write changed the key: revision %d, %v; want %d", after, err, revision)
	}

	oldest := record.Retired[0]
	capped := record.abandon(FreshName(durable), widest)
	if len(capped.Retired) != MaxRetired || slices.Contains(capped.Retired, oldest) || len(capped.Abandoned) != MaxRetired {
		t.Fatalf("a retirement past the cap keeps %d retired and %d abandoned names, the oldest among them %v; want %d each, the oldest dropped",
			len(capped.Retired), len(capped.Abandoned), slices.Contains(capped.Retired, oldest), MaxRetired)
	}
	if _, err := EncodeRecord(capped); err != nil {
		t.Fatalf("the capped record is one no store writes: %v", err)
	}
}

// The relay's renewal while a session's pull runs (RenewRecord) writes a record whose last write
// is more than RecordRenewAge old again as it is, with nothing else changed and no floor given,
// and writes nothing at the real clock or for a key never written. Run with a RenewRecord that
// renews nothing, the stale row fails.
func TestTheRelaysRenewalWhileItsPullRunsWritesOnlyAStaleRecord(t *testing.T) {
	t.Parallel()
	live := newLiveStore(t, testnats.URL(t), &StoreState{Cutover: CutoverDone, Boundary: 1})
	ctx := context.Background()
	current := FreshName("session")
	record := Record{Key: "ses-1", Current: current, Start: 3, LastFloor: &Floor{Floor: 7, Name: current, StreamID: "names-stream"}}
	written, err := live.store.Write(ctx, "ses-1", record, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := live.names("relay").RenewRecord(ctx, "ses-1"); err != nil {
		t.Fatal(err)
	}
	if _, revision, err := live.store.Read(ctx, "ses-1"); err != nil || revision != written {
		t.Fatalf("control: the renewal at the real clock = revision %d, %v; want nothing written at %d", revision, err, written)
	}
	stale := live.laterBy("relay", RecordRenewAge+24*time.Hour)
	if err := stale.RenewRecord(ctx, "ses-1"); err != nil {
		t.Fatal(err)
	}
	renewed, revision, err := live.store.Read(ctx, "ses-1")
	if err != nil || revision == written || !bytes.Equal(mustEncode(t, renewed), mustEncode(t, record)) {
		t.Fatalf("the renewal of a stale record = %+v at revision %d, %v; want the record as it was at a new revision (was %d)", renewed, revision, err, written)
	}
	if got := live.storedTTL(t, "ses-1"); !slices.Equal(got, []string{RecordTTL.String()}) {
		t.Errorf("the renewed record was stored with the Nats-TTL %q, want %s", got, RecordTTL)
	}
	if err := stale.RenewRecord(ctx, "ses-never"); err != nil {
		t.Fatalf("the renewal of a key never written = %v, want nothing done", err)
	}
	if _, _, err := live.store.Read(ctx, "ses-never"); !errors.Is(err, ErrNoRecord) {
		t.Fatalf("the renewal of a key never written wrote it: %v", err)
	}
}
