package cistore

import (
	"context"
	"encoding/json"
	"slices"
	"sort"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The order TestARecreatedBucketForgetsTheOldBucketsRecords met on a loaded runner, held here so
// it runs the same way every time: the cache is read while the recreated bucket's read has not
// completed. The read cannot complete while the stream's leader refuses its reads of the old
// bucket's records. Once its consumer has passed its barrier and its key list (a STREAM.INFO,
// which the grant holds) has named only the new bucket's key, the read asks the leader, with the
// stream's message get (STREAM.MSG.GET), for each row of the copy it delivered nothing for: the old
// bucket's three (kvwatch's verifyUnmarked). The grant leaves the message get out then, so the
// server refuses those reads, which get no answer and wait out their bound (bus.RequestTimeout),
// and the read fails, removes nothing and is read again later. So the cache keeps the old bucket's
// three rows beside the new bucket's one. The new bucket's record is stored before the rewatch, so
// the read's scan delivers it and the leader is asked only about the old three. The grant then
// allows the message get, the read after the refused one completes, and the copy then holds only
// the new bucket's row.
//
// The grant holds the message get through the setup and loses it only before the bucket is
// deleted: a test reads a cached record from the stream's leader with it (List and waitCached,
// through storedAt), since the copy keeps no record whole, so the setup's waits for the old
// bucket's records send it. While the read is refused, the test reads the copy's rows themselves
// (copyKeys), which reads nothing of the bucket, once the server has refused a message get: that
// refusal is the read at its leader reads, past its scan, its barrier and its key list. The copy's
// rows are what the test counts once the read completes too: List leaves out a row whose revision
// holds no record of its key, as an old row's revision does in the recreated bucket, so it would
// not show an old row the read kept.
func TestTheCacheOfARecreatedBucketHoldsOnlyItsRecordsOnceItsReadCompletes(t *testing.T) {
	stream := "KV_" + bus.CIStateBucket
	messageGet := "$JS.API.STREAM.MSG.GET." + stream
	granted := []string{
		"_INBOX.>",
		"$JS.API.INFO",
		"$JS.API.STREAM.INFO." + stream,
		"$JS.API.STREAM.CREATE." + stream,
		"$JS.API.STREAM.UPDATE." + stream,
		"$JS.API.STREAM.DELETE." + stream,
		"$JS.API.DIRECT.GET." + stream,
		"$JS.API.DIRECT.GET." + stream + ".>",
		"$JS.API.CONSUMER.CREATE." + stream,
		"$JS.API.CONSUMER.CREATE." + stream + ".>",
		"$JS.API.CONSUMER.DELETE." + stream + ".>",
		"$JS.API.CONSUMER.INFO." + stream + ".>",
		"$JS.FC." + stream + ".>",
		"$KV." + bus.CIStateBucket + ".>",
	}
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, append(granted, messageGet)...)
	var refusals refusedPublishes
	conn, err := testnats.ConnectSeed(t, grant.URL, seed, natsgo.ErrorHandler(refusals.note))
	if err != nil {
		t.Fatalf("connect as the user whose grant holds the message get until the bucket is recreated: %v", err)
	}
	t.Cleanup(conn.Close)
	store := openStore(t, conn)
	past := time.Now().Add(-time.Hour).UnixMilli()
	for _, old := range []head{
		{"example-org", "example-repo", "70", "01d070000000000000000000000000000000beef"},
		{"example-org", "example-repo", "71", "01d071000000000000000000000000000000beef"},
		{"example-org", "example-repo", "72", "9e0e72000000000000000000000000000000beef"},
	} {
		putHeadGatedRecord(t, store, old, past, nil)
	}

	grant.Grant(t, granted...)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if err := js.DeleteKeyValue(bus.CIStateBucket); err != nil {
		t.Fatalf("delete the bucket: %v", err)
	}
	testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: bus.CIStateBucket, Replicas: 1, Storage: natsgo.FileStorage, TTL: time.Hour})
	fresh := head{"example-org", "example-repo", "73", "f2e573000000000000000000000000000000beef"}
	raw, err := json.Marshal(State{Owner: fresh.owner, Repo: fresh.repo, Number: fresh.number, SHA: fresh.sha, LastEventAt: past})
	if err != nil {
		t.Fatalf("encode the new bucket's record: %v", err)
	}
	if _, err := store.watcher.KV().Put(fresh.key(), raw); err != nil {
		t.Fatalf("store the new bucket's record: %v", err)
	}
	if err := store.Rewatch(context.Background(), conn); err != nil {
		t.Fatalf("rewatch: %v", err)
	}
	testwait.Until(t, "the copy to hold the new bucket's row and the server to refuse a message get of the recreated bucket's read, or that read to complete", func() (recreatedRead, bool) {
		read := recreatedRead{Rows: copyKeys(store), Refused: refusals.subjects(), Following: store.watcher.Following()}
		return read, slices.Contains(read.Rows, fresh.key()) && (slices.Contains(read.Refused, messageGet) || read.Following)
	})
	if store.watcher.Following() {
		t.Fatal("the recreated bucket's read completed while the leader's reads were refused, so this row did not hold the order it names")
	}
	if rows := copyKeys(store); len(rows) != 4 {
		t.Fatalf("the copy during the recreated bucket's read holds %d rows %v, want the old bucket's 3 kept beside the new one", len(rows), rows)
	}

	grant.Grant(t, append(granted, messageGet)...)
	testwait.Until(t, "the recreated bucket's read to complete", func() (bool, bool) {
		ok := store.watcher.Following()
		return ok, ok
	})
	if rows := copyKeys(store); len(rows) != 1 || rows[0] != fresh.key() {
		t.Fatalf("the copy after the recreate holds %d rows %v, want only the new bucket's %s", len(rows), rows, fresh.key())
	}
}

// recreatedRead is what TestTheCacheOfARecreatedBucketHoldsOnlyItsRecordsOnceItsReadCompletes
// reads while the recreated bucket's read is refused: the keys the copy holds a row of, the
// subjects the server has refused the connection a publish to, and whether the copy follows its
// bucket, which only a completed read sets.
type recreatedRead struct {
	Rows      []string
	Refused   []string
	Following bool
}

// copyKeys is the keys s's copy holds a row of, sorted: the rows themselves, read with no read of
// the bucket, where List reads each row's record from the stream's leader (cachedState).
func copyKeys(s *Store) []string {
	s.mu.RLock()
	keys := make([]string, 0, s.cache.Len())
	for key := range s.cache.All() {
		keys = append(keys, key)
	}
	s.mu.RUnlock()
	sort.Strings(keys)
	return keys
}

// refusedPublishes records the subject of each publish the server refused a connection, which it
// reports on the connection alone (bus.RefusedPublishSubject), in the order the refusals arrived.
// note is the connection's error handler.
type refusedPublishes struct {
	mu      sync.Mutex
	refused []string
}

func (r *refusedPublishes) note(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
	subject, ok := bus.RefusedPublishSubject(err)
	if !ok {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refused = append(r.refused, subject)
}

// subjects is every subject recorded so far, in the order the refusals arrived.
func (r *refusedPublishes) subjects() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.refused)
}
