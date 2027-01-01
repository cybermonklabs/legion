//go:build testhooks

package main

import (
	"encoding/json"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type unfencedSessionRead struct{ natsgo.KeyValue }

func (k unfencedSessionRead) Get(key string) (natsgo.KeyValueEntry, error) {
	entry, err := k.KeyValue.Get(key)
	if err != nil {
		return nil, err
	}
	return unfencedSessionEntry{entry}, nil
}

type unfencedSessionEntry struct{ natsgo.KeyValueEntry }

func (unfencedSessionEntry) Revision() uint64 { return 0 }

func TestAHolderWithACachedRegistrationAndNoRevisionIsStillHidden(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	conn := rig.harness.client.Connection()
	sessions, err := session.OpenSessionRegistry(testwait.Context(t), conn, session.WithSessionBucketWrap(func(kv bus.KeyValue) bus.KeyValue {
		return bus.NewKeyValue(unfencedSessionRead{kv.Legacy()}, kv.WatchHandle(), kv.Streams())
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer sessions.StopWatch()
	if err := sessions.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	sessions.StopWatch()
	bucket, err := rig.harness.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	const holder = "ses_cached_without_revision"
	stamp := time.Now().UnixMilli()
	entry := session.SessionEntry{SessionID: holder, MachineID: "test-machine", Projects: []string{"PRIV"},
		BrokerToken: true, UpdatedAt: stamp, CredentialAt: stamp}
	value, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bucket.Put(holder, value); err != nil {
		t.Fatal(err)
	}
	if _, err := sessions.Refresh(testwait.Context(t), holder); err != nil {
		t.Fatal(err)
	}
	if cached, revision, err := sessions.GetRevision(holder); err != nil || revision != 0 || cached.MachineID == "" {
		t.Fatalf("control: the cached registration = %+v at %d (%v), want a valid entry at revision 0", cached, revision, err)
	}
	read := session.SessionEntry{MachineID: "test-machine", UpdatedAt: stamp, CredentialAt: stamp}
	for _, row := range []struct {
		named  []string
		hidden bool
	}{{[]string{"INFRA"}, true}, {[]string{"INFRA", "PRIV"}, false}} {
		hold := &privateHold{allowed: row.named, source: listedCopy("PRIV")}
		if hidden, err := hold.hidesHolder(sessions, rig.deps.known, holder, read); err != nil || hidden != row.hidden {
			t.Errorf("a caller naming %v sees hidden %t (%v), want %t", row.named, hidden, err, row.hidden)
		}
	}
}
