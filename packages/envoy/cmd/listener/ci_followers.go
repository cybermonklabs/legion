package main

import (
	"context"
	"log/slog"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/store"
)

func ciFollowed(registry *store.Registry, lists *store.ListFollowers, renames ghrename.Renames) func(context.Context, string) (bool, error) {
	return func(ctx context.Context, subject string) (bool, error) {
		former := renames.FormerTopic(subject)
		followed, err := registry.CaughtUpInterest(ctx, subject, former)
		if followed || err != nil || lists == nil {
			return followed, err
		}
		return lists.Follows(ctx, subject, former), nil
	}
}

func openListFollowers(ctx context.Context, client *bus.Client, githubWebhook, besideDispatch bool, logger *slog.Logger) *store.ListFollowers {
	if githubWebhook && besideDispatch {
		logger.Info("the NATS user may not read the session lists of the log, so this listener takes who follows GitHub's events from the interest bucket alone",
			slog.String("setting", bus.NoSessionConsumerGrantEnvVar))
	}
	if !githubWebhook || besideDispatch {
		return nil
	}
	return store.OpenListFollowers(ctx, client, clock.Real(), logger)
}
