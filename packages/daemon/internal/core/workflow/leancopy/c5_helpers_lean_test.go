//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

var c5Helpers = leanlink.NewTheorems("../../lean", "Cores.Workflow.C5",
	"Workflow.step_good", "Workflow.Ok.enter", "Workflow.Ok.returnWork",
	"Workflow.ok_moot_owe_frame", "Workflow.ok_moot_mergeBase", "Workflow.ok_moot_takeMerge",
	"Workflow.merge_take_cause_coverage", "Workflow.merge_base_cause_coverage",
	"Workflow.merged_with_owed_refutes_old_moot_contract", "Workflow.workflow_moot_kind", "Workflow.workflow_moot_reason",
	"Workflow.Ok.enterReady", "Workflow.Pending.mootAgentTask", "Workflow.ok_moot_waitAgent", "Workflow.good_agentAvailable",
	"Workflow.start_open_coverage", "Workflow.start_close_coverage",
	"Workflow.start_moot_coverage", "Workflow.start_point_refutes_old_work_point_contract",
	"Workflow.holdsStart_task", "Workflow.invalidAgentWait_found", "Workflow.Pending.okIn", "Workflow.taskMoot_ok",
	"Workflow.Ok.mootAgentWait", "Workflow.staleWait_iff")

var startMootUnwithdrawn = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.StartMootUnwithdrawn",
	"Workflow.Faults.StartMootUnwithdrawn.refutes", "Workflow.Faults.StartMootUnwithdrawn.refutes_episode",
	"Workflow.Faults.StartMootUnwithdrawn.refutes_close", "Workflow.Faults.StartMootUnwithdrawn.unchanged")

func TestLean_Pending_okIn(t *testing.T)     { c5Helpers.Check(t, "Workflow.Pending.okIn") }
func TestLean_taskMoot_ok(t *testing.T)      { c5Helpers.Check(t, "Workflow.taskMoot_ok") }
func TestLean_Ok_mootAgentWait(t *testing.T) { c5Helpers.Check(t, "Workflow.Ok.mootAgentWait") }
func TestLean_staleWait_iff(t *testing.T)    { c5Helpers.Check(t, "Workflow.staleWait_iff") }
func TestLean_Faults_StartMootUnwithdrawn_refutes(t *testing.T) {
	startMootUnwithdrawn.Check(t, "Workflow.Faults.StartMootUnwithdrawn.refutes")
}
func TestLean_Faults_StartMootUnwithdrawn_refutes_episode(t *testing.T) {
	startMootUnwithdrawn.Check(t, "Workflow.Faults.StartMootUnwithdrawn.refutes_episode")
}
func TestLean_Faults_StartMootUnwithdrawn_refutes_close(t *testing.T) {
	startMootUnwithdrawn.Check(t, "Workflow.Faults.StartMootUnwithdrawn.refutes_close")
}
func TestLean_Faults_StartMootUnwithdrawn_unchanged(t *testing.T) {
	startMootUnwithdrawn.Check(t, "Workflow.Faults.StartMootUnwithdrawn.unchanged")
}

var mootUnentered = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.MootUnentered",
	"Workflow.Faults.MootUnentered.refutes", "Workflow.Faults.MootUnentered.refutes_take")

func TestLean_Faults_MootUnentered_refutes(t *testing.T) {
	mootUnentered.Check(t, "Workflow.Faults.MootUnentered.refutes")
}
func TestLean_Faults_MootUnentered_refutes_take(t *testing.T) {
	mootUnentered.Check(t, "Workflow.Faults.MootUnentered.refutes_take")
}

var c5Reach = leanlink.NewTheorems("../../lean", "Cores.Workflow.C5Reach", "Workflow.C5Reach.report_takenAt")

func TestLean_C5Reach_report_takenAt(t *testing.T) {
	c5Reach.Check(t, "Workflow.C5Reach.report_takenAt")
}

var reportTaken = leanlink.NewTheorems("../../lean", "Cores.Workflow.ReportTaken",
	"Workflow.C5Reach.report_takenRead", "Workflow.C5Reach.ReachG.groupTaken_under",
	"Workflow.C5Reach.ReportTaken.member_finishesRead")

func TestLean_ReportTaken_report_takenRead(t *testing.T) {
	reportTaken.Check(t, "Workflow.C5Reach.report_takenRead")
}
func TestLean_ReportTaken_groupTaken_under(t *testing.T) {
	reportTaken.Check(t, "Workflow.C5Reach.ReachG.groupTaken_under")
}
func TestLean_ReportTaken_member_finishesRead(t *testing.T) {
	reportTaken.Check(t, "Workflow.C5Reach.ReportTaken.member_finishesRead")
}

var returnSettle = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.ReturnSettle",
	"Workflow.Witnesses.ReturnSettle.return_ends_wait")

func TestLean_holdsStart_task(t *testing.T) { c5Helpers.Check(t, "Workflow.holdsStart_task") }
func TestLean_invalidAgentWait_found(t *testing.T) {
	c5Helpers.Check(t, "Workflow.invalidAgentWait_found")
}
func TestLean_Witnesses_ReturnSettle_return_ends_wait(t *testing.T) {
	returnSettle.Check(t, "Workflow.Witnesses.ReturnSettle.return_ends_wait")
}

var startPointClosesOther = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.StartPointClosesOther",
	"Workflow.Faults.StartPointClosesOther.unchanged", "Workflow.Faults.StartPointClosesOther.refutes")

var c5Frames = leanlink.NewTheorems("../../lean", "Cores.Workflow.C5Frames",
	"Workflow.C5Frames.lines_refl", "Workflow.C5Frames.linked_of_fields", "Workflow.C5Frames.linked_getD",
	"Workflow.C5Frames.lines_putTask", "Workflow.C5Frames.linked_merging", "Workflow.C5Frames.linked_forIn",
	"Workflow.C5Frames.taskIndex_found", "Workflow.C5Frames.taskIndex_absent", "Workflow.C5Frames.taskIndex_ids",
	"Workflow.C5Frames.map_id_set", "Workflow.C5Frames.getD_set_self")

func TestLean_C5Frames_taskIndex_found(t *testing.T) {
	c5Frames.Check(t, "Workflow.C5Frames.taskIndex_found")
}
func TestLean_C5Frames_taskIndex_absent(t *testing.T) {
	c5Frames.Check(t, "Workflow.C5Frames.taskIndex_absent")
}
func TestLean_C5Frames_taskIndex_ids(t *testing.T) {
	c5Frames.Check(t, "Workflow.C5Frames.taskIndex_ids")
}
func TestLean_C5Frames_map_id_set(t *testing.T) { c5Frames.Check(t, "Workflow.C5Frames.map_id_set") }
func TestLean_C5Frames_getD_set_self(t *testing.T) {
	c5Frames.Check(t, "Workflow.C5Frames.getD_set_self")
}

var c5ResendFault = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.OpenOnResend",
	"Workflow.Faults.OpenOnResend.refutes_open_once")

func TestLean_step_good(t *testing.T)         { c5Helpers.Check(t, "Workflow.step_good") }
func TestLean_Ok_enter(t *testing.T)          { c5Helpers.Check(t, "Workflow.Ok.enter") }
func TestLean_Ok_returnWork(t *testing.T)     { c5Helpers.Check(t, "Workflow.Ok.returnWork") }
func TestLean_ok_moot_owe_frame(t *testing.T) { c5Helpers.Check(t, "Workflow.ok_moot_owe_frame") }
func TestLean_ok_moot_mergeBase(t *testing.T) { c5Helpers.Check(t, "Workflow.ok_moot_mergeBase") }
func TestLean_ok_moot_takeMerge(t *testing.T) { c5Helpers.Check(t, "Workflow.ok_moot_takeMerge") }
func TestLean_merge_take_cause_coverage(t *testing.T) {
	c5Helpers.Check(t, "Workflow.merge_take_cause_coverage")
}
func TestLean_merge_base_cause_coverage(t *testing.T) {
	c5Helpers.Check(t, "Workflow.merge_base_cause_coverage")
}
func TestLean_merged_with_owed_refutes_old_moot_contract(t *testing.T) {
	c5Helpers.Check(t, "Workflow.merged_with_owed_refutes_old_moot_contract")
}
func TestLean_workflow_moot_kind(t *testing.T)   { c5Helpers.Check(t, "Workflow.workflow_moot_kind") }
func TestLean_workflow_moot_reason(t *testing.T) { c5Helpers.Check(t, "Workflow.workflow_moot_reason") }
func TestLean_Ok_enterReady(t *testing.T)        { c5Helpers.Check(t, "Workflow.Ok.enterReady") }
func TestLean_Pending_mootAgentTask(t *testing.T) {
	c5Helpers.Check(t, "Workflow.Pending.mootAgentTask")
}
func TestLean_ok_moot_waitAgent(t *testing.T)    { c5Helpers.Check(t, "Workflow.ok_moot_waitAgent") }
func TestLean_good_agentAvailable(t *testing.T)  { c5Helpers.Check(t, "Workflow.good_agentAvailable") }
func TestLean_start_open_coverage(t *testing.T)  { c5Helpers.Check(t, "Workflow.start_open_coverage") }
func TestLean_start_close_coverage(t *testing.T) { c5Helpers.Check(t, "Workflow.start_close_coverage") }
func TestLean_start_moot_coverage(t *testing.T)  { c5Helpers.Check(t, "Workflow.start_moot_coverage") }
func TestLean_start_point_refutes_old_work_point_contract(t *testing.T) {
	c5Helpers.Check(t, "Workflow.start_point_refutes_old_work_point_contract")
}
func TestLean_Faults_StartPointClosesOther_unchanged(t *testing.T) {
	startPointClosesOther.Check(t, "Workflow.Faults.StartPointClosesOther.unchanged")
}
func TestLean_Faults_StartPointClosesOther_refutes(t *testing.T) {
	startPointClosesOther.Check(t, "Workflow.Faults.StartPointClosesOther.refutes")
}
func TestLean_C5Frames_lines_refl(t *testing.T) { c5Frames.Check(t, "Workflow.C5Frames.lines_refl") }
func TestLean_C5Frames_linked_of_fields(t *testing.T) {
	c5Frames.Check(t, "Workflow.C5Frames.linked_of_fields")
}
func TestLean_C5Frames_linked_getD(t *testing.T) { c5Frames.Check(t, "Workflow.C5Frames.linked_getD") }
func TestLean_C5Frames_lines_putTask(t *testing.T) {
	c5Frames.Check(t, "Workflow.C5Frames.lines_putTask")
}
func TestLean_C5Frames_linked_merging(t *testing.T) {
	c5Frames.Check(t, "Workflow.C5Frames.linked_merging")
}
func TestLean_C5Frames_linked_forIn(t *testing.T) {
	c5Frames.Check(t, "Workflow.C5Frames.linked_forIn")
}
func TestLean_OpenOnResend_refutes_open_once(t *testing.T) {
	c5ResendFault.Check(t, "Workflow.Faults.OpenOnResend.refutes_open_once")
}

var groupAnswers = leanlink.NewTheorems("../../lean", "Cores.Workflow.C5Answers",
	"Workflow.await_agent_opens_at_group_members", "Workflow.GroupMemberAnswer.busy_at_turn")

func TestLean_await_agent_opens_at_group_members(t *testing.T) {
	groupAnswers.Check(t, "Workflow.await_agent_opens_at_group_members")
}
func TestLean_GroupMemberAnswer_busy_at_turn(t *testing.T) {
	groupAnswers.Check(t, "Workflow.GroupMemberAnswer.busy_at_turn")
}

var startFrames = leanlink.NewTheorems("../../lean", "Cores.Workflow.C5Starts",
	"Workflow.step_keeps_runs_ordered", "Workflow.step_keeps_idsBelow", "Workflow.step_keeps_nonzero_episodes")

func TestLean_step_keeps_runs_ordered(t *testing.T) {
	startFrames.Check(t, "Workflow.step_keeps_runs_ordered")
}
func TestLean_step_keeps_idsBelow(t *testing.T) {
	startFrames.Check(t, "Workflow.step_keeps_idsBelow")
}
func TestLean_step_keeps_nonzero_episodes(t *testing.T) {
	startFrames.Check(t, "Workflow.step_keeps_nonzero_episodes")
}

var startWithdrawalCauses = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.StartWithdrawalCauses",
	"Workflow.AcceptingMootCauseProbe.accepting_moot_witness",
	"Workflow.AcceptingMootCauseProbe.worker_and_ungrouped_control",
	"Workflow.AcceptingMootCauseProbe.testing_withdrawal_refused",
	"Workflow.AcceptingMootCauseProbe.ungrouped_withdrawal_refused",
	"Workflow.StaleAttestedReturnProbe.taken_wait_withdrawn_without_entry",
	"Workflow.StaleAttestedReturnProbe.unjoined_control",
	"Workflow.StaleAttestedReturnProbe.joined_no_wait_control",
	"Workflow.StaleAttestedReturnProbe.no_owe_plant_has_no_cause",
	"Workflow.StaleAttestedReturnProbe.no_owe_withdrawal_refused",
	"Workflow.StaleAttestedReturnProbe.unjoined_attested_plant_refused",
	"Workflow.ReturnFailedInputVerifyingProbe.verifier_refutes_old_equation",
	"Workflow.ReturnFailedInputVerifyingProbe.no_verifier_control")

func TestLean_StartWithdrawalCauses_accepting_moot(t *testing.T) {
	startWithdrawalCauses.Check(t, "Workflow.AcceptingMootCauseProbe.accepting_moot_witness")
}

func TestLean_StartWithdrawalCauses_worker_and_ungrouped(t *testing.T) {
	startWithdrawalCauses.Check(t, "Workflow.AcceptingMootCauseProbe.worker_and_ungrouped_control")
}

func TestLean_StartWithdrawalCauses_testing_refused(t *testing.T) {
	startWithdrawalCauses.Check(t, "Workflow.AcceptingMootCauseProbe.testing_withdrawal_refused")
}

func TestLean_StartWithdrawalCauses_ungrouped_refused(t *testing.T) {
	startWithdrawalCauses.Check(t, "Workflow.AcceptingMootCauseProbe.ungrouped_withdrawal_refused")
}

func TestLean_StartWithdrawalCauses_taken_wait(t *testing.T) {
	startWithdrawalCauses.Check(t, "Workflow.StaleAttestedReturnProbe.taken_wait_withdrawn_without_entry")
}

func TestLean_StartWithdrawalCauses_attested_unjoined(t *testing.T) {
	startWithdrawalCauses.Check(t, "Workflow.StaleAttestedReturnProbe.unjoined_control")
}

func TestLean_StartWithdrawalCauses_joined_no_wait(t *testing.T) {
	startWithdrawalCauses.Check(t, "Workflow.StaleAttestedReturnProbe.joined_no_wait_control")
}

func TestLean_StartWithdrawalCauses_no_owe_plant(t *testing.T) {
	startWithdrawalCauses.Check(t, "Workflow.StaleAttestedReturnProbe.no_owe_plant_has_no_cause")
}

func TestLean_StartWithdrawalCauses_no_owe_refused(t *testing.T) {
	startWithdrawalCauses.Check(t, "Workflow.StaleAttestedReturnProbe.no_owe_withdrawal_refused")
}

func TestLean_StartWithdrawalCauses_attested_unjoined_refused(t *testing.T) {
	startWithdrawalCauses.Check(t, "Workflow.StaleAttestedReturnProbe.unjoined_attested_plant_refused")
}

func TestLean_StartWithdrawalCauses_verifying_input(t *testing.T) {
	startWithdrawalCauses.Check(t, "Workflow.ReturnFailedInputVerifyingProbe.verifier_refutes_old_equation")
}

func TestLean_StartWithdrawalCauses_no_verifier(t *testing.T) {
	startWithdrawalCauses.Check(t, "Workflow.ReturnFailedInputVerifyingProbe.no_verifier_control")
}
