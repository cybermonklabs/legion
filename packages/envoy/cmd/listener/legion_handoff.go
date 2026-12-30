package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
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
	optedOut     bool
	confirmMiss  func() bool
	read         *legionEntryRead
	hold         *privateHold
	unseen       error
	stored       bus.SessionMessage
	token        []sessionScope
}

var errLegionEntryUnread = errors.New("the listener could not read the target's Legion agent registry entry, or the records that say whose agent it stands for")

var errMisplacedEntry = errors.New("the Legion agent registry entry, or the message for its agent, is of a private project that is not the entry's")

func misplacedWhere(private bool, err error) error {
	if err == nil && private {
		return errMisplacedEntry
	}
	return err
}

func (h *legionHandoff) misplaced(ctx context.Context, target legionHandoffTarget, agent legionagents.Entry) error {
	if h.private.nonePrivate() {
		return nil
	}
	project := strings.ToUpper(agent.LegionProject)
	named, err := h.messageMisplaced(target, project)
	if err != nil {
		return err
	}
	ctx, cancel := clock.WithShownTimeout(h.clk(), ctx, legionRegistryReadBound())
	defer cancel()
	known, err := h.agentMisplaced(ctx, agent)
	if err != nil || known || target.roleToken != "" {
		return err
	}
	scopes, err := h.senderScopes(ctx, target)
	if err != nil {
		return err
	}
	if len(scopes) == 0 && !named {
		return misplacedWhere(h.private.othersPrivate(project))
	}
	for _, scope := range scopes {
		if err := misplacedWhere(h.private.anyPrivate(otherProjects(scope.projects, project))); err != nil {
			return err
		}
	}
	return nil
}

func otherProjects(projects []string, project string) []string {
	return slices.DeleteFunc(slices.Clone(projects), func(named string) bool { return named == project })
}

func (h *legionHandoff) messageMisplaced(target legionHandoffTarget, project string) (named bool, err error) {
	message := target.stored
	if message.Subject == "" {
		data, err := json.Marshal(target.envelope)
		if err != nil {
			return false, err
		}
		message = bus.SessionMessage{Subject: target.envelope.Topic, Data: data}
	}
	projects, _, err := privateFrameProjects(messageScope(sessionNamedBy(message.Subject), message))
	if err != nil {
		return false, misplacedWhere(h.private.othersPrivate(project))
	}
	projects = append(projects, contracts.SubjectProjects(target.envelope.Topic)...)
	projects = otherProjects(projects, contracts.NoProject)
	return len(projects) > 0, misplacedWhere(h.private.anyPrivate(otherProjects(projects, project)))
}

func (h *legionHandoff) agentMisplaced(ctx context.Context, agent legionagents.Entry) (known bool, err error) {
	if h.private.nonePrivate() {
		return false, nil
	}
	scopes, err := h.knownScopes(ctx, agent.SessionID)
	if err != nil {
		return false, err
	}
	for _, scope := range scopes {
		if slices.Contains(scope.projects, strings.ToUpper(agent.LegionProject)) {
			continue
		}
		if err := misplacedWhere(h.private.anyPrivate(scope.projects)); err != nil {
			return true, err
		}
	}
	return len(scopes) > 0, nil
}

func (h *legionHandoff) senderScopes(ctx context.Context, target legionHandoffTarget) ([]sessionScope, error) {
	sender := target.envelope.SourceSession
	if contracts.IsLegionDaemonSession(sender) {
		return []sessionScope{{projects: []string{strings.TrimPrefix(sender, contracts.LegionDaemonSessionPrefix)}, token: tokenNames}}, nil
	}
	if owner, alias := contracts.TaskSubagentOwner(sender); alias {
		sender = owner
	}
	if sender != "" {
		if scopes, err := h.knownScopes(ctx, sender); err != nil || len(scopes) > 0 {
			return scopes, err
		}
	}
	return target.token, nil
}

func (h *legionHandoff) knownScopes(ctx context.Context, sessionID string) ([]sessionScope, error) {
	var scopes []sessionScope
	var err error
	if h.known == nil {
		var entry session.SessionEntry
		entry, _, err = h.sessions.StoredByWriter(ctx, sessionID)
		scopes = []sessionScope{entryScope(entry)}
	} else {
		scopes, err = recordedScopes(ctx, h.sessions, h.known, sessionID)
	}
	if errors.Is(err, bus.ErrInvalidKey) {
		return nil, nil
	}
	return slices.DeleteFunc(scopes, func(scope sessionScope) bool { return !scope.known() }), err
}

type legionHandoff struct {
	client   *bus.Client
	registry *store.Registry
	sessions *session.SessionRegistry
	known    *session.KnownSessions
	private  *privateProjects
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
	if errors.Is(err, errLegionEntryUnread) {
		return nil, err
	}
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
	if target.session != "" {
		if err := h.misplaced(ctx, target, *agent); err != nil {
			if target.read != nil {
				*target.read = entryRead(legionagents.Entry{}, err)
			}
			if !errors.Is(err, errMisplacedEntry) {
				return nil, fmt.Errorf("%w: %w", errLegionEntryUnread, err)
			}
			h.passedOver(target.envelope, *agent)
			return nil, nil
		}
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

func (h *legionHandoff) passedOver(item contracts.Envelope, agent legionagents.Entry) {
	h.logger.Warn("listener legion hand-off passed over a registry entry of another project than its agent or the message may be of; going on as without the entry",
		slog.String("session_id", agent.SessionID), slog.String("entry_project", agent.LegionProject),
		slog.String("topic", item.Topic), slog.String("event_id", item.EventID))
}

type handoffFailed struct {
	session string
	err     error
}

func (e *handoffFailed) Error() string { return e.err.Error() }

func (e *handoffFailed) Unwrap() error { return e.err }

func (h *legionHandoff) mayHandOff(target legionHandoffTarget) bool {
	return h != nil && !target.optedOut && target.envelope.Source != "envoy" &&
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
	if authorization := mailAuthorizationOf(ctx); authorization != nil {
		if caller, bound := brokerCaller(authorization.request); bound {
			target.token = []sessionScope{{projects: caller.NamedProjects(), token: tokenNames}}
		}
	}
	handed, err = h.handOffToLegion(ctx, target)
	if err != nil {
		record.charge.published(bus.StoredAck{}, err)
		return nil, false, err
	}
	if handed == nil {
		return nil, false, nil
	}
	record.charge.published(handed.ack, nil)
	if duplicate, err = answerHandedOff(ctx, h.client, record, sender, handed, item); err != nil {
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

func answerHandedOff(ctx context.Context, reader copyReader, record *requestRecord, sender requestSender, handed *legionHandedOff, item *contracts.Envelope) (duplicate bool, err error) {
	answered := sender.authorization.envelope(handed.Envelope)
	if !handed.ack.Duplicate {
		*item = answered
		return false, nil
	}
	held, _, err := storedCopy(ctx, handoffCopies{reader}, handed.subject, handed.Envelope, handed.ack.Sequence)
	if err != nil {
		if handed.ack.Resent {
			return false, mayBeOwnUnread{err}
		}
		return false, err
	}
	*item = answered
	return record.answerStored(item, held, sender), nil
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
		if err != nil {
			return nil, false, err
		}
		for _, agent := range held {
			if agent.LegionProject != project {
				h.logger.Warn("listener legion hand-off passed over a role's newest registry entry that names another project than its role token; answering as without one",
					slog.String("role_token", target.roleToken), slog.String("session_id", agent.SessionID),
					slog.String("token_project", project), slog.String("entry_project", agent.LegionProject),
					slog.String("topic", target.envelope.Topic), slog.String("event_id", target.envelope.EventID))
				return nil, false, nil
			}
			err := h.misplaced(ctx, target, agent.LegionAgentEntry)
			if err == nil {
				return &agent.LegionAgentEntry, true, nil
			}
			if !errors.Is(err, errMisplacedEntry) {
				h.logger.Warn("listener could not judge whose agent a role's registry entry stands for; a message to the role is refused with nothing stored, handed off or woken",
					slog.String("role_token", target.roleToken), slog.String("session_id", agent.SessionID),
					slog.String("topic", target.envelope.Topic), slog.String("event_id", target.envelope.EventID), slog.String("error", err.Error()))
				return nil, false, errLegionEntryUnread
			}
			h.passedOver(target.envelope, agent.LegionAgentEntry)
		}
		return nil, false, nil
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
	answers, err = legionProjectAnswers(ctx, agents, agent.LegionProject)
	return &agent, answers, err
}

func (h *legionHandoff) handsOffSession(ctx context.Context, sessionID string, sought soughtSession, hold *privateHold) (read legionEntryRead, handsOff bool) {
	target := legionHandoffTarget{session: sessionID, hold: hold, unseen: sought.unseen, read: &read}
	if notGone(sought.state) || !h.mayHandOff(target) {
		return read, false
	}
	agent, answers, err := h.answeringAgent(ctx, target)
	if err == nil && answers {
		readCtx, cancel := clock.WithShownTimeout(h.clk(), ctx, legionRegistryReadBound())
		_, err = h.agentMisplaced(readCtx, *agent)
		cancel()
	}
	if errors.Is(err, errMisplacedEntry) {
		return read, false
	}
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
		envelope: item, session: sessionID, read: &read, stored: message.stored(),
		reduceSender: func(original *contracts.EnvelopeSender, subject string) *contracts.EnvelopeSender {
			var entry session.SessionEntry
			if original != nil && cfg.private != nil {
				entry, _ = cfg.sessions.Get(original.SessionID)
			}
			return reduceSenderStamp(original, cfg.private.storageHold(contracts.SubjectProjects(subject)), cfg.sessions, cfg.known, entry)
		},
	})
	switch {
	case errors.Is(err, errLegionEntryUnread):
		cfg.logger.DeliveryLog(slog.LevelWarn, "listener could not judge whose agent a legion hand-off is for", sessionID, item.Topic, item.EventID, "handoff_unjudged",
			slog.String("error", err.Error()))
		if cfg.lastTry(message) {
			return false, read
		}
		cfg.deferredUnplaceable.take(message.metadata.Sequence.Stream)
		sendAgentMessageBack(cfg, message, item, sessionID)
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
