//go:build testhooks || envoy_observation_test

package main

import (
	"context"

	"github.com/sjawhar/envoy/internal/bus"
)

func withRunOrigin(ctx context.Context, record *relayRecord, run *relayRun) context.Context {
	origin := bus.PullOrigin{SessionID: run.sessionID, RelayID: record.id, RunID: run.id}
	if record.gain != nil {
		origin.BindID = record.gain.bindID
	}
	return bus.WithPullOrigin(ctx, origin)
}

type checkWaitDeleteHold struct{}

func beforeCheckWaitDelete(ctx context.Context) {
	if hold, ok := ctx.Value(checkWaitDeleteHold{}).(func()); ok {
		hold()
	}
}

type durableReadWaitHold struct{}

func beforeDurableReadWait(ctx context.Context, queued func() bool) {
	if hold, ok := ctx.Value(durableReadWaitHold{}).(func(func() bool)); ok {
		hold(queued)
	}
}
