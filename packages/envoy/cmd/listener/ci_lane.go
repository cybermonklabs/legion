package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

const webhookCILaneMetric = "envoy_webhook_ci_lane_total"

// ciLaneStartPause is the pause between two attempts of untilAnswered: an error answer comes back
// at once, and a stream's election takes seconds.
const ciLaneStartPause = time.Second

// ciLaneRaiseAttempt bounds each attempt of raiseCIByteLimit within the start's hang guard, so an
// update the hub never answers is followed by a fresh read, which finds the limit raised where the
// hub applied it. nats-server can answer an update from the stream's leader after an election whose
// first vote was lost, up to 9 seconds past internal/topology's 5-second read bound
// (requestTimeout), and sends no answer at all when its proposal fails.
const ciLaneRaiseAttempt = 15 * time.Second

// ensureCIEventsStream makes, through conn, the CI events stream and each consumer its topology
// row declares, where the hub lacks them, exactly as the row declares them, and uses those the hub
// holds as they are but for a held stream's byte limit below its row's, which it raises: until the
// provisioning Job applies the topology table, the webhook listener is the program that makes the
// CI lane's stream and raises its byte limit when the row's grows, and any other update could undo
// what an operator or that Job set. It logs each way the hub differs from the row (ensureCIStream).
func ensureCIEventsStream(ctx context.Context, conn reconcile.Requester, guard time.Duration, logger *logging.Logger) error {
	for _, store := range topology.Declared() {
		if store.Name() == topology.CIEventsStream {
			return ensureCIStream(ctx, conn, store, guard, logger)
		}
	}
	return fmt.Errorf("the topology table declares no %s", topology.CIEventsStream)
}

// ensureCIStream is ensureCIEventsStream for the row row. It makes what the hub lacks
// (internal/topology.CreateOnly), then raises a held stream's byte limit to the row's where the hub
// holds a lower one (raiseCIByteLimit), and logs each other way the stream or a consumer differs
// from its row, which it leaves as the hub holds it.
//
// A failure of CreateOnly that is no refusal (ciLaneStartRefused) is tried again until guard, the
// hang guard the bucket opens take too: the hub answers so while the stream has no leader, as
// during a hub server's restart or the stream's election, and a start that ended on it would stop
// every webhook and session the listener serves. A refused or failed raise never ends the start.
func ensureCIStream(ctx context.Context, conn reconcile.Requester, row topology.Store, guard time.Duration, logger *logging.Logger) error {
	ctx, cancel := context.WithTimeout(ctx, guard)
	defer cancel()
	stream := slog.String("stream", row.Name())
	var differences []reconcile.Difference
	attempt, err := untilAnswered(ctx, func() error {
		var changes []reconcile.Change
		var err error
		changes, differences, err = reconcile.CreateOnly(ctx, conn, row)
		for _, change := range changes {
			logger.Info("github ci lane: "+change.String()+" as its topology row declares it", stream)
		}
		return err
	}, func(attempt int, err error) {
		logger.Warn("github ci lane: the read or create of the stream failed; it is tried again until the start's hang guard",
			stream, slog.Int("attempt", attempt), slog.Duration("hang_guard", guard), slog.String("error", err.Error()))
	})
	switch {
	case err == nil:
	case ciLaneStartRefused(err):
		return err
	default:
		return fmt.Errorf("%w (attempt %d, the start's hang guard of %s passed)", err, attempt, guard)
	}
	for _, difference := range raiseCIByteLimit(ctx, conn, row, differences, logger) {
		logger.Warn("github ci lane: "+difference.String()+"; the listener uses it as the hub holds it", stream)
	}
	return nil
}

// untilAnswered calls try until it returns nil or a refusal (ciLaneStartRefused), or until ctx
// ends, and returns the last attempt and its error. After each other failure it calls retrying with
// the attempt and the failure, then pauses for ciLaneStartPause or until ctx ends.
func untilAnswered(ctx context.Context, try func() error, retrying func(attempt int, err error)) (int, error) {
	for attempt := 1; ; attempt++ {
		err := try()
		if err == nil || ciLaneStartRefused(err) {
			return attempt, err
		}
		retrying(attempt, err)
		select {
		case <-ctx.Done():
			return attempt, err
		case <-time.After(ciLaneStartPause):
		}
	}
}

// raiseCIByteLimit raises the byte limit of row's stream, which the hub holds, to the row's where
// differences, CreateOnly's, name the stream's max_bytes (internal/topology.RaiseByteLimit: one
// update that sets max_bytes alone, and never a limit lower than the one it read), and returns
// differences without that one when it raised it, or when the hub already holds the row's limit by
// the raise's own read, as after an earlier attempt's update the hub applied though its answer was
// lost or never came (ciLaneRaiseAttempt). A raise the hub refuses, as a grant without the stream's
// update or a file store that cannot reserve the bytes refuses it, is logged at WARN with the
// refusal and both values, and the start goes on: the lane works at the held limit, and a raise
// never takes the webhooks down. A failure that is no refusal is tried again until ctx, the start's
// hang guard, ends, and is then logged the same way.
func raiseCIByteLimit(ctx context.Context, conn reconcile.Requester, row topology.Store, differences []reconcile.Difference, logger *logging.Logger) []reconcile.Difference {
	at := slices.IndexFunc(differences, func(difference reconcile.Difference) bool {
		return difference.Consumer == "" && difference.Field == "max_bytes"
	})
	if at < 0 {
		return differences
	}
	held := differences[at]
	others := slices.Concat(differences[:at], differences[at+1:])
	stream := slog.String("stream", row.Name())
	var change reconcile.Change
	var raise reconcile.ByteLimitRaise
	_, err := untilAnswered(ctx, func() error {
		bounded, cancel := context.WithTimeout(ctx, ciLaneRaiseAttempt)
		defer cancel()
		var err error
		change, raise, err = reconcile.RaiseByteLimit(bounded, conn, row)
		return err
	}, func(attempt int, err error) {
		if ctx.Err() == nil {
			logger.Warn("github ci lane: the raise of the stream's byte limit failed; it is tried again until the start's hang guard",
				stream, slog.Int("attempt", attempt), slog.String("error", err.Error()))
		}
	})
	if err != nil {
		logger.Warn(fmt.Sprintf("github ci lane: max_bytes of stream %s stays %s, not its topology row's %s: the raise failed: %s; the lane runs at the held limit",
			row.Name(), held.Deployed, held.Declared, err), stream, slog.String("error", err.Error()))
		return others
	}
	switch raise {
	case reconcile.ByteLimitRaised:
		logger.Info(fmt.Sprintf("github ci lane: raised max_bytes of stream %s from %s to %s as its topology row declares it", row.Name(), change.From, change.To), stream)
	case reconcile.ByteLimitAtRow:
		logger.Info(fmt.Sprintf("github ci lane: max_bytes of stream %s is its topology row's %s", row.Name(), change.To), stream)
	default:
		return differences
	}
	return others
}

// ciLaneStartRefused reports whether err, a failure of ensureCIEventsStream's CreateOnly or
// RaiseByteLimit, is a refusal that no later attempt changes: a call the grant denies
// (bus.ErrPublishDenied, which the client's requester returns at once), or an error answer of the
// JetStream API other than "temporarily unavailable" and "no suitable peers", which a hub answers
// while a stream has no leader or one of its servers restarts.
func ciLaneStartRefused(err error) bool {
	var answer *reconcile.APIError
	return errors.Is(err, bus.ErrPublishDenied) ||
		errors.As(err, &answer) && answer.ErrCode != reconcile.ErrCodeTemporarilyUnavailable &&
			answer.ErrCode != reconcile.ErrCodeNoSuitablePeers
}
