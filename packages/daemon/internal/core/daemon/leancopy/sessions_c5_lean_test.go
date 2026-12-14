//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

// The sessions instance of the table's C5 premises: from every state the sessions core reaches, it
// opens only Opens the table takes and moots only by a withdrawal the table reads.
var sessionsC5 = leanlink.NewTheorems("../../lean", "Cores.Daemon.SessionsC5",
	"Daemon.sessions_opens_valid", "Daemon.sessions_moots_withdraw")

func TestLean_sessions_opens_valid(t *testing.T) { sessionsC5.Check(t, "Daemon.sessions_opens_valid") }
func TestLean_sessions_moots_withdraw(t *testing.T) {
	sessionsC5.Check(t, "Daemon.sessions_moots_withdraw")
}

// A declared wait opened with no end refutes sessions_opens_valid, and the unchanged copy opens it
// until its end at the same event.
var sessionsWaitNoUntil = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.SessionsWaitNoUntil",
	"Daemon.Faults.SessionsWaitNoUntil.refutes", "Daemon.Faults.SessionsWaitNoUntil.valid")

func TestLean_wait_no_until_breaks_sessions_opens_valid(t *testing.T) {
	sessionsWaitNoUntil.Check(t, "Daemon.Faults.SessionsWaitNoUntil.refutes")
	sessionsWaitNoUntil.Check(t, "Daemon.Faults.SessionsWaitNoUntil.valid")
}

// A pause that withdraws the waits by the agent's block word refutes sessions_moots_withdraw, and
// the unchanged copy withdraws them by core.ProjectPause at the same event.
var sessionsMootByBlocked = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.SessionsMootByBlocked",
	"Daemon.Faults.SessionsMootByBlocked.refutes", "Daemon.Faults.SessionsMootByBlocked.valid")

func TestLean_moot_by_blocked_breaks_sessions_moots_withdraw(t *testing.T) {
	sessionsMootByBlocked.Check(t, "Daemon.Faults.SessionsMootByBlocked.refutes")
	sessionsMootByBlocked.Check(t, "Daemon.Faults.SessionsMootByBlocked.valid")
}
