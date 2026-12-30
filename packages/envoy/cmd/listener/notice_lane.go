package main

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func newNoticeIdentity() bus.NoticeIdentity {
	return bus.NoticeIdentity{Nonce: id.New(), EventID: id.New(), DedupeKey: bus.PublishDedupePrefix + id.New()}
}

func identifyNotice(letter contracts.Envelope, identity bus.NoticeIdentity) (contracts.Envelope, string, error) {
	msgID, err := native.NoticeKeptMessageID(identity.Nonce)
	if err != nil {
		return contracts.Envelope{}, "", err
	}
	letter.EventID, letter.DedupeKey = identity.EventID, identity.DedupeKey
	return letter, msgID, nil
}

type sessionNoticePath struct {
	subject, session string
	onLane           bool
	reason           error
}

func chooseSessionNoticePath(ctx context.Context, cfg listenerDeliveryHandlerConfig, session string) (sessionNoticePath, error) {
	path := sessionNoticePath{subject: contracts.LegacyAgentSubject(session), session: session}
	lane, err := native.NoticeSubject(contracts.NoProject, session)
	if err != nil {
		path.reason = err
		return path, nil
	}
	path.onLane, err = cfg.client.CapturesNow(ctx, lane)
	if err != nil {
		return sessionNoticePath{}, fmt.Errorf("read the stream before sending session %s's notice: %w", session, err)
	}
	if path.onLane {
		path.subject = lane
	}
	return path, nil
}

const agentSubjectNoticeLine = "listener sent a notice on an agent subject"

func (path sessionNoticePath) publish(ctx context.Context, cfg listenerDeliveryHandlerConfig, notice contracts.Envelope, msgID string) error {
	err := cfg.publishDeadLetter(ctx, path.subject, notice, msgID)
	if path.onLane || notSent(err) || err != nil && !forwardUnsettled(err) {
		return err
	}
	level := slog.LevelInfo
	attrs := []slog.Attr{slog.String("event_id", notice.EventID), slog.String("session_id", path.session)}
	if path.reason != nil {
		level = slog.LevelWarn
		attrs = append(attrs, slog.String("reason", path.reason.Error()))
	}
	if err != nil {
		attrs = append(attrs, slog.String("error", err.Error()))
	}
	cfg.logger.LogEvent(level, agentSubjectNoticeLine, attrs...)
	return err
}

func publishSessionNotice(ctx context.Context, cfg listenerDeliveryHandlerConfig, session string, notice contracts.Envelope, msgID string) error {
	path, err := chooseSessionNoticePath(ctx, cfg, session)
	if err != nil {
		return err
	}
	return path.publish(ctx, cfg, notice, msgID)
}
