package bus

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ReplicasEnvVar, StreamMaxBytesEnvVar and SessionMaxAgeEnvVar are the deployment settings of the
// replica count, the notification stream's byte limit and the session bucket's age. They are the
// provisioning step's inputs now (`envoy-infra topology apply`, `envoy-infra streams`, which read
// them through ParseNATSReplicas, ParseStreamMaxBytes and ParseSessionMaxAge). A serving program
// makes and changes no store, so each is retired there: one a serving program's environment still
// sets is logged once as retired and changes nothing (RetiredServingSettings).
const (
	ReplicasEnvVar       = "ENVOY_NATS_REPLICAS"
	StreamMaxBytesEnvVar = "ENVOY_STREAM_MAX_BYTES"
	SessionMaxAgeEnvVar  = "ENVOY_SESSION_MAX_AGE"
)

// StreamsOperatorMadeEnvVar is a retired setting of a serving program. Set to 1, it had a start
// beside the NATS auth service read every stream and bucket it needs and make none; unset or 0, a
// start made and reconciled its streams. No build makes or changes a stream or a bucket at its
// start any more, so 1, or unset, is the one mode there is: a serving program accepts both and
// logs a set value once as retired (RetiredServingSettings). 0 asked for the owning mode, which no
// build runs, so a start refuses it naming the variable (CheckStreamsOperatorMade). It stays
// readable so that a deployment's environment that still sets it starts this build.
const StreamsOperatorMadeEnvVar = "ENVOY_STREAMS_OPERATOR_MADE"

// CheckStreamsOperatorMade reads raw, StreamsOperatorMadeEnvVar's value, as a serving program's
// start does: "1", and unset or blank, are accepted; "0" is refused naming the variable, since no
// build makes its streams at its start; anything else is refused naming the variable and the
// value, so a "true" never passes as a mode it does not name.
func CheckStreamsOperatorMade(raw string) error {
	switch value := strings.TrimSpace(raw); value {
	case "", "1":
		return nil
	case "0":
		return fmt.Errorf("%s=0 asks a start to make and change its streams, which no build does: the provisioning step (envoy-infra topology apply) makes every stream and bucket; set it to 1 or unset it", StreamsOperatorMadeEnvVar)
	default:
		return fmt.Errorf("invalid %s %q: want 1, or unset (the setting is retired)", StreamsOperatorMadeEnvVar, value)
	}
}

// RetiredServingSettings are the settings of the retired owning mode that a serving program's
// environment may still carry: each one set is logged once at the program's start as retired,
// with RetiredServingSettingReason, and read for nothing else, so the environment a deployment
// renders today starts this build. envoy-listener (cmd/listener's warnRetiredSettings) and
// envoy-dispatch's server (cmd/dispatch's warnRetiredSettings) both log them. Each call returns a
// fresh slice.
func RetiredServingSettings() []string {
	return []string{ReplicasEnvVar, StreamMaxBytesEnvVar, SessionMaxAgeEnvVar, StreamsOperatorMadeEnvVar}
}

// RetiredServingSettingReason is why a retired serving setting (RetiredServingSettings) changes
// nothing, as a serving program's line about it says.
const RetiredServingSettingReason = "no serving program makes or changes a stream or a bucket, so it changes nothing: the provisioning step (envoy-infra topology apply) holds every store's copies, byte limit and age"

// MaxReplicas is the most copies NATS keeps of a stream or a bucket, and so the largest
// ReplicasEnvVar ParseNATSReplicas takes. aws:WebhookListener's rendering
// (github.com/sjawhar/envoy/infra/aws/rendering) refuses a larger natsReplicas by this bound, so a
// component never deploys a listener its configuration would refuse.
const MaxReplicas = 5

// SenderMessagesPerMinuteEnvVar and SenderMessageBurstEnvVar are envoy-listener's limit on the
// messages each agent session sends through it: how many a minute, and how many at once. The bus
// reads neither. They live here with MaxSenderMessagesPerMinute because the listener's parse
// (cmd/listener, sender_limit.go) and envoy-infra's listener settings
// (github.com/sjawhar/envoy/infra/core), which may not compile a listener package, name the same
// variables.
const (
	SenderMessagesPerMinuteEnvVar = "ENVOY_SENDER_MESSAGES_PER_MINUTE"
	SenderMessageBurstEnvVar      = "ENVOY_SENDER_MESSAGE_BURST"
)

// MaxSenderMessagesPerMinute is the largest SenderMessagesPerMinuteEnvVar the listener takes:
// one message a millisecond, past which a rate limits nothing a session does. The listener's
// parse and envoy-infra's check of a component's inputs both read it, so a component never
// deploys a listener that would refuse its value.
const MaxSenderMessagesPerMinute = 60000

// ListenerRoleEnvVar is envoy-listener's role, and ListenerRoleHost the one value it takes beside
// unset: the listener of a host, connecting as the NATS user that host's sessions share
// (natsgrant.Host). Such a listener runs fixed consumer names for good: the host user holds no read
// or write of the selection bucket and no fresh name's create, natsgrant.Host is retiring (plan
// E's t-e-59 deletes it), and the cutover's window has the precondition that no host listener runs
// at or after it. So it reads no cutover marker and refuses the fresh mode (cmd/listener,
// guardFixedNaming). It lives here because the listener's parse (internal/config) and
// envoy-infra's rendering (github.com/sjawhar/envoy/infra/core), which may not compile a listener
// package, name the same variable.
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

// ParseNATSReplicas reads ReplicasEnvVar, the deployment's replica count: unset or blank is 1,
// and otherwise a whole number from 1 to MaxReplicas. Anything else (0, a negative number, more
// than NATS keeps, a word) is refused naming the variable and the value. The operator's commands
// read the setting through it (envoy-infra buckets and streams); no serving program reads it
// (RetiredServingSettings).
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
// which sets no limit of its own (the topology row's stands), and otherwise a positive whole
// number of bytes. 0, a negative number or a word is refused naming the variable and the value.
// The operator's commands read the setting through it (envoy-infra streams); no serving program
// reads it (RetiredServingSettings).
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
// record: unset or blank is 0, which leaves the age to the provisioning step's own default, and
// otherwise a positive Go duration ("90m", "2h"). 0, a negative duration or a word is refused
// naming the variable and the value. The operator's commands read the setting through it
// (envoy-infra streams); no serving program reads it (RetiredServingSettings): the provisioning
// step's session age (`envoy-infra topology apply --session-max-age`) sets the bucket's age.
//
// The bucket's age is the backstop a record is dropped at, and a record dropped before the gone
// horizon leaves an unresponsive session reading gone. The age does not follow
// ENVOY_SESSION_GONE_HORIZON, so a deployment that raises the horizon to 2 hours or more raises
// the session age past it too.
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
