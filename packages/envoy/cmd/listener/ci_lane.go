package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

const webhookCILaneMetric = "envoy_webhook_ci_lane_total"

// ciLaneStartPause is the pause between two attempts of ensureCIEventsStream: an error answer
// comes back at once, and a stream's election takes seconds.
const ciLaneStartPause = time.Second

// ensureCIEventsStream makes, through conn, the CI events stream and each consumer its topology
// row declares, where the hub lacks them, exactly as the row declares them, and uses those the hub
// holds as they are, logging each way one differs from its row: until the provisioning Job applies
// the topology table, the webhook listener is the program that makes the CI lane's stream, and an
// update could undo what an operator or that Job set.
//
// With operatorMade, the start's ENVOY_STREAMS_OPERATOR_MADE (bus.StreamsOperatorMadeEnvVar), it
// makes no stream: it reads the stream the topology Job made, and a stream the hub lacks ends the
// start at once with the stream's *bus.StoreNotMadeError (bus.MissingStore), which names that Job
// and carries the hub's answer to the read that found the stream missing (operatorMadeStreams).
//
// A failure that is no refusal (ciLaneStartRefused) is tried again until guard, the hang guard the
// bucket opens take too: the hub answers so while the stream has no leader, as during a hub
// server's restart or the stream's election, and a start that ended on it would stop every webhook
// and session the listener serves.
//
// A create that drew no answer from JetStream's meta leader (reconcile.UnansweredCreate) may have
// been carried out: the next attempt then finds the stream or consumer held and makes nothing, so
// it would log nothing for it. Such a create is kept, and logged as made, with create_answer_lost,
// once an attempt that ends with no error finds what it names as its row declares it; kept creates
// are logged before the attempt's own, so the stream's line comes before its consumers'.
func ensureCIEventsStream(ctx context.Context, conn reconcile.Requester, operatorMade bool, guard time.Duration, logger *logging.Logger) error {
	if operatorMade {
		conn = &operatorMadeStreams{Requester: conn, readAnswers: map[string]error{}}
	}
	var row topology.Store
	for _, store := range topology.Declared() {
		if store.Name() == topology.CIEventsStream {
			row = store
		}
	}
	if row.Stream == nil {
		return fmt.Errorf("the topology table declares no %s", topology.CIEventsStream)
	}
	ctx, cancel := context.WithTimeout(ctx, guard)
	defer cancel()
	stream := slog.String("stream", topology.CIEventsStream)
	made := func(change reconcile.Change, attrs ...slog.Attr) {
		logger.Info("github ci lane: "+change.String()+" as its topology row declares it", append([]slog.Attr{stream}, attrs...)...)
	}
	var kept []reconcile.Change
	for attempt := 1; ; attempt++ {
		changes, differences, err := reconcile.CreateOnly(ctx, conn, row)
		for _, change := range changes {
			kept = slices.DeleteFunc(kept, func(sent reconcile.Change) bool { return sent == change })
		}
		if err == nil {
			for _, sent := range kept {
				if !slices.ContainsFunc(differences, func(d reconcile.Difference) bool { return d.Stream == sent.Stream && d.Consumer == sent.Consumer }) {
					made(sent, slog.Bool("create_answer_lost", true))
				}
			}
		}
		for _, change := range changes {
			made(change)
		}
		if err == nil || ciLaneStartRefused(err) {
			for _, difference := range differences {
				logger.Warn("github ci lane: "+difference.String()+"; the listener uses it as the hub holds it", stream)
			}
			// CreateOnly reports the refusal as a create it sent and the hub failed (an
			// UnansweredCreate of "make stream ..."), though the requester refused it unsent.
			var notMade *bus.StoreNotMadeError
			if errors.As(err, &notMade) {
				return notMade
			}
			return err
		}
		var lost *reconcile.UnansweredCreate
		if errors.As(err, &lost) && !slices.Contains(kept, lost.Change) {
			kept = append(kept, lost.Change)
		}
		logger.Warn("github ci lane: the read or create of the stream failed; it is tried again until the start's hang guard",
			stream, slog.Int("attempt", attempt), slog.Duration("hang_guard", guard), slog.String("error", err.Error()))
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w (attempt %d, the start's hang guard of %s passed)", err, attempt, guard)
		case <-time.After(ciLaneStartPause):
		}
	}
}

const (
	streamCreatePrefix = "$JS.API.STREAM.CREATE."
	streamInfoPrefix   = "$JS.API.STREAM.INFO."
)

// operatorMadeStreams is the requester of a start that makes no stream
// (bus.StreamsOperatorMadeEnvVar): it sends every request but a stream create, which it refuses
// before sending it with the stream's *bus.StoreNotMadeError (bus.MissingStore), a store this start
// makes with the variable unset. Its consumer creates still go out.
//
// readAnswers holds, by stream, the hub's last error answer to a read of the stream: CreateOnly
// sends a stream's create only right after a read whose answer found the stream missing, so the
// refusal carries that answer.
type operatorMadeStreams struct {
	reconcile.Requester
	readAnswers map[string]error
}

func (o *operatorMadeStreams) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	if stream, ok := strings.CutPrefix(subject, streamCreatePrefix); ok {
		return nil, bus.MissingStore(stream, true, true, o.readAnswers[stream])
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

// ciLaneStartRefused reports whether err, a failure of ensureCIEventsStream's CreateOnly, is a
// refusal that no later attempt changes: a stream an operator-made start found missing
// (bus.ErrStreamNotMade), a call the grant denies (bus.ErrPublishDenied, which the client's
// requester returns at once), or an error answer of the JetStream API other than "temporarily
// unavailable" and "no suitable peers", which a hub answers while a stream has no leader or one of
// its servers restarts.
func ciLaneStartRefused(err error) bool {
	var answer *reconcile.APIError
	return errors.Is(err, bus.ErrStreamNotMade) || errors.Is(err, bus.ErrPublishDenied) ||
		errors.As(err, &answer) && answer.ErrCode != reconcile.ErrCodeTemporarilyUnavailable &&
			answer.ErrCode != reconcile.ErrCodeNoSuitablePeers
}
