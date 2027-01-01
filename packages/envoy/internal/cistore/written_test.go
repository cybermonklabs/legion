package cistore

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

// A write builds on the record the bucket holds. The store keeps the state its own last write of
// a head encoded (writtenRecords), and a write takes it in place of a decode only where the bucket
// still holds that write's revision with its bytes. Another writer's put moves the revision; a
// bucket made again can hold the same revision with other bytes. In both, the next write of the
// store keeps the check the other writer's record holds, and does not put back its own last write.
func TestAWriteBuildsOnTheRecordTheBucketHoldsNotOnItsOwnLastWrite(t *testing.T) {
	t.Parallel()
	const (
		owner  = "example-org"
		repo   = "example-repo"
		number = "42"
	)
	record := func(t *testing.T, s *Store, sha, name string, id int) {
		t.Helper()
		if err := recordCheck(s, owner, repo, number, sha, name, fmt.Sprint(id), fmt.Sprintf("https://example-host/checks/%d", id), "completed", "success", ""); err != nil {
			t.Fatalf("record %s: %v", name, err)
		}
	}
	// replaced is the record the store last wrote of sha with the check "other" in place of its
	// checks, as another writer would put it.
	replaced := func(t *testing.T, s *Store, sha string) []byte {
		t.Helper()
		st := getState(t, s, owner, repo, number, sha)
		st.Checks = map[string]Check{"other": {Name: "other", CheckRunID: 900, URL: "https://example-host/checks/900", Status: "completed", Conclusion: "success", ObservedAt: time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC).Format(time.RFC3339)}}
		value, err := json.Marshal(st)
		if err != nil {
			t.Fatalf("encode the other writer's record: %v", err)
		}
		return value
	}
	checksOf := func(t *testing.T, s *Store, sha string) []string {
		t.Helper()
		return slices.Sorted(func(yield func(string) bool) {
			for name := range getState(t, s, owner, repo, number, sha).Checks {
				if !yield(name) {
					return
				}
			}
		})
	}

	t.Run("another writer moved the revision", func(t *testing.T) {
		t.Parallel()
		conn, cleanup := connectNATS(t)
		defer cleanup()
		s := openStore(t, conn)
		const sha = "1111111111111111111111111111111111111111"
		record(t, s, sha, "build", 300)
		if _, err := s.watcher.KV().WatchHandle().Put(testnats.Context(t), Key(owner, repo, number, sha), replaced(t, s, sha)); err != nil {
			t.Fatalf("put the other writer's record: %v", err)
		}
		record(t, s, sha, "test", 301)
		if got, want := checksOf(t, s, sha), []string{"other", "test"}; !slices.Equal(got, want) {
			t.Fatalf("the record holds the checks %v, want %v: the write put back its own last write over the other writer's", got, want)
		}
	})

	t.Run("a bucket made again holds the same revision with other bytes", func(t *testing.T) {
		t.Parallel()
		conn, cleanup := connectNATS(t)
		defer cleanup()
		s := openStore(t, conn)
		const sha = "2222222222222222222222222222222222222222"
		key := Key(owner, repo, number, sha)
		record(t, s, sha, "build", 300)
		written, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), key)
		if err != nil {
			t.Fatalf("read the store's write: %v", err)
		}
		value := replaced(t, s, sha)
		if err := s.watcher.KV().Streams().DeleteKeyValue(testnats.Context(t), bus.CIStateBucket); err != nil {
			t.Fatalf("delete the bucket: %v", err)
		}
		js, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("open JetStream: %v", err)
		}
		kv := testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: bus.CIStateBucket, Replicas: 1, Storage: natsgo.FileStorage, TTL: time.Hour})
		for next := uint64(1); next < written.Revision(); next++ {
			if _, err := kv.Put(fmt.Sprintf("pad.%d", next), []byte("{}")); err != nil {
				t.Fatalf("pad the bucket before revision %d: %v", written.Revision(), err)
			}
		}
		if revision, err := kv.Put(key, value); err != nil || revision != written.Revision() {
			t.Fatalf("put the other writer's record at revision %d: got %d (%v)", written.Revision(), revision, err)
		}
		if err := s.Rewatch(t.Context(), conn); err != nil {
			t.Fatalf("rewatch: %v", err)
		}
		record(t, s, sha, "test", 301)
		if got, want := checksOf(t, s, sha), []string{"other", "test"}; !slices.Equal(got, want) {
			t.Fatalf("the record holds the checks %v, want %v: the write put back its own last write over the other writer's at the same revision", got, want)
		}
	})
}

func TestAStoreKeepsForItsNextWriteWhatItsCopyDecodedOfAnotherStoresWrite(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	a, b := openStore(t, conn), openStore(t, conn)
	h := head{"example-org", "example-repo", "77", strings.Repeat("d", 40)}
	other := h
	other.sha = strings.Repeat("e", 40)
	write := func(s *Store, h head, id uint64) kvwatch.Entry {
		t.Helper()
		if err := record(s, h.check(fmt.Sprintf("check-%d", id), id, "completed", "success", "2026-09-24T01:00:00Z")); err != nil {
			t.Fatal(err)
		}
		put, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), h.key())
		if err != nil {
			t.Fatal(err)
		}
		return kvwatch.Entry{Key: h.key(), Value: put.Value(), Revision: put.Revision()}
	}
	decoded := func(entry kvwatch.Entry) {
		t.Helper()
		if _, keep, err := a.decodeRecord(entry); err != nil || !keep {
			t.Fatalf("the copy of the first store keeps the record: %t, %v", keep, err)
		}
	}

	write(a, h, 501)
	theirs := write(b, h, 502)
	decoded(theirs)
	st, evidence, held := a.written.take(h.key(), theirs.Revision, theirs.Value)
	if !held {
		t.Fatal("the next write of the first store decodes the record of the second again")
	}
	want, _, err := DecodeState(theirs)
	if err != nil {
		t.Fatal(err)
	}
	if path, differs := writtenDifference(reflect.ValueOf(st), reflect.ValueOf(want), "record"); differs {
		t.Errorf("the kept state differs from the stored one at %s", path)
	}
	if got := a.evidenceOf(want); !reflect.DeepEqual(evidence, got) {
		t.Errorf("the kept evidence is %+v, want %+v", evidence, got)
	}

	ours := write(a, h, 503)
	decoded(theirs)
	if _, _, held := a.written.take(h.key(), ours.Revision, ours.Value); !held {
		t.Error("an older record of the second store takes the place of the first store's own write")
	}

	decoded(write(b, other, 504))
	a.written.mu.Lock()
	defer a.written.mu.Unlock()
	if a.written.keys[other.key()] != nil {
		t.Error("the first store keeps the decoded record of a head that it never wrote")
	}
}
