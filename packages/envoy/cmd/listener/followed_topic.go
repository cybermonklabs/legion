package main

import (
	"errors"
	"log/slog"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
)

type followedTopicVerdict uint8

const (
	takeFollowedTopic followedTopicVerdict = iota
	followedTopicEcho
	followedTopicModeUnreadable
	followedTopicModeNotAdvertised
)

func judgeFollowedTopic(sessions *session.SessionRegistry, sessionID string, item contracts.Envelope, mode string, modeErr error) (followedTopicVerdict, *session.SessionEntry, error) {
	var target *session.SessionEntry
	if entry, err := sessions.Get(sessionID); err == nil {
		target = &entry
	}
	if item.SourceSession != "" && item.SourceSession == sessionID {
		return followedTopicEcho, target, nil
	}
	if modeErr != nil {
		return followedTopicModeUnreadable, target, modeErr
	}
	if target == nil {
		return takeFollowedTopic, nil, nil
	}
	if mode != "" && !hasCapability(target.Capabilities, mode) {
		return followedTopicModeNotAdvertised, target, errors.New("the session does not advertise delivery mode " + mode)
	}
	return takeFollowedTopic, target, nil
}

func fanoutRefusalOutcome(sessionID string, item contracts.Envelope, verdict followedTopicVerdict, mode string, attempt dedupe.Attempt, keep bool) deliveryOutcome {
	settle := settleClear
	if keep {
		settle = settleKeep
	}
	switch verdict {
	case followedTopicEcho:
		return deliveryOutcome{
			sessionID:    sessionID,
			metricStatus: "skipped",
			log: func(logger *logging.Logger) {
				logger.DeliveryLog(slog.LevelInfo, "listener skip echo", sessionID, item.Topic, item.EventID, "skipped")
			},
		}
	case followedTopicModeUnreadable:
		return deliveryOutcome{
			sessionID:    sessionID,
			attempt:      attempt,
			metricStatus: "failed",
			log: func(logger *logging.Logger) {
				logger.DeliveryLog(slog.LevelWarn, "listener delivery mode cannot be read unambiguously", sessionID, item.Topic, item.EventID, "failed")
			},
			exceptionReason:               "delivery_failed",
			fanoutRefusal:                 true,
			settle:                        settle,
			exceptionFailureClearsAttempt: keep,
		}
	default:
		return deliveryOutcome{
			sessionID:    sessionID,
			attempt:      attempt,
			metricStatus: "failed",
			log: func(logger *logging.Logger) {
				logger.DeliveryLog(slog.LevelWarn, "listener subscriber does not advertise delivery mode", sessionID, item.Topic, item.EventID, "failed", slog.String("mode", mode))
			},
			exceptionReason:               "delivery_failed",
			fanoutRefusal:                 true,
			settle:                        settle,
			exceptionFailureClearsAttempt: keep,
		}
	}
}
