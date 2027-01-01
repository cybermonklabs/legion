package main

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/holdermail"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/rolecaller"
)

const edgeRoleMailRead = 5 * time.Second

type roleServiceCalls struct {
	client                       *bus.Client
	listener, contextID, replies string
	ceiling                      native.CanonicalScope
}

func newRoleServiceCalls(client *bus.Client, machineID string, projects []string) (*roleServiceCalls, error) {
	calls := &roleServiceCalls{client: client, listener: bus.ListenerSpelling(machineID)}
	var err error
	if calls.ceiling, err = natsgrant.RoleListenerScope(machineID, len(projects) == 0, projects); err != nil {
		return nil, err
	}
	if calls.contextID, err = native.ListenerContextID(calls.listener, calls.ceiling); err != nil {
		return nil, err
	}
	calls.replies, err = native.RoleServiceReplyPrefix(native.RoleCallerListener, calls.listener, calls.contextID)
	return calls, err
}

func askRoleService[Q, A any](ctx context.Context, c *roleServiceCalls, verb string, by *native.VerifiedDelegatedCaller, ask Q, encode func(Q) ([]byte, error), decode func([]byte) (A, error)) (answer A, err error) {
	subject, err := native.RoleServiceSubject(verb, native.RoleCallerListener, c.listener, c.contextID)
	if err != nil {
		return answer, err
	}
	authority, err := native.EncodeRoleRequestAuthority(native.RoleRequestAuthority{Ceiling: &c.ceiling, Delegated: by})
	if err != nil {
		return answer, err
	}
	body, err := encode(ask)
	if err != nil {
		return answer, err
	}
	reply, err := c.client.RequestCore(ctx, &nats.Msg{
		Subject: subject, Reply: c.replies + "." + id.New(), Data: body,
		Header: nats.Header{rolecaller.AuthorityHeader: {string(authority)}},
	})
	if err != nil {
		return answer, err
	}
	return decode(reply.Data)
}

func (c *roleServiceCalls) Holders(ctx context.Context, ask native.RoleHoldersRequest) (native.RoleHoldersAnswer, error) {
	return askRoleService(ctx, c, native.RoleHoldersVerb, nil, ask, native.EncodeRoleHoldersRequest, native.DecodeRoleHoldersAnswer)
}

func (c *roleServiceCalls) Catchup(ctx context.Context, by native.VerifiedDelegatedCaller, ask native.RoleCatchupRequest) (native.RoleCatchupAnswer, error) {
	return askRoleService(ctx, c, native.RoleCallVerbCatchup, &by, ask, native.EncodeRoleCatchupRequest, native.DecodeRoleCatchupAnswer)
}

func (c *roleServiceCalls) Receipt(ctx context.Context, by native.VerifiedDelegatedCaller, ask native.RoleReceiptRequest) (native.RoleEndAnswer, error) {
	return askRoleService(ctx, c, native.RoleCallVerbReceipt, &by, ask, native.EncodeRoleReceiptRequest, native.DecodeRoleEndAnswer)
}

func (c *roleServiceCalls) Refuse(ctx context.Context, by native.VerifiedDelegatedCaller, ask native.RoleRefuseRequest) (native.RoleEndAnswer, error) {
	return askRoleService(ctx, c, native.RoleCallVerbRefuse, &by, ask, native.EncodeRoleRefuseRequest, native.DecodeRoleEndAnswer)
}

type holderMail struct {
	reader *holdermail.Reader
	stands *atomic.Bool
	edge   bool
	push   *rolePass
}

type roleMailHost struct {
	cfg      listenerDeliveryHandlerConfig
	projects []string
}

func newRoleMail(cfg listenerDeliveryHandlerConfig, projects []string, met *metrics.Registry) *holderMail {
	calls, err := newRoleServiceCalls(cfg.client, cfg.machineID, projects)
	if err != nil {
		cfg.logger.Error("role mail not taken: this listener's machine id names no caller of the role service, so its sessions get no mail from there", slog.String("error", err.Error()))
		return nil
	}
	return newRoleMailWith(cfg, calls, projects, met)
}

func newRoleMailWith(cfg listenerDeliveryHandlerConfig, service holdermail.Service, projects []string, met *metrics.Registry) *holderMail {
	waits := met.NewCounter("envoy_listener_role_mail_waits_total",
		"Messages of a role that the listener left in the role's mailbox, since it can give them to no holder with today's client: newer_format, which a later listener reads, or too_large for the notifications stream. The role service ends such a message after 72 hours and tells its sender.")
	for _, reason := range []string{holdermail.WaitsNewerFormat, holdermail.WaitsTooLarge} {
		waits.Declare([2]string{"reason", reason})
	}
	return &holderMail{
		stands: newHandOverGauge(met, "envoy_listener_role_mail_subscribed", "the word of the role service that mail waits for a role"),
		edge:   len(projects) > 0,
		reader: holdermail.New(service, roleMailHost{cfg: cfg, projects: projects}, holdermail.Options{
			Clock: cfg.clk(), Logger: cfg.logger.Slog(), Waits: func(reason string) { waits.Inc([2]string{"reason", reason}) },
		}),
	}
}

func (h roleMailHost) Caller(sessionID string) (native.VerifiedDelegatedCaller, bool) {
	entry, err := h.cfg.sessions.Get(sessionID)
	if err != nil || entry.Delivery != session.DeliveryConsumer || entry.MachineID != h.cfg.machineID {
		return native.VerifiedDelegatedCaller{}, false
	}
	return roleCallerOf(sessionID, entry, h.projects, bus.ListenerSpelling(h.cfg.machineID)), true
}

func roleCallerOf(sessionID string, entry session.SessionEntry, within []string, listener string) native.VerifiedDelegatedCaller {
	scope := native.CanonicalScope{Scope: native.RoleScopePublic, Projects: []string{}, OnBehalfOf: native.RoleUnverified}
	if entry.BrokerToken {
		for _, project := range entry.Projects {
			if !slices.Contains(entry.RefusedProjects, project) && (len(within) == 0 || slices.Contains(within, project)) {
				scope.Projects = append(scope.Projects, project)
			}
		}
		if len(scope.Projects) > 0 {
			slices.Sort(scope.Projects)
			scope.Scope, scope.Projects = native.RoleScopeNamed, slices.Compact(scope.Projects)
			scope.OnBehalfOf = native.RoleServiceOnBehalfOf(native.RoleCallerListener, listener)
		}
	}
	return native.VerifiedDelegatedCaller{Kind: native.RoleCallerSession, Identity: sessionID, Session: sessionID, Process: entry.ClientInstanceID, Scope: scope}
}

func roleCopyMsgID(sessionID string, epoch uint64, copyID string) string {
	return contracts.LegacyAgentSubject(sessionID) + ":role-copy:" + strconv.FormatUint(epoch, 10) + ":" + copyID
}

func (h roleMailHost) Store(ctx context.Context, m holdermail.Message) error {
	forward := roleForward{item: m.Item, sessionID: m.Session, holderEpoch: m.Held.HolderEpoch}
	keep := bus.ForwardKeep(m.Copy.OriginSubject, bus.Keep{RoleCopy: m.Copy.Copy})
	_, err := publishPastInProcess(ctx, h.cfg.clk(), func() (bus.StoredAck, error) {
		return h.cfg.keepPublish(ctx, contracts.LegacyAgentSubject(m.Session), forward.forwarded(), roleCopyMsgID(m.Session, m.Held.HolderEpoch, m.Copy.Copy), keep)
	})
	if copyTooLarge(err) {
		return fmt.Errorf("%w: %w", holdermail.ErrTooLarge, err)
	}
	return err
}

func roleGapNotice(sessionID, role string, at time.Time) contracts.Envelope {
	summary := "Messages to your role " + role + " may be missing."
	return contracts.Envelope{
		Source: "envoy", Topic: contracts.LegacyAgentSubject(sessionID), IssuedAt: at.UnixMilli(), PayloadSummary: summary, TraceID: id.New(),
		Payload: strings.Join([]string{
			summary,
			"At " + at.UTC().Format(time.RFC3339) + ", messages to this role ended before a session read them, or were lost.",
			"Read the threads, the issues and the pull requests that you work on again, and do not wait for a message that was sent before that time.",
		}, "\n"),
	}
}

func (h roleMailHost) TellGap(ctx context.Context, sessionID string, held native.HeldRole, at uint64) error {
	path := sessionNoticePath{subject: contracts.LegacyAgentSubject(sessionID), session: sessionID}
	if len(h.projects) == 0 {
		var err error
		if path, err = chooseSessionNoticePath(ctx, h.cfg, sessionID); err != nil {
			return err
		}
	}
	if path.refusal != nil {
		h.cfg.logger.Error("listener cannot tell a session that messages to its role may be missing",
			slog.String("session_id", sessionID), slog.String("role", held.Role), slog.String("error", path.refusal.Error()))
		return nil
	}
	key := strings.Join([]string{"role-gap", sessionID, contracts.RoleClaimKey(held.Project, held.Role), strconv.FormatUint(at, 10)}, "\x00")
	identity := bus.NoticeIdentity{Nonce: id.Keyed(key), EventID: id.Keyed(key + "\x00event"), DedupeKey: bus.PublishDedupePrefix + id.Keyed(key+"\x00key")}
	notice, msgID, err := identifyNotice(roleGapNotice(sessionID, held.Role, time.UnixMilli(int64(at))), identity)
	if err != nil {
		return err
	}
	notice.SourceEventID = notice.EventID
	return path.publish(ctx, h.cfg, notice, msgID)
}

func (h roleMailHost) Refusal(sessionID string, item contracts.Envelope) string {
	entry, err := h.cfg.sessions.Get(sessionID)
	if err != nil || deliveryModeVerdict(sessionID, entry, item.Payload).kind == forwardAllowed {
		return ""
	}
	return native.RefuseKindHostRefused
}

type roleCopy struct {
	held native.HeldRole
	id   string
}

func roleCopyOf(msg bus.SessionMessage, checked copyrules.StoredFrame) (roleCopy, bool) {
	keep := bus.KeepOf(msg.Subject, msg.Header)
	if keep.RoleCopy == "" {
		return roleCopy{}, false
	}
	copied := roleCopy{id: keep.RoleCopy}
	copied.held.Project, copied.held.Role = contracts.ParseRoleClaimKey(checked.Role())
	if epoch := checked.Envelope().HolderEpoch; epoch != nil && *epoch > 0 {
		copied.held.HolderEpoch = uint64(*epoch)
	}
	return copied, true
}

func (m *holderMail) judge(ctx context.Context, sessionID string, copied roleCopy) holdermail.Verdict {
	if m == nil {
		return holdermail.Wait
	}
	return m.reader.Judge(ctx, sessionID, copied.held, copied.id)
}

func (m *holderMail) done(ctx context.Context, sessionID string, copied roleCopy) bool {
	return m != nil && m.reader.Done(ctx, sessionID, copied.held, copied.id)
}

func newRoleMailPush(deps *listenerDeps, mail *holderMail, requests *metrics.Counter, logger *logging.Logger) *rolePass {
	pass := newRolePass(deps, mail.stands, requests, logger)
	pass.subject, pass.name, pass.everyListener = native.RolePassMailSubject, "role mail", true
	pass.takesNone, pass.takes = "asks once a minute which of its sessions hold a role", "hears from the role service that mail waits"
	pass.serve = func(_ *rolePass, msg *nats.Msg, _ time.Time) {
		waiting, err := native.DecodeRolePassMail(msg.Data)
		if err != nil {
			logger.Error("the word that a role's mail waits cannot be read", slog.String("error", err.Error()))
			return
		}
		mail.reader.Push(waiting)
	}
	pass.turnAway = func(*rolePass, *nats.Msg, string, string) {}
	return pass
}

func (m *holderMail) start(deps *listenerDeps, environment func(string) (string, bool), requests *metrics.Counter, logger *logging.Logger) {
	if m == nil {
		return
	}
	if m.edge && !presentsServiceCredential(environment) {
		logger.Info("role mail not taken: this edge listener connects to NATS with no service credential of its own, so no auth service lets it call the role service")
		return
	}
	known := edgeRoleMailRead
	if !m.edge {
		known = 0
		if m.push = newRoleMailPush(deps, m, requests, logger).start(environment); m.push == nil {
			return
		}
	}
	deps.client.AddReconnectHook(func(context.Context, *nats.Conn) error {
		m.reader.Reconnected()
		return nil
	})
	m.reader.Watch(m.stands.Load, known)
}

func (m *holderMail) stop() {
	if m == nil {
		return
	}
	m.push.drain()
	m.reader.Stop()
}

func (m *sessionRelays) judgeRoleCopy(ctx context.Context, sessionID, streamID string, msg bus.SessionMessage, copied roleCopy, reserve func() bool) roleFrameResult {
	verdict := m.cfg.roleMail.judge(ctx, sessionID, copied)
	if verdict == holdermail.Give || reserve != nil && !reserve() {
		return roleFrameResult{}
	}
	attrs := []slog.Attr{slog.String("session_id", sessionID), slog.String("role", copied.held.Role), slog.String("copy", copied.id), slog.Uint64("stream_seq", msg.StreamSeq)}
	if verdict == holdermail.Wait {
		delay := relayNakDelayFor(m.nakDelay, msg.Delivered)
		if err := msg.NakWithDelay(delay); err != nil {
			attrs = append(attrs, slog.String("error", err.Error()))
		}
		m.logger.LogEvent(slog.LevelInfo, "listener gave a role's message back to the server: the role service does not say now whether its session still gets it", attrs...)
		return roleFrameResult{handled: true, nakUntil: m.clk().Now().Add(delay)}
	}
	if !m.settleWithheld(sessionID, streamID, msg) {
		return roleFrameResult{handled: true}
	}
	if err := msg.Ack(); err != nil {
		m.logger.LogEvent(slog.LevelWarn, relayUnacknowledgedLine, append(attrs, slog.String("error", err.Error()))...)
		return roleFrameResult{handled: true}
	}
	m.takenElsewhere(sessionID, streamID, msg.StreamSeq)
	return roleFrameResult{handled: true, ended: true}
}

func (m *sessionRelays) tellRoleCopyTaken(sessionID string, copied roleCopy) {
	if !m.cfg.roleMail.done(context.Background(), sessionID, copied) {
		m.logger.Warn("listener could not tell the role service that a session has taken a role's message that a socket had withheld; the message stays in the role's mailbox",
			slog.String("session_id", sessionID), slog.String("role", copied.held.Role), slog.String("copy", copied.id))
	}
}

func (m *sessionRelays) sendRoleCopyReceipt(parent context.Context, frame *relayFrame) (comesAgain time.Time) {
	if m.cfg.roleMail.done(parent, frame.run.sessionID, frame.roleCopy) {
		return time.Time{}
	}
	m.framesMu.Lock()
	m.dropHeldAnswerLocked(frame.run.sessionID, frame.expiryKey())
	m.framesMu.Unlock()
	delay := relayNakDelayFor(m.nakDelay, frame.delivered)
	m.logger.Info("listener could not tell the role service that a session has taken a role's message; it tells it again and does not send the message again",
		slog.String("session_id", frame.run.sessionID), slog.String("role", frame.roleCopy.held.Role), slog.String("copy", frame.roleCopy.id))
	m.answerConsumer(frame, bus.RelayReplyNak, frame.acker.NakWithDelay(delay))
	return m.clk().Now().Add(delay)
}
