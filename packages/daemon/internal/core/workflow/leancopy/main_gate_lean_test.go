//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

var mainGateRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.MainGateRules",
	"Workflow.MainGate.inputDone_iff",
	"Workflow.MainGate.mergeAttested_on_main",
	"Workflow.MainGate.b_on_main_attester_cannot_fail")

func TestLean_MainGate_inputDone_iff(t *testing.T) {
	mainGateRules.Check(t, "Workflow.MainGate.inputDone_iff")
}

func TestLean_MainGate_mergeAttested_on_main(t *testing.T) {
	mainGateRules.Check(t, "Workflow.MainGate.mergeAttested_on_main")
}

func TestLean_MainGate_b_on_main_attester_cannot_fail(t *testing.T) {
	mainGateRules.Check(t, "Workflow.MainGate.b_on_main_attester_cannot_fail")
}

var mainGateRoute = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.MainGateRoute",
	"Workflow.Witnesses.MainGateRoute.passed_off_main_holds",
	"Workflow.Witnesses.MainGateRoute.exception_opens")

func TestLean_MainGateRoute_passed_off_main_holds(t *testing.T) {
	mainGateRoute.Check(t, "Workflow.Witnesses.MainGateRoute.passed_off_main_holds")
}

func TestLean_MainGateRoute_exception_opens(t *testing.T) {
	mainGateRoute.Check(t, "Workflow.Witnesses.MainGateRoute.exception_opens")
}

var rerunUnmerged = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.RerunUnmerged",
	"Workflow.Witnesses.RerunUnmerged.second_pull_gate_stays_shut",
	"Workflow.Witnesses.RerunUnmerged.exception_takes_merge",
	"Workflow.Witnesses.RerunUnmerged.second_pull_route",
	"Workflow.Witnesses.RerunUnmerged.exception_second_pull_route",
	"Workflow.Witnesses.RerunUnmerged.stuck_rejoins",
	"Workflow.Witnesses.RerunUnmerged.wait_progresses",
	"Workflow.Witnesses.RerunUnmerged.second_pull_no_uncovered",
	"Workflow.Witnesses.RerunUnmerged.guarded_route_gate_stays_shut",
	"Workflow.Witnesses.RerunUnmerged.guarded_exception_route",
	"Workflow.Witnesses.RerunUnmerged.b_on_main_attester_cannot_fail")

func TestLean_RerunUnmerged_second_pull_gate_stays_shut(t *testing.T) {
	rerunUnmerged.Check(t, "Workflow.Witnesses.RerunUnmerged.second_pull_gate_stays_shut")
}

func TestLean_RerunUnmerged_exception_takes_merge(t *testing.T) {
	rerunUnmerged.Check(t, "Workflow.Witnesses.RerunUnmerged.exception_takes_merge")
}

func TestLean_RerunUnmerged_second_pull_route(t *testing.T) {
	rerunUnmerged.Check(t, "Workflow.Witnesses.RerunUnmerged.second_pull_route")
}

func TestLean_RerunUnmerged_exception_second_pull_route(t *testing.T) {
	rerunUnmerged.Check(t, "Workflow.Witnesses.RerunUnmerged.exception_second_pull_route")
}

func TestLean_RerunUnmerged_stuck_rejoins(t *testing.T) {
	rerunUnmerged.Check(t, "Workflow.Witnesses.RerunUnmerged.stuck_rejoins")
}

func TestLean_RerunUnmerged_wait_progresses(t *testing.T) {
	rerunUnmerged.Check(t, "Workflow.Witnesses.RerunUnmerged.wait_progresses")
}

func TestLean_RerunUnmerged_second_pull_no_uncovered(t *testing.T) {
	rerunUnmerged.Check(t, "Workflow.Witnesses.RerunUnmerged.second_pull_no_uncovered")
}

func TestLean_RerunUnmerged_guarded_route_gate_stays_shut(t *testing.T) {
	rerunUnmerged.Check(t, "Workflow.Witnesses.RerunUnmerged.guarded_route_gate_stays_shut")
}

func TestLean_RerunUnmerged_guarded_exception_route(t *testing.T) {
	rerunUnmerged.Check(t, "Workflow.Witnesses.RerunUnmerged.guarded_exception_route")
}

func TestLean_RerunUnmerged_b_on_main_attester_cannot_fail(t *testing.T) {
	rerunUnmerged.Check(t, "Workflow.Witnesses.RerunUnmerged.b_on_main_attester_cannot_fail")
}
