//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

// The planted faults of R7's alert point (version of 2026-12-19), each refuted by alert_once and
// each with a control the copy meets.
const (
	tellController = "Daemon.Faults.TellControllerAtAlert."
	alertTwice     = "Daemon.Faults.AlertTwice."
	alertEarly     = "Daemon.Faults.AlertEarly."
)

var (
	tellControllerFault = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.TellControllerAtAlert",
		tellController+"tell_controller_breaks_alert_once", tellController+"tell_controller_control",
		tellController+"tell_controller_route_breaks_workflow_alerted", tellController+"tell_controller_route_control")
	alertTwiceFault = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.AlertTwice",
		alertTwice+"alert_twice_breaks_alert_once", alertTwice+"alert_twice_control")
	alertEarlyFault = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.AlertEarly",
		alertEarly+"alert_early_breaks_alert_once", alertEarly+"alert_early_control")
)

func TestLean_tell_controller_breaks_alert_once(t *testing.T) {
	tellControllerFault.Check(t, tellController+"tell_controller_breaks_alert_once")
}
func TestLean_tell_controller_control(t *testing.T) {
	tellControllerFault.Check(t, tellController+"tell_controller_control")
}
func TestLean_tell_controller_route_breaks_workflow_alerted(t *testing.T) {
	tellControllerFault.Check(t, tellController+"tell_controller_route_breaks_workflow_alerted")
}
func TestLean_tell_controller_route_control(t *testing.T) {
	tellControllerFault.Check(t, tellController+"tell_controller_route_control")
}
func TestLean_alert_twice_breaks_alert_once(t *testing.T) {
	alertTwiceFault.Check(t, alertTwice+"alert_twice_breaks_alert_once")
}
func TestLean_alert_twice_control(t *testing.T) {
	alertTwiceFault.Check(t, alertTwice+"alert_twice_control")
}
func TestLean_alert_early_breaks_alert_once(t *testing.T) {
	alertEarlyFault.Check(t, alertEarly+"alert_early_breaks_alert_once")
}
func TestLean_alert_early_control(t *testing.T) {
	alertEarlyFault.Check(t, alertEarly+"alert_early_control")
}
