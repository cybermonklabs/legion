package bus

import (
	"encoding/json"
	"errors"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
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

// requestFor is the next message the subscription holds whose subject names stream, waited for up
// to wait, and nil where none came: the requests of the other rows sharing this server, and of
// this row's own setup, name another stream and are passed over. A row waiting for a request that
// must come gives the test binary's deadline less testwait's margin (testwait.Remaining), so a
// request a loaded machine sends late is still read; one showing a request is absent gives
// noRequestFor.
func requestFor(t *testing.T, sub *nats.Subscription, stream string, wait time.Duration) *nats.Msg {
	t.Helper()
	deadline := time.Now().Add(wait)
	for {
		left := time.Until(deadline)
		if left <= 0 {
			return nil
		}
		msg, err := sub.NextMsg(left)
		if errors.Is(err, nats.ErrTimeout) {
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

// noRequestFor is the quiet wait requestFor's absence takes: long enough for a request already
// sent to reach this subscriber, since the read that would have sent it has already answered.
const noRequestFor = 500 * time.Millisecond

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
	direct := requestFor(t, directGets, stream, testwait.Remaining(t, 30*time.Second))
	if direct == nil {
		t.Fatalf("Get(%s) sent no direct get of %s; this read is the one the leader need not answer", key, stream)
	}
	if want := "$JS.API.DIRECT.GET." + stream + ".$KV." + bucket + "." + key; direct.Subject != want {
		t.Errorf("Get(%s) sent %s, want %s", key, direct.Subject, want)
	}
	if sent := requestFor(t, streamMsgGets, stream, noRequestFor); sent != nil {
		t.Errorf("Get(%s) sent %s too, want the direct get alone", key, sent.Subject)
	}

	// No span of its own: an answer can come late on a loaded machine with nothing wrong.
	ctx := testwait.Context(t)
	if _, err := kv.GetFromLeader(ctx, key); err != nil {
		t.Fatalf("GetFromLeader(%s): %v", key, err)
	}
	leader := requestFor(t, streamMsgGets, stream, testwait.Remaining(t, 30*time.Second))
	if leader == nil {
		t.Fatalf("GetFromLeader(%s) sent no stream message get of %s; a direct get would be answered by a copy that is behind", key, stream)
	}
	if want := "$JS.API.STREAM.MSG.GET." + stream; leader.Subject != want {
		t.Errorf("GetFromLeader(%s) sent %s, want %s", key, leader.Subject, want)
	}
	if want := `"last_by_subj":"$KV.` + bucket + "." + key + `"`; !strings.Contains(string(leader.Data), want) {
		t.Errorf("GetFromLeader(%s) asked %s, want it to carry %s: the newest message on the key's subject", key, leader.Data, want)
	}
	if sent := requestFor(t, directGets, stream, noRequestFor); sent != nil {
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

// The sequence read asks the bucket's stream leader for the first message at or after a sequence
// on a filter of keys: the stream message get `$JS.API.STREAM.MSG.GET.KV_<bucket>` with
// {"seq":seq,"next_by_subj":"$KV.<bucket>.<filter>"}, never a direct get or a consumer. Walked
// from 0, it answers each key the filter matches in stream order, at the sequence its newest
// message is stored at: a writer's put with its value, a delete and a purge marker as their
// operations, and a put the server copied under a key as server-written. A key outside the filter
// is passed over, and past the filter's last message the read answers nats.ErrKeyNotFound.
func TestTheNextLeaderReadWalksAFilterInStreamOrder(t *testing.T) {
	t.Parallel()
	const bucket = "kv_leader_seq_walk"
	stream := "KV_" + bucket
	uri, kv := leaderReadBucket(t, bucket)
	conn := kv.Streams().Conn()
	put := func(key string) uint64 {
		t.Helper()
		revision, err := kv.Put(key, []byte(key))
		if err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
		return revision
	}
	live := put("ses.live")
	put("other.live")
	put("ses.deleted")
	put("ses.purged")
	if err := kv.Delete("ses.deleted"); err != nil {
		t.Fatalf("delete ses.deleted: %v", err)
	}
	if err := kv.Purge("ses.purged"); err != nil {
		t.Fatalf("purge ses.purged: %v", err)
	}
	copied := testnats.ServerCopiesKey(t, conn, bucket, "ses.copied", bucket, "ses.live")
	want := []struct {
		key           string
		op            nats.KeyValueOp
		revision      uint64
		serverWritten bool
	}{
		{"ses.live", nats.KeyValuePut, live, false},
		{"ses.deleted", nats.KeyValueDelete, testnats.LastSequence(t, conn, bucket, "ses.deleted"), false},
		{"ses.purged", nats.KeyValuePurge, testnats.LastSequence(t, conn, bucket, "ses.purged"), false},
		{"ses.copied", nats.KeyValuePut, copied, true},
	}

	watcher, err := Connect([]string{uri})
	if err != nil {
		t.Fatalf("connect the second connection: %v", err)
	}
	t.Cleanup(watcher.Close)
	subscribe := func(subject string) *nats.Subscription {
		t.Helper()
		sub, err := watcher.Conn.SubscribeSync(subject)
		if err != nil {
			t.Fatalf("subscribe to %s: %v", subject, err)
		}
		return sub
	}
	streamMsgGets, directGets, consumers := subscribe("$JS.API.STREAM.MSG.GET.>"), subscribe("$JS.API.DIRECT.GET.>"), subscribe("$JS.API.CONSUMER.>")
	if err := watcher.Conn.Flush(); err != nil {
		t.Fatalf("flush the subscriptions: %v", err)
	}

	// No span of its own: an answer can come late on a loaded machine with nothing wrong.
	ctx := testwait.Context(t)
	var asked []uint64
	var seq uint64
	for _, w := range want {
		asked = append(asked, seq)
		entry, err := kv.NextFromLeader(ctx, "ses.>", seq)
		if err != nil {
			t.Fatalf("NextFromLeader(ses.>, %d): %v; want %s", seq, err, w.key)
		}
		if entry.Bucket() != bucket || entry.Key() != w.key || entry.Operation() != w.op || entry.Revision() != w.revision || IsServerWritten(entry) != w.serverWritten {
			t.Fatalf("NextFromLeader(ses.>, %d) = %s/%s, %v at %d, server-written %t; want %s/%s, %v at %d, server-written %t",
				seq, entry.Bucket(), entry.Key(), entry.Operation(), entry.Revision(), IsServerWritten(entry), bucket, w.key, w.op, w.revision, w.serverWritten)
		}
		if w.op == nats.KeyValuePut && string(entry.Value()) != "ses.live" {
			t.Errorf("NextFromLeader(ses.>, %d) answered %s's value %q, want %q", seq, w.key, entry.Value(), "ses.live")
		}
		seq = entry.Revision() + 1
	}
	asked = append(asked, seq)
	if _, err := kv.NextFromLeader(ctx, "ses.>", seq); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("NextFromLeader(ses.>, %d) past the filter's last message = %v, want %v", seq, err, nats.ErrKeyNotFound)
	}

	for _, seq := range asked {
		request := requestFor(t, streamMsgGets, stream, testwait.Remaining(t, 30*time.Second))
		if request == nil {
			t.Fatalf("NextFromLeader(ses.>, %d) sent no stream message get of %s", seq, stream)
		}
		if want := "$JS.API.STREAM.MSG.GET." + stream; request.Subject != want {
			t.Errorf("NextFromLeader(ses.>, %d) sent %s, want %s", seq, request.Subject, want)
		}
		var body struct {
			Seq     *uint64 `json:"seq"`
			NextFor string  `json:"next_by_subj"`
			LastFor string  `json:"last_by_subj"`
		}
		if err := json.Unmarshal(request.Data, &body); err != nil {
			t.Fatalf("decode the request %s: %v", request.Data, err)
		}
		if body.Seq == nil || *body.Seq != seq || body.NextFor != "$KV."+bucket+".ses.>" || body.LastFor != "" {
			t.Errorf("NextFromLeader(ses.>, %d) asked %s, want the sequence and the filter's subject as next_by_subj", seq, request.Data)
		}
	}
	if sent := requestFor(t, directGets, stream, noRequestFor); sent != nil {
		t.Errorf("the sequence reads sent %s, want no direct get: a copy that is behind answers one", sent.Subject)
	}
	if sent := requestFor(t, consumers, stream, noRequestFor); sent != nil {
		t.Errorf("the sequence reads sent %s, want no consumer", sent.Subject)
	}
}

// A filter no stored-message read can filter on is refused before anything is sent: an empty
// filter, one with an empty token or a space, and one with a `>` before its last token.
func TestTheNextLeaderReadRefusesAFilterBeforeSendingIt(t *testing.T) {
	t.Parallel()
	const bucket = "kv_leader_seq_refused"
	stream := "KV_" + bucket
	uri, kv := leaderReadBucket(t, bucket)
	watcher, err := Connect([]string{uri})
	if err != nil {
		t.Fatalf("connect the second connection: %v", err)
	}
	t.Cleanup(watcher.Close)
	gets, err := watcher.Conn.SubscribeSync("$JS.API.STREAM.MSG.GET.>")
	if err != nil {
		t.Fatalf("subscribe to the stream message gets: %v", err)
	}
	if err := watcher.Conn.Flush(); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	ctx := testwait.Context(t)
	for _, filter := range []string{"", ".ses", "ses.", "ses..live", "ses live", "ses.>.live"} {
		if _, err := kv.NextFromLeader(ctx, filter, 0); !errors.Is(err, ErrInvalidSubject) {
			t.Errorf("NextFromLeader(%q) = %v, want %v", filter, err, ErrInvalidSubject)
		}
	}
	if sent := requestFor(t, gets, stream, noRequestFor); sent != nil {
		t.Errorf("a refused filter sent %s %s", sent.Subject, sent.Data)
	}
}

// A sequence read the connection's grant does not cover ends at the server's refusal, an
// ErrPublishDenied naming the stream message get, rather than at the end of the read's bound: the
// read is a confirmed request (requestConfirmedBounded). Every wait of the client runs on a clock
// the row never moves, and the read's own context ends only at the test's give-up, so the read ends,
// if at all, on the refusal.
func TestTheNextLeaderReadTheGrantRefusesEndsAtTheRefusal(t *testing.T) {
	t.Parallel()
	const bucket = "kv_leader_seq_denied"
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, "_INBOX.>", accountInfoSubject(), openSubject(bucket), createSubject(bucket))
	fake := clocktest.New(time.Now())
	client, err := Connect([]string{grant.URL}, answered(t, WithClock(fake), WithEnvironment(testnats.SeedOnly(seed)))...)
	if err != nil {
		t.Fatalf("connect the granted client: %v", err)
	}
	t.Cleanup(client.Close)
	kv, err := EnsureKeyValue(t.Context(), client.Conn, fakeWaitJetStreamOn(t, client.Conn, fake), &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	ctx := testwait.Context(t)
	_, err = runCall(func() (nats.KeyValueEntry, error) { return kv.NextFromLeader(ctx, ">", 0) }).
		await(t, "the sequence read the grant refuses to end on the refusal")
	if !errors.Is(err, ErrPublishDenied) {
		t.Fatalf("a sequence read the grant refuses = %v, want ErrPublishDenied", err)
	}
	if want := `Permissions Violation for Publish to "` + jsAPI("STREAM.MSG.GET", "KV_"+bucket) + `"`; !strings.Contains(err.Error(), want) {
		t.Fatalf("the refused sequence read = %v, want it to name %q", err, want)
	}
}

// A sequence read takes its reply over a channel of nats.RequestChanLen slots
// (requestConfirmedBounded), not over requestConfirmed's conn.SubscribeSync, which nats.go sizes at
// nats.Options.SubChanLen (65,536 pointers, 512 KiB allocated and zeroed per request): a refresh
// scan reads once for each message of a bucket. requestConfirmed of the same request is measured
// beside it, so a measurement that could not see that channel fails here rather than passing the
// read.
func TestTheNextLeaderReadAllocatesNoSubscriptionChannelOfTheDefaultSize(t *testing.T) {
	// Not parallel: it counts the bytes the process allocated per read (runtime.ReadMemStats
	// around them), which a test beside it would be counted into.
	const bucket = "kv_leader_seq_alloc"
	_, kv := leaderReadBucket(t, bucket)
	if _, err := kv.Put("ses.live", []byte("live")); err != nil {
		t.Fatalf("put ses.live: %v", err)
	}
	body := []byte(`{"seq":0,"next_by_subj":"$KV.` + bucket + `.ses.>"}`)
	// No span of its own: an answer can come late on a loaded machine with nothing wrong.
	ctx := testwait.Context(t)
	const reads = 64
	perRead := func(read func() error) uint64 {
		t.Helper()
		if err := read(); err != nil {
			t.Fatalf("warm-up read: %v", err)
		}
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		for range reads {
			if err := read(); err != nil {
				t.Fatalf("read: %v", err)
			}
		}
		runtime.ReadMemStats(&after)
		return (after.TotalAlloc - before.TotalAlloc) / reads
	}
	next := perRead(func() error {
		_, err := kv.NextFromLeader(ctx, "ses.>", 0)
		return err
	})
	confirmed := perRead(func() error {
		_, err := kv.owner.requestConfirmed(ctx, CallerKV, jsAPI("STREAM.MSG.GET", "KV_"+bucket), body)
		return err
	})
	t.Logf("bytes allocated per read: NextFromLeader %d, requestConfirmed %d", next, confirmed)
	if confirmed < 512<<10 {
		t.Fatalf("requestConfirmed allocated %d bytes per read, under its 512 KiB channel, so this measurement cannot see the channel", confirmed)
	}
	if next > 64<<10 {
		t.Fatalf("NextFromLeader allocated %d bytes per read, want at most 64 KiB", next)
	}
}
