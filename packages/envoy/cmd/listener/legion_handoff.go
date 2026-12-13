package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

// legionHandoffPrefix and legionHandoffAgents frame the subject isLegionHandoffSubject reads, the
// one listenerwire.LegionHandoffSubject builds: notifications.legion.<legion_project>.agents.
// <session>.
const (
	legionHandoffPrefix = bus.NotificationTopicPrefix + "legion."
	legionHandoffAgents = ".agents."
)

// isLegionHandoffSubject reports whether subject is a hand-off's: notifications.legion.<project>.
// agents.<session>, or its private form, private.<P>.notifications.legion.<project>.agents.
// <session>, which a closing or private project's hand-off is stored on (contracts.PublicForm,
// read first). The notification stream retains it under the Legion lane for a prospective daemon
// reader, which no daemon opens yet, so it reaches every listener's durable too, which holds no
// envelope to deliver there, acknowledges it unread and relays it to no session
// (jetStreamDeliveryHandler).
func isLegionHandoffSubject(subject string) bool {
	rest, ok := strings.CutPrefix(contracts.PublicForm(subject), legionHandoffPrefix)
	project, sessionID, agents := strings.Cut(rest, legionHandoffAgents)
	return ok && agents && project != "" && sessionID != "" && !strings.Contains(project, ".") && !strings.Contains(sessionID, ".")
}

// legionHandoffTarget is one message no session took, which handOffToLegion may hand off: its
// envelope, and whom it is for, a session (a send, or an agent subject on the bus) or a role token
// (a role publish, or a send marked with a role whose claim does not name its target). stampSender
// is a send, whose envelope gets its sender stamp (senderStamp) only when it is handed off, as it
// would have before its delivery; a role publish stamps the sender before it resolves the holder
// (sendToRole) and a bus message already carries the stamp its publishing listener gave it.
// optedOut skips hand-off. The route sets it (sendHandler, handOffOrKeepRoleSend,
// roleSend.noHolder).
// confirmMiss is a role caller's last check before answeringAgent scans the
// registry for the role's newest session. The check runs only if the role's project answers. A
// false result stops the hand-off. The publish route uses it to confirm from the buckets' stream
// leaders that the role still has no live holder (roleSend.missConfirmed).
// project is the message's project, whose form the hand-off is stored in: the project
// a send names or its token's one project, the project of a durable delivery's stored
// subject, or, for a role target that leaves it empty, the role's own project.
// read is where answeringAgent records its read of the session's registry entry, whatever the
// session's project answers, for the wake its caller raises when nothing was handed off, which
// takes its project from that read and makes none of its own (agentWakeProject): the send route's
// (sendHandler) and the agent delivery's (offerAgentDeliveryToLegion). nil records nothing, and a
// hand-off that reads no entry, one it does not attempt (mayHandOff) or one on a registry that is
// not open, records nothing either.
type legionHandoffTarget struct {
	envelope    contracts.Envelope
	session     string
	roleToken   string
	project     string
	stampSender bool
	optedOut    bool
	confirmMiss func() bool
	read        *legionEntryRead
}

// legionHandoff hands a stopped Legion agent's message to its daemon. A nil one hands nothing off.
// privateProjects is the listener's view of envoy_private_projects, whose answer for a message's
// project says whether its hand-off is made now and the form it is stored in (handOffToLegion);
// newLegionHandoff takes it and refuses a hand-off without one.
type legionHandoff struct {
	client          *bus.Client
	registry        *store.Registry
	sessions        *session.SessionRegistry
	agents          *legionAgentRegistry
	logger          *logging.Logger
	privateProjects *privateProjects
	// clock bounds the hand-off's own reads; the stores' waits take their own options.
	// A nil clock uses clock.Real, as in production.
	clock clock.Clock
}

// newLegionHandoff requires the delivery configuration's private-project view.
func newLegionHandoff(client *bus.Client, registry *store.Registry, sessions *session.SessionRegistry, agents *legionAgentRegistry, logger *logging.Logger, view *privateProjects) *legionHandoff {
	if view == nil {
		panic("listener: a Legion hand-off was built without the view of envoy_private_projects")
	}
	return &legionHandoff{client: client, registry: registry, sessions: sessions, agents: agents, logger: logger, privateProjects: view}
}

func (h *legionHandoff) clk() clock.Clock {
	if h.clock == nil {
		return clock.Real()
	}
	return h.clock
}

// legionHandedOff is a hand-off handOffToLegion published: the body, the subject it was published
// on, and the stream's verdict on it (bus.Client.PublishRetained): whether the stream already held
// a copy under its MsgId, so it stored nothing new, the sequence of the copy it holds, and whether
// that verdict answers a resend, which may name this very hand-off's own copy
// (contracts.StoredAck.Resent). A send repeated under one idempotency key, a role publish repeated
// under one key, and every listener's copy of one bus message after the first all find one. A
// request a hand-off answers is answered the copy the stream holds (answerHandedOff), and the
// route that made it marks its sender's charge by the verdict, as a publish's own verdict marks it
// (senderCharge.published).
type legionHandedOff struct {
	listenerwire.LegionHandoff
	subject string
	ack     contracts.StoredAck
}

// handOffToLegion publishes target to its agent's daemon in place of the answer a message no
// session took gets, when all of these hold:
//
//   - the source is not envoy, whose messages (the broker's wake sends, the listener's own
//     exceptions) are not questions, and the target has not opted out;
//   - the Legion agent registry names the session: the session addressed, or the role token's
//     newest session, whether that entry's issue has left the workflow or not, while that entry
//     names the token's own project (answeringAgent). A role the registry holds no entry for
//     keeps its message for the role's first holder instead;
//   - that session's project last said it answers (project.<legion_project>, legionagents.Project,
//     legionProjectAnswers). Only the flag counts, never its age: a daemon that stated answering:
//     true and then stopped still gets its agents' messages, which JetStream holds until it reads
//     them (spec v21, section 2.12 of dispatch://INFRA-204's plan). A project that stated
//     answering: false, or never stated anything, keeps the refusal it had before hand-off. A role
//     token names its project, whose flag is read before anything else (answeringAgent);
//   - for a role token whose caller confirms the role's miss (confirmMiss), that confirmation
//     holds;
//   - envoy_sessions holds no record of the session at all, or one past the gone horizon
//     (notGone, read through this listener's cache to the bucket). A session that is live, and one
//     past the live window but still inside the gone horizon, is not handed off: the first is
//     answering now, perhaps on another listener, and the second keeps its claims and its stored
//     messages and may answer in a moment, so the message stays the agent's rather than being
//     answered in its name from a conversation it has moved past.
//
// An agent whose issue pod the daemon released because it was idle is handed off as any other
// stopped agent is: its daemon decides what its message does, and whether it wakes the agent. So
// every route raises its wake report only when nothing was handed off (sendHandler,
// roleSend.noHolder, handOffOrKeepRoleSend, decideNoRecordAgentMessage): a wake raised beside a
// hand-off would resume a released agent before its daemon decided. An agent that is not released
// needs no wake report for a handed-off message either, since the daemon acts on one only for a
// claim of its own that is released (listenerWake in packages/daemon/internal/workflow).
//
// It answers the hand-off it published (listenerwire.LegionHandoff, the body
// LegionAgentHandoffSchema in packages/contracts describes) with the stream's verdict on it, or nil
// when one of those does not hold, in which case the caller answers as it did before hand-off. A
// registry it cannot read, the session registry included, and a Legion agent registry record that
// does not decode are each logged at WARN, with the session or the role token the read was for,
// and answered nil the same way, and so is a role's newest entry that names another project than
// its role token (answeringAgent). A Legion agent registry whose bucket is not open is answered nil
// with no line of its own: its open logged the ERROR that names it (legionAgentRegistry.open). A
// session or a role the registry holds no entry for, which is every session that is not a Legion
// agent's, a project that does not answer, and a session that is not gone are normal answers, and
// nothing is logged for them. The error is a publish that failed. The publish carries a MsgId
// built from the envelope's dedupe key and the subject it is stored on, so the copies every
// listener's durable hands off for one bus message, and a send repeated under one idempotency key,
// are stored once, and every copy after the first is answered duplicate. A copy that meets an
// earlier one still in process under that MsgId is published again until the stream names that
// copy, answered duplicate, or ctx ends (publishPastInProcess).
//
// The hand-off is stored in the form of the message's project (target.project, and for a role
// token's target that names none, the role's own project) as the view of envoy_private_projects
// answers it at this write (answerOf): a closing or private project's message is handed off on
// private.<P>.notifications.legion.<legion_project>.agents.<session>, and every other message on
// listenerwire.LegionHandoffSubject itself. While the view cannot tell that project nothing is
// handed off, and the answer is errProjectUnconfirmed: a hand-off is the message's one copy, and
// a daemon's consumer of its project's hand-offs would read the one form its project takes, so a
// hand-off stored in the private form of a project that turns out public would reach no reader.
// The caller keeps the message or gives it back instead (handOffForRequest,
// offerAgentDeliveryToLegion).
func (h *legionHandoff) handOffToLegion(ctx context.Context, target legionHandoffTarget) (*legionHandedOff, error) {
	if !h.mayHandOff(target) {
		return nil, nil
	}
	agent, answers, err := h.answeringAgent(ctx, target)
	if err != nil {
		// The topic names a role-marked send's target session and not its role, so the line names
		// the session or the role token the registry was read for as well.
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
	// The hand-off takes the message away from the session on a miss, so its session read is the
	// bucket leader's, as every read that takes something from a session on a miss is
	// (liveSessionEntry): a copy that has not applied a registration made a moment ago would hand a
	// live session's message to its daemon.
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
	if target.stampSender {
		// legionHandoff holds no clock of its own, so this read is bounded on the real clock, as
		// its session read and its publish are.
		handoff.Envelope.Sender = senderStamp(ctx, clock.Real(), h.registry, h.sessions, handoff.Envelope.SourceSession)
	}
	data, err := json.Marshal(handoff.LegionHandoff)
	if err != nil {
		return nil, fmt.Errorf("encode legion hand-off: %w", err)
	}
	answer := answerOf(h.privateProjects, formProject(target.roleToken, target.project))
	if answer.unknown() {
		return nil, errProjectUnconfirmed
	}
	subject := answer.form(listenerwire.LegionHandoffSubject(agent.LegionProject, agent.SessionID))
	msgID := "legion.handoff." + handoff.Envelope.DedupeKey + ":" + subject
	ack, err := publishPastInProcess(ctx, clock.Real(), func() (contracts.StoredAck, error) {
		return h.client.PublishRetained(ctx, subject, data, msgID)
	})
	if err != nil {
		return nil, fmt.Errorf("publish legion hand-off to %s: %w", subject, err)
	}
	handoff.subject, handoff.ack = subject, ack
	h.logger.Info("listener handed a message to its legion daemon",
		slog.String("session_id", agent.SessionID), slog.String("topic", handoff.OriginalTopic), slog.String("event_id", handoff.Envelope.EventID), slog.String("subject", subject),
		slog.Bool("duplicate", handoff.ack.Duplicate))
	return &handoff, nil
}

// mayHandOff reports whether handOffToLegion can hand target off before any read. The listener
// needs a hand-off service, the target must not have opted out, and the source must not be envoy.
// A role token must belong to a Legion workflow role (legionagents.ValidateRoleToken). The caller
// pays for the confirmMiss read only after these checks pass and the role's project answers.
func (h *legionHandoff) mayHandOff(target legionHandoffTarget) bool {
	return h != nil && !target.optedOut && target.envelope.Source != "envoy" &&
		(target.roleToken == "" || legionagents.ValidateRoleToken(target.roleToken) == nil)
}

// handOffForRequest is the hand-off of a message a request carries, as each route that answers a
// request makes it: the send route's for a session (sendHandler), the send route's for a send
// marked with a role (handOffOrKeepRoleSend) and the publish route's for a role
// (roleSend.noHolder). It hands off *item, the envelope the route built for its request, as
// target's envelope (handOffToLegion), marks the request's charge (record.charge) by the stream's
// verdict on the hand-off's publish, a publish that failed included (senderCharge.published), and
// makes *item the answer of the hand-off it published (answerHandedOff), reading a copy the stream
// already held through this listener's bus client. It answers the hand-off, nil with *item
// untouched when nothing was handed off, a message whose project the view cannot tell among them
// (errProjectUnconfirmed), which the caller then keeps or refuses as it does with no hand-off, and
// duplicate as answerHandedOff answers it. The error is a hand-off whose publish failed, or whose
// copy could not be read back: each caller refuses on it
// as it refuses a publish of its own that failed, and otherwise builds its own answer. A hand-off
// the bus refused before it sent anything, because the deployed stream does not capture its
// subject (bus.ErrSubjectNotDeployed), as while a hub move's quiesce narrows the stream, as a read
// of its subjects made for the hand-off's publish confirms (bus.Client.PublishRetained), is such
// an error: its publish costs the sender nothing (senderCharge.published), and each route answers
// it the not-sent 503 recorded subject_not_deployed (writeBusUnavailable, notSent), as it answers
// its own publish refused so.
func (h *legionHandoff) handOffForRequest(ctx context.Context, target legionHandoffTarget, record *requestRecord, sender requestSender, item *contracts.Envelope) (handed *legionHandedOff, duplicate bool, err error) {
	target.envelope = *item
	handed, err = h.handOffToLegion(ctx, target)
	if errors.Is(err, errProjectUnconfirmed) {
		return nil, false, nil
	}
	if err != nil {
		record.charge.published(contracts.StoredAck{}, err)
		return nil, false, err
	}
	if handed == nil {
		return nil, false, nil
	}
	record.charge.published(handed.ack, nil)
	if duplicate, err = answerHandedOff(ctx, h.client, record, sender, handed, item); err != nil {
		return nil, false, err
	}
	return handed, duplicate, nil
}

// handedOffSendResponse is the send route's 200 for a send handed to a stopped Legion agent's
// daemon (handOffForRequest), whether the send named the agent's session (sendHandler) or carried
// the mark of a role whose newest session the agent is (handOffOrKeepRoleSend), so both answer
// alike: item, the envelope the hand-off answered, its expects_reply in the dialect the request
// spoke (expectsReplyAnswer), the agent's session as recipient and recipient_state gone. A
// hand-off takes only a session with no entry within the gone horizon (handOffToLegion), which is
// the session listenerwire.SendResponse.RecipientState names gone. It carries no state and no
// last_seen: the message was stored for no session, and no session was probed.
func handedOffSendResponse(item contracts.Envelope, expectsReply json.RawMessage, handed *legionHandedOff, duplicate bool) listenerwire.SendResponse {
	return listenerwire.SendResponse{
		Envelope:       item,
		ExpectsReply:   expectsReplyAnswer(expectsReply, item.ExpectsReply),
		Recipient:      handed.TargetSession,
		RecipientState: session.Gone,
		Duplicate:      duplicate,
	}
}

// answerHandedOff makes *item, the envelope a route built for its request, the answer of handed,
// the hand-off handOffToLegion published for it, as publishHeld answers a send's own publish. A
// hand-off the stream stored as a new copy answers the envelope it handed off, with the sender's
// stamp a send gets at its hand-off, and duplicate false. A duplicate verdict names the hand-off
// the stream already holds under the same MsgId, at its sequence, and *item becomes the answer of
// the envelope that hand-off carries, read back (storedCopy through handoffCopies), as sender may
// read it (requestRecord.answerStored): whole for its own sender, and for anyone else the
// key-taken answer or the envelope handed off for this request. duplicate is whether that copy is
// another request's, which is when its event_id is not this request's, so a verdict that answers
// a resend with this request's own hand-off answers no duplicate. The copy is read on the
// hand-off's own subject, notifications.legion.<project>.agents.<session> in the form it was
// stored in, where the hand-off's MsgId stored it, never on the agent subject a send's own copy is
// read on: a message handed off is stored nowhere else.
//
// A copy that cannot be read is an error wrapping errStoredCopyUnread, with *item untouched, which
// each route answers as it answers a hand-off whose publish failed, here the 503 with Retry-After:
// 1 under storedCopyUnreadablePrefix. After a resend (contracts.StoredAck.Resent) the copy may be
// this request's own, so that error is bus.ErrUnacknowledged too (mayBeOwnUnread), and the 503 says
// maybe_stored. Each route marks the sender's charge for the hand-off by the stream's verdict on
// its publish, as publishHeld marks a send's own (senderCharge.published).
func answerHandedOff(ctx context.Context, reader storedReader, record *requestRecord, sender requestSender, handed *legionHandedOff, item *contracts.Envelope) (duplicate bool, err error) {
	if !handed.ack.Duplicate {
		*item = handed.Envelope
		return false, nil
	}
	held, _, err := storedCopy(ctx, handoffCopies{reader}, handed.subject, handed.Envelope, handed.ack.Sequence)
	if err != nil {
		if handed.ack.Resent {
			return false, mayBeOwnUnread{err}
		}
		return false, err
	}
	*item = handed.Envelope
	return record.answerStored(item, held, sender), nil
}

// handoffCopies reads a message the stream holds as the envelope a hand-off carries
// (listenerwire.LegionHandoff's envelope field), so storedCopy reads the copy a duplicate verdict on
// a hand-off names under every check it makes of a send's copy. A message that does not decode as a
// hand-off reads as no envelope at all, which storedCopy refuses as a message that does not decode.
type handoffCopies struct{ storedReader }

func (r handoffCopies) NextStoredMessage(ctx context.Context, subject string, seq uint64) (bus.StoredMessage, error) {
	stored, err := r.storedReader.NextStoredMessage(ctx, subject, seq)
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

// answeringAgent is the registry's entry for target and whether its project last said it answers,
// which handOffToLegion hands off to alone: nil when the registry names no session for it (a
// session id the registry would not hold included), and while the registry's bucket is not open,
// which the routes answer 503 and this answers as it answers a registry naming no session. A
// session addressed by id is answered its entry whatever its project answers, false where the
// project said otherwise, and the read of that entry is recorded in target.read for the wake its
// caller raises when nothing was handed off (agentWakeProject), so that wake makes no second read.
// A role token that is not a Legion workflow role's never reaches it (mayHandOff). Whether a
// project answers is legionProjectAnswers' rule, the one the registry's reads answer each entry's
// answering by.
//
// A role token names its project (legionagents.RoleTokenParts), the one every entry a write stores
// under it carries (legionagents.Validate), so that project's flag is read first: a role whose
// project does not answer costs neither a scan of the registry nor the reads its caller confirms
// the role's miss with (confirmMiss), which are asked next, before the scan. The flag's read and
// the scan are each bounded by legionagents.ReadTimeout, so the confirmation's reads take nothing
// from the scan's bound. The role's newest entry is answered only when its own legion_project is
// the token's project. The scan checks only that an entry's key and role token agree
// (legionagents.Store.ByRoleToken), and any writer of the bucket can store any entry under any
// key. So an entry that names another project is answered nil, as a role the registry holds no
// entry for: its hand-off would go to the lane of a project whose flag was not read. Only a raw
// write of the bucket stores such an entry, since every route's write holds an entry to its
// token's project (legionagents.Validate). Its message is then answered as it is without a
// hand-off, a role publish's kept with a 202 for one, and that answer does not say why. So the
// entry is logged at WARN, as Store.list logs an entry it passes over: the role token, the entry's
// session, the token's project and the entry's project, with the message's topic and event_id,
// and no other field of the entry. A session addressed by id is read first, and its entry names
// the project whose flag is read after it, the two under one bound. An error is a read that
// failed; where the session's own read answered and its project's flag read failed, it comes with
// the entry that read found.
//
// A role token is answered for by its newest entry, whether that entry's issue has left the
// workflow or not: a worker that failed, or that the workflow, an operator or an idle release
// suspended, has stopped with the role unclaimed, and its daemon answers the role's message from
// that worker's conversation, as it does for a finished role's.
// A role the registry holds no entry for is nobody's to answer
// for, so its message is kept on the role's kept lane for the role's first holder (INFRA-514's
// 202, roleSend.noHolder), which is what it was before the hand-off existed. A session addressed
// by id is answered for whether its issue is finished or not: that session has stopped, and the
// message is for it. A send that carries a role's mark (Dispatch's send to a `role:` route) is
// held to that role's claim before it reaches this, and one whose claim does not name its target
// is offered here on its role token only while no session holds the role live, so it is answered
// for by this rule rather than the session's (handOffOrKeepRoleSend). A role a session holds live
// is that holder's - a session that took the role over among them - so its message is kept for
// that holder and never offered here.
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
	agent, err := agents.Get(ctx, target.session)
	read := entryRead(agent, err)
	if target.read != nil {
		*target.read = read
	}
	if errors.Is(err, legionagents.ErrNotFound) || errors.Is(err, legionagents.ErrInvalid) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	answers, err = legionProjectAnswers(ctx, agents, agent.LegionProject)
	return read.entry, answers, err
}

// handsOffSession is the handoff field of a registry lookup's 404 for sessionID
// (listenerwire.NoLiveSessionRefusal.Handoff): whether a send to that session, which the lookup
// found in state, would now be handed to its Legion daemon rather than refused. It is the send's
// own test (handOffToLegion) with no message to judge: a hand-off service, which main wires on no
// edge listener, a session gone from envoy_sessions, which one within the gone horizon is not
// (notGone: its messages are stored for it, and it is never handed off), and the registry's entry
// for the session whose project last said it answers (answeringAgent). It reads nothing for a
// session that is not gone, and a registry whose bucket is not open answers false, as it answers
// the send. A registry it cannot read answers false too, logged at WARN with the session as the
// send's hand-off logs it, so the lookup answers as it did before the field and never with an
// error of the registry's.
func (h *legionHandoff) handsOffSession(ctx context.Context, sessionID string, state session.State) bool {
	target := legionHandoffTarget{session: sessionID}
	if notGone(state) || !h.mayHandOff(target) {
		return false
	}
	_, answers, err := h.answeringAgent(ctx, target)
	if err != nil {
		h.logger.Warn("listener could not read the legion agent registry for a session lookup's handoff; answering it false",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
		return false
	}
	return answers
}

// roleAnswers is the answering field of GET /v1/roles/<role>'s 404 (listenerwire.RoleRefusal.
// Answering): whether role is a Legion workflow role's token (legionagents.ValidateRoleToken, as
// mayHandOff holds a role send's) whose project last said that its daemon answers
// (legionProjectAnswers), the flag a role send's hand-off reads before anything else
// (answeringAgent), under the same bound. It is the project's flag, so a role the registry holds
// no session of answers it too. A listener with no hand-off service, which main wires on no edge
// listener, answers false and reads nothing, and so does one whose registry bucket is not open. A
// flag it cannot read answers false, logged at WARN with the role token, so the lookup answers as
// it did before the field and never with an error of the registry's.
func (h *legionHandoff) roleAnswers(ctx context.Context, role string) bool {
	if h == nil || legionagents.ValidateRoleToken(role) != nil {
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

// legionRegistryReadBound bounds each read of the Legion agent registry a hand-off makes
// (answeringAgent), and the answering record's read of a role lookup (roleAnswers):
// legionagents.ReadTimeout, or storeRequestWait in a test build that set
// storeRequestWaitBuild (storeRequestWaitOr), the wait that build gives the registry's own reads.
func legionRegistryReadBound() time.Duration {
	return storeRequestWaitOr(legionagents.ReadTimeout)
}

// legionHandoffGiveUpWindow is the bound main.go gives one hand-off the agent-subject delivery's
// decision makes (listenerDeliveryHandlerConfig.handoffGiveUpWindow, legionHandoffWindow): its
// registry reads and its publish, retries of an id still in process included. A publish takes
// milliseconds and each send is bounded by the bus's own publish bound, so a window well inside the
// consumer's ack wait (consumerAckWait) leaves the NAK room to ask for the redelivery before the
// server would send the message again by itself.
const legionHandoffGiveUpWindow = 10 * time.Second

// legionHandoffWindow is the hand-off's window this binary runs with: legionHandoffGiveUpWindow,
// or at least publishAckWait in a test build that set publishAckWaitBuild, whose stored publishes
// wait that long for their acknowledgement, so the window still covers its publish. The alone rigs
// set an hour (aloneProcessWindow), past every guard that runs their rows, envoy-go-race's
// 30-minute -timeout for cmd/listener, and inside their durable's two-hour ack wait
// (consumerAckWaitBuild), as the window must stay inside the ack wait.
func legionHandoffWindow() time.Duration {
	return max(legionHandoffGiveUpWindow, publishAckWait())
}

// legionHandedOffDeliveryStatus is the delivery_status of a message handed to a stopped Legion
// agent's daemon instead of delivered: the label the agent subject's hand-off counts under
// messagesDelivered and logs (offerAgentDeliveryToLegion), and the one a role publish's hand-off
// reads as (sendHandedOff.deliveryStatus), so both hand-offs say the same word for it.
const legionHandedOffDeliveryStatus = "handed_off"

// offerAgentDeliveryToLegion offers one agent-subject delivery this listener found no session
// record for to the stopped Legion agent's daemon, and reports whether that offer was the
// message's whole outcome. The decision on a message with no record reaches it
// (decideNoRecordAgentMessage): once the message's one wait is spent, at once when it has no wait
// to take, and at the stream's last delivery after a read of the record that did not answer. A
// session whose interest row names this listener and outlives the session entry it was written
// beside, which is the shape every Legion agent that ran here leaves behind, reaches it the same
// way: session.HandleAgentMessage answers its gone record AgentNoRecord, as it answers a session
// no interest names. It records the outcome and finalizes the message itself for the three
// answers it owns, so one line, one counter and one disposal serve the decision:
//
//   - a hand-off that was published is the whole answer: handed_off, the dedupe key recorded and
//     the message ACKed, with no exception - the daemon answers it from the agent's own
//     conversation. Its line says whether the stream already held that hand-off (duplicate),
//     as another listener's durable that handed off the same message first leaves it;
//   - a hand-off whose publish failed is logged at ERROR, counted failed and NAKed, with its
//     attempt-cache entry cleared, and reports no wake: the decision's own answer would report the
//     very wake the hand-off replaces. Below the stream's last delivery (consumerMaxDeliver) the
//     NAK brings the message back to be decided again, and the cleared entry keeps that redelivery
//     from being swallowed as an attempt-dedupe skip before the handler runs again. At the stream's
//     last delivery the NAK gets no redelivery, and a core delivery is never sent again
//     (deliveryMessage.finalize does nothing to one), so there the message ends with the ERROR
//     line alone. A hand-off the bus refused because the deployed stream does not capture its
//     subject, as a read of its subjects made for the hand-off's publish confirms
//     (bus.ErrSubjectNotDeployed), is such a failure;
//   - a hand-off not made because the view of envoy_private_projects cannot tell the message's
//     project (errProjectUnconfirmed) gives the message back to the stream, unacknowledged, as the
//     session relay holds a frame of such a project (deliveryMessage.holdForView): its
//     attempt-cache entry is cleared, so its next delivery decides it again, and the hand-off is
//     made once the view answers. No wake is reported meanwhile, which would resume an agent
//     whose daemon is to answer. At the stream's last delivery, where nothing redelivers the
//     message, it is no outcome of its own, and the session's wake is reported.
//
// It answers false when nothing was handed off - no registry entry for the session, a project
// that does not answer, a session that is not gone, a message that opted out, a registry that
// could not be read (handOffToLegion) - having recorded nothing and finalized nothing, and the
// caller reports the session's wake (reportNoRecordWake). Beside it, it answers the hand-off's read
// of the session's registry entry (legionHandoffTarget.read), which that wake takes its project
// from, and which is not made where the hand-off was not attempted.
//
// The decision answers no request, so the hand-off takes a context of its own,
// cfg.handoffWindow(), rather than none: its publish is made again for as long as a clustered
// stream refuses it as still in process under an earlier attempt (publishPastInProcess), and a
// refusal that outlives the window is a hand-off that failed, answered as any other is.
//
// The hand-off takes the form of the message's project, which the subject a durable delivery was
// stored on names (privateProjectOf: a send that named a closing or private project, or
// Dispatch's queued copy of one, private.<P>.notifications.agent.<session>); a core delivery and a
// message stored in the public form name none.
func offerAgentDeliveryToLegion(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string) (bool, legionEntryRead) {
	ctx, cancel := clock.WithShownTimeout(cfg.handoffClock(), context.Background(), cfg.handoffWindow())
	defer cancel()
	var project string
	if message.mode == durableDelivery {
		project = privateProjectOf(message.msg.Subject)
	}
	var read legionEntryRead
	handed, err := cfg.handoff.handOffToLegion(ctx, legionHandoffTarget{envelope: item, session: sessionID, project: project, read: &read})
	switch {
	case errors.Is(err, errProjectUnconfirmed):
		if !message.redelivers() {
			return false, read
		}
		cfg.logger.DeliveryLog(slog.LevelDebug, "listener gave an agent message back: its hand-off waits for the view to tell its project", sessionID, item.Topic, item.EventID, "project_unconfirmed",
			slog.String("project", project))
		cfg.attemptCache.Clear(item.DedupeKey, sessionID)
		cfg.messagesNAKed.Inc()
		message.holdForView()
	case err != nil:
		applyDeliveryOutcome(cfg, item, deliveryOutcome{
			sessionID:    sessionID,
			metricStatus: "failed",
			log: func(logger *logging.Logger) {
				logger.DeliveryLog(slog.LevelError, "listener legion hand-off failed", sessionID, item.Topic, item.EventID, "failed", slog.String("error", err.Error()))
			},
			clearAttempt: true,
		})
		cfg.messagesNAKed.Inc()
		message.finalize(true)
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

// handoffClock is the clock for handoffWindow, or the real clock when none is configured.
func (cfg listenerDeliveryHandlerConfig) handoffClock() clock.Timeouts {
	if cfg.handoffGiveUpClock == nil {
		return clock.Real()
	}
	return cfg.handoffGiveUpClock
}

// handoffWindow is the bound of one hand-off the agent-subject delivery's decision makes
// (offerAgentDeliveryToLegion): cfg.handoffGiveUpWindow, or legionHandoffGiveUpWindow for a
// configuration that sets none, so a zero window never ends a hand-off before its first read.
func (cfg listenerDeliveryHandlerConfig) handoffWindow() time.Duration {
	if cfg.handoffGiveUpWindow <= 0 {
		return legionHandoffGiveUpWindow
	}
	return cfg.handoffGiveUpWindow
}
