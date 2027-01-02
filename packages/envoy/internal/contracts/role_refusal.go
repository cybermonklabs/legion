package contracts

import (
	"fmt"
	"strings"
)

// NoRoleHolder is the listener's refusal of a message to a role that no session holds.
func NoRoleHolder(role string) string { return "no holder for role " + role }

// ModeRefusal is the reason of a delivery that session refused, since it does not take mode.
func ModeRefusal(session, title, mode string) string {
	return fmt.Sprintf("session %s (%s) does not advertise %s", session, title, mode)
}

// RefusingHolder is the session that reason, why a delivery to a role failed, names as the role's holder: one that does not take the
// mode (ModeRefusal), one whose hold has lapsed, or one that Envoy knows no longer (NoLiveSession). It is empty for every other reason.
func RefusingHolder(reason string) string {
	if session, found := strings.CutPrefix(reason, NoLiveSession+" "); found {
		session, _, _ = strings.Cut(session, ";")
		return oneSession(session)
	}
	if _, held, found := strings.Cut(reason, " holder "); found && strings.HasPrefix(reason, "role ") {
		session, _, lapsed := strings.Cut(held, " lapsed; claim retained")
		if lapsed {
			return oneSession(session)
		}
		return ""
	}
	named, isSession := strings.CutPrefix(reason, "session ")
	session, titled, hasTitle := strings.Cut(named, " (")
	if !isSession || !hasTitle || !strings.Contains(titled, ") does not advertise ") {
		return ""
	}
	return oneSession(session)
}

func oneSession(named string) string {
	if strings.Contains(named, " ") {
		return ""
	}
	return named
}
