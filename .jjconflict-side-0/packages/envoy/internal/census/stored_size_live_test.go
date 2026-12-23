//go:build natslive

package census

import (
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// The stored sizes the census term charges for each record (packages/envoy/deploy/README.md,
// "Capturing the absence census"): the file store's bytes for the record's subject, the headers
// its write sends with every sequence at twenty decimal digits, and its largest value.
const (
	stateStoredBytes = 434
	clockStoredBytes = 355
)

// A census record written through the producer's own write path at its largest value grows the
// bucket's stream by no more than the stored size the census term charges for it. A header of the
// write that names a sequence is charged at twenty digits, the longest uint64, and the test's
// sequences are shorter, so each is widened to twenty before the comparison. The read back is a
// direct get, whose answer adds headers of its own (Nats-Sequence among them) that are not stored,
// so only the write's own sequence headers are widened.
func TestACensusRecordStoresWithinItsStatedSize(t *testing.T) {
	t.Parallel()
	store, _ := knownBucket(t, natsgo.KeyValueConfig{History: 1, TTL: 30 * 24 * time.Hour, Storage: natsgo.FileStorage})
	ctx := t.Context()
	kv, err := store.handle()
	if err != nil {
		t.Fatal(err)
	}
	stream, err := kv.Streams().Stream(ctx, "KV_"+kv.Bucket())
	if err != nil {
		t.Fatal(err)
	}
	streamBytes := func() uint64 {
		t.Helper()
		info, err := stream.Info(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if info.Config.Storage != jetstream.FileStorage {
			t.Fatalf("the bucket's stream stores on %s, want the file store production uses", info.Config.Storage)
		}
		return info.State.Bytes
	}
	within := func(name, key string, grew uint64, bound int) {
		t.Helper()
		stored, err := stream.GetLastMsgForSubject(ctx, "$KV."+kv.Bucket()+"."+key)
		if err != nil {
			t.Fatalf("read the stored %s record: %v", name, err)
		}
		widened := grew
		for _, field := range []string{jetstream.ExpectedLastSeqHeader, jetstream.ExpectedLastSubjSeqHeader} {
			for _, value := range stored.Header.Values(field) {
				if _, err := strconv.ParseUint(value, 10, 64); err != nil {
					t.Fatalf("the stored %s record's header %s holds %q, not a sequence", name, field, value)
				}
				widened += uint64(len(strconv.FormatUint(^uint64(0), 10)) - len(value))
			}
		}
		t.Logf("%s record: the stream grew %d bytes, %d with each sequence at twenty digits; headers %v", name, grew, widened, stored.Header)
		if widened > uint64(bound) {
			t.Fatalf("the %s record stores %d bytes with each sequence at twenty digits, over the %d bytes the census term charges", name, widened, bound)
		}
	}

	before := streamBytes()
	clock, err := store.writeClock(ctx, 0, largestClock())
	if err != nil {
		t.Fatal(err)
	}
	within("clock", clockKey, streamBytes()-before, clockStoredBytes)

	before = streamBytes()
	key := sessionKey("largest")
	if err := store.put(ctx, clock.Revision, key, largestState()); err != nil {
		t.Fatal(err)
	}
	within("state", key, streamBytes()-before, stateStoredBytes)
}
