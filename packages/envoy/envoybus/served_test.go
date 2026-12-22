//go:build unix

package envoybus_test

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

// Dispatch reads catch-up's served key through envoybus under exactly its own grant, with the
// 2-second deadline its read takes: a bucket that holds no served key answers absent, catch-up's
// marker answers served, and a put whose body is not the marker's form, or that carries no
// expectation, is an error, never served.
func TestDispatchReadsServedOnlyForCatchupsMarker(t *testing.T) {
	t.Parallel()
	grant := natsgrant.Dispatch("example-dispatch")
	seed, public := testnats.User(t)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}})
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the administrator's JetStream: %v", err)
	}
	kv := testnats.CreateKeyValueOn(t, admin, &nats.KeyValueConfig{Bucket: native.ContextRecordsBucket})
	reader, err := envoybus.ConnectCatchupServed(t.Name(), []string{server.URL()}, testnats.SeedOnly(seed))
	if err != nil {
		t.Fatalf("connect Dispatch's served reader: %v", err)
	}
	t.Cleanup(func() {
		if err := reader.Close(); err != nil {
			t.Errorf("close Dispatch's served reader: %v", err)
		}
	})
	read := func(t *testing.T) (envoybus.CatchupServed, error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		return reader.Read(ctx)
	}
	clearServed := func(t *testing.T) {
		t.Helper()
		subject := testnats.KVSubject(native.ContextRecordsBucket, listenerwire.CatchupServedKey)
		if err := js.PurgeStream("KV_"+native.ContextRecordsBucket, &nats.StreamPurgeRequest{Subject: subject}); err != nil {
			t.Fatalf("purge %s: %v", subject, err)
		}
	}
	marker, err := listenerwire.EncodeCatchupServedMarker(listenerwire.CatchupServedMarker{ServedAt: time.Now().UTC()})
	if err != nil {
		t.Fatalf("encode the served marker: %v", err)
	}

	t.Run("(b) no served key: absent", func(t *testing.T) {
		if served, err := read(t); err != nil || served != envoybus.CatchupServedAbsent {
			t.Fatalf("the read answered %v, %v; want absent", served, err)
		}
	})

	t.Run("(a) catch-up's marker: served", func(t *testing.T) {
		clearServed(t)
		if _, err := kv.Create(listenerwire.CatchupServedKey, marker); err != nil {
			t.Fatalf("store the marker: %v", err)
		}
		if served, err := read(t); err != nil || served != envoybus.CatchupServedPresent {
			t.Fatalf("the read answered %v, %v; want served", served, err)
		}
	})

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
			_, err := kv.Put(listenerwire.CatchupServedKey, marker)
			return err
		}},
	} {
		t.Run("(i) a put of "+put.name+": an error", func(t *testing.T) {
			clearServed(t)
			if err := put.store(); err != nil {
				t.Fatalf("store %s: %v", put.name, err)
			}
			if served, err := read(t); err == nil {
				t.Fatalf("the read answered %v, want an error", served)
			}
		})
	}
}
