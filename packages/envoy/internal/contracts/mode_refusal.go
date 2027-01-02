package contracts

import (
	"fmt"
	"strings"
)

// ModeRefusal is the reason of a delivery that session refused, since it does not take mode.
func ModeRefusal(session, title, mode string) string {
	return fmt.Sprintf("session %s (%s) does not advertise %s", session, title, mode)
}

// ModeRefuser is the session that reason names where it is a ModeRefusal, and empty for every other reason.
func ModeRefuser(reason string) string {
	named, isSession := strings.CutPrefix(reason, "session ")
	session, titled, hasTitle := strings.Cut(named, " (")
	if !isSession || !hasTitle || strings.Contains(session, " ") || !strings.Contains(titled, ") does not advertise ") {
		return ""
	}
	return session
}
