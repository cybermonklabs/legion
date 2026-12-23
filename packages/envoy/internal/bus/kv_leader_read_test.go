package bus

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// leaderReadBucket opens bucket on a connection of its own and answers the server's URL with it,
// so a row can open a second connection to the same server and read the wire.
func leaderReadBucket(t *testing.T, bucket string) (string, KeyValue) {
	t.Helper()
	uri := testnats.URL(t)
	client, err := Connect([]string{uri})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	js, err := client.Conn.JetStream()
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	kv, err := EnsureKeyValue(t.Context(), client.Conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("create bucket %s: %v", bucket, err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })
	return uri, kv
}

// awaitRequest is the next message sub holds whose subject names stream, for a request the row
// needs sent: the requests of the other rows sharing this server, and of this row's own setup,
// name another stream and are passed over. It waits until the test's give-up, so a request a
// loaded machine sends late is still read, and answers nil there.
func awaitRequest(t *testing.T, sub *nats.Subscription, stream string) *nats.Msg {
	t.Helper()
	for {
		msg, err := sub.NextMsg(testwait.UntilGiveUp(t))
		if errors.Is(err, nats.ErrTimeout) {
			testwait.NoteGaveUp(t)
			return nil
		}
		if err != nil {
			t.Fatalf("read the requests of %s: %v", stream, err)
		}
		if strings.Contains(msg.Subject, stream) {
			return msg
		}
	}
}

// requestBeforeMarker is the first message whose subject names stream among those sub holds ahead
// of a marker that conn, the connection the row's reads went out on, publishes now, or nil where
// none came ahead of it. The marker goes to a subject under sub's own wildcard that names no
// stream and carries no reply, so nothing answers it. The server hands a subscriber one
// connection's messages in the order that connection sent them, so once the marker has arrived
// every request conn sent before it is already in sub. It waits for the marker until the test's
// give-up.
func requestBeforeMarker(t *testing.T, conn *nats.Conn, sub *nats.Subscription, stream string) *nats.Msg {
	t.Helper()
	marker := strings.TrimSuffix(sub.Subject, ">") + "MARK_" + strings.TrimPrefix(nats.NewInbox(), nats.InboxPrefix)
	if err := conn.Publish(marker, nil); err != nil {
		t.Fatalf("publish the marker %s: %v", marker, err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the marker %s: %v", marker, err)
	}
	var first *nats.Msg
	for {
		msg, err := sub.NextMsg(testwait.UntilGiveUp(t))
		if errors.Is(err, nats.ErrTimeout) {
			testwait.NoteGaveUp(t)
			t.Fatalf("the marker %s did not reach the subscription to %s", marker, sub.Subject)
		}
		if err != nil {
			t.Fatalf("read the requests of %s: %v", stream, err)
		}
		if msg.Subject == marker {
			return first
		}
		if first == nil && strings.Contains(msg.Subject, stream) {
			first = msg
		}
	}
}

// A Get of a key is a direct get, which nats-server answers from any copy of the bucket's stream
// that is 90% caught up, and the leader-answered read is the stream message get of the bucket's
// own stream, which the stream's leader alone answers. That difference is the whole of what
// GetFromLeader buys, so this row pins which request each read sends, read off the wire from a
// second connection subscribed to both API subjects.
//
// Which request is sent is as close as a single-node server allows: it holds one copy of every
// stream, elects it leader and cannot be made to lag, so no row here can watch a follower answer
// a direct get for a key it has not applied yet. Who answers each request is nats-server's, and
// it turns on nothing but the subject the request was sent to.
func TestTheLeaderReadSendsTheStreamMessageGetWhereGetSendsTheDirectGet(t *testing.T) {
	t.Parallel()
	const bucket = "kv_leader_wire"
	const key = "ses_live"
	stream := "KV_" + bucket
	uri, kv := leaderReadBucket(t, bucket)
	if _, err := kv.Put(key, []byte("live")); err != nil {
		t.Fatalf("put %s: %v", key, err)
	}

	watcher, err := Connect([]string{uri})
	if err != nil {
		t.Fatalf("connect the second connection: %v", err)
	}
	t.Cleanup(watcher.Close)
	directGets, err := watcher.Conn.SubscribeSync("$JS.API.DIRECT.GET.>")
	if err != nil {
		t.Fatalf("subscribe to the direct gets: %v", err)
	}
	streamMsgGets, err := watcher.Conn.SubscribeSync("$JS.API.STREAM.MSG.GET.>")
	if err != nil {
		t.Fatalf("subscribe to the stream message gets: %v", err)
	}
	if err := watcher.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscriptions: %v", err)
	}

	if _, err := kv.Get(key); err != nil {
		t.Fatalf("Get(%s): %v", key, err)
	}
	direct := awaitRequest(t, directGets, stream)
	if direct == nil {
		t.Fatalf("Get(%s) sent no direct get of %s; this read is the one the leader need not answer", key, stream)
	}
	if want := "$JS.API.DIRECT.GET." + stream + ".$KV." + bucket + "." + key; direct.Subject != want {
		t.Errorf("Get(%s) sent %s, want %s", key, direct.Subject, want)
	}
	if sent := requestBeforeMarker(t, kv.Conn(), streamMsgGets, stream); sent != nil {
		t.Errorf("Get(%s) sent %s too, want the direct get alone", key, sent.Subject)
	}

	// No span of its own: an answer can come late on a loaded machine with nothing wrong.
	ctx := testwait.Context(t)
	if _, err := kv.GetFromLeader(ctx, key); err != nil {
		t.Fatalf("GetFromLeader(%s): %v", key, err)
	}
	leader := awaitRequest(t, streamMsgGets, stream)
	if leader == nil {
		t.Fatalf("GetFromLeader(%s) sent no stream message get of %s; a direct get would be answered by a copy that is behind", key, stream)
	}
	if want := "$JS.API.STREAM.MSG.GET." + stream; leader.Subject != want {
		t.Errorf("GetFromLeader(%s) sent %s, want %s", key, leader.Subject, want)
	}
	if want := `"last_by_subj":"$KV.` + bucket + "." + key + `"`; !strings.Contains(string(leader.Data), want) {
		t.Errorf("GetFromLeader(%s) asked %s, want it to carry %s: the newest message on the key's subject", key, leader.Data, want)
	}
	if sent := requestBeforeMarker(t, kv.Conn(), directGets, stream); sent != nil {
		t.Errorf("GetFromLeader(%s) sent %s, want no direct get at all: a copy that is behind answers one", key, sent.Subject)
	}
}

// The leader-answered read speaks Get's vocabulary: a key the bucket holds answers that key's
// value and revision, a key it does not hold and one whose newest message is a delete or a purge
// marker are nats.ErrKeyNotFound, and a key no read may name is refused with the error Get
// refuses it with, word for word, before anything is sent.
func TestTheLeaderReadAnswersAKeyAsGetDoes(t *testing.T) {
	t.Parallel()
	const bucket = "kv_leader_answers"
	_, kv := leaderReadBucket(t, bucket)
	// No span of its own: an answer can come late on a loaded machine with nothing wrong.
	ctx := testwait.Context(t)

	revision, err := kv.Put("ses_live", []byte("live"))
	if err != nil {
		t.Fatalf("put ses_live: %v", err)
	}
	entry, err := kv.GetFromLeader(ctx, "ses_live")
	if err != nil {
		t.Fatalf("GetFromLeader(ses_live): %v", err)
	}
	if entry.Bucket() != bucket || entry.Key() != "ses_live" || string(entry.Value()) != "live" {
		t.Errorf("GetFromLeader(ses_live) = %s/%s = %q, want %s/ses_live = \"live\"", entry.Bucket(), entry.Key(), entry.Value(), bucket)
	}
	if entry.Revision() != revision || entry.Operation() != nats.KeyValuePut || entry.Created().IsZero() {
		t.Errorf("GetFromLeader(ses_live) = revision %d, operation %v, created %s; want revision %d, a put, and the time the stream stored it",
			entry.Revision(), entry.Operation(), entry.Created(), revision)
	}
	got, err := kv.Get("ses_live")
	if err != nil || got.Revision() != entry.Revision() || string(got.Value()) != string(entry.Value()) {
		t.Errorf("Get(ses_live) = revision %d, %q, %v; want the leader read's revision %d and %q", got.Revision(), got.Value(), err, entry.Revision(), entry.Value())
	}

	if _, err := kv.Put("ses_deleted", []byte("gone")); err != nil {
		t.Fatalf("put ses_deleted: %v", err)
	}
	if err := kv.Delete("ses_deleted"); err != nil {
		t.Fatalf("delete ses_deleted: %v", err)
	}
	if _, err := kv.Put("ses_purged", []byte("gone")); err != nil {
		t.Fatalf("put ses_purged: %v", err)
	}
	if err := kv.Purge("ses_purged"); err != nil {
		t.Fatalf("purge ses_purged: %v", err)
	}
	for _, key := range []string{"ses_missing", "ses_deleted", "ses_purged"} {
		if _, err := kv.GetFromLeader(ctx, key); !errors.Is(err, nats.ErrKeyNotFound) {
			t.Errorf("GetFromLeader(%s) = %v, want %v", key, err, nats.ErrKeyNotFound)
		}
		if _, err := kv.Get(key); !errors.Is(err, nats.ErrKeyNotFound) {
			t.Errorf("Get(%s) = %v, want %v: the two answer a key with no value alike", key, err, nats.ErrKeyNotFound)
		}
	}

	_, leaderErr := kv.GetFromLeader(ctx, "ses:bad")
	_, getErr := kv.Get("ses:bad")
	if !errors.Is(leaderErr, ErrInvalidKey) || !errors.Is(leaderErr, ErrRefused) || !errors.Is(leaderErr, nats.ErrInvalidKey) {
		t.Errorf("GetFromLeader(ses:bad) = %v, want an ErrRefused naming ErrInvalidKey and nats.ErrInvalidKey", leaderErr)
	}
	if getErr == nil || leaderErr == nil || leaderErr.Error() != getErr.Error() {
		t.Errorf("GetFromLeader(ses:bad) = %v, want the refusal Get answers, %v", leaderErr, getErr)
	}
}

// The leader-answered latest read answers what GetLatest answers, from the stream's leader: a key
// the bucket holds answers its value and revision, a key whose newest message is a delete or a
// purge marker answers nats.ErrKeyNotFound with that marker's revision, the revision a write that
// lands only over it is conditioned on, and a key that never held an entry answers revision 0.
// Control: with the marker read as no entry at all, as GetFromLeader reports it, the deleted and
// purged keys answer revision 0 and the row fails.
func TestTheLeaderLatestReadAnswersAKeyAsGetLatestDoes(t *testing.T) {
	t.Parallel()
	const bucket = "kv_leader_latest"
	_, kv := leaderReadBucket(t, bucket)
	ctx := testwait.Context(t)

	if _, err := kv.Put("ses_live", []byte("live")); err != nil {
		t.Fatalf("put ses_live: %v", err)
	}
	if _, err := kv.Put("ses_deleted", []byte("gone")); err != nil {
		t.Fatalf("put ses_deleted: %v", err)
	}
	if err := kv.Delete("ses_deleted"); err != nil {
		t.Fatalf("delete ses_deleted: %v", err)
	}
	if _, err := kv.Put("ses_purged", []byte("gone")); err != nil {
		t.Fatalf("put ses_purged: %v", err)
	}
	if err := kv.Purge("ses_purged"); err != nil {
		t.Fatalf("purge ses_purged: %v", err)
	}
	for _, key := range []string{"ses_live", "ses_deleted", "ses_purged", "ses_missing"} {
		want, wantErr := kv.GetLatest(key)
		got, err := kv.GetLatestFromLeader(ctx, key)
		if (err != nil && !errors.Is(err, nats.ErrKeyNotFound)) || (wantErr != nil && !errors.Is(wantErr, nats.ErrKeyNotFound)) {
			t.Fatalf("GetLatestFromLeader(%s) = %v, GetLatest = %v; want both to answer", key, err, wantErr)
		}
		if errors.Is(err, nats.ErrKeyNotFound) != errors.Is(wantErr, nats.ErrKeyNotFound) || got.Revision != want.Revision {
			t.Errorf("GetLatestFromLeader(%s) = revision %d, %v; want GetLatest's revision %d, %v", key, got.Revision, err, want.Revision, wantErr)
		}
		if (got.Entry == nil) != (want.Entry == nil) || (got.Entry != nil && string(got.Entry.Value()) != string(want.Entry.Value())) {
			t.Errorf("GetLatestFromLeader(%s) answered entry %v, want GetLatest's %v", key, got.Entry, want.Entry)
		}
	}
	if got, _ := kv.GetLatestFromLeader(ctx, "ses_deleted"); got.Revision == 0 {
		t.Errorf("GetLatestFromLeader(ses_deleted) answered revision 0, want its delete marker's")
	}
	if got, _ := kv.GetLatestFromLeader(ctx, "ses_missing"); got.Revision != 0 {
		t.Errorf("GetLatestFromLeader(ses_missing) answered revision %d, want 0", got.Revision)
	}
}

// The newest-message read answers a key's markers where GetFromLeader answers not found: a delete
// or a purge marker, as its operation, at the sequence the stream stores it at. That includes a
// marker the server stored as its answer to a direct get of another key's marker, which carries
// that marker's Nats-Sequence header ahead of its own: a direct get of the copy reports the
// source's sequence, the control here, and a write fenced on that is refused at every attempt. A
// put is answered as GetFromLeader answers it, and a key the stream holds no message for is
// nats.ErrKeyNotFound.
func TestTheNewestLeaderReadAnswersAMarkerAtTheSequenceItIsStoredAt(t *testing.T) {
	t.Parallel()
	const bucket = "kv_leader_newest"
	_, kv := leaderReadBucket(t, bucket)
	conn := kv.Streams().Conn()
	// No span of its own: an answer can come late on a loaded machine with nothing wrong.
	ctx := testwait.Context(t)

	put, err := kv.Put("ses_live", []byte("live"))
	if err != nil {
		t.Fatalf("put ses_live: %v", err)
	}
	for _, key := range []string{"ses_deleted", "ses_purged", "ses_source"} {
		if _, err := kv.Put(key, []byte("gone")); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	for key, mark := range map[string]func(string, ...nats.DeleteOpt) error{"ses_deleted": kv.Delete, "ses_purged": kv.Purge, "ses_source": kv.Delete} {
		if err := mark(key); err != nil {
			t.Fatalf("mark %s: %v", key, err)
		}
	}
	source := testnats.LastSequence(t, conn, bucket, "ses_source")
	copied := testnats.ServerCopiesKey(t, conn, bucket, "ses_copied", bucket, "ses_source")

	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	direct, err := js.GetLastMsg("KV_"+bucket, testnats.KVSubject(bucket, "ses_copied"), nats.DirectGet())
	if err != nil {
		t.Fatalf("direct get of ses_copied: %v", err)
	}
	if reported, err := strconv.ParseUint(direct.Header.Get(nats.JSSequence), 10, 64); err != nil || reported != source || reported == copied {
		t.Fatalf("a direct get of the copy reports sequence %q (%v), want the source marker's %d and not the copy's own %d: the control shows nothing to correct", direct.Header.Get(nats.JSSequence), err, source, copied)
	}

	for _, want := range []struct {
		key      string
		op       nats.KeyValueOp
		revision uint64
	}{
		{"ses_live", nats.KeyValuePut, put},
		{"ses_deleted", nats.KeyValueDelete, testnats.LastSequence(t, conn, bucket, "ses_deleted")},
		{"ses_purged", nats.KeyValuePurge, testnats.LastSequence(t, conn, bucket, "ses_purged")},
		{"ses_copied", nats.KeyValueDelete, copied},
	} {
		entry, err := kv.NewestFromLeader(ctx, want.key)
		if err != nil {
			t.Errorf("NewestFromLeader(%s): %v", want.key, err)
			continue
		}
		if entry.Key() != want.key || entry.Operation() != want.op || entry.Revision() != want.revision {
			t.Errorf("NewestFromLeader(%s) = %s, %v at revision %d; want %s, %v at revision %d", want.key, entry.Key(), entry.Operation(), entry.Revision(), want.key, want.op, want.revision)
		}
		if want.op != nats.KeyValuePut {
			if _, err := kv.GetFromLeader(ctx, want.key); !errors.Is(err, nats.ErrKeyNotFound) {
				t.Errorf("GetFromLeader(%s) = %v, want %v for its marker", want.key, err, nats.ErrKeyNotFound)
			}
		}
	}
	if _, err := kv.NewestFromLeader(ctx, "ses_missing"); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Errorf("NewestFromLeader(ses_missing) = %v, want %v", err, nats.ErrKeyNotFound)
	}
}
