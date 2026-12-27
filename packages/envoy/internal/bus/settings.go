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

const (
	ListenerRoleEnvVar   = "ENVOY_LISTENER_ROLE"
	ListenerRoleHost     = "host"
	ListenerRoleDispatch = "dispatch"
)

type ListenerRole string

func (r ListenerRole) IsHost() bool     { return r == ListenerRoleHost }
func (r ListenerRole) IsDispatch() bool { return r == ListenerRoleDispatch }

func ParseListenerRole(value string) (ListenerRole, error) {
	switch value {
	case "":
		return "", nil
	case ListenerRoleHost:
		return ListenerRoleHost, nil
	case ListenerRoleDispatch:
		return ListenerRoleDispatch, nil
	default:
		return "", fmt.Errorf("invalid %s %q: want %s or %s, or leave it unset", ListenerRoleEnvVar, value, ListenerRoleHost, ListenerRoleDispatch)
	}
}

const RoleControlCutoverEnvVar = "ENVOY_ROLE_CONTROL_CUTOVER"

func ParseRoleControlCutover(value string) (bool, error) {
	switch value {
	case "", "false":
		return false, nil
	case "true":
		return true, nil
	default:
		return false, fmt.Errorf("%s must be true or false, got %q", RoleControlCutoverEnvVar, value)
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
		return 0, fmt.Errorf("invalid %s %q: want a positive Go duration such as 90m, or no value", SessionMaxAgeEnvVar, value)
	}
	return maxAge, nil
}
