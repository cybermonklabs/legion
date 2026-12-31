package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
)

const fixedNamingRetry = 2 * time.Second

func startConsumerNaming(cfg config.Service, consumers *bus.SessionConsumers, finished *finishedDeletes, client *bus.Client, met *metrics.Registry, logger *logging.Logger, converted func(error)) error {
	if !consumers.Fresh() {
		gated := []gatedConnection{{name: "session consumers", connection: consumers}, {name: "durable", connection: client}}
		return guardFixedNaming(context.Background(), cfg, gated, logger, fixedNamingRetry, converted)
	}
	names := met.NewCounter("envoy_session_consumer_names_total", "Session consumer selection steps in the fresh naming mode, by op (select, create, replace, delete, recover, missing_current, last_floor, cleanup) and outcome (ok, adopted, retired, refused, conflict, limit, error)")
	consumers.ObserveNames(func(op consumernames.Operation, outcome consumernames.Outcome) {
		names.Inc([2]string{"op", string(op)}, [2]string{"outcome", string(outcome)})
	})
	consumers.SetDeleteFinished(finished.finished)
	client.SetDeleteFinished(finished.finished)
	checkCtx, cancel := context.WithTimeout(context.Background(), sessionConsumerCallTimeout)
	defer cancel()
	if err := consumers.CheckSelection(checkCtx); err != nil {
		logger.Error("session consumer selection refuses every registration: "+err.Error(),
			slog.String("bucket", consumernames.SessionBucket), slog.String("error", err.Error()))
	}
	return nil
}

type markerGated interface {
	GateOnMarker(converted func(error))
	ReadMarker(ctx context.Context) error
}

type gatedConnection struct {
	name       string
	connection markerGated
}

func guardFixedNaming(ctx context.Context, cfg config.Service, connections []gatedConnection, logger *logging.Logger, interval time.Duration, converted func(error)) error {
	if setting := cfg.NoSelectionRead(); setting != "" {
		logger.Info("the listener's NATS user holds no read of the selection bucket, so it runs fixed consumer names for good and reads no cutover marker",
			slog.String("setting", setting), slog.String("bucket", consumernames.SessionBucket))
		return nil
	}
	for _, gated := range connections {
		gated.connection.GateOnMarker(converted)
		if err := awaitFixedNaming(ctx, gated, logger, interval); err != nil {
			return err
		}
	}
	return nil
}

func awaitFixedNaming(ctx context.Context, gated gatedConnection, logger *logging.Logger, interval time.Duration) error {
	for logged := false; ; {
		readCtx, cancel := context.WithTimeout(ctx, sessionConsumerCallTimeout)
		err := gated.connection.ReadMarker(readCtx)
		cancel()
		switch {
		case err == nil:
			return nil
		case consumerGrantRefused(err):
			logger.Warn("the NATS user may not read the session consumers' selection bucket; the fixed naming mode runs, as on a hub that holds no converted bucket",
				slog.String("connection", gated.name), slog.String("bucket", consumernames.SessionBucket), slog.String("error", err.Error()))
			return nil
		case errors.Is(err, bus.ErrConvertedStore):
			return err
		case ctx.Err() != nil:
			return ctx.Err()
		}
		if !logged {
			logged = true
			logger.Warn("the fixed naming mode waits to read the session consumers' selection bucket before it runs today's names",
				slog.String("connection", gated.name), slog.String("bucket", consumernames.SessionBucket), slog.String("error", err.Error()), slog.String("retry", interval.String()))
		}
		if err := clock.Real().Sleep(ctx, interval); err != nil {
			return err
		}
	}
}

func sentinelRefusal(err error) (reason string, ok bool) {
	switch {
	case errors.Is(err, consumernames.ErrNoSentinel):
		return "absent", true
	case !errors.Is(err, consumernames.ErrMalformedSentinel):
		return "", false
	case errors.Is(err, consumernames.ErrSentinelFamily):
		return "another family", true
	}
	return "malformed", true
}

func startingSelectionHealth(ctx context.Context, client *bus.Client) *listenerwire.Health {
	if client == nil || client.ConsumerNames() != consumernames.ModeFresh {
		return nil
	}
	state, err := client.SelectionStore().State(ctx)
	body := &listenerwire.Health{
		Status:        listenerwire.HealthNotReady,
		Bucket:        consumernames.SessionBucket,
		ConsumerNames: string(consumernames.ModeFresh),
	}
	switch reason, refused := sentinelRefusal(err); {
	case errors.Is(err, consumernames.ErrNoStore):
		body.Reason = "missing"
	case refused:
		body.Reason, body.Key = reason, consumernames.SentinelKey
	case err != nil:
		return nil
	default:
		if err = consumernames.Admit(state); err == nil {
			return nil
		}
		cutover := state.Cutover
		body.Reason, body.Key, body.Cutover = "cutover not done", consumernames.SentinelKey, &cutover
	}
	body.Error = dependencyUnavailable("session consumer selection bucket "+consumernames.SessionBucket, err)
	return body
}

func hookStallHealth(stall time.Duration, hookErr error) (dependency string, err error, extra listenerwire.Health) {
	dependency, step := "KV watch rebuild", "rebuild"
	if errors.Is(hookErr, bus.ErrMarkerRead) {
		dependency, step = "cutover marker read", "read"
		extra = listenerwire.Health{Bucket: consumernames.SessionBucket, Key: consumernames.SentinelKey}
		joined, ok := hookErr.(interface{ Unwrap() []error })
		if ok && slices.ContainsFunc(joined.Unwrap(), func(failure error) bool { return !errors.Is(failure, bus.ErrMarkerRead) }) {
			dependency, step = "KV watch rebuild and cutover marker read", "rebuild or read"
		}
	}
	err = fmt.Errorf("no %s has succeeded for %s", step, stall.Round(time.Second))
	if hookErr != nil {
		err = fmt.Errorf("%w (%w)", hookErr, err)
	}
	return dependency, err, extra
}
