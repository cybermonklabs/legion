//go:build unix

package envoybus_test

import (
	"context"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

// servedReadDeadline is the deadline Dispatch's read of catch-up's served key runs under.
const servedReadDeadline = 2 * time.Second

const servedStream = "KV_" + native.ContextRecordsBucket

// servedServerGrant is grant in the server-authorization shape testnats.StartGranted takes, deny
// lists included, so the user holds no more than natsgrant renders.
func servedServerGrant(grant natsgrant.Permissions) testnats.Grant {
	return testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}
}

func connectServed(t *testing.T, uri, seed string) *envoybus.CatchupServedReader {
	t.Helper()
	reader, err := envoybus.ConnectCatchupServed(t.Name(), []string{uri}, testnats.SeedOnly(seed), "")
	if err != nil {
		t.Fatalf("connect Dispatch's served reader: %v", err)
	}
	t.Cleanup(func() {
		if err := reader.Close(); err != nil {
			t.Errorf("close Dispatch's served reader: %v", err)
		}
	})
	return reader
}

func servedName(served envoybus.CatchupServed) string {
	if served == envoybus.CatchupServedPresent {
		return "served"
	}
	return "absent"
}

// readServed reads the served key under the deadline Dispatch's read takes, and answers how long
// after that deadline the read returned.
func readServed(t *testing.T, reader *envoybus.CatchupServedReader) (envoybus.CatchupServed, time.Duration, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), servedReadDeadline)
	defer cancel()
	deadline, _ := ctx.Deadline()
	served, err := reader.Read(ctx)
	return served, time.Since(deadline), err
}

func requireServed(t *testing.T, reader *envoybus.CatchupServedReader, want envoybus.CatchupServed) {
	t.Helper()
	served, _, err := readServed(t, reader)
	if err != nil || served != want {
		t.Fatalf("the read answered %s, %v; want %s", servedName(served), err, servedName(want))
	}
}

func requireServedError(t *testing.T, reader *envoybus.CatchupServedReader) {
	t.Helper()
	if served, _, err := readServed(t, reader); err == nil {
		t.Fatalf("the read answered %s, want an error", servedName(served))
	}
}

// servedMarker is catch-up's marker, as its store writes it.
func servedMarker(t *testing.T) []byte {
	t.Helper()
	body, err := listenerwire.EncodeCatchupServedMarker(listenerwire.CatchupServedMarker{ServedAt: time.Now().UTC()})
	if err != nil {
		t.Fatalf("encode the served marker: %v", err)
	}
	return body
}

// Dispatch reads catch-up's served key through envoybus under exactly its own grant, with the
// 2-second deadline its read takes, and the read answers served for catch-up's marker alone: a put
// the bucket's stream holds with the expectation its store sent, with exactly one value of each
// header the direct get adds, naming the bucket's stream and the key's subject, no source and no
// status, and a body that decodes as the marker. A missing key and a delete or purge marker answer
// absent, and every other answer is an error: no bucket, a grant without the direct get, a
// responder in place of the stream that never answers (within the read's deadline) or that answers
// on another subject, a record the server wrote itself, a body that is not the marker's form and a
// put sent with no expectation.
func TestDispatchReadsServedOnlyForCatchupsMarker(t *testing.T) {
	t.Parallel()
	full := natsgrant.Dispatch("example-dispatch")
	direct := listenerwire.CatchupServedDirectGetSubject()
	lacking := full
	lacking.Publish = slices.DeleteFunc(slices.Clone(full.Publish), func(row string) bool { return row == direct })
	if len(lacking.Publish) != len(full.Publish)-1 {
		t.Fatalf("Dispatch's grant holds %d rows of %s, want one", len(full.Publish)-len(lacking.Publish), direct)
	}
	dispatchSeed, dispatchPublic := testnats.User(t)
	lackingSeed, lackingPublic := testnats.User(t)
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: dispatchPublic, Grant: servedServerGrant(full)},
		testnats.GrantedUser{Public: lackingPublic, Grant: servedServerGrant(lacking)},
	)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the administrator's JetStream: %v", err)
	}
	reader := connectServed(t, server.URL(), dispatchSeed)
	lackingReader := connectServed(t, server.URL(), lackingSeed)
	clearServed := func(t *testing.T) {
		t.Helper()
		subject := testnats.KVSubject(native.ContextRecordsBucket, listenerwire.CatchupServedKey)
		if err := js.PurgeStream(servedStream, &nats.StreamPurgeRequest{Subject: subject}); err != nil {
			t.Fatalf("purge %s: %v", subject, err)
		}
	}

	t.Run("(d) no such bucket: an error", func(t *testing.T) {
		requireServedError(t, reader)
	})

	t.Run("(f) a responder in place of the stream that never answers: an error within the deadline", func(t *testing.T) {
		responder, err := admin.SubscribeSync(direct)
		if err != nil {
			t.Fatalf("subscribe %s: %v", direct, err)
		}
		defer func() { _ = responder.Unsubscribe() }()
		if err := admin.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush the responder's subscription: %v", err)
		}
		served, late, err := readServed(t, reader)
		if err == nil {
			t.Fatalf("the read answered %s, want an error", servedName(served))
		}
		// A read that ends with its caller's context returns at the deadline; a second past it is
		// a wait of the read's own.
		if late > time.Second {
			t.Fatalf("the read returned %v past its caller's deadline, with %v", late, err)
		}
		if _, err := responder.NextMsg(0); err != nil {
			t.Fatalf("the responder took no request: %v", err)
		}
	})

	t.Run("(g) a responder in place of the stream that answers on another subject: an error", func(t *testing.T) {
		body := servedMarker(t)
		responder, err := admin.Subscribe(direct, func(request *nats.Msg) {
			_ = request.RespondMsg(&nats.Msg{Header: nats.Header{
				nats.ExpectedLastSubjSeqHdr: []string{"0"},
				nats.JSStream:               []string{servedStream},
				nats.JSSubject:              []string{testnats.KVSubject(native.ContextRecordsBucket, "h.s1.c1")},
				nats.JSSequence:             []string{"7"},
				nats.JSTimeStamp:            []string{time.Now().UTC().Format(time.RFC3339Nano)},
			}, Data: body})
		})
		if err != nil {
			t.Fatalf("subscribe %s: %v", direct, err)
		}
		defer func() { _ = responder.Unsubscribe() }()
		if err := admin.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush the responder's subscription: %v", err)
		}
		requireServedError(t, reader)
	})

	kv := testnats.CreateKeyValueOn(t, admin, &nats.KeyValueConfig{Bucket: native.ContextRecordsBucket})

	t.Run("(b) no served key: absent", func(t *testing.T) {
		requireServed(t, reader, envoybus.CatchupServedAbsent)
	})

	t.Run("(a) catch-up's marker: served", func(t *testing.T) {
		clearServed(t)
		if _, err := kv.Create(listenerwire.CatchupServedKey, servedMarker(t)); err != nil {
			t.Fatalf("store the marker: %v", err)
		}
		requireServed(t, reader, envoybus.CatchupServedPresent)
	})

	t.Run("(e) a grant without the direct get: an error", func(t *testing.T) {
		requireServedError(t, lackingReader)
	})

	for _, marked := range []struct {
		name string
		mark func(string) error
	}{
		{"a delete marker", func(key string) error { return kv.Delete(key) }},
		{"a purge marker", func(key string) error { return kv.Purge(key) }},
	} {
		t.Run("(c) "+marked.name+": absent", func(t *testing.T) {
			clearServed(t)
			if _, err := kv.Create(listenerwire.CatchupServedKey, servedMarker(t)); err != nil {
				t.Fatalf("store the marker: %v", err)
			}
			if err := marked.mark(listenerwire.CatchupServedKey); err != nil {
				t.Fatalf("write %s: %v", marked.name, err)
			}
			requireServed(t, reader, envoybus.CatchupServedAbsent)
		})
	}

	const copied = "copied"
	if _, err := kv.Create(copied, servedMarker(t)); err != nil {
		t.Fatalf("store the marker on %s: %v", copied, err)
	}
	for _, forged := range []struct {
		name  string
		forge func(t *testing.T)
	}{
		{"a JetStream API answer", func(t *testing.T) {
			testnats.ServerWritesKey(t, admin, native.ContextRecordsBucket, listenerwire.CatchupServedKey, testnats.StreamInfo(servedStream), nil)
		}},
		{"a direct get's copy of another key holding the marker", func(t *testing.T) {
			testnats.ServerCopiesKey(t, admin, native.ContextRecordsBucket, listenerwire.CatchupServedKey, native.ContextRecordsBucket, copied)
		}},
		{"that copy asked with no_hdr, stored with no header", func(t *testing.T) {
			request := `{"last_by_subj":` + strconv.Quote(testnats.KVSubject(native.ContextRecordsBucket, copied)) + `,"no_hdr":true}`
			testnats.ServerWritesKey(t, admin, native.ContextRecordsBucket, listenerwire.CatchupServedKey, "$JS.API.DIRECT.GET."+servedStream, []byte(request))
		}},
		{"a status record", func(t *testing.T) {
			request, data := testnats.NoWaitPull(t, admin, native.ContextRecordsBucket)
			testnats.ServerWritesKey(t, admin, native.ContextRecordsBucket, listenerwire.CatchupServedKey, request, data)
		}},
	} {
		t.Run("(h) "+forged.name+": an error", func(t *testing.T) {
			clearServed(t)
			forged.forge(t)
			requireServedError(t, reader)
		})
	}

	for _, put := range []struct {
		name  string
		store func() error
	}{
		{"an empty body", func() error {
			_, err := kv.Create(listenerwire.CatchupServedKey, nil)
			return err
		}},
		{"a marker with a field it does not know", func() error {
			_, err := kv.Create(listenerwire.CatchupServedKey, []byte(`{"served_at":"2026-12-22T05:00:00Z","replica":"a"}`))
			return err
		}},
		{"the marker's body sent with no expectation", func() error {
			_, err := kv.Put(listenerwire.CatchupServedKey, servedMarker(t))
			return err
		}},
	} {
		t.Run("(i) a put of "+put.name+": an error", func(t *testing.T) {
			clearServed(t)
			if err := put.store(); err != nil {
				t.Fatalf("store %s: %v", put.name, err)
			}
			requireServedError(t, reader)
		})
	}
}
