package censusstate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// floorState is a floor counting's state of label, padded past kvchunktest.MaxPayload by pad
// bytes, so a checkpoint of it is laid out in chunks on a server of that max payload.
func floorState(t *testing.T, label string, pad int) json.RawMessage {
	t.Helper()
	state, err := json.Marshal(map[string]string{"label": label, "pad": strings.Repeat("x", pad)})
	if err != nil {
		t.Fatal(err)
	}
	return state
}

// commitFloor writes a checkpoint of owner and state over the checkpoint s reads now, and
// requires it committed.
func commitFloor(t *testing.T, s *Store, owner string, state json.RawMessage) FloorCommit {
	t.Helper()
	read, err := s.ReadFloor(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the floor checkpoint: %v", err)
	}
	commit, err := s.CommitFloor(testwait.Context(t), read, FloorProposal{Stream: "stream-a", Owner: owner, State: state})
	if err != nil || !commit.Committed {
		t.Fatalf("commit the checkpoint of %s = %+v, %v, want it committed", owner, commit, err)
	}
	return commit
}

// servesFloor is a snapshot predicate: the checkpoint of nonce.
func servesFloor(nonce string) func(Snapshot) bool {
	return func(snapshot Snapshot) bool { return snapshot.Floor != nil && snapshot.Floor.Nonce == nonce }
}

// connectAgain is another connection to the server conn is on, as another listener's.
func connectAgain(t *testing.T, conn *natsgo.Conn) *natsgo.Conn {
	t.Helper()
	return testnats.Connect(t, conn.ConnectedUrl())
}

// A floor commit at a revision another holder moved since its read is refused and answers the
// checkpoint the leader holds, with the owner token that moved it, so the former holder stops
// rather than adopt the newer revision: the store never writes again over it itself. A holder
// that reads the checkpoint again and claims it at that revision lands, and the former holder's
// next commit at its own read is refused naming the new owner.
func TestAFloorCommitAtAMovedRevisionAnswersTheOwnerThatMovedIt(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	first := openStore(t, testnats.Connect(t, url))
	second := openStore(t, testnats.Connect(t, url))
	commitFloor(t, first, "holder-a", json.RawMessage(`{"totals":1}`))
	stale, err := second.ReadFloor(testwait.Context(t))
	if err != nil || stale.Record == nil || stale.Record.Owner != "holder-a" {
		t.Fatalf("the second holder's read = %+v, %v, want holder-a's checkpoint", stale, err)
	}
	moved := commitFloor(t, first, "holder-a", json.RawMessage(`{"totals":2}`))
	formerRead := mustReadFloor(t, first)

	refused, err := second.CommitFloor(testwait.Context(t), stale, FloorProposal{Stream: "stream-a", Owner: "holder-b", State: json.RawMessage(`{"totals":9}`)})
	if err != nil || refused.Committed || refused.Current.Record == nil || refused.Current.Record.Owner != "holder-a" || refused.Current.Revision != moved.Revision {
		t.Fatalf("the commit at the moved revision = %+v, %v, want it refused, answering holder-a's checkpoint at %d", refused, err, moved.Revision)
	}
	claimed, err := second.CommitFloor(testwait.Context(t), refused.Current, FloorProposal{Stream: "stream-a", Owner: "holder-b", State: json.RawMessage(`{"totals":2}`)})
	if err != nil || !claimed.Committed {
		t.Fatalf("holder-b's claim at the revision it read = %+v, %v, want it landed", claimed, err)
	}
	former, err := first.CommitFloor(testwait.Context(t), formerRead, FloorProposal{Stream: "stream-a", Owner: "holder-a", State: json.RawMessage(`{"totals":3}`)})
	if err != nil || former.Committed || former.Current.Record == nil || former.Current.Record.Owner != "holder-b" {
		t.Fatalf("the former holder's commit = %+v, %v, want it refused, naming holder-b", former, err)
	}
	for _, s := range []*Store{first, second} {
		awaitServed(t, s, "holder-b's checkpoint", servesFloor(claimed.Record.Nonce))
	}
}

// holdingApply is a cache that holds the watcher's next apply of key until release closes, after
// closing reached: a copy that took a checkpoint's chunks and has not yet taken its manifest.
type holdingApply struct {
	kvwatch.Cache
	key     string
	reached chan struct{}
	release chan struct{}
	once    bool
}

func (c *holdingApply) Apply(entry kvwatch.Entry, read kvwatch.Read) {
	if entry.Key == c.key && !c.once {
		c.once = true
		close(c.reached)
		<-c.release
	}
	c.Cache.Apply(entry, read)
}

// A copy that took a checkpoint's chunks but not yet its manifest skips the collection past the
// grace with one WARN and deletes nothing, though it reports Following: its current read has not
// applied the bucket stream's last sequence (kvchunk.CollectionReady). A copy that stopped
// following deletes nothing either. Once the manifest reaches the copy, the chunks are named and
// still nothing is deleted.
func TestAChunkCollectorBehindTheCheckpointBucketDeletesNothing(t *testing.T) {
	t.Parallel()
	conn := kvchunktest.SmallPayloadNATS(t)
	clock := &manualClock{at: time.Now()}
	logs := &logtest.Buffer{}
	s := newStore(t, conn, logs, withNow(clock.Now), withChunkBarrierWait(20*time.Millisecond))
	awaitServed(t, s, "the collector's first read", func(Snapshot) bool { return true })
	old := s.watch()
	kv := old.KV()
	old.End(testwait.Context(t))
	hold := &holdingApply{Cache: cache{s}, key: FloorKey, reached: make(chan struct{}), release: make(chan struct{})}
	defer func() {
		select {
		case <-hold.release:
		default:
			close(hold.release)
		}
	}()
	s.openMu.Lock()
	s.watcher = kvwatch.New(storeName, kv, hold, kvwatch.WithLogger(slog.New(slog.NewJSONHandler(logs, nil))))
	s.watcher.Start()
	s.openMu.Unlock()
	testwait.Eventually(t, "the held copy to follow its bucket", s.watch().Following)

	writer := openStore(t, connectAgain(t, conn))
	written := commitFloor(t, writer, "holder-a", floorState(t, "behind", 200<<10))
	live := kvchunktest.LiveChunkKeys(t, rawBucket(t, conn))
	if len(live) < 2 {
		t.Fatalf("the checkpoint was written in %d chunks, want it chunked: %v", len(live), live)
	}
	testwait.Receive(t, "the checkpoint's manifest to reach the held copy", hold.reached)
	if !s.watch().Following() {
		t.Fatal("the held copy no longer reports Following; this row says nothing of a copy behind its bucket otherwise")
	}

	clock.Set(time.Now().Add(kvchunk.Grace + time.Minute))
	collected, err := s.collectChunks(testwait.Context(t))
	if err != nil || collected != 0 {
		t.Fatalf("the collection behind the bucket collected %d chunks (%v), want none", collected, err)
	}
	if after := kvchunktest.LiveChunkKeys(t, rawBucket(t, conn)); !slices.Equal(after, live) {
		t.Fatalf("the collection behind the bucket left %v, want every chunk of the checkpoint %v", after, live)
	}
	const skipped = storeName + " skipped chunk collection: its cache is behind its bucket"
	if lines := strings.Count(logs.String(), skipped); lines != 1 {
		t.Fatalf("the collection behind its bucket logged %q %d times, want once:\n%s", skipped, lines, logs.String())
	}

	s.Disconnected()
	if collected, err := s.collectChunks(testwait.Context(t)); err != nil || collected != 0 {
		t.Fatalf("a collection while the copy does not follow its bucket collected %d chunks (%v), want none", collected, err)
	}
	close(hold.release)
	if err := s.Rewatch(testwait.Context(t), conn); err != nil {
		t.Fatalf("move the copy back onto its bucket: %v", err)
	}
	awaitServed(t, s, "the checkpoint once the copy took its manifest", servesFloor(written.Record.Nonce))
	if collected, err := s.collectChunks(testwait.Context(t)); err != nil || collected != 0 {
		t.Fatalf("a collection of a copy that names the chunks collected %d (%v), want none", collected, err)
	}
	if after := kvchunktest.LiveChunkKeys(t, rawBucket(t, conn)); !slices.Equal(after, live) {
		t.Fatalf("the bucket holds %v, want every chunk of the checkpoint %v", after, live)
	}
}

// A checkpoint write that stops between its chunks and its head stores no head: the commit, read
// back by its nonce, answers not committed with the old checkpoint, which the bucket and another
// listener's copy still serve. The chunks it left are collected once the copy took them longer ago
// than the grace, and not before, and not while the copy does not follow its bucket; their
// deletes' markers are purged once their own grace passes, and no record's key is.
func TestAFloorWriteStoppedBeforeItsHeadLeavesTheOldCheckpointAndItsChunksCollected(t *testing.T) {
	t.Parallel()
	conn := kvchunktest.SmallPayloadNATS(t)
	clock := &manualClock{at: time.Now()}
	s := openStore(t, conn, withNow(clock.Now))
	other := openStore(t, connectAgain(t, conn))
	raw := rawBucket(t, conn)
	kept := commitFloor(t, s, "holder-a", floorState(t, "kept", 200<<10))
	served := kvchunktest.LiveChunkKeys(t, raw)
	startBaseline(t, s, Baseline{Stream: "stream-a", Sequence: 1})

	useKV(t, s, func(kv natsgo.KeyValue) natsgo.KeyValue { return &kvchunktest.HeadFailing{KeyValue: kv, Key: FloorKey} })
	stopped, err := s.CommitFloor(testwait.Context(t), mustReadFloor(t, s), FloorProposal{Stream: "stream-a", Owner: "holder-a", State: floorState(t, "stopped", 200<<10)})
	if err != nil || stopped.Committed || stopped.Current.Record == nil || stopped.Current.Record.Nonce != kept.Record.Nonce {
		t.Fatalf("a write stopped before its head = %+v, %v, want it not committed, answering the kept checkpoint", stopped, err)
	}
	if read := mustReadFloor(t, s); read.Record == nil || read.Record.Nonce != kept.Record.Nonce {
		t.Fatalf("the bucket's checkpoint after the stopped write is %+v, want the kept one", read.Record)
	}
	awaitServed(t, other, "another listener's copy to keep serving the kept checkpoint", servesFloor(kept.Record.Nonce))
	left := kvchunktest.LiveChunkKeys(t, raw)
	orphans := slices.DeleteFunc(slices.Clone(left), func(key string) bool { return slices.Contains(served, key) })
	if len(orphans) == 0 {
		t.Fatalf("the stopped write left no chunk behind, want the chunks it wrote: %v", left)
	}

	if collected, err := s.collectChunks(testwait.Context(t)); err != nil || collected != 0 {
		t.Fatalf("a collection inside the grace collected %d chunks (%v), want none", collected, err)
	}
	clock.Set(time.Now().Add(kvchunk.Grace + time.Minute))
	s.Disconnected()
	if collected, err := s.collectChunks(testwait.Context(t)); err != nil || collected != 0 {
		t.Fatalf("a collection of a copy that does not follow its bucket collected %d chunks (%v), want none", collected, err)
	}
	if err := s.Rewatch(testwait.Context(t), conn); err != nil {
		t.Fatalf("move the store back onto its bucket: %v", err)
	}
	awaitServed(t, s, "the moved copy's read", servesFloor(kept.Record.Nonce))
	collected, err := s.collectChunks(testwait.Context(t))
	if err != nil || collected != len(orphans) {
		t.Fatalf("the collection past the grace collected %d chunks (%v), want the %d no checkpoint names", collected, err, len(orphans))
	}
	if after := kvchunktest.LiveChunkKeys(t, raw); !slices.Equal(after, served) {
		t.Fatalf("after the collection the bucket holds chunks %v, want the kept checkpoint's %v", after, served)
	}
	if read := mustReadFloor(t, s); read.Record == nil || read.Record.Nonce != kept.Record.Nonce {
		t.Fatalf("the kept checkpoint reads %+v after the collection, want it whole", read.Record)
	}

	awaitMarkers(t, s, orphans)
	clock.Set(clock.Now().Add(kvchunk.MarkerGrace + time.Second))
	purged, err := s.purgeChunkMarkers(testwait.Context(t))
	if err != nil || purged != len(orphans) {
		t.Fatalf("the marker pass purged %d (%v), want the %d markers of the collected chunks", purged, err, len(orphans))
	}
	keys := kvchunktest.LiveKeys(t, raw)
	for _, orphan := range orphans {
		if op, ok := keys[orphan]; ok {
			t.Fatalf("the bucket still holds %s (%v) after the marker pass, want nothing on its subject", orphan, op)
		}
	}
	for _, record := range []string{FloorKey, FrontierKey} {
		if op, ok := keys[record]; !ok || op != natsgo.KeyValuePut {
			t.Fatalf("the bucket holds %s as %v (%v) after the marker pass, want the record's put", record, op, ok)
		}
	}
}

// mustReadFloor reads the floor checkpoint, failing the test on an error.
func mustReadFloor(t *testing.T, s *Store) FloorRead {
	t.Helper()
	read, err := s.ReadFloor(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the floor checkpoint: %v", err)
	}
	return read
}

// awaitMarkers waits until s's copy holds a marker of each of keys.
func awaitMarkers(t *testing.T, s *Store, keys []string) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("the markers of %v in the store's copy", keys), func() bool {
		s.mu.RLock()
		defer s.mu.RUnlock()
		due := s.markers.Due(time.Unix(1<<40, 0))
		for _, key := range keys {
			if !slices.Contains(due, key) {
				return false
			}
		}
		return true
	})
}

// A checkpoint whose chunks do not join, one naming another key and one of a later format are no
// checkpoint: a read answers ErrMalformed, or ErrUnsupportedVersion, and never no checkpoint; a
// listener that reads the bucket afresh serves none of them. A commit may replace a malformed
// checkpoint at the read's revision, and deletes none of the chunks it named, which nothing
// proved its own; no commit writes over a later format's.
func TestADamagedOrWrongKeyCheckpointIsNoCheckpointAndDeletesNoChunk(t *testing.T) {
	t.Parallel()
	conn := kvchunktest.SmallPayloadNATS(t)
	s := openStore(t, conn)
	raw := rawBucket(t, conn)
	damaged := commitFloor(t, s, "holder-a", floorState(t, "damaged", 200<<10))
	keys := kvchunktest.LiveChunkKeys(t, raw)
	if err := raw.Delete(keys[0]); err != nil {
		t.Fatalf("delete a chunk of the checkpoint: %v", err)
	}
	read, err := s.ReadFloor(testwait.Context(t))
	if !errors.Is(err, ErrMalformed) || read.Record != nil || read.layout.Chunked() || read.Revision != damaged.Revision {
		t.Fatalf("a read of the damaged checkpoint = %+v, %v, want ErrMalformed at revision %d with no checkpoint and no layout", read, err, damaged.Revision)
	}
	fresh := openStore(t, connectAgain(t, conn))
	if snapshot, _ := fresh.Snapshot(); snapshot.Floor != nil {
		t.Fatalf("a listener reading the bucket afresh serves the damaged checkpoint %+v, want none", snapshot.Floor)
	}
	replaced, err := s.CommitFloor(testwait.Context(t), read, FloorProposal{Stream: "stream-a", Owner: "holder-b", State: json.RawMessage(`{"totals":1}`)})
	if err != nil || !replaced.Committed {
		t.Fatalf("a commit over the damaged checkpoint = %+v, %v, want it landed at the read's revision", replaced, err)
	}
	if left := kvchunktest.LiveChunkKeys(t, raw); !slices.Equal(left, keys[1:]) {
		t.Fatalf("the commit over the damaged checkpoint left chunks %v, want every chunk it named but the deleted one %v: nothing proved them its own", left, keys[1:])
	}

	// A checkpoint's manifest copied under the census record's key is no census record either.
	chunked := commitFloor(t, s, "holder-b", floorState(t, "copied", 200<<10))
	head, err := raw.Get(FloorKey)
	if err != nil || head.Revision() != chunked.Revision || !kvchunk.IsManifest(head.Value()) {
		t.Fatalf("read the chunked checkpoint's head = %v, %v, want its manifest at revision %d", head, err, chunked.Revision)
	}
	if _, err := raw.Put(FrontierKey, head.Value()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadFrontier(testwait.Context(t)); !errors.Is(err, ErrMalformed) {
		t.Fatalf("a read of a checkpoint's manifest under the census record's key answered %v, want ErrMalformed", err)
	}

	for _, value := range []struct {
		what, value string
		want        error
	}{
		{"a checkpoint naming another key", fmt.Sprintf(`{"version":1,"key":"census/frontier","stream":"s","owner":"o","nonce":%q,"state":{}}`, newNonce()), ErrMalformed},
		{"a checkpoint of a later format", fmt.Sprintf(`{"version":2,"key":"floor-v1","stream":"s","owner":"o","nonce":%q,"durables":[]}`, newNonce()), ErrUnsupportedVersion},
	} {
		revision, err := raw.Put(FloorKey, []byte(value.value))
		if err != nil {
			t.Fatal(err)
		}
		read, err := s.ReadFloor(testwait.Context(t))
		if !errors.Is(err, value.want) || read.Record != nil || read.Revision != revision {
			t.Fatalf("a read of %s = %+v, %v, want %v at revision %d with no checkpoint", value.what, read, err, value.want, revision)
		}
		awaitServed(t, s, "the copy to serve no checkpoint of "+value.what, func(snapshot Snapshot) bool { return snapshot.Floor == nil })
		if value.want == ErrUnsupportedVersion {
			if _, err := s.CommitFloor(testwait.Context(t), read, FloorProposal{Stream: "s", Owner: "o", State: json.RawMessage(`{}`)}); !errors.Is(err, ErrUnsupportedVersion) {
				t.Fatalf("a commit over %s answered %v, want ErrUnsupportedVersion", value.what, err)
			}
		}
	}
}

// The marker pass of a store whose NATS user may not purge the bucket keeps every due marker for
// the next pass, however long ago it was delivered, and logs the refusal once until a pass purges;
// once the grant carries the purge, the next pass purges each of them, and no record's key.
func TestARefusedMarkerPurgeKeepsItsMarkersForTheNextPass(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	purge := "$JS.API.STREAM.PURGE.KV_" + "envoy_census"
	user := func(publish []string) string {
		return fmt.Sprintf("max_payload: %d\n", kvchunktest.MaxPayload) +
			testnats.GrantedUsersConfig(testnats.StaticUser{NKey: public, Publish: publish, Subscribe: []string{natsgo.InboxPrefix + ">"}})
	}
	server, url := testnats.StartConfig(t, user(censusGrant(purge)), []string{"-js"}, false)
	conn, err := testnats.ConnectSeed(t, url, seed)
	if err != nil {
		t.Fatalf("connect as the user whose grant holds no purge: %v", err)
	}
	t.Cleanup(conn.Close)
	clock := &manualClock{at: time.Now()}
	logs := &logtest.Buffer{}
	s := newStore(t, conn, logs, withNow(clock.Now))
	awaitServed(t, s, "the store's first read", func(Snapshot) bool { return true })
	raw := rawBucket(t, conn)

	commitFloor(t, s, "holder-a", floorState(t, "first", 200<<10))
	replaced := kvchunktest.LiveChunkKeys(t, raw)
	commitFloor(t, s, "holder-a", floorState(t, "second", 200<<10))
	awaitMarkers(t, s, replaced)
	clock.Set(clock.Now().Add(24 * time.Hour))

	const refusal = "the census store could not purge the markers of its deleted chunks"
	for pass := range 2 {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		purged, err := s.purgeChunkMarkers(ctx)
		cancel()
		if err == nil || purged != 0 {
			t.Fatalf("pass %d under a grant with no purge purged %d (%v), want a refusal that purges nothing", pass, purged, err)
		}
		awaitMarkers(t, s, replaced)
	}
	if lines := strings.Count(logs.String(), refusal); lines != 1 {
		t.Fatalf("the refused passes logged %q %d times, want once until a pass purges:\n%s", refusal, lines, logs.String())
	}
	for _, key := range replaced {
		if op, ok := kvchunktest.LiveKeys(t, raw)[key]; !ok || op == natsgo.KeyValuePut {
			t.Fatalf("the bucket holds %s as %v (%v) after the refused passes, want its marker kept", key, op, ok)
		}
	}

	if err := server.Reload(t, user(censusGrant())); err != nil {
		t.Fatalf("grant the purge: %v", err)
	}
	purged, err := s.purgeChunkMarkers(testwait.Context(t))
	if err != nil || purged != len(replaced) {
		t.Fatalf("the pass once the grant carries the purge purged %d (%v), want the %d kept markers", purged, err, len(replaced))
	}
	keys := kvchunktest.LiveKeys(t, raw)
	for _, key := range replaced {
		if op, ok := keys[key]; ok {
			t.Fatalf("the bucket still holds %s (%v) after the purge, want nothing on its subject", key, op)
		}
	}
	if op, ok := keys[FloorKey]; !ok || op != natsgo.KeyValuePut {
		t.Fatalf("the bucket holds %s as %v (%v) after the purge, want the checkpoint's head", FloorKey, op, ok)
	}
}
