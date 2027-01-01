package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
	"github.com/nats-io/nats.go"
)

const listenerStateRequestWait = 2 * time.Second

const listenerStateOpenSends = 3

var errListenerStateRefused = errors.New("NATS refused KV bucket " + bus.ListenerStateBucket +
	": the listener's NATS user lacks the grant for KV bucket " + bus.ListenerStateBucket +
	" (" + listenerGrant + ")")

func openListenerState(ctx context.Context, conn *nats.Conn, replicas int, wait time.Duration) (bus.KeyValue, error) {
	ctx, cancel := context.WithTimeout(ctx, listenerStateOpenSends*wait)
	defer cancel()
	before := conn.LastError()
	js, err := conn.JetStream(nats.MaxWait(wait))
	if err != nil {
		return bus.KeyValue{}, fmt.Errorf("open %s KV bucket: %w", bus.ListenerStateBucket, err)
	}
	kv, err := ensureAgedBucket(ctx, conn, js, bus.ListenerStateBucket, replicas, topology.ListenerStateMaxAge)
	if err == nil {
		return kv, nil
	}
	if violation := listenerStateRefusal(err, before, conn.LastError()); violation != nil {
		return bus.KeyValue{}, fmt.Errorf("%w: %w", errListenerStateRefused, violation)
	}
	return bus.KeyValue{}, fmt.Errorf("open %s KV bucket: %w", bus.ListenerStateBucket, err)
}

func ensureAgedBucket(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, bucket string, replicas int, age time.Duration) (bus.KeyValue, error) {
	kv, err := bus.EnsureKeyValue(ctx, conn, js, &nats.KeyValueConfig{
		Bucket:   bucket,
		History:  1,
		TTL:      age,
		Storage:  nats.FileStorage,
		Replicas: replicas,
	})
	if err == nil {
		err = bus.RaiseMaxAge(ctx, conn, js, bucket, age)
	}
	return kv, err
}

func listenerStateRefusal(err, before, after error) error {
	_, violation := bucketRefusal([]string{bus.ListenerStateBucket}, err, before, after)
	return violation
}
