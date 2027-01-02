package bustest

import (
	"context"
	"fmt"
	"slices"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// NativeStoreMaxBytes caps each store of ProvisionNative, since nats-server sets a store's whole byte limit
// aside on the disk.
const NativeStoreMaxBytes = 64 << 20

// ProvisionNative makes the stores of the sessions' native path on one server that has no log yet, with one
// copy each, on disk: those that topology declares, the log with its lanes for that path and fan-out's readers,
// and the bucket of moves between the two paths, which the read service reads and no table declares. As
// `envoy-infra topology apply` does, it leaves out the webhook repeat guard, which takes 25 GiB.
func ProvisionNative(ctx context.Context, conn *natsgo.Conn) error {
	stores := slices.DeleteFunc(topology.Declared(), func(store topology.Store) bool {
		return store.Name() == "KV_"+topology.WebhookHandledBucket
	})
	stores = append(stores, topology.Store{Bucket: &natsgo.KeyValueConfig{
		Bucket: native.TransfersBucket, History: 1, Storage: natsgo.FileStorage,
	}})
	for i := range stores {
		onOneServer(&stores[i])
	}
	if _, err := reconcile.Apply(ctx, conn, stores); err != nil {
		return fmt.Errorf("make the stores of the topology: %w", err)
	}
	js, err := conn.JetStream()
	if err != nil {
		return err
	}
	log := bus.StreamConfig()
	log.Subjects = append(log.Subjects, native.SessionListPrefix+"*", native.NoticePrefix+">", native.DeadLetterPrefix+"*.*", native.BrokerWakePrefix+">")
	log.DenyDelete, log.DenyPurge = true, true
	log.Replicas = 1
	log.Metadata = map[string]string{bus.StreamIDMetadataKey: id.New()}
	if _, err := js.AddStream(&log); err != nil {
		return fmt.Errorf("make %s, which must not stand yet: %w", log.Name, err)
	}
	if _, _, err := reconcile.ApplyReaders(ctx, conn, topology.FanoutLogReaders()); err != nil {
		return fmt.Errorf("make fan-out's readers of %s: %w", log.Name, err)
	}
	return nil
}

func onOneServer(store *topology.Store) {
	store.MaxBytesCap = NativeStoreMaxBytes
	switch {
	case store.Bucket != nil:
		store.Bucket.Replicas = 1
	case store.Object != nil:
		store.Object.Replicas = 1
	default:
		store.Stream.Replicas = 1
	}
	for i := range store.Consumers {
		config := &store.Consumers[i].Config
		config.Replicas, config.MemoryStorage = 1, false
	}
}
