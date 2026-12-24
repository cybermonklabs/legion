package main

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The self-health monitor's tick opens a known-session store whose bucket was missing as soon as a
// read finds the bucket there (checkMonitoredBuckets, session.KnownSessions.BucketPresent). Here
// the store opens on a server without the bucket, with its retry on a clock the test holds
// (session.WithKnownSessionTimers), so no attempt of the store's own can open the bucket and only
// the tick can: the operator creates the bucket, the store stays unopened for a 2 s control
// window, and after the tick the test waits for the store to open it (testwait.Until). The retry
// ran on the production schedule before (a second, doubling to five minutes) with the bucket
// created 16 s in, between its fourth attempt and its fifth; a loaded runner moved those attempts,
// and an attempt that landed in the control window opened the bucket itself, which failed the
// control (CI job 152969977826: "the store opened the created bucket on its own 18s after its
// open").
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
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	// The fake clock is the store's own timer clock: nothing moves it, so the retry's first
	// attempt, armed a second out, never fires and the store keeps what its open found.
	retries := clocktest.New(time.Now())
	known, err := session.OpenKnownSessions(t.Context(), testnats.Connect(t, uri), session.WithKnownSessionReplicas(1),
		session.WithKnownSessionTimers(retries))
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	known, err := session.OpenKnownSessions(t.Context(), testnats.Connect(t, uri), session.WithKnownSessionReplicas(1))
=======
	known, err := session.OpenKnownSessions(t.Context(), testnats.Connect(t, uri))
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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
