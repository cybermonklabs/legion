package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/subjectforms"

	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// This file holds the daemon's side of Dispatch's snapshot request: the durable that takes the
// project's requests (stateRequestConsumerConfig), on the subject Dispatch asks on
// (subjectforms.LegionStateRequestedSubject), and the loop that reads each request and hands it to
// the daemon's answer (Consumers.consumeStateRequests, StateRequests). A request is no fact: it
// applies nothing, moves no Dispatch event position, writes no consumer_positions row and is never
// given up; the loop acknowledges each one once it is handled.

// stateRequestInactive is how long the request durable stays on the stream with no daemon pulling
// from it: the server deletes it after that, as after a rollback to a release that never consumes
// it, since the daemon's grant creates, reads and acknowledges durables but deletes none. A daemon
// cut off from the server that long finds it gone when it pulls again, and makes it again
// (Consumers.keepStateRequests).
const stateRequestInactive = time.Hour

// stateRequestConsumerConfig is the request durable: Dispatch's snapshot requests for the daemon's
// own project alone, acknowledged one by one, in the window of the other durables, and deleted by
// the server once no daemon has pulled from it for stateRequestInactive. No filter of the Dispatch
// durable covers its subject (dispatchConsumerConfig), so only this durable takes a request.
func stateRequestConsumerConfig(spec ConsumerSpec) jetstream.ConsumerConfig {
	return jetstream.ConsumerConfig{
		Durable:           stateRequestConsumerName(spec.Project),
		FilterSubject:     subjectforms.LegionStateRequestedSubject(spec.Project),
		AckPolicy:         jetstream.AckExplicitPolicy,
		AckWait:           spec.AckWait,
		InactiveThreshold: stateRequestInactive,
	}
}

// StateRequest is one snapshot request of the daemon's own project that the request durable
// delivered, from Dispatch, younger than the request age (subjectforms.LegionStateRequestMaxAge)
// and not handed on before. ID is the request's id, which every message of its answer names;
// RequestedAt is when Dispatch published it; Left is how much longer Dispatch waits for the answer,
// read when the request was delivered: the request age less the request's age, positive, and at
// most the request age.
type StateRequest struct {
	Project     string
	ID          string
	RequestedAt time.Time
	Left        time.Duration
}

// StateRequests is the daemon's answer to Dispatch's snapshot requests. Answer is called for each
// StateRequest on the request durable's one loop, one request at a time, and the request is
// acknowledged once it returns, so it answers at once and carries any longer work on beside the
// loop: a request that waited behind a long answer would miss Dispatch's accept bound.
type StateRequests interface {
	Answer(ctx context.Context, request StateRequest)
}

// AnswerStateRequests names the daemon's answer to Dispatch's snapshot requests, which Run hands
// each request of the request durable to. A Consumers with no answer leaves the durable's requests
// unread, for the next daemon that answers them to drop as too old.
func (c *Consumers) AnswerStateRequests(answer StateRequests) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.answer = answer
}

// stateRequestPayload is a snapshot request as Dispatch writes it in its envelope's payload
// (legionStateRequest, packages/contracts/src/legion-api.ts): the project's key, the request's id,
// and when Dispatch published it. TestTheSnapshotRequestIsTheContracts holds these names to the
// contract.
type stateRequestPayload struct {
	Project     string    `json:"project"`
	RequestID   string    `json:"requestId"`
	RequestedAt time.Time `json:"requestedAt"`
}

// decodeStateRequestPayload reads payload as a snapshot request, refusing one that leaves out a
// member or whose id is no UUID: the id goes back in every message of the answer, whose contract
// takes a UUID alone.
func decodeStateRequestPayload(payload []byte) (stateRequestPayload, error) {
	var request stateRequestPayload
	if err := json.Unmarshal(payload, &request); err != nil {
		return stateRequestPayload{}, fmt.Errorf("decode the snapshot request: %w", err)
	}
	switch {
	case request.Project == "":
		return stateRequestPayload{}, fmt.Errorf("the snapshot request names no project")
	case len(request.RequestID) != 36 || uuid.Validate(request.RequestID) != nil:
		return stateRequestPayload{}, fmt.Errorf("the snapshot request's id %q is no UUID", request.RequestID)
	case request.RequestedAt.IsZero():
		return stateRequestPayload{}, fmt.Errorf("the snapshot request names no requestedAt")
	}
	return request, nil
}

// stateRequestsKept is how many request ids the loop remembers having handed on, so a request the
// durable delivers again (its acknowledgement lost, or late past the window) is not answered
// twice: a second answer under one id would read to Dispatch as two answers to its request.
const stateRequestsKept = 256

// foreignStateRequestLogEvery is the most often the loop logs a request whose envelope is not
// Dispatch's: only Dispatch's user publishes the lane, so such a request is a fault, and a flood of
// them would otherwise be a flood of lines.
const foreignStateRequestLogEvery = time.Minute

// stateRequestReader is what the request durable's loop keeps between deliveries
// (consumeStateRequests): the ids it handed on, and when it last logged a request not from
// Dispatch, with how many it did not log since. The loop's callback runs one delivery at a time,
// so it takes no lock.
type stateRequestReader struct {
	spec     ConsumerSpec
	answered *RecentKeys[string]

	foreignLogged  time.Time
	foreignSkipped int
}

// read is the request a delivery carries, and whether the loop hands it on. Every delivery it
// refuses it logs, each with the delivery's subject and sequences: an envelope or a payload that
// does not decode, and a request of another project, at warn; an envelope whose source is not
// `dispatch`, at warn at most once each foreignStateRequestLogEvery, naming how many it did not
// log since; a request it handed on before, and one whose age reached the request age
// (subjectforms.LegionStateRequestMaxAge), which nobody waits for, at info. The age is measured
// from the request's requestedAt on the daemon's clock (ConsumerSpec.Now).
func (r *stateRequestReader) read(message jetstream.Msg) (StateRequest, bool) {
	logger := r.spec.Logger
	var envelope envoyEnvelope
	err := json.Unmarshal(message.Data(), &envelope)
	if err == nil {
		err = envelope.valid()
	}
	if err != nil {
		logMessage(logger, slog.LevelWarn, "intake: a snapshot request whose envelope does not decode was dropped", message, "error", err)
		return StateRequest{}, false
	}
	if envelope.Source != "dispatch" {
		now := r.spec.Now()
		if !r.foreignLogged.IsZero() && now.Sub(r.foreignLogged) < foreignStateRequestLogEvery {
			r.foreignSkipped++
			return StateRequest{}, false
		}
		logMessage(logger, slog.LevelWarn, "intake: a snapshot request that is not Dispatch's was dropped; at most one such line is written a minute", message,
			"source", envelope.Source, "event_id", envelope.EventID, "unlogged", r.foreignSkipped)
		r.foreignLogged, r.foreignSkipped = now, 0
		return StateRequest{}, false
	}
	payload, err := decodeStateRequestPayload([]byte(envelope.Payload))
	if err != nil {
		logMessage(logger, slog.LevelWarn, "intake: a snapshot request that does not decode was dropped", message, "event_id", envelope.EventID, "error", err)
		return StateRequest{}, false
	}
	if payload.Project != r.spec.Project {
		logMessage(logger, slog.LevelWarn, "intake: a snapshot request of another project was dropped", message,
			"project", payload.Project, "daemonProject", r.spec.Project, "request", payload.RequestID)
		return StateRequest{}, false
	}
	age := r.spec.Now().Sub(payload.RequestedAt)
	left := min(subjectforms.LegionStateRequestMaxAge-age, subjectforms.LegionStateRequestMaxAge)
	if left <= 0 {
		logMessage(logger, slog.LevelInfo, "intake: a snapshot request older than the request age was dropped: no read waits for its answer", message,
			"project", payload.Project, "request", payload.RequestID, "requestedAt", payload.RequestedAt.UTC().Format(time.RFC3339Nano),
			"age", age.String(), "requestAge", subjectforms.LegionStateRequestMaxAge.String())
		return StateRequest{}, false
	}
	if !r.answered.Add(payload.RequestID) {
		logMessage(logger, slog.LevelInfo, "intake: a snapshot request delivered again was dropped: it was handed to the answer at an earlier delivery", message,
			"project", payload.Project, "request", payload.RequestID)
		return StateRequest{}, false
	}
	return StateRequest{Project: payload.Project, ID: payload.RequestID, RequestedAt: payload.RequestedAt, Left: left}, true
}

// consumeStateRequests works through the request durable's deliveries one at a time, as
// consumeConsumer works through a fact durable's, through the one loop of every durable
// (consumeUntilDone), until ctx ends: each request read hands on (stateRequestReader.read) goes
// to answer, under a hold mark of its own, since the loop runs beside the fact consumers
// (store.ForConcurrentWorker), and every delivery is acknowledged once it is handled, whatever
// became of it. The loop's own reads of the durable run under a mark of their own too, since they
// run beside the deliveries' handling. No delivery is naked or given up: a request that could not
// be answered is one Dispatch reads again at its next request.
//
// The server can lose the durable while the loop runs. Its inactive threshold deletes it once the
// daemon has been cut off for stateRequestInactive, and a pull then meets no responder or misses
// its heartbeats, neither of which ends nats.go's consumption; a delete while a pull waits answers
// that pull "consumer deleted", which ends it. So the loop's consumption hears those errors
// (consumerMissed), and its wait makes the durable again where it is gone (awaitStateRequests,
// keepStateRequests) and pulls from it anew, rather than answer no request until the daemon
// restarts. A consumption that ends for any other reason while ctx runs is an error naming the
// durable, as a fact durable's is.
func (c *Consumers) consumeStateRequests(ctx context.Context, answer StateRequests) error {
	reader := &stateRequestReader{spec: c.spec, answered: NewRecentKeys[string](stateRequestsKept)}
	missed := make(chan error, 1)
	heard := jetstream.ConsumeErrHandler(func(_ jetstream.ConsumeContext, err error) {
		if consumerMissed(err) {
			select {
			case missed <- err:
			default:
			}
		}
	})
	await := func(ctx context.Context, consumer jetstream.Consumer, consuming jetstream.ConsumeContext) (jetstream.Consumer, error) {
		return c.awaitStateRequests(ctx, consumer, consuming, missed)
	}
	return consumeUntilDone(store.ForConcurrentWorker(ctx), c.requests, await, func(message jetstream.Msg) {
		if request, ok := reader.read(message); ok {
			answer.Answer(store.ForConcurrentWorker(ctx), request)
		}
		ackMessage(c.spec.Logger, message)
	}, heard)
}

// consumerMissed is whether err, which nats.go reports of a pull of a durable, can mean the server
// no longer has the durable: a delete answered to a waiting pull, which ends nats.go's consumption,
// or a pull no responder took, or heartbeats that stopped coming, neither of which ends it.
func consumerMissed(err error) bool {
	return errors.Is(err, jetstream.ErrConsumerDeleted) || errors.Is(err, nats.ErrNoResponders) || errors.Is(err, jetstream.ErrNoHeartbeat)
}

// awaitStateRequests is the request durable's wait on consuming, a consumption of consumer
// (consumeUntilDone). missed hears the errors of its pulls that can mean the server no longer has
// the durable (consumerMissed). It answers nil once ctx ends, and an error naming the durable where
// consuming closes while ctx runs and missed heard nothing (consumptionEnded). Where missed hears
// an error, it reads the durable or makes it again (keepStateRequests): it answers that durable
// once it was made again or once consuming has ended, and goes on waiting where the server still
// has it and consuming runs. A keep that gives up while ctx runs is an error naming the durable and
// the error its pulls met.
func (c *Consumers) awaitStateRequests(ctx context.Context, consumer jetstream.Consumer, consuming jetstream.ConsumeContext, missed <-chan error) (jetstream.Consumer, error) {
	for {
		var cause error
		select {
		case <-ctx.Done():
			return nil, nil
		case cause = <-missed:
		case <-consuming.Closed():
			select {
			case cause = <-missed:
			default:
				return nil, consumptionEnded(ctx, consumer)
			}
		}
		kept, remade, err := c.keepStateRequests(ctx, cause)
		if err != nil {
			if ctx.Err() != nil {
				return nil, nil
			}
			return nil, fmt.Errorf("durable consumer %s could not be read or made again after %v: %w", consumer.CachedInfo().Name, cause, err)
		}
		select {
		case <-consuming.Closed():
			return kept, nil
		default:
			if remade {
				return kept, nil
			}
		}
	}
}

// keepStateRequests is the request durable after its pulls met cause (consumerMissed): the one the
// server has, or, where the server has none, the durable made again as the boot makes it
// (openConsumer, stateRequestConsumerConfig), logged at warn with the project, the durable and
// cause, and remade true. A read or a make that fails is logged with its attempt's number and
// tried again on the backoff, from its first step after the first failure, until ctx ends, which
// answers ctx's error.
func (c *Consumers) keepStateRequests(ctx context.Context, cause error) (consumer jetstream.Consumer, remade bool, err error) {
	name := stateRequestConsumerName(c.spec.Project)
	for failures := 1; ; failures++ {
		consumer, err = c.stream.Consumer(ctx, name)
		if err == nil {
			return consumer, false, nil
		}
		if errors.Is(err, jetstream.ErrConsumerNotFound) {
			if consumer, err = openConsumer(ctx, c.js, c.stream, c.pool, c.spec, c.remade, stateRequestConsumerConfig(c.spec)); err == nil {
				c.spec.Logger.Warn("intake: the snapshot request durable is gone from the server, and is made again",
					"project", c.spec.Project, "consumer", name, "error", cause)
				return consumer, true, nil
			}
		}
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		c.spec.Logger.Warn("intake: the snapshot request durable could not be read or made again; trying again",
			"project", c.spec.Project, "consumer", name, "attempt", failures, "error", err)
		if err := backoff.Sleep(ctx, backoff.Wait(time.Second, failures)); err != nil {
			return nil, false, err
		}
	}
}
