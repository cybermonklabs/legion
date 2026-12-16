package main

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

// webhookCILaneMetric counts each workflow_job delivery the GitHub route took with the CI lane on,
// by its action and its result: stored, duplicate, marker, skipped, refused or failed.
const webhookCILaneMetric = "envoy_webhook_ci_lane_total"

// ciLaneStartWait bounds the start's reads and creates of the CI events stream and the consumers
// its row declares (ensureCIEventsStream).
const ciLaneStartWait = 30 * time.Second

// ensureCIEventsStream makes, through client, the CI events stream and each consumer its topology
// row declares, where the hub lacks them, exactly as the row declares them, and uses those the hub
// holds as they are, logging each way one differs from its row: until the provisioning Job applies
// the topology table, the webhook listener is the program that makes the CI lane's stream, and an
// update could undo what an operator or that Job set. It returns the error of a read or a create
// the hub refused, which names it, and the start ends on it.
func ensureCIEventsStream(ctx context.Context, client *bus.Client, logger *logging.Logger) error {
	var row topology.Store
	for _, store := range topology.Declared() {
		if store.Name() == bus.CIEventsStream {
			row = store
		}
	}
	if row.Stream == nil {
		return fmt.Errorf("the topology table declares no %s", bus.CIEventsStream)
	}
	ctx, cancel := context.WithTimeout(ctx, ciLaneStartWait)
	defer cancel()
	changes, differences, err := reconcile.CreateOnly(ctx, client.APIRequester(), row)
	for _, change := range changes {
		logger.Info("github ci lane: "+change.String()+" as its topology row declares it", slog.String("stream", bus.CIEventsStream))
	}
	for _, difference := range differences {
		logger.Warn("github ci lane: "+difference.String()+"; the listener uses it as the hub holds it", slog.String("stream", bus.CIEventsStream))
	}
	return err
}
