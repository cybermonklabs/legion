//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

// What a wake's route theorem needs of the cores, for every limits, state and event: the sessions
// core closes a wait as woken only after that wait's wake; the delivery core and its place end a
// wait only with cause task; a task_ready of an agent the delivery core is ready for opens the
// task's deliver obligation.
var sessionsWake = leanlink.NewTheorems("../../lean", "Cores.Daemon.SessionsWake",
	"Daemon.Wake.wake_first", "Daemon.Wake.task_cause", "Daemon.Wake.place_task_cause",
	"Daemon.Wake.ready_opens")

func TestLean_wake_first(t *testing.T) { sessionsWake.Check(t, "Daemon.Wake.wake_first") }
func TestLean_task_cause(t *testing.T) { sessionsWake.Check(t, "Daemon.Wake.task_cause") }
func TestLean_place_task_cause(t *testing.T) {
	sessionsWake.Check(t, "Daemon.Wake.place_task_cause")
}
func TestLean_ready_opens(t *testing.T) { sessionsWake.Check(t, "Daemon.Wake.ready_opens") }
