package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestABucketStaysMissingThroughAFailedReadUntilAReadFindsIt(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	conn := bustest.Connect(t, uri)
	if err := bustest.Provision(conn, 1); err != nil {
		t.Fatalf("provision: %v", err)
	}
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if err := js.DeleteKeyValue(bus.SessionBucket); err != nil {
		t.Fatalf("delete the session bucket: %v", err)
	}
	logs := &cmdtest.LockedBuffer{}
	logger := logging.NewWithWriter("test-machine", logs)
	missing := &missingBuckets{}
	buckets := listenerCopiedBuckets(false)

	checkCopiedBuckets(context.Background(), logger, js, buckets, missing)
	if got := missing.list(); !slices.Equal(got, []string{bus.SessionBucket}) {
		t.Fatalf("after a read with the session bucket deleted, missing = %v, want [%s]", got, bus.SessionBucket)
	}

	closed := bustest.Connect(t, uri)
	closedJS, err := closed.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	closed.Close()
	if reads := readBuckets(context.Background(), closedJS, buckets); len(reads.unread) != len(buckets) {
		t.Fatalf("control: through a closed connection %d of %d reads failed, want every one", len(reads.unread), len(buckets))
	}
	logs = &cmdtest.LockedBuffer{}
	checkCopiedBuckets(context.Background(), logging.NewWithWriter("test-machine", logs), closedJS, buckets, missing)
	if got := missing.list(); !slices.Equal(got, []string{bus.SessionBucket}) {
		t.Fatalf("after a read that failed, missing = %v, want [%s] still", got, bus.SessionBucket)
	}
	if !strings.Contains(logs.String(), missingBucketLine) || !strings.Contains(logs.String(), bus.SessionBucket) {
		t.Fatalf("the tick whose read failed did not log %q for %s:\n%s", missingBucketLine, bus.SessionBucket, logs.String())
	}

	config, _ := bus.CopiedBucketConfig(bus.SessionBucket, 1)
	if _, err := js.CreateKeyValue(&config); err != nil {
		t.Fatalf("create the session bucket again: %v", err)
	}
	logs = &cmdtest.LockedBuffer{}
	checkCopiedBuckets(context.Background(), logging.NewWithWriter("test-machine", logs), js, buckets, missing)
	if got := missing.list(); len(got) != 0 {
		t.Fatalf("after a read found the bucket, missing = %v, want none", got)
	}
	if strings.Contains(logs.String(), missingBucketLine) {
		t.Fatalf("the tick that found every bucket logged %q:\n%s", missingBucketLine, logs.String())
	}
}

func TestTheBucketReadsRunTogetherAndEndWithTheirContext(t *testing.T) {
	t.Parallel()
	conn := bustest.Connect(t, testnats.URL(t))
	asked := make(chan string, 64)
	if _, err := conn.Subscribe("stalled.>", func(msg *natsgo.Msg) { asked <- msg.Subject }); err != nil {
		t.Fatalf("subscribe the silent API: %v", err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	js, err := conn.JetStream(natsgo.APIPrefix("stalled"))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	buckets := listenerCopiedBuckets(true)
	missing := &missingBuckets{}
	missing.observe(bucketReads{missing: []string{bus.SessionBucket}})
	logs := &cmdtest.LockedBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		checkCopiedBuckets(ctx, logging.NewWithWriter("test-machine", logs), js, buckets, missing)
	}()

	var got []string
	window := time.After(bucketCheckTimeout / 2)
	for len(got) < len(buckets) {
		select {
		case subject := <-asked:
			got = append(got, subject)
		case <-window:
			cancel()
			t.Fatalf("within %s of the tick %d of %d bucket reads were asked (%v), want every one asked together", bucketCheckTimeout/2, len(got), len(buckets), got)
		}
	}
	for _, bucket := range buckets {
		if !slices.Contains(got, "stalled.STREAM.INFO.KV_"+bucket) {
			t.Fatalf("the tick asked %v, want a read of KV_%s among them", got, bucket)
		}
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the tick's reads were still running 2 s after their context was cancelled, want them ended with it")
	}
	if strings.Contains(logs.String(), `"level":"WARN"`) {
		t.Fatalf("a tick its stop cut logged a WARN:\n%s", logs.String())
	}
	if names := missing.list(); !slices.Equal(names, []string{bus.SessionBucket}) {
		t.Fatalf("after a tick its stop cut, missing = %v, want [%s] as it was", names, bus.SessionBucket)
	}
}

func TestABucketReadRefusedWhereAnotherSendCouldHaveDrawnTheRefusalIsReportedAsAFailedRead(t *testing.T) {
	t.Parallel()
	subject := "$JS.API.STREAM.INFO.KV_" + bus.SessionBucket
	for _, row := range []struct {
		name     string
		err      error
		reported bool
	}{
		{"a read refused where another send could have drawn the refusal", fmt.Errorf("%w: %w", fmt.Errorf("bus: %w to %q: %w: nats: permissions violation: Permissions Violation for Publish to %q",
			bus.ErrPublishUncertain, subject, bus.ErrPublishUnconfirmed, subject), context.DeadlineExceeded), true},
		{"control: a read the grant denies", fmt.Errorf("bus: %w to %q: %w", bus.ErrPublishDenied, subject, natsgo.ErrPermissionViolation), false},
	} {
		err := bucketReads{unread: map[string]error{bus.SessionBucket: row.err}}.err()
		if errors.Is(err, row.err) != row.reported || (err == nil) == row.reported {
			t.Errorf("%s: the reads of the buckets failed with %v, want the failure reported: %t", row.name, err, row.reported)
		}
	}
}
