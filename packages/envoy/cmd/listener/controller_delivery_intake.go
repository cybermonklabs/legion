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

func edgeControllerState(ctx context.Context, client *bus.Client, sessions *session.SessionRegistry, machine string, data []byte) bus.ControllerDeliveryAnswer {
	var request bus.ControllerDeliveryStateRequest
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

func (m *sessionRelays) controllerDeliveryFrame(ctx context.Context, sessionID string, msg bus.SessionMessage) frameVerdict {
	epoch := msg.Header.Get(bus.ControllerDeliveryEpochHeader)
	if epoch == "" {
		return framePasses()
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
	if m.cfg.edge != nil {
		return frameGivesBack()
	}
	var item contracts.Envelope
	if err := json.Unmarshal(msg.Data, &item); err != nil {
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
