package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

const withheldHistoricalMail = "historical_dispatch_mail_in_custody"

func historicalMailCustody(ctx context.Context, client *bus.Client, edgeMachine string, req bus.ControllerHistoricalMailRequest) (bus.ControllerHistoricalMailAnswer, error) {
	if edgeMachine == "" {
		return bus.ControllerDeliveryRequest[bus.ControllerHistoricalMailAnswer](ctx, client, bus.ControllerHistoricalMailOperation, req)
	}
	machine := bus.ListenerSpelling(edgeMachine)
	answer, err := client.RequestControllerDeliveryRPC(ctx, bus.EdgeControllerClaimPrefix+bus.EdgeControllerStateProject+"."+machine,
		bus.EdgeControllerClaimReplyPrefix+machine+".", edgeControllerDeliveryRequest{
			ControllerArchitectReturnRequest: bus.ControllerArchitectReturnRequest{
				SessionID: req.SessionID, StreamID: req.StreamID, Sequence: req.Sequence,
			},
			Operation: bus.ControllerHistoricalMailOperation, Quarantined: req.Quarantined, ConsumerSequence: req.ConsumerSequence,
			ConsumerName: req.ConsumerName, ConsumerCreatedAt: req.ConsumerCreatedAt, ConsumerDeliveries: req.ConsumerDeliveries,
		})
	var result bus.ControllerHistoricalMailAnswer
	if err != nil {
		return result, err
	}
	if answer.Error != "" {
		return result, errors.New(answer.Error)
	}
	err = json.Unmarshal(answer.Value, &result)
	return result, err
}

func (m *sessionRelays) holdHistoricalRelayMail(ctx context.Context, run *relayRun, sessionID, streamID string, msg bus.SessionMessage) frameVerdict {
	if run == nil || msg.ConsumerName == "" || msg.ConsumerName != run.consumerName || run.consumerCreated.IsZero() ||
		msg.StreamSeq == 0 || msg.ConsumerSeq == 0 || msg.BrokerDeliveries == 0 || streamID == "" || m.cfg.client == nil {
		return frameGivesBack()
	}
	ctx, cancel := context.WithTimeout(ctx, bus.PublishBound)
	defer cancel()
	machine := ""
	if m.cfg.edge != nil {
		machine = m.machineID
	}
	answer, err := historicalMailCustody(ctx, m.cfg.client, machine, bus.ControllerHistoricalMailRequest{
		SessionID: sessionID, StreamID: streamID, Sequence: msg.StreamSeq, Quarantined: true, ConsumerSequence: msg.ConsumerSeq,
		ConsumerName: msg.ConsumerName, ConsumerCreatedAt: new(run.consumerCreated), ConsumerDeliveries: msg.BrokerDeliveries,
	})
	if err != nil || !historicalCustodySettlesOriginal(answer) {
		if m.logger != nil {
			m.logger.Warn("listener kept an unclassified historical Dispatch copy owed because custody or its position could not be confirmed",
				slog.String("session_id", sessionID), slog.Uint64("sequence", msg.StreamSeq), slog.Any("error", err))
		}
		return frameGivesBack()
	}
	return frameDrops(withheldHistoricalMail)
}

func markHistoricalRelayMail(verdict frameVerdict, raw []byte) frameVerdict {
	var projected map[string]json.RawMessage
	if err := json.Unmarshal(verdict.data(raw), &projected); err != nil || projected == nil {
		return frameGivesBack()
	}
	projected["dispatch_deliberate"] = json.RawMessage(`true`)
	data, err := json.Marshal(projected)
	if err != nil {
		return frameGivesBack()
	}
	item, err := listenerwire.DecodeDeliveryEnvelope(data)
	if err != nil || item.Source != "dispatch" || item.DispatchDeliveryClass() != contracts.ControllerDeliveryDeliberate {
		return frameGivesBack()
	}
	verdict.projected = new(json.RawMessage(data))
	return verdict
}

func historicalStoredDirectMail(stored bus.StoredMessage) (bus.HistoricalDispatchMail, bool) {
	var header nats.Header
	if len(stored.HeaderBlock) > 0 {
		header, _ = nats.DecodeHeadersMsg(stored.HeaderBlock)
	}
	mail, historical, _ := bus.ReadHistoricalDispatchMail(stored.Subject, stored.Data, header)
	return mail, historical
}

func owesHistoricalCustody(message deliveryMessage, sessionID string) bool {
	if addressed, direct := bus.HistoricalDirectMailboxSession(message.subject); !direct || addressed != sessionID {
		return false
	}
	var header nats.Header
	if message.msg != nil {
		header = message.msg.Header
	}
	mail, historical, _ := bus.ReadHistoricalDispatchMail(message.subject, message.frame.Data(), header)
	return historical && !mail.Deliberate
}

func recordHistoricalStoredMail(ctx context.Context, client *bus.Client, request bus.ControllerHistoricalMailRequest) (bus.ControllerHistoricalMailAnswer, error) {
	ctx, cancel := context.WithTimeout(ctx, bus.PublishBound)
	defer cancel()
	stream, err := client.HistoricalMailStreamFromLeader(ctx)
	if err != nil {
		return bus.ControllerHistoricalMailAnswer{}, err
	}
	request.StreamID, request.Quarantined = stream.ID, true
	answer, err := historicalMailCustody(ctx, client, "", request)
	if err != nil {
		return answer, err
	}
	if !answer.Recorded {
		return answer, errors.New("Dispatch did not confirm durable custody for the historical copy")
	}
	return answer, nil
}

func historicalCustodySettlesOriginal(answer bus.ControllerHistoricalMailAnswer) bool {
	return answer.Recorded && (answer.Quarantined || answer.Settled || answer.DeliveredSequence != 0)
}
