package main

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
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
	client := setupTestNATS(t)
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open interest registry: %v", err)
	}
	waitForRegistry(t, registry)
	js, err := client.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	var firstRead, deleteErr error
	reads := &deleteAfterFirstRead{JetStreamContext: js, stream: "KV_" + bus.RoleClaimBucket, deleted: func(err error) {
		firstRead = err
		deleteErr = js.DeleteKeyValue(bus.RoleClaimBucket)
	}}
	missing := &missingBuckets{}
	caches := listenerCaches(registry, nil, nil, missing)[:2]
	logs := &cmdtest.LockedBuffer{}

	err = probeSelfHealth(t.Context(), logging.NewWithWriter("test", logs), reads, []string{bus.InterestBucket, bus.RoleClaimBucket}, nil, missing, caches, nil, nil)
	if firstRead != nil || deleteErr != nil {
		t.Fatalf("the tick's first read of the role bucket answered %v and its delete %v, want the bucket read there and then deleted", firstRead, deleteErr)
	}
	var missingErr *bucketsMissingError
	if !errors.As(err, &missingErr) || !slices.Equal(missingErr.buckets, []string{bus.RoleClaimBucket}) {
		t.Fatalf("the tick answered %v, want bucketsMissingError naming [%s]", err, bus.RoleClaimBucket)
	}
	if isUnrecoverableSelfHealthFailure(err, client, caches) {
		t.Fatalf("the monitor would rebuild over the missing role bucket: %v", err)
	}
	if !strings.Contains(logs.String(), missingBucketLine) {
		t.Fatalf("the tick never logged %q:\n%s", missingBucketLine, logs.String())
	}
}
