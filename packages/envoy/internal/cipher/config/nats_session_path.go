package config

import (
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The settings of the sessions' mail paths (NATSSessionPaths), and of those on which sessions get in at today's
// servers (NATSCallout.PathsLetIn).
const (
	NATSSessionProfilesVariable = "BROKER_NATS_SESSION_PROFILES"
	NATSNativeSessionsVariable  = "BROKER_NATS_NATIVE_SESSIONS"
	NATSNewSessionPathVariable  = "BROKER_NATS_NEW_SESSION_PATH"
	NATSNativeInstallVariable   = "BROKER_NATS_NATIVE_INSTALL"
	NATSPathsLetInVariable      = "BROKER_NATS_PATHS_LET_IN"
	NATSSessionSendsVariable    = "BROKER_NATS_SESSION_SENDS"
)

// MaxNATSNativeSessions is the most sessions that BROKER_NATS_NATIVE_SESSIONS names.
const MaxNATSNativeSessions = 256

const maxNATSNativeInstall = 512

// NATSSessionPaths are a stack's settings of the sessions' mail paths. Install is the line that a
// program which cannot run sessionpath.Native is told, "" for none.
//
// SendsAllowed gives a session on sessionpath.Native at the new servers the right to store its own messages in
// the log, and SendsAnnounced has the answer to its token say so too. A program that is told so sends by itself,
// so a stack first sets allowed in every program that answers the new servers, and announced only once each
// connection has the right. It takes them back in the other order.
type NATSSessionPaths struct {
	Rules                        sessionpath.Rules
	Install                      string
	SendsAllowed, SendsAnnounced bool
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
	switch sends := strings.TrimSpace(getenv(NATSSessionSendsVariable)); sends {
	case "":
	case "allowed":
		paths.SendsAllowed = true
	case "announced":
		paths.SendsAllowed, paths.SendsAnnounced = true, true
	default:
		return NATSSessionPaths{}, fmt.Errorf("%s must be allowed or announced, got %q", NATSSessionSendsVariable, sends)
	}
	paths.Install = strings.TrimSpace(getenv(NATSNativeInstallVariable))
	if len(paths.Install) > maxNATSNativeInstall || strings.ContainsFunc(paths.Install, unicode.IsControl) {
		return NATSSessionPaths{}, fmt.Errorf("%s must be one line of at most %d bytes with no control character, got %d bytes", NATSNativeInstallVariable, maxNATSNativeInstall, len(paths.Install))
	}
	return paths, nil
}

// loadNATSPathsLetIn reads the paths on which sessions get in at the servers of BROKER_NATS_URLS, nil for each
// path. No list leaves out legacy, since no other servers let it in.
func loadNATSPathsLetIn(getenv func(string) string) ([]sessionpath.Path, error) {
	switch paths := strings.TrimSpace(getenv(NATSPathsLetInVariable)); paths {
	case "", "legacy,native":
		return nil, nil
	case "legacy":
		return []sessionpath.Path{sessionpath.Legacy}, nil
	default:
		return nil, fmt.Errorf("%s must be legacy or legacy,native, and never without legacy, since no other servers let it in; got %q", NATSPathsLetInVariable, paths)
	}
}

// refuseNativeLetInNowhere is an error where a token can name native and no server lets in a session on it.
func refuseNativeLetInNowhere(settings NATSCallout) error {
	if settings.SessionPaths.Rules.Offer != sessionpath.Offered || settings.NativeURLs != nil || settings.PathsLetIn == nil || slices.Contains(settings.PathsLetIn, sessionpath.Native) {
		return nil
	}
	return fmt.Errorf("%s offers native, and no server lets it in: %s leaves it out at the servers of BROKER_NATS_URLS, and %s names no others", NATSSessionProfilesVariable, NATSPathsLetInVariable, NativeNATSURLsVariable)
}
