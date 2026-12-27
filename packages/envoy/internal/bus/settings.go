package bus

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	ReplicasEnvVar       = "ENVOY_NATS_REPLICAS"
	StreamMaxBytesEnvVar = "ENVOY_STREAM_MAX_BYTES"
	SessionMaxAgeEnvVar  = "ENVOY_SESSION_MAX_AGE"
)

const MaxReplicas = 5

const (
	SenderMessagesPerMinuteEnvVar = "ENVOY_SENDER_MESSAGES_PER_MINUTE"
	SenderMessageBurstEnvVar      = "ENVOY_SENDER_MESSAGE_BURST"
)

const MaxSenderMessagesPerMinute = 60000

// MaxSenderRefillTime is the longest refill time (SenderRefillTime) of a sender's budget. Each write
// of a budget's record carries its refill time as the message's TTL, which nats-server adds to the
// store time in int64 nanoseconds; this bound keeps the sum in range.
const MaxSenderRefillTime = 1_000_000_000 * time.Second

// SenderRefillTime is how long an empty budget of burst messages takes to refill at perMinute messages
// a minute, rounded up to whole seconds, and 0 for a rate of 0, which limits nothing. It answers false
// for a refill time above MaxSenderRefillTime.
func SenderRefillTime(perMinute, burst int) (time.Duration, bool) {
	if perMinute == 0 {
		return 0, true
	}
	const longest = int64(MaxSenderRefillTime / time.Second)
	rate, messages := int64(perMinute), int64(burst)
	if messages > longest*rate/60 {
		return 0, false
	}
	return time.Duration((60*messages+rate-1)/rate) * time.Second, true
}

const (
	ListenerRoleEnvVar = "ENVOY_LISTENER_ROLE"
	ListenerRoleHost   = "host"
)

func ParseListenerRole(value string) (bool, error) {
	switch value {
	case "":
		return false, nil
	case ListenerRoleHost:
		return true, nil
	default:
		return false, fmt.Errorf("invalid %s %q: want %s, or leave it unset", ListenerRoleEnvVar, value, ListenerRoleHost)
	}
}

const (
	NotificationsRetentionEnvVar   = "ENVOY_NOTIFICATIONS_RETENTION"
	NotificationsRetentionLimits   = "limits"
	NotificationsRetentionInterest = "interest"
)

func ParseNotificationsRetention(raw string) (bool, error) {
	switch value := strings.TrimSpace(raw); value {
	case "", NotificationsRetentionLimits:
		return false, nil
	case NotificationsRetentionInterest:
		return true, nil
	default:
		return false, fmt.Errorf("%s must be %s or %s, got %q", NotificationsRetentionEnvVar,
			NotificationsRetentionLimits, NotificationsRetentionInterest, value)
	}
}

const NotificationsAllowMsgTTLEnvVar = "ENVOY_NOTIFICATIONS_ALLOW_MSG_TTL"

func ParseNotificationsAllowMsgTTL(value string) (bool, error) {
	switch value {
	case "", "false":
		return false, nil
	case "true":
		return true, nil
	default:
		return false, fmt.Errorf("%s must be true or false, got %q", NotificationsAllowMsgTTLEnvVar, value)
	}
}

func ParseNATSReplicas(raw string) (int, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return 1, nil
	}
	replicas, err := strconv.Atoi(value)
	if err != nil || replicas < 1 || replicas > MaxReplicas {
		return 0, fmt.Errorf("invalid %s %q: want a whole number of copies from 1 to %d", ReplicasEnvVar, value, MaxReplicas)
	}
	return replicas, nil
}

func ParseStreamMaxBytes(raw string) (int64, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return 0, nil
	}
	limit, err := strconv.ParseInt(value, 10, 64)
	if err != nil || limit < 1 {
		return 0, fmt.Errorf("invalid %s %q: want a positive whole number of bytes, or unset for no limit", StreamMaxBytesEnvVar, value)
	}
	return limit, nil
}

func ParseSessionMaxAge(raw string) (time.Duration, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return 0, nil
	}
	maxAge, err := time.ParseDuration(value)
	if err != nil || maxAge <= 0 {
		return 0, fmt.Errorf("invalid %s %q: want a positive Go duration such as 90m, or unset to leave the bucket's own maximum age", SessionMaxAgeEnvVar, value)
	}
	return maxAge, nil
}
