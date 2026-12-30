package bus_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const listedBucket = "envoy_test_listed_read"

func listedKeys(t *testing.T, url string) (natsgo.JetStreamContext, bus.KeyValue) {
	t.Helper()
	conn := testnats.Connect(t, url)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	kv, err := bus.EnsureKeyValue(testwait.Context(t), conn, js, &natsgo.KeyValueConfig{Bucket: listedBucket, Storage: natsgo.MemoryStorage})
	if err != nil {
		t.Fatalf("make the bucket: %v", err)
	}
	return js, kv
}

// TestAListedKeyTheLeaderCannotReadIsNoDeletedKey: a leader that cannot open the block of a message
// lists its key and finds no message there, the answer it also gives for a key that is gone.
func TestAListedKeyTheLeaderCannotReadIsNoDeletedKey(t *testing.T) {
	t.Parallel()
	const key = "asked"
	subject := testnats.KVSubject(listedBucket, key)
	kept := func(natsgo.KeyValue) error { return nil }
	deleted := func(kv natsgo.KeyValue) error { return kv.Delete(key) }
	purged := func(kv natsgo.KeyValue) error { return kv.Purge(key) }
	for _, row := range []struct {
		name   string
		then   func(natsgo.KeyValue) error
		missed int
		gone   int
		want   error
	}{
		{name: "a value", then: kept},
		{name: "a value read at the second try", then: kept, missed: 1},
		{name: "a value it cannot read", then: kept, missed: -1, want: bus.ErrUnreadableSubject},
		{name: "a deletion", then: deleted, want: natsgo.ErrKeyNotFound},
		{name: "a purge", then: purged, want: natsgo.ErrKeyNotFound},
		{name: "a deletion read at the second try", then: deleted, missed: 1, want: natsgo.ErrKeyNotFound},
		{name: "a deletion it cannot read", then: deleted, missed: -1, want: bus.ErrUnreadableSubject},
		{name: "a value gone before its first read", then: kept, gone: 1, want: natsgo.ErrKeyNotFound},
		{name: "a value gone before its second read", then: kept, missed: 1, gone: 2, want: natsgo.ErrKeyNotFound},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			js, held := listedKeys(t, url)
			unread := bustest.StartUnreadableKeys(t, url, listedBucket)
			_, kv := listedKeys(t, unread.URL())
			if _, err := held.Put(key, []byte("written")); err != nil {
				t.Fatalf("put %s: %v", key, err)
			}
			if err := row.then(held.Legacy()); err != nil {
				t.Fatalf("remove %s: %v", key, err)
			}
			reads := 0
			unread.Before(func(read bustest.StoredRead) {
				if read.Subject != subject {
					return
				}
				if reads++; reads == row.gone {
					if err := js.PurgeStream("KV_"+listedBucket, &natsgo.StreamPurgeRequest{Subject: subject}); err != nil {
						t.Errorf("remove every message on %s: %v", subject, err)
					}
				}
			})
			unread.Fail(bustest.LastRead, subject, row.missed)
			entry, err := kv.GetListedFromLeader(testwait.Context(t), key)
			if row.want == nil {
				if err != nil || entry.Key() != key || string(entry.Value()) != "written" {
					t.Fatalf("GetListedFromLeader = %v (%v), want the value of %s", entry, err, key)
				}
				return
			}
			if !errors.Is(err, row.want) || entry != nil {
				t.Fatalf("GetListedFromLeader = %v (%v), want no entry and %v", entry, err, row.want)
			}
			var named *bus.UnreadableSubjectError
			if errors.As(err, &named) && (named.Stream != "KV_"+listedBucket || named.Subject != subject || errors.Is(err, natsgo.ErrKeyNotFound)) {
				t.Fatalf("the key the leader does not read is %+v (%v), want %s on KV_%s, and no key not found", named, err, subject, listedBucket)
			}
		})
	}
}

type missingLeaderReads struct{ natsgo.KeyValue }

func (missingLeaderReads) NewestFromLeader(context.Context, string) (natsgo.KeyValueEntry, error) {
	return nil, natsgo.ErrKeyNotFound
}

func TestAMissedKeyWhoseListingFailsIsAnError(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	_, held := listedKeys(t, url)
	closed := testnats.Connect(t, url)
	streams, err := jetstream.New(closed)
	if err != nil {
		t.Fatalf("open the streams of a connection: %v", err)
	}
	closed.Close()
	kv := bus.NewKeyValue(missingLeaderReads{held.Legacy()}, held.WatchHandle(), streams)
	if entry, err := kv.GetListedFromLeader(testwait.Context(t), "asked"); !errors.Is(err, bus.ErrRequestLostWithConnection) || errors.Is(err, natsgo.ErrKeyNotFound) || entry != nil {
		t.Fatalf("GetListedFromLeader = %v (%v), want no entry and the listing's bus.ErrRequestLostWithConnection", entry, err)
	}
}

// TestTheNewestRevisionTheLeaderCannotReadIsNoEmptyBucket: a bucket that holds a message under the keys
// whose newest one is not read has a newest revision, unlike a bucket that holds none.
func TestTheNewestRevisionTheLeaderCannotReadIsNoEmptyBucket(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	_, held := listedKeys(t, url)
	unread := bustest.StartUnreadableKeys(t, url, listedBucket)
	_, kv := listedKeys(t, unread.URL())
	ctx := testwait.Context(t)
	if newest, err := kv.LastRevisionFromLeader(ctx, "asked.*"); err != nil || newest != 0 {
		t.Fatalf("the newest revision of an empty bucket = %d (%v), want 0", newest, err)
	}
	written, err := held.Put("asked.a", []byte("written"))
	if err != nil {
		t.Fatalf("put asked.a: %v", err)
	}
	unread.Fail(bustest.LastRead, testnats.KVSubject(listedBucket, "asked.*"), -1)
	if newest, err := kv.LastRevisionFromLeader(ctx, "asked.*"); newest != 0 || !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("the newest revision the leader does not read = %d (%v), want bus.ErrUnreadableSubject", newest, err)
	}
	unread.Heal()
	if newest, err := kv.LastRevisionFromLeader(ctx, "asked.*"); err != nil || newest != written {
		t.Fatalf("the newest revision = %d (%v), want %d", newest, err, written)
	}
}

func TestTheFirstMessageFromARevisionIsTheLeaders(t *testing.T) {
	t.Parallel()
	_, kv := listedKeys(t, testnats.URL(t))
	ctx := testwait.Context(t)
	first, err := kv.Put("asked.a", []byte("written"))
	if err != nil {
		t.Fatalf("put asked.a: %v", err)
	}
	if _, err := kv.Put("other", []byte("written")); err != nil {
		t.Fatalf("put other: %v", err)
	}
	if err := kv.Delete("asked.b"); err != nil {
		t.Fatalf("delete asked.b: %v", err)
	}
	for _, row := range []struct {
		from     uint64
		key      string
		revision uint64
		op       natsgo.KeyValueOp
	}{
		{first, "asked.a", first, natsgo.KeyValuePut},
		{first + 1, "asked.b", first + 2, natsgo.KeyValueDelete},
	} {
		entry, err := kv.NextFromLeader(ctx, "asked.*", row.from)
		if err != nil {
			t.Fatalf("the first message from revision %d: %v", row.from, err)
		}
		if entry.Key() != row.key || entry.Revision() != row.revision || entry.Operation() != row.op || entry.Created().IsZero() {
			t.Fatalf("the first message from revision %d is %s at %d, %v, written %s, want %s at %d, %v", row.from, entry.Key(), entry.Revision(), entry.Operation(), entry.Created(), row.key, row.revision, row.op)
		}
	}
	if entry, err := kv.NextFromLeader(ctx, "asked.*", first+3); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("the first message past the newest = %v (%v), want nats.ErrKeyNotFound", entry, err)
	}
}

func entriesOf(entries []natsgo.KeyValueEntry) []string {
	var read []string
	for _, entry := range entries {
		read = append(read, fmt.Sprintf("%s=%s (%v)", entry.Key(), entry.Value(), entry.Operation()))
	}
	return read
}

func TestAListingAnswersWhatItReadAndNamesTheKeysItDidNot(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	_, held := listedKeys(t, url)
	unread := bustest.StartUnreadableCopies(t, url, listedBucket)
	_, kv := listedKeys(t, unread.URL())
	ctx := testwait.Context(t)
	for _, key := range []string{"asked.a", "asked.b", "asked.c", "asked.d", "asked.e", "asked.f", "other"} {
		if _, err := held.Put(key, []byte("written")); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	if err := held.Delete("asked.f"); err != nil {
		t.Fatalf("delete asked.f: %v", err)
	}
	stored, err := held.ReadStreamState(ctx)
	if err != nil {
		t.Fatalf("read the stream's state: %v", err)
	}
	changes := map[string]func(){}
	for key, change := range map[string]func() error{
		"asked.c": func() error { return held.Delete("asked.c") },
		"asked.d": func() error {
			if err := held.Delete("asked.d"); err != nil {
				return err
			}
			_, err := held.Put("asked.d", []byte("again"))
			return err
		},
	} {
		changes[testnats.KVSubject(listedBucket, key)] = sync.OnceFunc(func() {
			if err := change(); err != nil {
				t.Errorf("change %s between the list and its read: %v", key, err)
			}
		})
	}
	unread.Before(func(read bustest.StoredRead) {
		if change := changes[read.Subject]; change != nil {
			change()
		}
	})
	for _, key := range []string{"asked.b", "asked.e"} {
		unread.Fail(bustest.LastRead, testnats.KVSubject(listedBucket, key), -1)
	}
	creates := testnats.FollowConsumerCreates(t, testnats.Connect(t, url), "KV_"+listedBucket)
	listed, err := kv.HeldEntries(ctx, "asked.*")
	if listed.State.LastSeq != stored.LastSeq {
		t.Errorf("HeldEntries lists the stream through %d, want %d", listed.State.LastSeq, stored.LastSeq)
	}
	if got, want := entriesOf(listed.Entries), []string{"asked.a=written (KeyValuePutOp)", "asked.d=again (KeyValuePutOp)"}; !slices.Equal(got, want) {
		t.Errorf("HeldEntries = %v, want %v", got, want)
	}
	var named *bus.UnreadKeysError
	if !errors.As(err, &named) || !slices.Equal(named.Keys, []string{"asked.b", "asked.e"}) || named.Bucket != listedBucket ||
		!errors.Is(err, bus.ErrUnreadableSubject) || errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Errorf("the error of HeldEntries is %v, want one that names asked.b and asked.e", err)
	}
	if made := creates.Take(t); len(made) != 3 {
		t.Errorf("HeldEntries made %d consumers, want one for each of three tries of another copy", len(made))
	}
	unread.Heal()
	if listed, err := kv.HeldEntries(ctx, "asked.*"); err != nil || len(listed.Entries) != 4 || len(listed.FromCopy) != 0 {
		t.Errorf("HeldEntries once the leader reads them = %v, %v from another copy (%v), want four live keys and none", entriesOf(listed.Entries), listed.FromCopy, err)
	}
	if made := creates.Take(t); len(made) != 0 {
		t.Errorf("HeldEntries made %d consumers where the leader reads each key, want none", len(made))
	}
}

// TestAListingTakesFromAnotherCopyOnlyWhereItIsAsNewAsTheList: the leader cannot read a value and an old
// deletion that it lists. A copy that delivers the leader's last revision holds each write before it, so its
// value is held and its deletion is gone. A copy that is behind may hold a deletion from before the value.
func TestAListingTakesFromAnotherCopyOnlyWhereItIsAsNewAsTheList(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	_, held := listedKeys(t, url)
	revisions := map[string]uint64{}
	put := func(key, value string) {
		t.Helper()
		revision, err := held.Put(key, []byte(value))
		if err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
		revisions[key] = revision
	}
	put("value", "before")
	put("gone", "before")
	if err := held.Delete("gone"); err != nil {
		t.Fatalf("delete gone: %v", err)
	}
	put("value", "written")
	put("last", "written")
	unread := bustest.StartUnreadableKeys(t, url, listedBucket)
	_, kv := listedKeys(t, unread.URL())
	for _, key := range []string{"gone", "value"} {
		unread.Fail(bustest.LastRead, testnats.KVSubject(listedBucket, key), -1)
	}
	entry := func(key string, revision uint64, op jetstream.KeyValueOp) copiedEntry {
		return copiedEntry{key: key, revision: revision, op: op}
	}
	last := entry("last", revisions["last"], jetstream.KeyValuePut)
	value := entry("value", revisions["value"], jetstream.KeyValuePut)
	refused := errors.New("the watch was refused")
	good, broken := copyAnswer{real: true}, copyAnswer{entries: []copiedEntry{last}}
	behindDeleted := copyAnswer{ends: true, entries: []copiedEntry{entry("value", 1, jetstream.KeyValueDelete), entry("gone", 2, jetstream.KeyValueDelete)}}
	behindHeld := copyAnswer{ends: true, entries: []copiedEntry{entry("value", 1, jetstream.KeyValuePut), entry("gone", 2, jetstream.KeyValuePut)}}
	const lastHeld, valueHeld, valueCopied = "last=written (KeyValuePutOp)", "value=written (KeyValuePutOp)", "value=copied (KeyValuePutOp)"
	neither := []string{"gone", "value"}
	for _, row := range []struct {
		name    string
		copies  []copyAnswer
		want    []string
		unread  []string
		watches int
		says    string
	}{
		{name: "a copy that reads both", copies: []copyAnswer{good}, want: []string{lastHeld, valueHeld}, watches: 1},
		{name: "the leader's own copy, then one that reads both", copies: []copyAnswer{broken, good}, want: []string{lastHeld, valueHeld}, watches: 2},
		{name: "two copies that are behind, then one that reads both", copies: []copyAnswer{behindDeleted, behindHeld, good}, want: []string{lastHeld, valueHeld}, watches: 3},
		{name: "copies that read neither", copies: []copyAnswer{broken}, want: []string{lastHeld}, unread: neither, watches: 3},
		{name: "copies that read the value alone", copies: []copyAnswer{{entries: []copiedEntry{value, last}}}, want: []string{lastHeld, valueCopied}, unread: []string{"gone"}, watches: 3},
		{name: "copies that are behind and hold a deletion of each", copies: []copyAnswer{behindDeleted}, want: []string{lastHeld}, unread: neither, watches: 3},
		{name: "copies that are behind and hold an older value of each", copies: []copyAnswer{behindHeld}, want: []string{lastHeld}, unread: neither, watches: 3},
		{name: "copies that deliver nothing and do not end", copies: []copyAnswer{{}}, want: []string{lastHeld}, unread: neither, watches: 3},
		{name: "watches that close", copies: []copyAnswer{{closes: true}}, want: []string{lastHeld}, unread: neither, watches: 3},
		{name: "watches that are not made", copies: []copyAnswer{{refused: refused}}, want: []string{lastHeld}, unread: neither, watches: 3, says: refused.Error()},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			copied := &copyWatches{KeyValue: kv.WatchHandle(), answers: row.copies}
			listed, err := bus.NewKeyValue(kv.Legacy(), copied, kv.Streams()).HeldEntries(testwait.Context(t), ">")
			if got := slices.Sorted(slices.Values(entriesOf(listed.Entries))); !slices.Equal(got, row.want) {
				t.Errorf("HeldEntries = %v, want %v", got, row.want)
			}
			if copied.made != row.watches {
				t.Errorf("the listing made %d watches, want %d", copied.made, row.watches)
			}
			if row.unread == nil {
				if err != nil || listed.FromCopy["value"] != revisions["value"] || listed.FromCopy["gone"] == 0 || len(listed.FromCopy) != 2 {
					t.Errorf("HeldEntries took %v from another copy (%v), want the revisions of value and gone, and no error", listed.FromCopy, err)
				}
				return
			}
			var named *bus.UnreadKeysError
			if !errors.As(err, &named) || !slices.Equal(slices.Sorted(slices.Values(named.Keys)), row.unread) || !errors.Is(err, bus.ErrUnreadableSubject) {
				t.Fatalf("HeldEntries answers %v, want an error that names %v", err, row.unread)
			}
			if errors.Is(err, refused) || !strings.Contains(err.Error(), row.says) {
				t.Errorf("the error is %v, want one that says %q and is none of the watch's own", err, row.says)
			}
		})
	}
}

// TestAListingThatAStartingMemberBeganAsksNoOtherCopy: the state before the list is the answer of a member
// that has no Raft node yet and holds nothing. Any copy passes its last sequence, 0, one that is behind too.
func TestAListingThatAStartingMemberBeganAsksNoOtherCopy(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	_, held := listedKeys(t, url)
	if _, err := held.Put("value", []byte("written")); err != nil {
		t.Fatalf("put value: %v", err)
	}
	unread := bustest.StartUnreadableKeys(t, url, listedBucket)
	member := testnats.StartStartingMember(t, unread.URL(), "KV_"+listedBucket)
	_, kv := listedKeys(t, member.URL())
	unread.Fail(bustest.LastRead, testnats.KVSubject(listedBucket, "value"), -1)
	member.Answers(func(ofSubjects bool) bool { return !ofSubjects })
	copied := &copyWatches{KeyValue: kv.WatchHandle(), answers: []copyAnswer{{ends: true, entries: []copiedEntry{{key: "value", revision: 1, op: jetstream.KeyValueDelete}}}}}
	listed, err := bus.NewKeyValue(kv.Legacy(), copied, kv.Streams()).HeldEntries(testwait.Context(t), ">")
	var named *bus.UnreadKeysError
	if !errors.As(err, &named) || !errors.Is(named.Copy, bus.ErrNotFromLeader) || copied.made != 0 {
		t.Errorf("HeldEntries = %v after %d watches (%v), want no watch and an error that names value and says that the leader did not answer", entriesOf(listed.Entries), copied.made, err)
	}
}

func TestAListingWhoseCallerLeavesDuringAWatchSaysSo(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	_, held := listedKeys(t, url)
	if _, err := held.Put("value", []byte("written")); err != nil {
		t.Fatalf("put value: %v", err)
	}
	unread := bustest.StartUnreadableKeys(t, url, listedBucket)
	_, kv := listedKeys(t, unread.URL())
	unread.Fail(bustest.LastRead, testnats.KVSubject(listedBucket, "value"), -1)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	copied := &copyWatches{KeyValue: kv.WatchHandle(), answers: []copyAnswer{{}}, before: cancel}
	_, err := bus.NewKeyValue(kv.Legacy(), copied, kv.Streams()).HeldEntries(ctx, ">")
	if !errors.Is(err, context.Canceled) || !errors.Is(err, bus.ErrUnreadableSubject) || copied.made != 1 {
		t.Errorf("HeldEntries answers %v after %d watches, want context.Canceled and bus.ErrUnreadableSubject after one", err, copied.made)
	}
}

func TestAListingReadsItsKeysTogetherAndAnswersInTheListsOrder(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	_, held := listedKeys(t, url)
	const keys = 40
	for i := range keys {
		if _, err := held.Put(fmt.Sprintf("key-%02d", i), []byte("written")); err != nil {
			t.Fatalf("put key %d: %v", i, err)
		}
	}
	ctx := testwait.Context(t)
	listed, err := held.StoredKeys(ctx, ">", 0)
	if err != nil {
		t.Fatalf("list the keys: %v", err)
	}
	together := &readsTogether{KeyValue: held.Legacy(), leader: held, all: make(chan struct{})}
	answer, err := bus.NewKeyValue(together, held.WatchHandle(), held.Streams()).HeldEntries(ctx, ">")
	if err != nil {
		t.Fatalf("HeldEntries: %v", err)
	}
	var got []string
	for _, entry := range answer.Entries {
		got = append(got, entry.Key())
	}
	if !slices.Equal(got, listed) {
		t.Errorf("HeldEntries answers %v, want the list's order %v", got, listed)
	}
	if most := together.most.Load(); most != 16 {
		t.Errorf("the leader was asked for %d keys at one time, want 16", most)
	}
}

// readsTogether holds the leader reads until 16 of them wait.
type readsTogether struct {
	natsgo.KeyValue
	leader    bus.KeyValue
	now, most atomic.Int32
	open      sync.Once
	all       chan struct{}
}

func (r *readsTogether) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	now := r.now.Add(1)
	defer r.now.Add(-1)
	for most := r.most.Load(); now > most && !r.most.CompareAndSwap(most, now); most = r.most.Load() {
	}
	if now == 16 {
		r.open.Do(func() { close(r.all) })
	}
	select {
	case <-r.all:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return r.leader.NewestFromLeader(ctx, key)
}

// copyWatches answers the watches of a listing in turn, each as a copy of the stream, and the last answer
// for each watch after them.
type copyWatches struct {
	jetstream.KeyValue
	answers []copyAnswer
	made    int
	before  func()
}

// copyAnswer is what one copy delivers: its entries, then the end marker where ends says so. A real one is
// the server's own.
type copyAnswer struct {
	entries            []copiedEntry
	real, ends, closes bool
	refused            error
}

func (w *copyWatches) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	answer := w.answers[min(w.made, len(w.answers)-1)]
	w.made++
	if w.before != nil {
		w.before()
	}
	switch {
	case answer.refused != nil:
		return nil, answer.refused
	case answer.real:
		return w.KeyValue.Watch(ctx, keys, opts...)
	}
	watch := &copyWatch{updates: make(chan jetstream.KeyValueEntry, len(answer.entries)+1)}
	for _, entry := range answer.entries {
		watch.updates <- entry
	}
	if answer.ends {
		watch.updates <- nil
	}
	if answer.closes {
		_ = watch.Stop()
	}
	return watch, nil
}

type copyWatch struct {
	updates chan jetstream.KeyValueEntry
	stop    sync.Once
}

func (w *copyWatch) Updates() <-chan jetstream.KeyValueEntry { return w.updates }

func (w *copyWatch) Stop() error {
	w.stop.Do(func() { close(w.updates) })
	return nil
}

func (w *copyWatch) Error() <-chan error { return nil }

type copiedEntry struct {
	key      string
	revision uint64
	op       jetstream.KeyValueOp
}

func (e copiedEntry) Bucket() string                  { return listedBucket }
func (e copiedEntry) Key() string                     { return e.key }
func (e copiedEntry) Value() []byte                   { return []byte("copied") }
func (e copiedEntry) Revision() uint64                { return e.revision }
func (e copiedEntry) Created() time.Time              { return time.Time{} }
func (e copiedEntry) Delta() uint64                   { return 0 }
func (e copiedEntry) Operation() jetstream.KeyValueOp { return e.op }

func TestAListingCutShortAnswersWhatItReadWithTheErrorThatCutIt(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	_, held := listedKeys(t, url)
	unread := bustest.StartUnreadableKeys(t, url, listedBucket)
	_, kv := listedKeys(t, unread.URL())
	for _, key := range []string{"asked.a", "asked.b", "asked.c", "asked.d"} {
		if _, err := held.Put(key, []byte("written")); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	unread.Fail(bustest.LastRead, testnats.KVSubject(listedBucket, "asked.a"), -1)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	unread.Before(func(read bustest.StoredRead) {
		if read.Subject == testnats.KVSubject(listedBucket, "asked.c") {
			cancel()
		}
	})
	listed, err := kv.HeldEntries(ctx, "asked.*")
	var named *bus.UnreadKeysError
	if !errors.Is(err, context.Canceled) || errors.As(err, &named) {
		t.Errorf("HeldEntries cut at asked.c = %v (%v), want context.Canceled and no list of unread keys", entriesOf(listed.Entries), err)
	}
}
