//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

// The several-merges theorems (INFRA-6532 for INFRA-3570's p-several-merges: LEGION's rules of 2026-12-17 23:11Z and
// decisions of 23:45Z, 2026-12-18 00:51Z, 02:08Z and 03:18Z).

var severalMergesWitnesses = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.SeveralMerges",
	"Workflow.Witnesses.SeveralMerges.first_merge_ends_its_task", "Workflow.Witnesses.SeveralMerges.last_merge_verifies",
	"Workflow.Witnesses.SeveralMerges.gate_reads_only_its_inputs", "Workflow.Witnesses.SeveralMerges.then_last_verifies",
	"Workflow.Witnesses.SeveralMerges.each_take_from_its_own_pull_request",
	"Workflow.Witnesses.SeveralMerges.each_merger_completion_its_own",
	"Workflow.Witnesses.SeveralMerges.start_after_input_merge")

var severalMergesRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.SeveralMergesRules",
	"Workflow.SeveralMergesRules.take_verifies_iff", "Workflow.SeveralMergesRules.take_effect",
	"Workflow.SeveralMergesRules.holds", "Workflow.SeveralMergesRules.refutes", "Workflow.SeveralMergesRules.control")

var startRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.StartRules",
	"Workflow.StartRules.needReady_merging", "Workflow.StartRules.startsReady_needs",
	"Workflow.StartRules.start_asks_join", "Workflow.StartRules.startReady_frame",
	"Workflow.StartRules.startReady_starts", "Workflow.StartRules.startsReady_no_children_hold")

var owingStart = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.OwingStart",
	"Workflow.Faults.OwingStart.holds", "Workflow.Faults.OwingStart.copy_asks_join",
	"Workflow.Faults.OwingStart.copy_withdraws_stale", "Workflow.Faults.OwingStart.owes",
	"Workflow.Faults.OwingStart.refutes", "Workflow.Faults.OwingStart.control",
	"Workflow.Faults.OwingStart.restart_moves_back")

func TestLean_Faults_OwingStart_copy_withdraws_stale(t *testing.T) {
	owingStart.Check(t, "Workflow.Faults.OwingStart.copy_withdraws_stale")
}

func TestLean_StartRules_start_asks_join(t *testing.T) {
	startRules.Check(t, "Workflow.StartRules.start_asks_join")
}

func TestLean_Faults_OwingStart_holds(t *testing.T) {
	owingStart.Check(t, "Workflow.Faults.OwingStart.holds")
}

func TestLean_Faults_OwingStart_copy_asks_join(t *testing.T) {
	owingStart.Check(t, "Workflow.Faults.OwingStart.copy_asks_join")
}

func TestLean_Faults_OwingStart_owes(t *testing.T) {
	owingStart.Check(t, "Workflow.Faults.OwingStart.owes")
}

func TestLean_Faults_OwingStart_refutes(t *testing.T) {
	owingStart.Check(t, "Workflow.Faults.OwingStart.refutes")
}

func TestLean_Faults_OwingStart_control(t *testing.T) {
	owingStart.Check(t, "Workflow.Faults.OwingStart.control")
}

func TestLean_Faults_OwingStart_restart_moves_back(t *testing.T) {
	owingStart.Check(t, "Workflow.Faults.OwingStart.restart_moves_back")
}

var gatedInputJoin = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.GatedInputJoin",
	"Workflow.Faults.GatedInputJoin.joins_c", "Workflow.Faults.GatedInputJoin.control",
	"Workflow.Faults.GatedInputJoin.refutes")

var returnedWait = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReturnedWait",
	"Workflow.Faults.ReturnedWait.returned", "Workflow.Faults.ReturnedWait.control",
	"Workflow.Faults.ReturnedWait.refutes")

var mergerAgentFree = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.MergerAgentFree",
	"Workflow.Faults.MergerAgentFree.waits", "Workflow.Faults.MergerAgentFree.refutes",
	"Workflow.Faults.MergerAgentFree.control", "Workflow.Faults.MergerAgentFree.no_plan_rows_starts")

var firstStartRejoin = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.FirstStartRejoin",
	"Workflow.Faults.FirstStartRejoin.starts", "Workflow.Faults.FirstStartRejoin.refutes",
	"Workflow.Faults.FirstStartRejoin.control")

func TestLean_Faults_FirstStartRejoin_starts(t *testing.T) {
	firstStartRejoin.Check(t, "Workflow.Faults.FirstStartRejoin.starts")
}

func TestLean_Faults_FirstStartRejoin_refutes(t *testing.T) {
	firstStartRejoin.Check(t, "Workflow.Faults.FirstStartRejoin.refutes")
}

func TestLean_Faults_FirstStartRejoin_control(t *testing.T) {
	firstStartRejoin.Check(t, "Workflow.Faults.FirstStartRejoin.control")
}

func TestLean_Faults_MergerAgentFree_waits(t *testing.T) {
	mergerAgentFree.Check(t, "Workflow.Faults.MergerAgentFree.waits")
}

func TestLean_Faults_MergerAgentFree_refutes(t *testing.T) {
	mergerAgentFree.Check(t, "Workflow.Faults.MergerAgentFree.refutes")
}

func TestLean_Faults_MergerAgentFree_control(t *testing.T) {
	mergerAgentFree.Check(t, "Workflow.Faults.MergerAgentFree.control")
}

func TestLean_Faults_MergerAgentFree_no_plan_rows_starts(t *testing.T) {
	mergerAgentFree.Check(t, "Workflow.Faults.MergerAgentFree.no_plan_rows_starts")
}

func TestLean_Witnesses_SeveralMerges_first_merge_ends_its_task(t *testing.T) {
	severalMergesWitnesses.Check(t, "Workflow.Witnesses.SeveralMerges.first_merge_ends_its_task")
}

func TestLean_Witnesses_SeveralMerges_last_merge_verifies(t *testing.T) {
	severalMergesWitnesses.Check(t, "Workflow.Witnesses.SeveralMerges.last_merge_verifies")
}

func TestLean_Witnesses_SeveralMerges_gate_reads_only_its_inputs(t *testing.T) {
	severalMergesWitnesses.Check(t, "Workflow.Witnesses.SeveralMerges.gate_reads_only_its_inputs")
}

func TestLean_Witnesses_SeveralMerges_then_last_verifies(t *testing.T) {
	severalMergesWitnesses.Check(t, "Workflow.Witnesses.SeveralMerges.then_last_verifies")
}

func TestLean_Witnesses_SeveralMerges_each_take_from_its_own_pull_request(t *testing.T) {
	severalMergesWitnesses.Check(t, "Workflow.Witnesses.SeveralMerges.each_take_from_its_own_pull_request")
}

func TestLean_Witnesses_SeveralMerges_each_merger_completion_its_own(t *testing.T) {
	severalMergesWitnesses.Check(t, "Workflow.Witnesses.SeveralMerges.each_merger_completion_its_own")
}

func TestLean_Witnesses_SeveralMerges_start_after_input_merge(t *testing.T) {
	severalMergesWitnesses.Check(t, "Workflow.Witnesses.SeveralMerges.start_after_input_merge")
}

func TestLean_SeveralMergesRules_take_verifies_iff(t *testing.T) {
	severalMergesRules.Check(t, "Workflow.SeveralMergesRules.take_verifies_iff")
}

func TestLean_SeveralMergesRules_take_effect(t *testing.T) {
	severalMergesRules.Check(t, "Workflow.SeveralMergesRules.take_effect")
}

func TestLean_SeveralMergesRules_holds(t *testing.T) {
	severalMergesRules.Check(t, "Workflow.SeveralMergesRules.holds")
}

func TestLean_SeveralMergesRules_refutes(t *testing.T) {
	severalMergesRules.Check(t, "Workflow.SeveralMergesRules.refutes")
}

func TestLean_SeveralMergesRules_control(t *testing.T) {
	severalMergesRules.Check(t, "Workflow.SeveralMergesRules.control")
}

func TestLean_StartRules_needReady_merging(t *testing.T) {
	startRules.Check(t, "Workflow.StartRules.needReady_merging")
}

func TestLean_StartRules_startsReady_needs(t *testing.T) {
	startRules.Check(t, "Workflow.StartRules.startsReady_needs")
}

func TestLean_StartRules_startReady_frame(t *testing.T) {
	startRules.Check(t, "Workflow.StartRules.startReady_frame")
}

func TestLean_StartRules_startReady_starts(t *testing.T) {
	startRules.Check(t, "Workflow.StartRules.startReady_starts")
}

func TestLean_StartRules_startsReady_no_children_hold(t *testing.T) {
	startRules.Check(t, "Workflow.StartRules.startsReady_no_children_hold")
}

func TestLean_Faults_GatedInputJoin_joins_c(t *testing.T) {
	gatedInputJoin.Check(t, "Workflow.Faults.GatedInputJoin.joins_c")
}

func TestLean_Faults_GatedInputJoin_control(t *testing.T) {
	gatedInputJoin.Check(t, "Workflow.Faults.GatedInputJoin.control")
}

func TestLean_Faults_GatedInputJoin_refutes(t *testing.T) {
	gatedInputJoin.Check(t, "Workflow.Faults.GatedInputJoin.refutes")
}

func TestLean_Faults_ReturnedWait_returned(t *testing.T) {
	returnedWait.Check(t, "Workflow.Faults.ReturnedWait.returned")
}

func TestLean_Faults_ReturnedWait_control(t *testing.T) {
	returnedWait.Check(t, "Workflow.Faults.ReturnedWait.control")
}

func TestLean_Faults_ReturnedWait_refutes(t *testing.T) {
	returnedWait.Check(t, "Workflow.Faults.ReturnedWait.refutes")
}
