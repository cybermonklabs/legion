package hooks

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/agenthost/hooks/dispatchhttp"
	"github.com/sjawhar/envoy/agenthost/hooks/dispatchsettings"
)

// OpenAsksRead is one read of the session's open asks: the snapshot and its cut, or the Reason the
// read failed.
type OpenAsksRead struct {
	Snapshot any
	AsOf     *string
	Reason   string
}

const (
	openAsksTimeoutMs       = 3000
	openAsksTimeoutVariable = "CLAUDE_ENVOY_OPEN_ASKS_TIMEOUT_MS"
	claudeHooksUserAgent    = "claude-envoy-hooks/1.0.0"
)

func openAsksRead(ctx context.Context, run *Invocation, dispatch dispatchsettings.Settings, session, cwd string) OpenAsksRead {
	if dispatch.Broker != nil && dispatch.Broker.DeviceLogin {
		return openAsksFromReader(ctx, run, dispatch.URL, session, cwd)
	}
	wait := time.Duration(run.ShorterInterval(openAsksTimeoutVariable, openAsksTimeoutMs)) * time.Millisecond
	return ReadOpenAsks(ctx, run, dispatch, session, wait, claudeHooksUserAgent)
}

func openAsksFromReader(ctx context.Context, run *Invocation, dispatchURL, session, cwd string) OpenAsksRead {
	since := time.Now()
	wait := time.Duration(run.ShorterInterval(openAsksTimeoutVariable, openAsksTimeoutMs)) * time.Millisecond
	outcome, reason := AwaitReader(ctx, run, ReaderRequest{
		Session:     session,
		Cwd:         cwd,
		DispatchURL: dispatchURL,
		What:        DeviceLoginRead,
		DeviceLogin: true,
		By:          run.SinceStart() + wait,
		Since:       since,
		OpenAsks:    true,
	})
	if outcome == nil {
		return OpenAsksRead{Reason: reason}
	}
	read := outcome.OpenAsks
	if read == nil {
		return OpenAsksRead{Reason: "the process that reads with this machine's device login read no open asks"}
	}
	if read.Failure != nil {
		return OpenAsksRead{Reason: *read.Failure}
	}
	return OpenAsksRead{Snapshot: read.Snapshot, AsOf: read.AsOf}
}

// ReadOpenAsks is readOpenAsks: one open-asks read within wait.
func ReadOpenAsks(ctx context.Context, run *Invocation, dispatch dispatchsettings.Settings, session string, wait time.Duration, userAgent string) OpenAsksRead {
	client := dispatchhttp.New(dispatch.URL, dispatch.Credential, dispatchhttp.Options{
		Deadline:     wait,
		UserAgent:    userAgent,
		RetryNoRoute: true,
		Held:         &run.Held,
	})
	answer, err := client.OpenAsks(ctx, session)
	if err != nil {
		return OpenAsksRead{Reason: run.Held.MessageFor(err)}
	}
	return OpenAsksRead{Snapshot: answer.Value, AsOf: answer.AsOf}
}
