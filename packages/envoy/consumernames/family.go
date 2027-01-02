package consumernames

import "github.com/sjawhar/envoy/listenerwire"

const (
	NotificationStream        = "ENVOY_NOTIFICATIONS"
	StreamIdentityMetadataKey = "envoy_stream_id"
)

// SessionFixedPrefix and SessionFreshPrefix begin the names of the consumers that older listeners
// made for the sessions. SessionFreshPrefix is of one that ran with ENVOY_CONSUMER_NAMES=fresh.
const (
	SessionFixedPrefix = "s-"
	SessionFreshPrefix = "session~"
)

const (
	DispatchDeliveryDurable = "delivery-events"
	DispatchJobDurable      = "delivery-jobs"
	daemonDurablePrefix     = "legion-go-"
)

// DaemonConsumerKind identifies a durable named for the full Dispatch project key.
type DaemonConsumerKind uint8

const (
	DaemonPrivateDispatch DaemonConsumerKind = iota
	DaemonPrivateProject
	DaemonPrivateWake
	DaemonProjectWake
	DaemonProjectAccess
	DaemonDispatch
	DaemonGitHub
	DaemonWake
	DaemonKept
	DaemonReady
	DaemonProject
)

var daemonKinds = [...]string{
	DaemonPrivateDispatch: "private-dispatch",
	DaemonPrivateProject:  "private-project",
	DaemonPrivateWake:     "private-wake",
	DaemonProjectWake:     "wake-project",
	DaemonProjectAccess:   "project-access",
	DaemonDispatch:        "dispatch",
	DaemonGitHub:          "github",
	DaemonWake:            "wake",
	DaemonKept:            "kept",
	DaemonReady:           "ready",
	DaemonProject:         "project",
}

// DaemonConsumerName spells the name of the durable that a project's daemon opens for an intake kind.
func DaemonConsumerName(project string, kind DaemonConsumerKind) string {
	return daemonDurablePrefix + project + "-" + daemonKinds[kind]
}

// DaemonHandoffName uses the normalized project token, not the full project key.
func DaemonHandoffName(token string) string { return daemonDurablePrefix + token + "-answers" }

// DaemonDurables names every durable that a project's daemon opens, and each that only an earlier
// release opened. The protected inventory reads this list, so a name that leaves it is open to every
// login whose grant names consumers by wildcard, while a reader of that name can still stand.
func DaemonDurables(project string) []string {
	names := make([]string, 0, len(daemonKinds)+1)
	for kind := range daemonKinds {
		names = append(names, DaemonConsumerName(project, DaemonConsumerKind(kind)))
	}
	if token, err := listenerwire.LegionProjectToken(project); err == nil {
		names = append(names, DaemonHandoffName(token))
	}
	return names
}
