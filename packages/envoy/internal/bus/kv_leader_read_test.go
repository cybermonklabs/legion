package bus

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func leaderReadBucket(t *testing.T, bucket string) (string, KeyValue) {
	t.Helper()
	uri := testnats.URL(t)
	client, err := Connect([]string{uri})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	js, err := client.Conn.JetStream(testnats.MaxWait(t))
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

func requestBeforeMarker(t *testing.T, sender, observer *nats.Conn, sub *nats.Subscription, stream string) *nats.Msg {
	t.Helper()
	awaitRequestMarker(t, sender, observer)
	ctx := testwait.Context(t)
	pending, _, err := sub.Pending()
	if err != nil {
		t.Fatalf("count observed requests before the marker: %v", err)
	}
	for range pending {
		msg, err := sub.NextMsgWithContext(ctx)
		if err != nil {
			t.Fatalf("read a queued request before the marker: %v", err)
		}
		if strings.Contains(msg.Subject, stream) {
			return msg
		}
	}
	return nil
}

func awaitRequestMarker(t *testing.T, sender, observer *nats.Conn) {
	t.Helper()
	marker := nats.NewInbox()
	barrier, err := observer.SubscribeSync(marker)
	if err != nil {
		t.Fatalf("subscribe to the wire marker: %v", err)
	}
	defer func() { _ = barrier.Unsubscribe() }()
	ctx := testwait.Context(t)
	if err := observer.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the wire marker subscription: %v", err)
	}
	if err := sender.Publish(marker, nil); err != nil {
		t.Fatalf("send the wire marker after the observed publishes: %v", err)
	}
	if _, err := barrier.NextMsgWithContext(ctx); err != nil {
		t.Fatalf("read the wire marker: %v", err)
	}
}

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
	if sent := requestBeforeMarker(t, kv.owner.Connection(), watcher.Connection(), streamMsgGets, stream); sent != nil {
		t.Errorf("Get(%s) sent %s too, want the direct get alone", key, sent.Subject)
	}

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
	if sent := requestBeforeMarker(t, kv.owner.Connection(), watcher.Connection(), directGets, stream); sent != nil {
		t.Errorf("GetFromLeader(%s) sent %s, want no direct get at all: a copy that is behind answers one", key, sent.Subject)
	}
}

func TestTheLeaderReadAnswersAKeyAsGetDoes(t *testing.T) {
	t.Parallel()
	const bucket = "kv_leader_answers"
	_, kv := leaderReadBucket(t, bucket)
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

func TestTheNewestLeaderReadAnswersAMarkerAtTheSequenceItIsStoredAt(t *testing.T) {
	t.Parallel()
	const bucket = "kv_leader_newest"
	_, kv := leaderReadBucket(t, bucket)
	conn := kv.Streams().Conn()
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

	js, err := conn.JetStream(testnats.MaxWait(t))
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

func TestLeaderReadsInterpretKnownExpiryMarkersLikeThePinnedWatcher(t *testing.T) {
	t.Parallel()
	const bucket = "kv_leader_expiry_markers"
	_, kv := leaderReadBucket(t, bucket)
	js, err := kv.Streams().Conn().JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, operation, reason string
		want                    nats.KeyValueOp
	}{
		{"maxage", "", "MaxAge", nats.KeyValuePurge},
		{"purge", "", "Purge", nats.KeyValuePurge},
		{"remove", "", "Remove", nats.KeyValueDelete},
		{"unknown-reason", "", "Other", nats.KeyValuePut},
		{"explicit-delete", kvDeleteMarker, "Purge", nats.KeyValueDelete},
		{"explicit-purge", kvPurgeMarker, "Remove", nats.KeyValuePurge},
		{"unknown-operation", "Other", "MaxAge", nats.KeyValuePut},
	} {
		t.Run(row.name, func(t *testing.T) {
			header := nats.Header{jetstream.MarkerReasonHeader: []string{row.reason}}
			if row.operation != "" {
				header.Set(kvOperationHeader, row.operation)
			}
			ack, err := js.PublishMsg(&nats.Msg{Subject: testnats.KVSubject(bucket, row.name), Header: header, Data: []byte("value")})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			watcher, err := kv.WatchHandle().Watch(ctx, row.name)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = watcher.Stop(); DrainWatcher(watcher) }()
			watched := testwait.Receive(t, "the marker through the pinned watcher", watcher.Updates())
			if watched == nil || nats.KeyValueOp(watched.Operation()) != row.want {
				t.Fatalf("pinned watcher operation = %v, want %v", watched, row.want)
			}
			newest, err := kv.NewestFromLeader(ctx, row.name)
			if err != nil || newest.Operation() != row.want || newest.Revision() != ack.Sequence {
				t.Fatalf("newest leader entry = %v, %v; want operation %v at %d", newest, err, row.want, ack.Sequence)
			}
			entry, err := kv.GetFromLeader(ctx, row.name)
			latest, latestErr := kv.GetLatestFromLeader(ctx, row.name)
			revision, revisionErr := kv.GetRevisionFromLeader(ctx, row.name, ack.Sequence)
			if row.want != nats.KeyValuePut {
				if !errors.Is(err, nats.ErrKeyNotFound) || !errors.Is(latestErr, nats.ErrKeyNotFound) || !errors.Is(revisionErr, nats.ErrKeyNotFound) || latest.Revision != ack.Sequence {
					t.Errorf("marker reads = %v, %v, %v at %d; want absence at %d", err, latestErr, revisionErr, latest.Revision, ack.Sequence)
				}
				classified, err := kv.ReadFromLeader(ctx, row.name)
				if err != nil || classified.Kind != LeaderMarker || classified.Revision != ack.Sequence {
					t.Errorf("classified marker = %+v, %v; want LeaderMarker at %d", classified, err, ack.Sequence)
				}
			} else if err != nil || latestErr != nil || revisionErr != nil || string(entry.Value()) != "value" || string(revision.Value()) != "value" {
				t.Errorf("ordinary put reads = %v, %v, %v; want original value", err, latestErr, revisionErr)
			}
		})
	}
}
