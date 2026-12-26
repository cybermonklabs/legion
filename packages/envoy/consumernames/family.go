package consumernames

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/nats-io/nats.go/jetstream"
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
	ListenerDurablePrefix   = "listener-"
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

func DurableNaming() Naming {
	durable := func(key string) string {
		durable, _ := durableOfKey(key)
		return durable
	}
	return Naming{Prefix: durable, Fixed: durable, Metadata: func(key string) map[string]string {
		return map[string]string{LogicalMetadataKey: durable(key)}
	}, CheckKey: checkListenerDurableKey}
}

func checkListenerDurableKey(key string) error {
	if err := CheckDurableKey(key); err != nil {
		return err
	}
	if durable, _ := durableOfKey(key); len(durable) <= len(ListenerDurablePrefix) || !strings.HasPrefix(durable, ListenerDurablePrefix) {
		return fmt.Errorf("%w: %q is the key of the durable %q, no listener's (%s<machine id>)", ErrInvalidKey, key, durable, ListenerDurablePrefix)
	}
	return nil
}

func LogicalNaming() Naming {
	logical := func(logical string) string { return logical }
	return Naming{Prefix: logical, Fixed: logical, Metadata: func(logical string) map[string]string {
		return map[string]string{LogicalMetadataKey: logical}
	}, CheckKey: CheckKey}
}

var daemonKinds = []string{"dispatch", "github", "wake", "kept", "ready"}

// DaemonDurables are the keys a project's daemon selection store accepts, in its own order.
func DaemonDurables(project string) []string {
	names := make([]string, 0, len(daemonKinds)+1)
	for _, kind := range daemonKinds {
		names = append(names, daemonDurablePrefix+project+"-"+kind)
	}
	if token := daemonAnswersToken(project); token != "" {
		names = append(names, daemonDurablePrefix+token+"-answers")
	}
	return names
}

// ProjectWakeDurable is the project-wake consumer name, which the selection store does not accept.
func ProjectWakeDurable(project string) string {
	return daemonDurablePrefix + project + "-wake-project"
}

func daemonAnswersToken(project string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, strings.ToLower(project))
}

func checkDispatchKey(logical string) error {
	if logical != DispatchDeliveryDurable && logical != DispatchJobDurable {
		return fmt.Errorf("%w: %q is no key of the store of %s, whose keys are %s and %s", ErrInvalidKey, logical, DispatchFamily, DispatchDeliveryDurable, DispatchJobDurable)
	}
	return nil
}

func daemonKey(project string) func(logical string) error {
	names, token := DaemonDurables(project), daemonAnswersToken(project)
	return func(logical string) error {
		if slices.Contains(names, logical) {
			return CheckKey(logical)
		}
		return fmt.Errorf("%w: %q is no key of the store of %s%s, whose keys are %s%s-<kind> for the kinds %s, or %s%s-answers",
			ErrInvalidKey, logical, daemonFamilyPrefix, project, daemonDurablePrefix, project, strings.Join(daemonKinds, ", "), daemonDurablePrefix, token)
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
	case strings.HasPrefix(logical, durableKeyPrefix):
		naming = DurableNaming()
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

func durableOfKey(key string) (string, bool) {
	escaped, ok := strings.CutPrefix(key, durableKeyPrefix)
	if !ok || escaped == "" {
		return "", false
	}
	var durable strings.Builder
	for i := 0; i < len(escaped); i++ {
		if escaped[i] != '=' {
			durable.WriteByte(escaped[i])
			continue
		}
		if i+2 >= len(escaped) {
			return "", false
		}
		b, err := strconv.ParseUint(escaped[i+1:i+3], 16, 8)
		if err != nil {
			return "", false
		}
		durable.WriteByte(byte(b))
		i += 2
	}
	return durable.String(), true
}
