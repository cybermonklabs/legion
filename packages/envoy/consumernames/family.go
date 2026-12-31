package consumernames

import (
	"fmt"
	"strings"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/listenerwire"
)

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

func LogicalNaming() Naming {
	logical := func(logical string) string { return logical }
	return Naming{Prefix: logical, Fixed: logical, Metadata: func(logical string) map[string]string {
		return map[string]string{LogicalMetadataKey: logical}
	}, CheckKey: CheckKey}
}

// DaemonConsumerKind identifies a durable named for the full Dispatch project key.
type DaemonConsumerKind uint8

// Keep the longer kinds first when one kind ends with another. The first
// matching suffix determines the owner of a logical name.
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

// DaemonConsumerName spells the fixed and logical name for a daemon intake kind.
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

func checkDispatchKey(logical string) error {
	if logical != DispatchDeliveryDurable && logical != DispatchJobDurable {
		return fmt.Errorf("%w: %q is no key of the store of %s, whose keys are %s and %s", ErrInvalidKey, logical, DispatchFamily, DispatchDeliveryDurable, DispatchJobDurable)
	}
	return nil
}

func daemonKey(project string) func(logical string) error {
	token, _ := listenerwire.LegionProjectToken(project)
	return func(logical string) error {
		if name, ok := strings.CutPrefix(logical, daemonDurablePrefix); ok {
			for _, kind := range daemonKinds {
				if owner, found := strings.CutSuffix(name, "-"+kind); found {
					if owner == project {
						return CheckKey(logical)
					}
					break
				}
			}
		}
		if token != "" && logical == DaemonHandoffName(token) {
			return CheckKey(logical)
		}
		return fmt.Errorf("%w: %q is no key of the store of %s%s, whose keys are %s%s-<kind> for the kinds %s, or %s%s-answers",
			ErrInvalidKey, logical, daemonFamilyPrefix, project, daemonDurablePrefix, project, strings.Join(daemonKinds[:], ", "), daemonDurablePrefix, token)
	}
}

func FamilyNaming(family, logical string) (Naming, error) {
	if err := CheckStoreFamily(family); err != nil {
		return Naming{}, err
	}
	var naming Naming
	switch project, daemon := strings.CutPrefix(family, daemonFamilyPrefix); {
	case daemon:
		naming = LogicalNaming()
		naming.CheckKey = daemonKey(project)
	case family == DispatchFamily:
		naming = LogicalNaming()
		naming.CheckKey = checkDispatchKey
	default:
		naming = SessionNaming()
	}
	if err := naming.CheckKey(logical); err != nil {
		return Naming{}, err
	}
	return naming, nil
}

func CheckFamily(family, logical string, record Record) error {
	naming, err := FamilyNaming(family, logical)
	if err != nil {
		return err
	}
	return naming.names().check(logical, record)
}

func OwnsFamily(family, logical string, info *jetstream.ConsumerInfo) error {
	naming, err := FamilyNaming(family, logical)
	if err != nil {
		return err
	}
	return naming.names().Owns(logical, info)
}

func (naming Naming) names() *Names {
	return &Names{cfg: Config{Prefix: naming.Prefix, Fixed: naming.Fixed, Metadata: naming.Metadata, CheckKey: naming.CheckKey}}
}

func (n *Names) Naming() Naming {
	return Naming{Prefix: n.cfg.Prefix, Fixed: n.cfg.Fixed, Metadata: n.cfg.Metadata, CheckKey: n.cfg.CheckKey}
}
