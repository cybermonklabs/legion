package cistore

import (
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type rereadRig struct {
	t     *testing.T
	kv    natsgo.KeyValue
	conn  *natsgo.Conn
	store *Store
	logs  *logtest.Buffer
}

type storeHolds struct {
	rows    map[string]cachedRecord
	fences  map[string]uint64
	commits map[string]map[string]struct{}
}

func rereadHead(n int) head {
	return head{"example-org", "example-repo", fmt.Sprint(n), fmt.Sprintf("%040x", 0xb00+n)}
}

func newRereadRig(t *testing.T, heads ...head) *rereadRig {
	t.Helper()
	conn := testnats.Connect(t, serverURL(t))
	t.Cleanup(conn.Close)
	r := &rereadRig{t: t, kv: ciBucketOn(t, conn), conn: conn, logs: &logtest.Buffer{}}
	for _, h := range heads {
		r.put(h, 1)
	}
	return r
}

func (r *rereadRig) open() {
	r.t.Helper()
	r.store = openStoreLogging(r.t, r.conn, logging.NewWithWriter("test", r.logs))
	r.t.Cleanup(r.store.StopWatch)
	r.store.attachSummary()
	r.store.takeChanges()
}

func (r *rereadRig) put(h head, generation uint64) {
	r.t.Helper()
	value, err := encodeRecord(&State{
		Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
		Checks: map[string]Check{
			"build": {Name: "build", CheckRunID: 801, URL: "https://example-host/runs/801", Status: "completed", Conclusion: "success", ObservedAt: "2026-12-30T01:00:00Z"},
		},
		Generation: generation,
		Claim:      &SettlementClaim{ID: "claim-" + h.number, Generation: generation, ClaimedAt: 1},
		Schema:     recordSchema,
	})
	if err != nil {
		r.t.Fatalf("encode the record of %s: %v", h.key(), err)
	}
	r.putValue(h.key(), value)
}

func (r *rereadRig) putValue(key string, value []byte) {
	r.t.Helper()
	if _, err := r.kv.Put(key, value); err != nil {
		r.t.Fatalf("put %s: %v", key, err)
	}
}

func (r *rereadRig) holds() storeHolds {
	r.t.Helper()
	keys, err := r.kv.Keys(natsgo.IgnoreDeletes())
	if err != nil {
		r.t.Fatalf("list the bucket's keys: %v", err)
	}
	holds := storeHolds{commits: indexedKeys(r.store), fences: map[string]uint64{}}
	r.store.mu.RLock()
	defer r.store.mu.RUnlock()
	holds.rows = maps.Collect(r.store.cache.All())
	for _, key := range keys {
		holds.fences[key] = r.store.cache.FenceFor(r.store.watcher.Epoch(), key)
	}
	return holds
}

func (r *rereadRig) reread(missed func()) (before, after storeHolds, changed map[string]struct{}) {
	r.t.Helper()
	kv := r.store.watcher.KV()
	r.store.StopWatch()
	before = r.holds()
	missed()
	r.store.watcher = kvwatch.New("cistore", kv, ciCache{r.store})
	r.store.watcher.Start()
	if err := r.store.watcher.WaitFollowing(testwait.Context(r.t)); err != nil {
		r.t.Fatalf("wait for the second read to complete: %v", err)
	}
	changed, reset := r.store.takeChanges()
	if reset {
		r.t.Fatal("the second read of one bucket reset the summary loop, as only a recreated bucket's read does")
	}
	return before, r.holds(), changed
}

// TestASecondReadOfAnUnchangedBucketLeavesTheStoreAsItWas: every record carries a claim, which a decode
// allocates anew, so a row equal to the first read's, its claim's address included, was not decoded
// again. The bucket also holds what the store keeps no row of: a retired head, a value that does not
// decode, which each read reports, and a delete marker.
func TestASecondReadOfAnUnchangedBucketLeavesTheStoreAsItWas(t *testing.T) {
	t.Parallel()
	heads := []head{rereadHead(1), rereadHead(2), rereadHead(3)}
	retired, malformed, deleted := rereadHead(4), rereadHead(5), rereadHead(6)
	r := newRereadRig(t, append(heads, deleted)...)
	r.putValue(retired.key(), []byte(`{"kind":"`+retiredHeadKind+`"}`))
	r.putValue(malformed.key(), []byte(`{`))
	if err := r.kv.Delete(deleted.key()); err != nil {
		t.Fatalf("delete %s: %v", deleted.key(), err)
	}
	r.open()

	before, after, changed := r.reread(func() {})

	if len(before.rows) != len(heads) {
		t.Fatalf("the first read left %d rows, want the %d records the store keeps", len(before.rows), len(heads))
	}
	for key, row := range before.rows {
		if again := after.rows[key]; again != row {
			t.Errorf("after the second read the row of %s is %+v, want the first read's own, %+v", key, again, row)
		}
	}
	if len(after.rows) != len(before.rows) || !maps.Equal(after.fences, before.fences) ||
		!maps.EqualFunc(after.commits, before.commits, func(a, b map[string]struct{}) bool { return maps.Equal(a, b) }) {
		t.Errorf("after the second read the store holds %+v, want what the first read left, %+v", after, before)
	}
	if len(changed) != 0 {
		t.Errorf("the second read handed the summary loop %v, want no change", changed)
	}
	if reported := strings.Count(r.logs.String(), "evicted malformed value"); reported != 2 {
		t.Errorf("two reads reported the undecodable value %d times, want once for each", reported)
	}
}

// TestASecondReadTakesTheChangesTheStoreMissed: one record is written again and one is deleted while
// nothing feeds the store's copy, and the store then reads the bucket in full.
func TestASecondReadTakesTheChangesTheStoreMissed(t *testing.T) {
	t.Parallel()
	unchanged, rewritten, deleted := rereadHead(1), rereadHead(2), rereadHead(3)
	r := newRereadRig(t, unchanged, rewritten, deleted)
	r.open()

	before, after, changed := r.reread(func() {
		r.put(rewritten, 2)
		if err := r.kv.Delete(deleted.key()); err != nil {
			t.Fatalf("delete %s: %v", deleted.key(), err)
		}
	})

	if before.rows[rewritten.key()].Generation != 1 || len(before.rows) != 3 {
		t.Fatalf("before the second read the store holds %+v, want the three records as they were first written", before.rows)
	}
	if row := after.rows[unchanged.key()]; row != before.rows[unchanged.key()] {
		t.Errorf("after the second read the unchanged record's row is %+v, want the first read's own, %+v", row, before.rows[unchanged.key()])
	}
	if row := after.rows[rewritten.key()]; row.Generation != 2 || row.Revision <= before.rows[rewritten.key()].Revision {
		t.Errorf("after the second read the rewritten record's row is %+v, want its second write", row)
	}
	if row, held := after.rows[deleted.key()]; held {
		t.Errorf("after the second read the deleted record's row is still %+v", row)
	}
	requireIndexFollowsCopy(t, r.store, "the second read", 2)
	if want := map[string]struct{}{rewritten.key(): {}, deleted.key(): {}}; !maps.Equal(changed, want) {
		t.Errorf("the second read handed the summary loop %v, want %v", changed, want)
	}
}

func ciBucketConfig() *natsgo.KeyValueConfig {
	return &natsgo.KeyValueConfig{Bucket: bus.CIStateBucket, Replicas: 1, Storage: natsgo.FileStorage, TTL: time.Hour}
}

func ciBucketOn(t *testing.T, conn *natsgo.Conn) natsgo.KeyValue {
	t.Helper()
	return testnats.CreateKeyValueOn(t, conn, ciBucketConfig())
}
