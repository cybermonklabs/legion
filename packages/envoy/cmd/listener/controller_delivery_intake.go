package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

type edgeControllerDeliveryRequest struct {
	bus.ControllerArchitectReturnRequest
	Operation          string     `json:"operation,omitempty"`
	Quarantined        bool       `json:"quarantined,omitempty"`
	ConsumerSequence   uint64     `json:"consumer_sequence,omitempty"`
	ConsumerName       string     `json:"consumer_name,omitempty"`
	ConsumerCreatedAt  *time.Time `json:"consumer_created_at,omitempty"`
	ConsumerDeliveries uint64     `json:"consumer_deliveries,omitempty"`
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
	if request.Operation == bus.ControllerHistoricalMailOperation {
		if request.Handover || request.PrivacyDenied || !request.Quarantined || request.ConsumerSequence == 0 {
			return bus.ControllerDeliveryAnswer{Error: "historical mail custody requires this session's consumer delivery"}
		}
		answer, err := client.CallControllerDelivery(ctx, request.Operation, bus.ControllerHistoricalMailRequest{
			SessionID: request.SessionID, StreamID: request.StreamID, Sequence: request.Sequence,
			Quarantined: true, ConsumerSequence: request.ConsumerSequence,
			ConsumerName: request.ConsumerName, ConsumerCreatedAt: request.ConsumerCreatedAt, ConsumerDeliveries: request.ConsumerDeliveries,
		})
		if err != nil {
			return bus.ControllerDeliveryAnswer{Error: err.Error()}
		}
		return answer
	}
	if !request.Handover && (request.Operation == bus.ControllerDeliveryReturnArchitectOperation ||
		(!request.PrivacyDenied && (request.Operation == bus.ControllerDeliveryAcceptArchitectOperation ||
			request.Operation == bus.ControllerDeliveryArchitectDispositionOperation ||
			request.Operation == bus.ControllerHistoricalMailTakenOperation))) {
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
	result, err := callArchitectDelivery[bus.ControllerArchitectReturnAnswer](ctx, client, machineID, edge,
		bus.ControllerDeliveryReturnArchitectOperation, request)
	if err != nil {
		return err
	}
	if !result.Recorded {
		return errors.New("Dispatch did not record the returned architect copy")
	}
	return nil
}

func callArchitectDelivery[T any](ctx context.Context, client *bus.Client, machineID string, edge bool,
	operation string, request bus.ControllerArchitectReturnRequest,
) (T, error) {
	if !edge {
		return bus.ControllerDeliveryRequest[T](ctx, client, operation, request)
	}
	var result T
	machine := bus.ListenerSpelling(machineID)
	answer, err := client.RequestControllerDeliveryRPC(ctx, bus.EdgeControllerClaimPrefix+bus.EdgeControllerStateProject+"."+machine,
		bus.EdgeControllerClaimReplyPrefix+machine+".", edgeControllerDeliveryRequest{
			ControllerArchitectReturnRequest: request,
			Operation:                        operation,
		})
	if err != nil {
		return result, err
	}
	if answer.Error != "" {
		return result, errors.New(answer.Error)
	}
	err = json.Unmarshal(answer.Value, &result)
	return result, err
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

func (m *sessionRelays) controllerDeliveryFrame(ctx context.Context, sessionID, streamID string, msg bus.SessionMessage) frameVerdict {
	epoch := msg.Header.Get(bus.ControllerDeliveryEpochHeader)
	item, err := listenerwire.DecodeDeliveryEnvelope(msg.Data)
	if err != nil {
		if item.ValidateDispatchDeliveryClass() != nil || epoch != "" || bus.RequiresControllerDeliveryClass(msg.Subject, item) {
			return frameGivesBack()
		}
		return framePasses()
	}
	if isOriginSizeNotice(sessionID, msg, item) {
		if m.cfg.controllerDeliveryGate && item.DispatchDeliveryClass() == contracts.ControllerDeliveryRoutine && epoch != "" {
			if verdict := m.ordinaryControllerDeliveryFrame(ctx, sessionID, streamID, msg, item, epoch); verdict.action == framePass {
				return verdict
			}
		}
		return frameDrops("origin_size_notice_refused")
	}
	if isKeptRoleDeadLetter(sessionID, msg, item) {
		return m.ordinaryNoticeFrame(ctx, sessionID, item.DispatchDeliveryClass(), epoch, "kept_role_dead_letter_refused")
	}
	if isHandoverPendingNotice(sessionID, msg.Subject, msg.Header.Get(nats.MsgIdHdr), item) {
		return m.ordinaryNoticeFrame(ctx, sessionID, item.DispatchDeliveryClass(), epoch, "handover_pending_notice_refused")
	}
	switch item.DispatchDeliveryClass() {
	case "":
		if epoch == "" && !bus.RequiresControllerDeliveryClass(msg.Subject, item) {
			if m.cfg.controllerDeliveryGate && !isSentToTheSession(sessionID, msg.Subject, item) {
				return m.interestCopyFrame(sessionID, msg.Subject)
			}
			return framePasses()
		}
	case contracts.ControllerDeliveryDeliberate:
		if epoch == "" {
			return framePasses()
		}
	case contracts.ControllerDeliveryRoutine, contracts.ControllerDeliverySearch, contracts.ControllerDeliveryArchitect:
		return m.ordinaryControllerDeliveryFrame(ctx, sessionID, streamID, msg, item, epoch)
	}
	if m.logger != nil {
		m.logger.Warn("controller delivery intake refused a copy",
			slog.String("session_id", sessionID), slog.Uint64("sequence", msg.StreamSeq),
			slog.Any("error", bus.ControllerDeliveryClassError(msg.Subject, item)))
	}
	return frameGivesBack()
}

const controllerInterestCopyRefused = "controller_interest_copy_refused"

func isSentToTheSession(sessionID, subject string, item contracts.Envelope) bool {
	if _, feed := bus.ControllerFeedOf(item); feed || isSecretRequestWake(subject, item) {
		return true
	}
	if form, ok := contracts.PerSessionFormOf(subject); ok {
		return form.Kind == contracts.PerSessionFormNotice && form.Session == sessionID
	}
	return strings.HasPrefix(subject, contracts.AgentTopicPrefix) && agentSubjectSession(subject) == sessionID
}

func (m *sessionRelays) interestCopyFrame(sessionID, subject string) frameVerdict {
	held, err := m.cfg.registry.RolesHeldBy(sessionID)
	if err != nil {
		return frameGivesBack()
	}
	addressed, controller := addressedRole(subject), false
	for _, role := range held {
		if role == addressed {
			return framePasses()
		}
		if _, lane := bus.ControllerNoticeLane(role); lane {
			controller = true
		}
	}
	if controller {
		return frameDrops(controllerInterestCopyRefused)
	}
	return framePasses()
}

func addressedRole(subject string) string {
	name, lane := bus.ControllerNoticeRole(subject)
	if !lane {
		if name, lane = strings.CutPrefix(subject, contracts.RoleTopicPrefix); !lane {
			return ""
		}
	}
	claim, err := contracts.RoleClaimOf(name)
	if err != nil {
		return ""
	}
	return claim.Key
}

func isSecretRequestWake(subject string, item contracts.Envelope) bool {
	if form, ok := contracts.PerSessionFormOf(subject); ok && form.Kind == contracts.PerSessionFormBrokerWake {
		return true
	}
	var payload struct {
		Type string `json:"type"`
	}
	return item.Source == "envoy" && json.Unmarshal([]byte(item.Payload), &payload) == nil && payload.Type == "secret-request"
}

func isOriginSizeNotice(sessionID string, msg bus.SessionMessage, item contracts.Envelope) bool {
	if identifiedSessionNotice(sessionID, msg.Subject, msg.Header.Get("Nats-Msg-Id"), item) {
		return originSizeText(item)
	}
	if item.Source != "envoy" || item.SourceSession != "" || item.Role != "" ||
		msg.Subject != contracts.LegacyAgentSubject(sessionID) || item.Topic != msg.Subject {
		return false
	}
	if digest, ok := strings.CutPrefix(item.DedupeKey, originSizeNoticeKeyPrefix); ok {
		return isOriginSizeDigest(digest) && item.EventID == id.Keyed(item.DedupeKey)
	}
	digest, handed := strings.CutPrefix(item.DedupeKey, contracts.TakeoverKeyPrefix)
	if !handed || !isOriginSizeDigest(digest) || !isOriginSizeDigest(item.EventID) ||
		msg.Header.Get("Nats-Msg-Id") != handedOverMsgID(sessionID, item.EventID) {
		return false
	}
	return originSizeText(item)
}

func originSizeText(item contracts.Envelope) bool {
	lines := strings.SplitN(item.Payload, "\n", 4)
	return len(lines) == 4 && lines[1] == "The event ID of the message is "+item.SourceEventID+"." &&
		(lines[2] == originSizeNoticeExplanation || lines[2] == outgrownCopyNoticeExplanation) &&
		strings.HasSuffix(item.PayloadSummary, ": it is too large for the message bus.")
}

func isKeptRoleDeadLetter(sessionID string, msg bus.SessionMessage, item contracts.Envelope) bool {
	if !strings.HasPrefix(item.PayloadSummary, "Envoy dropped your message to role ") {
		return false
	}
	messageID := msg.Header.Get("Nats-Msg-Id")
	if identifiedSessionNotice(sessionID, msg.Subject, messageID, item) {
		return true
	}
	if item.Source != "envoy" || item.SourceSession != "" || item.Role != "" ||
		msg.Subject != contracts.LegacyAgentSubject(sessionID) || item.Topic != msg.Subject {
		return false
	}
	if strings.HasPrefix(messageID, deadLetterKeyPrefix) && item.EventID == id.Keyed(messageID) {
		return strings.HasPrefix(item.DedupeKey, deadLetterKeyPrefix)
	}
	digest, handed := strings.CutPrefix(item.DedupeKey, contracts.TakeoverKeyPrefix)
	return handed && isOriginSizeDigest(digest) && isOriginSizeDigest(item.EventID) &&
		messageID == handedOverMsgID(sessionID, item.EventID) &&
		strings.HasPrefix(item.Payload, "Envoy dropped a message that you published to role ")
}

func (m *sessionRelays) ordinaryNoticeFrame(ctx context.Context, sessionID, class, epoch, refused string) frameVerdict {
	if epoch == "" && class != "" || epoch != "" && class != contracts.ControllerDeliveryRoutine {
		return frameDrops(refused)
	}
	_, verdict := m.ordinaryNoticeAdmission(ctx, sessionID, epoch, refused)
	return verdict
}

func (m *sessionRelays) ordinaryNoticeAdmission(ctx context.Context, sessionID, epoch, refused string) (uint64, frameVerdict) {
	ctx, cancel := context.WithTimeout(ctx, bus.PublishBound)
	defer cancel()
	if epoch == "" && !m.cfg.controllerDeliveryGate {
		controllers, err := roles.NewBuckets(m.cfg.client, roles.Windows{}).ReadControllerHolders(ctx)
		if err != nil {
			return 0, frameGivesBack()
		}
		if _, controller := controllers[sessionID]; controller {
			return 0, frameDrops(refused)
		}
		return 0, framePasses()
	}
	state, err := readControllerDeliveryForSession(ctx, m.cfg.client, sessionID, m.machineID, m.cfg.edge != nil)
	if err != nil || state.Epoch == 0 || state.Pending {
		return 0, frameGivesBack()
	}
	if state.Controller || epoch != "" && strconv.FormatUint(state.Epoch, 10) != epoch {
		return 0, frameDrops(refused)
	}
	return state.Epoch, framePasses()
}

func isOriginSizeDigest(digest string) bool {
	if len(digest) != 32 || digest != strings.ToLower(digest) {
		return false
	}
	_, err := hex.DecodeString(digest)
	return err == nil
}

func (m *sessionRelays) ordinaryControllerDeliveryFrame(
	ctx context.Context, sessionID, streamID string, msg bus.SessionMessage, item contracts.Envelope, epoch string,
) frameVerdict {
	if epoch == "" && item.ControllerDelivery != contracts.ControllerDeliveryArchitect {
		return frameGivesBack()
	}
	ctx, cancel := context.WithTimeout(ctx, bus.PublishBound)
	defer cancel()
	if epoch != "" {
		state, err := readControllerDeliveryForSession(ctx, m.cfg.client, sessionID, m.machineID, m.cfg.edge != nil)
		if err != nil || state.Epoch == 0 || state.Pending {
			return frameGivesBack()
		}
		if !state.Controller && strconv.FormatUint(state.Epoch, 10) == epoch {
			if item.ControllerDelivery == contracts.ControllerDeliveryArchitect {
				return m.unsettledArchitectFrame(ctx, sessionID, streamID, msg)
			}
			return framePasses()
		}
	}
	if item.ControllerDelivery == contracts.ControllerDeliveryArchitect && sessionCopySubject(msg.Subject, sessionID) {
		if streamID == "" || msg.StreamSeq == 0 {
			return frameGivesBack()
		}
		if err := returnControllerArchitectCopy(ctx, m.cfg.client, m.machineID, m.cfg.edge != nil, bus.ControllerArchitectReturnRequest{
			SessionID: sessionID, StreamID: streamID, Sequence: msg.StreamSeq,
		}); err != nil {
			m.logger.Warn("could not return an architect notice refused at controller intake",
				slog.String("session_id", sessionID), slog.Uint64("sequence", msg.StreamSeq), slog.Any("error", err))
			return frameGivesBack()
		}
		return frameDrops("controller_architect_returned")
	}
	if m.cfg.edge != nil || item.Source != "dispatch" || item.ControllerDelivery != contracts.ControllerDeliveryRoutine {
		return frameGivesBack()
	}
	lane, found := strings.CutPrefix(item.Topic, contracts.RoleTopicPrefix)
	if !found {
		return frameGivesBack()
	}
	claim, err := contracts.RoleClaimOf(lane)
	if err != nil {
		return frameGivesBack()
	}
	stored := bus.StoredMessage{Sequence: msg.StreamSeq, Time: msg.StoredAt, MsgID: msg.Header.Get("Nats-Msg-Id"), Keep: bus.KeepOf(msg.Subject, msg.Header)}
	if err := keepForOrdinaryHolder(ctx, m.cfg, claim.Key, sessionID, stored, item); err != nil {
		m.logger.Warn("could not park a routine notice refused at controller intake",
			slog.String("role", claim.Key), slog.Uint64("sequence", msg.StreamSeq), slog.Any("error", err))
		return frameGivesBack()
	}
	wakeKeptRoleDrain(m.cfg, claim.Key)
	return frameDrops("controller_delivery_epoch")
}

func (m *sessionRelays) unsettledArchitectFrame(ctx context.Context, sessionID, streamID string, msg bus.SessionMessage) frameVerdict {
	messageID := msg.Header.Get("Nats-Msg-Id")
	if streamID == "" || msg.StreamSeq == 0 || messageID == "" {
		return frameGivesBack()
	}
	disposition, err := callArchitectDelivery[bus.ControllerArchitectDispositionAnswer](ctx, m.cfg.client,
		m.machineID, m.cfg.edge != nil, bus.ControllerDeliveryArchitectDispositionOperation, bus.ControllerArchitectReturnRequest{
			SessionID: sessionID, StreamID: streamID, Sequence: msg.StreamSeq, MessageID: messageID,
		})
	if err != nil {
		m.logger.Warn("could not read an architect copy's disposition before delivery",
			slog.String("session_id", sessionID), slog.Uint64("sequence", msg.StreamSeq), slog.Any("error", err))
		return frameGivesBack()
	}
	if disposition.Returned || disposition.Accepted {
		return frameDrops("controller_architect_already_settled")
	}
	return framePasses()
}
