package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

const publishDeliveryWindow = 4 * time.Second

const publishRetryPause = 100 * time.Millisecond

type sendOutcome string

const (
	sendDelivered      sendOutcome = "delivered"
	sendDedupe         sendOutcome = "dedupe"
	sendSkipped        sendOutcome = "skipped"
	sendUnclaimed      sendOutcome = sendOutcome(roles.Unclaimed)
	sendHolderLapsed   sendOutcome = sendOutcome(roles.Lapsed)
	sendDeliveryFailed sendOutcome = "delivery_failed"
	sendCapability     sendOutcome = "capability"
	sendKept           sendOutcome = sendOutcome(roleKeptDeliveryStatus)
	sendFailed         sendOutcome = "failed"
	sendHandedOff      sendOutcome = sendOutcome(legionHandedOffDeliveryStatus)
)

func (o sendOutcome) deliveryStatus() string {
	switch o {
	case sendDelivered, sendDedupe, sendSkipped, sendKept, sendHandedOff:
		return string(o)
	case sendUnclaimed:
		return string(sendSkipped)
	default:
		return string(sendFailed)
	}
}

func forwardWindow(ctx context.Context, client *bus.Client) time.Duration {
	deadline, _ := ctx.Deadline()
	return min(cmp.Or(client.RequestWait(), roleForwardTimeout), time.Until(deadline))
}

func pauseBeforeRetry(ctx context.Context) bool {
	return clock.Real().Sleep(ctx, publishRetryPause) == nil && ctx.Err() == nil
}

func (cfg listenerDeliveryHandlerConfig) forwardAndWait(ctx context.Context, subject string, item contracts.Envelope, msgID string, window time.Duration, keep bus.Keep) (bus.StoredAck, error) {
	wait, err := cfg.forwardRole(ctx, subject, item, msgID, window, keep)
	if err != nil {
		return bus.StoredAck{}, err
	}
	return wait()
}

func forwardRefused(err error) bool {
	return errors.Is(err, bus.ErrRefused) || errors.Is(err, bus.ErrPublishDenied)
}

// confirm records the forward of item to sessionID, stored as held at sequence. ask is the send's own ask of the
// delivery ledger for the pair before it forwarded, or nil: its attempt, which the send held through the forward, or
// which comes after the send stopped waiting for it, takes the record in place of a new ask.
func (d *listenerDeps) confirm(item, held contracts.Envelope, sessionID string, sequence uint64, ask *ledgerAsk) {
	key := bus.MsgIDKey(item)
	d.confirmed.RecordStored(key, sessionID, sequence)
	d.confirmed.RecordForward(forwardRequestOf(item, key), sessionID, sequence)
	cfg, forwards := *d.delivery, forwardRecord(sessionID, item, held, sequence)
	if ask != nil {
		ask.settle(func(attempt dedupe.Attempt, err error) {
			if err != nil {
				cfg.logger.Warn(ledgerUnavailableLine, slog.String("operation", "attempt"), slog.String("session_id", sessionID), slog.String("dedupe_key", item.DedupeKey), slog.String("error", err.Error()))
				return
			}
			recordForwarded(cfg, sessionID, item, attempt, forwards)
		})
		return
	}
	attempt, err := d.delivery.ledger.Attempt(key.String(), sessionID)
	if err != nil {
		d.delivery.logger.Warn(ledgerUnavailableLine, slog.String("operation", "attempt"), slog.String("session_id", sessionID), slog.String("dedupe_key", item.DedupeKey), slog.String("error", err.Error()))
		return
	}
	recordForwarded(cfg, sessionID, item, attempt, forwards)
}

func forwardRequest(item contracts.Envelope) string {
	return forwardRequestOf(item, bus.MsgIDKey(item))
}

func forwardRequestOf(item contracts.Envelope, key bus.MsgKey) string {
	return strings.Join([]string{item.Source, item.SourceSession, item.Topic, key.String()}, "\x00")
}

type unsettledForward struct {
	msgID string
	err   error
}

type roleSend struct {
	w             http.ResponseWriter
	record        *requestRecord
	d             *listenerDeps
	ctx           context.Context
	scope         *edgeScope
	private       *privateHold
	item          contracts.Envelope
	expectsReply  json.RawMessage
	role          string
	keep          bool
	retention     bus.Keep
	connectedOnly bool
	handoffAsked  *bool
	arrived       time.Time
	holder        string
	holderEpoch   uint64
	shown         roles.Resolution
	warnings      []string
	attempts      int
	duplicate     bool
	sender        requestSender
	unanswered    bool
	unsettled     []unsettledForward
	missUnread    error
	vouched       *vouchedSend
	older         *olderKept
	searched      bus.KeptSearch
	handingOver   bool
	warnedUnread  bool
	// ask is the send's ask of the delivery ledger for the pair of its key and a holder, which it holds through its
	// forward to that holder, or whose answer it stopped waiting for.
	ask       *ledgerAsk
	alongside string
}

func (s *roleSend) shownHolder(result roles.Resolution) roles.Resolution {
	readCtx, cancel := clock.WithShownTimeout(s.d.clk(), s.ctx, sendRequestBound(roleHolderReadTimeout))
	defer cancel()
	shown, err := s.scope.holderConfirmed(readCtx, s.d.sessions, result)
	if err == nil {
		shown, err = s.private.shownHolder(s.d.sessions, s.d.known, shown)
	}
	if err != nil {
		return roles.Resolution{State: roles.Unclaimed}
	}
	return shown
}

func (s *roleSend) hold(result roles.Resolution) {
	s.holder, s.holderEpoch, s.shown = result.Holder, result.HolderEpoch, s.shownHolder(result)
}

func (s *roleSend) settle(outcome sendOutcome) {
	s.d.delivery.messagesDelivered.Inc([2]string{"delivery_status", outcome.deliveryStatus()})
	level := slog.LevelWarn
	switch outcome {
	case sendDelivered, sendSkipped, sendDedupe, sendUnclaimed, sendKept, sendHandedOff:
		level = slog.LevelInfo
	}
	eventID := s.item.EventID
	if s.record.held != "" {
		eventID = s.record.held
	}
	s.d.delivery.logger.DeliveryLog(level, "listener publish role send", s.holder, s.item.Topic, eventID, outcome.deliveryStatus(),
		slog.String("reason", string(outcome)),
		slog.String("dedupe_key", s.item.DedupeKey),
		slog.Int("attempts", s.attempts),
		slog.String("elapsed", s.d.clk().Now().Sub(s.arrived).String()))
}

func (s *roleSend) delivered(outcome sendOutcome, shown roles.Resolution, epochOf string) {
	s.record.holder = s.holder
	answered := s.sender.authorization.envelope(s.item)
	if shown.Holder == "" || shown.Holder != epochOf {
		answered.HolderEpoch = nil
	}
	s.record.accept(s.w, listenerwire.PublishResponse{Envelope: answered, ExpectsReply: expectsReplyAnswer(s.expectsReply, answered.ExpectsReply), Holder: shown.Holder, HolderState: shown.HolderState, Duplicate: s.duplicate, Warnings: s.warnings})
	s.settle(outcome)
}

func (s *roleSend) deliveredHeld(ctx context.Context, recipient string, seq uint64, outcome sendOutcome) {
	if held, _, read := s.heldCopy(ctx, recipient, seq); read {
		s.deliveredCopy(held, recipient, outcome)
	}
}

func (s *roleSend) heldCopy(ctx context.Context, recipient string, seq uint64) (contracts.Envelope, bus.StoredMessage, bool) {
	held, stored, err := readStoredFrame(ctx, s.d.client, *s.d.delivery, contracts.LegacyAgentSubject(recipient), s.forwardedTo(recipient), seq)
	if err == nil {
		return held, stored, true
	}
	if s.unanswered {
		err = mayBeOwnUnread{err}
	}
	if recipient != s.holder {
		readCtx, cancel := clock.WithShownTimeout(s.d.clk(), ctx, sendRequestBound(roleHolderReadTimeout))
		named, namedErr := s.scope.namesHolderConfirmed(readCtx, s.d.sessions, recipient)
		cancel()
		if namedErr == nil && named {
			hidden, hideErr := s.private.hidesSession(s.d.sessions, s.d.known, recipient)
			named = hideErr == nil && !hidden
		}
		line := "listener read no stored copy of a role forward to an earlier holder the private rule may hide; its answer names no holder"
		if s.scope != nil {
			line = "edge listener read no stored copy of a role forward to an earlier holder; its answer names no holder"
		}
		if namedErr != nil || !named {
			err = hideHolder(s.d.delivery.logger, line, s.role, recipient, "read role "+s.role+"'s forward to its earlier holder", err)
		}
	}
	s.refused(err)
	return contracts.Envelope{}, bus.StoredMessage{}, false
}

func (s *roleSend) deliveredCopy(held contracts.Envelope, recipient string, outcome sendOutcome) {
	shown := s.shown
	if role := roleframe.RoleOf(held); role != "" && role != s.role {
		shown = roles.Resolution{}
	}
	held.DedupeKey = strings.TrimPrefix(held.DedupeKey, roleForwardDedupePrefix)
	s.duplicate = s.record.answerStored(&s.item, held, s.sender)
	s.accept(s.duplicate, func() { s.delivered(outcome, shown, recipient) })
}

const (
	noSourceSessionNotKept     = "; nothing was kept, because the publish " + noSourceSessionTellsNobody
	noSourceSessionSendNotKept = "; nothing was kept, because the send " + noSourceSessionTellsNobody
	noSourceSessionTellsNobody = "names no source_session: " +
		"a kept copy that no session took within its hour would expire with no notice to its sender"
)

func (s *roleSend) keepTellsNobody() bool {
	return s.keep && bus.ClassifyKeptCopyFor(s.item, s.retention.For) == bus.KeptCopyUnanswered
}

func (s *roleSend) resolve(ctx context.Context) (roles.Resolution, error) {
	if s.keepTellsNobody() {
		return resolveRoleHolderFromLeaders(ctx, s.d, s.role)
	}
	return roles.ResolveHolder(ctx, s.d.registry, roleHolderSessions{s.d.sessions, s.d.clk()}, s.role)
}

func (s *roleSend) noHolder(result roles.Resolution) {
	if s.connectedOnly {
		s.refuse(nil, func() {
			s.record.refuse(s.w, http.StatusConflict, outcomeSessionStopped,
				fmt.Sprintf("role %s has no live holder, and a publish that asks for a running session keeps nothing", s.role))
		})
		return
	}
	keepable := s.keep && roleKeepable(s.role, result)
	tellsNobody := keepable && s.keepTellsNobody()
	optedOut := tellsNobody && s.d.keepRoleWithoutSourceSession
	if s.handoffAsked != nil {
		optedOut = !*s.handoffAsked
	}
	handed, stored, err := s.d.handoff.handOffForRequest(s.ctx, legionHandoffTarget{
		roleToken: s.role, optedOut: optedOut, confirmMiss: s.missConfirmed,
	}, s.record, s.sender, &s.item)
	duplicate := false
	if stored != nil {
		handed, duplicate = stored.handoff, s.record.answerStored(&s.item, stored.held, s.sender)
	}
	switch {
	case err != nil:
		s.refused(s.shownHandoffError(err))
		return
	case handed != nil:
		s.accept(duplicate, func() {
			s.record.accept(s.w, listenerwire.PublishResponse{Envelope: s.item, ExpectsReply: expectsReplyAnswer(s.expectsReply, s.item.ExpectsReply), Recipient: shownHandoffRecipient(s.ctx, s.d, s.scope, s.private, handed), Duplicate: duplicate, Warnings: s.warnings})
			s.holder = handed.TargetSession
			s.settle(sendHandedOff)
		})
		return
	}
	refuseNoSourceSession := tellsNobody && !s.d.keepRoleWithoutSourceSession
	keeps := keepable && !refuseNoSourceSession
	if s.missUnread != nil && !keeps {
		s.refuse(nil, func() { s.unresolved(s.missUnread) })
		return
	}
	if s.record.handedOver() && s.sender.daemon {
		kept, err := s.keptByAnEarlierTry()
		if err != nil {
			s.refuse(nil, func() { s.unresolved(err) })
			return
		}
		if kept != nil {
			reportRoleWake(s.d, s.d.delivery.logger, s.role, true)
			s.kept(result, *kept)
			return
		}
	}
	if keeps {
		if err := s.d.keptForwardTooLarge(s.item); err != nil {
			s.refused(err)
			return
		}
		s.retention = keepForDirectController(s.role, s.item, s.sender, s.retention)
		if refusal := keptLaneRefusal(s.ctx, *s.d.delivery, s.role, s.retention.For); refusal != nil {
			s.keepFailed(refusal)
			return
		}
		if keepsNothing(*s.d.delivery, s.role) == nil {
			if err := keptRoleAdmissionTooLarge(s.d.client, s.role, s.item, bus.ForwardKeep(s.origin(), s.retention)); err != nil {
				s.record.charge.keepFailed(err)
				s.refused(err)
				return
			}
		}
	} else {
		reportRoleWake(s.d, s.d.delivery.logger, s.role, false)
	}
	s.record.charge.woke()
	refuseRole := s.record.refuseRoleHolder
	if refuseNoSourceSession {
		refuseRole = s.record.refuseRoleNoSourceSession
	}
	if keeps {
		kept, err := s.keepForNextHolder()
		if _, away := awayOf(err); away {
			s.record.charge.keepFailed(err)
			s.refused(err)
			return
		}
		reportRoleWake(s.d, s.d.delivery.logger, s.role, err == nil)
		if err == nil {
			if s.vouched != nil && !handOverKeptCopy(*s.d.delivery, keptLane{role: s.role, keepFor: s.retention.For}, kept.sequence) {
				s.maybeStored(fmt.Errorf("%w: role %s: event %s is kept, and whether the role's holder has it was not settled within %s",
					bus.ErrUnacknowledged, s.role, kept.item.EventID, keptHandOverWait))
				return
			}
			s.kept(result, kept)
			return
		}
		if errors.Is(err, bus.ErrTooLarge) {
			s.record.charge.keepFailed(err)
			s.refused(err)
			return
		}
		if keepUnanswered(err) || !keepStoredNothing(err) || s.vouched != nil && !errors.Is(err, errRoleNotKeepable) {
			s.record.charge.keepFailed(err)
			s.keepFailed(err)
			return
		}
	}
	s.refuse(nil, func() {
		shown := s.shownHolder(result)
		var held []string
		if shown.State == roles.Unclaimed {
			held = s.heldUnderProjects()
		}
		refuseRole(s.w, s.role, shown, held)
		publishRefusalException(*s.d.delivery, s.item, result)
		outcome := sendHolderLapsed
		if result.State == roles.Unclaimed {
			outcome = sendUnclaimed
		}
		s.settle(outcome)
	})
}

// heldUnderProjects are the topics on which the roles of projects that have s's bare name are held, as this listener's
// list of the roles has them, on whichever side each is served. It leaves out each role and each holder that the sender
// may not know of.
func (s *roleSend) heldUnderProjects() []string {
	asked, _ := contracts.RoleClaimOf(s.role)
	if asked.Project != contracts.NoProject {
		return nil
	}
	ctx, cancel := clock.WithShownTimeout(s.d.clk(), s.ctx, roleHolderAskWait)
	defer cancel()
	claims, err := s.d.heldRoles().bySession(ctx)
	if err != nil {
		return nil
	}
	var held []string
	for holder, keys := range claims {
		for _, key := range keys {
			project, name := contracts.ParseRoleClaimKey(key)
			if project == contracts.NoProject || name != asked.Role {
				continue
			}
			if shown, err := s.private.holds(key); err == nil && shown && s.shownRecipient(holder) != "" {
				held = append(held, contracts.RoleTopicPrefix+key)
			}
		}
	}
	slices.Sort(held)
	return held
}

func (s *roleSend) shownRecipient(id string) string {
	return shownRecipient(s.ctx, s.d, s.scope, s.private, id)
}

func shownRecipient(ctx context.Context, d *listenerDeps, scope *edgeScope, hold *privateHold, id string) string {
	readCtx, cancel := clock.WithShownTimeout(d.clk(), ctx, sendRequestBound(roleHolderReadTimeout))
	defer cancel()
	named, err := sessionShown(readCtx, d, scope, hold, id)
	if err == nil && named {
		named, err = holdShowsAgent(readCtx, d, hold, id)
	}
	if err != nil || !named {
		return ""
	}
	return id
}

func sessionShown(ctx context.Context, d *listenerDeps, scope *edgeScope, hold *privateHold, id string) (bool, error) {
	named, err := scope.namesHolderConfirmed(ctx, d.sessions, id)
	if err != nil || !named {
		return false, err
	}
	hidden, err := hold.hidesSession(d.sessions, d.known, id)
	return !hidden, err
}

func holdShowsAgent(ctx context.Context, d *listenerDeps, hold *privateHold, id string) (bool, error) {
	if !hold.mayHide() {
		return true, nil
	}
	return agentShows(d.handoff.agentEntry(ctx, id, hold), hold)
}

func (s *roleSend) shownHandoffError(err error) error {
	var failed *handoffFailed
	if !errors.As(err, &failed) || shownHandoffRecipient(s.ctx, s.d, s.scope, s.private, failed.handoff) != "" {
		return err
	}
	session := failed.handoff.TargetSession
	return hideHolder(s.d.delivery.logger, "listener's legion hand-off of a role message failed; its answer names no session", s.role, session,
		strings.ReplaceAll(err.Error(), session, "(hidden)"), err)
}

func (s *roleSend) keepFailed(err error) {
	err = s.unreadAfterForward(err)
	s.refuse(err, func() {
		s.record.refuseBusUnavailable(s.w, err)
		s.settle(sendFailed)
	})
}

func (s *roleSend) missConfirmed() bool {
	if s.keepTellsNobody() {
		return true
	}
	ctx, cancel := clock.WithShownTimeout(s.d.clk(), s.ctx, sendRequestBound(roleHolderReadTimeout))
	defer cancel()
	confirmed, err := resolveRoleHolderFromLeaders(ctx, s.d, s.role)
	if err == nil && confirmed.State != roles.Live {
		return true
	}
	shown := confirmed.Holder == ""
	switch {
	case err == nil:
		shown = s.shownHolder(confirmed).State != roles.Unclaimed
		err = fmt.Errorf("the leader names a live holder of role %s, which this listener's own read did not", s.role)
	case !shown:
		shown = s.shownRecipient(confirmed.Holder) != ""
	}
	s.d.delivery.logger.Warn("listener role send could not confirm from the leader that its role has no live holder, so nothing is handed off",
		slog.String("role", s.role),
		slog.String("event_id", s.item.EventID),
		slog.String("error", err.Error()))
	if !shown {
		return false
	}
	s.missUnread = err
	return false
}

func (s *roleSend) kept(result roles.Resolution, kept keptRoleCopy) {
	if kept.repeat {
		s.record.charge.forgive()
	}
	duplicate := s.record.answerStored(&s.item, kept.item, s.sender)
	s.hold(result)
	s.accept(duplicate, func() {
		s.record.holder = s.holder
		answer := listenerwire.PublishResponse{
			Envelope:     s.sender.authorization.envelope(s.item),
			ExpectsReply: expectsReplyAnswer(s.expectsReply, s.item.ExpectsReply),
			Holder:       s.shown.Holder,
			HolderState:  s.shown.HolderState,
			Kept:         true,
			KeptReason:   s.shown.State,
			KeptUntil:    kept.until,
			Duplicate:    duplicate,
			Warnings:     s.warnings,
		}
		if s.shown.LastSeen != 0 {
			answer.LastSeen = &s.shown.LastSeen
		}
		s.record.acceptWith(s.w, http.StatusAccepted, answer)
		s.settle(sendKept)
	})
}

func (s *roleSend) unresolved(err error) {
	refuseRoleClaimRead(s.w, s.record, s.role, err)
	s.settle(sendFailed)
}

func (s *roleSend) unreadAfterForward(err error) error {
	if errors.Is(err, errStoredCopyUnread) && (len(s.unsettled) > 0 || s.record.handedOver()) {
		return mayBeOwnUnread{err}
	}
	return err
}

func (s *roleSend) accept(duplicate bool, answer func()) {
	if hidesTheSender := duplicate && s.item.Source == ""; hidesTheSender && s.record.handedOver() {
		s.refuse(nil, answer)
		return
	}
	answer()
}

func (s *roleSend) refused(err error) {
	err = s.unreadAfterForward(err)
	s.refuse(err, func() {
		s.record.holder = s.holder
		s.record.refuseBusUnavailable(s.w, s.shownForwardError("edge listener's forward of a role message was refused, or its stored copy not read; its answer names no holder", err))
		s.settle(sendFailed)
	})
}

func (s *roleSend) refuse(err error, answer func()) {
	if len(s.unsettled) > 0 && !leavesStoreUnsettled(err) {
		s.windowEnded()
		return
	}
	answer()
}

func (s *roleSend) shownForwardError(line string, err error) error {
	if s.shown.State != roles.Unclaimed {
		return err
	}
	return hideHolder(s.d.delivery.logger, line, s.role, s.holder, "forward role "+s.role+"'s message to its holder", err)
}

func (s *roleSend) deliveryFailed(message string) {
	s.record.holder = s.holder
	s.record.refuseWith(s.w, http.StatusGatewayTimeout, outcomeDeliveryFailed, listenerwire.RoleSendFailure{
		Error:     message,
		Reason:    string(sendDeliveryFailed),
		EventID:   s.item.EventID,
		DedupeKey: s.item.DedupeKey,
		Holder:    s.shown.Holder,
		Attempts:  s.attempts,
	})
	s.settle(sendDeliveryFailed)
}

func (s *roleSend) timedOut() {
	s.record.charge.stored()
	s.deliveryFailed(fmt.Sprintf("role %s: event %s was not stored for its holder %s within %s (%s)",
		s.role, s.item.EventID, cmp.Or(s.shown.Holder, "(none)"), publishDeliveryWindow, sendDeliveryFailed))
}

func (s *roleSend) maybeStored(err error) {
	s.record.holder = s.holder
	s.record.refuseBusUnavailable(s.w, err)
	s.settle(sendDeliveryFailed)
}

func (s *roleSend) windowEnded() {
	if len(s.unsettled) > 0 {
		s.maybeStored(s.unsettled[0].err)
		return
	}
	s.timedOut()
}

func (s *roleSend) settleForward(msgID string) {
	s.unsettled = slices.DeleteFunc(s.unsettled, func(forward unsettledForward) bool { return forward.msgID == msgID })
}

func (s *roleSend) leaveForwardUnsettled(msgID string, err error) {
	s.settleForward(msgID)
	s.unsettled = append(s.unsettled, unsettledForward{msgID: msgID, err: err})
}

func forwardMayHaveStored(err error) bool {
	var answered *nats.APIError
	switch {
	case errors.Is(err, nats.ErrNoResponders), errors.Is(err, bus.ErrWindowEndedBeforePublish), errors.Is(err, bus.ErrReconnecting),
		bus.RequestUnsent(err), errors.As(err, &answered):
		return false
	}
	return true
}

func forwardUnsettled(err error) bool {
	return leavesStoreUnsettled(err) || !forwardRefused(err) && forwardMayHaveStored(err)
}

func (s *roleSend) settledBeforeForward(ctx context.Context, entry session.SessionEntry) bool {
	verdict := beforeForward(s.item, s.holder, entry, s.d.confirmed.Seen)
	switch verdict.kind {
	case forwardAllowed:
		return false
	case forwardEcho:
		if earlier, seq, stored := s.d.confirmed.Forward(forwardRequest(s.item)); stored {
			s.deliveredHeld(ctx, earlier, seq, sendSkipped)
		} else {
			s.delivered(sendSkipped, s.shown, s.holder)
		}
	case forwardRepeat:
		seq, recorded := s.d.confirmed.Stored(bus.MsgIDKey(s.item), s.holder)
		if !recorded {
			return false
		}
		held, _, withdrawn, answered := s.standing(ctx, seq)
		if answered {
			return true
		}
		if withdrawn {
			return false
		}
		s.d.confirmed.RecordForward(forwardRequest(s.item), s.holder, seq)
		s.deliveredCopy(held, s.holder, sendDedupe)
	default:
		s.refuse(nil, func() {
			s.record.holder = s.holder
			refusal := verdict.refusal
			if s.shown.State == roles.Unclaimed {
				refusal = fmt.Sprintf("the holder of role %s cannot take this message's delivery mode", s.role)
			}
			s.record.refuseWith(s.w, http.StatusForbidden, outcomeCapabilityRefused, listenerwire.CapabilityRefusal{
				Error:  refusal,
				Reason: string(sendCapability),
				Holder: s.shown.Holder,
			})
			s.settle(sendCapability)
		})
	}
	return true
}

// forwardInFlightElsewhere marks, among a send's unsettled forwards, a holder whose pair another lane is forwarding now.
const forwardInFlightElsewhere = "ledger-in-flight:"

var errForwardInFlightElsewhere = errors.New("another delivery lane of this machine is forwarding this message to the holder now, and its forward may land")

// roleSendLedgerWait is the longest that a role send waits for the delivery ledger's answer before it forwards. A
// ledger that answers later changes nothing for the send, and its answer is settled when it comes.
const roleSendLedgerWait = 500 * time.Millisecond

// ledgerAsk is a role send's ask of the delivery ledger for one pair. The send waits for the answer for a short while
// only, so the answer can come after the send stopped waiting, and settle gives it what to do with the answer then.
type ledgerAsk struct {
	holder  string
	mu      sync.Mutex
	arrived bool
	attempt dedupe.Attempt
	err     error
	late    func(dedupe.Attempt, error)
	done    chan struct{}
}

func startLedgerAsk(ledger dedupe.Ledger, key, holder string, intended ...dedupe.Forward) *ledgerAsk {
	ask := &ledgerAsk{holder: holder, done: make(chan struct{})}
	go func() {
		attempt, err := ledger.Attempt(key, holder, intended...)
		ask.mu.Lock()
		ask.arrived, ask.attempt, ask.err = true, attempt, err
		late := ask.late
		ask.mu.Unlock()
		close(ask.done)
		if late != nil {
			late(attempt, err)
		}
	}()
	return ask
}

// wait waits for the answer until ctx ends, and reports whether it came.
func (a *ledgerAsk) wait(ctx context.Context) (dedupe.Attempt, bool, error) {
	select {
	case <-a.done:
	case <-ctx.Done():
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.attempt, a.arrived, a.err
}

// settle runs settled on the answer: now if it came, else when it comes. It is called once for an ask.
func (a *ledgerAsk) settle(settled func(dedupe.Attempt, error)) {
	a.mu.Lock()
	if !a.arrived {
		a.late = settled
		a.mu.Unlock()
		return
	}
	attempt, err := a.attempt, a.err
	a.mu.Unlock()
	settled(attempt, err)
}

// giveUp settles an ask whose pair the send did not confirm: an attempt it took is given up, now or when it comes.
func (a *ledgerAsk) giveUp(cfg listenerDeliveryHandlerConfig, item contracts.Envelope) {
	a.settle(func(attempt dedupe.Attempt, err error) {
		if err == nil {
			clearLedgerAttempt(cfg, item, attempt)
		}
	})
}

// releaseAsk gives up the send's ask, if it still holds one.
func (s *roleSend) releaseAsk() {
	if s.ask != nil {
		s.ask.giveUp(*s.d.delivery, s.item)
		s.ask = nil
	}
}

// askFor hands confirm the send's ask for holder, or nil where the send holds none for holder.
func (s *roleSend) askFor(holder string) *ledgerAsk {
	ask := s.ask
	if ask == nil || ask.holder != holder {
		return nil
	}
	s.ask = nil
	return ask
}

// deliveredBefore asks the delivery ledger whether another lane already delivered this message to the holder under
// its key, as the kept lane's hand-over asks before it forwards, and answers the send as a repeat of the copy the
// holder still holds. An attempt another lane holds at the pair is a forward that may still land: this pass forwards
// nothing, and the send tries again within its window. Where that attempt is this process's own and means to forward
// under msgID, the message id of this send's own forward of sent, as a send again under the key does, the stream stores
// one copy of the two forwards: the send forwards alongside it for the rest of its passes to the holder, as it did
// before it asked the ledger. An attempt this check takes, naming that forward, is held through the forward, so a
// hand-over of the message to the holder waits for it, and confirm records the forward with it; the send gives it up
// where it confirms nothing. A ledger it cannot read, or that does not answer within roleSendLedgerWait, changes
// nothing.
func (s *roleSend) deliveredBefore(ctx context.Context, sent contracts.Envelope, msgID string) (answered, busy bool) {
	cfg := *s.d.delivery
	inFlight := forwardInFlightElsewhere + s.holder
	if s.alongside == s.holder {
		return false, false
	}
	if s.ask != nil {
		if s.ask.holder == s.holder {
			return false, false
		}
		s.releaseAsk()
	}
	unavailable := func(err error) {
		cfg.logger.Warn(ledgerUnavailableLine,
			slog.String("operation", "attempt"),
			slog.String("role", s.role),
			slog.String("session_id", s.holder),
			slog.String("event_id", s.item.EventID),
			slog.String("dedupe_key", s.item.DedupeKey),
			slog.String("error", err.Error()))
	}
	intended := dedupe.Forward{Digest: forwardDigest(s.holder, s.item.SourceSession, sent.DedupeKey, sent), Holder: s.holder, MsgID: msgID}
	ask := startLedgerAsk(cfg.ledger, bus.MsgIDKey(s.item).String(), s.holder, intended)
	waitCtx, cancel := clock.Real().WithTimeout(ctx, min(roleSendLedgerWait, max(forwardWindow(ctx, s.d.client)/2, 0)))
	attempt, arrived, err := ask.wait(waitCtx)
	cancel()
	switch {
	case !arrived:
		unavailable(fmt.Errorf("the ledger did not answer within %s", roleSendLedgerWait))
		s.ask = ask
		return false, false
	case err != nil:
		unavailable(err)
		return false, false
	}
	switch attempt.Verdict {
	case dedupe.Proceed:
		s.ask = ask
	case dedupe.InFlight, dedupe.Deferred:
		if attempt.Verdict == dedupe.InFlight && slices.ContainsFunc(attempt.Holding, func(held dedupe.Forward) bool { return held.Holder == s.holder && held.MsgID == msgID }) {
			s.alongside = s.holder
			break
		}
		s.leaveForwardUnsettled(inFlight, fmt.Errorf("%w: role %s: event %s may be stored: %w", bus.ErrUnacknowledged, s.role, s.item.EventID, errForwardInFlightElsewhere))
		return false, true
	case dedupe.Delivered:
		held, seq, found, read := s.heldDelivery(ctx, attempt.Forwards)
		if !read {
			return true, false
		}
		if found {
			s.settleForward(inFlight)
			key := bus.MsgIDKey(s.item)
			// The in-process record of a stored copy is read back as a copy under the send's own key, so only such a
			// copy goes into it; a hand-over's forward of a takeover's copy is found again through the ledger.
			if held.DedupeKey == s.forwardedTo(s.holder).DedupeKey {
				s.d.confirmed.RecordStored(key, s.holder, seq)
			}
			s.d.confirmed.RecordForward(forwardRequestOf(s.item, key), s.holder, seq)
			s.deliveredCopy(held, s.holder, sendDedupe)
			return true, false
		}
	}
	s.settleForward(inFlight)
	return false, false
}

// heldDelivery finds the copy of this message that the ledger's forwards record for the holder and that still stands
// on the holder's subject, by the checks of the hand-over's holderTook. read is false where a read it could not make
// has answered the send.
func (s *roleSend) heldDelivery(ctx context.Context, forwards []dedupe.Forward) (held contracts.Envelope, seq uint64, found, read bool) {
	cfg := *s.d.delivery
	senders := []string{s.item.SourceSession}
	if provenDaemons(s.item, s.retention) {
		senders = append(senders, "")
	}
	for _, sender := range senders {
		holder, recorded, ok := recordedForward(forwards, forwardDigest(s.holder, sender, s.item.DedupeKey, s.item))
		if !ok || holder != s.holder || recorded == 0 {
			continue
		}
		copied, stored, err := readHoldersCopy(ctx, cfg, s.holder, recorded)
		if err != nil {
			if errors.Is(err, errStoredCopyRefused) || sequenceGone(ctx, cfg.client, recorded) {
				continue
			}
			s.refused(err)
			return contracts.Envelope{}, 0, false, false
		}
		under, err := heldUnderKey(ctx, cfg, s.role, s.holder, s.item, copied, stored)
		if err != nil {
			s.maybeStored(err)
			return contracts.Envelope{}, 0, false, false
		}
		if !under || !sameKeptMessage(s.item, s.retention, copied) {
			continue
		}
		if s.vouched != nil && dispatchWrote(copied, stored) {
			return copied, recorded, true, true
		}
		withdrawn, err := lateFrameWithdrawn(ctx, cfg, copied, stored, roleframe.RoleOf(copied))
		if err != nil {
			s.maybeStored(err)
			return contracts.Envelope{}, 0, false, false
		}
		if !withdrawn {
			return copied, recorded, true, true
		}
	}
	return contracts.Envelope{}, 0, false, true
}

func sendToRole(ctx context.Context, w http.ResponseWriter, r *http.Request, scope *edgeScope, private *privateHold, record *requestRecord, d *listenerDeps, item contracts.Envelope, sender requestSender, request listenerwire.PublishRequest, role string, arrived time.Time, warnings []string, retention bus.Keep, receiptProject string, vouched *vouchedSend) {
	send := &roleSend{w: w, record: record, d: d, ctx: ctx, scope: scope, private: private, item: item, sender: sender,
		expectsReply: request.ExpectsReply, role: role, keep: request.Keep == nil || *request.Keep,
		retention: retention, connectedOnly: request.ConnectedOnly,
		handoffAsked: request.Handoff, arrived: arrived, warnings: warnings, vouched: vouched}
	if side := d.sides.of(role); !side.listener() {
		send.pass(r, request, side)
		return
	}
	record.writeRoleSend()
	defer send.releaseAsk()
	send.countTooLarge(r)
	if vouched == nil {
		named := item.SourceSession
		if record.handedOver() && sender.daemon {
			named = sender.tokenSession
		}
		send.item.Sender = senderStamp(ctx, d.clk(), d.registry, d.sessions, named, contracts.SubjectProjects(item.Topic)...)
	}
	if err := d.tooLargeToPublish(send.item, bus.StoredMsgID(send.item), d.client.TooLargeToPublishAs); err != nil {
		send.refused(err)
		return
	}
	budget, cancelBudget := d.clk().WithDeadline(ctx, arrived.Add(listenerSendRequestBudget))
	firstCtx, cancelFirst := clock.WithShownDeadline(budget)
	resolvedAt := d.delivery.now()
	first, err := send.resolve(firstCtx)
	cancelFirst()
	cancelBudget()
	if err != nil {
		send.unresolved(err)
		return
	}
	if first.State != roles.Live {
		send.noHolder(first)
		return
	}
	send.hold(first)
	if send.settledBeforeForward(ctx, first.Entry) {
		return
	}
	checked := send.holder
	resolved := first
	past := pastWithdrawn{keep: bus.ForwardKeep(send.origin(), retention)}
	if vouched != nil {
		past.keep.Since = arrived
	}
	past.keep.OriginDropped = originDropReport(*d.delivery, originCopyRoute, send.origin())
	pastLate := false
	var beyond pastPlanted
	for pass := 0; ; pass++ {
		if pass > 0 || !sessionIsLive(first.HolderState) || roles.ResolutionTooOld(resolvedAt, d.delivery.now()) {
			resolvedAt = d.delivery.now()
			resolved, err = send.resolve(ctx)
			if err != nil && ctx.Err() != nil {
				break
			}
			if _, away := awayOf(err); away {
				send.refused(err)
				return
			}
		}
		if resolved.Holder != "" {
			send.hold(resolved)
		}
		switch {
		case err != nil:
		case resolved.State == roles.Unclaimed && len(send.unsettled) > 0:
			send.windowEnded()
			return
		case resolved.State == roles.Unclaimed || resolved.State == roles.Lapsed && (send.connectedOnly || send.older != nil && len(send.unsettled) == 0):
			send.noHolder(resolved)
			return
		case resolved.State == roles.Live:
			if send.holder != checked {
				checked = send.holder
				if send.settledBeforeForward(ctx, resolved.Entry) {
					return
				}
			}
			if send.behindKept(ctx) {
				break
			}
			subject := contracts.LegacyAgentSubject(send.holder)
			forwarded := send.forwardedTo(send.holder)
			attempt, sentAs, keep := past.forward(forwarded, send.holder, subject, resolvedAt)
			msgID := beyond.from(sentAs)
			answered, busy := send.deliveredBefore(ctx, attempt, msgID)
			if answered {
				return
			}
			if busy {
				break
			}
			window := forwardWindow(ctx, d.client)
			if window <= 0 {
				send.windowEnded()
				return
			}
			attempt.HolderEpoch = envelopeHolderEpoch(send.holderEpoch)
			if past.msgID == "" && send.keep {
				key := sendersKey(item.DedupeKey)
				keep.Receipt = owedReceipt(role, msgID, key, send.item, retention)
				if receiptProject != "" {
					keep.Receipt = bus.KeptReceipt{ID: receiptKeyPrefix + role + "." + msgID, Key: key, Role: role, Project: receiptProject}
				}
			}
			if past.msgID == "" && attempt.Source == "dispatch" {
				if err := d.client.FirstCopyTooLarge(attempt, msgID, keep); err != nil {
					send.refused(err)
					return
				}
			}
			if err := d.stampedTooLarge(attempt); err != nil {
				send.refused(err)
				return
			}
			if err := d.client.RelayFrameTooLarge(subject, attempt, msgID, keep); err != nil {
				send.refused(err)
				return
			}
			if err := roleCopyAdmissionTooLarge(d.client, role, attempt, keep); err != nil {
				send.refused(err)
				return
			}
			send.attempts++
			ack, err := d.delivery.forwardAndWait(ctx, subject, attempt, msgID, window, keep)
			if err == nil {
				send.record.charge.stored()
				if ack.Duplicate && send.planted(ctx, ack.Sequence) {
					send.settleForward(msgID)
					beyond = pastPlanted{sentAs: sentAs, msgID: pastOtherMsgID(bus.KeyedMsgID(forwarded, subject), ack.Sequence)}
					continue
				}
				answered, withdrawn := send.answeredLateForward(ctx, resolvedAt, attempt, msgID, past.keep, ack)
				if answered {
					return
				}
				if withdrawn != nil {
					if pastLate {
						send.maybeStored(fmt.Errorf("%w: role %s: event %s was stored late for its holder %s twice, and both were withdrawn",
							errLateFrameUnsettled, role, item.EventID, cmp.Or(send.shown.Holder, "(none)")))
						return
					}
					pastLate = true
					past = *withdrawn
					send.settleForward(msgID)
					fresh, cancelFresh := d.clk().WithTimeout(context.WithoutCancel(send.ctx), publishDeliveryWindow)
					defer cancelFresh()
					var cancelShown context.CancelFunc
					ctx, cancelShown = clock.WithShownDeadline(fresh)
					defer cancelShown()
					send.ctx = ctx
					continue
				}
				held := attempt
				if ack.Duplicate {
					var stored bus.StoredMessage
					var withdrawn, answered bool
					if held, stored, withdrawn, answered = send.standing(ctx, ack.Sequence); answered {
						return
					}
					if withdrawn {
						send.settleForward(msgID)
						past = pastWithdrawn{frame: held, holder: send.holder, msgID: withdrawnForwardMsgID(msgID, ack.Sequence), keep: keepPastWithdrawn(*d.delivery, originCopyRoute, past.keep, stored)}
						continue
					}
				}
				d.confirm(item, held, send.holder, ack.Sequence, send.askFor(send.holder))
				if ack.Duplicate || past.msgID != "" {
					send.deliveredCopy(held, send.holder, sendDelivered)
					return
				}
				send.item.HolderEpoch = attempt.HolderEpoch
				send.delivered(sendDelivered, send.shown, send.holder)
				return
			}
			if errors.Is(err, bus.ErrDuplicateWithoutSequence) {
				send.record.charge.stored()
				send.deliveredHeld(ctx, send.holder, 0, sendDelivered)
				return
			}
			if _, away := awayOf(err); away {
				send.refused(err)
				return
			}
			if forwardRefused(err) && !leavesStoreUnsettled(err) {
				send.refused(err)
				return
			}
			send.record.charge.stored()
			send.unanswered = true
			if earlierAttemptInProcess(err) {
				send.leaveForwardUnsettled(msgID, send.shownForwardError("edge listener's role send ended while an earlier forward was in process; its answer names no holder", err))
			} else if forwardUnsettled(err) {
				send.leaveForwardUnsettled(msgID, fmt.Errorf("%w: role %s: event %s may be stored: the stream did not acknowledge an earlier forward of it: %w",
					bus.ErrUnacknowledged, role, item.EventID, send.shownForwardError("edge listener's role forward went unacknowledged; its answer names no holder", err)))
			}
		}
		if !pauseBeforeRetry(ctx) {
			break
		}
	}
	send.reportOlderKept()
	send.windowEnded()
}

func (s *roleSend) forwardedTo(holder string) contracts.Envelope {
	forwarded := s.item
	forwarded.DedupeKey = callersForwardKey(s.item)
	if s.vouched != nil {
		forwarded.DedupeKey = contracts.RoleForwardDedupeKey(s.item, holder)
	}
	return forwarded
}
