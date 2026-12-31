package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const keptHandOverWait = 2 * time.Second

type vouchedSend struct {
	envelope contracts.Envelope
	attempt  int
	origin   string
}

func (v *vouchedSend) firstPublishedOn(topic string) string {
	if v == nil {
		return topic
	}
	return v.origin
}

type passedKindKey struct{}

func withPassedCaller(ctx context.Context, caller native.VerifiedDelegatedCaller) (context.Context, error) {
	ctx = context.WithValue(ctx, passedKindKey{}, caller.Kind)
	scope := caller.Scope
	if err := checkPassedCaller(caller); err != nil {
		return nil, err
	}
	if !scope.MaySend() {
		return nil, errors.New("the hand-over names no caller that may send")
	}
	switch caller.Kind {
	case native.RoleCallerDispatch:
		return context.WithValue(ctx, dispatchPrivateKey{}, true), nil
	case native.RoleCallerDaemon:
		return withBrokerCaller(ctx, ciphertoken.Caller{
			Session: ciphertoken.LegionDaemonSessionPrefix + scope.Projects[0], Projects: scope.Projects, ProjectScope: ciphertoken.ProjectScopeNamed, LegionStatus: true,
		}), nil
	}
	return withBrokerCaller(ctx, ciphertoken.Caller{Session: caller.Session, Projects: scope.Projects, ProjectScope: scope.Scope}), nil
}

func checkPassedCaller(caller native.VerifiedDelegatedCaller) error {
	scope := caller.Scope
	switch {
	case caller.Identity == "":
		return errors.New("the role service names no caller")
	case caller.Kind == native.RoleCallerDispatch && scope.Scope != native.RoleScopeAll:
		return errors.New("Dispatch reaches every project, and the caller that the role service names does not")
	case caller.Kind == native.RoleCallerSession && (caller.Session != caller.Identity || scope.Scope == native.RoleScopeAll):
		return errors.New("the session that the role service names is not its caller, or holds a service's scope")
	case caller.Kind == native.RoleCallerDaemon && (scope.Scope != native.RoleScopeNamed || len(scope.Projects) != 1):
		return errors.New("a Legion daemon calls for one project, and the caller that the role service names does not name one")
	case caller.Kind != native.RoleCallerDispatch && caller.Kind != native.RoleCallerSession && caller.Kind != native.RoleCallerDaemon:
		return fmt.Errorf("the role service names a caller of kind %q, whose calls no listener takes", caller.Kind)
	}
	return nil
}

func passedRepeat(ctx context.Context, item contracts.Envelope) func(held contracts.Envelope) bool {
	switch ctx.Value(passedKindKey{}) {
	case native.RoleCallerDispatch:
		return func(held contracts.Envelope) bool {
			return held.Source == "dispatch" && (item.SourceEventID != "" && held.SourceEventID == item.SourceEventID ||
				!strings.HasPrefix(held.DedupeKey, bus.PublishDedupePrefix) || namesMention(item, held.DedupeKey))
		}
	case native.RoleCallerSession:
		return func(held contracts.Envelope) bool {
			return item.SourceSession == "" && held.SourceSession == "" && !contracts.IsLegionDaemonKey(item.DedupeKey) && sameSend(item, held)
		}
	}
	return nil
}

func sameSend(item, held contracts.Envelope) bool {
	return held.Source == item.Source &&
		held.PayloadSummary == item.PayloadSummary && held.Payload == item.Payload &&
		held.InReplyTo == item.InReplyTo && held.Supersedes == item.Supersedes &&
		held.Urgency == item.Urgency && held.ExpectsReply == item.ExpectsReply
}

func namesMention(item contracts.Envelope, key string) bool {
	for _, mention := range item.MentionDedupeKeys {
		if strings.TrimPrefix(mention, roleForwardDedupePrefix) == strings.TrimPrefix(key, roleForwardDedupePrefix) {
			return true
		}
	}
	return false
}

func readPassedEnvelope(pass native.RolePassRequest) (envelope contracts.Envelope, lane string, err error) {
	envelope, err = listenerwire.DecodeEnvelope(pass.Envelope)
	if err != nil {
		return contracts.Envelope{}, "", fmt.Errorf("the envelope cannot be read: %w", err)
	}
	envelope.Format = 0
	lane, isRole := strings.CutPrefix(envelope.Topic, contracts.RoleTopicPrefix)
	if !isRole {
		return contracts.Envelope{}, "", fmt.Errorf("only a message to a role's topic (%s<role>) is handed over, not one to %q", contracts.RoleTopicPrefix, envelope.Topic)
	}
	return envelope, lane, nil
}

func readPassedSend(pass native.RolePassRequest, envelope contracts.Envelope, lane string) (listenerwire.PublishRequest, *vouchedSend, error) {
	refuse := func(format string, args ...any) (listenerwire.PublishRequest, *vouchedSend, error) {
		return listenerwire.PublishRequest{}, nil, fmt.Errorf(format, args...)
	}
	request, err := passedPublishRequest(envelope)
	if err != nil {
		return refuse("the envelope's expects_reply cannot be read: %w", err)
	}
	request.ConnectedOnly = pass.DeliveryMode == native.RoleDeliveryConnectedOnly
	if pass.Caller.Kind != native.RoleCallerDispatch {
		if pass.PublicationID != envelope.DedupeKey {
			return refuse("publication_id %q is not the envelope's dedupe_key", pass.PublicationID)
		}
		if pass.Caller.Kind == native.RoleCallerDaemon {
			request.Keep, request.Handoff = new(false), new(false)
		}
		return request, nil, nil
	}
	origin, err := native.RoleSendSubject(pass.Caller.Kind, pass.Caller.Identity, "")
	if err != nil {
		return refuse("the hand-over's caller has no subject of its own to send on: %w", err)
	}
	vouched := &vouchedSend{envelope: envelope, attempt: passedAttempt(pass, envelope, lane), origin: origin}
	switch {
	case isOutboxEvent(envelope):
		request.Handoff = new(false)
	case bus.ClassifyKeptCopy(envelope) == bus.KeptCopyDispatchDelivery:
	default:
		return refuse("the envelope is neither a post of Dispatch's nor an event of an issue: its source is %q, its dedupe_key %q and its source_event_id %q",
			envelope.Source, envelope.DedupeKey, envelope.SourceEventID)
	}
	if vouched.attempt == 0 {
		claim, _ := contracts.RoleClaimOf(lane)
		return refuse("publication_id %q is neither the envelope's dedupe_key nor the id of a later attempt to keep it for role %s", pass.PublicationID, claim.Key)
	}
	return request, vouched, nil
}

// passedAttempt is the attempt that publication_id names, or 0 where it names none.
func passedAttempt(pass native.RolePassRequest, envelope contracts.Envelope, lane string) int {
	if pass.PublicationID == envelope.DedupeKey {
		return 1
	}
	claim, _ := contracts.RoleClaimOf(lane)
	attempt := bus.KeptCopyAttempt(pass.PublicationID, envelope.DedupeKey, claim.Key)
	if attempt < 2 || pass.PublicationID != bus.KeptAttemptMsgID(envelope.DedupeKey, claim.Key, attempt) {
		return 0
	}
	return attempt
}

// countedElsewhere reports whether another line stands for this send: Dispatch's outbox writes one for
// each of its events, and a later attempt of a post keeps again what the first one sent.
func countedElsewhere(pass native.RolePassRequest, envelope contracts.Envelope, lane string) bool {
	if pass.Caller.Kind != native.RoleCallerDispatch {
		return false
	}
	keptAgain := bus.ClassifyKeptCopy(envelope) == bus.KeptCopyDispatchDelivery && passedAttempt(pass, envelope, lane) > 1
	return keptAgain || isOutboxEvent(envelope)
}

func isOutboxEvent(envelope contracts.Envelope) bool {
	return bus.ClassifyKeptCopy(envelope) == bus.KeptCopyOutbox && namesDispatchEvent(envelope)
}

func namesDispatchEvent(envelope contracts.Envelope) bool {
	_, err := strconv.ParseUint(envelope.SourceEventID, 10, 63)
	return err == nil
}

func passedPublishRequest(envelope contracts.Envelope) (listenerwire.PublishRequest, error) {
	stated := func(value string) *string {
		if value == "" {
			return nil
		}
		return &value
	}
	request := listenerwire.PublishRequest{
		MessageBody: listenerwire.MessageBody{
			Source:        envelope.Source,
			SourceSession: envelope.SourceSession,
			Message:       envelope.PayloadSummary,
			Payload:       stated(envelope.Payload),
			DedupeKey:     envelope.DedupeKey,
			InReplyTo:     stated(envelope.InReplyTo),
			Supersedes:    stated(envelope.Supersedes),
			Urgency:       stated(envelope.Urgency),
			ExpiresAt:     envelope.ExpiresAt,
		},
		Topic: envelope.Topic,
	}
	if envelope.ExpectsReply == contracts.ExpectsReplyUnset {
		return request, nil
	}
	expectsReply, err := json.Marshal(envelope.ExpectsReply)
	request.ExpectsReply = expectsReply
	return request, err
}

func (s *roleSend) origin() string { return s.vouched.firstPublishedOn(s.item.Topic) }

func (s *roleSend) keepForNextHolder() (keptRoleCopy, error) {
	retention := bus.ForwardKeep(s.origin(), s.retention)
	if s.vouched == nil {
		retention.Keyed = true
		return keepForNextHolder(*s.d.delivery, s.role, s.item, retention)
	}
	if err := keepsNothing(*s.d.delivery, s.role); err != nil {
		return keptRoleCopy{}, err
	}
	identity := bus.KeptCopyIdentity{Key: s.item.DedupeKey, Role: s.role, Attempt: s.vouched.attempt}
	return keepRoleMessageUnder(*s.d.delivery, s.role, s.item, identity, retention)
}

func (s *roleSend) keptByAnEarlierTry() (*keptRoleCopy, error) {
	cfg := *s.d.delivery
	ctx, cancel := clock.WithShownTimeout(cfg.clk(), s.ctx, sendRequestBound(roleHolderReadTimeout))
	defer cancel()
	subjects, err := cfg.client.KeptRoleForLaneSubjects(ctx, s.role)
	if err != nil {
		return nil, fmt.Errorf("list role %s's kept lanes: %w", s.role, err)
	}
	var unknown error
	for _, lane := range keptLanesOf(s.role, subjects) {
		head, err := readKeptLaneHead(ctx, cfg.client, lane)
		if err != nil {
			return nil, err
		}
		for _, gap := range head.cursor.Gaps {
			if gap.Cursor != 0 {
				unknown = fmt.Errorf("read which of role %s's kept messages up to %d were handed over: %w", s.role, gap.Through, lane.unreadCursor())
				continue
			}
			for {
				stored, _, err := nextKeptCopyInGap(ctx, cfg, lane, gap)
				if err != nil {
					return nil, fmt.Errorf("read role %s's kept messages: %w", s.role, err)
				}
				if stored.Sequence == 0 {
					break
				}
				if repeat := s.repeatOfKept(cfg, stored); repeat != nil {
					return repeat, nil
				}
				gap.From = stored.Sequence + 1
			}
		}
		var searched bus.KeptSearch
		for after := head.cursor.Kept; after < head.last; {
			var stored bus.StoredMessage
			stored, searched, err = nextKeptCopyOn(ctx, cfg, lane, after, searched)
			if errors.Is(err, nats.ErrMsgNotFound) {
				break
			}
			if ahead, blocked := errors.AsType[*keptUnreadAhead](err); blocked {
				after = ahead.stretch.Through
				continue
			}
			var awaited *keptWalkAwaited
			if errors.As(err, &awaited) {
				cfg.roleKeepDrains.walks.ask(awaited)
				if awaitKeptLane(ctx, cfg.clk(), time.Time{}, awaited.news) {
					continue
				}
			}
			if err != nil {
				return nil, fmt.Errorf("read role %s's kept messages: %w", s.role, reportedUnread(err))
			}
			after = stored.Sequence
			if repeat := s.repeatOfKept(cfg, stored); repeat != nil {
				return repeat, nil
			}
		}
	}
	return nil, unknown
}

func (s *roleSend) repeatOfKept(cfg listenerDeliveryHandlerConfig, stored bus.StoredMessage) *keptRoleCopy {
	if keptCopyExpired(cfg.now(), stored) {
		return nil
	}
	held, reaches := readKeptCopy(cfg, stored, s.role)
	if !reaches || held.DedupeKey != s.item.DedupeKey || !s.sender.repeats(held) {
		return nil
	}
	return &keptRoleCopy{item: held, until: keptCopyDeadline(stored).UnixMilli(), sequence: stored.Sequence, repeat: true}
}

type olderKept struct {
	stored  bus.StoredMessage
	claimed bool
	err     error
}

func (s *roleSend) behindKept(ctx context.Context) bool {
	if s.vouched == nil {
		return false
	}
	older, err := s.readOlderKept(ctx)
	switch {
	case errors.Is(err, bus.ErrUnreadableSubject):
		s.passUnreadKept(err)
		return false
	case err != nil:
		if s.older == nil {
			s.older = &olderKept{err: err}
		}
		return true
	case older == nil:
		s.older = nil
		return false
	}
	if s.older == nil || older.err == nil {
		s.older = older
	}
	if !s.handingOver && !older.claimed {
		s.handingOver = startKeptRoleDrainWhereNoneRuns(*s.d.delivery, s.role)
	}
	return true
}

func (s *roleSend) readOlderKept(ctx context.Context) (*olderKept, error) {
	cfg, lane := *s.d.delivery, keptLane{role: s.role}
	head, err := readKeptLaneHead(ctx, cfg.client, lane)
	if err != nil || !head.left {
		return nil, err
	}
	if s.older != nil && s.older.err == nil && s.older.stored.Sequence <= head.cursor.Kept {
		s.older = nil
	}
	stored, searched, err := nextKeptCopyOn(ctx, cfg, lane, head.cursor.Kept, s.searched)
	for ahead, blocked := errors.AsType[*keptUnreadAhead](err); blocked; ahead, blocked = errors.AsType[*keptUnreadAhead](err) {
		stored, searched, err = nextKeptCopyOn(ctx, cfg, lane, ahead.stretch.Through, searched)
	}
	s.searched = searched
	claimed := head.cursor.ClaimOutstanding(head.written, s.d.delivery.now)
	var awaited *keptWalkAwaited
	if errors.As(err, &awaited) {
		cfg.roleKeepDrains.walks.ask(awaited)
		return &olderKept{claimed: claimed, err: err}, nil
	}
	if err != nil {
		return nil, reportedUnread(err)
	}
	if checked, refusal := copyrules.ReadStoredFrame(stored.Subject, stored.Data); refusal == "" && bus.MsgIDKey(checked.Envelope()) == bus.MsgIDKey(s.item) {
		return nil, nil
	}
	return &olderKept{stored: stored, claimed: claimed}, nil
}

func (s *roleSend) passUnreadKept(err error) {
	s.older = nil
	if s.warnedUnread {
		return
	}
	s.warnedUnread = true
	s.d.delivery.logger.LogEvent(slog.LevelWarn, "listener role send does not wait for its role's kept messages: NATS lists a kept message, of this role or another, and cannot read it",
		slog.String("role", s.role), slog.String("event_id", s.item.EventID), slog.String("error", err.Error()))
}

func (s *roleSend) reportOlderKept() {
	if s.older == nil {
		return
	}
	logger := s.d.delivery.logger
	attrs := []slog.Attr{slog.String("role", s.role), slog.String("event_id", s.item.EventID)}
	if s.older.err != nil {
		logger.LogEvent(slog.LevelWarn, "listener role send ended because it could not read its role's kept messages",
			append(attrs, slog.String("error", s.older.err.Error()))...)
		return
	}
	if checked, refusal := copyrules.ReadStoredFrame(s.older.stored.Subject, s.older.stored.Data); refusal == "" {
		attrs = append(attrs, slog.String("older_event_id", checked.Envelope().EventID))
	}
	logger.LogEvent(slog.LevelWarn, "listener role send ended behind an older message that is kept for its role",
		append(attrs, slog.Uint64("older_sequence", s.older.stored.Sequence),
			slog.Duration("older_age", s.d.delivery.now().Sub(keptCopyStart(s.older.stored))))...)
}

func handOverKeptCopy(cfg listenerDeliveryHandlerConfig, lane keptLane, seq uint64) bool {
	ended := make(chan bool, 1)
	if !startHandover(cfg, lane.role, func(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string) {
		ctx, cancel := clock.WithShownTimeout(cfg.clk(), ctx, roleKeepHandoverWindow)
		defer cancel()
		lanes, err := drainKeptLanes(ctx, cfg, role, cfg.now, nil)
		endKeptRoleDrain(cfg, role, err)
		unread, others := unreadLanes(err)
		forwardOpen := len(unread) != 0 || slices.ContainsFunc(lanes, func(lane keptLaneOutcome) bool { return lane.handover.unconfirmedGap })
		ended <- others == nil && ctx.Err() == nil &&
			!slices.ContainsFunc(lanes, func(lane keptLaneOutcome) bool { return lane.handover.unsettled }) &&
			!slices.ContainsFunc(unread, func(lane keptLaneFailure) bool { return lane.unconfirmed }) &&
			(!forwardOpen || !mayHaveForwarded(ctx, cfg, lane, seq))
	}) {
		return false
	}
	wait, cancel := cfg.clk().WithTimeout(context.Background(), keptHandOverWait)
	defer cancel()
	select {
	case settled := <-ended:
		return settled
	case <-wait.Done():
		return false
	}
}

func mayHaveForwarded(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, seq uint64) bool {
	readCtx, cancel := clock.WithShownTimeout(cfg.clk(), ctx, listenerClaimReadTimeout)
	defer cancel()
	stored, err := cfg.client.ReadKeptRoleCursorAt(readCtx, lane.role, lane.cursorSubject())
	if err != nil {
		return !errors.Is(err, bus.ErrUnreadableSubject)
	}
	return keptCopyClaimOf(stored.Cursor, seq).forwardUnconfirmed()
}
