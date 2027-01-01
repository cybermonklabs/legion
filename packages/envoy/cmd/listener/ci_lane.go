package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

const webhookCILaneMetric = "envoy_webhook_ci_lane_total"

const ciEventsStreamFailedLine = "CI events stream read or create failed; retrying"

func ciLaneRow() (topology.Store, bool) {
	for _, store := range topology.Declared() {
		if store.Name() == topology.CIEventsStream {
			return store, true
		}
	}
	return topology.Store{}, false
}

// openCIEventsStream makes the CI events stream that row declares, or uses the one the hub holds,
// and tries again until it has it. With operatorMade it makes no stream and no consumer
// (operatorMadeStreams): a missing stream ends it with the *bus.StoreNotMadeError that names the
// stream's maker, and a missing consumer is logged and left, since the listener only publishes.
func openCIEventsStream(ctx context.Context, conn reconcile.Requester, operatorMade bool, row topology.Store, logger *logging.Logger) error {
	if operatorMade {
		conn = &operatorMadeStreams{Requester: conn, readAnswers: map[string]error{}}
	}
	var notMade *bus.StoreNotMadeError
	step := ciEventsStreamStep(logger, row.Config().Replicas)
	step.hooks = []startHook{func(_ *startBackoff, err error) hookAnswer {
		if errors.As(err, &notMade) {
			return hookStop
		}
		return hookPass
	}}
	var unanswered []reconcile.Change
	runStartStep(step, func() (struct{}, error) {
		return struct{}{}, ensureCIEventsStream(ctx, conn, row, logger, &unanswered)
	})
	if notMade != nil {
		return notMade
	}
	return nil
}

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

const (
	streamCreatePrefix   = "$JS.API.STREAM.CREATE."
	streamInfoPrefix     = "$JS.API.STREAM.INFO."
	consumerCreatePrefix = "$JS.API.CONSUMER.CREATE."
)

type consumerNotMadeError struct{ stream, durable string }

func (e *consumerNotMadeError) Error() string {
	return fmt.Sprintf("consumer %s on stream %s is missing, and %v: %v", e.durable, e.stream, bus.ErrStreamNotMade, bus.MissingStoreRepair(e.stream))
}

type operatorMadeStreams struct {
	reconcile.Requester
	readAnswers map[string]error
}

func (o *operatorMadeStreams) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	if stream, ok := strings.CutPrefix(subject, streamCreatePrefix); ok {
		return nil, bus.MissingStore(stream, true, true, o.readAnswers[stream])
	}
	if consumer, ok := strings.CutPrefix(subject, consumerCreatePrefix); ok {
		stream, rest, _ := strings.Cut(consumer, ".")
		durable, _, _ := strings.Cut(rest, ".")
		return nil, &consumerNotMadeError{stream: stream, durable: durable}
	}
	msg, err := o.Requester.RequestWithContext(ctx, subject, data)
	if stream, ok := strings.CutPrefix(subject, streamInfoPrefix); ok && err == nil {
		var answer struct {
			Error *reconcile.APIError `json:"error"`
		}
		if json.Unmarshal(msg.Data, &answer) == nil && answer.Error != nil {
			o.readAnswers[stream] = answer.Error
		}
	}
	return msg, err
}

func ciLaneClusterState(err error) (code int, ok bool) {
	var answer *reconcile.APIError
	if !errors.As(err, &answer) {
		return 0, false
	}
	return bus.ClusterStateAnswer(&nats.APIError{Code: answer.Code, ErrorCode: nats.ErrorCode(answer.ErrCode), Description: answer.Description})
}

func ensureCIEventsStream(ctx context.Context, conn reconcile.Requester, row topology.Store, logger *logging.Logger, unanswered *[]reconcile.Change) error {
	changes, differences, err := reconcile.CreateOnly(ctx, conn, row)
	stream := slog.String("stream", topology.CIEventsStream)
	var notMade *consumerNotMadeError
	if errors.As(err, &notMade) {
		logger.Warn("github ci lane: "+notMade.Error()+"; the listener starts without it", stream)
		err = nil
	}
	made := func(change reconcile.Change) string {
		return "github ci lane: " + change.String() + " as its topology row declares it"
	}
	for _, change := range changes {
		*unanswered = slices.DeleteFunc(*unanswered, func(sent reconcile.Change) bool { return sent == change })
	}
	if err == nil {
		for _, sent := range *unanswered {
			if !slices.ContainsFunc(differences, func(d reconcile.Difference) bool {
				return d.Stream == sent.Stream && d.Consumer == sent.Consumer
			}) {
				logger.Info(made(sent), stream, slog.Bool("create_answer_lost", true))
			}
		}
	}
	for _, change := range changes {
		logger.Info(made(change), stream)
	}
	if err != nil {
		var lost *reconcile.UnansweredCreate
		if errors.As(err, &lost) && !slices.Contains(*unanswered, lost.Change) {
			*unanswered = append(*unanswered, lost.Change)
		}
		return err
	}
	for _, difference := range differences {
		logger.Warn("github ci lane: "+difference.String()+"; the listener uses it as the hub holds it", stream)
	}
	return nil
}
