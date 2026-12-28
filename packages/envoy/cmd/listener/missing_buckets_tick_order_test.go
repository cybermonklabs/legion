package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

type deleteAfterFirstRead struct {
	natsgo.JetStreamContext
	stream  string
	deleted func(error)
	once    sync.Once
}

func (d *deleteAfterFirstRead) StreamInfo(stream string, opts ...natsgo.JSOpt) (*natsgo.StreamInfo, error) {
	info, err := d.JetStreamContext.StreamInfo(stream, opts...)
	if stream == d.stream {
		d.once.Do(func() { d.deleted(err) })
	}
	return info, err
}

func TestABucketDeletedAfterATicksBucketReadIsReportedMissing(t *testing.T) {
	t.Parallel()
	cacheFailure := fmt.Errorf("the failing cache's own error: %w", natsgo.ErrStreamNotFound)
	for _, row := range []struct {
		name    string
		deleted string
		failing string
		durable error
		want    error
	}{
		{name: "alone", deleted: bus.RoleClaimBucket},
		{name: "with the durable gone", deleted: bus.RoleClaimBucket, durable: natsgo.ErrConsumerNotFound, want: natsgo.ErrConsumerNotFound},
		{name: "after a cache that fails with its bucket there", deleted: bus.RoleClaimBucket, failing: bus.InterestBucket, want: cacheFailure},
		{name: "before a cache that fails with its bucket there", deleted: bus.InterestBucket, failing: bus.RoleClaimBucket, want: cacheFailure},
	} {
		t.Run(row.name, func(t *testing.T) {
			client := setupTestNATS(t)
			registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1))
			if err != nil {
				t.Fatalf("open interest registry: %v", err)
			}
			t.Cleanup(registry.StopWatch)
			waitForRegistry(t, registry)
			js, err := client.Conn.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("open JetStream: %v", err)
			}
			var firstRead, deleteErr error
			reads := &deleteAfterFirstRead{JetStreamContext: js, stream: "KV_" + row.deleted, deleted: func(err error) {
				firstRead = err
				deleteErr = js.DeleteKeyValue(row.deleted)
			}}
			missing := &missingBuckets{}
			caches := listenerCaches(registry, nil, nil, missing)[:2]
			for i := range caches {
				if slices.Contains(caches[i].buckets, row.failing) {
					caches[i].cache = watchEnded{err: cacheFailure}
				}
			}
			durableReads := 0
			durable := func() error {
				durableReads++
				return row.durable
			}
			logs := &cmdtest.LockedBuffer{}

			err = probeSelfHealth(t.Context(), logging.NewWithWriter("test", logs), reads, []string{bus.InterestBucket, bus.RoleClaimBucket}, nil, missing, caches, nil, durable)
			if firstRead != nil || deleteErr != nil {
				t.Fatalf("the tick's first read of %s answered %v and its delete %v, want the bucket read there and then deleted", row.deleted, firstRead, deleteErr)
			}
			if names := missing.list(); !slices.Equal(names, []string{row.deleted}) {
				t.Fatalf("after the tick, missing = %v, want [%s] alone", names, row.deleted)
			}
			if !strings.Contains(logs.String(), missingBucketLine) {
				t.Fatalf("the tick never logged %q:\n%s", missingBucketLine, logs.String())
			}
			var missingErr *bucketsMissingError
			if row.want == nil {
				if !errors.As(err, &missingErr) || !slices.Equal(missingErr.buckets, []string{row.deleted}) {
					t.Fatalf("the tick answered %v, want bucketsMissingError naming [%s]", err, row.deleted)
				}
			} else if !errors.Is(err, row.want) || errors.As(err, &missingErr) {
				t.Fatalf("the tick that lost %s answered %v after %d durable reads, want %v", row.deleted, err, durableReads, row.want)
			}
			if row.durable != nil && durableReads != 1 {
				t.Fatalf("the tick read the durable %d times, want once", durableReads)
			}
			if rebuilds := isUnrecoverableSelfHealthFailure(err, client, caches); rebuilds != (row.want != nil) {
				t.Fatalf("the monitor would rebuild for %v: %v, want %v", err, rebuilds, row.want != nil)
			}
		})
	}
}
