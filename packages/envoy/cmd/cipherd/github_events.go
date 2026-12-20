package main

import (
	"context"
	"log/slog"
	"os"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/githubevents"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/natscred"
)

// gitHubEventReaderMessage is the message of the one line the broker writes at its start of its
// GitHub event reader: state on or off, and the limit it read (BROKER_GITHUB_FRESH_LIMIT).
const gitHubEventReaderMessage = "broker: the GitHub event reader"

// startGitHubEventReader starts the broker's GitHub event reader (internal/cipher/githubevents)
// where cfg names the broker's own NATS token (BROKER_CIPHER_NATS_TOKEN_FILE), on the hub the NATS
// auth service answers (BROKER_NATS_URLS, which config.Load requires beside the token file), as
// cipher/<pod>, until ctx ends; and logs its state. Without the token file it starts none, which is
// cipherd's state until the broker cutover gives it a cipher entry, and the line says why.
func startGitHubEventReader(ctx context.Context, cfg config.Config, registry *metrics.Registry) error {
	settings := cfg.GitHubEvents
	if settings.TokenFile == "" {
		slog.Info(gitHubEventReaderMessage, "state", "off", "limit", settings.FreshLimit,
			"detail", "BROKER_CIPHER_NATS_TOKEN_FILE is unset, so the broker reads no GitHub event and keeps no answer fresh")
		return nil
	}
	credential, keeper := natscred.Service(natscred.ServiceFile(settings.TokenFile, "BROKER_CIPHER_NATS_TOKEN_FILE"))
	// A pod's host name is its name, which names the connection in the hub's census of connections.
	host, _ := os.Hostname()
	if _, err := githubevents.Start(ctx, githubevents.Settings{
		URLs: cfg.NATS.URLs, Credential: credential, Keeper: keeper, Name: "cipher/" + host,
		Limit: settings.FreshLimit, Clock: clock.Real(), Metrics: registry, Log: slog.Default(),
	}); err != nil {
		return err
	}
	slog.Info(gitHubEventReaderMessage, "state", "on", "limit", settings.FreshLimit, "servers", len(cfg.NATS.URLs))
	return nil
}
