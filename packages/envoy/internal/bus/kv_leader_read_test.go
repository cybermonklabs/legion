package bus

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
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

// canonicalMark is a standing mark.<sid> as native.EncodeMarkRecord writes it, from the fields of
// the shared vector "an ended mark with its snapshot", after change edits the record.
func canonicalMark(t *testing.T, change func(*native.MarkRecord)) string {
	t.Helper()
	record := native.MarkRecord{
		Owner: "legion", Actor: "actor-7", BindingGeneration: 2, N: 3,
		PublicationID: "0f1e2d3c4b5a69788796a5b4c3d2e1f0", Lane: native.OwnerWakePrefix + "legion",
		Source:   native.MarkPosition{StreamID: "NOTIF7a1Qx", Seq: 120},
		MarkedAt: time.Date(2026, 12, 24, 10, 0, 0, 123456789, time.UTC),
		Version:  4, Term: native.MarkTerm{Counter: 5, StreamID: "FANOUT5c2W"},
	}
	if change != nil {
		change(&record)
	}
	encoded, err := native.EncodeMarkRecord(record)
	if err != nil {
		t.Fatalf("the native contract refuses the test's mark record: %v", err)
	}
	return string(encoded)
}

// endedAtTheRecordsN ends the record as the shared vector does: case (a) at the record's own N.
func endedAtTheRecordsN(record *native.MarkRecord) {
	record.Ended = &native.MarkEnded{
		Case: native.MarkEndCaseA, N: record.N, Applied: native.MarkPosition{StreamID: "NOTIF7a1Qx", Seq: 140},
		At: time.Date(2026, 12, 24, 10, 5, 30, 0, time.UTC), Snapshot: native.MarkPosition{StreamID: "CTXREC3b9K", Seq: 77},
	}
}

// refusedMark changes one field of a canonical mark, and checks that the native contract refuses
// the result, so each refusal row fails for the reason it names.
func refusedMark(t *testing.T, canonical, before, after string) string {
	t.Helper()
	if strings.Count(canonical, before) != 1 {
		t.Fatalf("%q is not in the canonical mark exactly once: %s", before, canonical)
	}
	refused := strings.Replace(canonical, before, after, 1)
	if _, err := native.DecodeMarkRecord([]byte(refused)); err == nil {
		t.Fatalf("the native contract reads %s, which the test needs refused", refused)
	}
	return refused
}

// The rows each reader refuses as unreadable, never as an absent or ended mark: the shared
// vectors' N mismatches, an end whose snapshot names no position, and a standing mark whose
// marked_at is missing or is not a canonical time.
func refusedMarks(t *testing.T) map[string]string {
	t.Helper()
	standing, ended := canonicalMark(t, nil), canonicalMark(t, endedAtTheRecordsN)
	const stamp = `"marked_at":"2026-12-24T10:00:00.123456789Z",`
	return map[string]string{
		"an end naming an older mark":       refusedMark(t, ended, `"case":"a","n":3`, `"case":"a","n":2`),
		"an end naming a newer mark":        refusedMark(t, ended, `"case":"a","n":3`, `"case":"a","n":4`),
		"an end with an empty snapshot":     refusedMark(t, ended, `"snapshot":{"stream_id":"CTXREC3b9K","seq":77}`, `"snapshot":{}`),
		"a standing mark with no time":      refusedMark(t, standing, stamp, ``),
		"a standing mark with no real time": refusedMark(t, standing, stamp, `"marked_at":"not a time",`),
		"a time that is not canonical":      refusedMark(t, standing, stamp, `"marked_at":"2026-12-24T10:00:00.1234567890Z",`),
		"a state of two forms":              refusedMark(t, standing, `"state":{"standing":{}}`, `"state":{"standing":{},"ended":{}}`),
		"a state of an unknown form":        refusedMark(t, standing, `"state":{"standing":{}}`, `"state":{"removing":{}}`),
		"no JSON value":                     `{`,
	}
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
	check := func(name, body, want string, standing, unreadable bool) {
		t.Helper()
		if _, err := kv.Put("mark."+id, []byte(body)); err != nil {
			t.Fatal(err)
		}
		active, got, err := client.SessionSuspension(ctx, id)
		if active != standing || got != want || (err != nil) != unreadable || errors.Is(err, ErrUnreadableSessionMark) != unreadable {
			t.Errorf("%s: standing=%t, time=%q, err=%v; want %t, %q, unreadable=%t", name, active, got, err, standing, want, unreadable)
		}
	}
	check("a standing mark", canonicalMark(t, nil), "2026-12-24T10:00:00.123456789Z", true, false)
	check("a time with no fraction", canonicalMark(t, func(record *native.MarkRecord) {
		record.MarkedAt = time.Date(2026, 12, 22, 8, 9, 10, 0, time.UTC)
	}), "2026-12-22T08:09:10Z", true, false)
	check("an ended mark", canonicalMark(t, endedAtTheRecordsN), "", false, false)
	for name, body := range refusedMarks(t) {
		check(name, body, "", false, true)
	}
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
	standing := canonicalMark(t, nil)
	ended := canonicalMark(t, endedAtTheRecordsN)
	refused := refusedMarks(t)
	put := func(id, body string) {
		t.Helper()
		if _, err := kv.Put("mark."+id, []byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	put("standing", standing)
	put("ended", ended)
	put("unreadable", `{`)
	for name, body := range refused {
		put(strings.ReplaceAll(name, " ", "-"), body)
	}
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
	for name := range refused {
		id := strings.ReplaceAll(name, " ", "-")
		held, err := client.SessionSuspensionAtLeader(ctx, id)
		if held || !errors.Is(err, ErrUnreadableSessionMark) {
			t.Errorf("leader read of mark.%s (%s) = %t, %v; want an unreadable mark, which frees no claim", id, name, held, err)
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

// The cross-family gate's regression test at a1ba6a07: an end for an older mark is no end of the
// current one, so the claim's leader read refuses it and frees nothing. The fixture is the shared
// vector "an ended mark with its snapshot", byte for byte.
func TestSol10ClaimLeaderRejectsAnEndForAnOlderMark(t *testing.T) {
	const good = `{"owner":"legion","actor":"actor-7","binding_generation":2,"n":3,"publication_id":"0f1e2d3c4b5a69788796a5b4c3d2e1f0","lane":"notifications.envoy.ownerwake.legion","source":{"stream_id":"NOTIF7a1Qx","seq":120},"marked_at":"2026-12-24T10:00:00.123456789Z","visibility":{"unknown":{}},"state":{"ended":{"case":"a","n":3,"applied":{"stream_id":"NOTIF7a1Qx","seq":140},"at":"2026-12-24T10:05:30Z","snapshot":{"stream_id":"CTXREC3b9K","seq":77}}},"version":4,"term":{"counter":5,"stream_id":"FANOUT5c2W"}}`
	if strings.Count(good, `"case":"a","n":3`) != 1 {
		t.Fatal("bad fault anchor")
	}
	if decoded, err := native.DecodeMarkRecord([]byte(good)); err != nil {
		t.Fatalf("the shared vector does not decode: %v", err)
	} else if encoded, err := native.EncodeMarkRecord(decoded); err != nil || string(encoded) != good {
		t.Fatalf("the fixture is not the canonical encoding of its record: %s, %v", encoded, err)
	}
	bad := strings.Replace(good, `"case":"a","n":3`, `"case":"a","n":2`, 1)
	for _, row := range []struct {
		name            string
		body            string
		wantUnavailable bool
	}{
		{"genuine end of current mark", good, false},
		{"end names prior mark generation", bad, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			decoded, canonicalErr := native.DecodeMarkRecord([]byte(row.body))
			if row.wantUnavailable {
				if canonicalErr == nil || !strings.Contains(canonicalErr.Error(), "state.ended.n is not the record's n") {
					t.Fatalf("canonical decoder: %v", canonicalErr)
				}
			} else if canonicalErr != nil || decoded.Ended == nil || decoded.N != 3 || decoded.Ended.N != 3 {
				t.Fatalf("fixture is not a valid, matching end: %+v / %v", decoded, canonicalErr)
			}
			data, err := json.Marshal(map[string]any{"message": map[string]any{"data": []byte(row.body)}})
			if err != nil {
				t.Fatal(err)
			}
			req := &scriptedRequests{answers: []string{string(data)}}
			held, err := readSessionMarkAtLeader(t.Context(), JetStreamAPI{Requests: req}, "ses-checked")
			want := []string{"$JS.API.STREAM.MSG.GET.KV_envoy_session_marks"}
			if !slices.Equal(req.sent, want) {
				t.Fatalf("wrong control: sent %v, want %v", req.sent, want)
			}
			if held || (err != nil) != row.wantUnavailable {
				t.Fatalf("claim leader read held=%t err=%v, want held=false unavailable=%t (canonical decoder: %v)", held, err, row.wantUnavailable, canonicalErr)
			}
		})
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
	direct := requestFor(t, directGets, stream, testwait.Remaining(t, testwait.Margin()))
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
	leader := requestFor(t, streamMsgGets, stream, testwait.Remaining(t, testwait.Margin()))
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
