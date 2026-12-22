//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

var roundGuarantees = leanlink.NewTheorems("../../lean", "Cores.Workflow.Round",
	"Workflow.Round.reviewOn_comment",
	"Workflow.Round.reviewOn_earlier",
	"Workflow.Round.roundEvent_earlier",
	"Workflow.Round.step_earlier_run_decides_nothing",
	"Workflow.Round.hold_ne_merge",
	"Workflow.Round.tellMerger_told",
	"Workflow.Round.tellMerger_merges_only_on_yes",
	"Workflow.Round.mootOwed_pr",
	"Workflow.Round.mootAgentTask_pr",
	"Workflow.Round.tellEnded_pr",
	"Workflow.Round.rememberRunningAgent_pr",
	"Workflow.Round.waitAgent_pr",
	"Workflow.Round.takeMerge_pr",
	"Workflow.Round.ite_s_pr",
	"Workflow.Round.ite_id_s_pr",
	"Workflow.Round.emit_pr",
	"Workflow.Round.owe_pr",
	"Workflow.Round.enterReady_pr",
	"Workflow.Round.holdRerun_pr",
	"Workflow.Round.rerunStart_pr",
	"Workflow.Round.oweRerun_pr",
	"Workflow.Round.tellMerger_approval",
	"Workflow.Round.resetApproval_reads_no",
	"Workflow.Round.resetOn_reads_no",
	"Workflow.Round.resetOn_none",
	"Workflow.Round.resetBy_change_head",
	"Workflow.Round.changeOn_own",
	"Workflow.Round.changeOn_reset_reads_no",
	"Workflow.Round.changeOn_no_reset_keeps",
	"Workflow.Round.put_shape",
	"Workflow.Round.find_shape",
	"Workflow.Round.rowAt_putRow",
	"Workflow.Round.withoutDeferred_key",
	"Workflow.Round.withoutDeferred_stuck",
	"Workflow.Round.stuckRound_effects",
	"Workflow.Round.settleRound_stuck",
	"Workflow.Round.roundOpens_new",
	"Workflow.Round.settleRound_tells_once",
	"Workflow.Round.tellMerger_grows",
	"Workflow.Round.exists_tellMerger",
	"Workflow.Round.waitAgent_owes",
	"Workflow.Round.enterReady_owes",
	"Workflow.Round.rerunStart_owes",
	"Workflow.Round.oweRerun_owes",
	"Workflow.Round.oweRerun_put",
	"Workflow.Round.resetApproval_owes_rerun",
	"Workflow.Round.settleRound_open",
	"Workflow.Round.settleRound_open_emits_round",
	"Workflow.Round.settleRound_stuck_merge",
	"Workflow.Round.settleRound_unapproved",
	"Workflow.Round.settleRound_unreturned",
	"Workflow.Round.settleRound_onMain",
	"Workflow.Round.on_ite",
	"Workflow.Round.on_bind",
	"Workflow.Round.onP_bind",
	"Workflow.Round.on_pure",
	"Workflow.Round.on_run",
	"Workflow.Round.onP_run",
	"Workflow.Round.onP_pure",
	"Workflow.Round.onP_mk",
	"Workflow.Round.onP_ite",
	"Workflow.Round.on_forIn",
	"Workflow.Round.on_forIn_range",
	"Workflow.Round.on_forIn_fst",
	"Workflow.Round.on_bind_fst",
	"Workflow.Round.on_bind_data",
	"Workflow.Round.onP_bind_data",
	"Workflow.Round.onStep_bind_data",
	"Workflow.Round.onStepM_yield",
	"Workflow.Round.onStepM_done",
	"Workflow.Round.onStepM_yield_var",
	"Workflow.Round.onStepM_done_var",
	"Workflow.Round.onStep_bind",
	"Workflow.Round.onStep_yield",
	"Workflow.Round.onStep_done",
	"Workflow.Round.onStep_ite",
	"Workflow.Round.optOn_forIn",
	"Workflow.Round.onP_bind_early",
	"Workflow.Round.optOnStep_done",
	"Workflow.Round.optOnStep_yield_none",
	"Workflow.Round.optOnStep_yield_same",
	"Workflow.Round.optOn_some",
	"Workflow.Round.optOn_none",
	"Workflow.Round.ite_app",
	"Workflow.Round.ite_app2",
	"Workflow.Round.not_failed_of_kind",
	"Workflow.Round.not_failed_of_result",
	"Workflow.Round.KeysKept.refl",
	"Workflow.Round.KeysKept.trans",
	"Workflow.Round.KeysKept.put",
	"Workflow.Round.Adds.refl",
	"Workflow.Round.Adds.trans",
	"Workflow.Round.Adds.of_effects",
	"Workflow.Round.Adds.emit",
	"Workflow.Round.Adds.mk",
	"Workflow.Round.Adds.mootOwed",
	"Workflow.Round.Adds.mootAgentTask",
	"Workflow.Round.Adds.forgetRunningAgent",
	"Workflow.Round.Adds.rememberRunningAgent",
	"Workflow.Round.Adds.rememberHeldRetroAgent",
	"Workflow.Round.Adds.tellEnded",
	"Workflow.Round.Adds.owe",
	"Workflow.Round.Adds.holdRetro",
	"Workflow.Round.Adds.awaitChildren",
	"Workflow.Round.Adds.holdsStart",
	"Workflow.Round.Adds.waitAgent",
	"Workflow.Round.Adds.takeMerge",
	"Workflow.Round.Adds.enterReady",
	"Workflow.Round.Adds.tellMerger",
	"Workflow.Round.Adds.holdRerun",
	"Workflow.Round.Adds.rerunStart",
	"Workflow.Round.Adds.oweRerun",
	"Workflow.Round.Adds.afterEntry",
	"Workflow.Round.Adds.enter",
	"Workflow.Round.Adds.waitAttestation",
	"Workflow.Round.Adds.tellInputHead",
	"Workflow.Round.Adds.queueAttestationRead",
	"Workflow.Round.Adds.finishPass",
	"Workflow.Round.Adds.finishRounds",
	"Workflow.Round.Adds.finishAttested",
	"Workflow.Round.Adds.mergeAttested",
	"Workflow.Round.Adds.passAttested",
	"Workflow.Round.Adds.moveOn",
	"Workflow.Round.Adds.tellReviewerOnce",
	"Workflow.Round.Adds.tellClarification",
	"Workflow.Round.Adds.tellRejection",
	"Workflow.Round.Keys.refl",
	"Workflow.Round.Keys.emit",
	"Workflow.Round.Keys.mk",
	"Workflow.Round.Keys.mootOwed",
	"Workflow.Round.Keys.forgetRunningAgent",
	"Workflow.Round.Keys.waitAttestation",
	"Workflow.Round.Keys.tellInputHead",
	"Workflow.Round.Keys.queueAttestationRead",
	"Workflow.Round.Keys.finishPass",
	"Workflow.Round.Keys.finishRounds",
	"Workflow.Round.Keys.finishAttested",
	"Workflow.Round.Keys.mergeAttested",
	"Workflow.Round.Keys.trans",
	"Workflow.Round.recordThen_eq",
	"Workflow.Round.passAttested_eq",
	"Workflow.Round.passRecorded_key",
	"Workflow.Round.passGate_eq",
	"Workflow.Round.Keys.passAttested",
	"Workflow.Round.Keys.tellReviewerOnce",
	"Workflow.Round.Keys.tellClarification",
	"Workflow.Round.Keys.tellRejection",
	"Workflow.Round.NoRound.refl",
	"Workflow.Round.NoRound.trans",
	"Workflow.Round.NoRound.emit",
	"Workflow.Round.NoRound.mk",
	"Workflow.Round.NoRound.stuckRound",
	"Workflow.Round.NoRound.tellStuckMergeState",
	"Workflow.Round.NoRound.tellReviewerOnce",
	"Workflow.Round.NoRound.tellClarification",
	"Workflow.Round.NoRound.tellRejection",
	"Workflow.Round.NoRound.rejectedAttestation",
	"Workflow.Round.NoRound.approveAttestation",
	"Workflow.Round.roundOpens_no_limit",
	"Workflow.Round.Adds.rerunPassed",
	"Workflow.Round.rerunPassed_pass",
	"Workflow.Round.settleRound_round_names_no_limit",
	"Workflow.Round.Only.refl",
	"Workflow.Round.Only.of_eq",
	"Workflow.Round.Only.trans",
	"Workflow.Round.Only.ite",
	"Workflow.Round.Only.put",
	"Workflow.Round.Only.ids",
	"Workflow.Round.Only.taskIndex",
	"Workflow.Round.holdsStart_only",
	"Workflow.Round.enterReady_only",
	"Workflow.Round.enter_only",
	"Workflow.Round.enter_pass_at",
	"Workflow.Round.moveOn_pass",
	"Workflow.Round.settleRound_keeps_merged_work")

func TestLean_Round_reviewOn_comment(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.reviewOn_comment")
}

func TestLean_Round_reviewOn_earlier(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.reviewOn_earlier")
}

func TestLean_Round_roundEvent_earlier(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.roundEvent_earlier")
}

func TestLean_Round_step_earlier_run_decides_nothing(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.step_earlier_run_decides_nothing")
}

func TestLean_Round_hold_ne_merge(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.hold_ne_merge")
}

func TestLean_Round_tellMerger_told(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.tellMerger_told")
}

func TestLean_Round_tellMerger_merges_only_on_yes(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.tellMerger_merges_only_on_yes")
}

func TestLean_Round_mootOwed_pr(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.mootOwed_pr")
}

func TestLean_Round_mootAgentTask_pr(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.mootAgentTask_pr")
}

func TestLean_Round_tellEnded_pr(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.tellEnded_pr")
}

func TestLean_Round_rememberRunningAgent_pr(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.rememberRunningAgent_pr")
}

func TestLean_Round_waitAgent_pr(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.waitAgent_pr")
}

func TestLean_Round_takeMerge_pr(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.takeMerge_pr")
}

func TestLean_Round_ite_s_pr(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.ite_s_pr")
}

func TestLean_Round_ite_id_s_pr(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.ite_id_s_pr")
}

func TestLean_Round_emit_pr(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.emit_pr")
}

func TestLean_Round_owe_pr(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.owe_pr")
}

func TestLean_Round_enterReady_pr(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.enterReady_pr")
}

func TestLean_Round_holdRerun_pr(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.holdRerun_pr")
}

func TestLean_Round_rerunStart_pr(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.rerunStart_pr")
}

func TestLean_Round_oweRerun_pr(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.oweRerun_pr")
}

func TestLean_Round_tellMerger_approval(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.tellMerger_approval")
}

func TestLean_Round_resetApproval_reads_no(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.resetApproval_reads_no")
}

func TestLean_Round_resetOn_reads_no(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.resetOn_reads_no")
}

func TestLean_Round_resetOn_none(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.resetOn_none")
}

func TestLean_Round_resetBy_change_head(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.resetBy_change_head")
}

func TestLean_Round_changeOn_own(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.changeOn_own")
}

func TestLean_Round_changeOn_reset_reads_no(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.changeOn_reset_reads_no")
}

func TestLean_Round_changeOn_no_reset_keeps(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.changeOn_no_reset_keeps")
}

func TestLean_Round_put_shape(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.put_shape")
}

func TestLean_Round_find_shape(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.find_shape")
}

func TestLean_Round_rowAt_putRow(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.rowAt_putRow")
}

func TestLean_Round_withoutDeferred_key(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.withoutDeferred_key")
}

func TestLean_Round_withoutDeferred_stuck(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.withoutDeferred_stuck")
}

func TestLean_Round_stuckRound_effects(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.stuckRound_effects")
}

func TestLean_Round_settleRound_stuck(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.settleRound_stuck")
}

func TestLean_Round_roundOpens_new(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.roundOpens_new")
}

func TestLean_Round_settleRound_tells_once(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.settleRound_tells_once")
}

func TestLean_Round_tellMerger_grows(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.tellMerger_grows")
}

func TestLean_Round_exists_tellMerger(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.exists_tellMerger")
}

func TestLean_Round_waitAgent_owes(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.waitAgent_owes")
}

func TestLean_Round_enterReady_owes(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.enterReady_owes")
}

func TestLean_Round_rerunStart_owes(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.rerunStart_owes")
}

func TestLean_Round_oweRerun_owes(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.oweRerun_owes")
}

func TestLean_Round_oweRerun_put(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.oweRerun_put")
}

func TestLean_Round_resetApproval_owes_rerun(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.resetApproval_owes_rerun")
}

func TestLean_Round_settleRound_open(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.settleRound_open")
}

func TestLean_Round_settleRound_open_emits_round(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.settleRound_open_emits_round")
}

func TestLean_Round_settleRound_stuck_merge(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.settleRound_stuck_merge")
}

func TestLean_Round_settleRound_unapproved(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.settleRound_unapproved")
}

func TestLean_Round_settleRound_unreturned(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.settleRound_unreturned")
}

func TestLean_Round_settleRound_onMain(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.settleRound_onMain")
}

func TestLean_Round_on_ite(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.on_ite")
}

func TestLean_Round_on_bind(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.on_bind")
}

func TestLean_Round_onP_bind(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.onP_bind")
}

func TestLean_Round_on_pure(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.on_pure")
}

func TestLean_Round_on_run(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.on_run")
}

func TestLean_Round_onP_run(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.onP_run")
}

func TestLean_Round_onP_pure(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.onP_pure")
}

func TestLean_Round_onP_mk(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.onP_mk")
}

func TestLean_Round_onP_ite(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.onP_ite")
}

func TestLean_Round_on_forIn(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.on_forIn")
}

func TestLean_Round_on_forIn_range(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.on_forIn_range")
}

func TestLean_Round_on_forIn_fst(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.on_forIn_fst")
}

func TestLean_Round_on_bind_fst(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.on_bind_fst")
}

func TestLean_Round_on_bind_data(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.on_bind_data")
}

func TestLean_Round_onP_bind_data(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.onP_bind_data")
}

func TestLean_Round_onStep_bind_data(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.onStep_bind_data")
}

func TestLean_Round_onStepM_yield(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.onStepM_yield")
}

func TestLean_Round_onStepM_done(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.onStepM_done")
}

func TestLean_Round_onStepM_yield_var(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.onStepM_yield_var")
}

func TestLean_Round_onStepM_done_var(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.onStepM_done_var")
}

func TestLean_Round_onStep_bind(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.onStep_bind")
}

func TestLean_Round_onStep_yield(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.onStep_yield")
}

func TestLean_Round_onStep_done(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.onStep_done")
}

func TestLean_Round_onStep_ite(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.onStep_ite")
}

func TestLean_Round_optOn_forIn(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.optOn_forIn")
}

func TestLean_Round_onP_bind_early(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.onP_bind_early")
}

func TestLean_Round_optOnStep_done(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.optOnStep_done")
}

func TestLean_Round_optOnStep_yield_none(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.optOnStep_yield_none")
}

func TestLean_Round_optOnStep_yield_same(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.optOnStep_yield_same")
}

func TestLean_Round_optOn_some(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.optOn_some")
}

func TestLean_Round_optOn_none(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.optOn_none")
}

func TestLean_Round_ite_app(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.ite_app")
}

func TestLean_Round_ite_app2(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.ite_app2")
}

func TestLean_Round_not_failed_of_kind(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.not_failed_of_kind")
}

func TestLean_Round_not_failed_of_result(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.not_failed_of_result")
}

func TestLean_Round_KeysKept_refl(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.KeysKept.refl")
}

func TestLean_Round_KeysKept_trans(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.KeysKept.trans")
}

func TestLean_Round_KeysKept_put(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.KeysKept.put")
}

func TestLean_Round_Adds_refl(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Adds.refl")
}

func TestLean_Round_Adds_trans(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Adds.trans")
}

func TestLean_Round_Adds_of_effects(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Adds.of_effects")
}

func TestLean_Round_Adds_emit(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Adds.emit")
}

func TestLean_Round_Adds_mk(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Adds.mk")
}

func TestLean_Round_Adds_mootOwed(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Adds.mootOwed")
}

func TestLean_Round_Adds_mootAgentTask(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Adds.mootAgentTask")
}

func TestLean_Round_Adds_forgetRunningAgent(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Adds.forgetRunningAgent")
}

func TestLean_Round_Adds_rememberRunningAgent(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Adds.rememberRunningAgent")
}

func TestLean_Round_Adds_rememberHeldRetroAgent(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Adds.rememberHeldRetroAgent")
}

func TestLean_Round_Adds_tellEnded(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Adds.tellEnded")
}

func TestLean_Round_Adds_owe(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Adds.owe")
}

func TestLean_Round_Adds_holdRetro(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Adds.holdRetro")
}

func TestLean_Round_Adds_awaitChildren(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Adds.awaitChildren")
}

func TestLean_Round_Adds_holdsStart(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Adds.holdsStart")
}

func TestLean_Round_Adds_waitAgent(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Adds.waitAgent")
}

func TestLean_Round_Adds_takeMerge(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Adds.takeMerge")
}

func TestLean_Round_Adds_enterReady(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Adds.enterReady")
}

func TestLean_Round_Adds_tellMerger(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Adds.tellMerger")
}

func TestLean_Round_Adds_holdRerun(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Adds.holdRerun")
}

func TestLean_Round_Adds_rerunStart(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Adds.rerunStart")
}

func TestLean_Round_Adds_oweRerun(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Adds.oweRerun")
}

func TestLean_Round_Adds_afterEntry(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Adds.afterEntry")
}

func TestLean_Round_Adds_enter(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Adds.enter")
}

func TestLean_Round_Adds_waitAttestation(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Adds.waitAttestation")
}

func TestLean_Round_Adds_tellInputHead(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Adds.tellInputHead")
}

func TestLean_Round_Adds_queueAttestationRead(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Adds.queueAttestationRead")
}

func TestLean_Round_Adds_finishPass(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Adds.finishPass")
}

func TestLean_Round_Adds_finishRounds(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Adds.finishRounds")
}

func TestLean_Round_Adds_finishAttested(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Adds.finishAttested")
}

func TestLean_Round_Adds_mergeAttested(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Adds.mergeAttested")
}

func TestLean_Round_Adds_passAttested(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Adds.passAttested")
}

func TestLean_Round_Adds_moveOn(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Adds.moveOn")
}

func TestLean_Round_Adds_tellReviewerOnce(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Adds.tellReviewerOnce")
}

func TestLean_Round_Adds_tellClarification(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Adds.tellClarification")
}

func TestLean_Round_Adds_tellRejection(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Adds.tellRejection")
}

func TestLean_Round_Keys_refl(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Keys.refl")
}

func TestLean_Round_Keys_emit(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Keys.emit")
}

func TestLean_Round_Keys_mk(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Keys.mk")
}

func TestLean_Round_Keys_mootOwed(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Keys.mootOwed")
}

func TestLean_Round_Keys_forgetRunningAgent(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Keys.forgetRunningAgent")
}

func TestLean_Round_Keys_waitAttestation(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Keys.waitAttestation")
}

func TestLean_Round_Keys_tellInputHead(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Keys.tellInputHead")
}

func TestLean_Round_Keys_queueAttestationRead(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Keys.queueAttestationRead")
}

func TestLean_Round_Keys_finishPass(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Keys.finishPass")
}

func TestLean_Round_Keys_finishRounds(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Keys.finishRounds")
}

func TestLean_Round_Keys_finishAttested(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Keys.finishAttested")
}

func TestLean_Round_Keys_mergeAttested(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Keys.mergeAttested")
}

func TestLean_Round_Keys_trans(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Keys.trans")
}

func TestLean_Round_recordThen_eq(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.recordThen_eq")
}

func TestLean_Round_passAttested_eq(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.passAttested_eq")
}

func TestLean_Round_passRecorded_key(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.passRecorded_key")
}

func TestLean_Round_passGate_eq(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.passGate_eq")
}

func TestLean_Round_Keys_passAttested(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Keys.passAttested")
}

func TestLean_Round_Keys_tellReviewerOnce(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Keys.tellReviewerOnce")
}

func TestLean_Round_Keys_tellClarification(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Keys.tellClarification")
}

func TestLean_Round_Keys_tellRejection(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Keys.tellRejection")
}

func TestLean_Round_NoRound_refl(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.NoRound.refl")
}

func TestLean_Round_NoRound_trans(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.NoRound.trans")
}

func TestLean_Round_NoRound_emit(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.NoRound.emit")
}

func TestLean_Round_NoRound_mk(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.NoRound.mk")
}

func TestLean_Round_NoRound_stuckRound(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.NoRound.stuckRound")
}

func TestLean_Round_NoRound_tellStuckMergeState(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.NoRound.tellStuckMergeState")
}

func TestLean_Round_NoRound_tellReviewerOnce(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.NoRound.tellReviewerOnce")
}

func TestLean_Round_NoRound_tellClarification(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.NoRound.tellClarification")
}

func TestLean_Round_NoRound_tellRejection(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.NoRound.tellRejection")
}

func TestLean_Round_NoRound_rejectedAttestation(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.NoRound.rejectedAttestation")
}

func TestLean_Round_NoRound_approveAttestation(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.NoRound.approveAttestation")
}

func TestLean_Round_roundOpens_no_limit(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.roundOpens_no_limit")
}

func TestLean_Round_Adds_rerunPassed(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Adds.rerunPassed")
}

func TestLean_Round_rerunPassed_pass(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.rerunPassed_pass")
}

func TestLean_Round_settleRound_round_names_no_limit(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.settleRound_round_names_no_limit")
}

func TestLean_Round_Only_refl(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Only.refl")
}

func TestLean_Round_Only_of_eq(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Only.of_eq")
}

func TestLean_Round_Only_trans(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Only.trans")
}

func TestLean_Round_Only_ite(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Only.ite")
}

func TestLean_Round_Only_put(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Only.put")
}

func TestLean_Round_Only_ids(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Only.ids")
}

func TestLean_Round_Only_taskIndex(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.Only.taskIndex")
}

func TestLean_Round_holdsStart_only(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.holdsStart_only")
}

func TestLean_Round_enterReady_only(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.enterReady_only")
}

func TestLean_Round_enter_only(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.enter_only")
}

func TestLean_Round_enter_pass_at(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.enter_pass_at")
}

func TestLean_Round_moveOn_pass(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.moveOn_pass")
}

func TestLean_Round_settleRound_keeps_merged_work(t *testing.T) {
	roundGuarantees.Check(t, "Workflow.Round.settleRound_keeps_merged_work")
}

var roundFaultEarlierRun = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RoundEarlierRun",
	"Workflow.Faults.RoundEarlierRun.earlier",
	"Workflow.Faults.RoundEarlierRun.fires",
	"Workflow.Faults.RoundEarlierRun.refutes",
	"Workflow.Faults.RoundEarlierRun.control",
	"Workflow.Faults.RoundEarlierRun.control_here")

func TestLean_Faults_RoundEarlierRun_earlier(t *testing.T) {
	roundFaultEarlierRun.Check(t, "Workflow.Faults.RoundEarlierRun.earlier")
}

func TestLean_Faults_RoundEarlierRun_fires(t *testing.T) {
	roundFaultEarlierRun.Check(t, "Workflow.Faults.RoundEarlierRun.fires")
}

func TestLean_Faults_RoundEarlierRun_refutes(t *testing.T) {
	roundFaultEarlierRun.Check(t, "Workflow.Faults.RoundEarlierRun.refutes")
}

func TestLean_Faults_RoundEarlierRun_control(t *testing.T) {
	roundFaultEarlierRun.Check(t, "Workflow.Faults.RoundEarlierRun.control")
}

func TestLean_Faults_RoundEarlierRun_control_here(t *testing.T) {
	roundFaultEarlierRun.Check(t, "Workflow.Faults.RoundEarlierRun.control_here")
}

var roundFaultMergeUnapproved = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RoundMergeUnapproved",
	"Workflow.Faults.RoundMergeUnapproved.merge_may_old_false",
	"Workflow.Faults.RoundMergeUnapproved.tellMerger_told_old_false",
	"Workflow.Faults.RoundMergeUnapproved.change_keeps_old_false",
	"Workflow.Faults.RoundMergeUnapproved.changeOn_own_old_false",
	"Workflow.Faults.RoundMergeUnapproved.fires_merge",
	"Workflow.Faults.RoundMergeUnapproved.refutes_merge",
	"Workflow.Faults.RoundMergeUnapproved.control_merge",
	"Workflow.Faults.RoundMergeUnapproved.control_merge_here")

func TestLean_Faults_RoundMergeUnapproved_fires_merge(t *testing.T) {
	roundFaultMergeUnapproved.Check(t, "Workflow.Faults.RoundMergeUnapproved.fires_merge")
}

func TestLean_Faults_RoundMergeUnapproved_refutes_merge(t *testing.T) {
	roundFaultMergeUnapproved.Check(t, "Workflow.Faults.RoundMergeUnapproved.refutes_merge")
}

func TestLean_Faults_RoundMergeUnapproved_control_merge(t *testing.T) {
	roundFaultMergeUnapproved.Check(t, "Workflow.Faults.RoundMergeUnapproved.control_merge")
}

func TestLean_Faults_RoundMergeUnapproved_control_merge_here(t *testing.T) {
	roundFaultMergeUnapproved.Check(t, "Workflow.Faults.RoundMergeUnapproved.control_merge_here")
}

var roundFaultToldTwice = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RoundToldTwice",
	"Workflow.Faults.RoundToldTwice.fires",
	"Workflow.Faults.RoundToldTwice.refutes",
	"Workflow.Faults.RoundToldTwice.control",
	"Workflow.Faults.RoundToldTwice.control_here")

func TestLean_Faults_RoundToldTwice_fires(t *testing.T) {
	roundFaultToldTwice.Check(t, "Workflow.Faults.RoundToldTwice.fires")
}

func TestLean_Faults_RoundToldTwice_refutes(t *testing.T) {
	roundFaultToldTwice.Check(t, "Workflow.Faults.RoundToldTwice.refutes")
}

func TestLean_Faults_RoundToldTwice_control(t *testing.T) {
	roundFaultToldTwice.Check(t, "Workflow.Faults.RoundToldTwice.control")
}

func TestLean_Faults_RoundToldTwice_control_here(t *testing.T) {
	roundFaultToldTwice.Check(t, "Workflow.Faults.RoundToldTwice.control_here")
}

var roundFaultEndedWaits = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RoundEndedWaits",
	"Workflow.Faults.RoundEndedWaits.fires_owes",
	"Workflow.Faults.RoundEndedWaits.refutes_owes",
	"Workflow.Faults.RoundEndedWaits.control_owes",
	"Workflow.Faults.RoundEndedWaits.control_owes_here",
	"Workflow.Faults.RoundEndedWaits.fires_limit",
	"Workflow.Faults.RoundEndedWaits.refutes_limit",
	"Workflow.Faults.RoundEndedWaits.control_limit",
	"Workflow.Faults.RoundEndedWaits.control_limit_here")

func TestLean_Faults_RoundEndedWaits_fires_owes(t *testing.T) {
	roundFaultEndedWaits.Check(t, "Workflow.Faults.RoundEndedWaits.fires_owes")
}

func TestLean_Faults_RoundEndedWaits_refutes_owes(t *testing.T) {
	roundFaultEndedWaits.Check(t, "Workflow.Faults.RoundEndedWaits.refutes_owes")
}

func TestLean_Faults_RoundEndedWaits_control_owes(t *testing.T) {
	roundFaultEndedWaits.Check(t, "Workflow.Faults.RoundEndedWaits.control_owes")
}

func TestLean_Faults_RoundEndedWaits_control_owes_here(t *testing.T) {
	roundFaultEndedWaits.Check(t, "Workflow.Faults.RoundEndedWaits.control_owes_here")
}

func TestLean_Faults_RoundEndedWaits_fires_limit(t *testing.T) {
	roundFaultEndedWaits.Check(t, "Workflow.Faults.RoundEndedWaits.fires_limit")
}

func TestLean_Faults_RoundEndedWaits_refutes_limit(t *testing.T) {
	roundFaultEndedWaits.Check(t, "Workflow.Faults.RoundEndedWaits.refutes_limit")
}

func TestLean_Faults_RoundEndedWaits_control_limit(t *testing.T) {
	roundFaultEndedWaits.Check(t, "Workflow.Faults.RoundEndedWaits.control_limit")
}

func TestLean_Faults_RoundEndedWaits_control_limit_here(t *testing.T) {
	roundFaultEndedWaits.Check(t, "Workflow.Faults.RoundEndedWaits.control_limit_here")
}

var resetRerun = leanlink.NewTheorems("../../lean", "Cores.Workflow.ResetRerun",
	"Workflow.ResetRerun.rerunAgain_owes",
	"Workflow.ResetRerun.rerunAgain_keeps_delivered",
	"Workflow.ResetRerun.supersedeReruns_split",
	"Workflow.ResetRerun.resetApproval_owes_undelivered",
	"Workflow.ResetRerun.resetApproval_keeps_delivered",
	"Workflow.ResetRerun.resetOn_owes_newCommit",
	"Workflow.ResetRerun.supersedeReruns_starts",
	"Workflow.ResetRerun.resetApproval_joins_only_at_merge")

func TestLean_ResetRerun_rerunAgain_owes(t *testing.T) {
	resetRerun.Check(t, "Workflow.ResetRerun.rerunAgain_owes")
}

func TestLean_ResetRerun_rerunAgain_keeps_delivered(t *testing.T) {
	resetRerun.Check(t, "Workflow.ResetRerun.rerunAgain_keeps_delivered")
}

func TestLean_ResetRerun_supersedeReruns_split(t *testing.T) {
	resetRerun.Check(t, "Workflow.ResetRerun.supersedeReruns_split")
}

func TestLean_ResetRerun_resetApproval_owes_undelivered(t *testing.T) {
	resetRerun.Check(t, "Workflow.ResetRerun.resetApproval_owes_undelivered")
}

func TestLean_ResetRerun_resetApproval_keeps_delivered(t *testing.T) {
	resetRerun.Check(t, "Workflow.ResetRerun.resetApproval_keeps_delivered")
}

func TestLean_ResetRerun_resetOn_owes_newCommit(t *testing.T) {
	resetRerun.Check(t, "Workflow.ResetRerun.resetOn_owes_newCommit")
}

func TestLean_ResetRerun_supersedeReruns_starts(t *testing.T) {
	resetRerun.Check(t, "Workflow.ResetRerun.supersedeReruns_starts")
}

func TestLean_ResetRerun_resetApproval_joins_only_at_merge(t *testing.T) {
	resetRerun.Check(t, "Workflow.ResetRerun.resetApproval_joins_only_at_merge")
}

var resetFaultJoinsWaiting = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ResetJoinsWaiting",
	"Workflow.Faults.ResetJoinsWaiting.fires",
	"Workflow.Faults.ResetJoinsWaiting.refutes",
	"Workflow.Faults.ResetJoinsWaiting.control",
	"Workflow.Faults.ResetJoinsWaiting.control_here",
	"Workflow.Faults.ResetJoinsWaiting.control_atMerge",
	"Workflow.Faults.ResetJoinsWaiting.control_atMerge_here")

func TestLean_Faults_ResetJoinsWaiting_fires(t *testing.T) {
	resetFaultJoinsWaiting.Check(t, "Workflow.Faults.ResetJoinsWaiting.fires")
}

func TestLean_Faults_ResetJoinsWaiting_refutes(t *testing.T) {
	resetFaultJoinsWaiting.Check(t, "Workflow.Faults.ResetJoinsWaiting.refutes")
}

func TestLean_Faults_ResetJoinsWaiting_control(t *testing.T) {
	resetFaultJoinsWaiting.Check(t, "Workflow.Faults.ResetJoinsWaiting.control")
}

func TestLean_Faults_ResetJoinsWaiting_control_here(t *testing.T) {
	resetFaultJoinsWaiting.Check(t, "Workflow.Faults.ResetJoinsWaiting.control_here")
}

func TestLean_Faults_ResetJoinsWaiting_control_atMerge(t *testing.T) {
	resetFaultJoinsWaiting.Check(t, "Workflow.Faults.ResetJoinsWaiting.control_atMerge")
}

func TestLean_Faults_ResetJoinsWaiting_control_atMerge_here(t *testing.T) {
	resetFaultJoinsWaiting.Check(t, "Workflow.Faults.ResetJoinsWaiting.control_atMerge_here")
}

var resetFaultReruns = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ResetReruns",
	"Workflow.Faults.ResetReruns.fires_newCommit",
	"Workflow.Faults.ResetReruns.refutes_newCommit",
	"Workflow.Faults.ResetReruns.control_newCommit",
	"Workflow.Faults.ResetReruns.control_newCommit_here",
	"Workflow.Faults.ResetReruns.fires_keeps",
	"Workflow.Faults.ResetReruns.refutes_keeps",
	"Workflow.Faults.ResetReruns.control_keeps",
	"Workflow.Faults.ResetReruns.control_keeps_here",
	"Workflow.Faults.ResetReruns.fires_idleOnly",
	"Workflow.Faults.ResetReruns.refutes_idleOnly",
	"Workflow.Faults.ResetReruns.control_idleOnly",
	"Workflow.Faults.ResetReruns.control_idleOnly_here",
	"Workflow.Faults.ResetReruns.fires_readAfterOwed",
	"Workflow.Faults.ResetReruns.refutes_readAfterOwed",
	"Workflow.Faults.ResetReruns.control_readAfterOwed",
	"Workflow.Faults.ResetReruns.control_readAfterOwed_here",
	"Workflow.Faults.ResetReruns.fires_readAfterHeld",
	"Workflow.Faults.ResetReruns.refutes_readAfterHeld",
	"Workflow.Faults.ResetReruns.control_readAfterHeld",
	"Workflow.Faults.ResetReruns.control_readAfterHeld_here")

func TestLean_Faults_ResetReruns_fires_newCommit(t *testing.T) {
	resetFaultReruns.Check(t, "Workflow.Faults.ResetReruns.fires_newCommit")
}

func TestLean_Faults_ResetReruns_refutes_newCommit(t *testing.T) {
	resetFaultReruns.Check(t, "Workflow.Faults.ResetReruns.refutes_newCommit")
}

func TestLean_Faults_ResetReruns_control_newCommit(t *testing.T) {
	resetFaultReruns.Check(t, "Workflow.Faults.ResetReruns.control_newCommit")
}

func TestLean_Faults_ResetReruns_control_newCommit_here(t *testing.T) {
	resetFaultReruns.Check(t, "Workflow.Faults.ResetReruns.control_newCommit_here")
}

func TestLean_Faults_ResetReruns_fires_keeps(t *testing.T) {
	resetFaultReruns.Check(t, "Workflow.Faults.ResetReruns.fires_keeps")
}

func TestLean_Faults_ResetReruns_refutes_keeps(t *testing.T) {
	resetFaultReruns.Check(t, "Workflow.Faults.ResetReruns.refutes_keeps")
}

func TestLean_Faults_ResetReruns_control_keeps(t *testing.T) {
	resetFaultReruns.Check(t, "Workflow.Faults.ResetReruns.control_keeps")
}

func TestLean_Faults_ResetReruns_control_keeps_here(t *testing.T) {
	resetFaultReruns.Check(t, "Workflow.Faults.ResetReruns.control_keeps_here")
}

func TestLean_Faults_ResetReruns_fires_idleOnly(t *testing.T) {
	resetFaultReruns.Check(t, "Workflow.Faults.ResetReruns.fires_idleOnly")
}

func TestLean_Faults_ResetReruns_refutes_idleOnly(t *testing.T) {
	resetFaultReruns.Check(t, "Workflow.Faults.ResetReruns.refutes_idleOnly")
}

func TestLean_Faults_ResetReruns_control_idleOnly(t *testing.T) {
	resetFaultReruns.Check(t, "Workflow.Faults.ResetReruns.control_idleOnly")
}

func TestLean_Faults_ResetReruns_control_idleOnly_here(t *testing.T) {
	resetFaultReruns.Check(t, "Workflow.Faults.ResetReruns.control_idleOnly_here")
}

func TestLean_Faults_ResetReruns_fires_readAfterOwed(t *testing.T) {
	resetFaultReruns.Check(t, "Workflow.Faults.ResetReruns.fires_readAfterOwed")
}

func TestLean_Faults_ResetReruns_refutes_readAfterOwed(t *testing.T) {
	resetFaultReruns.Check(t, "Workflow.Faults.ResetReruns.refutes_readAfterOwed")
}

func TestLean_Faults_ResetReruns_control_readAfterOwed(t *testing.T) {
	resetFaultReruns.Check(t, "Workflow.Faults.ResetReruns.control_readAfterOwed")
}

func TestLean_Faults_ResetReruns_control_readAfterOwed_here(t *testing.T) {
	resetFaultReruns.Check(t, "Workflow.Faults.ResetReruns.control_readAfterOwed_here")
}

func TestLean_Faults_ResetReruns_fires_readAfterHeld(t *testing.T) {
	resetFaultReruns.Check(t, "Workflow.Faults.ResetReruns.fires_readAfterHeld")
}

func TestLean_Faults_ResetReruns_refutes_readAfterHeld(t *testing.T) {
	resetFaultReruns.Check(t, "Workflow.Faults.ResetReruns.refutes_readAfterHeld")
}

func TestLean_Faults_ResetReruns_control_readAfterHeld(t *testing.T) {
	resetFaultReruns.Check(t, "Workflow.Faults.ResetReruns.control_readAfterHeld")
}

func TestLean_Faults_ResetReruns_control_readAfterHeld_here(t *testing.T) {
	resetFaultReruns.Check(t, "Workflow.Faults.ResetReruns.control_readAfterHeld_here")
}

var faultsSupersededRunDelivered = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.SupersededRunDelivered",
	"Workflow.Faults.SupersededRunDelivered.copy_is",
	"Workflow.Faults.SupersededRunDelivered.fires",
	"Workflow.Faults.SupersededRunDelivered.refutes",
	"Workflow.Faults.SupersededRunDelivered.control",
	"Workflow.Faults.SupersededRunDelivered.control_here")

func TestLean_Faults_SupersededRunDelivered_copy_is(t *testing.T) {
	faultsSupersededRunDelivered.Check(t, "Workflow.Faults.SupersededRunDelivered.copy_is")
}

func TestLean_Faults_SupersededRunDelivered_fires(t *testing.T) {
	faultsSupersededRunDelivered.Check(t, "Workflow.Faults.SupersededRunDelivered.fires")
}

func TestLean_Faults_SupersededRunDelivered_refutes(t *testing.T) {
	faultsSupersededRunDelivered.Check(t, "Workflow.Faults.SupersededRunDelivered.refutes")
}

func TestLean_Faults_SupersededRunDelivered_control(t *testing.T) {
	faultsSupersededRunDelivered.Check(t, "Workflow.Faults.SupersededRunDelivered.control")
}

func TestLean_Faults_SupersededRunDelivered_control_here(t *testing.T) {
	faultsSupersededRunDelivered.Check(t, "Workflow.Faults.SupersededRunDelivered.control_here")
}

var resetFaultWithdrawsHeld = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ResetWithdrawsHeld",
	"Workflow.Faults.ResetWithdrawsHeld.fires_episodeZero",
	"Workflow.Faults.ResetWithdrawsHeld.refutes_episodeZero",
	"Workflow.Faults.ResetWithdrawsHeld.control_episodeZero",
	"Workflow.Faults.ResetWithdrawsHeld.control_episodeZero_here",
	"Workflow.Faults.ResetWithdrawsHeld.fires_priorGeneration",
	"Workflow.Faults.ResetWithdrawsHeld.refutes_priorGeneration",
	"Workflow.Faults.ResetWithdrawsHeld.control_priorGeneration",
	"Workflow.Faults.ResetWithdrawsHeld.control_priorGeneration_here",
	"Workflow.Faults.ResetWithdrawsHeld.fires_offRerun",
	"Workflow.Faults.ResetWithdrawsHeld.refutes_offRerun",
	"Workflow.Faults.ResetWithdrawsHeld.control_offRerun",
	"Workflow.Faults.ResetWithdrawsHeld.control_offRerun_here")

func TestLean_Faults_ResetWithdrawsHeld_fires_episodeZero(t *testing.T) {
	resetFaultWithdrawsHeld.Check(t, "Workflow.Faults.ResetWithdrawsHeld.fires_episodeZero")
}

func TestLean_Faults_ResetWithdrawsHeld_refutes_episodeZero(t *testing.T) {
	resetFaultWithdrawsHeld.Check(t, "Workflow.Faults.ResetWithdrawsHeld.refutes_episodeZero")
}

func TestLean_Faults_ResetWithdrawsHeld_control_episodeZero(t *testing.T) {
	resetFaultWithdrawsHeld.Check(t, "Workflow.Faults.ResetWithdrawsHeld.control_episodeZero")
}

func TestLean_Faults_ResetWithdrawsHeld_control_episodeZero_here(t *testing.T) {
	resetFaultWithdrawsHeld.Check(t, "Workflow.Faults.ResetWithdrawsHeld.control_episodeZero_here")
}

func TestLean_Faults_ResetWithdrawsHeld_fires_priorGeneration(t *testing.T) {
	resetFaultWithdrawsHeld.Check(t, "Workflow.Faults.ResetWithdrawsHeld.fires_priorGeneration")
}

func TestLean_Faults_ResetWithdrawsHeld_refutes_priorGeneration(t *testing.T) {
	resetFaultWithdrawsHeld.Check(t, "Workflow.Faults.ResetWithdrawsHeld.refutes_priorGeneration")
}

func TestLean_Faults_ResetWithdrawsHeld_control_priorGeneration(t *testing.T) {
	resetFaultWithdrawsHeld.Check(t, "Workflow.Faults.ResetWithdrawsHeld.control_priorGeneration")
}

func TestLean_Faults_ResetWithdrawsHeld_control_priorGeneration_here(t *testing.T) {
	resetFaultWithdrawsHeld.Check(t, "Workflow.Faults.ResetWithdrawsHeld.control_priorGeneration_here")
}

func TestLean_Faults_ResetWithdrawsHeld_fires_offRerun(t *testing.T) {
	resetFaultWithdrawsHeld.Check(t, "Workflow.Faults.ResetWithdrawsHeld.fires_offRerun")
}

func TestLean_Faults_ResetWithdrawsHeld_refutes_offRerun(t *testing.T) {
	resetFaultWithdrawsHeld.Check(t, "Workflow.Faults.ResetWithdrawsHeld.refutes_offRerun")
}

func TestLean_Faults_ResetWithdrawsHeld_control_offRerun(t *testing.T) {
	resetFaultWithdrawsHeld.Check(t, "Workflow.Faults.ResetWithdrawsHeld.control_offRerun")
}

func TestLean_Faults_ResetWithdrawsHeld_control_offRerun_here(t *testing.T) {
	resetFaultWithdrawsHeld.Check(t, "Workflow.Faults.ResetWithdrawsHeld.control_offRerun_here")
}

var roundFaultMergedReturns = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RoundMergedReturns",
	"Workflow.Faults.RoundMergedReturns.fires",
	"Workflow.Faults.RoundMergedReturns.refutes",
	"Workflow.Faults.RoundMergedReturns.control",
	"Workflow.Faults.RoundMergedReturns.control_here")

func TestLean_Faults_RoundMergedReturns_fires(t *testing.T) {
	roundFaultMergedReturns.Check(t, "Workflow.Faults.RoundMergedReturns.fires")
}

func TestLean_Faults_RoundMergedReturns_refutes(t *testing.T) {
	roundFaultMergedReturns.Check(t, "Workflow.Faults.RoundMergedReturns.refutes")
}

func TestLean_Faults_RoundMergedReturns_control(t *testing.T) {
	roundFaultMergedReturns.Check(t, "Workflow.Faults.RoundMergedReturns.control")
}

func TestLean_Faults_RoundMergedReturns_control_here(t *testing.T) {
	roundFaultMergedReturns.Check(t, "Workflow.Faults.RoundMergedReturns.control_here")
}

var mergeKept = leanlink.NewTheorems("../../lean", "Cores.Workflow.MergeKept",
	"Workflow.MergeKept.FreeOf.fields",
	"Workflow.MergeKept.freeOf_default",
	"Workflow.MergeKept.NoReruns.getD",
	"Workflow.MergeKept.NoReruns.set",
	"Workflow.MergeKept.free_holdsStart",
	"Workflow.MergeKept.free_waitAgent",
	"Workflow.MergeKept.free_takeMerge",
	"Workflow.MergeKept.free_enterReady",
	"Workflow.MergeKept.free_enter",
	"Workflow.MergeKept.NoReruns.setAt",
	"Workflow.MergeKept.free_waitAttestation",
	"Workflow.MergeKept.free_returnInputStep",
	"Workflow.MergeKept.free_returnAttested",
	"Workflow.MergeKept.free_returnWork",
	"Workflow.MergeKept.noReruns_clear",
	"Workflow.MergeKept.standing_reruns",
	"Workflow.MergeKept.settleRound_keeps_merge",
	"Workflow.MergeKept.enterReady_tasks_rerun",
	"Workflow.MergeKept.enterReady_keeps_merge",
	"Workflow.MergeKept.returnWork_cleared",
	"Workflow.MergeKept.rejoinAttester_keeps_merge")

func TestLean_MergeKept_FreeOf_fields(t *testing.T) {
	mergeKept.Check(t, "Workflow.MergeKept.FreeOf.fields")
}

func TestLean_MergeKept_freeOf_default(t *testing.T) {
	mergeKept.Check(t, "Workflow.MergeKept.freeOf_default")
}

func TestLean_MergeKept_NoReruns_getD(t *testing.T) {
	mergeKept.Check(t, "Workflow.MergeKept.NoReruns.getD")
}

func TestLean_MergeKept_NoReruns_set(t *testing.T) {
	mergeKept.Check(t, "Workflow.MergeKept.NoReruns.set")
}

func TestLean_MergeKept_free_holdsStart(t *testing.T) {
	mergeKept.Check(t, "Workflow.MergeKept.free_holdsStart")
}

func TestLean_MergeKept_free_waitAgent(t *testing.T) {
	mergeKept.Check(t, "Workflow.MergeKept.free_waitAgent")
}

func TestLean_MergeKept_free_takeMerge(t *testing.T) {
	mergeKept.Check(t, "Workflow.MergeKept.free_takeMerge")
}

func TestLean_MergeKept_free_enterReady(t *testing.T) {
	mergeKept.Check(t, "Workflow.MergeKept.free_enterReady")
}

func TestLean_MergeKept_free_enter(t *testing.T) {
	mergeKept.Check(t, "Workflow.MergeKept.free_enter")
}

func TestLean_MergeKept_NoReruns_setAt(t *testing.T) {
	mergeKept.Check(t, "Workflow.MergeKept.NoReruns.setAt")
}

func TestLean_MergeKept_free_waitAttestation(t *testing.T) {
	mergeKept.Check(t, "Workflow.MergeKept.free_waitAttestation")
}

func TestLean_MergeKept_free_returnInputStep(t *testing.T) {
	mergeKept.Check(t, "Workflow.MergeKept.free_returnInputStep")
}

func TestLean_MergeKept_free_returnAttested(t *testing.T) {
	mergeKept.Check(t, "Workflow.MergeKept.free_returnAttested")
}

func TestLean_MergeKept_free_returnWork(t *testing.T) {
	mergeKept.Check(t, "Workflow.MergeKept.free_returnWork")
}

func TestLean_MergeKept_noReruns_clear(t *testing.T) {
	mergeKept.Check(t, "Workflow.MergeKept.noReruns_clear")
}

func TestLean_MergeKept_standing_reruns(t *testing.T) {
	mergeKept.Check(t, "Workflow.MergeKept.standing_reruns")
}

func TestLean_MergeKept_settleRound_keeps_merge(t *testing.T) {
	mergeKept.Check(t, "Workflow.MergeKept.settleRound_keeps_merge")
}

func TestLean_MergeKept_enterReady_tasks_rerun(t *testing.T) {
	mergeKept.Check(t, "Workflow.MergeKept.enterReady_tasks_rerun")
}

func TestLean_MergeKept_enterReady_keeps_merge(t *testing.T) {
	mergeKept.Check(t, "Workflow.MergeKept.enterReady_keeps_merge")
}

func TestLean_MergeKept_returnWork_cleared(t *testing.T) {
	mergeKept.Check(t, "Workflow.MergeKept.returnWork_cleared")
}

func TestLean_MergeKept_rejoinAttester_keeps_merge(t *testing.T) {
	mergeKept.Check(t, "Workflow.MergeKept.rejoinAttester_keeps_merge")
}

var roundFaultRerunsDropped = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RoundRerunsDropped",
	"Workflow.Faults.RoundRerunsDropped.fires",
	"Workflow.Faults.RoundRerunsDropped.refutes",
	"Workflow.Faults.RoundRerunsDropped.control",
	"Workflow.Faults.RoundRerunsDropped.control_here")

func TestLean_Faults_RoundRerunsDropped_fires(t *testing.T) {
	roundFaultRerunsDropped.Check(t, "Workflow.Faults.RoundRerunsDropped.fires")
}

func TestLean_Faults_RoundRerunsDropped_refutes(t *testing.T) {
	roundFaultRerunsDropped.Check(t, "Workflow.Faults.RoundRerunsDropped.refutes")
}

func TestLean_Faults_RoundRerunsDropped_control(t *testing.T) {
	roundFaultRerunsDropped.Check(t, "Workflow.Faults.RoundRerunsDropped.control")
}

func TestLean_Faults_RoundRerunsDropped_control_here(t *testing.T) {
	roundFaultRerunsDropped.Check(t, "Workflow.Faults.RoundRerunsDropped.control_here")
}

var roundFaultTakeThrough = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RoundTakeThrough",
	"Workflow.Faults.RoundTakeThrough.fires",
	"Workflow.Faults.RoundTakeThrough.refutes",
	"Workflow.Faults.RoundTakeThrough.control",
	"Workflow.Faults.RoundTakeThrough.control_here",
	"Workflow.Faults.RoundTakeThrough.takes_once_passed",
	"Workflow.Faults.RoundTakeThrough.main_rerun_review_tells")

func TestLean_Faults_RoundTakeThrough_fires(t *testing.T) {
	roundFaultTakeThrough.Check(t, "Workflow.Faults.RoundTakeThrough.fires")
}

func TestLean_Faults_RoundTakeThrough_refutes(t *testing.T) {
	roundFaultTakeThrough.Check(t, "Workflow.Faults.RoundTakeThrough.refutes")
}

func TestLean_Faults_RoundTakeThrough_control(t *testing.T) {
	roundFaultTakeThrough.Check(t, "Workflow.Faults.RoundTakeThrough.control")
}

func TestLean_Faults_RoundTakeThrough_control_here(t *testing.T) {
	roundFaultTakeThrough.Check(t, "Workflow.Faults.RoundTakeThrough.control_here")
}

func TestLean_Faults_RoundTakeThrough_takes_once_passed(t *testing.T) {
	roundFaultTakeThrough.Check(t, "Workflow.Faults.RoundTakeThrough.takes_once_passed")
}

func TestLean_Faults_RoundTakeThrough_main_rerun_review_tells(t *testing.T) {
	roundFaultTakeThrough.Check(t, "Workflow.Faults.RoundTakeThrough.main_rerun_review_tells")
}

var roundFaultRejoinKeeps = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RoundRejoinKeeps",
	"Workflow.Faults.RoundRejoinKeeps.fires",
	"Workflow.Faults.RoundRejoinKeeps.refutes",
	"Workflow.Faults.RoundRejoinKeeps.control",
	"Workflow.Faults.RoundRejoinKeeps.control_here")

func TestLean_Faults_RoundRejoinKeeps_fires(t *testing.T) {
	roundFaultRejoinKeeps.Check(t, "Workflow.Faults.RoundRejoinKeeps.fires")
}

func TestLean_Faults_RoundRejoinKeeps_refutes(t *testing.T) {
	roundFaultRejoinKeeps.Check(t, "Workflow.Faults.RoundRejoinKeeps.refutes")
}

func TestLean_Faults_RoundRejoinKeeps_control(t *testing.T) {
	roundFaultRejoinKeeps.Check(t, "Workflow.Faults.RoundRejoinKeeps.control")
}

func TestLean_Faults_RoundRejoinKeeps_control_here(t *testing.T) {
	roundFaultRejoinKeeps.Check(t, "Workflow.Faults.RoundRejoinKeeps.control_here")
}

var roundFaultInputKeeps = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RoundInputKeeps",
	"Workflow.Faults.RoundInputKeeps.fires",
	"Workflow.Faults.RoundInputKeeps.refutes",
	"Workflow.Faults.RoundInputKeeps.returnInput_clears",
	"Workflow.Faults.RoundInputKeeps.control",
	"Workflow.Faults.RoundInputKeeps.control_here")

func TestLean_Faults_RoundInputKeeps_fires(t *testing.T) {
	roundFaultInputKeeps.Check(t, "Workflow.Faults.RoundInputKeeps.fires")
}

func TestLean_Faults_RoundInputKeeps_refutes(t *testing.T) {
	roundFaultInputKeeps.Check(t, "Workflow.Faults.RoundInputKeeps.refutes")
}

func TestLean_Faults_RoundInputKeeps_returnInput_clears(t *testing.T) {
	roundFaultInputKeeps.Check(t, "Workflow.Faults.RoundInputKeeps.returnInput_clears")
}

func TestLean_Faults_RoundInputKeeps_control(t *testing.T) {
	roundFaultInputKeeps.Check(t, "Workflow.Faults.RoundInputKeeps.control")
}

func TestLean_Faults_RoundInputKeeps_control_here(t *testing.T) {
	roundFaultInputKeeps.Check(t, "Workflow.Faults.RoundInputKeeps.control_here")
}

var roundFaultSettleSkips = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RoundSettleSkips",
	"Workflow.Faults.RoundSettleSkips.fires",
	"Workflow.Faults.RoundSettleSkips.refutes",
	"Workflow.Faults.RoundSettleSkips.rejoin_keeps",
	"Workflow.Faults.RoundSettleSkips.settleStep_keeps_merge",
	"Workflow.Faults.RoundSettleSkips.control",
	"Workflow.Faults.RoundSettleSkips.control_here")

func TestLean_Faults_RoundSettleSkips_fires(t *testing.T) {
	roundFaultSettleSkips.Check(t, "Workflow.Faults.RoundSettleSkips.fires")
}

func TestLean_Faults_RoundSettleSkips_refutes(t *testing.T) {
	roundFaultSettleSkips.Check(t, "Workflow.Faults.RoundSettleSkips.refutes")
}

func TestLean_Faults_RoundSettleSkips_rejoin_keeps(t *testing.T) {
	roundFaultSettleSkips.Check(t, "Workflow.Faults.RoundSettleSkips.rejoin_keeps")
}

func TestLean_Faults_RoundSettleSkips_settleStep_keeps_merge(t *testing.T) {
	roundFaultSettleSkips.Check(t, "Workflow.Faults.RoundSettleSkips.settleStep_keeps_merge")
}

func TestLean_Faults_RoundSettleSkips_control(t *testing.T) {
	roundFaultSettleSkips.Check(t, "Workflow.Faults.RoundSettleSkips.control")
}

func TestLean_Faults_RoundSettleSkips_control_here(t *testing.T) {
	roundFaultSettleSkips.Check(t, "Workflow.Faults.RoundSettleSkips.control_here")
}

var mergeProgress = leanlink.NewTheorems("../../lean", "Cores.Workflow.MergeProgress",
	"Workflow.MergeProgress.mem_of_ext",
	"Workflow.MergeProgress.owe_mem",
	"Workflow.MergeProgress.enterReady_starts",
	"Workflow.MergeProgress.waitAgent_starts",
	"Workflow.MergeProgress.rerunStart_starts",
	"Workflow.MergeProgress.oweRerun_starts")

func TestLean_MergeProgress_mem_of_ext(t *testing.T) {
	mergeProgress.Check(t, "Workflow.MergeProgress.mem_of_ext")
}

func TestLean_MergeProgress_owe_mem(t *testing.T) {
	mergeProgress.Check(t, "Workflow.MergeProgress.owe_mem")
}

func TestLean_MergeProgress_enterReady_starts(t *testing.T) {
	mergeProgress.Check(t, "Workflow.MergeProgress.enterReady_starts")
}

func TestLean_MergeProgress_waitAgent_starts(t *testing.T) {
	mergeProgress.Check(t, "Workflow.MergeProgress.waitAgent_starts")
}

func TestLean_MergeProgress_rerunStart_starts(t *testing.T) {
	mergeProgress.Check(t, "Workflow.MergeProgress.rerunStart_starts")
}

func TestLean_MergeProgress_oweRerun_starts(t *testing.T) {
	mergeProgress.Check(t, "Workflow.MergeProgress.oweRerun_starts")
}

var stepKeepsMerge = leanlink.NewTheorems("../../lean", "Cores.Workflow.StepKeepsMerge",
	"Workflow.step_keeps_merge",
	"Workflow.MergeStep.AtMerge.standing",
	"Workflow.MergeStep.Stays.whole",
	"Workflow.MergeStep.Stays.enterReady",
	"Workflow.MergeStep.Stays.takeMerge",
	"Workflow.MergeStep.Stays.rerunPassed",
	"Workflow.MergeStep.passAttested_free",
	"Workflow.MergeStep.Stays.moveOn",
	"Workflow.MergeStep.Stays.returnWork",
	"Workflow.MergeStep.Stays.returnLacking",
	"Workflow.MergeStep.loop_move",
	"Workflow.MergeStep.Stays.settleAttestations",
	"Workflow.MergeStep.free_round",
	"Workflow.MergeStep.Stays.settleRound",
	"Workflow.MergeStep.Stays.resetApproval",
	"Workflow.MergeStep.Stays.reviewOn",
	"Workflow.MergeStep.free_taken",
	"Workflow.MergeStep.Stays.afterTaken",
	"Workflow.MergeStep.reachAt_afterTaken",
	"Workflow.MergeStep.stays_report",
	"Workflow.MergeStep.stays_roundEvent",
	"Workflow.MergeStep.stays_step")

func TestLean_step_keeps_merge(t *testing.T) {
	stepKeepsMerge.Check(t, "Workflow.step_keeps_merge")
}

func TestLean_MergeStep_AtMerge_standing(t *testing.T) {
	stepKeepsMerge.Check(t, "Workflow.MergeStep.AtMerge.standing")
}

func TestLean_MergeStep_Stays_whole(t *testing.T) {
	stepKeepsMerge.Check(t, "Workflow.MergeStep.Stays.whole")
}

func TestLean_MergeStep_Stays_enterReady(t *testing.T) {
	stepKeepsMerge.Check(t, "Workflow.MergeStep.Stays.enterReady")
}

func TestLean_MergeStep_Stays_takeMerge(t *testing.T) {
	stepKeepsMerge.Check(t, "Workflow.MergeStep.Stays.takeMerge")
}

func TestLean_MergeStep_Stays_rerunPassed(t *testing.T) {
	stepKeepsMerge.Check(t, "Workflow.MergeStep.Stays.rerunPassed")
}

func TestLean_MergeStep_passAttested_free(t *testing.T) {
	stepKeepsMerge.Check(t, "Workflow.MergeStep.passAttested_free")
}

func TestLean_MergeStep_Stays_moveOn(t *testing.T) {
	stepKeepsMerge.Check(t, "Workflow.MergeStep.Stays.moveOn")
}

func TestLean_MergeStep_Stays_returnWork(t *testing.T) {
	stepKeepsMerge.Check(t, "Workflow.MergeStep.Stays.returnWork")
}

func TestLean_MergeStep_Stays_returnLacking(t *testing.T) {
	stepKeepsMerge.Check(t, "Workflow.MergeStep.Stays.returnLacking")
}

func TestLean_MergeStep_loop_move(t *testing.T) {
	stepKeepsMerge.Check(t, "Workflow.MergeStep.loop_move")
}

func TestLean_MergeStep_Stays_settleAttestations(t *testing.T) {
	stepKeepsMerge.Check(t, "Workflow.MergeStep.Stays.settleAttestations")
}

func TestLean_MergeStep_free_round(t *testing.T) {
	stepKeepsMerge.Check(t, "Workflow.MergeStep.free_round")
}

func TestLean_MergeStep_Stays_settleRound(t *testing.T) {
	stepKeepsMerge.Check(t, "Workflow.MergeStep.Stays.settleRound")
}

func TestLean_MergeStep_Stays_resetApproval(t *testing.T) {
	stepKeepsMerge.Check(t, "Workflow.MergeStep.Stays.resetApproval")
}

func TestLean_MergeStep_Stays_reviewOn(t *testing.T) {
	stepKeepsMerge.Check(t, "Workflow.MergeStep.Stays.reviewOn")
}

func TestLean_MergeStep_free_taken(t *testing.T) {
	stepKeepsMerge.Check(t, "Workflow.MergeStep.free_taken")
}

func TestLean_MergeStep_Stays_afterTaken(t *testing.T) {
	stepKeepsMerge.Check(t, "Workflow.MergeStep.Stays.afterTaken")
}

func TestLean_MergeStep_reachAt_afterTaken(t *testing.T) {
	stepKeepsMerge.Check(t, "Workflow.MergeStep.reachAt_afterTaken")
}

func TestLean_MergeStep_stays_report(t *testing.T) {
	stepKeepsMerge.Check(t, "Workflow.MergeStep.stays_report")
}

func TestLean_MergeStep_stays_roundEvent(t *testing.T) {
	stepKeepsMerge.Check(t, "Workflow.MergeStep.stays_roundEvent")
}

func TestLean_MergeStep_stays_step(t *testing.T) {
	stepKeepsMerge.Check(t, "Workflow.MergeStep.stays_step")
}

var stepFaultLeavesMerge = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.StepLeavesMerge",
	"Workflow.Faults.StepLeavesMerge.fires",
	"Workflow.Faults.StepLeavesMerge.refutes",
	"Workflow.Faults.StepLeavesMerge.control",
	"Workflow.Faults.StepLeavesMerge.control_here")

func TestLean_Faults_StepLeavesMerge_fires(t *testing.T) {
	stepFaultLeavesMerge.Check(t, "Workflow.Faults.StepLeavesMerge.fires")
}

func TestLean_Faults_StepLeavesMerge_refutes(t *testing.T) {
	stepFaultLeavesMerge.Check(t, "Workflow.Faults.StepLeavesMerge.refutes")
}

func TestLean_Faults_StepLeavesMerge_control(t *testing.T) {
	stepFaultLeavesMerge.Check(t, "Workflow.Faults.StepLeavesMerge.control")
}

func TestLean_Faults_StepLeavesMerge_control_here(t *testing.T) {
	stepFaultLeavesMerge.Check(t, "Workflow.Faults.StepLeavesMerge.control_here")
}

var staleGate = leanlink.NewTheorems("../../lean", "Cores.Workflow.StaleGate",
	"Workflow.StaleGate.placesFrom_all_cons",
	"Workflow.StaleGate.ofNat_succ_eq",
	"Workflow.StaleGate.ofNat_mem_places",
	"Workflow.StaleGate.mem_places_of_stepAt",
	"Workflow.StaleGate.stepAt_ok",
	"Workflow.StaleGate.resetApproval_reruns",
	"Workflow.StaleGate.mem_joinReruns",
	"Workflow.StaleGate.stale_eq_gate",
	"Workflow.StaleGate.gate_places_rerun",
	"Workflow.StaleGate.reruns_gated",
	"Workflow.StaleGate.resetApproval_reruns_reviewer",
	"Workflow.StaleGate.g4_attesting",
	"Workflow.StaleGate.g4_reviewer_early",
	"Workflow.StaleGate.g4_reviewer_other_type",
	"Workflow.StaleGate.g4_no_inputs",
	"Workflow.StaleGate.g4_unattested")

func TestLean_StaleGate_placesFrom_all_cons(t *testing.T) {
	staleGate.Check(t, "Workflow.StaleGate.placesFrom_all_cons")
}

func TestLean_StaleGate_ofNat_succ_eq(t *testing.T) {
	staleGate.Check(t, "Workflow.StaleGate.ofNat_succ_eq")
}

func TestLean_StaleGate_ofNat_mem_places(t *testing.T) {
	staleGate.Check(t, "Workflow.StaleGate.ofNat_mem_places")
}

func TestLean_StaleGate_mem_places_of_stepAt(t *testing.T) {
	staleGate.Check(t, "Workflow.StaleGate.mem_places_of_stepAt")
}

func TestLean_StaleGate_stepAt_ok(t *testing.T) {
	staleGate.Check(t, "Workflow.StaleGate.stepAt_ok")
}

func TestLean_StaleGate_resetApproval_reruns(t *testing.T) {
	staleGate.Check(t, "Workflow.StaleGate.resetApproval_reruns")
}

func TestLean_StaleGate_mem_joinReruns(t *testing.T) {
	staleGate.Check(t, "Workflow.StaleGate.mem_joinReruns")
}

func TestLean_StaleGate_stale_eq_gate(t *testing.T) {
	staleGate.Check(t, "Workflow.StaleGate.stale_eq_gate")
}

func TestLean_StaleGate_gate_places_rerun(t *testing.T) {
	staleGate.Check(t, "Workflow.StaleGate.gate_places_rerun")
}

func TestLean_StaleGate_reruns_gated(t *testing.T) {
	staleGate.Check(t, "Workflow.StaleGate.reruns_gated")
}

func TestLean_StaleGate_resetApproval_reruns_reviewer(t *testing.T) {
	staleGate.Check(t, "Workflow.StaleGate.resetApproval_reruns_reviewer")
}

func TestLean_StaleGate_g4_attesting(t *testing.T) {
	staleGate.Check(t, "Workflow.StaleGate.g4_attesting")
}

func TestLean_StaleGate_g4_reviewer_early(t *testing.T) {
	staleGate.Check(t, "Workflow.StaleGate.g4_reviewer_early")
}

func TestLean_StaleGate_g4_reviewer_other_type(t *testing.T) {
	staleGate.Check(t, "Workflow.StaleGate.g4_reviewer_other_type")
}

func TestLean_StaleGate_g4_no_inputs(t *testing.T) {
	staleGate.Check(t, "Workflow.StaleGate.g4_no_inputs")
}

func TestLean_StaleGate_g4_unattested(t *testing.T) {
	staleGate.Check(t, "Workflow.StaleGate.g4_unattested")
}

var staleFaultNarrowed = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.StaleNarrowed",
	"Workflow.Faults.StaleNarrowed.fires",
	"Workflow.Faults.StaleNarrowed.refutes",
	"Workflow.Faults.StaleNarrowed.stalls",
	"Workflow.Faults.StaleNarrowed.control",
	"Workflow.Faults.StaleNarrowed.control_here")

func TestLean_Faults_StaleNarrowed_fires(t *testing.T) {
	staleFaultNarrowed.Check(t, "Workflow.Faults.StaleNarrowed.fires")
}

func TestLean_Faults_StaleNarrowed_refutes(t *testing.T) {
	staleFaultNarrowed.Check(t, "Workflow.Faults.StaleNarrowed.refutes")
}

func TestLean_Faults_StaleNarrowed_stalls(t *testing.T) {
	staleFaultNarrowed.Check(t, "Workflow.Faults.StaleNarrowed.stalls")
}

func TestLean_Faults_StaleNarrowed_control(t *testing.T) {
	staleFaultNarrowed.Check(t, "Workflow.Faults.StaleNarrowed.control")
}

func TestLean_Faults_StaleNarrowed_control_here(t *testing.T) {
	staleFaultNarrowed.Check(t, "Workflow.Faults.StaleNarrowed.control_here")
}

var staleFaultBroad = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.StaleBroad",
	"Workflow.Faults.StaleBroad.fires",
	"Workflow.Faults.StaleBroad.refutes",
	"Workflow.Faults.StaleBroad.control",
	"Workflow.Faults.StaleBroad.control_here")

func TestLean_Faults_StaleBroad_fires(t *testing.T) {
	staleFaultBroad.Check(t, "Workflow.Faults.StaleBroad.fires")
}

func TestLean_Faults_StaleBroad_refutes(t *testing.T) {
	staleFaultBroad.Check(t, "Workflow.Faults.StaleBroad.refutes")
}

func TestLean_Faults_StaleBroad_control(t *testing.T) {
	staleFaultBroad.Check(t, "Workflow.Faults.StaleBroad.control")
}

func TestLean_Faults_StaleBroad_control_here(t *testing.T) {
	staleFaultBroad.Check(t, "Workflow.Faults.StaleBroad.control_here")
}

var staleFaultReviewerDropped = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.StaleReviewerDropped",
	"Workflow.Faults.StaleReviewerDropped.fires",
	"Workflow.Faults.StaleReviewerDropped.refutes",
	"Workflow.Faults.StaleReviewerDropped.control",
	"Workflow.Faults.StaleReviewerDropped.control_here")

func TestLean_Faults_StaleReviewerDropped_fires(t *testing.T) {
	staleFaultReviewerDropped.Check(t, "Workflow.Faults.StaleReviewerDropped.fires")
}

func TestLean_Faults_StaleReviewerDropped_refutes(t *testing.T) {
	staleFaultReviewerDropped.Check(t, "Workflow.Faults.StaleReviewerDropped.refutes")
}

func TestLean_Faults_StaleReviewerDropped_control(t *testing.T) {
	staleFaultReviewerDropped.Check(t, "Workflow.Faults.StaleReviewerDropped.control")
}

func TestLean_Faults_StaleReviewerDropped_control_here(t *testing.T) {
	staleFaultReviewerDropped.Check(t, "Workflow.Faults.StaleReviewerDropped.control_here")
}

func TestLean_Faults_RoundMergeUnapproved_merge_may_old_false(t *testing.T) {
	roundFaultMergeUnapproved.Check(t, "Workflow.Faults.RoundMergeUnapproved.merge_may_old_false")
}

func TestLean_Faults_RoundMergeUnapproved_tellMerger_told_old_false(t *testing.T) {
	roundFaultMergeUnapproved.Check(t, "Workflow.Faults.RoundMergeUnapproved.tellMerger_told_old_false")
}

func TestLean_Faults_RoundMergeUnapproved_change_keeps_old_false(t *testing.T) {
	roundFaultMergeUnapproved.Check(t, "Workflow.Faults.RoundMergeUnapproved.change_keeps_old_false")
}

func TestLean_Faults_RoundMergeUnapproved_changeOn_own_old_false(t *testing.T) {
	roundFaultMergeUnapproved.Check(t, "Workflow.Faults.RoundMergeUnapproved.changeOn_own_old_false")
}
