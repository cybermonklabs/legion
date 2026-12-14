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

// The routed step: its sessions states are ones the sessions core reaches, its log is the step, and
// its obligations and work points reach the table and the cores as the copy routes them.
var sessionsRoutes = leanlink.NewTheorems("../../lean", "Cores.Daemon.SessionsRoutes",
	"Daemon.sessions_reach_of_routed", "Daemon.routed_sessions_obligations", "Daemon.routed_work_points")

func TestLean_sessions_reach_of_routed(t *testing.T) {
	sessionsRoutes.Check(t, "Daemon.sessions_reach_of_routed")
}
func TestLean_routed_sessions_obligations(t *testing.T) {
	sessionsRoutes.Check(t, "Daemon.routed_sessions_obligations")
}
func TestLean_routed_work_points(t *testing.T) { sessionsRoutes.Check(t, "Daemon.routed_work_points") }

// The planted faults of the routing, each refuting one route theorem while the unchanged routing keeps
// it on the same state and event. Package variables, so the batch loads them with the rest.
var routeFaults = func() map[string]*leanlink.Theorems {
	m := map[string]*leanlink.Theorems{}
	for _, name := range []string{"SessionsDropOpen", "SessionsDoubleClose", "SessionsMootAsClose",
		"SessionsHiddenTableStep", "WaitPointToDelivery", "OwnerCheckBeforeDrain", "ForeignCheckAtPoint",
		"DoubleWaitPoint"} {
		m[name] = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults."+name,
			"Daemon.Faults."+name+".refutes", "Daemon.Faults."+name+".valid")
	}
	return m
}()

func routeFault(t *testing.T, name string) {
	t.Helper()
	routeFaults[name].Check(t, "Daemon.Faults."+name+".refutes")
	routeFaults[name].Check(t, "Daemon.Faults."+name+".valid")
}

func TestLean_drop_open_breaks_routed_sessions_obligations(t *testing.T) {
	routeFault(t, "SessionsDropOpen")
}
func TestLean_double_close_breaks_routed_sessions_obligations(t *testing.T) {
	routeFault(t, "SessionsDoubleClose")
}
func TestLean_moot_as_close_breaks_routed_sessions_obligations(t *testing.T) {
	routeFault(t, "SessionsMootAsClose")
}
func TestLean_hidden_table_step_breaks_routed_sessions_obligations(t *testing.T) {
	routeFault(t, "SessionsHiddenTableStep")
}
func TestLean_wait_point_to_delivery_breaks_routed_work_points(t *testing.T) {
	routeFault(t, "WaitPointToDelivery")
}
func TestLean_owner_check_before_drain_breaks_routed_work_points(t *testing.T) {
	routeFault(t, "OwnerCheckBeforeDrain")
}
func TestLean_foreign_check_at_point_breaks_routed_work_points(t *testing.T) {
	routeFault(t, "ForeignCheckAtPoint")
}
func TestLean_double_wait_point_breaks_routed_work_points(t *testing.T) {
	routeFault(t, "DoubleWaitPoint")
}
