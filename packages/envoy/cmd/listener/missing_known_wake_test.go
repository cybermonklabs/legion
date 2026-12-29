package main

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestTheMonitorOpensAKnownSessionStoreWhoseBucketCameBack(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	bustest.ProvisionURL(t, uri, 1)
	operator := testnats.Connect(t, uri)
	js, err := operator.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if err := js.DeleteKeyValue(bus.KnownSessionBucket); err != nil {
		t.Fatalf("delete the known-session bucket: %v", err)
	}
	retries := clocktest.New(time.Now())
	known, err := session.OpenKnownSessions(t.Context(), testnats.Connect(t, uri), session.WithKnownSessionReplicas(1),
		session.WithKnownSessionTimers(retries))
	if err != nil {
		t.Fatalf("open the known-session store: %v", err)
	}
	t.Cleanup(known.StopWatch)
	opened := time.Now()
	if known.Opened() || known.Unreadable() {
		t.Fatalf("control: the store did not find its bucket missing (opened %t, unreadable %t)", known.Opened(), known.Unreadable())
	}

	retries.AwaitArmedAt(t, "the store's first retry of its missing bucket", retries.Now().Add(time.Second))
	config, _ := bus.CopiedBucketConfig(bus.KnownSessionBucket, 1)
	if _, err := js.CreateKeyValue(&config); err != nil {
		t.Fatalf("create the bucket, as `envoy-infra buckets` would: %v", err)
	}
	if testwait.Holds(2*time.Second, 50*time.Millisecond, known.Opened) {
		t.Fatalf("control: the store opened the created bucket on its own %s after its open, so this test says nothing about the tick", time.Since(opened).Round(time.Second))
	}

	missing := &missingBuckets{}
	checkMonitoredBuckets(context.Background(), logging.NewWithWriter("test-machine", &cmdtest.LockedBuffer{}), js, listenerCopiedBuckets(false), known, missing)
	testwait.Until(t, "the store to open its bucket after a tick that read it there", func() (bool, bool) {
		opened := known.Opened()
		return opened, opened
	})
	if names := missing.list(); len(names) != 0 {
		t.Fatalf("missing = %v after a tick with every bucket there, want none", names)
	}
}
