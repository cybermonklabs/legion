//go:build testhooks

package main

import (
	"context"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestADurableReadKeepsTheInfoQueuedBeforeItsContextEnded(t *testing.T) {
	t.Parallel()
	for try := range 64 {
		want := &natsgo.ConsumerInfo{Name: "listener-queued-before-the-end"}
		at := time.Unix(1_700_000_000, int64(try))
		ctx, cancel := context.WithCancel(t.Context())
		waited := false
		ctx = context.WithValue(ctx, durableReadWaitHold{}, func(queued func() bool) {
			if waited {
				return
			}
			waited = true
			testwait.Until(t, "the read's consumer info to be queued", func() (bool, bool) {
				ready := queued()
				return ready, ready
			})
			cancel()
		})
		info, read, err := readDurableAgain(ctx, func(context.Context) (*natsgo.ConsumerInfo, time.Time, error) {
			return want, at, nil
		})
		cancel()
		if !waited {
			t.Fatalf("try %d: the read answered (%+v, %s, %v) without reaching its wait, so nothing was queued before its context ended", try, info, read, err)
		}
		if err != nil || info != want || !read.Equal(at) {
			t.Fatalf("try %d: the read whose consumer info was queued before its context ended answered (%+v, %s, %v), want that info and its time %s", try, info, read, err, at)
		}
	}
}
