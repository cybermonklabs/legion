//go:build testhooks

package testserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// ControllerDeliveryAdmission returns a client that owns the notification stream of a NATS server
// of t's own with DISPATCH_CONTROLLER_DELIVERY_GATE on, and answers on that server, from
// database's controller delivery gate, the reservations a Dispatch worker answers once the gate is
// on: so each automatic copy the client stores goes through the admission production gives it.
func ControllerDeliveryAdmission(t testing.TB, database *store.Store) *bus.Client {
	t.Helper()
	return ControllerDeliveryAdmissionUpTo(t, database, 0)
}

// ControllerDeliveryAdmissionUpTo is ControllerDeliveryAdmission on a NATS server whose max_payload
// is maxPayload bytes, the server's default where maxPayload is 0: the client refuses an automatic
// copy past it bus.ErrTooLarge before it stores anything of it, as production's stream of that
// limit refuses it.
func ControllerDeliveryAdmissionUpTo(t testing.TB, database *store.Store, maxPayload int) *bus.Client {
	t.Helper()
	ctx := testwait.Context(t)
	var address string
	if maxPayload > 0 {
		_, address = testnats.StartConfig(t, fmt.Sprintf("max_payload: %d\njetstream {}\n", maxPayload), []string{"-js"}, true)
	} else {
		_, address = testnats.Start(t)
	}
	client, err := bus.ConnectOwningStream([]string{address}, bus.WithReplicas(1), bus.WithEnvironment(func(name string) (string, bool) {
		if name == bus.ControllerDeliveryGateEnvVar {
			return "on", true
		}
		return "", false
	}))
	if err != nil {
		t.Fatalf("connect the controller delivery admission to NATS: %v", err)
	}
	t.Cleanup(client.Close)
	gate := store.NewControllerDeliveryGate(database.Pool)
	if err := gate.Initialize(ctx, nil); err != nil {
		t.Fatalf("initialize the controller delivery gate: %v", err)
	}
	sub, err := client.ServeControllerDelivery(context.Background(), func(ctx context.Context, operation string, data []byte) bus.ControllerDeliveryAnswer {
		return admitControllerDelivery(ctx, client, gate, operation, data)
	})
	if err != nil {
		t.Fatalf("serve the controller delivery admission: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := client.Connection().FlushWithContext(ctx); err != nil {
		t.Fatalf("flush the controller delivery admission's subscription: %v", err)
	}
	return client
}

func admitControllerDelivery(ctx context.Context, client *bus.Client, gate *store.ControllerDeliveryGate, operation string, data []byte) bus.ControllerDeliveryAnswer {
	switch operation {
	case bus.ControllerDeliveryStateOperation:
		return answerAdmission(data, func(req bus.ControllerDeliveryStateRequest) (any, error) {
			return gate.State(ctx, req.SessionID)
		})
	case bus.ControllerDeliveryReserveOperation:
		return answerAdmission(data, func(req bus.ControllerDeliveryReserveRequest) (any, error) {
			return struct{}{}, gate.Reserve(ctx, req.SessionID, req.Epoch, req.Permit)
		})
	case bus.ControllerDeliveryFinishOperation:
		return answerAdmission(data, func(req bus.ControllerDeliveryFinishRequest) (any, error) {
			return struct{}{}, gate.FinishReservation(ctx, req.Permit, req.Result)
		})
	case bus.ControllerDeliveryBatchReserveOperation:
		return answerAdmission(data, func(req bus.ControllerDeliveryBatchReserveRequest) (any, error) {
			return gate.ReserveBatch(ctx, req.Reservations)
		})
	case bus.ControllerDeliveryBatchFinishOperation:
		return answerAdmission(data, func(req bus.ControllerDeliveryBatchFinishRequest) (any, error) {
			return struct{}{}, gate.FinishBatch(ctx, req.Results)
		})
	case bus.ControllerDeliveryReturnArchitectOperation:
		return answerAdmission(data, func(req bus.ControllerArchitectReturnRequest) (any, error) {
			err := gate.ReturnArchitectDelivery(ctx, client, req)
			return bus.ControllerArchitectReturnAnswer{Recorded: err == nil}, err
		})
	case bus.ControllerDeliveryAcceptArchitectOperation:
		return answerAdmission(data, func(req bus.ControllerArchitectReturnRequest) (any, error) {
			err := gate.AcceptArchitectDelivery(ctx, client, req)
			return bus.ControllerArchitectReturnAnswer{Recorded: err == nil}, err
		})
	case bus.ControllerDeliveryArchitectDispositionOperation:
		return answerAdmission(data, func(req bus.ControllerArchitectReturnRequest) (any, error) {
			return gate.ArchitectDeliveryDisposition(ctx, client, req)
		})
	default:
		return bus.ControllerDeliveryAnswer{Error: "unknown controller delivery operation"}
	}
}

func answerAdmission[Request any](data []byte, run func(Request) (any, error)) bus.ControllerDeliveryAnswer {
	var req Request
	if err := json.Unmarshal(data, &req); err != nil {
		return bus.ControllerDeliveryAnswer{Error: "invalid controller delivery request"}
	}
	value, err := run(req)
	if err != nil {
		answer := bus.ControllerDeliveryAnswer{Error: err.Error()}
		if errors.Is(err, store.ErrControllerDeliveryMember) {
			answer.Code = "ineligible"
		}
		return answer
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return bus.ControllerDeliveryAnswer{Error: "cannot encode controller delivery result"}
	}
	return bus.ControllerDeliveryAnswer{Value: encoded}
}

// AdmittedOutboxPublisher is an outbox publisher for DISPATCH_CONTROLLER_DELIVERY_GATE on: it
// publishes through Publisher, stores each automatic copy through Admission
// (ControllerDeliveryAdmission), and hands each copy Admission stored to a Publisher that records
// what it publishes (apitest.RecordingOutboxPublisher) as published. A relay on it runs with the
// gate on (runRelayBesideUntil).
type AdmittedOutboxPublisher struct {
	outbox.Publisher
	Admission *bus.Client
}

// PublishAutomaticEnvelope stores item on subject through the admission.
func (p AdmittedOutboxPublisher) PublishAutomaticEnvelope(ctx context.Context, session, subject string, item contracts.Envelope, messageID string, keep bus.Keep) (bus.StoredAck, error) {
	ack, err := p.Admission.PublishAutomaticEnvelope(ctx, session, subject, item, messageID, keep)
	return ack, p.handOn(subject, item, err)
}

// PublishAutomaticEnvelopeUntil stores item on subject through the admission, none of it past deadline.
func (p AdmittedOutboxPublisher) PublishAutomaticEnvelopeUntil(ctx context.Context, session, subject string, item contracts.Envelope, messageID string, keep bus.Keep, deadline func() time.Time) (bus.StoredAck, error) {
	ack, err := p.Admission.PublishAutomaticEnvelopeUntil(ctx, session, subject, item, messageID, keep, deadline)
	return ack, p.handOn(subject, item, err)
}

func (p AdmittedOutboxPublisher) handOn(subject string, item contracts.Envelope, stored error) error {
	recorder, records := p.Publisher.(interface {
		PublishAsync(contracts.Envelope) <-chan error
	})
	if stored != nil || !records {
		return stored
	}
	item.Topic = subject
	return <-recorder.PublishAsync(item)
}

// AdmittedAgentPublisher queues Dispatch's messages for a session that is not running
// (core.Deps.AgentPublisher) with DISPATCH_CONTROLLER_DELIVERY_GATE on: AgentPublishRecorder
// records each deliberate one, and each automatic one once Admission (ControllerDeliveryAdmission)
// stored it.
type AdmittedAgentPublisher struct {
	*api.AgentPublishRecorder
	Admission *bus.Client
}

// PublishAutomaticEnvelope stores item on subject through the admission, then records it.
func (p AdmittedAgentPublisher) PublishAutomaticEnvelope(ctx context.Context, session, subject string, item contracts.Envelope, messageID string, keep bus.Keep) (bus.StoredAck, error) {
	ack, err := p.Admission.PublishAutomaticEnvelope(ctx, session, subject, item, messageID, keep)
	if err != nil {
		return ack, err
	}
	_, err = p.PublishReportingDuplicateWithin(ctx, item)
	return ack, err
}
