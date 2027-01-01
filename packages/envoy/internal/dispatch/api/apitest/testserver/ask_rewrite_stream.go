//go:build testhooks

package testserver

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func (rig *RewriteRig) AgeHeartbeat(id string, age time.Duration) {
	rig.T.Helper()
	if tag, err := rig.Database.Pool.Exec(context.Background(), `
		update ask_rewrites
		set heartbeat_at = now() - $2::interval, started_at = started_at - (heartbeat_at - (now() - $2::interval))
		where ask_id = $1::uuid and heartbeat_at is not null`, id, conversationkit.IntervalOfForTest(age)); err != nil || tag.RowsAffected() != 1 {
		rig.T.Fatalf("date ask %s's run back with its recorded heartbeat: updated %d rows, %v", id, tag.RowsAffected(), err)
	}
}

func (rig *RewriteRig) PressStopped(id string) string {
	rig.T.Helper()
	rig.EndLifetime()
	if pressed := rig.Rewrite(id); !pressed.Started {
		rig.T.Fatalf("the press answered %+v, want a run started", pressed)
	}
	testwait.Returns(rig.T, "the run the press started after the process's lifetime ended to end", api.ServerDetachedForTest(rig.Served).Wait)
	return rig.RunRow(id).Run
}
