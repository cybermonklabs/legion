package main

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
)

// sessionBucketAges holds, for each test that names a session bucket age (withSessionBucketAge),
// that age, which the test's next open of a session registry sets on the bucket first
// (openSessionRegistry). No program changes the bucket's age, and a registry expires its rows by
// the age the bucket carries, so a test whose rows expire at an age of their own sets it on the
// bucket, as the provisioning step with that session age would have made it.
var sessionBucketAges sync.Map

// withSessionBucketAge is session.WithSessionTTL(age), recorded for t, so the registry t opens
// next, through whichever rig opens it, runs on a session bucket set to age (openSessionRegistry).
func withSessionBucketAge(t testing.TB, age time.Duration) session.SessionRegistryOption {
	if _, loaded := sessionBucketAges.Swap(t, age); !loaded {
		t.Cleanup(func() { sessionBucketAges.Delete(t) })
	}
	return session.WithSessionTTL(age)
}

// openSessionRegistry is session.OpenSessionRegistry on conn with options, on a session bucket
// first set to the age t named (withSessionBucketAge), when it named one: the test's own update of
// the bucket's stream (testnats.UpdateStream), with the duplicate window no longer than the age, as
// a bucket made with that age carries it. A bucket the server does not hold is left to the open,
// which reports it.
func openSessionRegistry(t testing.TB, ctx context.Context, conn *natsgo.Conn, options ...session.SessionRegistryOption) (*session.SessionRegistry, error) {
	t.Helper()
	if named, ok := sessionBucketAges.Load(t); ok {
		age := named.(time.Duration)
		js, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			return nil, err
		}
		info, err := js.StreamInfo("KV_" + bus.SessionBucket)
		switch {
		case errors.Is(err, natsgo.ErrStreamNotFound):
		case err != nil:
			return nil, err
		case info.Config.MaxAge != age:
			aged := info.Config
			aged.MaxAge = age
			if age > 0 {
				aged.Duplicates = min(aged.Duplicates, age)
			}
			testnats.UpdateStream(t, js, aged)
		}
	}
	return session.OpenSessionRegistry(ctx, conn, options...)
}
