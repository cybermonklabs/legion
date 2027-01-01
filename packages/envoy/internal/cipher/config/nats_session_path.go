package config

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/exchange"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/sessionpath"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// The settings of the sessions' mail paths (NATSSessionPaths).
const (
	NATSSessionProfilesVariable = "BROKER_NATS_SESSION_PROFILES"
	NATSNativeSessionsVariable  = "BROKER_NATS_NATIVE_SESSIONS"
	NATSNewSessionPathVariable  = "BROKER_NATS_NEW_SESSION_PATH"
	NATSNativeInstallVariable   = "BROKER_NATS_NATIVE_INSTALL"
)

// MaxNATSNativeSessions is the most sessions that BROKER_NATS_NATIVE_SESSIONS names.
const MaxNATSNativeSessions = 256

const maxNATSNativeInstall = 512

// NATSSessionPaths are a stack's settings of the sessions' mail paths. Install is the line that a
// program which cannot run sessionpath.Native is told, "" for none.
type NATSSessionPaths struct {
	Rules   sessionpath.Rules
	Install string
}

func loadNATSSessionPaths(getenv func(string) string) (NATSSessionPaths, error) {
	var paths NATSSessionPaths
	switch profiles := strings.TrimSpace(getenv(NATSSessionProfilesVariable)); profiles {
	case "", "legacy":
	case "legacy,native":
		paths.Rules.Offer = sessionpath.Offered
	case "restore":
		paths.Rules.Offer = sessionpath.Restoring
	default:
		return NATSSessionPaths{}, fmt.Errorf("%s must be legacy, legacy,native or restore, got %q", NATSSessionProfilesVariable, profiles)
	}
	for _, session := range strings.Fields(getenv(NATSNativeSessionsVariable)) {
		if !native.ValidNativeSessionID(session) || !exchange.ValidStoredSession(session) {
			return NATSSessionPaths{}, fmt.Errorf("%s must be session ids of letters, digits, \"-\", \"_\", \"=\" and \"/\", parted by spaces, got %q", NATSNativeSessionsVariable, session)
		}
		paths.Rules.OfferedTo = append(paths.Rules.OfferedTo, session)
	}
	if named := len(paths.Rules.OfferedTo); named > MaxNATSNativeSessions {
		return NATSSessionPaths{}, fmt.Errorf("%s names %d sessions, and the most is %d: empty it to offer native to every session", NATSNativeSessionsVariable, named, MaxNATSNativeSessions)
	}
	if path := strings.TrimSpace(getenv(NATSNewSessionPathVariable)); path != "" {
		if !sessionpath.Path(path).Known() {
			return NATSSessionPaths{}, fmt.Errorf("%s must be legacy or native, got %q", NATSNewSessionPathVariable, path)
		}
		paths.Rules.NewSessions = sessionpath.Path(path)
	}
	paths.Install = strings.TrimSpace(getenv(NATSNativeInstallVariable))
	if len(paths.Install) > maxNATSNativeInstall || strings.ContainsFunc(paths.Install, unicode.IsControl) {
		return NATSSessionPaths{}, fmt.Errorf("%s must be one line of at most %d bytes with no control character, got %d bytes", NATSNativeInstallVariable, maxNATSNativeInstall, len(paths.Install))
	}
	return paths, nil
}
