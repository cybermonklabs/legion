package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	legionHandoffPrefix = bus.NotificationTopicPrefix + "legion."
	legionHandoffAgents = ".agents."
)

func isLegionHandoffSubject(subject string) bool {
	rest, ok := strings.CutPrefix(subject, legionHandoffPrefix)
	project, sessionID, agents := strings.Cut(rest, legionHandoffAgents)
	return ok && agents && project != "" && sessionID != "" && !strings.Contains(project, ".") && !strings.Contains(sessionID, ".")
}

type legionHandoffTarget struct {
	envelope     contracts.Envelope
	session      string
	roleToken    string
	stampSender  bool
	reduceSender func(*contracts.EnvelopeSender, string) *contracts.EnvelopeSender
	keyedSend    bool
	optedOut     bool
	confirmMiss  func() bool
	read         *legionEntryRead
	hold         *privateHold
	unseen       error
}

var errLegionEntryUnread = errors.New("the listener could not read the target's Legion agent registry entry, which says whose agent it is")

type legionHandoff struct {
	client   *bus.Client
	registry *store.Registry
	sessions *session.SessionRegistry
	agents   *legionAgentRegistry
	logger   *logging.Logger
	clock    clock.Clock
	retain   func(ctx context.Context, subject string, data []byte, msgID string) (bus.StoredAck, error)
}

func (h *legionHandoff) clk() clock.Clock {
	if h.clock == nil {
		return clock.Real()
	}
	return h.clock
}

type legionHandedOff struct {
	listenerwire.LegionHandoff
	subject string
	ack     bus.StoredAck
}

func (h *legionHandoff) handOffToLegion(ctx context.Context, target legionHandoffTarget) (*legionHandedOff, error) {
	handsOff := h.mayHandOff(target)
	if !handsOff && (h == nil || target.hold == nil) {
		return nil, nil
	}
	held := target.hold.mayHide()
	if held && h.agents.store() == nil {
		return nil, fmt.Errorf("%w: %w", errLegionEntryUnread, errLegionRegistryNotOpen)
	}
	agent, answers, err := h.answeringAgent(ctx, target)
	if held && agent == nil && err != nil {
		return nil, fmt.Errorf("%w: %w", errLegionEntryUnread, err)
	}
	if !handsOff {
		return nil, nil
	}
	if err != nil {
		attrs := make([]slog.Attr, 0, 5)
		attrs = append(attrs, slog.String("topic", target.envelope.Topic), slog.String("event_id", target.envelope.EventID), slog.String("error", err.Error()))
		if target.session != "" {
			attrs = append(attrs, slog.String("session_id", target.session))
		}
		if target.roleToken != "" {
			attrs = append(attrs, slog.String("role_token", target.roleToken))
		}
		h.logger.Warn("listener legion hand-off could not read the registry; answering as without one", attrs...)
		return nil, nil
	}
	if agent == nil || !answers {
		return nil, nil
	}
	_, _, err = liveSessionEntry(ctx, h.clk(), h.sessions, agent.SessionID, roleHolderReadBound(), notGone, h.sessions.RefreshFromLeader)
	switch {
	case errors.Is(err, nats.ErrKeyNotFound):
	case err != nil:
		h.logger.Warn("listener legion hand-off could not read the session registry; answering as without one",
			slog.String("session_id", agent.SessionID), slog.String("topic", target.envelope.Topic), slog.String("error", err.Error()))
		return nil, nil
	default:
		return nil, nil
	}
	handoff := legionHandedOff{LegionHandoff: listenerwire.LegionHandoff{
		OriginalTopic: target.envelope.Topic,
		TargetSession: agent.SessionID,
		RoleToken:     agent.RoleToken,
		Project:       agent.LegionProject,
		Envelope:      target.envelope,
	}}
	subject := listenerwire.LegionHandoffSubject(agent.LegionProject, agent.SessionID)
	if target.stampSender {
		handoff.Envelope.Sender = senderStamp(ctx, clock.Real(), h.registry, h.sessions, handoff.Envelope.SourceSession, contracts.SubjectProjects(subject)...)
	} else if target.reduceSender != nil {
		handoff.Envelope.Sender = target.reduceSender(handoff.Envelope.Sender, subject)
	}
	data, err := json.Marshal(handoff.LegionHandoff)
	if err != nil {
		return nil, fmt.Errorf("encode legion hand-off: %w", err)
	}
	msgID := "legion.handoff." + bus.MsgIDKey(handoff.Envelope).String() + ":" + subject
	if target.keyedSend {
		msgID = bus.KeyedMsgID(handoff.Envelope, contracts.LegacyAgentSubject(handoff.TargetSession))
	}
	retain := h.retain
	if retain == nil {
		retain = h.client.PublishRetained
	}
	ack, err := publishPastInProcess(ctx, clock.Real(), func() (bus.StoredAck, error) {
		return retain(ctx, subject, data, msgID)
	})
	if err != nil {
		return nil, &handoffFailed{session: agent.SessionID, err: fmt.Errorf("publish legion hand-off to %s: %w", subject, err)}
	}
	handoff.subject, handoff.ack = subject, ack
	h.logger.Info("listener handed a message to its legion daemon",
		slog.String("session_id", agent.SessionID), slog.String("topic", handoff.OriginalTopic), slog.String("event_id", handoff.Envelope.EventID), slog.String("subject", subject),
		slog.Bool("duplicate", handoff.ack.Duplicate))
	return &handoff, nil
}

type handoffFailed struct {
	session string
	err     error
}

func (e *handoffFailed) Error() string { return e.err.Error() }

func (e *handoffFailed) Unwrap() error { return e.err }

const sessionWakeHandoffScope = "session"

func legionSessionWake(item contracts.Envelope, sessionID string) bool {
	return item.HandoffScope == sessionWakeHandoffScope && sessionWakeAddress(item, sessionID)
}

func sessionWakeAddress(item contracts.Envelope, sessionID string) bool {
	if sessionID == "" || item.Role != "" || item.Source != "agent" || !contracts.IsLegionDaemonSession(item.SourceSession) {
		return false
	}
	key, direct := strings.CutPrefix(item.DedupeKey, contracts.AgentSendDedupeKey(sessionID, ""))
	return direct && (contracts.IsLegionOutboxKey(key) || strings.HasPrefix(key, "legion-answer:"))
}

// The role may have changed since the daemon looked it up. Resolve the
// registered session's own role without marking the mail as transferable.
func (d *listenerDeps) holdsWakeRole(ctx context.Context, sessionID, sender string) (bool, error) {
	if d.legionAgents == nil {
		return false, errLegionRegistryNotOpen
	}
	agents := d.legionAgents.store()
	if agents == nil {
		return false, errLegionRegistryNotOpen
	}
	read, cancel := clock.WithShownTimeout(d.clk(), ctx, legionRegistryReadBound())
	defer cancel()
	agent, err := agents.Entry(read, sessionID)
	if errors.Is(err, legionagents.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	project := strings.TrimPrefix(sender, contracts.LegionDaemonSessionPrefix)
	if agent.LegionProject != legionclaim.ProjectToken(project) || !workflowRoleToken(agent.RoleToken) {
		return false, nil
	}
	holder, _, err := readRoleClaimHolder(ctx, *d.delivery, agent.RoleToken)
	return holder == sessionID, err
}

func (h *legionHandoff) mayHandOff(target legionHandoffTarget) bool {
	return h != nil && !target.optedOut && target.envelope.Source != "envoy" &&
		!legionSessionWake(target.envelope, target.session) &&
		(target.roleToken == "" || workflowRoleToken(target.roleToken))
}

func workflowRoleToken(token string) bool {
	if legionagents.ValidateRoleToken(token) != nil {
		return false
	}
	_, _, _, ok := legionclaim.CutClaimToken(token)
	return ok
}

func (h *legionHandoff) handOffForRequest(ctx context.Context, target legionHandoffTarget, record *requestRecord, sender requestSender, item *contracts.Envelope) (handed *legionHandedOff, duplicate bool, err error) {
	target.envelope = *item
	handed, err = h.handOffToLegion(ctx, target)
	if err != nil {
		record.charge.published(bus.StoredAck{}, err)
		return nil, false, err
	}
	if handed == nil {
		return nil, false, nil
	}
	record.charge.published(handed.ack, nil)
	if duplicate, err = answerHandedOff(ctx, h.client, record, sender, handed, item, target.keyedSend); err != nil {
		return nil, false, &handoffFailed{session: handed.TargetSession, err: err}
	}
	return handed, duplicate, nil
}

func handedOffSendResponse(item contracts.Envelope, expectsReply json.RawMessage, handed *legionHandedOff, duplicate bool) listenerwire.SendResponse {
	return listenerwire.SendResponse{
		Envelope:       item,
		ExpectsReply:   expectsReplyAnswer(expectsReply, item.ExpectsReply),
		Recipient:      handed.TargetSession,
		RecipientState: session.Gone,
		Duplicate:      duplicate,
	}
}

func answerHandedOff(ctx context.Context, reader copyReader, record *requestRecord, sender requestSender, handed *legionHandedOff, item *contracts.Envelope, keyedSend bool) (duplicate bool, err error) {
	answered := sender.authorization.envelope(handed.Envelope)
	if !handed.ack.Duplicate {
		*item = answered
		return false, nil
	}
	subject := handed.subject
	var copies copyReader = handoffCopies{reader}
	if keyedSend {
		subject = contracts.LegacyAgentSubject(handed.TargetSession)
		copies = &keyedSessionSendCopies{copyReader: reader, item: handed.Envelope, session: handed.TargetSession}
	}
	held, _, err := storedCopy(ctx, copies, subject, handed.Envelope, handed.ack.Sequence)
	if err != nil {
		if handed.ack.Resent {
			return false, mayBeOwnUnread{err}
		}
		return false, err
	}
	*item = answered
	return record.answerStored(item, held, sender), nil
}

// A keyed Send and its hand-off compete for one JetStream acknowledgement.
// Only the exact retained hand-off can answer as the session's original copy.
type keyedSessionSendCopies struct {
	copyReader
	item    contracts.Envelope
	session string
	handoff *legionHandedOff
}

func (r *keyedSessionSendCopies) StoredCopyAt(ctx context.Context, seq uint64, subjects ...string) (bus.StoredMessage, error) {
	agent := contracts.LegacyAgentSubject(r.session)
	handoffSubject := listenerwire.LegionHandoffSubject("*", r.session)
	stored, err := r.copyReader.StoredCopyAt(ctx, seq, append(subjects, handoffSubject)...)
	if err != nil || !isLegionHandoffSubject(stored.Subject) || stored.MsgID != bus.KeyedMsgID(r.item, agent) {
		return stored, err
	}
	var handoff listenerwire.LegionHandoff
	if err := json.Unmarshal(stored.Data, &handoff); err != nil {
		return stored, fmt.Errorf("decode the stored Legion hand-off: %w", err)
	}
	if handoff.TargetSession != r.session ||
		sessionNamedBy(handoff.OriginalTopic) != r.session || handoff.Envelope.Topic != handoff.OriginalTopic ||
		handoff.Envelope.Role != "" || handoff.Envelope.DedupeKey != r.item.DedupeKey ||
		stored.Subject != listenerwire.LegionHandoffSubject(handoff.Project, handoff.TargetSession) {
		return stored, errors.New("the retained Legion hand-off does not match the session Send")
	}
	data, err := json.Marshal(handoff.Envelope)
	if err != nil {
		return stored, fmt.Errorf("read the retained Legion hand-off envelope: %w", err)
	}
	r.handoff = &legionHandedOff{LegionHandoff: handoff, subject: stored.Subject}
	stored.Subject, stored.Data = agent, data
	return stored, nil
}

type handoffCopies struct{ copyReader }

func (r handoffCopies) NextStoredMessage(ctx context.Context, subject string, seq uint64) (bus.StoredMessage, error) {
	stored, err := r.copyReader.NextStoredMessage(ctx, subject, seq)
	if err != nil {
		return stored, err
	}
	var handoff struct {
		Envelope json.RawMessage `json:"envelope"`
	}
	_ = json.Unmarshal(stored.Data, &handoff)
	stored.Data = handoff.Envelope
	return stored, nil
}

func (h *legionHandoff) answeringAgent(ctx context.Context, target legionHandoffTarget) (entry *legionagents.Entry, answers bool, err error) {
	agents := h.agents.store()
	if agents == nil {
		return nil, false, nil
	}
	if target.roleToken != "" {
		project, _ := legionagents.RoleTokenParts(target.roleToken)
		readCtx, cancel := clock.WithShownTimeout(h.clk(), ctx, legionRegistryReadBound())
		answers, err := legionProjectAnswers(readCtx, agents, project)
		cancel()
		if err != nil || !answers {
			return nil, false, err
		}
		if target.confirmMiss != nil && !target.confirmMiss() {
			return nil, false, nil
		}
		readCtx, cancel = clock.WithShownTimeout(h.clk(), ctx, legionRegistryReadBound())
		defer cancel()
		held, err := agents.ByRoleToken(readCtx, target.roleToken)
		if err != nil || len(held) == 0 {
			return nil, false, err
		}
		if held[0].LegionProject != project {
			h.logger.Warn("listener legion hand-off passed over a role's newest registry entry that names another project than its role token; answering as without one",
				slog.String("role_token", target.roleToken), slog.String("session_id", held[0].SessionID),
				slog.String("token_project", project), slog.String("entry_project", held[0].LegionProject),
				slog.String("topic", target.envelope.Topic), slog.String("event_id", target.envelope.EventID))
			return nil, false, nil
		}
		return &held[0].LegionAgentEntry, true, nil
	}
	ctx, cancel := clock.WithShownTimeout(h.clk(), ctx, legionRegistryReadBound())
	defer cancel()
	agent, err := agents.Entry(ctx, target.session)
	if err == nil || errors.Is(err, legionagents.ErrMalformedRecord) {
		if unseen := cmp.Or(target.unseen, target.hold.agentRefusal(agent)); unseen != nil {
			if errors.Is(unseen, errHidden) {
				warnMalformedEntryHidden(h.logger, target.session, err)
			}
			if target.read != nil {
				*target.read = legionEntryRead{made: true, unseen: unseen}
			}
			return nil, false, nil
		}
	}
	if target.read != nil {
		*target.read = entryRead(agent, err)
	}
	if errors.Is(err, legionagents.ErrNotFound) || errors.Is(err, legionagents.ErrInvalid) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !workflowRoleToken(agent.RoleToken) {
		return &agent, false, nil
	}
	answers, err = legionProjectAnswers(ctx, agents, agent.LegionProject)
	return &agent, answers, err
}

func (h *legionHandoff) handsOffSession(ctx context.Context, sessionID string, sought soughtSession, hold *privateHold) (read legionEntryRead, handsOff bool) {
	target := legionHandoffTarget{session: sessionID, hold: hold, unseen: sought.unseen, read: &read}
	if notGone(sought.state) || !h.mayHandOff(target) {
		return read, false
	}
	_, answers, err := h.answeringAgent(ctx, target)
	if err != nil {
		h.logger.Warn("listener could not read the legion agent registry for a session lookup's handoff; answering it false",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
		return read, false
	}
	return read, answers
}

func (h *legionHandoff) roleAnswers(ctx context.Context, role string) bool {
	if h == nil || !workflowRoleToken(role) {
		return false
	}
	agents := h.agents.store()
	if agents == nil {
		return false
	}
	project, _ := legionagents.RoleTokenParts(role)
	readCtx, cancel := clock.WithShownTimeout(h.clk(), ctx, legionRegistryReadBound())
	defer cancel()
	answers, err := legionProjectAnswers(readCtx, agents, project)
	if err != nil {
		h.logger.Warn("listener could not read the legion project's answering record for a role lookup's answering; answering it false",
			slog.String("role_token", role), slog.String("error", err.Error()))
		return false
	}
	return answers
}

func legionRegistryReadBound() time.Duration {
	return storeRequestWaitOr(legionagents.ReadTimeout)
}

const legionHandoffGiveUpWindow = 10 * time.Second

func legionHandoffWindow() time.Duration {
	return max(legionHandoffGiveUpWindow, publishAckWait())
}

const legionHandedOffDeliveryStatus = "handed_off"

func offerAgentDeliveryToLegion(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string) (bool, legionEntryRead) {
	ctx, cancel := clock.WithShownTimeout(cfg.handoffClock(), context.Background(), cfg.handoffWindow())
	defer cancel()
	var read legionEntryRead
	handed, err := cfg.handoff.handOffToLegion(ctx, legionHandoffTarget{
		envelope: item, session: sessionID, read: &read,
		reduceSender: func(original *contracts.EnvelopeSender, subject string) *contracts.EnvelopeSender {
			var entry session.SessionEntry
			if original != nil && cfg.private != nil {
				entry, _ = cfg.sessions.Get(original.SessionID)
			}
			return reduceSenderStamp(original, cfg.private.storageHold(contracts.SubjectProjects(subject)), cfg.sessions, cfg.known, entry)
		},
	})
	switch {
	case err != nil:
		applyDeliveryOutcome(cfg, item, deliveryOutcome{
			sessionID:    sessionID,
			metricStatus: "failed",
			log: func(logger *logging.Logger) {
				logger.DeliveryLog(slog.LevelError, "listener legion hand-off failed", sessionID, item.Topic, item.EventID, "failed", slog.String("error", err.Error()))
			},
			clearAttempt: true,
		})
		cfg.retryFailed(message, item)
	case handed != nil:
		applyDeliveryOutcome(cfg, item, deliveryOutcome{
			sessionID:    sessionID,
			metricStatus: legionHandedOffDeliveryStatus,
			log: func(logger *logging.Logger) {
				logger.DeliveryLog(slog.LevelInfo, "listener agent handed off to its legion daemon", sessionID, item.Topic, item.EventID, legionHandedOffDeliveryStatus,
					slog.String("project", handed.Project), slog.Bool("duplicate", handed.ack.Duplicate))
			},
			recordDedupe: true,
		})
		message.finalize(false)
	default:
		return false, read
	}
	return true, read
}

func (cfg listenerDeliveryHandlerConfig) handoffClock() clock.Timeouts {
	if cfg.handoffGiveUpClock == nil {
		return clock.Real()
	}
	return cfg.handoffGiveUpClock
}

func (cfg listenerDeliveryHandlerConfig) handoffWindow() time.Duration {
	if cfg.handoffGiveUpWindow <= 0 {
		return legionHandoffGiveUpWindow
	}
	return cfg.handoffGiveUpWindow
}
