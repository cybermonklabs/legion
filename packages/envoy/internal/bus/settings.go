package bus

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ReplicasEnvVar, StreamMaxBytesEnvVar and SessionMaxAgeEnvVar are the deployment settings
// WithReplicas, WithStreamMaxBytes and the session registry's maximum age carry. Each program
// reads them itself and hands the bus their values; the bus names them in a server's refusal of a
// stream or a bucket that carries one (refusedSettings).
const (
	ReplicasEnvVar       = "ENVOY_NATS_REPLICAS"
	StreamMaxBytesEnvVar = "ENVOY_STREAM_MAX_BYTES"
	SessionMaxAgeEnvVar  = "ENVOY_SESSION_MAX_AGE"
)

// MaxReplicas is the most copies NATS keeps of a stream or a bucket, and so the largest
// ReplicasEnvVar ParseNATSReplicas takes. aws:WebhookListener's rendering
// (github.com/sjawhar/envoy/infra/aws/rendering) refuses a larger natsReplicas by this bound, so a
// component never deploys a listener its configuration would refuse.
const MaxReplicas = 5

// SenderMessagesPerMinuteEnvVar and SenderMessageBurstEnvVar are the operator's limit on the
// messages each agent session sends: how many a minute, and how many at once. They live here,
// with MaxSenderMessagesPerMinute and their one parse ParseSenderLimit, because envoy-listener and
// envoy-catchup both read them, and envoy-infra's listener settings
// (github.com/sjawhar/envoy/infra/core), which may not compile a listener package, name the same
// variables. No bus client is limited by them.
const (
	SenderMessagesPerMinuteEnvVar = "ENVOY_SENDER_MESSAGES_PER_MINUTE"
	SenderMessageBurstEnvVar      = "ENVOY_SENDER_MESSAGE_BURST"
)

// MaxSenderMessagesPerMinute is the largest SenderMessagesPerMinuteEnvVar the programs take:
// one message a millisecond, past which a rate limits nothing a session does. ParseSenderLimit and
// envoy-infra's check of a component's inputs both read it, so a component never deploys a
// program that would refuse its value.
const MaxSenderMessagesPerMinute = 60000

// ParseSenderLimit reads SenderMessagesPerMinuteEnvVar and SenderMessageBurstEnvVar through lookup:
// perMinute messages a minute and burst of them at once, both 0 where the operator set no limit.
// Each value is trimmed and a blank one is unset, as ParseStreamMaxBytes reads its own. An unset
// rate, or 0, is no limit. The rate is a whole number from 0 to MaxSenderMessagesPerMinute, and the
// burst a whole number of 1 or more, which unset equals the rate. Anything else is refused naming
// the variable and the value, and so is a burst with no rate, or with a rate of 0, since it would
// limit nothing.
func ParseSenderLimit(lookup func(string) string) (perMinute, burst int, err error) {
	rawRate := strings.TrimSpace(lookup(SenderMessagesPerMinuteEnvVar))
	rawBurst := strings.TrimSpace(lookup(SenderMessageBurstEnvVar))
	if rawRate != "" {
		parsed, err := strconv.Atoi(rawRate)
		if err != nil || parsed < 0 || parsed > MaxSenderMessagesPerMinute {
			return 0, 0, fmt.Errorf("invalid %s %q: want a whole number of messages a minute from 0 to %d, or unset for no limit",
				SenderMessagesPerMinuteEnvVar, rawRate, MaxSenderMessagesPerMinute)
		}
		perMinute = parsed
	}
	if perMinute == 0 {
		if rawBurst != "" {
			return 0, 0, fmt.Errorf("%s is %q, but %s sets no limit: set a rate, or unset the burst",
				SenderMessageBurstEnvVar, rawBurst, SenderMessagesPerMinuteEnvVar)
		}
		return 0, 0, nil
	}
	burst = perMinute
	if rawBurst != "" {
		parsed, err := strconv.Atoi(rawBurst)
		if err != nil || parsed < 1 {
			return 0, 0, fmt.Errorf("invalid %s %q: want a whole number of messages at once from 1 up, or unset for the rate",
				SenderMessageBurstEnvVar, rawBurst)
		}
		burst = parsed
	}
	return perMinute, burst, nil
}

// ListenerRoleEnvVar is envoy-listener's role, and ListenerRoleHost the one value it takes beside
// unset: the listener of a host, connecting as the NATS user that host's sessions share
// (natsgrant.Host). Such a listener runs fixed consumer names for good: the host user holds no read
// or write of the selection bucket and no fresh name's create, natsgrant.Host is retiring (plan
// E's t-e-59 deletes it), and the cutover's window has the precondition that no host listener runs
// at or after it. So it reads no cutover marker and refuses the fresh mode (cmd/listener,
// guardFixedNaming). The host user holds no stream's create or update either, so such a listener
// owns no stream: its start reads the notification stream (cmd/listener's connectListenerBus). It
// lives here because the listener's parse (internal/config) and envoy-infra's rendering
// (github.com/sjawhar/envoy/infra/core), which may not compile a listener package, name the same
// variable.
const (
	ListenerRoleEnvVar = "ENVOY_LISTENER_ROLE"
	ListenerRoleHost   = "host"
)

// ParseListenerRole reads ListenerRoleEnvVar exactly, as consumernames.ParseMode reads the naming
// mode: unset (or empty) is no role (false), ListenerRoleHost a host's listener (true), and anything
// else, a padded value or one of spaces alone among it, is refused naming the variable and the value.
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

// NotificationsRetentionEnvVar is envoy-listener's setting for WithInterestRetention, and
// NotificationsRetentionLimits and NotificationsRetentionInterest the two values it takes. The
// listener's parse (internal/config) and envoy-infra's listener settings
// (github.com/sjawhar/envoy/infra/core), which may not compile internal/config, both name them.
const (
	NotificationsRetentionEnvVar   = "ENVOY_NOTIFICATIONS_RETENTION"
	NotificationsRetentionLimits   = "limits"
	NotificationsRetentionInterest = "interest"
)

// ParseNotificationsRetention reads NotificationsRetentionEnvVar: unset, blank or limits leaves
// the deployed retention (false), interest asks for interest retention (true), and anything else
// is refused naming the variable and the value.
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

// ParseNATSReplicas reads ReplicasEnvVar, the deployment's replica count: unset or blank is 1,
// and otherwise a whole number from 1 to MaxReplicas. Anything else (0, a negative number, more
// than NATS keeps, a word) is refused naming the variable and the value, at load rather than as a
// server's refusal. envoy-listener (config.Load) uses it for the notification stream and its
// buckets; envoy-dispatch uses it only for the webhook redelivery bucket. Give each shared
// listener the same count: a concurrent ensure can write back the count it read before another
// listener raised it, until the next keeper pass restores it (ConnectOwningStream).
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

// ParseStreamMaxBytes reads StreamMaxBytesEnvVar, the stream's byte limit: unset or blank is 0,
// which sets no limit (a deployed stream keeps the one it has), and otherwise a positive whole
// number of bytes. 0, a negative number or a word is refused naming the variable and the value.
// Only envoy-listener (config.Load) reads it. A deployed limit is never lowered
// (WithStreamMaxBytes), so listeners with different limits leave the largest.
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

// ParseSessionMaxAge reads SessionMaxAgeEnvVar, how long the session bucket keeps a registration
// record: unset or blank is 0, which leaves the deployed bucket's own maximum age exactly as it
// is, and otherwise a positive Go duration ("90m", "2h"). 0, a negative duration or a word is
// refused naming the variable and the value, at load rather than as a server's refusal at the
// bucket. envoy-listener (config.Load) reads the setting through it.
//
// A deployment sets it because the bucket's age is the backstop a record is dropped at, and a
// record dropped before the gone horizon leaves an unresponsive session reading gone. A bucket
// `envoy-infra buckets` creates keeps a record for 2 hours (SessionBucketMaxAge,
// session.BucketMaxAge: the default 1-hour gone horizon plus one hour). That age does not follow
// ENVOY_SESSION_GONE_HORIZON, so a deployment that raises the horizon to 2 hours or more raises
// this setting past it too. A bucket an older build created keeps its 5 minutes until this setting
// raises it, and there a session stalled for six minutes loses the record that says it is only
// unresponsive. The listener applies the value at open and on every pass of its session reaper
// (session.SessionRegistry), so a raise reaches a running deployment within one pass.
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
