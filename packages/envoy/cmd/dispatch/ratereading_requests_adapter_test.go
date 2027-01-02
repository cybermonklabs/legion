package main

import (
	"context"
	"log/slog"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

// startRateReadingsForRequests starts the readings from replies as startGitHubLoops does: the rate
// scopes hear each installation the counter is told of, then the boot listing, then the readings
// the process's own calls write.
func startRateReadingsForRequests(ctx context.Context, client *githubapp.Client, counter *githubrate.Counter, log *slog.Logger) {
	scopes := newGitHubRateScopes(4242, 5151)
	counter.OnInstallation(scopes.see)
	go startGitHubReplyReadings(ctx, client, counter, log, scopes)
}
