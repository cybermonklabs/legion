package consumernames_test

import (
	"context"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/consumernames/consumernamestest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// Every store keeps the one contract (consumernamestest.StoreContract): the store in memory the
// protocol's rows run on, and KVStore over a real NATS bucket. (The Postgres store's run is
// consumernames/pgstore's row of this name.)
func TestEachStoreKeepsTheRecordContract(t *testing.T) {
	t.Run("memStore", func(t *testing.T) {
		consumernamestest.StoreContract(t, func(*testing.T) consumernamestest.Subject {
			store := consumernames.EmptyMemStore()
			return consumernamestest.Subject{
				Store:       store,
				Family:      consumernames.SessionFamily,
				SentinelKey: consumernames.SentinelKey,
				PutSentinel: func(_ *testing.T, data []byte) { store.PutSentinel(data) },
			}
		})
	})
	t.Run("KVStore", func(t *testing.T) {
		consumernamestest.StoreContract(t, kvSubject)
	})
}

// kvSubject is KVStore over a selection bucket of its own on the shared server, with no sentinel.
func kvSubject(t *testing.T) consumernamestest.Subject {
	ctx := context.Background()
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateKeyValue(ctx, consumernames.SessionBucketConfig(1)); err != nil {
		t.Fatalf("create %s: %v", consumernames.SessionBucket, err)
	}
	return consumernamestest.Subject{
		Store:       consumernames.NewKVStore(consumernames.ConnRequester{Conn: conn}),
		Family:      consumernames.SessionFamily,
		SentinelKey: consumernames.SentinelKey,
		PutSentinel: func(t *testing.T, data []byte) {
			if _, err := js.Publish(ctx, "$KV."+consumernames.SessionBucket+"."+consumernames.SentinelKey, data); err != nil {
				t.Fatal(err)
			}
		},
	}
}
