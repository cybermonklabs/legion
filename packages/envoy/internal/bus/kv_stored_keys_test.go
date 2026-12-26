package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestStoredKeysListsEveryKeyTheStreamHoldsAMessageOn(t *testing.T) {
	t.Parallel()
	const bucket = "kv_stored_keys"
	_, kv := leaderReadBucket(t, bucket)
	ctx := testwait.Context(t)
	_, legacy := testnats.LegacyKeys(bucket, "u")
	if _, err := kv.Legacy().Put(legacy, []byte("1")); err != nil {
		t.Fatalf("put the %d-byte legacy key: %v", len(legacy), err)
	}
	for _, key := range []string{"held", "deleted", "purged", "p.a", "p.b", "q.c"} {
		if _, err := kv.Put(key, []byte("1")); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	if err := kv.Delete("deleted"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if err := kv.Purge("purged"); err != nil {
		t.Fatalf("purge: %v", err)
	}
	state, err := kv.ReadStreamState(ctx)
	if err != nil {
		t.Fatalf("read the stream's state: %v", err)
	}
	through := state.LastSeq

	for _, row := range []struct {
		keys string
		want []string
	}{
		{keys: ">", want: []string{"deleted", "held", legacy, "p.a", "p.b", "purged", "q.c"}},
		{keys: "p.*", want: []string{"p.a", "p.b"}},
	} {
		keys, err := kv.StoredKeys(ctx, row.keys, through)
		if err != nil {
			t.Fatalf("StoredKeys(%s) through the stream's last sequence %d: %v", row.keys, through, err)
		}
		slices.Sort(keys)
		want := slices.Sorted(slices.Values(row.want))
		if !slices.Equal(keys, want) {
			t.Fatalf("StoredKeys(%s) = %v, want %v: every key under the pattern with a message, markers included", row.keys, keys, want)
		}
	}
	if _, err := kv.StoredKeys(ctx, ">", through+1); !errors.Is(err, ErrKeyListBehind) {
		t.Fatalf("StoredKeys through %d, past the stream's last sequence %d = %v, want %v", through+1, through, err, ErrKeyListBehind)
	}
}

func TestHeldEntriesLeavesOutAKeyWhoseNewestMessageIsAMarker(t *testing.T) {
	t.Parallel()
	const bucket = "kv_held_entries"
	_, kv := leaderReadBucket(t, bucket)
	ctx := testwait.Context(t)
	revision, err := kv.Put("held", []byte("value"))
	if err != nil {
		t.Fatalf("put held: %v", err)
	}
	for _, key := range []string{"deleted", "purged"} {
		if _, err := kv.Put(key, []byte("gone")); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	if err := kv.Delete("deleted"); err != nil {
		t.Fatalf("delete deleted: %v", err)
	}
	if err := kv.Purge("purged"); err != nil {
		t.Fatalf("purge purged: %v", err)
	}
	want, err := kv.ReadStreamState(ctx)
	if err != nil {
		t.Fatalf("read the stream's state: %v", err)
	}
	listed, err := kv.StoredKeys(ctx, ">", want.LastSeq)
	slices.Sort(listed)
	if err != nil || !slices.Equal(listed, []string{"deleted", "held", "purged"}) {
		t.Fatalf("StoredKeys = %v, %v; want [deleted held purged], the markers' keys listed", listed, err)
	}

	state, entries, err := kv.HeldEntries(ctx, ">")
	if err != nil {
		t.Fatalf("HeldEntries: %v", err)
	}
	if state.Name != want.Name || state.LastSeq != want.LastSeq {
		t.Errorf("HeldEntries read stream %s through %d, want %s through its last sequence %d", state.Name, state.LastSeq, want.Name, want.LastSeq)
	}
	var got []string
	for _, entry := range entries {
		got = append(got, fmt.Sprintf("%s@%d=%q (%v)", entry.Key(), entry.Revision(), entry.Value(), entry.Operation()))
	}
	if len(entries) != 1 || entries[0].Key() != "held" || entries[0].Revision() != revision ||
		string(entries[0].Value()) != "value" || entries[0].Operation() != nats.KeyValuePut {
		t.Fatalf("HeldEntries = %v, want held alone, a put at revision %d of \"value\"", got, revision)
	}
}

func TestHeldEntriesReadsNoKeyFromTheLeaderThatItsWatchDeliveredAsTheListSawIt(t *testing.T) {
	t.Parallel()
	const bucket = "kv_held_entries_watched"
	_, kv := leaderReadBucket(t, bucket)
	ctx := testwait.Context(t)
	held := []string{"held.a", "held.b", "held.c"}
	revisions := make(map[string]uint64, len(held))
	for _, key := range append([]string{"deleted.a", "deleted.b", "purged"}, held...) {
		revision, err := kv.Put(key, []byte(key))
		if err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
		revisions[key] = revision
	}
	for _, key := range []string{"deleted.a", "deleted.b"} {
		if err := kv.Delete(key); err != nil {
			t.Fatalf("delete %s: %v", key, err)
		}
	}
	if err := kv.Purge("purged"); err != nil {
		t.Fatalf("purge purged: %v", err)
	}
	conn := kv.Conn()
	leaderReads, err := conn.SubscribeSync(jsAPI("STREAM.MSG.GET", "KV_"+bucket))
	if err != nil {
		t.Fatalf("subscribe to the stream message gets: %v", err)
	}
	t.Cleanup(func() { _ = leaderReads.Unsubscribe() })

	_, entries, err := kv.HeldEntries(ctx, ">")
	if err != nil {
		t.Fatalf("HeldEntries: %v", err)
	}
	if read := testnats.LeaderReadsBefore(t, conn, leaderReads, bucket); len(read) != 0 {
		t.Errorf("HeldEntries sent %d stream message gets, of the keys %v; want none, since its watch delivered every key", len(read), read)
	}
	var got, want []string
	for _, entry := range entries {
		got = append(got, fmt.Sprintf("%s@%d=%s (%v)", entry.Key(), entry.Revision(), entry.Value(), entry.Operation()))
	}
	for _, key := range held {
		want = append(want, fmt.Sprintf("%s@%d=%s (%v)", key, revisions[key], key, nats.KeyValuePut))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("HeldEntries = %v, want %v: each key holding a value, a put at the revision it was put at, and no marker's key", got, want)
	}
}

func TestHeldEntriesListsAKeyDeletedAndWrittenAgainDuringTheRead(t *testing.T) {
	t.Parallel()
	const bucket = "kv_held_entries_deleted_and_written_again"
	const steady, flapping, again = "steady", "flapping", "again"
	_, kv := leaderReadBucket(t, bucket)
	ctx := testwait.Context(t)
	steadyRevision, err := kv.Put(steady, []byte(steady))
	if err != nil {
		t.Fatalf("put %s: %v", steady, err)
	}
	if _, err := kv.Put(flapping, []byte(flapping)); err != nil {
		t.Fatalf("put %s: %v", flapping, err)
	}
	handle := NewKeyValue(kv.Legacy(), deleteThenRewrite{KeyValue: kv.WatchHandle(), kv: kv, key: flapping, value: again, t: t}, kv.Streams())

	_, entries, err := handle.HeldEntries(ctx, ">")
	if err != nil {
		t.Fatalf("HeldEntries: %v", err)
	}
	held, err := kv.Get(flapping)
	if err != nil {
		t.Fatalf("read %s after HeldEntries: %v", flapping, err)
	}
	var got []string
	for _, entry := range entries {
		got = append(got, fmt.Sprintf("%s@%d=%s (%v)", entry.Key(), entry.Revision(), entry.Value(), entry.Operation()))
	}
	want := []string{
		fmt.Sprintf("%s@%d=%s (%v)", flapping, held.Revision(), again, nats.KeyValuePut),
		fmt.Sprintf("%s@%d=%s (%v)", steady, steadyRevision, steady, nats.KeyValuePut),
	}
	if !slices.Equal(got, want) {
		t.Fatalf("HeldEntries = %v, want %v: both keys, %s with the put that wrote it again during the read, which the bucket holds at revision %d after HeldEntries returned",
			got, want, flapping, held.Revision())
	}
}

type deleteThenRewrite struct {
	jetstream.KeyValue
	kv    KeyValue
	key   string
	value string
	t     *testing.T
}

func (k deleteThenRewrite) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	if err := k.kv.Delete(k.key); err != nil {
		k.t.Errorf("delete %s: %v", k.key, err)
	}
	watcher, err := k.KeyValue.Watch(ctx, keys, opts...)
	if err != nil {
		return nil, err
	}
	updates := make(chan jetstream.KeyValueEntry)
	go func() {
		defer close(updates)
		initial := true
		for entry := range watcher.Updates() {
			if entry == nil && initial {
				initial = false
				if _, err := k.kv.Put(k.key, []byte(k.value)); err != nil {
					k.t.Errorf("put %s again: %v", k.key, err)
				}
			}
			updates <- entry
		}
	}()
	return &forwardedWatcher{KeyWatcher: watcher, updates: updates}, nil
}

type forwardedWatcher struct {
	jetstream.KeyWatcher
	updates chan jetstream.KeyValueEntry
}

func (w *forwardedWatcher) Updates() <-chan jetstream.KeyValueEntry { return w.updates }

func TestHeldEntriesReadsOnlyTheKeysItsWatchLeftOutOrGaveAsAMarkerAfterTheList(t *testing.T) {
	t.Parallel()
	errRead := errors.New("the leader did not answer")
	put := func(key string, revision uint64) watchedEntry {
		return watchedEntry{key: key, value: "w-" + key, revision: revision, op: jetstream.KeyValuePut}
	}
	for _, row := range []struct {
		name    string
		listed  []string
		through uint64
		watched []watchedEntry
		reads   map[string]error
		want    []string
		wantErr error
		read    []string
	}{
		{
			name:    "a put the watch delivered is taken without a read",
			listed:  []string{"a"},
			through: 10,
			watched: []watchedEntry{put("a", 3)},
			want:    []string{"a@3=w-a"},
		},
		{
			name:    "a delete and a purge marker the watch delivered are left out without a read",
			listed:  []string{"deleted", "purged"},
			through: 10,
			watched: []watchedEntry{{key: "deleted", revision: 4, op: jetstream.KeyValueDelete}, {key: "purged", revision: 5, op: jetstream.KeyValuePurge}},
		},
		{
			name:    "a listed key the watch did not deliver is read, a put answered and a key not found left out",
			listed:  []string{"read", "gone"},
			through: 10,
			reads:   map[string]error{"read": nil, "gone": nats.ErrKeyNotFound},
			want:    []string{"read@100=r-read"},
			read:    []string{"read", "gone"},
		},
		{
			name:    "another error of a read ends the read with that error",
			listed:  []string{"a", "broken", "after"},
			through: 10,
			watched: []watchedEntry{put("a", 3)},
			reads:   map[string]error{"broken": errRead, "after": nil},
			wantErr: errRead,
			read:    []string{"broken"},
		},
		{
			name:    "the answer keeps the list's order, whichever way each key was answered",
			listed:  []string{"d", "b", "c", "a"},
			through: 10,
			watched: []watchedEntry{put("a", 7), put("c", 8)},
			reads:   map[string]error{"b": nil, "d": nil},
			want:    []string{"d@100=r-d", "b@100=r-b", "c@8=w-c", "a@7=w-a"},
			read:    []string{"d", "b"},
		},
		{
			name:    "a key the watch delivered that the list does not name is not answered",
			listed:  []string{"a"},
			through: 10,
			watched: []watchedEntry{put("a", 3), put("later", 9)},
			want:    []string{"a@3=w-a"},
		},
		{
			name:    "a marker written after the list is read once: a put answered",
			listed:  []string{"steady", "flapping"},
			through: 10,
			watched: []watchedEntry{put("steady", 3), {key: "flapping", revision: 11, op: jetstream.KeyValueDelete}},
			reads:   map[string]error{"flapping": nil},
			want:    []string{"steady@3=w-steady", "flapping@100=r-flapping"},
			read:    []string{"flapping"},
		},
		{
			name:    "a marker written after the list whose key the leader finds gone is left out",
			listed:  []string{"deleted", "purged"},
			through: 10,
			watched: []watchedEntry{{key: "deleted", revision: 11, op: jetstream.KeyValueDelete}, {key: "purged", revision: 12, op: jetstream.KeyValuePurge}},
			reads:   map[string]error{"deleted": nats.ErrKeyNotFound, "purged": nats.ErrKeyNotFound},
			read:    []string{"deleted", "purged"},
		},
		{
			name:    "a marker at the list's sequence is left out with no read",
			listed:  []string{"deleted"},
			through: 10,
			watched: []watchedEntry{{key: "deleted", revision: 10, op: jetstream.KeyValueDelete}},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			watched := make(map[string]jetstream.KeyValueEntry, len(row.watched))
			for _, entry := range row.watched {
				watched[entry.key] = entry
			}
			var read []string
			entries, err := heldInListOrder(row.listed, row.through, watched, func(key string) (nats.KeyValueEntry, error) {
				read = append(read, key)
				failed, scripted := row.reads[key]
				if !scripted {
					return nil, fmt.Errorf("no read of %s is scripted", key)
				}
				if failed != nil {
					return nil, failed
				}
				return leaderEntry{key: key, value: []byte("r-" + key), revision: 100, op: nats.KeyValuePut}, nil
			})
			if !slices.Equal(read, row.read) {
				t.Errorf("heldInListOrder read %v, want %v: only the listed keys the watch left out or delivered as a marker written after the list", read, row.read)
			}
			if row.wantErr != nil {
				if !errors.Is(err, row.wantErr) || entries != nil {
					t.Fatalf("heldInListOrder = %v, %v; want no entries and %v", entries, err, row.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("heldInListOrder: %v", err)
			}
			var got []string
			for _, entry := range entries {
				if entry.Operation() != nats.KeyValuePut {
					t.Errorf("heldInListOrder answered %s as %v, want a put", entry.Key(), entry.Operation())
				}
				got = append(got, fmt.Sprintf("%s@%d=%s", entry.Key(), entry.Revision(), entry.Value()))
			}
			if !slices.Equal(got, row.want) {
				t.Fatalf("heldInListOrder = %v, want %v", got, row.want)
			}
		})
	}
}

type watchedEntry struct {
	key      string
	value    string
	revision uint64
	op       jetstream.KeyValueOp
}

func (e watchedEntry) Bucket() string                  { return "held" }
func (e watchedEntry) Key() string                     { return e.key }
func (e watchedEntry) Value() []byte                   { return []byte(e.value) }
func (e watchedEntry) Revision() uint64                { return e.revision }
func (e watchedEntry) Created() time.Time              { return time.Time{} }
func (e watchedEntry) Delta() uint64                   { return 0 }
func (e watchedEntry) Operation() jetstream.KeyValueOp { return e.op }

// A bucket of more keys than one STREAM.INFO answer holds, 100,000 (JSMaxSubjectDetails), is
// listed whole by a real server, and not only when it holds still. The known-session bucket is
// sized for about 100,000 records over its 30 days, and its live sessions rewrite their records
// all the time, so its list pages while it is written to. Here one key is replaced between the
// first page and the second, so the stream's last sequence moves between them, and then the
// subject of the first key is purged between the first page and the second, which shifts every
// later subject back by one and would carry a page asked at the count of subjects taken so far
// one subject past the boundary. Each change is made inside the read of the list's second page,
// before that page is asked, so it falls between the two pages on every run. The scripted pages
// of TestStoredKeysListsEveryKeyTheStoreHoldsWhateverChangesBetweenItsPages never send a page's
// request to a server; this test does, so a request that left out its offset fails here.
func TestStoredKeysListsABucketPastOnePageWhileItChanges(t *testing.T) {
	t.Parallel()
	const bucket = "kv_stored_keys_pages"
	const count = 100_050
	_, kv := leaderReadBucket(t, bucket)
	ctx := testwait.Context(t)
	js := kv.Streams()
	prefix := subjectsPrefix(bucket)
	key := func(i int) string { return fmt.Sprintf("k%06d", i) }
	for i := range count {
		if _, err := js.PublishAsync(prefix+key(i), []byte("1")); err != nil {
			t.Fatalf("store key %d: %v", i, err)
		}
		if i%2000 == 1999 || i == count-1 {
			testwait.Receive(t, fmt.Sprintf("the stores up to key %d to be acknowledged", i), js.PublishAsyncComplete())
		}
	}
	stream, err := js.Stream(ctx, "KV_"+bucket)
	if err != nil {
		t.Fatalf("read the bucket's stream: %v", err)
	}
	info, err := stream.Info(ctx)
	if err != nil {
		t.Fatalf("read the bucket's stream state: %v", err)
	}
	through := info.State.LastSeq
	holdsEvery := func(t *testing.T, keys []string, from int) {
		t.Helper()
		listed := map[string]bool{}
		for _, k := range keys {
			listed[k] = true
		}
		for i := from; i < count; i++ {
			if !listed[key(i)] {
				t.Fatalf("StoredKeys listed %d keys and not %s, which the bucket holds throughout", len(keys), key(i))
			}
		}
	}

	t.Run("while a key is replaced between pages", func(t *testing.T) {
		asks := 0
		keys, err := storedKeys(prefix, through, func(offset int) (subjectsPage, error) {
			if asks == 1 {
				if _, err := kv.Put(key(count-1), []byte("2")); err != nil {
					return subjectsPage{}, fmt.Errorf("replace %s: %w", key(count-1), err)
				}
			}
			asks++
			return kv.subjectsPageAt(ctx, ">", offset)
		})
		if err != nil {
			t.Fatalf("StoredKeys of %d keys with one replaced after the first page = %v", count, err)
		}
		if asks < 2 {
			t.Fatalf("the list asked %d times, want a second page, asked after the replacement", asks)
		}
		holdsEvery(t, keys, 0)
	})

	t.Run("while a key before the page boundary is removed between pages", func(t *testing.T) {
		asks := 0
		keys, err := storedKeys(prefix, through, func(offset int) (subjectsPage, error) {
			if asks == 1 {
				if err := stream.Purge(ctx, jetstream.WithPurgeSubject(prefix+key(0))); err != nil {
					return subjectsPage{}, fmt.Errorf("purge %s: %w", key(0), err)
				}
			}
			asks++
			return kv.subjectsPageAt(ctx, ">", offset)
		})
		if err != nil {
			t.Fatalf("StoredKeys of %d keys with the first one removed after the first page = %v", count, err)
		}
		holdsEvery(t, keys, 1)
		if asks < 3 {
			t.Fatalf("the list asked %d times, want a step back past the removed subject", asks)
		}
	})
}

func TestStoredKeysListsEveryKeyTheStoreHoldsWhateverChangesBetweenItsPages(t *testing.T) {
	t.Parallel()
	const prefix = "$KV.b."
	for _, row := range []struct {
		name   string
		before map[int]func(s *pagedStore)
		must   []string
	}{
		{name: "a store that does not change", must: []string{"a", "b", "c", "d", "e"}},
		{
			name:   "a key replaced between pages",
			before: map[int]func(s *pagedStore){1: func(s *pagedStore) { s.replace("a") }, 2: func(s *pagedStore) { s.replace("d") }},
			must:   []string{"a", "b", "c", "d", "e"},
		},
		{
			name:   "keys added before the page boundary",
			before: map[int]func(s *pagedStore){1: func(s *pagedStore) { s.put("0a"); s.put("0b") }},
			must:   []string{"a", "b", "c", "d", "e"},
		},
		{
			name:   "a key before the page boundary removed",
			before: map[int]func(s *pagedStore){1: func(s *pagedStore) { s.remove("a") }},
			must:   []string{"b", "c", "d", "e"},
		},
		{
			name:   "the last key taken removed",
			before: map[int]func(s *pagedStore){1: func(s *pagedStore) { s.remove("b") }},
			must:   []string{"a", "c", "d", "e"},
		},
		{
			name:   "a key removed before the boundary and one added after it",
			before: map[int]func(s *pagedStore){1: func(s *pagedStore) { s.remove("a"); s.put("f") }},
			must:   []string{"b", "c", "d", "e"},
		},
		{
			name:   "every key at or before the boundary removed",
			before: map[int]func(s *pagedStore){1: func(s *pagedStore) { s.remove("a"); s.remove("b") }},
			must:   []string{"c", "d", "e"},
		},
		{
			name:   "the store ends before the page asked",
			before: map[int]func(s *pagedStore){1: func(s *pagedStore) { s.remove("c"); s.remove("d"); s.remove("e") }},
			must:   []string{"a", "b"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			store := newPagedStore(t, prefix, 2, "a", "b", "c", "d", "e")
			store.before = row.before
			keys, err := storedKeys(prefix, 3, store.read)
			if err != nil {
				t.Fatalf("storedKeys = %v, %v; want every key the store holds throughout", keys, err)
			}
			for _, key := range row.must {
				if !slices.Contains(keys, key) {
					t.Fatalf("storedKeys = %v after %d asks, want %s, which the store holds at every ask", keys, store.asks, key)
				}
			}
			for _, key := range keys {
				if !store.ever[key] {
					t.Fatalf("storedKeys = %v, listing %s, which the store never held as a key", keys, key)
				}
			}
			if len(keys) != len(slices.Compact(slices.Sorted(slices.Values(keys)))) {
				t.Fatalf("storedKeys = %v, listing a key twice", keys)
			}
		})
	}

	created := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	pages := func(t *testing.T, byOffset map[int]answer) func(int) (subjectsPage, error) {
		return func(offset int) (subjectsPage, error) {
			scripted, ok := byOffset[offset]
			if !ok {
				return subjectsPage{}, fmt.Errorf("no page scripted at offset %d", offset)
			}
			return scripted.page(t, prefix), nil
		}
	}
	for _, row := range []struct {
		name  string
		pages map[int]answer
		want  []string
		fails error
	}{
		{
			name:  "one page",
			pages: map[int]answer{0: {total: 2, first: 1, last: 3, msgs: 3, subjects: []string{"a", "b"}}},
			want:  []string{"a", "b"},
		},
		{
			name:  "a page short of the end that lists one subject",
			pages: map[int]answer{0: {total: 3, first: 1, last: 3, msgs: 3, subjects: []string{"a"}}},
			fails: ErrIncompleteKeyList,
		},
		{
			name:  "a page from a copy behind the sequence asked for",
			pages: map[int]answer{0: {total: 1, first: 1, last: 2, msgs: 2, subjects: []string{"a"}}},
			fails: ErrKeyListBehind,
		},
		{
			name:  "a page from a member while the stream has no leader",
			pages: map[int]answer{0: {total: 1, first: 1, last: 3, msgs: 3, subjects: []string{"a"}, leaderless: true, others: []string{"n1", "n2", "n3"}}},
			fails: ErrKeyListBehind,
		},
		{
			name:  "a page from a member while another server leads",
			pages: map[int]answer{0: {total: 1, first: 1, last: 3, msgs: 3, subjects: []string{"a"}, leader: "n1", others: []string{"n1", "n3"}}},
			fails: ErrKeyListBehind,
		},
		{
			name:  "a page from the leader of a clustered stream",
			pages: map[int]answer{0: {total: 1, first: 1, last: 3, msgs: 3, subjects: []string{"a"}, leader: "n2", others: []string{"n1", "n3"}}},
			want:  []string{"a"},
		},
		{
			name: "two pages of one stream",
			pages: map[int]answer{
				0: {total: 3, first: 1, last: 3, msgs: 3, subjects: []string{"a", "b"}, created: created, id: "stream-1"},
				1: {total: 3, first: 1, last: 4, msgs: 3, subjects: []string{"b", "c"}, created: created, id: "stream-1"},
			},
			want: []string{"a", "b", "c"},
		},
		{
			name: "a second page of a stream created later",
			pages: map[int]answer{
				0: {total: 3, first: 1, last: 3, msgs: 3, subjects: []string{"a", "b"}, created: created, id: "stream-1"},
				1: {total: 3, first: 1, last: 3, msgs: 3, subjects: []string{"b", "c"}, created: created.Add(time.Second), id: "stream-1"},
			},
			fails: ErrIncompleteKeyList,
		},
		{
			name: "a second page of a stream of another identity",
			pages: map[int]answer{
				0: {total: 3, first: 1, last: 3, msgs: 3, subjects: []string{"a", "b"}, created: created, id: "stream-1"},
				1: {total: 3, first: 1, last: 3, msgs: 3, subjects: []string{"b", "c"}, created: created, id: "stream-2"},
			},
			fails: ErrIncompleteKeyList,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			keys, err := storedKeys(prefix, 3, pages(t, row.pages))
			if row.fails != nil {
				if !errors.Is(err, row.fails) {
					t.Fatalf("storedKeys = %v, %v; want %v", keys, err, row.fails)
				}
				return
			}
			slices.Sort(keys)
			if err != nil || !slices.Equal(keys, row.want) {
				t.Fatalf("storedKeys = %v, %v; want %v", keys, err, row.want)
			}
		})
	}
	outside := map[int]answer{0: {total: 1, first: 1, last: 1, msgs: 1}}
	outsidePage := func(offset int) (subjectsPage, error) {
		page, err := pages(t, outside)(offset)
		page.State.Subjects = map[string]uint64{"$KV.other.a": 1}
		return page, err
	}
	if _, err := storedKeys(prefix, 0, outsidePage); err == nil || !strings.Contains(err.Error(), "outside "+prefix) {
		t.Fatalf("storedKeys of a subject outside the filter = %v, want it refused", err)
	}
}

type pagedStore struct {
	t        *testing.T
	prefix   string
	pageSize int
	keys     map[string]bool
	ever     map[string]bool
	lastSeq  uint64
	asks     int
	before   map[int]func(s *pagedStore)
}

func newPagedStore(t *testing.T, prefix string, pageSize int, keys ...string) *pagedStore {
	s := &pagedStore{t: t, prefix: prefix, pageSize: pageSize, keys: map[string]bool{}, ever: map[string]bool{}, lastSeq: 3}
	for _, key := range keys {
		s.put(key)
	}
	return s
}

func (s *pagedStore) put(key string) {
	s.keys[key], s.ever[key] = true, true
	s.lastSeq++
}

func (s *pagedStore) replace(key string) { s.lastSeq++ }

func (s *pagedStore) remove(key string) { delete(s.keys, key) }

func (s *pagedStore) read(offset int) (subjectsPage, error) {
	if change := s.before[s.asks]; change != nil {
		change(s)
	}
	s.asks++
	if s.asks > 100 {
		s.t.Fatalf("the list asked the store more than 100 times")
	}
	sorted := slices.Sorted(maps.Keys(s.keys))
	start := min(offset, len(sorted))
	end := min(start+s.pageSize, len(sorted))
	return answer{total: len(sorted), first: 1, last: s.lastSeq, msgs: uint64(len(sorted)), subjects: sorted[start:end]}.page(s.t, s.prefix), nil
}

type answer struct {
	total             int
	first, last, msgs uint64
	subjects          []string
	leader            string
	leaderless        bool
	others            []string
	created           time.Time
	id                string
}

func (a answer) page(t *testing.T, prefix string) subjectsPage {
	t.Helper()
	subjects := map[string]uint64{}
	for _, subject := range a.subjects {
		subjects[prefix+subject] = 1
	}
	cluster := map[string]any{"name": "c"}
	switch {
	case a.leaderless:
	case a.leader != "":
		cluster["leader"] = a.leader
	default:
		cluster["leader"] = "s1"
	}
	var peers []map[string]any
	for _, name := range a.others {
		peers = append(peers, map[string]any{"name": name, "current": true, "active": 1000000})
	}
	if peers != nil {
		cluster["replicas"] = peers
	}
	body := map[string]any{
		"type":    "io.nats.jetstream.api.v1.stream_info_response",
		"total":   a.total,
		"state":   map[string]any{"first_seq": a.first, "last_seq": a.last, "messages": a.msgs, "subjects": subjects},
		"cluster": cluster,
	}
	if !a.created.IsZero() {
		body["created"] = a.created
	}
	if a.id != "" {
		body["config"] = map[string]any{"metadata": map[string]string{StreamIDMetadataKey: a.id}}
	}
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("render the scripted answer: %v", err)
	}
	page, err := decodeSubjectsPage(data)
	if err != nil {
		t.Fatalf("decode the scripted answer: %v", err)
	}
	return page
}
