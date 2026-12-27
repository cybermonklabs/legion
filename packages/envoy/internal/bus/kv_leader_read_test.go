package bus

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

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

func TestSessionMarkMustDecodeToDecideWhetherClaimIsHeld(t *testing.T) {
	t.Parallel()
	uri, kv := leaderReadBucket(t, "envoy_session_marks")
	client, err := Connect([]string{uri})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	const id = "test-session"
	const stamp = "2026-12-22T08:09:10.123456789Z"
	check := func(body, want string, standing, unavailable bool) {
		t.Helper()
		if _, err := kv.Put("mark."+id, []byte(body)); err != nil {
			t.Fatal(err)
		}
		active, got, err := client.SessionSuspension(ctx, id)
		if active != standing || got != want || (err != nil) != unavailable {
			t.Errorf("%s: standing=%t, time=%q, err=%v; want %t, %q, unavailable=%t", body, active, got, err, standing, want, unavailable)
		}
	}
	check(`{"state":{"standing":{}},"marked_at":"`+stamp+`"}`, stamp, true, false)
	check(`{"state":{"standing":{}}}`, "", true, false)
	check(`{"state":{"standing":{}},"marked_at":"not a time"}`, "", true, false)
	check(`{"state":{"ended":{"case":"a","n":1,"applied":{"stream_id":"source","seq":3},"at":"2026-12-22T12:00:00Z","snapshot":{}}},"marked_at":"`+stamp+`"}`, "", false, false)
	check(`{"state":{"standing":{},"ended":{}}}`, "", false, true)
	check(`{"state":{"ended":{}}}`, "", false, true)
	check(`{"state":{"removing":{}}}`, "", false, true)
	check(`{"state":{},"marked_at":"`+stamp+`"}`, "", false, true)
	check(`{`, "", false, true)
}

// A claim write acts on a mark's absence or end, which a replica that is behind can answer, so the
// claim read asks the stream leader and refuses an answer it cannot read.
func TestTheClaimsMarkReadAsksTheStreamLeader(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_session_marks"
	stream := "KV_" + bucket
	uri, kv := leaderReadBucket(t, bucket)
	client, err := Connect([]string{uri})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	watcher, err := Connect([]string{uri})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(watcher.Close)
	directGets, err := watcher.Conn.SubscribeSync("$JS.API.DIRECT.GET.>")
	if err != nil {
		t.Fatal(err)
	}
	streamMsgGets, err := watcher.Conn.SubscribeSync("$JS.API.STREAM.MSG.GET.>")
	if err != nil {
		t.Fatal(err)
	}
	if err := watcher.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	const standing = `{"state":{"standing":{}},"marked_at":"2026-12-22T08:09:10Z"}`
	const ended = `{"state":{"ended":{"case":"a","n":1,"applied":{"stream_id":"source","seq":3},"at":"2026-12-22T12:00:00Z","snapshot":{}}}}`
	put := func(id, body string) {
		t.Helper()
		if _, err := kv.Put("mark."+id, []byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	put("standing", standing)
	put("ended", ended)
	put("unreadable", `{`)
	put("deleted", standing)
	if err := kv.Delete("mark.deleted"); err != nil {
		t.Fatal(err)
	}
	put("purged", standing)
	if err := kv.Purge("mark.purged"); err != nil {
		t.Fatal(err)
	}
	js, err := JetStreamOn(kv.Streams().Conn())
	if err != nil {
		t.Fatal(err)
	}
	unknown := nats.NewMsg("$KV." + bucket + ".mark.unknown-operation")
	unknown.Header.Set("KV-Operation", "ROLLUP")
	unknown.Data = []byte(standing)
	if _, err := js.PublishMsg(unknown); err != nil {
		t.Fatal(err)
	}

	held, err := client.SessionSuspensionAtLeader(ctx, "standing")
	if err != nil || !held {
		t.Fatalf("leader read of a standing mark = %t, %v; want standing", held, err)
	}
	// The read returned, so a request it sent has reached the server; a missing one is not late.
	leader := requestFor(t, streamMsgGets, stream, 10*time.Second)
	if leader == nil {
		t.Fatalf("the claim's mark read sent no stream message get of %s; a replica that is behind answers a direct get", stream)
	}
	if want := `"last_by_subj":"$KV.` + bucket + `.mark.standing"`; leader.Subject != "$JS.API.STREAM.MSG.GET."+stream || !strings.Contains(string(leader.Data), want) {
		t.Errorf("the claim's mark read sent %s %s, want $JS.API.STREAM.MSG.GET.%s carrying %s", leader.Subject, leader.Data, stream, want)
	}
	if sent := requestBeforeMarker(t, client.Connection(), watcher.Connection(), directGets, stream); sent != nil {
		t.Errorf("the claim's mark read sent %s too, want no direct get", sent.Subject)
	}

	for _, tc := range []struct {
		id          string
		held        bool
		unavailable bool
	}{
		{"ended", false, false},
		{"missing", false, false},
		{"deleted", false, false},
		{"purged", false, false},
		{"unreadable", false, true},
		{"unknown-operation", false, true},
	} {
		held, err := client.SessionSuspensionAtLeader(ctx, tc.id)
		if held != tc.held || (err != nil) != tc.unavailable {
			t.Errorf("leader read of mark.%s = %t, %v; want standing=%t, unavailable=%t", tc.id, held, err, tc.held, tc.unavailable)
		}
	}
	if standing, _, err := client.SessionSuspension(ctx, "unknown-operation"); standing || err == nil {
		t.Errorf("display read of an unknown KV operation = %t, %v; want an error, not an absent mark", standing, err)
	}
}

// A leader's "no message" for a mark is no proof of absence: its store can list the subject and
// fail to read it. The claim read takes the absence only where the leader's index of exactly that
// subject lists nothing, and answers an error that frees no claim where it lists one.
func TestTheClaimsMarkReadTakesAnAbsenceOnlyWhereTheLeaderListsNoMessage(t *testing.T) {
	t.Parallel()
	const stream = "KV_envoy_session_marks"
	const subject = "$KV.envoy_session_marks.mark.ses-checked"
	const (
		get  = "$JS.API.STREAM.MSG.GET." + stream
		info = "$JS.API.STREAM.INFO." + stream

		noMessage  = `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`
		listed     = `{"total":1,"state":{"messages":1,"subjects":{"` + subject + `":1}},"cluster":{"leader":"n1"}}`
		notListed  = `{"total":0,"state":{"messages":0},"cluster":{"leader":"n1"}}`
		leaderless = `{"total":0,"state":{"messages":0},"cluster":{"leader":""}}`
	)
	for _, row := range []struct {
		name        string
		answers     []string
		unreadable  bool
		unavailable bool
	}{
		{"the leader lists no message", []string{noMessage, notListed}, false, false},
		{"the leader lists a message it cannot read", []string{noMessage, listed}, true, true},
		{"a copy that is not the leader answers the listing", []string{noMessage, leaderless}, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			requests := &scriptedRequests{answers: row.answers}
			held, err := readSessionMarkAtLeader(testwait.Context(t), JetStreamAPI{Requests: requests}, "ses-checked")
			if want := []string{get, info}; !slices.Equal(requests.sent, want) {
				t.Fatalf("the claim's mark read sent %v, want %v", requests.sent, want)
			}
			if held || (err != nil) != row.unavailable || errors.Is(err, ErrUnreadableSubject) != row.unreadable {
				t.Fatalf("the claim's mark read = %t, %v; want standing=false, unavailable=%t, unreadable=%t", held, err, row.unavailable, row.unreadable)
			}
		})
	}
}

// A NATS user without the leader-read grant is refused; the refusal is no answer about the mark.
func TestTheClaimsMarkReadTakesARefusedGrantForNoAnswer(t *testing.T) {
	t.Parallel()
	for _, refused := range []error{nats.ErrPermissionViolation, nats.ErrTimeout, nats.ErrNoResponders} {
		held, err := readSessionMarkAtLeader(testwait.Context(t), JetStreamAPI{Requests: refusingRequests{refused}}, "ses-checked")
		if held || !errors.Is(err, refused) {
			t.Errorf("the claim's mark read over %v = %t, %v; want an error naming it, never an absent mark", refused, held, err)
		}
	}
}

type refusingRequests struct{ err error }

func (r refusingRequests) RequestWithContext(context.Context, string, []byte) (*nats.Msg, error) {
	return nil, r.err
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
