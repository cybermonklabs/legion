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

// StreamsOperatorMadeEnvVar is the setting of a program whose streams and buckets other steps
// make: set to 1, the program's start reads every stream and bucket it needs and makes none,
// stopping, naming the store and the step that makes it, when one is missing (MissingStore), but
// a missing copied bucket (CopiedBuckets), which is ErrBucketMissing here as everywhere, since
// `envoy-infra buckets create` makes it; its client runs no keeper, a
// bucket's age is left as its maker set it (SetKeyValueMaxAge, ClearKeyValueMaxAge), and the
// retention switch sends no stream update (switchRetention). The topology Job makes each store
// of its table (topology.Declared), and the hub's session listener, which runs with the setting
// unset, makes the others at its start. Unset, the start makes and reconciles its streams. The bus
// reads it from the connect's environment (WithEnvironment), as it reads the NATS credential, so
// every program connecting through it takes it; ParseStreamsOperatorMade reads the value.
const StreamsOperatorMadeEnvVar = "ENVOY_STREAMS_OPERATOR_MADE"

// ParseStreamsOperatorMade reads StreamsOperatorMadeEnvVar: "1" is on, and unset, blank or "0"
// off. Anything else is refused naming the variable and the value, so a "true" never reads as off
// and has the start make its streams.
func ParseStreamsOperatorMade(raw string) (bool, error) {
	switch value := strings.TrimSpace(raw); value {
	case "", "0":
		return false, nil
	case "1":
		return true, nil
	default:
		return false, fmt.Errorf("invalid %s %q: want 1, or 0 or unset", StreamsOperatorMadeEnvVar, value)
	}
}

const MaxReplicas = 5

const (
	SenderMessagesPerMinuteEnvVar = "ENVOY_SENDER_MESSAGES_PER_MINUTE"
	SenderMessageBurstEnvVar      = "ENVOY_SENDER_MESSAGE_BURST"
)

const MaxSenderMessagesPerMinute = 60000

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

// NoSessionConsumerGrantEnvVar says, set to true, that envoy-listener's NATS user does not hold the
// session consumers' calls or the read of their selection bucket. Dispatch's user
// (natsgrant.Dispatch) holds only two of them, the read of a session consumer's state and a direct
// get from the selection bucket, which Dispatch makes to find where historical mail stands
// (Client.ReadHistoricalMailboxFloor), and the entry of the listener beside it
// (natsgrant.DispatchListener) holds none. A listener so configured sends none of these calls.
// Without the setting, the server refuses the others and the hub and the listener each log the
// refusal at ERROR, and an answered read makes the listener take the grant as held. Neither grant
// holds a hand-over of the role service, so the listener takes none. It lives here because the
// listener's parse (internal/config) and envoy-infra's rendering (github.com/sjawhar/envoy/infra),
// which may not compile a listener package, name the same variable.
const NoSessionConsumerGrantEnvVar = "ENVOY_NO_SESSION_CONSUMER_GRANT"

// ParseNoSessionConsumerGrant reads NoSessionConsumerGrantEnvVar exactly: unset, empty or false is
// false, true is true, and anything else is refused naming the variable and the value.
func ParseNoSessionConsumerGrant(value string) (bool, error) {
	switch value {
	case "", "false":
		return false, nil
	case "true":
		return true, nil
	default:
		return false, fmt.Errorf("%s must be true or false, got %q", NoSessionConsumerGrantEnvVar, value)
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
