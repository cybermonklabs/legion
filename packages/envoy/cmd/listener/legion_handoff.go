package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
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
	envelope          contracts.Envelope
	session           string
	roleToken         string
	stampSender       bool
	reduceSender      func(*contracts.EnvelopeSender, string) *contracts.EnvelopeSender
	checkFinishedBody func(contracts.Envelope) error
	optedOut          bool
	mustRead          bool
	confirmMiss       func() bool
	read              *legionEntryRead
	hold              *privateHold
	msgID             string
	unseen            error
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
	if target.mustRead {
		if unread := cmp.Or(err, h.agents.unread()); unread != nil {
			return nil, fmt.Errorf("%w: %w", errLegionEntryUnread, unread)
		}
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
	case err != nil && target.mustRead:
		return nil, fmt.Errorf("read whether session %s, the target's Legion agent, still runs: %w", agent.SessionID, err)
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
	handoff.subject = subject
	msgID := "legion.handoff." + bus.MsgIDKey(handoff.Envelope).String() + ":" + subject
	if target.msgID != "" {
		lane := bus.ExceptionTopicPrefix + target.envelope.Topic
		if h.client.UndeployedRefusal(ctx, lane) == nil {
			ack, err := publishPastInProcess(ctx, clock.Real(), func() (bus.StoredAck, error) {
				seq, found, err := h.client.StoredUnderID(ctx, lane, msgID)
				return bus.StoredAck{Sequence: seq, Duplicate: found}, err
			})
			if err != nil {
				return nil, fmt.Errorf("%w: %w", errKeyedLookupFailed, err)
			}
			if ack.Duplicate {
				handoff.ack = bus.StoredAck{Sequence: ack.Sequence, Duplicate: true}
				return &handoff, nil
			}
			msgID = target.msgID
		}
	}
	if target.stampSender {
		handoff.Envelope.Sender = senderStamp(ctx, clock.Real(), h.registry, h.sessions, handoff.Envelope.SourceSession, contracts.SubjectProjects(subject)...)
		if target.checkFinishedBody != nil {
			if err := target.checkFinishedBody(handoff.Envelope); err != nil {
				return nil, err
			}
		}
	} else if target.reduceSender != nil {
		handoff.Envelope.Sender = target.reduceSender(handoff.Envelope.Sender, subject)
	}
	data, err := json.Marshal(handoff.LegionHandoff)
	if err != nil {
		return nil, fmt.Errorf("encode legion hand-off: %w", err)
	}
	retain := h.retain
	if retain == nil {
		retain = h.client.PublishRetained
	}
	ack, err := publishPastInProcess(ctx, clock.Real(), func() (bus.StoredAck, error) {
		return retain(ctx, subject, data, msgID)
	})
	if err != nil {
		return nil, &handoffFailed{handoff: &handoff, err: fmt.Errorf("publish legion hand-off to %s: %w", subject, err)}
	}
	handoff.ack = ack
	h.logger.Info("listener handed a message to its legion daemon",
		slog.String("session_id", agent.SessionID), slog.String("topic", handoff.OriginalTopic), slog.String("event_id", handoff.Envelope.EventID), slog.String("subject", subject),
		slog.Bool("duplicate", handoff.ack.Duplicate))
	return &handoff, nil
}

type handoffFailed struct {
	handoff *legionHandedOff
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

func (h *legionHandoff) handOffForRequest(ctx context.Context, target legionHandoffTarget, record *requestRecord, sender requestSender, item *contracts.Envelope) (handed *legionHandedOff, repeat *keyedRepeat, err error) {
	target.envelope = *item
	handed, err = h.handOffToLegion(ctx, target)
	if err != nil {
		if !errors.Is(err, errKeyedLookupFailed) {
			record.charge.published(bus.StoredAck{}, err)
		}
		return nil, nil, err
	}
	if handed == nil {
		return nil, nil, nil
	}
	record.charge.published(handed.ack, nil)
	if repeat, err = answerHandedOff(ctx, h.client, sender, handed, item, target.msgID != ""); err != nil {
		return nil, nil, &handoffFailed{handoff: handed, err: err}
	}
	if repeat != nil {
		return nil, repeat, nil
	}
	return handed, nil, nil
}

func (h *legionHandoff) handOffSend(ctx context.Context, w http.ResponseWriter, logger *logging.Logger, record *requestRecord, sender requestSender, item *contracts.Envelope, target legionHandoffTarget) (handed *legionHandedOff, repeat *keyedRepeat, answered bool) {
	handed, repeat, err := h.handOffForRequest(ctx, target, record, sender, item)
	switch {
	case err == nil:
		return handed, repeat, false
	case errors.Is(err, errLegionEntryUnread):
		logger.Warn("listener could not read a send target's Legion agent registry entry for a broker token the private rule holds; the send is answered 503 with nothing stored, handed off or woken",
			slog.String("target_session", target.session), slog.String("error", err.Error()))
		code := listenerwire.CodeBusUnanswered
		if errors.Is(err, errLegionRegistryNotOpen) {
			code = listenerwire.CodeLegionRegistryUnavailable
		}
		w.Header().Set("Retry-After", "1")
		record.refuseWith(w, http.StatusServiceUnavailable, outcomeBusUnavailable,
			listenerwire.APIError{Code: code, Error: fmt.Sprintf("%s: %s", busUnansweredPrefix, errLegionEntryUnread)})
	default:
		record.refuseBusUnavailable(w, err)
	}
	return nil, nil, true
}

func handoffSendResponse(item contracts.Envelope, expectsReply json.RawMessage, recipient string, duplicate bool) listenerwire.SendResponse {
	return listenerwire.SendResponse{
		Envelope:       item,
		ExpectsReply:   expectsReplyAnswer(expectsReply, item.ExpectsReply),
		Recipient:      recipient,
		RecipientState: session.Gone,
		Duplicate:      duplicate,
	}
}

func storedHandoffRecipient(ctx context.Context, d *listenerDeps, scope *edgeScope, hold *privateHold, item contracts.Envelope, handed *legionHandedOff) (recipient string, answers bool) {
	if handed.TargetSession != agentSubjectSession(item.Topic) {
		return shownHandoffRecipient(ctx, d, scope, hold, handed), true
	}
	readCtx, cancel := clock.WithShownTimeout(d.clk(), ctx, sendRequestBound(roleHolderReadTimeout))
	defer cancel()
	if !handoffAgentShows(readCtx, d, scope, hold, handed) {
		return "", false
	}
	return handed.TargetSession, true
}

func shownHandoffRecipient(ctx context.Context, d *listenerDeps, scope *edgeScope, hold *privateHold, handed *legionHandedOff) string {
	readCtx, cancel := clock.WithShownTimeout(d.clk(), ctx, sendRequestBound(roleHolderReadTimeout))
	defer cancel()
	shown, err := sessionShown(readCtx, d, scope, hold, handed.TargetSession)
	if err != nil || !shown || !handoffAgentShows(readCtx, d, scope, hold, handed) {
		return ""
	}
	return handed.TargetSession
}

func handoffAgentShows(ctx context.Context, d *listenerDeps, scope *edgeScope, hold *privateHold, handed *legionHandedOff) bool {
	agent, named := handed.agent()
	if scope != nil {
		shown, err := scope.showsAgentConfirmed(ctx, d.sessions, agent)
		return err == nil && shown
	}
	if !hold.mayHide() {
		return true
	}
	return named && hold.agentRefusal(agent) == nil
}

func (h *legionHandedOff) agent() (legionagents.Entry, bool) {
	project, issue := legionagents.RoleTokenParts(h.RoleToken)
	if project == "" || project != h.Project || h.subject != listenerwire.LegionHandoffSubject(h.Project, h.TargetSession) {
		return legionagents.Entry{}, false
	}
	return legionagents.Entry{SessionID: h.TargetSession, LegionProject: h.Project, Issue: issue, RoleToken: h.RoleToken}, true
}

func answerHandedOff(ctx context.Context, reader copyReader, sender requestSender, handed *legionHandedOff, item *contracts.Envelope, keyed bool) (*keyedRepeat, error) {
	if !handed.ack.Duplicate {
		*item = sender.authorization.envelope(handed.Envelope)
		return nil, nil
	}
	return handed.repeat(ctx, reader, keyed)
}

func (h *legionHandedOff) repeat(ctx context.Context, reader copyReader, keyed bool) (*keyedRepeat, error) {
	var repeat *keyedRepeat
	var err error
	if keyed {
		repeat, err = readKeyedCopy(ctx, reader, h.Envelope, h.ack.Sequence)
	} else {
		repeat, err = readRetainedHandoff(ctx, reader, h.subject, h.Envelope, h.ack.Sequence)
	}
	if err != nil {
		if h.ack.Resent {
			err = mayBeOwnUnread{err}
		}
		return nil, err
	}
	return repeat, nil
}

func readRetainedHandoff(ctx context.Context, reader storedReader, subject string, item contracts.Envelope, seq uint64) (*keyedRepeat, error) {
	stored, err := storedMessageOn(ctx, reader, subject, seq)
	if err != nil {
		if !errors.Is(err, errStoredCopyRefused) {
			err = fmt.Errorf("%w: %w", errStoredCopyUnread, err)
		}
		return nil, err
	}
	handoff, err := readStoredHandoff(stored, seq, item.DedupeKey)
	if err != nil {
		return nil, err
	}
	return storedHandoffRepeat(handoff, subject, seq), nil
}

func (h *legionHandoff) answeringAgent(ctx context.Context, target legionHandoffTarget) (entry *legionagents.Entry, answers bool, err error) {
	agents := h.agents.store()
	if agents == nil {
		if target.read != nil && !target.read.made {
			*target.read = legionEntryRead{made: true, err: errLegionRegistryNotOpen}
		}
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
	read := h.judgedEntry(ctx, agents, target)
	if read.unseen != nil || errors.Is(read.err, legionagents.ErrNotFound) || errors.Is(read.err, legionagents.ErrInvalid) {
		return nil, false, nil
	}
	if read.err != nil {
		return nil, false, read.err
	}
	if !workflowRoleToken(read.entry.RoleToken) {
		return read.entry, false, nil
	}
	answers, err = legionProjectAnswers(ctx, agents, read.entry.LegionProject)
	return read.entry, answers, err
}

func (h *legionHandoff) judgedEntry(ctx context.Context, agents *legionagents.Store, target legionHandoffTarget) legionEntryRead {
	if target.read != nil && target.read.made {
		return *target.read
	}
	agent, err := agents.Entry(ctx, target.session)
	read := entryRead(agent, err)
	if err == nil || errors.Is(err, legionagents.ErrMalformedRecord) {
		if unseen := cmp.Or(target.unseen, target.hold.agentRefusal(agent)); unseen != nil {
			if errors.Is(unseen, errHidden) {
				warnMalformedEntryHidden(h.logger, target.session, err)
			}
			read = legionEntryRead{made: true, unseen: unseen}
		}
	}
	if target.read != nil {
		*target.read = read
	}
	return read
}

func (h *legionHandoff) agentEntry(ctx context.Context, sessionID string, hold *privateHold) legionEntryRead {
	if h == nil {
		return legionEntryRead{}
	}
	agents := h.agents.store()
	if agents == nil {
		return legionEntryRead{made: true, err: errLegionRegistryNotOpen}
	}
	ctx, cancel := clock.WithShownTimeout(h.clk(), ctx, legionRegistryReadBound())
	defer cancel()
	return h.judgedEntry(ctx, agents, legionHandoffTarget{session: sessionID, hold: hold})
}

func (h *legionHandoff) handsOffSession(ctx context.Context, sessionID string, sought soughtSession, hold *privateHold) (read legionEntryRead, handsOff bool) {
	read, handsOff, err := h.readHandsOff(ctx, sessionID, sought, hold)
	if err != nil && !errors.Is(err, errLegionRegistryNotOpen) {
		h.logger.Warn("listener could not read the legion agent registry for a session lookup's handoff; answering it false",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
	}
	return read, handsOff && err == nil
}

func (h *legionHandoff) readHandsOff(ctx context.Context, sessionID string, sought soughtSession, hold *privateHold) (read legionEntryRead, handsOff bool, err error) {
	target := legionHandoffTarget{session: sessionID, hold: hold, unseen: sought.unseen, read: &read}
	if notGone(sought.state) || !h.mayHandOff(target) {
		return read, false, nil
	}
	_, handsOff, err = h.answeringAgent(ctx, target)
	return read, handsOff, cmp.Or(err, h.agents.unread())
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

func forwardsDispatchEvent(item contracts.Envelope) bool {
	return item.Source == "dispatch" && bus.NamesDispatchEvent(item.SourceEventID) && strings.HasPrefix(item.Topic, contracts.RoleTopicPrefix)
}

func offerAgentDeliveryToLegion(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, attempt dedupe.Attempt) (bool, legionEntryRead) {
	ctx, cancel := clock.WithShownTimeout(cfg.handoffClock(), context.Background(), cfg.handoffWindow())
	defer cancel()
	var read legionEntryRead
	handed, err := cfg.handoff.handOffToLegion(ctx, legionHandoffTarget{
		envelope: item, session: sessionID, read: &read, optedOut: forwardsDispatchEvent(item),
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
			attempt:      attempt,
			metricStatus: "failed",
			log: func(logger *logging.Logger) {
				logger.DeliveryLog(slog.LevelError, "listener legion hand-off failed", sessionID, item.Topic, item.EventID, "failed", slog.String("error", err.Error()))
			},
			settle: settleClear,
		})
		cfg.retryFailed(message, item)
	case handed != nil:
		applyDeliveryOutcome(cfg, item, deliveryOutcome{
			sessionID:    sessionID,
			attempt:      attempt,
			metricStatus: legionHandedOffDeliveryStatus,
			log: func(logger *logging.Logger) {
				logger.DeliveryLog(slog.LevelInfo, "listener agent handed off to its legion daemon", sessionID, item.Topic, item.EventID, legionHandedOffDeliveryStatus,
					slog.String("project", handed.Project), slog.Bool("duplicate", handed.ack.Duplicate))
			},
			settle: settleRecord,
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
