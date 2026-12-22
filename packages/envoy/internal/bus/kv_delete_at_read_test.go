package bus

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// DeleteAtRead's deletes are DeleteAt's and DeleteWithin's, which go through the bucket's jetstream
// handle under their caller's context, not its legacy one. So each wrapper below holds its fault
// on the legacy handle and on a jetstream twin of it (watching) alike, over the wrapper's own
// state, and a row installs the twin as the handle's jetstream handle.

// writingOnDelete stores value under the key as the first delete of it reaches the bucket, and
// then sends that delete: what a registration landing between DeleteAtRead's read and its delete
// does. It writes once, and counts the deletes it was handed.
type writingOnDelete struct {
	nats.KeyValue
	value   []byte
	deletes int
	err     error
}

func (kv *writingOnDelete) Delete(key string, opts ...nats.DeleteOpt) error {
	kv.reached(key)
	return kv.KeyValue.Delete(key, opts...)
}

// reached counts a delete of key through this handle or its jetstream twin, and stores value
// under key as the first one reaches the bucket.
func (kv *writingOnDelete) reached(key string) {
	kv.deletes++
	if kv.deletes == 1 {
		_, kv.err = kv.KeyValue.Put(key, kv.value)
	}
}

// watching is writingOnDelete's jetstream twin over inner, the bucket's jetstream handle.
func (kv *writingOnDelete) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return writingOnDeleteJS{KeyValue: inner, kv: kv}
}

type writingOnDeleteJS struct {
	jetstream.KeyValue
	kv *writingOnDelete
}

func (j writingOnDeleteJS) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	j.kv.reached(key)
	return j.KeyValue.Delete(ctx, key, opts...)
}

// copyingOnDelete has the server store a copy of source's record under the key as the first delete
// of it reaches the bucket (testnats.ServerCopiesKey), and then sends that delete: a message the
// server writes landing between DeleteAtRead's read of a writer's record and its delete. It copies
// once, keeps the sequence the copy is stored at, and counts the deletes it was handed.
type copyingOnDelete struct {
	nats.KeyValue
	t       *testing.T
	conn    *nats.Conn
	bucket  string
	source  string
	copied  uint64
	deletes int
}

func (kv *copyingOnDelete) Delete(key string, opts ...nats.DeleteOpt) error {
	kv.reached(key)
	return kv.KeyValue.Delete(key, opts...)
}

// reached counts a delete of key through this handle or its jetstream twin, and has the server
// copy source's record under key as the first one reaches the bucket.
func (kv *copyingOnDelete) reached(key string) {
	kv.deletes++
	if kv.deletes == 1 {
		kv.copied = testnats.ServerCopiesKey(kv.t, kv.conn, kv.bucket, key, kv.bucket, kv.source)
	}
}

// watching is copyingOnDelete's jetstream twin over inner, the bucket's jetstream handle.
func (kv *copyingOnDelete) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return copyingOnDeleteJS{KeyValue: inner, kv: kv}
}

type copyingOnDeleteJS struct {
	jetstream.KeyValue
	kv *copyingOnDelete
}

func (j copyingOnDeleteJS) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	j.kv.reached(key)
	return j.KeyValue.Delete(ctx, key, opts...)
}

// A delete fenced on a writer's record that a message the server wrote replaced between the read
// and the delete is refused at that revision, and DeleteAt's fallback deletes the server's message
// at the sequence the leader reports it stored at. DeleteAtRead answers that as LeaderServerWritten
// at that sequence with no value: the writer's record it read is gone, and what it deleted names
// nothing a caller removes. The control is the same delete with nothing landing in between, which
// answers the writer's put it read, at its revision and with its value.
func TestADeleteAtReadWhoseRecordTheServerReplacedAnswersTheServersMessage(t *testing.T) {
	t.Parallel()
	const bucket = "kv_delete_at_read_fallback"
	_, kv := leaderReadBucket(t, bucket)
	conn := kv.Streams().Conn()
	if _, err := kv.Put("ses_source", []byte("the source's record")); err != nil {
		t.Fatalf("put ses_source: %v", err)
	}
	read, err := kv.Put("ses_replaced", []byte("registered"))
	if err != nil {
		t.Fatalf("put ses_replaced: %v", err)
	}
	copying := &copyingOnDelete{KeyValue: kv.Legacy(), t: t, conn: conn, bucket: bucket, source: "ses_source"}
	ctx := testwait.Context(t)
	deleted, err := NewKeyValue(copying, copying.watching(kv.WatchHandle()), kv.Streams()).DeleteAtRead(ctx, "ses_replaced")
	if err != nil {
		t.Fatalf("DeleteAtRead(ses_replaced) under a server copy: %v", err)
	}
	if copying.deletes != 2 || copying.copied <= read {
		t.Fatalf("the handle saw %d deletes and a copy at %d over the record at %d; want 2 (the one fenced on the read, refused, and the fallback's) and a copy after the record",
			copying.deletes, copying.copied, read)
	}
	if deleted.Kind != LeaderServerWritten || deleted.Revision != copying.copied || deleted.Value != nil {
		t.Fatalf("DeleteAtRead(ses_replaced) answered %+v, want the server's message deleted at %d with no value", deleted, copying.copied)
	}
	if _, err := kv.Get("ses_replaced"); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("Get(ses_replaced) after the delete = %v, want %v", err, nats.ErrKeyNotFound)
	}

	kept, err := kv.Put("ses_read", []byte("registered"))
	if err != nil {
		t.Fatalf("put ses_read: %v", err)
	}
	deleted, err = kv.DeleteAtRead(ctx, "ses_read")
	if err != nil || deleted.Kind != LeaderPut || deleted.Revision != kept || string(deleted.Value) != "registered" {
		t.Fatalf("DeleteAtRead(ses_read) = %+v, %v; want the writer's put at %d with its value", deleted, err, kept)
	}
}

// A delete whose read found the key absent sends no delete, so the row a write stores between that
// read and the delete is kept. A delete at no revision would take it: nats.go sends no
// expected-last-subject-sequence header for revision 0, so that delete carries no fence at all
// and the bucket applies it over whatever it holds - a session's live registration, which the
// delete read none of and judged nothing about. The handle writes the row as any delete reaches
// it, so a delete at no revision would take that row and the row would fail.
func TestADeleteAtReadKeepsTheRowWrittenAfterItsReadFoundNone(t *testing.T) {
	t.Parallel()
	client, err := Connect([]string{testnats.URL(t)}, answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	js, err := client.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	const bucket = "kv_delete_at_read"
	ctx := testwait.Context(t)
	kv, err := EnsureKeyValue(ctx, client.Conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("create bucket: %v", err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })

	const key = "ses_raced"
	racing := &writingOnDelete{KeyValue: kv.Legacy(), value: []byte("registered")}
	deleted, err := NewKeyValue(racing, racing.watching(kv.WatchHandle()), kv.Streams()).DeleteAtRead(ctx, key)
	revision := deleted.Revision
	if err != nil {
		t.Fatalf("delete %s at the revision its read answered: %v", key, err)
	}
	if racing.deletes != 0 {
		t.Fatalf("the delete sent %d deletes of %s, want none: its read found the key absent", racing.deletes, key)
	}
	if revision != 0 {
		t.Fatalf("the delete read revision %d, want 0: its read found the key absent", revision)
	}
	if _, err := kv.Put(key, []byte("registered")); err != nil {
		t.Fatalf("register %s after the delete's read: %v", key, err)
	}
	entry, err := kv.Get(key)
	if err != nil {
		t.Fatalf("%s after the delete: %v, want the row written after its read kept", key, err)
	}
	if got := string(entry.Value()); got != "registered" {
		t.Fatalf("%s holds %q, want %q", key, got, "registered")
	}
}

// absentCopyKV is a bucket whose direct get of key answers that the bucket holds none, as a copy
// of a replicated bucket that has not applied the key's newest write answers; it counts those
// reads. Every other call is the bucket's own, and a read from the stream's leader does not go
// through this handle.
type absentCopyKV struct {
	nats.KeyValue
	key   string
	reads int
}

func (kv *absentCopyKV) Get(key string) (nats.KeyValueEntry, error) {
	if key == kv.key {
		kv.reads++
		return nil, nats.ErrKeyNotFound
	}
	return kv.KeyValue.Get(key)
}

// A delete takes the record the bucket holds even where a copy of the bucket that has not applied
// that record answers the key's direct get: its read is the stream leader's. On a three-copy
// bucket a direct get is answered by any copy near enough to current, and a stop made just after
// a registration, answered "absent" by such a copy, deleted nothing; the session's record (or its
// interest) then stayed until it expired. Control: over a key the bucket holds no record for, the
// same delete deletes nothing and answers revision 0, so the row fails only for the record kept.
func TestADeleteAtReadTakesTheRecordACopyBehindAnswersAbsent(t *testing.T) {
	t.Parallel()
	const bucket = "kv_delete_at_read_behind"
	_, kv := leaderReadBucket(t, bucket)
	for _, tc := range []struct {
		name string
		held bool
	}{
		{"a record the copy behind answers absent", true},
		{"control: a key the bucket holds no record for", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := "ses_behind_" + map[bool]string{true: "held", false: "none"}[tc.held]
			var stored uint64
			if tc.held {
				var err error
				if stored, err = kv.Put(key, []byte("registered")); err != nil {
					t.Fatalf("register %s: %v", key, err)
				}
			}
			behind := &absentCopyKV{KeyValue: kv.Legacy(), key: key}
			if _, err := NewKeyValue(behind, kv.WatchHandle(), kv.Streams()).Get(key); !errors.Is(err, nats.ErrKeyNotFound) || behind.reads != 1 {
				t.Fatalf("a direct get of %s through the copy behind = %v after %d reads, want %v: the copy answers nothing to correct", key, err, behind.reads, nats.ErrKeyNotFound)
			}
			deleted, err := NewKeyValue(behind, kv.WatchHandle(), kv.Streams()).DeleteAtRead(testwait.Context(t), key)
			if err != nil || deleted.Revision != stored {
				t.Fatalf("DeleteAtRead(%s) = revision %d, %v; want revision %d", key, deleted.Revision, err, stored)
			}
			// A writer's record is answered as a put with its value, which a caller reads to remove
			// what it names; a key the bucket holds no record for, as the zero entry.
			want := LeaderEntry{}
			if tc.held {
				want = LeaderEntry{Kind: LeaderPut, Revision: stored, Value: []byte("registered")}
			}
			if deleted.Kind != want.Kind || string(deleted.Value) != string(want.Value) {
				t.Fatalf("DeleteAtRead(%s) answered %+v, want %+v", key, deleted, want)
			}
			if _, err := kv.Get(key); !errors.Is(err, nats.ErrKeyNotFound) {
				t.Fatalf("Get(%s) after the delete = %v, want %v: the record the copy behind answered absent was kept", key, err, nats.ErrKeyNotFound)
			}
		})
	}
}

// A record the server stored at a key as its answer to a direct get of another key's record
// carries that record's Nats-Sequence header ahead of its own, so the revision a direct get
// reports for it is the source's, and a delete fenced there is refused: the control. The delete
// reads the key from the stream's leader, which reports the sequence the copy is stored at, and
// deletes it there, and the source keeps its record. A delete refused because a writer stored the
// key's record between the read and the delete still answers that refusal and keeps that writer's
// record: the leader's answer is no message the server wrote.
func TestADeleteAtReadDeletesACopyAtItsTrueSequence(t *testing.T) {
	t.Parallel()
	const bucket = "kv_delete_at_read_copy"
	_, kv := leaderReadBucket(t, bucket)
	conn := kv.Streams().Conn()
	source, err := kv.Put("ses_source", []byte("the source's record"))
	if err != nil {
		t.Fatalf("put ses_source: %v", err)
	}
	refused := testnats.ServerCopiesKey(t, conn, bucket, "ses_copy", bucket, "ses_source")
	reported, err := kv.Get("ses_copy")
	if err != nil || reported.Revision() != source {
		t.Fatalf("a direct get of ses_copy = revision %v (%v), want the source's %d: the control shows nothing to correct", reported, err, source)
	}
	if err := kv.Delete("ses_copy", nats.LastRevision(reported.Revision())); !errors.Is(err, nats.ErrKeyExists) {
		t.Fatalf("a delete of ses_copy fenced on the direct get's revision = %v, want %v", err, nats.ErrKeyExists)
	}
	if stored := testnats.LastSequence(t, conn, bucket, "ses_copy"); stored != refused {
		t.Fatalf("ses_copy's newest message is at %d after the refused delete, want the copy at %d", stored, refused)
	}

	ctx := testwait.Context(t)
	for _, key := range []string{"ses_copy", "ses_copy_taken"} {
		copied := refused
		if key != "ses_copy" {
			copied = testnats.ServerCopiesKey(t, conn, bucket, key, bucket, "ses_source")
		}
		deleted, err := kv.DeleteAtRead(ctx, key)
		if err != nil || deleted.Revision != copied {
			t.Fatalf("DeleteAtRead(%s) = revision %d, %v; want the copy deleted at %d, the sequence it is stored at", key, deleted.Revision, err, copied)
		}
		// A message the server wrote names nothing a caller removes: it is answered as such, with no
		// value.
		if deleted.Kind != LeaderServerWritten || deleted.Value != nil {
			t.Fatalf("DeleteAtRead(%s) answered %+v, want a message the server wrote with no value", key, deleted)
		}
		if _, err := kv.Get(key); !errors.Is(err, nats.ErrKeyNotFound) {
			t.Fatalf("Get(%s) after the delete = %v, want %v", key, err, nats.ErrKeyNotFound)
		}
	}
	if entry, err := kv.Get("ses_source"); err != nil || entry.Revision() != source {
		t.Fatalf("ses_source after the deletes is %v (%v), want its record kept at %d", entry, err, source)
	}

	if _, err := kv.Put("ses_raced_live", []byte("read")); err != nil {
		t.Fatalf("put ses_raced_live: %v", err)
	}
	racing := &writingOnDelete{KeyValue: kv.Legacy(), value: []byte("registered since")}
	if _, err := NewKeyValue(racing, racing.watching(kv.WatchHandle()), kv.Streams()).DeleteAtRead(ctx, "ses_raced_live"); !IsCASConflict(err) || racing.err != nil {
		t.Fatalf("DeleteAtRead(ses_raced_live) under a write = %v (the write: %v), want the refusal of a fence a writer moved", err, racing.err)
	}
	if entry, err := kv.Get("ses_raced_live"); err != nil || string(entry.Value()) != "registered since" {
		t.Fatalf("ses_raced_live after the refused delete is %v (%v), want the record written under the delete's read", entry, err)
	}
}

// sentCount is a Sent that counts each send a handle counts on it.
type sentCount struct{ count atomic.Int64 }

func (c *sentCount) Inc(...[2]string) { c.count.Add(1) }

func TestADeleteAtReadCountsEachDeleteItSends(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		want int64
	}{
		{"absent", 0},
		{"marker", 0},
		{"read bound refused key", 1},
		{"fenced delete", 1},
		{"server written fallback", 2},
		{"delete bound refused key", 0},
		{"key alphabet refused", 0},
		// DeleteAt counts on the handle it is called through: a counting handle's DeleteAt counts
		// its fenced delete, and, where the fallback deletes a record the server wrote, that delete
		// too.
		{"direct fenced delete", 1},
		{"direct server written fallback", 2},
		// DeleteAt's fenced delete, answered "no response from stream" once and sent again, counts
		// the send no stream took and the send that lands.
		{"fenced delete no stream took once", 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			const bucket = "delete_sent_counts"
			url, kv := leaderReadBucket(t, bucket)
			key := "ses_counted"
			switch row.name {
			case "read bound refused key":
				key = strings.Repeat("r", maxSubjectBytes-getOverhead(bucket)+1)
				if len(key)+putOverhead(bucket) > maxSubjectBytes {
					t.Fatal("the read-refused key must still fit the delete's own bound")
				}
			case "delete bound refused key":
				key = strings.Repeat("d", maxSubjectBytes-putOverhead(bucket)+1)
			case "key alphabet refused":
				key = "ses:refused"
			}
			var revision uint64
			if row.name != "absent" && row.name != "key alphabet refused" {
				var err error
				revision, err = kv.Legacy().Put(key, []byte("the record judged by the delete"))
				if err != nil {
					t.Fatal(err)
				}
			}
			if row.name == "marker" {
				if err := kv.Delete(key); err != nil {
					t.Fatal(err)
				}
			}
			deleting := kv
			var copying *copyingOnDelete
			if row.name == "server written fallback" || row.name == "direct server written fallback" {
				if _, err := kv.Put("ses_source", []byte("the server's source")); err != nil {
					t.Fatal(err)
				}
				copying = &copyingOnDelete{KeyValue: kv.Legacy(), t: t, conn: kv.Streams().Conn(), bucket: bucket, source: "ses_source"}
				deleting = NewKeyValue(copying, copying.watching(kv.WatchHandle()), kv.Streams())
			}
			var noStream *modernOpsNoStream
			if row.name == "fenced delete no stream took once" {
				// The fault answers the first fenced delete itself and sends nothing, and hands the
				// delete DeleteAt sends again to the bucket.
				deleting, noStream = modernNoStreamHandle(kv, "Delete")
			}
			observer := testnats.Connect(t, url)
			var received atomic.Int64
			if _, err := observer.Subscribe("$KV."+bucket+".>", func(message *nats.Msg) {
				if message.Header.Get("KV-Operation") == "DEL" {
					received.Add(1)
				}
			}); err != nil {
				t.Fatal(err)
			}
			if err := observer.FlushWithContext(testwait.Context(t)); err != nil {
				t.Fatal(err)
			}
			sent := &sentCount{}
			counting := deleting.CountingSends(sent)
			var err error
			if strings.HasPrefix(row.name, "direct ") || noStream != nil {
				_, err = counting.DeleteAt(testwait.Context(t), key, revision)
			} else {
				_, err = counting.DeleteAtRead(testwait.Context(t), key)
			}
			if refused := row.name == "delete bound refused key" || row.name == "key alphabet refused"; refused != errors.Is(err, ErrRefused) {
				t.Errorf("delete error = %v, want locally refused %t", err, refused)
			} else if !refused && err != nil {
				t.Errorf("delete: %v", err)
			}
			if err := observer.FlushWithContext(testwait.Context(t)); err != nil {
				t.Fatal(err)
			}
			delivered := make(chan struct{})
			if err := observer.Barrier(func() { close(delivered) }); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "the server's delete observations to finish", delivered)
			// A send the fault answered itself reached no server, and is counted all the same.
			var unsent int64
			if noStream != nil {
				unsent = 1
			}
			// The server hands a publish to the stream and to the observer's subscription apart,
			// so the stream's answer, and the answer to the observer's flush, can come before the
			// publish reaches the observer. Wait for the deletes the row sent before counting them.
			testwait.Eventually(t, "the observer to see the deletes that reached the server", func() bool {
				return received.Load() >= row.want-unsent
			})
			if got := received.Load(); got != row.want-unsent {
				t.Errorf("server received %d deletes, want %d", got, row.want-unsent)
			}
			if got := sent.count.Load(); got != row.want || got != received.Load()+unsent {
				t.Errorf("sent counter = %d, want %d: the deletes received by the server (%d) and the %d sends no stream took", got, row.want, received.Load(), unsent)
			}
			if noStream != nil {
				if noStream.sends != 2 {
					t.Errorf("the fault was handed %d fenced deletes, want the one no stream took and the one sent again", noStream.sends)
				}
				if _, err := kv.Get(key); !errors.Is(err, nats.ErrKeyNotFound) {
					t.Errorf("Get(%s) after the delete sent again = %v, want %v", key, err, nats.ErrKeyNotFound)
				}
			}
			if copying != nil && copying.deletes != 2 {
				t.Errorf("fallback made %d delete calls, want a refused fenced delete and its fallback", copying.deletes)
			}
		})
	}
}

// failingLeaderReadKV fails every read from the stream's leader with leaderErr, and counts the
// deletes it was handed, through this handle or its jetstream twin (watching).
type failingLeaderReadKV struct {
	nats.KeyValue
	leaderErr     error
	deletes       int
	leaderReads   int
	deletesAtRead int
	readKey       string
}

func (kv *failingLeaderReadKV) Delete(key string, opts ...nats.DeleteOpt) error {
	kv.deletes++
	return kv.KeyValue.Delete(key, opts...)
}

func (kv *failingLeaderReadKV) NewestFromLeader(_ context.Context, key string) (nats.KeyValueEntry, error) {
	kv.leaderReads++
	kv.deletesAtRead = kv.deletes
	kv.readKey = key
	return nil, kv.leaderErr
}

// watching is failingLeaderReadKV's jetstream twin over inner, the bucket's jetstream handle.
func (kv *failingLeaderReadKV) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return failingLeaderReadJS{KeyValue: inner, kv: kv}
}

type failingLeaderReadJS struct {
	jetstream.KeyValue
	kv *failingLeaderReadKV
}

func (j failingLeaderReadJS) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	j.kv.deletes++
	return j.KeyValue.Delete(ctx, key, opts...)
}

// A fenced delete that hits a compare-and-swap conflict reads the key from the stream's leader to
// see whether a server-written record sits there. When that fallback leader read fails, DeleteAt
// returns the leader read's own error rather than the preceding compare-and-swap refusal, because
// the caller cannot judge a conflict it could not read, and sends no further delete.
func TestDeleteAtReturnsItsFailedLeaderReadAndDoesNotDelete(t *testing.T) {
	t.Parallel()
	const (
		bucket = "kv_delete_at_leader_read_err"
		key    = "ses_fenced"
	)
	_, kv := leaderReadBucket(t, bucket)
	first, err := kv.Put(key, []byte("first"))
	if err != nil {
		t.Fatalf("put %s first: %v", key, err)
	}
	second, err := kv.Put(key, []byte("second"))
	if err != nil {
		t.Fatalf("put %s second: %v", key, err)
	}

	errLeaderRead := errors.New("leader read failed")
	wrapped := &failingLeaderReadKV{KeyValue: kv.Legacy(), leaderErr: errLeaderRead}
	gotRev, err := NewKeyValue(wrapped, wrapped.watching(kv.WatchHandle()), kv.Streams()).DeleteAt(testwait.Context(t), key, first)
	if wrapped.leaderReads != 1 || wrapped.readKey != key {
		t.Fatalf("DeleteAt made %d fallback leader reads (last key %q), want 1 for %q", wrapped.leaderReads, wrapped.readKey, key)
	}
	if gotRev != first {
		t.Fatalf("DeleteAt returned revision %d, want %d", gotRev, first)
	}
	if !errors.Is(err, errLeaderRead) || IsCASConflict(err) {
		t.Fatalf("DeleteAt answered %v, want the failed leader read error %v rather than a compare-and-swap conflict", err, errLeaderRead)
	}
	if after := wrapped.deletes - wrapped.deletesAtRead; after != 0 || wrapped.deletes != 1 {
		t.Fatalf("DeleteAt made %d delete calls after the failed leader read (%d total), want 0 after (1 total)", after, wrapped.deletes)
	}
	entry, getErr := kv.Get(key)
	if getErr != nil || entry.Revision() != second || string(entry.Value()) != "second" {
		t.Fatalf("Get(%s) after the failed leader read = %v (%v), want the record at revision %d (%q) kept", key, entry, getErr, second, "second")
	}
}
