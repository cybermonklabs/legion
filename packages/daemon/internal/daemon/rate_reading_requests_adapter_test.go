package daemon

import (
	"context"
	"log/slog"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/config"
)

// startDaemonRateReadingsForRequests starts the readings from replies as openWorkflow does: the boot
// listing, then the readings the daemon's own calls write.
func startDaemonRateReadingsForRequests(ctx context.Context, apps config.GitHubApps, githubAPI string, log *slog.Logger) *appauth.Manager {
	tokens, reader := countingRateReader(apps, githubAPI, "ACME", nil, log)
	go reader.start(ctx)
	return tokens
}
