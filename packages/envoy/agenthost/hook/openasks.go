package hook

import (
	"context"
	"errors"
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

// openAsksRead is session-hook's openAsksRead: the wait from CLAUDE_ENVOY_OPEN_ASKS_TIMEOUT_MS, then
// the detached reader for a device login, else ReadOpenAsks.
func openAsksRead(ctx context.Context, run *Run, dispatch dispatchsettings.Settings, session, cwd string) OpenAsksRead {
	return ReadOpenAsks(ctx, run, dispatch, session, 3*time.Second, "claude-envoy-hooks/1.0.0")
}

// ReadOpenAsks is readOpenAsks: one open-asks read within wait.
func ReadOpenAsks(ctx context.Context, run *Run, dispatch dispatchsettings.Settings, session string, wait time.Duration, userAgent string) OpenAsksRead {
	return OpenAsksRead{Reason: "the open-asks read is not ported yet"}
}

// FormatOpenAsksSummary is formatOpenAsksSummary(snapshot, linkBase, {asOf}). An error is one the
// Bun hook crashes with, such as the TypeError of an ask with no owner.
func FormatOpenAsksSummary(snapshot any, linkBase string, asOf *string) (string, error) {
	return "", errors.New("the open-asks summary is not ported yet")
}

// LinkBaseOf is linkBaseOf(url): the base that the summary's links start with.
func LinkBaseOf(url string) string { return url }
