package intake

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/store"
)

// This file holds the daemon's side of Dispatch's snapshot request: the subject Dispatch asks on
// (stateRequestSubject), the durable that takes the project's requests (stateRequestConsumerConfig),
// and the loop that reads each request and hands it to the daemon's answer
// (Consumers.consumeStateRequests, StateRequests). A request is no fact: it applies nothing, moves
// no Dispatch event position, writes no consumer_positions row and is never given up; the loop
// acknowledges each one once it is handled.

// stateRequestedSuffix ends the subject of a project's snapshot requests, under the project's
// family of Dispatch's lane (projectTopicPrefix).
const stateRequestedSuffix = ".legion_state.requested"

// stateRequestSubject is the subject Dispatch publishes its snapshot requests for project on, the
// Dispatch project key. It is this module's copy of the contracts' legionStateRequestedSubject
// (packages/contracts/src/subject.ts), which the daemon cannot import from Envoy;
// TestTheSnapshotRequestIsTheContracts holds it to the contract's subject fixture. Neither filter of
// the Dispatch durable covers it (dispatchConsumerConfig), so only the request durable takes it.
func stateRequestSubject(project string) string {
	return projectTopicPrefix + project + stateRequestedSuffix
}

// StateRequestMaxAge is the age past which the daemon answers no snapshot request: the longest a
// Dispatch read waits for its answer, from its publish of the request. It is this module's copy of
// the contracts' LEGION_STATE_REQUEST_MAX_AGE_MS, which TestTheSnapshotRequestIsTheContracts holds
// to fixtures/legion-state-snapshot.json. The age is measured from the request's requestedAt on
// the daemon's clock (ConsumerSpec.Now). The daemon's answer also reads it as the latest a part
// of an answer reaches the stream after it was counted.
const StateRequestMaxAge = 70 * time.Second

// stateRequestInactive is how long the request durable stays on the stream with no daemon pulling
// from it: the server deletes it after that, as after a rollback to a release that never consumes
// it, since the daemon's grant creates, reads and acknowledges durables but deletes none.
const stateRequestInactive = time.Hour

// stateRequestConsumerConfig is the request durable: Dispatch's snapshot requests for the daemon's
// own project alone, acknowledged one by one, in the window of the other durables, and deleted by
// the server once no daemon has pulled from it for stateRequestInactive.
func stateRequestConsumerConfig(spec ConsumerSpec) jetstream.ConsumerConfig {
	return jetstream.ConsumerConfig{
		Durable:           stateRequestConsumerName(spec.Project),
		FilterSubject:     stateRequestSubject(spec.Project),
		AckPolicy:         jetstream.AckExplicitPolicy,
		AckWait:           spec.AckWait,
		InactiveThreshold: stateRequestInactive,
	}
}

// StateRequest is one snapshot request of the daemon's own project that the request durable
// delivered, from Dispatch, younger than StateRequestMaxAge and not handed on before. ID is the
// request's id, which every message of its answer names; RequestedAt is when Dispatch published
// it; Left is how much longer Dispatch waits for the answer, read when the request was delivered:
// StateRequestMaxAge less the request's age, positive, and at most StateRequestMaxAge.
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
// log since; a request it handed on before, and one whose age reached StateRequestMaxAge, which
// nobody waits for, at info.
func (r *stateRequestReader) read(message jetstream.Msg) (StateRequest, bool) {
	logger := r.spec.Logger
	var envelope envoyEnvelope
	if err := json.Unmarshal(message.Data(), &envelope); err != nil {
		logMessage(logger, slog.LevelWarn, "intake: a snapshot request whose envelope does not decode was dropped", message, "error", err)
		return StateRequest{}, false
	}
	if err := envelope.valid(); err != nil {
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
	left := min(StateRequestMaxAge-age, StateRequestMaxAge)
	if left <= 0 {
		logMessage(logger, slog.LevelInfo, "intake: a snapshot request older than the request age was dropped: no read waits for its answer", message,
			"project", payload.Project, "request", payload.RequestID, "requestedAt", payload.RequestedAt.UTC().Format(time.RFC3339Nano),
			"age", age.String(), "requestAge", StateRequestMaxAge.String())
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
// consumeConsumer works through a fact durable's, until ctx ends: each request read hands on
// (stateRequestReader.read) goes to answer, under a hold mark of its own, since the loop runs
// beside the fact consumers (store.ForConcurrentWorker), and every delivery is acknowledged once
// it is handled, whatever became of it. No delivery is naked or given up: a request that could not
// be answered is one Dispatch reads again at its next request.
func (c *Consumers) consumeStateRequests(ctx context.Context, answer StateRequests) error {
	reader := &stateRequestReader{spec: c.spec, answered: NewRecentKeys[string](stateRequestsKept)}
	consuming, err := c.requests.Consume(func(message jetstream.Msg) {
		if request, ok := reader.read(message); ok {
			answer.Answer(store.ForConcurrentWorker(ctx), request)
		}
		ackMessage(c.spec.Logger, message)
	}, jetstream.PullMaxMessages(consumerFetchBatch))
	if err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		consuming.Stop()
		<-consuming.Closed()
		return nil
	case <-consuming.Closed():
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("durable consumer %s stopped unexpectedly", c.requests.CachedInfo().Name)
	}
}
