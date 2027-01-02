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
