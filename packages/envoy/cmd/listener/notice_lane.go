package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

var errNoticeLaneRequired = errors.New("source check requires a stored notice lane")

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
	refusal          error
}

func chooseSessionNoticePath(ctx context.Context, cfg listenerDeliveryHandlerConfig, session string) (sessionNoticePath, error) {
	path := sessionNoticePath{subject: contracts.LegacyAgentSubject(session), session: session}
	lane, err := native.NoticeSubject(contracts.NoProject, session)
	if err != nil {
		path.reason = err
		if cfg.client.SourceCheckEnabled() {
			path.refusal = fmt.Errorf("%w: session %s has no notice subject: %v", bus.ErrRefused, session, err)
		}
		return path, nil
	}
	path.onLane, err = cfg.client.CapturesNow(ctx, lane)
	if err != nil {
		return sessionNoticePath{}, fmt.Errorf("read the stream before sending session %s's notice: %w", session, err)
	}
	if path.onLane {
		path.subject = lane
	} else if cfg.client.SourceCheckEnabled() {
		return sessionNoticePath{}, fmt.Errorf("%w for session %s: the notifications stream does not store %s", errNoticeLaneRequired, session, lane)
	}
	return path, nil
}

const agentSubjectNoticeLine = "listener sent a notice on an agent subject"

func (path sessionNoticePath) publish(ctx context.Context, cfg listenerDeliveryHandlerConfig, notice contracts.Envelope, msgID string) error {
	if path.refusal != nil {
		return path.refusal
	}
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
