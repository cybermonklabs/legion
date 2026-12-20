//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

// The merge's gate of a task whose work is on main: Go's gate, as LEGION's ruling (B) of 2026-12-19 21:37:45Z keeps it
// (Cores/Workflow/MainGateRules.lean, Witnesses/MainGateRoute.lean).

var mainGateRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.MainGateRules",
	"Workflow.MainGate.inputDone_iff",
	"Workflow.MainGate.mergeAttested_on_main",
	"Workflow.MainGate.standsMerged_of_onMain",
	"Workflow.MainGate.b_on_main_attester_cannot_fail",
	"Workflow.MainGate.on_main_never_waits",
	"Workflow.MainGate.on_main_gate_takes_merge",
	"Workflow.MainGate.settleAt_onMain",
	"Workflow.MainGate.pass_moves_on_main",
	"Workflow.MainGate.settle_moves_on_main",
	"Workflow.MainGate.shutStep_facts",
	"Workflow.MainGate.old_on_main_false",
	"Workflow.MainGate.old_never_waits_false",
	"Workflow.MainGate.old_takes_merge_false",
	"Workflow.MainGate.old_pass_moves_false",
	"Workflow.MainGate.old_settle_moves_false")

func TestLean_MainGateRules_inputDone_iff(t *testing.T) {
	mainGateRules.Check(t, "Workflow.MainGate.inputDone_iff")
}

func TestLean_MainGateRules_mergeAttested_on_main(t *testing.T) {
	mainGateRules.Check(t, "Workflow.MainGate.mergeAttested_on_main")
}

func TestLean_MainGateRules_standsMerged_of_onMain(t *testing.T) {
	mainGateRules.Check(t, "Workflow.MainGate.standsMerged_of_onMain")
}

func TestLean_MainGateRules_b_on_main_attester_cannot_fail(t *testing.T) {
	mainGateRules.Check(t, "Workflow.MainGate.b_on_main_attester_cannot_fail")
}

func TestLean_MainGateRules_on_main_never_waits(t *testing.T) {
	mainGateRules.Check(t, "Workflow.MainGate.on_main_never_waits")
}

func TestLean_MainGateRules_on_main_gate_takes_merge(t *testing.T) {
	mainGateRules.Check(t, "Workflow.MainGate.on_main_gate_takes_merge")
}

func TestLean_MainGateRules_settleAt_onMain(t *testing.T) {
	mainGateRules.Check(t, "Workflow.MainGate.settleAt_onMain")
}

func TestLean_MainGateRules_pass_moves_on_main(t *testing.T) {
	mainGateRules.Check(t, "Workflow.MainGate.pass_moves_on_main")
}

func TestLean_MainGateRules_settle_moves_on_main(t *testing.T) {
	mainGateRules.Check(t, "Workflow.MainGate.settle_moves_on_main")
}

func TestLean_MainGateRules_shutStep_facts(t *testing.T) {
	mainGateRules.Check(t, "Workflow.MainGate.shutStep_facts")
}

func TestLean_MainGateRules_old_on_main_false(t *testing.T) {
	mainGateRules.Check(t, "Workflow.MainGate.old_on_main_false")
}

func TestLean_MainGateRules_old_never_waits_false(t *testing.T) {
	mainGateRules.Check(t, "Workflow.MainGate.old_never_waits_false")
}

func TestLean_MainGateRules_old_takes_merge_false(t *testing.T) {
	mainGateRules.Check(t, "Workflow.MainGate.old_takes_merge_false")
}

func TestLean_MainGateRules_old_pass_moves_false(t *testing.T) {
	mainGateRules.Check(t, "Workflow.MainGate.old_pass_moves_false")
}

func TestLean_MainGateRules_old_settle_moves_false(t *testing.T) {
	mainGateRules.Check(t, "Workflow.MainGate.old_settle_moves_false")
}

var witnessesMainGateRoute = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.MainGateRoute",
	"Workflow.Witnesses.MainGateRoute.route_to_fact4",
	"Workflow.Witnesses.MainGateRoute.fact4_takes_merge",
	"Workflow.Witnesses.MainGateRoute.route_ends_merged",
	"Workflow.Witnesses.MainGateRoute.go_table",
	"Workflow.Witnesses.MainGateRoute.passed_off_main_holds",
	"Workflow.Witnesses.MainGateRoute.exception_opens",
	"Workflow.Witnesses.MainGateRoute.no_spare_false")

func TestLean_Witnesses_MainGateRoute_route_to_fact4(t *testing.T) {
	witnessesMainGateRoute.Check(t, "Workflow.Witnesses.MainGateRoute.route_to_fact4")
}

func TestLean_Witnesses_MainGateRoute_fact4_takes_merge(t *testing.T) {
	witnessesMainGateRoute.Check(t, "Workflow.Witnesses.MainGateRoute.fact4_takes_merge")
}

func TestLean_Witnesses_MainGateRoute_route_ends_merged(t *testing.T) {
	witnessesMainGateRoute.Check(t, "Workflow.Witnesses.MainGateRoute.route_ends_merged")
}

func TestLean_Witnesses_MainGateRoute_go_table(t *testing.T) {
	witnessesMainGateRoute.Check(t, "Workflow.Witnesses.MainGateRoute.go_table")
}

func TestLean_Witnesses_MainGateRoute_passed_off_main_holds(t *testing.T) {
	witnessesMainGateRoute.Check(t, "Workflow.Witnesses.MainGateRoute.passed_off_main_holds")
}

func TestLean_Witnesses_MainGateRoute_exception_opens(t *testing.T) {
	witnessesMainGateRoute.Check(t, "Workflow.Witnesses.MainGateRoute.exception_opens")
}

func TestLean_Witnesses_MainGateRoute_no_spare_false(t *testing.T) {
	witnessesMainGateRoute.Check(t, "Workflow.Witnesses.MainGateRoute.no_spare_false")
}
