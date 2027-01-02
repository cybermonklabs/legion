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
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const edgeRoleMailRead = 5 * time.Second

type roleMailCalls struct{ *roleService }

func (c roleMailCalls) Holders(ctx context.Context, ask native.RoleHoldersRequest) (native.RoleHoldersAnswer, error) {
	return c.holders(ctx, ask.After)
}

func (c roleMailCalls) Catchup(ctx context.Context, by native.VerifiedDelegatedCaller, ask native.RoleCatchupRequest) (native.RoleCatchupAnswer, error) {
	return askRoleService(ctx, c.roleService, native.RoleCallVerbCatchup, &by, ask, native.EncodeRoleCatchupRequest, native.DecodeRoleCatchupAnswer)
}

func (c roleMailCalls) Receipt(ctx context.Context, by native.VerifiedDelegatedCaller, ask native.RoleReceiptRequest) (native.RoleEndAnswer, error) {
	return askRoleService(ctx, c.roleService, native.RoleCallVerbReceipt, &by, ask, native.EncodeRoleReceiptRequest, native.DecodeRoleEndAnswer)
}

func (c roleMailCalls) Refuse(ctx context.Context, by native.VerifiedDelegatedCaller, ask native.RoleRefuseRequest) (native.RoleEndAnswer, error) {
	return askRoleService(ctx, c.roleService, native.RoleCallVerbRefuse, &by, ask, native.EncodeRoleRefuseRequest, native.DecodeRoleEndAnswer)
}

type holderMail struct {
	reader *holdermail.Reader
	sides  *roleSides
	stands *atomic.Bool
	edge   bool
	push   *rolePass
}

type roleMailHost struct {
	cfg      listenerDeliveryHandlerConfig
	projects []string
}

func newRoleMail(cfg listenerDeliveryHandlerConfig, projects []string, met *metrics.Registry) *holderMail {
	service, err := newRoleService(cfg.client.Connection, cfg.machineID, projects)
	if err != nil {
		cfg.logger.Error("role mail not taken: this listener's machine id names no caller of the role service, so its sessions get no mail from there", slog.String("error", err.Error()))
		return nil
	}
	return newRoleMailWith(cfg, roleMailCalls{service}, projects, met)
}

func newRoleMailWith(cfg listenerDeliveryHandlerConfig, service holdermail.Service, projects []string, met *metrics.Registry) *holderMail {
	waits := met.NewCounter("envoy_listener_role_mail_waits_total",
		"Messages of a role that the listener left in the role's mailbox, since their format is newer than the listener knows. A later listener reads them, and the role service ends such a message after 72 hours and tells its sender.")
	waits.Declare()
	return &holderMail{
		sides:  cfg.sides,
		stands: newHandOverGauge(met, "envoy_listener_role_mail_subscribed", "the word of the role service that mail waits for a role"),
		edge:   len(projects) > 0,
		reader: holdermail.New(service, roleMailHost{cfg: cfg, projects: projects}, holdermail.Options{
			Clock: cfg.clk(), Logger: cfg.logger.Slog(), Waits: func() { waits.Inc() },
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
		for _, project := range entry.TokenProjects().Received() {
			if len(within) == 0 || slices.Contains(within, project) {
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
	role := contracts.RoleClaimKey(m.Held.Project, m.Held.Role)
	if sides := h.cfg.sides; sides != nil && !sides.of(role).service() {
		return sides.away(role, roleMoves)
	}
	forward := roleForward{item: m.Item, sessionID: m.Session, holderEpoch: m.Held.HolderEpoch}
	keep := bus.ForwardKeep(m.Copy.OriginSubject, bus.Keep{RoleCopy: m.Copy.Copy, RoleCopyPlace: m.Copy.Seq})
	first := roleCopyMsgID(m.Session, m.Held.HolderEpoch, m.Copy.Copy)
	for msgID := first; ; {
		ack, err := publishPastInProcess(ctx, h.cfg.clk(), func() (bus.StoredAck, error) {
			return h.cfg.keepPublish(ctx, contracts.LegacyAgentSubject(m.Session), forward.forwarded(), msgID, keep)
		})
		switch {
		case copyTooLarge(err):
			return fmt.Errorf("%w: %w", holdermail.ErrTooLarge, err)
		case err != nil || !ack.Duplicate:
			return err
		}
		if past, err := h.past(ctx, m, ack.Sequence); err != nil || !past {
			return err
		}
		msgID = first + ":after:" + strconv.FormatUint(ack.Sequence, 10)
	}
}

func (h roleMailHost) past(ctx context.Context, m holdermail.Message, sequence uint64) (bool, error) {
	if sequence <= m.PassedOver {
		return true, nil
	}
	floor, known, err := h.cfg.client.SessionReadFloor(ctx, m.Session)
	return known && sequence <= floor, err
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
	if len(h.projects) > 0 {
		notice.Role = contracts.RoleClaimKey(held.Project, held.Role)
	}
	return path.publish(ctx, h.cfg, notice, msgID)
}

func (h roleMailHost) ServedHere(ctx context.Context, held native.HeldRole) bool {
	role := contracts.RoleClaimKey(held.Project, held.Role)
	side := h.cfg.sides.of(role)
	return side.listener() && side.number > 0 && h.cfg.sides.stillServes(ctx, rolelease.ActGiveOut, role) == nil
}

func (h roleMailHost) Refusal(sessionID string, item contracts.Envelope) string {
	entry, err := h.cfg.sessions.Get(sessionID)
	if err != nil || deliveryModeVerdict(sessionID, entry, item.Payload).kind == forwardAllowed {
		return ""
	}
	return native.RefuseKindHostRefused
}

type roleCopy struct {
	held  native.HeldRole
	id    string
	place uint64
}

func roleCopyOf(msg bus.SessionMessage, checked copyrules.StoredFrame) (roleCopy, bool) {
	keep := bus.KeepOf(msg.Subject, msg.Header)
	if keep.RoleCopy == "" {
		return roleCopy{}, false
	}
	copied := roleCopy{id: keep.RoleCopy, place: keep.RoleCopyPlace}
	copied.held.Project, copied.held.Role = contracts.ParseRoleClaimKey(checked.Role())
	if epoch := checked.Envelope().HolderEpoch; epoch != nil && *epoch > 0 && *epoch <= native.JSONSequenceMax {
		copied.held.HolderEpoch = uint64(*epoch)
	}
	return copied, true
}

func (m *holderMail) judge(ctx context.Context, sessionID string, copied roleCopy, at uint64) holdermail.Verdict {
	if m == nil || m.sides.of(contracts.RoleClaimKey(copied.held.Project, copied.held.Role)).side == roles.GroupMoving {
		return holdermail.Wait
	}
	return m.reader.Judge(ctx, sessionID, copied.held, copied.id, at)
}

func (m *holderMail) done(ctx context.Context, sessionID string, copied roleCopy) bool {
	return m != nil && m.reader.Done(ctx, sessionID, copied.held, copied.id, copied.place)
}

func (m *holderMail) claimed(claim landedClaim) {
	if m == nil {
		return
	}
	if name, err := contracts.RoleClaimOf(claim.role); err == nil {
		m.reader.Push(native.RolePassMail{
			HeldRole: native.HeldRole{Role: name.Role, Project: name.Project, HolderEpoch: claim.epoch}, Session: claim.session,
		})
	}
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
	line := roleLine{session: sessionID, role: contracts.RoleClaimKey(copied.held.Project, copied.held.Role), service: true}
	now := m.clk().Now()
	tries := m.waiting.tries(line, msg.StreamSeq)
	earlier, behind := m.waiting.behind(line, msg.StreamSeq, now)
	verdict, why, delay := holdermail.Wait, "an earlier message of its role to this session still waits", max(m.nakDelay, earlier.Sub(now))
	if !behind {
		verdict = m.cfg.roleMail.judge(ctx, sessionID, copied, msg.StreamSeq)
		why, delay = "the role service does not say now whether its session still gets it", m.nakDelay
		if m.cfg.sides.of(line.role).away != roleMoves {
			tries++
			delay = relayNakDelayFor(m.nakDelay, tries)
		}
	}
	switch verdict {
	case holdermail.Receipted:
		m.receiptTaken(sessionID, streamID, msg.StreamSeq)
	case holdermail.Give:
		m.waiting.left(line, msg.StreamSeq)
		return roleFrameResult{}
	}
	if reserve != nil && !reserve() {
		return roleFrameResult{}
	}
	attrs := []slog.Attr{slog.String("session_id", sessionID), slog.String("role", copied.held.Role), slog.String("copy", copied.id), slog.Uint64("stream_seq", msg.StreamSeq)}
	if verdict == holdermail.Wait {
		if _, left := m.currentTerm(); left <= 0 {
			m.logger.LogEvent(slog.LevelInfo, roleFrameLeftLine, attrs...)
			return roleFrameResult{handled: true, left: true}
		}
		if err := msg.NakWithDelay(delay); err != nil {
			attrs = append(attrs, slog.String("error", err.Error()))
		}
		until := m.clk().Now().Add(delay)
		m.waiting.waits(line, msg.StreamSeq, until, tries)
		m.logger.LogEvent(slog.LevelInfo, "listener gave a role's message back to the server: "+why, attrs...)
		return roleFrameResult{handled: true, nakUntil: until}
	}
	m.waiting.left(line, msg.StreamSeq)
	return m.passOver(sessionID, streamID, msg, attrs...)
}

func (m *sessionRelays) sendRoleCopyReceipt(ctx context.Context, sessionID string, record *relayRecord, identity *relayIdentity, copied roleCopy, frame *relayFrame) (answer string, comesAgain time.Time) {
	result := roleReceiptStored
	if !m.cfg.roleMail.done(ctx, sessionID, copied) {
		result = roleReceiptNotStored
	}
	counted, answer, left := m.receiptResult(sessionID, record, identity, frame, result)
	attrs := []slog.Attr{slog.String("session_id", sessionID), slog.String("role", copied.held.Role), slog.String("copy", copied.id)}
	if left {
		m.logger.Warn(roleReceiptLeftLine, attrs...)
		return "", time.Time{}
	}
	switch counted {
	case roleReceiptAgain:
		m.logger.Info("listener could not tell the role service that a session has taken a role's message; it tells it again and does not send the message again", attrs...)
	case roleReceiptNotStored:
		m.logger.Warn("listener could not tell the role service that a session has taken a role's message; it tells it again when it next reads the role's mailbox", attrs...)
	}
	return answer, m.nakForReceipt(frame, answer)
}
