package main

import (
	"context"
	"errors"
	"log/slog"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

const webhookCILaneMetric = "envoy_webhook_ci_lane_total"

// ciEventsStreamFailedLine is the line the CI events stream's start step logs at each try that
// NATS did not answer, at WARN, and at each try that failed for any reason the start rule names no
// line of its own for, at ERROR (ciEventsStreamStep).
const ciEventsStreamFailedLine = "CI events stream read or create failed; retrying"

// ciLaneRow is the topology table's row of the CI events stream, and false when the table
// declares none: the table is the listener's code, so main ends the start on it.
func ciLaneRow() (topology.Store, bool) {
	for _, store := range topology.Declared() {
		if store.Name() == topology.CIEventsStream {
			return store, true
		}
	}
	return topology.Store{}, false
}

// openCIEventsStream makes, or reads, through conn the CI events stream and the consumers row
// declares (ensureCIEventsStream), by the start rule, and returns once a try has. No failure ends
// the start (ciEventsStreamStep): every pod of the machine connects as one NATS user, so a grant
// that refuses the read, a cluster with no leader for the stream and an answer the hub gives to the
// request itself would meet each pod alike, and an exit would only send each into a crash loop.
// Each request of a try is bounded by conn's own wait (bus.APIRequester), and ctx is the start's.
func openCIEventsStream(ctx context.Context, conn reconcile.Requester, row topology.Store, logger *logging.Logger) {
	runStartStep(ciEventsStreamStep(logger, row.Config().Replicas), func() (struct{}, error) {
		return struct{}{}, ensureCIEventsStream(ctx, conn, row, logger)
	})
}

// ciEventsStreamStep is openCIEventsStream's step: the stream at the declared copies of its row, a
// grant's refusal of its read or create, which the client's requester returns at once as
// bus.ErrPublishDenied naming the subject, and an answer from the cluster's state, which comes as
// the topology package's (ciLaneClusterState). Every other failure is tried again with
// ciEventsStreamFailedLine, so no failure ends it.
func ciEventsStreamStep(logger *logging.Logger, declared int) startStep {
	stream := slog.String("stream", topology.CIEventsStream)
	failed := startLine{msg: ciEventsStreamFailedLine, attrs: []slog.Attr{stream}}
	return startStep{
		logger:       logger,
		what:         []slog.Attr{stream},
		clusterState: ciLaneClusterState,
		copies:       slog.Int("declared_replicas", declared),
		grantRefusal: func(err error) (error, []slog.Attr) {
			if !errors.Is(err, bus.ErrPublishDenied) {
				return nil, nil
			}
			return err, []slog.Attr{stream, slog.String("grant", webhookListenerGrant)}
		},
		grantLine:   ciEventsStreamRefusedLine,
		unreachable: failed,
		other:       failed,
	}
}

// ciLaneClusterState reads, in a failure of ensureCIEventsStream, an answer the hub gives from its
// cluster's state by the codes bus.ClusterStateAnswer reads: the topology package returns the
// hub's answer as its own reconcile.APIError, which carries nats-server's codes as they are.
func ciLaneClusterState(err error) (code int, ok bool) {
	var answer *reconcile.APIError
	if !errors.As(err, &answer) {
		return 0, false
	}
	return bus.ClusterStateAnswer(&nats.APIError{Code: answer.Code, ErrorCode: nats.ErrorCode(answer.ErrCode), Description: answer.Description})
}

// ensureCIEventsStream is one try of openCIEventsStream: it makes, through conn, the CI events
// stream and each consumer row declares, where the hub lacks them, exactly as row declares them,
// and uses those the hub holds as they are. Until the provisioning Job applies the topology table,
// the webhook listener is the program that makes the CI lane's stream, and an update could undo
// what an operator or that Job set. It logs each store it made, and, once a try succeeds, each way
// one the hub holds differs from its row; a failed try's differences are found again by the next.
func ensureCIEventsStream(ctx context.Context, conn reconcile.Requester, row topology.Store, logger *logging.Logger) error {
	changes, differences, err := reconcile.CreateOnly(ctx, conn, row)
	stream := slog.String("stream", topology.CIEventsStream)
	for _, change := range changes {
		logger.Info("github ci lane: "+change.String()+" as its topology row declares it", stream)
	}
	if err != nil {
		return err
	}
	for _, difference := range differences {
		logger.Warn("github ci lane: "+difference.String()+"; the listener uses it as the hub holds it", stream)
	}
	return nil
}
