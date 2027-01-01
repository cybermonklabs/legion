package consumernames

import "github.com/sjawhar/envoy/listenerwire"

type Naming struct {
	Prefix   func(logical string) string
	Fixed    func(logical string) string
	Metadata func(logical string) map[string]string
	CheckKey func(logical string) error
}

const (
	SessionPrefix           = "session"
	SessionFixedPrefix      = "s-"
	SessionIDMetadataKey    = "envoy.session_id"
	DispatchDeliveryDurable = "delivery-events"
	DispatchJobDurable      = "delivery-jobs"
	daemonDurablePrefix     = "legion-go-"
)

func SessionNaming() Naming {
	return Naming{
		Prefix: func(string) string { return SessionPrefix },
		Fixed:  func(sessionID string) string { return SessionFixedPrefix + sessionID },
		Metadata: func(sessionID string) map[string]string {
			return map[string]string{LogicalMetadataKey: sessionID, SessionIDMetadataKey: sessionID}
		},
		CheckKey: CheckKey,
	}
}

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
	DaemonReports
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
	DaemonReports:         "reports",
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
