package bus_test

import (
	"context"
	"slices"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

// servedReadDeadline is the deadline Dispatch's read of catch-up's served key runs under.
const servedReadDeadline = 2 * time.Second

// servedRig is one in-process server with JetStream whose users hold exactly Dispatch's grant, and
// that grant without the direct get of the served key, beside the administrator that makes the
// bucket and writes and forges its records.
type servedRig struct {
	admin    *natsgo.Conn
	js       natsgo.JetStreamContext
	dispatch *bus.ServedReader
	lacking  *bus.ServedReader
}

func startServedRig(t *testing.T) servedRig {
	t.Helper()
	full := natsgrant.Dispatch("example-dispatch")
	lacking := full
	lacking.Publish = slices.DeleteFunc(slices.Clone(full.Publish), func(row string) bool {
		return row == listenerwire.CatchupServedDirectGetSubject()
	})
	if len(lacking.Publish) != len(full.Publish)-1 {
		t.Fatalf("Dispatch's grant holds %d rows of %s, want one", len(full.Publish)-len(lacking.Publish), listenerwire.CatchupServedDirectGetSubject())
	}
	dispatchSeed, dispatchPublic := testnats.User(t)
	lackingSeed, lackingPublic := testnats.User(t)
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: dispatchPublic, Grant: serverGrant(full)},
		testnats.GrantedUser{Public: lackingPublic, Grant: serverGrant(lacking)},
	)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the administrator's JetStream: %v", err)
	}
	return servedRig{
		admin:    admin,
		js:       js,
		dispatch: connectServedReader(t, server.URL(), dispatchSeed),
		lacking:  connectServedReader(t, server.URL(), lackingSeed),
	}
}

// serverGrant is grant in the server-authorization shape testnats.StartGranted takes, deny lists
// included, so the user holds no more than natsgrant renders.
func serverGrant(grant natsgrant.Permissions) testnats.Grant {
	return testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}
}

func connectServedReader(t *testing.T, uri, seed string) *bus.ServedReader {
	t.Helper()
	reader, err := bus.ConnectServedReader([]string{uri}, bus.WithName(t.Name()), bus.WithEnvironment(testnats.SeedOnly(seed)))
	if err != nil {
		t.Fatalf("connect a served reader: %v", err)
	}
	t.Cleanup(func() {
		if err := reader.Close(); err != nil {
			t.Errorf("close the served reader: %v", err)
		}
	})
	return reader
}

// read reads the served key under the deadline Dispatch's read takes, and answers when the read
// returned past that deadline.
func read(t *testing.T, reader *bus.ServedReader) (bus.ServedAnswer, time.Duration, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), servedReadDeadline)
	defer cancel()
	deadline, _ := ctx.Deadline()
	answer, err := reader.Read(ctx)
	return answer, time.Since(deadline), err
}

func requireServed(t *testing.T, reader *bus.ServedReader, want bus.ServedAnswer) {
	t.Helper()
	answer, _, err := read(t, reader)
	if err != nil || answer != want {
		t.Fatalf("the read answered %v, %v; want %v", answer, err, want)
	}
}

func requireReadError(t *testing.T, reader *bus.ServedReader) {
	t.Helper()
	if answer, _, err := read(t, reader); err == nil {
		t.Fatalf("the read answered %v, want an error", answer)
	}
}

// marker is catch-up's marker, as its store writes it.
func marker(t *testing.T) []byte {
	t.Helper()
	body, err := listenerwire.EncodeCatchupServedMarker(listenerwire.CatchupServedMarker{ServedAt: time.Now().UTC()})
	if err != nil {
		t.Fatalf("encode the served marker: %v", err)
	}
	return body
}

const servedStream = "KV_" + native.ContextRecordsBucket

// clearServed removes every message of the served key, so the key holds none, as before its first
// store.
func (r servedRig) clearServed(t *testing.T) {
	t.Helper()
	subject := testnats.KVSubject(native.ContextRecordsBucket, listenerwire.CatchupServedKey)
	if err := r.js.PurgeStream(servedStream, &natsgo.StreamPurgeRequest{Subject: subject}); err != nil {
		t.Fatalf("purge %s: %v", subject, err)
	}
}

// A read of catch-up's served key under exactly Dispatch's grant answers present for catch-up's
// marker alone: a put the bucket's stream holds with the expectation its store sent, with exactly
// one value of each header the direct get adds, naming the bucket's stream and the key's subject,
// no source and no status, and a body that decodes as the marker. A missing key and a delete or
// purge marker answer absent, and every other answer is an error: no bucket, a grant without the
// direct get, a responder in place of the stream that never answers (within the read's deadline)
// or that answers on another subject, a record the server wrote itself, a body that is not the
// marker's form and a put sent with no expectation.
func TestTheServedReaderAnswersOnlyForCatchupsMarker(t *testing.T) {
	t.Parallel()
	rig := startServedRig(t)
	direct := listenerwire.CatchupServedDirectGetSubject()

	t.Run("(d) no such bucket: an error", func(t *testing.T) {
		requireReadError(t, rig.dispatch)
	})

	t.Run("(f) a responder in place of the stream that never answers: an error within the deadline", func(t *testing.T) {
		responder, err := rig.admin.SubscribeSync(direct)
		if err != nil {
			t.Fatalf("subscribe %s: %v", direct, err)
		}
		defer func() { _ = responder.Unsubscribe() }()
		if err := rig.admin.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush the responder's subscription: %v", err)
		}
		answer, late, err := read(t, rig.dispatch)
		if err == nil {
			t.Fatalf("the read answered %v, want an error", answer)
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
		body := marker(t)
		responder, err := rig.admin.Subscribe(direct, func(request *natsgo.Msg) {
			_ = request.RespondMsg(&natsgo.Msg{Header: natsgo.Header{
				natsgo.ExpectedLastSubjSeqHdr: []string{"0"},
				natsgo.JSStream:               []string{servedStream},
				natsgo.JSSubject:              []string{testnats.KVSubject(native.ContextRecordsBucket, "h.s1.c1")},
				natsgo.JSSequence:             []string{"7"},
				natsgo.JSTimeStamp:            []string{time.Now().UTC().Format(time.RFC3339Nano)},
			}, Data: body})
		})
		if err != nil {
			t.Fatalf("subscribe %s: %v", direct, err)
		}
		defer func() { _ = responder.Unsubscribe() }()
		if err := rig.admin.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush the responder's subscription: %v", err)
		}
		requireReadError(t, rig.dispatch)
	})

	kv := testnats.CreateKeyValueOn(t, rig.admin, &natsgo.KeyValueConfig{Bucket: native.ContextRecordsBucket})

	t.Run("(b) the bucket holds no served key: absent", func(t *testing.T) {
		requireServed(t, rig.dispatch, bus.ServedAbsent)
	})

	t.Run("(a) catch-up's marker: present", func(t *testing.T) {
		rig.clearServed(t)
		if _, err := kv.Create(listenerwire.CatchupServedKey, marker(t)); err != nil {
			t.Fatalf("store the marker: %v", err)
		}
		requireServed(t, rig.dispatch, bus.ServedPresent)
	})

	t.Run("(e) a grant without the direct get: an error", func(t *testing.T) {
		requireReadError(t, rig.lacking)
	})

	for _, marked := range []struct {
		name string
		mark func(string) error
	}{
		{"a delete marker", func(key string) error { return kv.Delete(key) }},
		{"a purge marker", func(key string) error { return kv.Purge(key) }},
	} {
		t.Run("(c) "+marked.name+": absent", func(t *testing.T) {
			rig.clearServed(t)
			if _, err := kv.Create(listenerwire.CatchupServedKey, marker(t)); err != nil {
				t.Fatalf("store the marker: %v", err)
			}
			if err := marked.mark(listenerwire.CatchupServedKey); err != nil {
				t.Fatalf("write %s: %v", marked.name, err)
			}
			requireServed(t, rig.dispatch, bus.ServedAbsent)
		})
	}

	const copied = "copied"
	if _, err := kv.Create(copied, marker(t)); err != nil {
		t.Fatalf("store the marker on %s: %v", copied, err)
	}
	for _, forged := range []struct {
		name  string
		forge func(t *testing.T)
	}{
		{"a JetStream API answer", func(t *testing.T) {
			testnats.ServerWritesKey(t, rig.admin, native.ContextRecordsBucket, listenerwire.CatchupServedKey, testnats.StreamInfo(servedStream), nil)
		}},
		{"a direct get's copy of another key holding the marker", func(t *testing.T) {
			testnats.ServerCopiesKey(t, rig.admin, native.ContextRecordsBucket, listenerwire.CatchupServedKey, native.ContextRecordsBucket, copied)
		}},
		{"that copy asked with no_hdr, stored with no header", func(t *testing.T) {
			request := `{"last_by_subj":` + strconv.Quote(testnats.KVSubject(native.ContextRecordsBucket, copied)) + `,"no_hdr":true}`
			testnats.ServerWritesKey(t, rig.admin, native.ContextRecordsBucket, listenerwire.CatchupServedKey, "$JS.API.DIRECT.GET."+servedStream, []byte(request))
		}},
		{"a status record", func(t *testing.T) {
			request, data := testnats.NoWaitPull(t, rig.admin, native.ContextRecordsBucket)
			testnats.ServerWritesKey(t, rig.admin, native.ContextRecordsBucket, listenerwire.CatchupServedKey, request, data)
		}},
	} {
		t.Run("(h) "+forged.name+": an error", func(t *testing.T) {
			rig.clearServed(t)
			forged.forge(t)
			requireReadError(t, rig.dispatch)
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
			_, err := kv.Put(listenerwire.CatchupServedKey, marker(t))
			return err
		}},
	} {
		t.Run("(i) a put of "+put.name+": an error", func(t *testing.T) {
			rig.clearServed(t)
			if err := put.store(); err != nil {
				t.Fatalf("store %s: %v", put.name, err)
			}
			requireReadError(t, rig.dispatch)
		})
	}
}
