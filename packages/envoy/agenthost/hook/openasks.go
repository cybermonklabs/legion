package hook

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/agenthost/dispatchsettings"
)

// OpenAsksRead is one read of the session's open asks: the snapshot and its cut, or the Reason the
// read failed.
type OpenAsksRead struct {
	Snapshot any
	AsOf     *string
	Reason   string
}

func openAsksRead(ctx context.Context, run *Run, dispatch dispatchsettings.Settings, session, cwd string) OpenAsksRead {
	return ReadOpenAsks(ctx, run, dispatch, session, 3*time.Second, "claude-envoy-hooks/1.0.0")
}

// ReadOpenAsks is readOpenAsks: one open-asks read within wait.
func ReadOpenAsks(ctx context.Context, run *Run, dispatch dispatchsettings.Settings, session string, wait time.Duration, userAgent string) OpenAsksRead {
	return OpenAsksRead{Reason: "the open-asks read is not ported yet"}
}
