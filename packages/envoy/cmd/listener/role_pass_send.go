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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const keptHandOverWait = 2 * time.Second

type vouchedSend struct {
	envelope contracts.Envelope
	attempt  int
}

type passedKindKey struct{}

func withPassedCaller(ctx context.Context, caller native.VerifiedDelegatedCaller) (context.Context, error) {
	ctx = context.WithValue(ctx, passedKindKey{}, caller.Kind)
	scope := caller.Scope
	if caller.Identity == "" || !scope.MaySend() {
		return nil, errors.New("the hand-over names no caller that may send")
	}
	switch caller.Kind {
	case native.RoleCallerDispatch:
		if scope.Scope != native.RoleScopeAll {
			return nil, errors.New("Dispatch sends to every project, and the hand-over's caller does not")
		}
		return ctx, nil
	case native.RoleCallerSession:
		if caller.Session != caller.Identity || scope.Scope == native.RoleScopeAll {
			return nil, errors.New("the hand-over's session is not its caller, or holds a service's scope")
		}
		return withBrokerCaller(ctx, ciphertoken.Caller{Session: caller.Session, Projects: scope.Projects, ProjectScope: scope.Scope}), nil
	case native.RoleCallerDaemon:
		if scope.Scope != native.RoleScopeNamed || len(scope.Projects) != 1 {
			return nil, errors.New("a Legion daemon sends for one project, and the hand-over's caller does not name one")
		}
		return withBrokerCaller(ctx, ciphertoken.Caller{
			Session: ciphertoken.LegionDaemonSessionPrefix + scope.Projects[0], Projects: scope.Projects, ProjectScope: ciphertoken.ProjectScopeNamed, LegionStatus: true,
		}), nil
	}
	return nil, fmt.Errorf("the publish route knows no caller of kind %q", caller.Kind)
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
			return item.SourceSession == "" && held.SourceSession == "" && !contracts.IsLegionDaemonKey(item.DedupeKey) && sameMessage(item, held)
		}
	}
	return nil
}

func sameMessage(item, held contracts.Envelope) bool {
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

func readPassedSend(pass native.RolePassRequest) (listenerwire.PublishRequest, *vouchedSend, error) {
	refuse := func(format string, args ...any) (listenerwire.PublishRequest, *vouchedSend, error) {
		return listenerwire.PublishRequest{}, nil, fmt.Errorf(format, args...)
	}
	var envelope contracts.Envelope
	if err := json.Unmarshal(native.StatedEnvelope(pass.Envelope), &envelope); err != nil {
		return refuse("the envelope cannot be read: %w", err)
	}
	lane, isRole := strings.CutPrefix(envelope.Topic, contracts.RoleTopicPrefix)
	if !isRole {
		return refuse("only a message to a role's topic (%s<role>) is handed over, not one to %q", contracts.RoleTopicPrefix, envelope.Topic)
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
	vouched := &vouchedSend{envelope: envelope, attempt: 1}
	switch kind := bus.ClassifyKeptCopy(envelope); {
	case kind == bus.KeptCopyOutbox && namesDispatchEvent(envelope):
		request.Handoff = new(false)
	case kind == bus.KeptCopyDispatchDelivery:
	default:
		return refuse("the envelope is neither a post of Dispatch's nor an event of an issue: its source is %q, its dedupe_key %q and its source_event_id %q",
			envelope.Source, envelope.DedupeKey, envelope.SourceEventID)
	}
	if pass.PublicationID != envelope.DedupeKey {
		claim, _ := contracts.RoleClaimOf(lane)
		vouched.attempt = bus.KeptCopyAttempt(pass.PublicationID, envelope.DedupeKey, claim.Key)
		if vouched.attempt < 2 || pass.PublicationID != bus.KeptAttemptMsgID(envelope.DedupeKey, claim.Key, vouched.attempt) {
			return refuse("publication_id %q is neither the envelope's dedupe_key nor the id of a later attempt to keep it for role %s", pass.PublicationID, claim.Key)
		}
	}
	return request, vouched, nil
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

func (s *roleSend) keepForNextHolder(retention bus.Keep) (keptRoleCopy, error) {
	if s.vouched == nil {
		return keepForNextHolder(*s.d.delivery, s.role, s.item, retention)
	}
	if err := keepsNothing(*s.d.delivery, s.role); err != nil {
		return keptRoleCopy{}, err
	}
	return keepRoleMessageUnder(*s.d.delivery, s.role, s.item, bus.KeptAttemptMsgID(s.item.DedupeKey, s.role, s.vouched.attempt), retention)
}

type olderKept struct {
	stored bus.StoredMessage
	err    error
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
	s.older = older
	if !s.handingOver {
		s.handingOver = startHandover(*s.d.delivery, s.role, runKeptRoleDrain)
	}
	return true
}

func (s *roleSend) readOlderKept(ctx context.Context) (*olderKept, error) {
	lane := keptLane{role: s.role}
	head, err := readKeptLaneHead(ctx, s.d.delivery.client, lane)
	if err != nil || !head.left {
		return nil, err
	}
	next, err := s.nextOlderKept(ctx, lane, head.cursor.Kept)
	if err != nil {
		return nil, err
	}
	if frame, err := roleframe.Read(next.stored.Data); err == nil && bus.MsgIDKey(frame.Envelope()) == bus.MsgIDKey(s.item) {
		return nil, nil
	}
	return &olderKept{stored: next.stored}, nil
}

// nextOlderKept goes past a stretch that a drain gives up, since no copy of it is handed over. The drain waits at a
// copy that the stream's leader cannot read, but the send does not, as at any other unreadable kept message.
func (s *roleSend) nextOlderKept(ctx context.Context, lane keptLane, after uint64) (keptNext, error) {
	for {
		next, searched, err := nextKeptCopy(ctx, *s.d.delivery, lane, after, s.searched)
		s.searched = searched
		var gap *keptGap
		var unread *keptCopyUnread
		switch {
		case errors.As(err, &gap):
			after = gap.to
		case errors.As(err, &unread):
			return keptNext{}, fmt.Errorf("%w: %w", bus.ErrUnreadableSubject, err)
		default:
			return next, err
		}
	}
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

func (s *roleSend) settleKeptCopy() bool {
	if _, err := s.readOlderKept(s.ctx); errors.Is(err, bus.ErrUnreadableSubject) {
		s.passUnreadKept(err)
		startHandover(*s.d.delivery, s.role, runKeptRoleDrain)
		return true
	}
	return handOverKeptCopy(*s.d.delivery, s.role)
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
	if frame, err := roleframe.Read(s.older.stored.Data); err == nil {
		attrs = append(attrs, slog.String("older_event_id", frame.Envelope().EventID))
	}
	logger.LogEvent(slog.LevelWarn, "listener role send ended behind an older message that is kept for its role",
		append(attrs, slog.Uint64("older_sequence", s.older.stored.Sequence),
			slog.Duration("older_age", s.d.delivery.now().Sub(keptCopyStart(s.older.stored))))...)
}

func handOverKeptCopy(cfg listenerDeliveryHandlerConfig, role string) bool {
	ended := make(chan bool, 1)
	if !startHandover(cfg, role, func(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string) {
		ctx, cancel := clock.WithShownTimeout(cfg.clk(), ctx, roleKeepHandoverWindow)
		defer cancel()
		lanes, err := drainKeptLanes(ctx, cfg, role, cfg.now)
		reportKeptRoleDrain(cfg, role, err)
		ended <- err == nil && ctx.Err() == nil && !slices.ContainsFunc(lanes, func(lane keptLaneOutcome) bool { return lane.handover.unsettled })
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
