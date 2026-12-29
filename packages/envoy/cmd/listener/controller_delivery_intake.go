package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

type edgeControllerDeliveryRequest struct {
	bus.ControllerArchitectReturnRequest
	Operation string `json:"operation,omitempty"`
}

func edgeControllerState(ctx context.Context, client *bus.Client, sessions *session.SessionRegistry, machine string, data []byte) bus.ControllerDeliveryAnswer {
	var request edgeControllerDeliveryRequest
	if err := json.Unmarshal(data, &request); err != nil || request.SessionID == "" {
		return bus.ControllerDeliveryAnswer{Error: "invalid controller delivery state request"}
	}
	entry, written, err := sessions.StoredByWriter(ctx, request.SessionID)
	if err != nil {
		return bus.ControllerDeliveryAnswer{Error: err.Error()}
	}
	if !written || entry.SessionID != request.SessionID || bus.ListenerSpelling(entry.MachineID) != machine {
		return bus.ControllerDeliveryAnswer{Error: "delivery state is available only to the edge that admitted this session"}
	}
	if request.Operation == bus.ControllerDeliveryReturnArchitectOperation && !request.Handover {
		answer, err := client.CallControllerDelivery(ctx, request.Operation, request.ControllerArchitectReturnRequest)
		if err != nil {
			return bus.ControllerDeliveryAnswer{Error: err.Error()}
		}
		return answer
	}
	if request.Operation != "" || request.Handover {
		return bus.ControllerDeliveryAnswer{Error: "invalid edge controller delivery operation"}
	}
	state, err := client.ControllerDeliveryState(ctx, request.SessionID)
	if err != nil {
		return bus.ControllerDeliveryAnswer{Error: err.Error()}
	}
	encoded, _ := json.Marshal(state)
	return bus.ControllerDeliveryAnswer{Value: encoded}
}

func readControllerDeliveryForSession(ctx context.Context, client *bus.Client, sessionID, machineID string, edge bool) (listenerwire.ControllerDeliveryState, error) {
	if !edge {
		return client.ControllerDeliveryState(ctx, sessionID)
	}
	machine := bus.ListenerSpelling(machineID)
	answer, err := client.RequestControllerDeliveryRPC(ctx, bus.EdgeControllerClaimPrefix+bus.EdgeControllerStateProject+"."+machine,
		bus.EdgeControllerClaimReplyPrefix+machine+".", bus.ControllerDeliveryStateRequest{SessionID: sessionID})
	if err != nil {
		return listenerwire.ControllerDeliveryState{}, err
	}
	if answer.Error != "" {
		return listenerwire.ControllerDeliveryState{}, errors.New(answer.Error)
	}
	var state listenerwire.ControllerDeliveryState
	err = json.Unmarshal(answer.Value, &state)
	return state, err
}

func returnControllerArchitectCopy(ctx context.Context, client *bus.Client, machineID string, edge bool, request bus.ControllerArchitectReturnRequest) error {
	if !edge {
		answer, err := bus.ControllerDeliveryRequest[bus.ControllerArchitectReturnAnswer](ctx, client, bus.ControllerDeliveryReturnArchitectOperation, request)
		if err != nil {
			return err
		}
		if !answer.Recorded {
			return errors.New("Dispatch did not record the returned architect copy")
		}
		return nil
	}
	machine := bus.ListenerSpelling(machineID)
	answer, err := client.RequestControllerDeliveryRPC(ctx, bus.EdgeControllerClaimPrefix+bus.EdgeControllerStateProject+"."+machine,
		bus.EdgeControllerClaimReplyPrefix+machine+".", edgeControllerDeliveryRequest{
			ControllerArchitectReturnRequest: request,
			Operation:                        bus.ControllerDeliveryReturnArchitectOperation,
		})
	if err != nil {
		return err
	}
	if answer.Error != "" {
		return errors.New(answer.Error)
	}
	var result bus.ControllerArchitectReturnAnswer
	if err := json.Unmarshal(answer.Value, &result); err != nil {
		return err
	}
	if !result.Recorded {
		return errors.New("Dispatch did not record the returned architect copy")
	}
	return nil
}

func controllerDeliveryIntakeHandler(d *listenerDeps, machineID string, logger *logging.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sessionID := r.PathValue("session")
		if _, valid := bus.SessionConsumerName(sessionID); !valid {
			writeJSONError(w, http.StatusBadRequest, "invalid session id")
			return
		}
		if refusal := sessionNotBound(r, logger, sessionID); refusal != "" {
			writeJSONError(w, http.StatusForbidden, refusal)
			return
		}
		if d.delivery == nil || !d.delivery.controllerDeliveryGate {
			writeJSONError(w, http.StatusServiceUnavailable, "controller delivery state is unavailable")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), bus.PublishBound)
		defer cancel()
		state, err := readControllerDeliveryForSession(ctx, d.client, sessionID, machineID, d.delivery.edge != nil)
		if err != nil || state.Epoch == 0 {
			writeJSONError(w, http.StatusServiceUnavailable, "controller delivery state is unavailable")
			return
		}
		writeJSON(w, http.StatusOK, struct {
			Epoch      string `json:"epoch"`
			Controller bool   `json:"controller"`
			Pending    bool   `json:"pending"`
		}{strconv.FormatUint(state.Epoch, 10), state.Controller, state.Pending})
	}
}

func hasControllerDeliveryPurpose(data []byte) bool {
	var envelope struct {
		Purpose json.RawMessage `json:"controller_delivery"`
	}
	_ = json.Unmarshal(data, &envelope)
	return len(envelope.Purpose) != 0
}

func (m *sessionRelays) controllerDeliveryFrame(ctx context.Context, sessionID, streamID string, msg bus.SessionMessage) frameVerdict {
	epoch := msg.Header.Get(bus.ControllerDeliveryEpochHeader)
	if epoch == "" && !hasControllerDeliveryPurpose(msg.Data) {
		return framePasses()
	}
	if epoch == "" {
		return frameGivesBack()
	}
	ctx, cancel := context.WithTimeout(ctx, bus.PublishBound)
	defer cancel()
	state, err := readControllerDeliveryForSession(ctx, m.cfg.client, sessionID, m.machineID, m.cfg.edge != nil)
	if err != nil || state.Epoch == 0 || state.Pending {
		return frameGivesBack()
	}
	if !state.Controller && strconv.FormatUint(state.Epoch, 10) == epoch {
		return framePasses()
	}
	var item contracts.Envelope
	if err := json.Unmarshal(msg.Data, &item); err != nil {
		return frameGivesBack()
	}
	if item.ControllerDelivery == bus.ControllerDeliveryArchitect && msg.Subject == contracts.LegacyAgentSubject(sessionID) {
		// Keep the source in JetStream until Dispatch records custody.
		if err := returnControllerArchitectCopy(ctx, m.cfg.client, m.machineID, m.cfg.edge != nil, bus.ControllerArchitectReturnRequest{
			SessionID: sessionID, StreamID: streamID, Sequence: msg.StreamSeq,
		}); err != nil {
			m.logger.Warn("could not return an architect notice refused at controller intake",
				slog.String("session_id", sessionID), slog.Uint64("sequence", msg.StreamSeq), slog.Any("error", err))
			return frameGivesBack()
		}
		return frameDrops("controller_architect_returned")
	}
	if m.cfg.edge != nil {
		return frameGivesBack()
	}
	lane, found := strings.CutPrefix(item.Topic, contracts.RoleTopicPrefix)
	if !found {
		return frameGivesBack()
	}
	claim, err := contracts.RoleClaimOf(lane)
	if err != nil || !bus.IsRoutineDispatchRoleCopy(item, claim.Role) {
		return frameGivesBack()
	}
	stored := bus.StoredMessage{Sequence: msg.StreamSeq, Time: msg.StoredAt, MsgID: msg.Header.Get("Nats-Msg-Id"), Keep: bus.KeepOf(msg.Subject, msg.Header)}
	if err := keepForOrdinaryHolder(ctx, m.cfg, claim.Role, sessionID, stored, item); err != nil {
		m.logger.Warn("could not park a routine notice refused at controller intake",
			slog.String("role", claim.Role), slog.Uint64("sequence", msg.StreamSeq), slog.Any("error", err))
		return frameGivesBack()
	}
	return frameDrops("controller_delivery_epoch")
}
