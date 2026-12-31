package cistore_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cistore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	loopDebounce = 5 * time.Second
	loopTick     = time.Second
)

func ciBucket(t *testing.T, conn *natsgo.Conn) jetstream.KeyValue {
	t.Helper()
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	kv, err := js.KeyValue(testnats.Context(t), bus.CIStateBucket)
	if err != nil {
		t.Fatalf("bind the CI bucket: %v", err)
	}
	return kv
}

func awaitCachedAsStored(t *testing.T, store *cistore.Store, conn *natsgo.Conn, key string) {
	t.Helper()
	entry, err := ciBucket(t, conn).Get(testnats.Context(t), key)
	if err != nil {
		t.Fatalf("read the record of %s: %v", key, err)
	}
	var stored cistore.State
	if err := json.Unmarshal(entry.Value(), &stored); err != nil {
		t.Fatalf("decode the record of %s: %v", key, err)
	}
	snapshot := stored.Hash()
	testwait.Until(t, fmt.Sprintf("the cache to hold %s at generation %d, snapshot %s, last event %d", key, stored.Generation, snapshot, stored.LastEventAt), func() (string, bool) {
		for _, st := range store.List() {
			if cistore.Key(st.Owner, st.Repo, st.Number, st.SHA) == key {
				hash := st.Hash()
				return fmt.Sprintf("generation %d, snapshot %s, last event %d", st.Generation, hash, st.LastEventAt),
					st.Generation == stored.Generation && hash == snapshot && st.LastEventAt == stored.LastEventAt
			}
		}
		return "no record of " + key, false
	})
}

func sign(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}
