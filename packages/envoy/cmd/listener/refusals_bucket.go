package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/logging"
)

// refusalsMaxAge is how long the refusals bucket (bus.RefusalsBucket) keeps a record past its last
// write, and how long a pod's own refusal ledger keeps one: the stream's duplicate window, so a
// record stands as long as a copy of its message can come again, and a frame refused at a pod's
// stop and taken by the session's next process hours later ends with its history.
const refusalsMaxAge = contracts.DeliveryDuplicateWindow

// errRefusalsRefused marks a pod whose NATS user may not use the refusals bucket: no retry opens
// it until the grant changes. It wraps the server's own violation.
var errRefusalsRefused = errors.New("NATS refused KV bucket " + bus.RefusalsBucket +
	": the listener's NATS user lacks the grant for KV bucket " + bus.RefusalsBucket + " (" + listenerGrant + ")")

// The lines the refusals bucket's open logs (refusalLedgerOn).
const (
	// refusalsOpenedLine is the INFO once the bucket is open.
	refusalsOpenedLine = "refusals bucket opened: the machine's pods share each refused message's history"
	// refusalsRefusedLine is the ERROR when the NATS grant refuses the bucket, with the bucket, the
	// grant it lacks and the server's text: the pod keeps its refusals in its own process.
	refusalsRefusedLine = "refusals bucket refused by the NATS grant; keeping refusals in process, and counting each event as unshared"
	// refusalsOpenFailedLine is the WARN at each other failed try, with the bucket, the wait before
	// the next try and the error.
	refusalsOpenFailedLine = "refusals bucket open failed; retrying"
)

// openRefusals opens the refusals bucket on conn, creating it at replicas with file storage,
// refusalsMaxAge and one value per key when it does not exist, and raising a bucket that keeps its
// keys for a shorter age to refusalsMaxAge, with wait as the JetStream wait of every request on the
// handle it returns, as openListenerState opens the listener state bucket on the same connection.
// A refusal under the connection's grant is errRefusalsRefused, read as openListenerState reads
// its own (bucketRefusal).
func openRefusals(ctx context.Context, conn *nats.Conn, replicas int, wait time.Duration) (bus.KeyValue, error) {
	ctx, cancel := context.WithTimeout(ctx, listenerStateOpenSends*wait)
	defer cancel()
	before := conn.LastError()
	js, err := conn.JetStream(nats.MaxWait(wait))
	if err != nil {
		return bus.KeyValue{}, fmt.Errorf("open %s KV bucket: %w", bus.RefusalsBucket, err)
	}
	kv, err := ensureAgedBucket(ctx, conn, js, bus.RefusalsBucket, replicas, refusalsMaxAge)
	if err == nil {
		return kv, nil
	}
	if _, violation := bucketRefusal([]string{bus.RefusalsBucket}, err, before, conn.LastError()); violation != nil {
		return bus.KeyValue{}, fmt.Errorf("%w: %w", errRefusalsRefused, violation)
	}
	return bus.KeyValue{}, fmt.Errorf("open %s KV bucket: %w", bus.RefusalsBucket, err)
}

// refusalLedgerOn is the refusal ledger of machineID's pod under its lease, opened on conn, the
// lease's connection: the machine's shared one over the refusals bucket (dedupe.KVRefusals), whose
// bucket keep then keeps (bus.Client.KeepBucket), or, when the NATS grant refuses the bucket, the
// pod's own (localRefusals), after one ERROR naming the bucket and the grant: the pod starts and
// emits all the same, and counts each event as unshared. An open the cluster's state answers is
// tried again after waitOutClusterState, and any other failure every startRetry, as the listener
// state bucket's open on the same connection is (openDeliveryLease); a ctx that ends first leaves
// the pod its own ledger.
func refusalLedgerOn(ctx context.Context, conn *nats.Conn, replicas int, machineID string, keep func(bucket string), logger *logging.Logger) dedupe.Refusals {
	clusterWait := clusterStateWait{next: durableBindPoll}
	bucket := slog.String("bucket", bus.RefusalsBucket)
	for {
		kv, err := openRefusals(ctx, conn, replicas, listenerStateRequestWait)
		switch {
		case err == nil:
			keep(bus.RefusalsBucket)
			logger.Info(refusalsOpenedLine, bucket)
			return dedupe.NewKVRefusals(kv, bus.ListenerDurable(machineID))
		case ctx.Err() != nil:
			return newLocalRefusals()
		case errors.Is(err, errRefusalsRefused):
			logger.Error(refusalsRefusedLine, bucket, slog.String("grant", listenerGrant), slog.String("error", err.Error()))
			return newLocalRefusals()
		}
		if code, ok := bus.ClusterStateAnswer(err); ok {
			waitOutClusterState(logger, &clusterWait, bucket, replicas, code, err)
			continue
		}
		logger.Warn(refusalsOpenFailedLine, bucket, slog.String("retry_in", startRetry.String()), slog.String("error", err.Error()))
		if waitUnlessDone(ctx, startRetry) != nil {
			return newLocalRefusals()
		}
	}
}

// newRefusalLedger makes the refusal ledger the session relays keep each refused message's history
// in (listenerDeliveryHandlerConfig.refusals): under the lease, the one refusalLedgerOn opens on the
// lease's connection, conn; for a listener with no lease, this process's own until it joins its
// machine's lease (joinDeliveryLease), which hands it the one refusalLedgerOn opens then.
func newRefusalLedger(ctx context.Context, deliveryLease *lease, conn *nats.Conn, replicas int, machineID string, keep func(bucket string), logger *logging.Logger) dedupe.Refusals {
	if deliveryLease == nil {
		return dedupe.NewJoiningRefusals(refusalsMaxAge)
	}
	return refusalLedgerOn(ctx, conn, replicas, machineID, keep, logger)
}

// localRefusals is the refusal ledger of a pod whose NATS user may not use the refusals bucket:
// this process's own records, kept for refusalsMaxAge. Every event an end emits through it is
// counted unshared (endMessage), since another pod of the machine may emit the same message's end.
type localRefusals struct{ *dedupe.MemoryRefusals }

func newLocalRefusals() localRefusals {
	return localRefusals{dedupe.NewMemoryRefusals(refusalsMaxAge, time.Now)}
}

// refusalLedgerUnshared reports whether ledger is a pod's own for want of the refusals bucket's
// grant (localRefusals), as it is or as the ledger a joining one joined.
func refusalLedgerUnshared(ledger dedupe.Refusals) bool {
	if joining, ok := ledger.(*dedupe.JoiningRefusals); ok {
		ledger = joining.Joined()
	}
	_, local := ledger.(localRefusals)
	return local
}
