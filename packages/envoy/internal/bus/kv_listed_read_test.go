package bus_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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

func TestAKeyInABlockTheLeaderCannotOpenIsOneItDoesNotReturn(t *testing.T) {
	t.Parallel()
	bus.SkipAsRoot(t)
	const key, keys = "asked.a", "asked.*"
	server, url := testnats.Start(t)
	js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	held, err := js.CreateKeyValue(bus.GuardBucket(listedBucket, 1))
	if err != nil {
		t.Fatalf("make the bucket: %v", err)
	}
	written, err := held.PutString(key, "written")
	if err != nil {
		t.Fatalf("put %s: %v", key, err)
	}
	if _, err := held.PutString("beside", "keeps the block's file when the key leaves"); err != nil {
		t.Fatalf("put a second key in the block of %s: %v", key, err)
	}
	last := bus.RollPastFirstBlock(t, held)
	block := bus.FirstBlock(t, server, "KV_"+listedBucket)
	server.Stop(t)
	bus.MakeUnopenable(t, block)
	server.Start(t)
	if js, err = testnats.Connect(t, url).JetStream(testnats.MaxWait(t)); err != nil {
		t.Fatalf("open JetStream after the damage: %v", err)
	}
	var leaves atomic.Bool
	infos := testnats.StartPublishRewriteRelayOn(t, url, "$JS.API.STREAM.INFO.KV_"+listedBucket, func(request []byte) ([]byte, error) {
		if leaves.CompareAndSwap(true, false) {
			bus.RestorePermissions(t, block)
			if err := js.PurgeStream("KV_"+listedBucket, &natsgo.StreamPurgeRequest{Subject: testnats.KVSubject(listedBucket, key)}); err != nil {
				t.Errorf("remove %s before the leader lists it: %v", key, err)
			}
		}
		return request, nil
	})
	conn := testnats.Connect(t, infos.URL())
	relayed, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream through the list's relay: %v", err)
	}
	ctx := testwait.Context(t)
	kv, err := bus.OpenKeyValue(ctx, conn, relayed, listedBucket)
	if err != nil {
		t.Fatalf("open the bucket after the damage: %v", err)
	}
	if newest, err := kv.LastRevisionFromLeader(ctx, "filler"); err != nil || newest != last {
		t.Fatalf("the newest revision of a key in a block that opens = %d (%v), want %d", newest, err, last)
	}
	if entry, err := kv.GetListedFromLeader(ctx, key); !errors.Is(err, bus.ErrUnreadableSubject) || entry != nil {
		t.Errorf("GetListedFromLeader = %v (%v), want no entry and bus.ErrUnreadableSubject", entry, err)
	}
	if newest, err := kv.LastRevisionFromLeader(ctx, keys); !errors.Is(err, bus.ErrUnreadableSubject) || newest != 0 {
		t.Errorf("LastRevisionFromLeader = %d (%v), want 0 and bus.ErrUnreadableSubject", newest, err)
	}
	if entry, err := kv.NextFromLeader(ctx, keys, written); !errors.Is(err, natsgo.ErrKeyNotFound) || entry != nil {
		t.Errorf("NextFromLeader = %v (%v), want no entry and nats.ErrKeyNotFound", entry, err)
	}
	leaves.Store(true)
	if entry, err := kv.GetListedFromLeader(ctx, key); !errors.Is(err, natsgo.ErrKeyNotFound) || entry != nil {
		t.Errorf("GetListedFromLeader of a key that left after its block could not open = %v (%v), want no entry and nats.ErrKeyNotFound", entry, err)
	}
}

func TestTheFirstMessageFromARevisionIsTheLeaders(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	_, kv := listedKeys(t, url)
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
	conn, servers := testnats.Connect(t, url), 0
	for _, form := range testnats.ServerWrites() {
		revision := form.Write(t, conn, listedBucket, "asked.c", "written")
		entry, err := kv.NextFromLeader(ctx, "asked.*", revision)
		if err != nil {
			t.Fatalf("%s, read from its revision %d: %v", form.Name, revision, err)
		}
		newest, err := kv.NewestFromLeader(ctx, "asked.c")
		if err != nil {
			t.Fatalf("%s, read as the key's newest: %v", form.Name, err)
		}
		read, want := bus.LeaderEntryOf(entry), bus.LeaderEntryOf(newest)
		if !reflect.DeepEqual(read, want) {
			t.Fatalf("%s, read from its revision, is %+v, want %+v, as the read of the key's newest", form.Name, read, want)
		}
		if read.Kind == bus.LeaderServerWritten {
			servers++
		}
	}
	if servers == 0 {
		t.Fatal("no form was read as an entry that the server wrote")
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
	neither, deletedAt := []string{"gone", "value"}, revisions["gone"]+1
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
				if err != nil || !slices.Equal(slices.Sorted(slices.Values(listed.FromCopy)), neither) || len(listed.Deleted) != 1 || listed.Deleted["gone"] != deletedAt {
					t.Errorf("HeldEntries took %v from another copy and holds the deletions %v (%v), want both keys, gone deleted at %d, and no error", listed.FromCopy, listed.Deleted, err, deletedAt)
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

type changingListing struct {
	js      natsgo.JetStreamContext
	held    bus.KeyValue
	kv      bus.KeyValue
	deleted uint64
	first   uint64
	onList  func()
	onWatch func()
	began   atomic.Bool
}

func newChangingListing(t *testing.T, later ...string) *changingListing {
	t.Helper()
	url := testnats.URL(t)
	l := &changingListing{}
	l.js, l.held = listedKeys(t, url)
	l.put(t, "switched", "before")
	if err := l.held.Delete("switched"); err != nil {
		t.Fatalf("delete switched: %v", err)
	}
	l.deleted = 2
	for _, key := range later {
		l.put(t, key, "again")
	}
	l.first = l.put(t, "last", "written")
	unread := bustest.StartUnreadableKeys(t, url, listedBucket)
	infos := testnats.StartPublishRewriteRelayOn(t, unread.URL(), "$JS.API.STREAM.INFO.KV_"+listedBucket, func(data []byte) ([]byte, error) {
		if change := l.onList; change != nil && l.began.Load() && strings.Contains(string(data), `"subjects_filter"`) {
			l.onList = nil
			change()
		}
		return data, nil
	})
	_, l.kv = listedKeys(t, infos.URL())
	unread.Fail(bustest.LastRead, testnats.KVSubject(listedBucket, "switched"), -1)
	return l
}

func (l *changingListing) put(t *testing.T, key, value string) uint64 {
	t.Helper()
	revision, err := l.held.Put(key, []byte(value))
	if err != nil {
		t.Errorf("put %s: %v", key, err)
	}
	return revision
}

func (l *changingListing) list(t *testing.T, then copyAnswer) (bus.Held, error) {
	t.Helper()
	old := copyAnswer{ends: true, entries: []copiedEntry{
		{key: "switched", revision: l.deleted, op: jetstream.KeyValueDelete}, {key: "last", revision: l.first, op: jetstream.KeyValuePut}}}
	copied := &copyWatches{KeyValue: l.kv.WatchHandle(), answers: []copyAnswer{old, then}, before: func() {
		if change := l.onWatch; change != nil {
			l.onWatch = nil
			change()
		}
	}}
	l.began.Store(true)
	return bus.NewKeyValue(l.kv.Legacy(), copied, l.kv.Streams()).HeldEntries(testwait.Context(t), ">")
}

// TestAListingTakesNoCopyThatMissedAWrite: a copy reaches the last sequence of the listing's first state and
// did not deliver the newest entry of "switched". Before the list, that entry was written after the state was
// read. During the watch, a write replaced the entry that the copy would have delivered next.
func TestAListingTakesNoCopyThatMissedAWrite(t *testing.T) {
	t.Parallel()
	for _, when := range []string{"before the list", "during the watch"} {
		for _, row := range []struct {
			name string
			then copyAnswer
			want []string
		}{
			{name: "no copy has it", then: copyAnswer{ends: true}, want: []string{"last=written (KeyValuePutOp)"}},
			{name: "the next copy has it", then: copyAnswer{real: true}, want: []string{"last=written (KeyValuePutOp)", "switched=newest (KeyValuePutOp)"}},
		} {
			t.Run(when+" and "+row.name, func(t *testing.T) {
				t.Parallel()
				var l *changingListing
				if when == "before the list" {
					l = newChangingListing(t)
					l.onList = func() { l.put(t, "switched", "newest") }
				} else {
					l = newChangingListing(t, "switched")
					l.onWatch = func() { l.put(t, "switched", "newest") }
				}
				listed, err := l.list(t, row.then)
				if got := slices.Sorted(slices.Values(entriesOf(listed.Entries))); !slices.Equal(got, row.want) {
					t.Errorf("HeldEntries = %v, want %v", got, row.want)
				}
				if whole := len(row.want) == 2; errors.Is(err, bus.ErrUnreadableSubject) == whole {
					t.Errorf("HeldEntries answers %v, want an unread key %t", err, !whole)
				}
			})
		}
	}
}

// TestAListingAnswersItsFirstState: a key written after the list is not in it, so the state of the answer is
// the one from before the list, and the next look sees that the stream changed.
func TestAListingAnswersItsFirstState(t *testing.T) {
	t.Parallel()
	l := newChangingListing(t)
	l.onWatch = func() { l.put(t, "later", "written") }
	listed, err := l.list(t, copyAnswer{real: true})
	if err != nil {
		t.Fatalf("HeldEntries: %v", err)
	}
	if got := entriesOf(listed.Entries); !slices.Equal(got, []string{"last=written (KeyValuePutOp)"}) {
		t.Errorf("HeldEntries = %v, want last alone", got)
	}
	now, err := l.held.ReadStreamState(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the stream's state: %v", err)
	}
	if listed.State.LastSeq != l.first || now.Unchanged(listed.State) {
		t.Errorf("the listing answers the state through %d, and the stream now goes through %d; want the first state's %d, which the next look reads as changed", listed.State.LastSeq, now.LastSeq, l.first)
	}
}

// TestAListingTakesNoCopyOfAStreamThatWasMadeAgain: the bucket is made again during the watch. An entry of
// the new stream says nothing of the list.
func TestAListingTakesNoCopyOfAStreamThatWasMadeAgain(t *testing.T) {
	t.Parallel()
	l := newChangingListing(t)
	l.onWatch = func() {
		if err := l.js.DeleteKeyValue(listedBucket); err != nil {
			t.Errorf("delete the bucket: %v", err)
		}
		made, err := l.js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: listedBucket, Storage: natsgo.MemoryStorage})
		if err != nil {
			t.Errorf("make the bucket again: %v", err)
			return
		}
		for range l.first + 1 {
			if _, err := made.Put("switched", []byte("of the new stream")); err != nil {
				t.Errorf("put switched again: %v", err)
			}
		}
	}
	listed, err := l.list(t, copyAnswer{real: true})
	if !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Errorf("HeldEntries = %v (%v), want an error that names switched", entriesOf(listed.Entries), err)
	}
}

// TestAListingTakesNoCopyThatAStartingMemberVouchesFor: a member that has no Raft node yet and holds nothing
// answers each question for the stream's state after a watch. It names itself as the leader.
func TestAListingTakesNoCopyThatAStartingMemberVouchesFor(t *testing.T) {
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
	copied := &copyWatches{KeyValue: kv.WatchHandle(), answers: []copyAnswer{{ends: true, entries: []copiedEntry{{key: "value", revision: 1, op: jetstream.KeyValueDelete}}}},
		before: func() { member.Answers(func(ofSubjects bool) bool { return !ofSubjects }) }}
	listed, err := bus.NewKeyValue(kv.Legacy(), copied, kv.Streams()).HeldEntries(testwait.Context(t), ">")
	var named *bus.UnreadKeysError
	if !errors.As(err, &named) || !errors.Is(named.Copy, bus.ErrNotFromLeader) {
		t.Errorf("HeldEntries = %v (%v), want an error that names value and says that the leader did not answer", entriesOf(listed.Entries), err)
	}
}

// TestAListingIsWholeBesideAMemberThatKnowsNoLeader: such a member answers the first asking of each question for
// the stream's state and of each read of a message. The questions are asked again, and the leader answers them.
// So another copy is asked only for a key that the leader cannot read, and one watch of it is enough.
func TestAListingIsWholeBesideAMemberThatKnowsNoLeader(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		unread bool
		copied int
	}{
		{name: "where the leader reads each key"},
		{name: "where the leader cannot read one", unread: true, copied: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			_, held := listedKeys(t, url)
			for _, key := range []string{"first", "second", "third"} {
				if _, err := held.Put(key, []byte("written")); err != nil {
					t.Fatalf("put %s: %v", key, err)
				}
			}
			unread := bustest.StartUnreadableKeys(t, url, listedBucket)
			if row.unread {
				unread.Fail(bustest.LastRead, testnats.KVSubject(listedBucket, "second"), -1)
			}
			_, kv := listedKeys(t, testnats.StartLeaderlessMember(t, unread.URL(), "KV_"+listedBucket).URL())
			copied := &copyWatches{KeyValue: kv.WatchHandle(), answers: []copyAnswer{{real: true}}}
			listed, err := bus.NewKeyValue(kv.Legacy(), copied, kv.Streams()).HeldEntries(testwait.Context(t), ">")
			if want := []string{"first=written (KeyValuePutOp)", "second=written (KeyValuePutOp)", "third=written (KeyValuePutOp)"}; err != nil || !slices.Equal(entriesOf(listed.Entries), want) {
				t.Errorf("HeldEntries = %v (%v), want %v", entriesOf(listed.Entries), err, want)
			}
			if len(listed.FromCopy) != row.copied || copied.made != row.copied {
				t.Errorf("the listing made %d watches and took %v from another copy, want %d", copied.made, listed.FromCopy, row.copied)
			}
		})
	}
}

// TestAListingGoesOnWhereNoLeaderAnswers: such a member answers each asking of a question. Another copy then
// answers for the keys. A watch proves nothing where the state after it is the member's.
func TestAListingGoesOnWhereNoLeaderAnswers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                  string
		lost, watches, copied int
	}{
		{name: "for the keys", watches: 1, copied: 2},
		{name: "for the keys and the state after the first watch", lost: 1, watches: 2, copied: 2},
		{name: "for the keys and the state after each watch", lost: 3, watches: 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			_, held := listedKeys(t, url)
			var entries []copiedEntry
			for _, key := range []string{"first", "second"} {
				revision, err := held.Put(key, []byte("written"))
				if err != nil {
					t.Fatalf("put %s: %v", key, err)
				}
				entries = append(entries, copiedEntry{key: key, revision: revision, op: jetstream.KeyValuePut})
			}
			member := testnats.StartLeaderlessMember(t, url, "KV_"+listedBucket)
			_, kv := listedKeys(t, member.URL())
			member.Answers(testnats.AnswersNever, testnats.AnswersAlone)
			copied := &copyWatches{KeyValue: kv.WatchHandle(), answers: []copyAnswer{{ends: true, entries: entries}}}
			copied.before = func() {
				states := testnats.AnswersNever
				if copied.made <= row.lost {
					states = testnats.AnswersAlone
				}
				member.Answers(states, testnats.AnswersAlone)
			}
			listed, err := bus.NewKeyValue(kv.Legacy(), copied, kv.Streams()).HeldEntries(testwait.Context(t), ">")
			if copied.made != row.watches || len(listed.FromCopy) != row.copied || len(listed.Entries) != row.copied {
				t.Errorf("the listing made %d watches and took %v from them, want %d watches and %d keys", copied.made, listed.FromCopy, row.watches, row.copied)
			}
			if row.copied != 0 {
				if err != nil {
					t.Errorf("HeldEntries: %v", err)
				}
				return
			}
			var named *bus.UnreadKeysError
			if !errors.As(err, &named) || len(named.Keys) != 2 || !errors.Is(named.Copy, bus.ErrNotFromLeader) {
				t.Errorf("HeldEntries = %v (%v), want an error that names both keys and says that no leader answered", entriesOf(listed.Entries), err)
			}
		})
	}
}

// TestAListingRefusesAListFromBeforeItsState: a former leader that does not know it yet can answer the list
// after its successor gave the state. The list then lacks a write that the state holds.
func TestAListingRefusesAListFromBeforeItsState(t *testing.T) {
	t.Parallel()
	_, held := listedKeys(t, testnats.URL(t))
	if _, err := held.Put("value", []byte("written")); err != nil {
		t.Fatalf("put value: %v", err)
	}
	ctx := testwait.Context(t)
	state, err := held.ReadLeadersState(ctx)
	if err != nil {
		t.Fatalf("read the stream's state: %v", err)
	}
	if listed, err := held.HeldEntriesFrom(ctx, ">", state); err != nil || len(listed.Entries) != 1 || listed.State != state {
		t.Fatalf("HeldEntriesFrom the state = %v (%v), want the key and that state", entriesOf(listed.Entries), err)
	}
	state.LastSeq++
	if listed, err := held.HeldEntriesFrom(ctx, ">", state); !errors.Is(err, bus.ErrKeyListBehind) || len(listed.Entries) != 0 {
		t.Errorf("HeldEntriesFrom a state one write later = %v (%v), want bus.ErrKeyListBehind", entriesOf(listed.Entries), err)
	}
}

// TestAKeyThatTheLeaderListedIsUnreadWhereTheSecondReadFails: the first read finds no message, and the leader
// lists the key. Whatever then fails the second read, the key is unread and not missing. The end of the caller's
// own time stays what it is.
func TestAKeyThatTheLeaderListedIsUnreadWhereTheSecondReadFails(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, answer string
		cancels      bool
		cause        error
	}{
		{name: "no leader answers", answer: testnats.Unavailable, cause: bus.ErrNoLeaderAnswered},
		{name: "the connection is lost", cause: bus.ErrRequestLostWithConnection},
		{name: "the caller ends", cancels: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			_, held := listedKeys(t, url)
			if _, err := held.Put("value", []byte("written")); err != nil {
				t.Fatalf("put value: %v", err)
			}
			unread := bustest.StartUnreadableKeys(t, url, listedBucket)
			unread.Fail(bustest.LastRead, testnats.KVSubject(listedBucket, "value"), 1)
			reads := testnats.StartUnansweredRelayOn(t, unread.URL(), "$JS.API.STREAM.MSG.GET.KV_"+listedBucket)
			client := bustest.Client(t, reads.URL())
			kv, err := bus.OpenKeyValue(testwait.Context(t), client.Connection(), client.JS(), listedBucket)
			if err != nil {
				t.Fatalf("open the bucket: %v", err)
			}
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			failing := &failingSecondRead{KeyValue: kv.Legacy(), kv: kv}
			switch {
			case row.answer != "":
				testnats.RespondOn(t, testnats.Connect(t, url), "test.second-read", row.answer)
				reads.Misdirect(1, math.MaxInt, "test.second-read")
			case row.cancels:
				failing.second = func() error { cancel(); return ctx.Err() }
			default:
				failing.second = func() error { return fmt.Errorf("read value: %w", bus.ErrRequestLostWithConnection) }
			}
			asked := kv
			if failing.second != nil {
				asked = bus.NewKeyValue(failing, kv.WatchHandle(), kv.Streams())
			}
			entry, err := asked.GetListedFromLeader(ctx, "value")
			if entry != nil || errors.Is(err, natsgo.ErrKeyNotFound) {
				t.Fatalf("GetListedFromLeader = %v (%v), want an error, and none that says that the key is missing", entry, err)
			}
			if row.cancels {
				if !errors.Is(err, context.Canceled) || errors.Is(err, bus.ErrUnreadableSubject) {
					t.Errorf("GetListedFromLeader = %v, want context.Canceled alone", err)
				}
			} else if !errors.Is(err, bus.ErrUnreadableSubject) || !errors.Is(err, row.cause) {
				t.Errorf("GetListedFromLeader = %v, want bus.ErrUnreadableSubject with its cause %v", err, row.cause)
			}
		})
	}
}

type failingSecondRead struct {
	natsgo.KeyValue
	kv     bus.KeyValue
	reads  int
	second func() error
}

func (f *failingSecondRead) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	if f.reads++; f.reads == 2 {
		return nil, f.second()
	}
	return f.kv.NewestFromLeader(ctx, key)
}

// TestAListedKeyThatIsThenNotThereIsUnread: the leader lists the key, and at its read finds no message and lists
// it no longer, as a former leader answers that never knew it. A deletion keeps its marker, so no listing leaves
// such a key out in silence.
func TestAListedKeyThatIsThenNotThereIsUnread(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	js, held := listedKeys(t, url)
	for _, key := range []string{"value", "last"} {
		if _, err := held.Put(key, []byte("written")); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	subject := testnats.KVSubject(listedBucket, "value")
	unread := bustest.StartUnreadableKeys(t, url, listedBucket)
	unread.Before(func(read bustest.StoredRead) {
		if read.Subject == subject {
			if err := js.PurgeStream("KV_"+listedBucket, &natsgo.StreamPurgeRequest{Subject: subject}); err != nil {
				t.Errorf("take value out of the stream: %v", err)
			}
		}
	})
	_, kv := listedKeys(t, unread.URL())
	listed, err := kv.HeldEntries(testwait.Context(t), ">")
	var named *bus.UnreadKeysError
	if !errors.As(err, &named) || !slices.Equal(named.Keys, []string{"value"}) {
		t.Errorf("HeldEntries = %v (%v), want an error that names value", entriesOf(listed.Entries), err)
	}
}

// TestAnAnswerThatIsNotJSONIsNotAskedAgain: such an answer says nothing of who leads the stream, and no second
// question makes it readable. The state, a list of the keys and the read of a key end with it at once.
func TestAnAnswerThatIsNotJSONIsNotAskedAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, subject string
		ask           func(ctx context.Context, kv bus.KeyValue) error
	}{
		{"the state", "STREAM.INFO", func(ctx context.Context, kv bus.KeyValue) error { _, err := kv.ReadLeadersState(ctx); return err }},
		{"a list of the keys", "STREAM.INFO", func(ctx context.Context, kv bus.KeyValue) error { _, err := kv.StoredKeys(ctx, ">", 0); return err }},
		{"the read of a key", "STREAM.MSG.GET", func(ctx context.Context, kv bus.KeyValue) error {
			_, err := kv.GetListedFromLeader(ctx, "value")
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			_, held := listedKeys(t, url)
			if _, err := held.Put("value", []byte("written")); err != nil {
				t.Fatalf("put value: %v", err)
			}
			relay := testnats.StartUnansweredRelayOn(t, url, "$JS.API."+row.subject+".KV_"+listedBucket)
			_, kv := listedKeys(t, relay.URL())
			testnats.RespondOn(t, testnats.Connect(t, url), "test.not-json", "not JSON")
			relay.Misdirect(0, math.MaxInt, "test.not-json")
			if err := row.ask(testwait.Context(t), kv); err == nil || errors.Is(err, bus.ErrNoLeaderAnswered) || errors.Is(err, bus.ErrNotFromLeader) {
				t.Errorf("the answer that is not JSON gives %v, want its own error", err)
			}
			if got := relay.Sent(); got != 1 {
				t.Errorf("the question was sent %d times, want once", got)
			}
		})
	}
}

// TestAKeyThatTheLeaderListedIsUnreadWhereTheLastListFails: the leader lists the key and finds no message, and
// the list after the second read fails. The key is there, so the answer is no failed list alone.
func TestAKeyThatTheLeaderListedIsUnreadWhereTheLastListFails(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	_, held := listedKeys(t, url)
	if _, err := held.Put("value", []byte("written")); err != nil {
		t.Fatalf("put value: %v", err)
	}
	unread := bustest.StartUnreadableKeys(t, url, listedBucket)
	unread.Fail(bustest.LastRead, testnats.KVSubject(listedBucket, "value"), -1)
	lists := testnats.StartUnansweredSubjectInfoRelayOn(t, unread.URL(), "KV_"+listedBucket, testnats.KVSubject(listedBucket, "value"))
	testnats.RespondOn(t, testnats.Connect(t, url), "test.failed-list", `{"type":"io.nats.jetstream.api.v1.stream_info_response",`+testnats.Unavailable[1:])
	_, kv := listedKeys(t, lists.URL())
	lists.Misdirect(1, math.MaxInt, "test.failed-list")
	entry, err := kv.GetListedFromLeader(testwait.Context(t), "value")
	if !errors.Is(err, bus.ErrUnreadableSubject) || !strings.Contains(fmt.Sprint(err), "temporarily unavailable") || entry != nil {
		t.Errorf("GetListedFromLeader = %v (%v), want bus.ErrUnreadableSubject that says why the list failed", entry, err)
	}
}

// TestAListingsLimitsLeaveAListenerTimeForAnother: a listener keeps its last list for 30 seconds. The reads of
// the keys end after 6 seconds, the questions to a leader beside another server's answers after 1, and each
// watch of a copy after 1, so that a listing ends within the 10 seconds that a listener gives it. The reads of
// the keys share one second of questions, also where a question gets no answer at all.
func TestAListingsLimitsLeaveAListenerTimeForAnother(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		keys          int
		silent        bool
		listed        bool
		states, reads testnats.Answering
		copies        copyAnswer
		ends          []time.Duration
		want          error
	}{
		{name: "a leader that answers no read of a key", keys: 1, silent: true, ends: []time.Duration{6 * time.Second}, want: context.DeadlineExceeded},
		{name: "a key that no leader answers for, and copies that deliver nothing", keys: 1, reads: testnats.AnswersAlone,
			ends: []time.Duration{time.Second, 2 * time.Second, 3 * time.Second, 4 * time.Second}, want: bus.ErrUnreadableSubject},
		{name: "forty keys that no leader answers for, and a copy that reads them", keys: 40, reads: testnats.AnswersAlone, copies: copyAnswer{real: true}, ends: []time.Duration{time.Second}},
		{name: "a key whose second question gets no answer, and a copy that reads it", keys: 1, reads: testnats.AnswersOnce, copies: copyAnswer{real: true}, ends: []time.Duration{time.Second}},
		{name: "a state that no leader answers for", keys: 1, states: testnats.AnswersAlone, ends: []time.Duration{time.Second}, want: bus.ErrNotFromLeader},
		{name: "a list of the keys that no leader answers for", keys: 1, listed: true, states: testnats.AnswersAlone, ends: []time.Duration{time.Second}, want: bus.ErrNotFromLeader},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			_, held := listedKeys(t, url)
			for i := range row.keys {
				if _, err := held.Put(fmt.Sprintf("key-%02d", i), []byte("written")); err != nil {
					t.Fatalf("put key %d: %v", i, err)
				}
			}
			state, err := held.ReadLeadersState(testwait.Context(t))
			if err != nil {
				t.Fatalf("read the leader's state: %v", err)
			}
			reads := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.MSG.GET.KV_"+listedBucket)
			target := reads.URL()
			if !row.silent {
				member := testnats.StartLeaderlessMember(t, target, "KV_"+listedBucket)
				member.Answers(row.states, row.reads)
				target = member.URL()
			}
			start := time.Now()
			fake := clocktest.New(start)
			client := bustest.Client(t, target, bus.WithClock(fake))
			kv, err := bus.OpenKeyValue(testwait.Context(t), client.Connection(), client.JS(), listedBucket)
			if err != nil {
				t.Fatalf("open the bucket: %v", err)
			}
			if row.silent {
				reads.Arm(math.MaxInt)
			}
			type answer struct {
				entries int
				err     error
			}
			ended := make(chan answer, 1)
			go func() {
				copied := &copyWatches{KeyValue: kv.WatchHandle(), answers: []copyAnswer{row.copies}}
				asked := bus.NewKeyValue(kv.Legacy(), copied, kv.Streams())
				list := func() (bus.Held, error) { return asked.HeldEntries(context.Background(), ">") }
				if row.listed {
					list = func() (bus.Held, error) { return asked.HeldEntriesFrom(context.Background(), ">", state) }
				}
				listed, err := list()
				ended <- answer{len(listed.Entries), err}
			}()
			for _, after := range row.ends {
				end := start.Add(after)
				fake.AwaitArmedCountAt(t, fmt.Sprintf("the limit %s after the start", after), end, min(row.keys, 16))
				fake.Set(end.Add(-time.Nanosecond))
				select {
				case early := <-ended:
					t.Fatalf("the listing ended before %s: %+v", after, early)
				default:
				}
				fake.Set(end)
			}
			got := testwait.Receive(t, "the listing to end at its last limit", ended)
			if !errors.Is(got.err, row.want) || row.want == nil && got.entries != row.keys {
				t.Errorf("HeldEntries answers %d entries and %v, want %d and %v", got.entries, got.err, row.keys, row.want)
			}
		})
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

type copyWatches struct {
	jetstream.KeyValue
	answers []copyAnswer
	made    int
	before  func()
}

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
	_, held := listedKeys(t, testnats.URL(t))
	for _, key := range []string{"asked.a", "asked.b", "asked.c"} {
		if _, err := held.Put(key, []byte("written")); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	cuts := &cuttingReads{KeyValue: held.Legacy(), kv: held, read: make(chan struct{}), cut: cancel}
	listed, err := bus.NewKeyValue(cuts, held.WatchHandle(), held.Streams()).HeldEntries(ctx, "asked.*")
	var named *bus.UnreadKeysError
	if !errors.Is(err, context.Canceled) || errors.As(err, &named) {
		t.Errorf("HeldEntries cut at asked.c answers %v, want context.Canceled and no list of unread keys", err)
	}
	if got := entriesOf(listed.Entries); !slices.Contains(got, "asked.b=written (KeyValuePutOp)") {
		t.Errorf("HeldEntries cut at asked.c = %v, want asked.b, which it had read", got)
	}
}

type cuttingReads struct {
	natsgo.KeyValue
	kv   bus.KeyValue
	read chan struct{}
	cut  context.CancelFunc
}

func (r *cuttingReads) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	switch key {
	case "asked.b":
		defer close(r.read)
	case "asked.c":
		<-r.read
		r.cut()
		return nil, ctx.Err()
	}
	return r.kv.NewestFromLeader(ctx, key)
}
