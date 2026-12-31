//go:build testhooks

package testserver

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func (rig *RewriteRig) AgeHeartbeat(id string, age time.Duration) {
	rig.T.Helper()
	if _, err := rig.Database.Pool.Exec(context.Background(), `
		update ask_rewrites
		set heartbeat_at = now() - $2::interval, started_at = started_at - (heartbeat_at - (now() - $2::interval))
		where ask_id = $1::uuid`, id, core.IntervalOfForTest(age)); err != nil {
		rig.T.Fatalf("date ask %s's run back: %v", id, err)
	}
}

func (rig *RewriteRig) PressStopped(id string) string {
	rig.T.Helper()
	api.ServerDetachedForTest(rig.Served).Stop()
	if pressed := rig.Rewrite(id); !pressed.Started {
		rig.T.Fatalf("the press answered %+v, want a run started", pressed)
	}
	return rig.RunRow(id).Run
}
