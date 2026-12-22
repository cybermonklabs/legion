//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

var mrFaultsReviewReturnExactRefused = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReviewReturnExactRefused",
	"Workflow.Faults.ReviewReturnExactRefused.childrenInstead_meets_r3",
	"Workflow.Faults.ReviewReturnExactRefused.childrenInstead_refused",
	"Workflow.Faults.ReviewReturnExactRefused.copy_heads",
	"Workflow.Faults.ReviewReturnExactRefused.heldOwe_of_ne",
	"Workflow.Faults.ReviewReturnExactRefused.isStart_held",
	"Workflow.Faults.ReviewReturnExactRefused.meets_r3_of",
	"Workflow.Faults.ReviewReturnExactRefused.opensRight_cons",
	"Workflow.Faults.ReviewReturnExactRefused.opensRight_prepend",
	"Workflow.Faults.ReviewReturnExactRefused.ready_head",
	"Workflow.Faults.ReviewReturnExactRefused.strayMoot_meets_r3",
	"Workflow.Faults.ReviewReturnExactRefused.strayMoot_refused",
	"Workflow.Faults.ReviewReturnExactRefused.strayMoots_kind",
	"Workflow.Faults.ReviewReturnExactRefused.wrong_held")

func TestLean_Faults_ReviewReturnExactRefused_childrenInstead_meets_r3(t *testing.T) {
	mrFaultsReviewReturnExactRefused.Check(t, "Workflow.Faults.ReviewReturnExactRefused.childrenInstead_meets_r3")
}

func TestLean_Faults_ReviewReturnExactRefused_childrenInstead_refused(t *testing.T) {
	mrFaultsReviewReturnExactRefused.Check(t, "Workflow.Faults.ReviewReturnExactRefused.childrenInstead_refused")
}

func TestLean_Faults_ReviewReturnExactRefused_copy_heads(t *testing.T) {
	mrFaultsReviewReturnExactRefused.Check(t, "Workflow.Faults.ReviewReturnExactRefused.copy_heads")
}

func TestLean_Faults_ReviewReturnExactRefused_heldOwe_of_ne(t *testing.T) {
	mrFaultsReviewReturnExactRefused.Check(t, "Workflow.Faults.ReviewReturnExactRefused.heldOwe_of_ne")
}

func TestLean_Faults_ReviewReturnExactRefused_isStart_held(t *testing.T) {
	mrFaultsReviewReturnExactRefused.Check(t, "Workflow.Faults.ReviewReturnExactRefused.isStart_held")
}

func TestLean_Faults_ReviewReturnExactRefused_meets_r3_of(t *testing.T) {
	mrFaultsReviewReturnExactRefused.Check(t, "Workflow.Faults.ReviewReturnExactRefused.meets_r3_of")
}

func TestLean_Faults_ReviewReturnExactRefused_opensRight_cons(t *testing.T) {
	mrFaultsReviewReturnExactRefused.Check(t, "Workflow.Faults.ReviewReturnExactRefused.opensRight_cons")
}

func TestLean_Faults_ReviewReturnExactRefused_opensRight_prepend(t *testing.T) {
	mrFaultsReviewReturnExactRefused.Check(t, "Workflow.Faults.ReviewReturnExactRefused.opensRight_prepend")
}

func TestLean_Faults_ReviewReturnExactRefused_ready_head(t *testing.T) {
	mrFaultsReviewReturnExactRefused.Check(t, "Workflow.Faults.ReviewReturnExactRefused.ready_head")
}

func TestLean_Faults_ReviewReturnExactRefused_strayMoot_meets_r3(t *testing.T) {
	mrFaultsReviewReturnExactRefused.Check(t, "Workflow.Faults.ReviewReturnExactRefused.strayMoot_meets_r3")
}

func TestLean_Faults_ReviewReturnExactRefused_strayMoot_refused(t *testing.T) {
	mrFaultsReviewReturnExactRefused.Check(t, "Workflow.Faults.ReviewReturnExactRefused.strayMoot_refused")
}

func TestLean_Faults_ReviewReturnExactRefused_strayMoots_kind(t *testing.T) {
	mrFaultsReviewReturnExactRefused.Check(t, "Workflow.Faults.ReviewReturnExactRefused.strayMoots_kind")
}

func TestLean_Faults_ReviewReturnExactRefused_wrong_held(t *testing.T) {
	mrFaultsReviewReturnExactRefused.Check(t, "Workflow.Faults.ReviewReturnExactRefused.wrong_held")
}

var mrFaultsReviewReturnRefused = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReviewReturnRefused",
	"Workflow.Faults.ReviewReturnRefused.duplicate_starts_refused",
	"Workflow.Faults.ReviewReturnRefused.wrong_starts_refused")

func TestLean_Faults_ReviewReturnRefused_duplicate_starts_refused(t *testing.T) {
	mrFaultsReviewReturnRefused.Check(t, "Workflow.Faults.ReviewReturnRefused.duplicate_starts_refused")
}

func TestLean_Faults_ReviewReturnRefused_wrong_starts_refused(t *testing.T) {
	mrFaultsReviewReturnRefused.Check(t, "Workflow.Faults.ReviewReturnRefused.wrong_starts_refused")
}

var mrFaultsReviewReturnRefused2 = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReviewReturnRefused2",
	"Workflow.Faults.ReviewReturnRefused2.getElem?_getD",
	"Workflow.Faults.ReviewReturnRefused2.poisoned_refused",
)

func TestLean_Faults_ReviewReturnRefused2_getElem_q_getD(t *testing.T) {
	mrFaultsReviewReturnRefused2.Check(t, "Workflow.Faults.ReviewReturnRefused2.getElem?_getD")
}

func TestLean_Faults_ReviewReturnRefused2_poisoned_refused(t *testing.T) {
	mrFaultsReviewReturnRefused2.Check(t, "Workflow.Faults.ReviewReturnRefused2.poisoned_refused")
}

var mrFaultsReviewReturnSol = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReviewReturnSol",
	"Workflow.Faults.ReviewReturnSol.duplicate_last",
	"Workflow.Faults.ReviewReturnSol.duplicate_starts_satisfy_return_rule",
	"Workflow.Faults.ReviewReturnSol.two_return_starts",
	"Workflow.Faults.ReviewReturnSol.wrong_ends",
	"Workflow.Faults.ReviewReturnSol.wrong_starts_satisfy_return_rule", "Workflow.Faults.ReviewReturnSol.wrong_count", "Workflow.Faults.ReviewReturnSol.wrong_start_payloads", "Workflow.Faults.ReviewReturnSol.duplicate_count", "Workflow.Faults.ReviewReturnSol.duplicate_keeps")

func TestLean_Faults_ReviewReturnSol_duplicate_last(t *testing.T) {
	mrFaultsReviewReturnSol.Check(t, "Workflow.Faults.ReviewReturnSol.duplicate_last")
}

func TestLean_Faults_ReviewReturnSol_duplicate_starts_satisfy_return_rule(t *testing.T) {
	mrFaultsReviewReturnSol.Check(t, "Workflow.Faults.ReviewReturnSol.duplicate_starts_satisfy_return_rule")
}

func TestLean_Faults_ReviewReturnSol_two_return_starts(t *testing.T) {
	mrFaultsReviewReturnSol.Check(t, "Workflow.Faults.ReviewReturnSol.two_return_starts")
}

func TestLean_Faults_ReviewReturnSol_wrong_ends(t *testing.T) {
	mrFaultsReviewReturnSol.Check(t, "Workflow.Faults.ReviewReturnSol.wrong_ends")
}

func TestLean_Faults_ReviewReturnSol_wrong_starts_satisfy_return_rule(t *testing.T) {
	mrFaultsReviewReturnSol.Check(t, "Workflow.Faults.ReviewReturnSol.wrong_starts_satisfy_return_rule")
}

func TestLean_Faults_ReviewReturnSol_wrong_count(t *testing.T) {
	mrFaultsReviewReturnSol.Check(t, "Workflow.Faults.ReviewReturnSol.wrong_count")
}

func TestLean_Faults_ReviewReturnSol_wrong_start_payloads(t *testing.T) {
	mrFaultsReviewReturnSol.Check(t, "Workflow.Faults.ReviewReturnSol.wrong_start_payloads")
}

func TestLean_Faults_ReviewReturnSol_duplicate_count(t *testing.T) {
	mrFaultsReviewReturnSol.Check(t, "Workflow.Faults.ReviewReturnSol.duplicate_count")
}

func TestLean_Faults_ReviewReturnSol_duplicate_keeps(t *testing.T) {
	mrFaultsReviewReturnSol.Check(t, "Workflow.Faults.ReviewReturnSol.duplicate_keeps")
}

var mrFaultsReviewModelSol = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReviewModelSol",
	"Workflow.Faults.ReviewModelSol.copy_returns",
	"Workflow.Faults.ReviewModelSol.endOnly_refused",
	"Workflow.Faults.ReviewModelSol.noOp_refused",
	"Workflow.Faults.ReviewModelSol.ignoreNonFix_refused")

func TestLean_Faults_ReviewModelSol_copy_returns(t *testing.T) {
	mrFaultsReviewModelSol.Check(t, "Workflow.Faults.ReviewModelSol.copy_returns")
}

func TestLean_Faults_ReviewModelSol_endOnly_refused(t *testing.T) {
	mrFaultsReviewModelSol.Check(t, "Workflow.Faults.ReviewModelSol.endOnly_refused")
}

func TestLean_Faults_ReviewModelSol_noOp_refused(t *testing.T) {
	mrFaultsReviewModelSol.Check(t, "Workflow.Faults.ReviewModelSol.noOp_refused")
}

func TestLean_Faults_ReviewModelSol_ignoreNonFix_refused(t *testing.T) {
	mrFaultsReviewModelSol.Check(t, "Workflow.Faults.ReviewModelSol.ignoreNonFix_refused")
}

var mrFaultsReviewReturnWholeSol = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReviewReturnWholeSol",
	"Workflow.Faults.ReviewReturnWholeSol.corrupt_open_payload_present",
	"Workflow.Faults.ReviewReturnWholeSol.poison_ends",
	"Workflow.Faults.ReviewReturnWholeSol.poison_episode",
	"Workflow.Faults.ReviewReturnWholeSol.poison_opens",
	"Workflow.Faults.ReviewReturnWholeSol.poison_wrong_count",
	"Workflow.Faults.ReviewReturnWholeSol.poisoned_return_exact",
	"Workflow.Faults.ReviewReturnWholeSol.poisoned_return_rule",
	"Workflow.Faults.ReviewReturnWholeSol.poisoned_satisfies_whole", "Workflow.Faults.ReviewReturnWholeSol.poison_count")

func TestLean_Faults_ReviewReturnWholeSol_corrupt_open_payload_present(t *testing.T) {
	mrFaultsReviewReturnWholeSol.Check(t, "Workflow.Faults.ReviewReturnWholeSol.corrupt_open_payload_present")
}

func TestLean_Faults_ReviewReturnWholeSol_poison_ends(t *testing.T) {
	mrFaultsReviewReturnWholeSol.Check(t, "Workflow.Faults.ReviewReturnWholeSol.poison_ends")
}

func TestLean_Faults_ReviewReturnWholeSol_poison_episode(t *testing.T) {
	mrFaultsReviewReturnWholeSol.Check(t, "Workflow.Faults.ReviewReturnWholeSol.poison_episode")
}

func TestLean_Faults_ReviewReturnWholeSol_poison_opens(t *testing.T) {
	mrFaultsReviewReturnWholeSol.Check(t, "Workflow.Faults.ReviewReturnWholeSol.poison_opens")
}

func TestLean_Faults_ReviewReturnWholeSol_poison_wrong_count(t *testing.T) {
	mrFaultsReviewReturnWholeSol.Check(t, "Workflow.Faults.ReviewReturnWholeSol.poison_wrong_count")
}

func TestLean_Faults_ReviewReturnWholeSol_poisoned_return_exact(t *testing.T) {
	mrFaultsReviewReturnWholeSol.Check(t, "Workflow.Faults.ReviewReturnWholeSol.poisoned_return_exact")
}

func TestLean_Faults_ReviewReturnWholeSol_poisoned_return_rule(t *testing.T) {
	mrFaultsReviewReturnWholeSol.Check(t, "Workflow.Faults.ReviewReturnWholeSol.poisoned_return_rule")
}

func TestLean_Faults_ReviewReturnWholeSol_poisoned_satisfies_whole(t *testing.T) {
	mrFaultsReviewReturnWholeSol.Check(t, "Workflow.Faults.ReviewReturnWholeSol.poisoned_satisfies_whole")
}

func TestLean_Faults_ReviewReturnWholeSol_poison_count(t *testing.T) {
	mrFaultsReviewReturnWholeSol.Check(t, "Workflow.Faults.ReviewReturnWholeSol.poison_count")
}

var mrRowsEffects = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.Effects",
	"Workflow.Rows.count_emit",
	"Workflow.Rows.count_forget",
	"Workflow.Rows.count_ite",
	"Workflow.Rows.count_ite'",
	"Workflow.Rows.count_mk",
	"Workflow.Rows.count_mootAgentTask",
	"Workflow.Rows.count_mootOwed",
	"Workflow.Rows.count_remember",
	"Workflow.Rows.count_rememberHeld",
	"Workflow.Rows.count_tellEnded",
	"Workflow.Rows.enter_starts",
	"Workflow.Rows.holdsStart_starts",
	"Workflow.Rows.moot_not_start",
	"Workflow.Rows.starts_awaitChildren",
	"Workflow.Rows.starts_awaitChildren_ge",
	"Workflow.Rows.starts_enterReady",
	"Workflow.Rows.starts_enterReady_ge",
	"Workflow.Rows.starts_enter_ge",
	"Workflow.Rows.starts_holdRetro_ge",
	"Workflow.Rows.starts_holdsStart_ge",
	"Workflow.Rows.starts_mootAgentTask",
	"Workflow.Rows.starts_mootOwed",
	"Workflow.Rows.starts_owe",
	"Workflow.Rows.starts_takeMerge_ge",
	"Workflow.Rows.starts_waitAgent",
	"Workflow.Rows.starts_waitAgent_eq",
	"Workflow.Rows.starts_waitAgent_ge")

func TestLean_Rows_Effects_Rows_count_emit(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.count_emit")
}

func TestLean_Rows_Effects_Rows_count_forget(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.count_forget")
}

func TestLean_Rows_Effects_Rows_count_ite(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.count_ite")
}

func TestLean_Rows_Effects_Rows_count_ite_prime(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.count_ite'")
}

func TestLean_Rows_Effects_Rows_count_mk(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.count_mk")
}

func TestLean_Rows_Effects_Rows_count_mootAgentTask(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.count_mootAgentTask")
}

func TestLean_Rows_Effects_Rows_count_mootOwed(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.count_mootOwed")
}

func TestLean_Rows_Effects_Rows_count_remember(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.count_remember")
}

func TestLean_Rows_Effects_Rows_count_rememberHeld(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.count_rememberHeld")
}

func TestLean_Rows_Effects_Rows_count_tellEnded(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.count_tellEnded")
}

func TestLean_Rows_Effects_Rows_enter_starts(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.enter_starts")
}

func TestLean_Rows_Effects_Rows_holdsStart_starts(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.holdsStart_starts")
}

func TestLean_Rows_Effects_Rows_moot_not_start(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.moot_not_start")
}

func TestLean_Rows_Effects_Rows_starts_awaitChildren(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.starts_awaitChildren")
}

func TestLean_Rows_Effects_Rows_starts_awaitChildren_ge(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.starts_awaitChildren_ge")
}

func TestLean_Rows_Effects_Rows_starts_enterReady(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.starts_enterReady")
}

func TestLean_Rows_Effects_Rows_starts_enterReady_ge(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.starts_enterReady_ge")
}

func TestLean_Rows_Effects_Rows_starts_enter_ge(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.starts_enter_ge")
}

func TestLean_Rows_Effects_Rows_starts_holdRetro_ge(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.starts_holdRetro_ge")
}

func TestLean_Rows_Effects_Rows_starts_holdsStart_ge(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.starts_holdsStart_ge")
}

func TestLean_Rows_Effects_Rows_starts_mootAgentTask(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.starts_mootAgentTask")
}

func TestLean_Rows_Effects_Rows_starts_mootOwed(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.starts_mootOwed")
}

func TestLean_Rows_Effects_Rows_starts_owe(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.starts_owe")
}

func TestLean_Rows_Effects_Rows_starts_takeMerge_ge(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.starts_takeMerge_ge")
}

func TestLean_Rows_Effects_Rows_starts_waitAgent(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.starts_waitAgent")
}

func TestLean_Rows_Effects_Rows_starts_waitAgent_eq(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.starts_waitAgent_eq")
}

func TestLean_Rows_Effects_Rows_starts_waitAgent_ge(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.starts_waitAgent_ge")
}

var mrRowsEnterExact = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.EnterExact",
	"Workflow.Rows.EnterExact.agentOn_eq",
	"Workflow.Rows.EnterExact.awaitChildren_shape",
	"Workflow.Rows.EnterExact.busyBlock_counts",
	"Workflow.Rows.EnterExact.busyBlock_id",
	"Workflow.Rows.EnterExact.busyBlock_shape",
	"Workflow.Rows.EnterExact.busy_forget",
	"Workflow.Rows.EnterExact.busy_iff",
	"Workflow.Rows.EnterExact.busy_put",
	"Workflow.Rows.EnterExact.childrenHold_forget",
	"Workflow.Rows.EnterExact.childrenHold_iff",
	"Workflow.Rows.EnterExact.childrenReason_eq",
	"Workflow.Rows.EnterExact.countP_filter_ne",
	"Workflow.Rows.EnterExact.countP_filter_self",
	"Workflow.Rows.EnterExact.countP_mark",
	"Workflow.Rows.EnterExact.countP_put",
	"Workflow.Rows.EnterExact.emit_count",
	"Workflow.Rows.EnterExact.emit_moot",
	"Workflow.Rows.EnterExact.endedTail_default",
	"Workflow.Rows.EnterExact.endedTail_length",
	"Workflow.Rows.EnterExact.enterReady_counts",
	"Workflow.Rows.EnterExact.enterReady_eq",
	"Workflow.Rows.EnterExact.enterReady_shape",
	"Workflow.Rows.EnterExact.enter_busy_await_id",
	"Workflow.Rows.EnterExact.enter_busy_counts",
	"Workflow.Rows.EnterExact.enter_cases",
	"Workflow.Rows.EnterExact.enter_counts",
	"Workflow.Rows.EnterExact.eq_of_countP_one",
	"Workflow.Rows.EnterExact.failure_loop",
	"Workflow.Rows.EnterExact.find?_findIdx?",
	"Workflow.Rows.EnterExact.find?_set_ne",
	"Workflow.Rows.EnterExact.findIdx_loop",
	"Workflow.Rows.EnterExact.firstWithId_eq",
	"Workflow.Rows.EnterExact.forIn_any",
	"Workflow.Rows.EnterExact.forIn_congr",
	"Workflow.Rows.EnterExact.forIn_yield_foldl",
	"Workflow.Rows.EnterExact.forget_eq",
	"Workflow.Rows.EnterExact.fresh_after",
	"Workflow.Rows.EnterExact.grows_app",
	"Workflow.Rows.EnterExact.grows_busyBlock",
	"Workflow.Rows.EnterExact.grows_emit",
	"Workflow.Rows.EnterExact.grows_enterReady",
	"Workflow.Rows.EnterExact.grows_mootAgentTask",
	"Workflow.Rows.EnterExact.grows_mootOwed",
	"Workflow.Rows.EnterExact.grows_owe",
	"Workflow.Rows.EnterExact.grows_oweTail",
	"Workflow.Rows.EnterExact.grows_readyTail",
	"Workflow.Rows.EnterExact.grows_remember",
	"Workflow.Rows.EnterExact.grows_rowsIf",
	"Workflow.Rows.EnterExact.grows_same",
	"Workflow.Rows.EnterExact.grows_tellEnded",
	"Workflow.Rows.EnterExact.grows_trans",
	"Workflow.Rows.EnterExact.grows_waitAgent",
	"Workflow.Rows.EnterExact.holdingPhase_iff",
	"Workflow.Rows.EnterExact.holdsStart_working",
	"Workflow.Rows.EnterExact.idsCtl_breaks",
	"Workflow.Rows.EnterExact.idsCtl_busy",
	"Workflow.Rows.EnterExact.inputTail_counts",
	"Workflow.Rows.EnterExact.inputTail_exact",
	"Workflow.Rows.EnterExact.keys_loop",
	"Workflow.Rows.EnterExact.le_sum_map",
	"Workflow.Rows.EnterExact.length_put",
	"Workflow.Rows.EnterExact.liftTask_id",
	"Workflow.Rows.EnterExact.liftedWait_keep",
	"Workflow.Rows.EnterExact.map_beforeWait",
	"Workflow.Rows.EnterExact.mem_put",
	"Workflow.Rows.EnterExact.mem_put_of_ne",
	"Workflow.Rows.EnterExact.mem_set_cases",
	"Workflow.Rows.EnterExact.mem_set_or",
	"Workflow.Rows.EnterExact.mootAgentTask_loop",
	"Workflow.Rows.EnterExact.mootAgentTask_spec",
	"Workflow.Rows.EnterExact.mootOf_owed",
	"Workflow.Rows.EnterExact.mootOf_wait",
	"Workflow.Rows.EnterExact.mootOwed_eq",
	"Workflow.Rows.EnterExact.mootOwed_ids",
	"Workflow.Rows.EnterExact.not_childrenHold_default",
	"Workflow.Rows.EnterExact.oneAgent_iff",
	"Workflow.Rows.EnterExact.oweFailedFrom_last",
	"Workflow.Rows.EnterExact.oweFailedFrom_length",
	"Workflow.Rows.EnterExact.oweTail_owed",
	"Workflow.Rows.EnterExact.oweTail_shape",
	"Workflow.Rows.EnterExact.owe_owed",
	"Workflow.Rows.EnterExact.readyTail_owed",
	"Workflow.Rows.EnterExact.readyTail_shape",
	"Workflow.Rows.EnterExact.rememberHeld_eq",
	"Workflow.Rows.EnterExact.remember_eq",
	"Workflow.Rows.EnterExact.returnInput_counts",
	"Workflow.Rows.EnterExact.returnInputs_foldl",
	"Workflow.Rows.EnterExact.returnInputs_lifted",
	"Workflow.Rows.EnterExact.rowsIf_eq",
	"Workflow.Rows.EnterExact.runsAs_iff",
	"Workflow.Rows.EnterExact.setAgentWaitFailure_cases",
	"Workflow.Rows.EnterExact.set_exists_iff",
	"Workflow.Rows.EnterExact.skip_or_done",
	"Workflow.Rows.EnterExact.startWithdrawals_length",
	"Workflow.Rows.EnterExact.startWithdrawals_spec",
	"Workflow.Rows.EnterExact.takeWhile_all",
	"Workflow.Rows.EnterExact.takeWhile_stop",
	"Workflow.Rows.EnterExact.tellEnded_shape",
	"Workflow.Rows.EnterExact.toInt_add_ofNat",
	"Workflow.Rows.EnterExact.toInt_after",
	"Workflow.Rows.EnterExact.toInt_next",
	"Workflow.Rows.EnterExact.waitAgent_id",
	"Workflow.Rows.EnterExact.waitAgent_shape",
	"Workflow.Rows.EnterExact.waitStale_eq",
	"Workflow.Rows.EnterExact.waitValid_stale",
	"Workflow.Rows.enter_exact",
	"Workflow.Rows.mootCtl_kind",
	"Workflow.Rows.mootCtl_own",
	"Workflow.Rows.mootCtl_refused",
	"Workflow.Rows.returnInput_exact",
	"Workflow.Rows.returnInputs_exact")

func TestLean_Rows_EnterExact_Rows_enter_exact(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.enter_exact")
}

func TestLean_Rows_EnterExact_Rows_mootCtl_kind(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.mootCtl_kind")
}

func TestLean_Rows_EnterExact_Rows_mootCtl_own(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.mootCtl_own")
}

func TestLean_Rows_EnterExact_Rows_mootCtl_refused(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.mootCtl_refused")
}

func TestLean_Rows_EnterExact_Rows_returnInput_exact(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.returnInput_exact")
}

func TestLean_Rows_EnterExact_Rows_returnInputs_exact(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.returnInputs_exact")
}

func TestLean_Rows_EnterExact_agentOn_eq(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.agentOn_eq")
}

func TestLean_Rows_EnterExact_awaitChildren_shape(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.awaitChildren_shape")
}

func TestLean_Rows_EnterExact_busyBlock_counts(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.busyBlock_counts")
}

func TestLean_Rows_EnterExact_busyBlock_id(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.busyBlock_id")
}

func TestLean_Rows_EnterExact_busyBlock_shape(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.busyBlock_shape")
}

func TestLean_Rows_EnterExact_busy_forget(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.busy_forget")
}

func TestLean_Rows_EnterExact_busy_iff(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.busy_iff")
}

func TestLean_Rows_EnterExact_busy_put(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.busy_put")
}

func TestLean_Rows_EnterExact_childrenHold_forget(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.childrenHold_forget")
}

func TestLean_Rows_EnterExact_childrenHold_iff(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.childrenHold_iff")
}

func TestLean_Rows_EnterExact_childrenReason_eq(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.childrenReason_eq")
}

func TestLean_Rows_EnterExact_countP_filter_ne(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.countP_filter_ne")
}

func TestLean_Rows_EnterExact_countP_filter_self(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.countP_filter_self")
}

func TestLean_Rows_EnterExact_countP_mark(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.countP_mark")
}

func TestLean_Rows_EnterExact_countP_put(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.countP_put")
}

func TestLean_Rows_EnterExact_emit_count(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.emit_count")
}

func TestLean_Rows_EnterExact_emit_moot(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.emit_moot")
}

func TestLean_Rows_EnterExact_endedTail_default(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.endedTail_default")
}

func TestLean_Rows_EnterExact_endedTail_length(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.endedTail_length")
}

func TestLean_Rows_EnterExact_enterReady_counts(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.enterReady_counts")
}

func TestLean_Rows_EnterExact_enterReady_eq(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.enterReady_eq")
}

func TestLean_Rows_EnterExact_enterReady_shape(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.enterReady_shape")
}

func TestLean_Rows_EnterExact_enter_busy_await_id(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.enter_busy_await_id")
}

func TestLean_Rows_EnterExact_enter_busy_counts(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.enter_busy_counts")
}

func TestLean_Rows_EnterExact_enter_cases(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.enter_cases")
}

func TestLean_Rows_EnterExact_enter_counts(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.enter_counts")
}

func TestLean_Rows_EnterExact_eq_of_countP_one(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.eq_of_countP_one")
}

func TestLean_Rows_EnterExact_failure_loop(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.failure_loop")
}

func TestLean_Rows_EnterExact_findIdx_loop(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.findIdx_loop")
}

func TestLean_Rows_EnterExact_find_q_findIdx_q(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.find?_findIdx?")
}

func TestLean_Rows_EnterExact_find_q_set_ne(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.find?_set_ne")
}

func TestLean_Rows_EnterExact_firstWithId_eq(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.firstWithId_eq")
}

func TestLean_Rows_EnterExact_forIn_any(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.forIn_any")
}

func TestLean_Rows_EnterExact_forIn_congr(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.forIn_congr")
}

func TestLean_Rows_EnterExact_forIn_yield_foldl(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.forIn_yield_foldl")
}

func TestLean_Rows_EnterExact_forget_eq(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.forget_eq")
}

func TestLean_Rows_EnterExact_fresh_after(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.fresh_after")
}

func TestLean_Rows_EnterExact_grows_app(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.grows_app")
}

func TestLean_Rows_EnterExact_grows_busyBlock(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.grows_busyBlock")
}

func TestLean_Rows_EnterExact_grows_emit(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.grows_emit")
}

func TestLean_Rows_EnterExact_grows_enterReady(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.grows_enterReady")
}

func TestLean_Rows_EnterExact_grows_mootAgentTask(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.grows_mootAgentTask")
}

func TestLean_Rows_EnterExact_grows_mootOwed(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.grows_mootOwed")
}

func TestLean_Rows_EnterExact_grows_owe(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.grows_owe")
}

func TestLean_Rows_EnterExact_grows_oweTail(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.grows_oweTail")
}

func TestLean_Rows_EnterExact_grows_readyTail(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.grows_readyTail")
}

func TestLean_Rows_EnterExact_grows_remember(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.grows_remember")
}

func TestLean_Rows_EnterExact_grows_rowsIf(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.grows_rowsIf")
}

func TestLean_Rows_EnterExact_grows_same(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.grows_same")
}

func TestLean_Rows_EnterExact_grows_tellEnded(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.grows_tellEnded")
}

func TestLean_Rows_EnterExact_grows_trans(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.grows_trans")
}

func TestLean_Rows_EnterExact_grows_waitAgent(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.grows_waitAgent")
}

func TestLean_Rows_EnterExact_holdingPhase_iff(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.holdingPhase_iff")
}

func TestLean_Rows_EnterExact_holdsStart_working(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.holdsStart_working")
}

func TestLean_Rows_EnterExact_idsCtl_breaks(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.idsCtl_breaks")
}

func TestLean_Rows_EnterExact_idsCtl_busy(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.idsCtl_busy")
}

func TestLean_Rows_EnterExact_inputTail_counts(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.inputTail_counts")
}

func TestLean_Rows_EnterExact_inputTail_exact(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.inputTail_exact")
}

func TestLean_Rows_EnterExact_keys_loop(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.keys_loop")
}

func TestLean_Rows_EnterExact_le_sum_map(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.le_sum_map")
}

func TestLean_Rows_EnterExact_length_put(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.length_put")
}

func TestLean_Rows_EnterExact_liftTask_id(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.liftTask_id")
}

func TestLean_Rows_EnterExact_liftedWait_keep(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.liftedWait_keep")
}

func TestLean_Rows_EnterExact_map_beforeWait(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.map_beforeWait")
}

func TestLean_Rows_EnterExact_mem_put(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.mem_put")
}

func TestLean_Rows_EnterExact_mem_put_of_ne(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.mem_put_of_ne")
}

func TestLean_Rows_EnterExact_mem_set_cases(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.mem_set_cases")
}

func TestLean_Rows_EnterExact_mem_set_or(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.mem_set_or")
}

func TestLean_Rows_EnterExact_mootAgentTask_loop(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.mootAgentTask_loop")
}

func TestLean_Rows_EnterExact_mootAgentTask_spec(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.mootAgentTask_spec")
}

func TestLean_Rows_EnterExact_mootOf_owed(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.mootOf_owed")
}

func TestLean_Rows_EnterExact_mootOf_wait(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.mootOf_wait")
}

func TestLean_Rows_EnterExact_mootOwed_eq(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.mootOwed_eq")
}

func TestLean_Rows_EnterExact_mootOwed_ids(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.mootOwed_ids")
}

func TestLean_Rows_EnterExact_not_childrenHold_default(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.not_childrenHold_default")
}

func TestLean_Rows_EnterExact_oneAgent_iff(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.oneAgent_iff")
}

func TestLean_Rows_EnterExact_oweFailedFrom_last(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.oweFailedFrom_last")
}

func TestLean_Rows_EnterExact_oweFailedFrom_length(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.oweFailedFrom_length")
}

func TestLean_Rows_EnterExact_oweTail_owed(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.oweTail_owed")
}

func TestLean_Rows_EnterExact_oweTail_shape(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.oweTail_shape")
}

func TestLean_Rows_EnterExact_owe_owed(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.owe_owed")
}

func TestLean_Rows_EnterExact_readyTail_owed(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.readyTail_owed")
}

func TestLean_Rows_EnterExact_readyTail_shape(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.readyTail_shape")
}

func TestLean_Rows_EnterExact_rememberHeld_eq(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.rememberHeld_eq")
}

func TestLean_Rows_EnterExact_remember_eq(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.remember_eq")
}

func TestLean_Rows_EnterExact_returnInput_counts(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.returnInput_counts")
}

func TestLean_Rows_EnterExact_returnInputs_foldl(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.returnInputs_foldl")
}

func TestLean_Rows_EnterExact_returnInputs_lifted(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.returnInputs_lifted")
}

func TestLean_Rows_EnterExact_rowsIf_eq(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.rowsIf_eq")
}

func TestLean_Rows_EnterExact_runsAs_iff(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.runsAs_iff")
}

func TestLean_Rows_EnterExact_setAgentWaitFailure_cases(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.setAgentWaitFailure_cases")
}

func TestLean_Rows_EnterExact_set_exists_iff(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.set_exists_iff")
}

func TestLean_Rows_EnterExact_skip_or_done(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.skip_or_done")
}

func TestLean_Rows_EnterExact_startWithdrawals_length(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.startWithdrawals_length")
}

func TestLean_Rows_EnterExact_startWithdrawals_spec(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.startWithdrawals_spec")
}

func TestLean_Rows_EnterExact_takeWhile_all(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.takeWhile_all")
}

func TestLean_Rows_EnterExact_takeWhile_stop(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.takeWhile_stop")
}

func TestLean_Rows_EnterExact_tellEnded_shape(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.tellEnded_shape")
}

func TestLean_Rows_EnterExact_toInt_add_ofNat(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.toInt_add_ofNat")
}

func TestLean_Rows_EnterExact_toInt_after(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.toInt_after")
}

func TestLean_Rows_EnterExact_toInt_next(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.toInt_next")
}

func TestLean_Rows_EnterExact_waitAgent_id(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.waitAgent_id")
}

func TestLean_Rows_EnterExact_waitAgent_shape(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.waitAgent_shape")
}

func TestLean_Rows_EnterExact_waitStale_eq(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.waitStale_eq")
}

func TestLean_Rows_EnterExact_waitValid_stale(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.waitValid_stale")
}

var mrRowsEnterFields = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.EnterFields",
	"Workflow.Rows.Entered.refl",
	"Workflow.Rows.enterReady_tasks_eq",
	"Workflow.Rows.enter_fields",
	"Workflow.Rows.putTask_getD_same")

func TestLean_Rows_EnterFields_Rows_Entered_refl(t *testing.T) {
	mrRowsEnterFields.Check(t, "Workflow.Rows.Entered.refl")
}

func TestLean_Rows_EnterFields_Rows_enterReady_tasks_eq(t *testing.T) {
	mrRowsEnterFields.Check(t, "Workflow.Rows.enterReady_tasks_eq")
}

func TestLean_Rows_EnterFields_Rows_enter_fields(t *testing.T) {
	mrRowsEnterFields.Check(t, "Workflow.Rows.enter_fields")
}

func TestLean_Rows_EnterFields_Rows_putTask_getD_same(t *testing.T) {
	mrRowsEnterFields.Check(t, "Workflow.Rows.putTask_getD_same")
}

var mrRowsFrame = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.Frame",
	"Workflow.Rows.Frame.ids",
	"Workflow.Rows.Frame.ite",
	"Workflow.Rows.Frame.key_eq",
	"Workflow.Rows.Frame.of_eq",
	"Workflow.Rows.Frame.put",
	"Workflow.Rows.Frame.refl",
	"Workflow.Rows.Frame.taskIndex",
	"Workflow.Rows.Frame.trans",
	"Workflow.Rows.awaitChildren_tasks",
	"Workflow.Rows.closeOwed_tasks",
	"Workflow.Rows.emit_tasks",
	"Workflow.Rows.enterMember_group",
	"Workflow.Rows.enterReady_group",
	"Workflow.Rows.enterReady_frame",
	"Workflow.Rows.enter_frame",
	"Workflow.Rows.firstIndex_first",
	"Workflow.Rows.firstIndex_none",
	"Workflow.Rows.firstIndex_of_first",
	"Workflow.Rows.firstIndex_some_get",
	"Workflow.Rows.forIn_inv",
	"Workflow.Rows.forIn_inv_mem",
	"Workflow.Rows.forgetRunningAgent_tasks",
	"Workflow.Rows.holdRetro_tasks",
	"Workflow.Rows.holdsStart_frame",
	"Workflow.Rows.id_bind",
	"Workflow.Rows.id_pure",
	"Workflow.Rows.id_run",
	"Workflow.Rows.ite_id_s_tasks",
	"Workflow.Rows.ite_s_tasks",
	"Workflow.Rows.mootAgentTask_tasks",
	"Workflow.Rows.mootOwed_tasks",
	"Workflow.Rows.owe_tasks",
	"Workflow.Rows.rememberHeldRetroAgent_tasks",
	"Workflow.Rows.rememberRunningAgent_tasks",
	"Workflow.Rows.takeMerge_tasks",
	"Workflow.Rows.taskIndex_eq",
	"Workflow.Rows.taskIndex_getD_self",
	"Workflow.Rows.taskIndex_loop",
	"Workflow.Rows.taskIndex_of_ids",
	"Workflow.Rows.tellEnded_tasks",
	"Workflow.Rows.waitAgent_tasks")

func TestLean_Rows_Frame_Rows_awaitChildren_tasks(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.awaitChildren_tasks")
}

func TestLean_Rows_Frame_Rows_closeOwed_tasks(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.closeOwed_tasks")
}

func TestLean_Rows_Frame_Rows_emit_tasks(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.emit_tasks")
}

func TestLean_Rows_Frame_Rows_enterMember_group(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.enterMember_group")
}

func TestLean_Rows_Frame_Rows_enterReady_group(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.enterReady_group")
}

func TestLean_Rows_Frame_Rows_enterReady_frame(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.enterReady_frame")
}

func TestLean_Rows_Frame_Rows_enter_frame(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.enter_frame")
}

func TestLean_Rows_Frame_Rows_firstIndex_first(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.firstIndex_first")
}

func TestLean_Rows_Frame_Rows_firstIndex_none(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.firstIndex_none")
}

func TestLean_Rows_Frame_Rows_firstIndex_of_first(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.firstIndex_of_first")
}

func TestLean_Rows_Frame_Rows_firstIndex_some_get(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.firstIndex_some_get")
}

func TestLean_Rows_Frame_Rows_forIn_inv(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.forIn_inv")
}

func TestLean_Rows_Frame_Rows_forIn_inv_mem(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.forIn_inv_mem")
}

func TestLean_Rows_Frame_Rows_forgetRunningAgent_tasks(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.forgetRunningAgent_tasks")
}

func TestLean_Rows_Frame_Rows_holdRetro_tasks(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.holdRetro_tasks")
}

func TestLean_Rows_Frame_Rows_holdsStart_frame(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.holdsStart_frame")
}

func TestLean_Rows_Frame_Rows_id_bind(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.id_bind")
}

func TestLean_Rows_Frame_Rows_id_pure(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.id_pure")
}

func TestLean_Rows_Frame_Rows_id_run(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.id_run")
}

func TestLean_Rows_Frame_Rows_ite_id_s_tasks(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.ite_id_s_tasks")
}

func TestLean_Rows_Frame_Rows_ite_s_tasks(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.ite_s_tasks")
}

func TestLean_Rows_Frame_Rows_mootAgentTask_tasks(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.mootAgentTask_tasks")
}

func TestLean_Rows_Frame_Rows_mootOwed_tasks(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.mootOwed_tasks")
}

func TestLean_Rows_Frame_Rows_owe_tasks(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.owe_tasks")
}

func TestLean_Rows_Frame_Rows_rememberHeldRetroAgent_tasks(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.rememberHeldRetroAgent_tasks")
}

func TestLean_Rows_Frame_Rows_rememberRunningAgent_tasks(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.rememberRunningAgent_tasks")
}

func TestLean_Rows_Frame_Rows_takeMerge_tasks(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.takeMerge_tasks")
}

func TestLean_Rows_Frame_Rows_taskIndex_eq(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.taskIndex_eq")
}

func TestLean_Rows_Frame_Rows_taskIndex_getD_self(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.taskIndex_getD_self")
}

func TestLean_Rows_Frame_Rows_taskIndex_loop(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.taskIndex_loop")
}

func TestLean_Rows_Frame_Rows_taskIndex_of_ids(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.taskIndex_of_ids")
}

func TestLean_Rows_Frame_Rows_tellEnded_tasks(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.tellEnded_tasks")
}

func TestLean_Rows_Frame_Rows_waitAgent_tasks(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.waitAgent_tasks")
}

func TestLean_Rows_Frame_ids(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.Frame.ids")
}

func TestLean_Rows_Frame_ite(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.Frame.ite")
}

func TestLean_Rows_Frame_key_eq(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.Frame.key_eq")
}

func TestLean_Rows_Frame_of_eq(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.Frame.of_eq")
}

func TestLean_Rows_Frame_put(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.Frame.put")
}

func TestLean_Rows_Frame_refl(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.Frame.refl")
}

func TestLean_Rows_Frame_taskIndex(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.Frame.taskIndex")
}

func TestLean_Rows_Frame_trans(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.Frame.trans")
}

var mrRowsInputs = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.Inputs",
	"Workflow.Rows.countP_oweFailedFrom",
	"Workflow.Rows.forIn_prefix",
	"Workflow.Rows.getD_mem",
	"Workflow.Rows.ids_of_getD",
	"Workflow.Rows.inputTail_spec",
	"Workflow.Rows.isStart_failed",
	"Workflow.Rows.mem_of_stepAt",
	"Workflow.Rows.returnInput_eq",
	"Workflow.Rows.returnInput_spec",
	"Workflow.Rows.returnInputs_spec",
	"Workflow.Rows.setAgentWaitFailure_tasks",
	"Workflow.Rows.stepAt_congr",
	"Workflow.Rows.taskIndex_mem",
	"Workflow.Rows.taskIndex_nodup")

func TestLean_Rows_Inputs_Rows_countP_oweFailedFrom(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.countP_oweFailedFrom")
}

func TestLean_Rows_Inputs_Rows_forIn_prefix(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.forIn_prefix")
}

func TestLean_Rows_Inputs_Rows_getD_mem(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.getD_mem")
}

func TestLean_Rows_Inputs_Rows_ids_of_getD(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.ids_of_getD")
}

func TestLean_Rows_Inputs_Rows_inputTail_spec(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.inputTail_spec")
}

func TestLean_Rows_Inputs_Rows_isStart_failed(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.isStart_failed")
}

func TestLean_Rows_Inputs_Rows_mem_of_stepAt(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.mem_of_stepAt")
}

func TestLean_Rows_Inputs_Rows_returnInput_eq(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.returnInput_eq")
}

func TestLean_Rows_Inputs_Rows_returnInput_spec(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.returnInput_spec")
}

func TestLean_Rows_Inputs_Rows_returnInputs_spec(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.returnInputs_spec")
}

func TestLean_Rows_Inputs_Rows_setAgentWaitFailure_tasks(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.setAgentWaitFailure_tasks")
}

func TestLean_Rows_Inputs_Rows_stepAt_congr(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.stepAt_congr")
}

func TestLean_Rows_Inputs_Rows_taskIndex_mem(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.taskIndex_mem")
}

func TestLean_Rows_Inputs_Rows_taskIndex_nodup(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.taskIndex_nodup")
}

var mrRowsInputsOf = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.InputsOf",
	"Workflow.Rows.implementationInputs_spec",
	"Workflow.Rows.taskOf_getD",
	"Workflow.Rows.visitInputs_ok")

func TestLean_Rows_InputsOf_Rows_implementationInputs_spec(t *testing.T) {
	mrRowsInputsOf.Check(t, "Workflow.Rows.implementationInputs_spec")
}

func TestLean_Rows_InputsOf_Rows_taskOf_getD(t *testing.T) {
	mrRowsInputsOf.Check(t, "Workflow.Rows.taskOf_getD")
}

func TestLean_Rows_InputsOf_Rows_visitInputs_ok(t *testing.T) {
	mrRowsInputsOf.Check(t, "Workflow.Rows.visitInputs_ok")
}

var mrRowsLastImpl = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.LastImpl",
	"Workflow.Rows.lastAux_take",
	"Workflow.Rows.lastImplementation_eq",
	"Workflow.Rows.lastImplementation_spec")

func TestLean_Rows_LastImpl_Rows_lastAux_take(t *testing.T) {
	mrRowsLastImpl.Check(t, "Workflow.Rows.lastAux_take")
}

func TestLean_Rows_LastImpl_Rows_lastImplementation_eq(t *testing.T) {
	mrRowsLastImpl.Check(t, "Workflow.Rows.lastImplementation_eq")
}

func TestLean_Rows_LastImpl_Rows_lastImplementation_spec(t *testing.T) {
	mrRowsLastImpl.Check(t, "Workflow.Rows.lastImplementation_spec")
}

var mrRowsOpenSpec = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.OpenSpec",
	"Workflow.Rows.agentWaitSubject_doc",
	"Workflow.Rows.openRight_congr",
	"Workflow.Rows.opensIn_awaitChildren",
	"Workflow.Rows.opensIn_emit",
	"Workflow.Rows.opensIn_enter",
	"Workflow.Rows.opensIn_enterReady",
	"Workflow.Rows.opensIn_forget",
	"Workflow.Rows.opensIn_holdRetro",
	"Workflow.Rows.opensIn_holdsStart",
	"Workflow.Rows.opensIn_ite",
	"Workflow.Rows.opensIn_mootAgentTask",
	"Workflow.Rows.opensIn_mootOwed",
	"Workflow.Rows.opensIn_owe",
	"Workflow.Rows.opensIn_remember",
	"Workflow.Rows.opensIn_rememberHeld",
	"Workflow.Rows.opensIn_takeMerge",
	"Workflow.Rows.opensIn_tellEnded",
	"Workflow.Rows.opensIn_waitAgent",
	"Workflow.Rows.opensRight_append",
	"Workflow.Rows.opensRight_append_open",
	"Workflow.Rows.opensRight_emit",
	"Workflow.Rows.opensRight_enter",
	"Workflow.Rows.opensRight_oweFailedFrom",
	"Workflow.Rows.opensRight_set",
	"Workflow.Rows.subjectOf_doc")

func TestLean_Rows_OpenSpec_Rows_agentWaitSubject_doc(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.agentWaitSubject_doc")
}

func TestLean_Rows_OpenSpec_Rows_openRight_congr(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.openRight_congr")
}

func TestLean_Rows_OpenSpec_Rows_opensIn_awaitChildren(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensIn_awaitChildren")
}

func TestLean_Rows_OpenSpec_Rows_opensIn_emit(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensIn_emit")
}

func TestLean_Rows_OpenSpec_Rows_opensIn_enter(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensIn_enter")
}

func TestLean_Rows_OpenSpec_Rows_opensIn_enterReady(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensIn_enterReady")
}

func TestLean_Rows_OpenSpec_Rows_opensIn_forget(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensIn_forget")
}

func TestLean_Rows_OpenSpec_Rows_opensIn_holdRetro(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensIn_holdRetro")
}

func TestLean_Rows_OpenSpec_Rows_opensIn_holdsStart(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensIn_holdsStart")
}

func TestLean_Rows_OpenSpec_Rows_opensIn_ite(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensIn_ite")
}

func TestLean_Rows_OpenSpec_Rows_opensIn_mootAgentTask(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensIn_mootAgentTask")
}

func TestLean_Rows_OpenSpec_Rows_opensIn_mootOwed(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensIn_mootOwed")
}

func TestLean_Rows_OpenSpec_Rows_opensIn_owe(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensIn_owe")
}

func TestLean_Rows_OpenSpec_Rows_opensIn_remember(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensIn_remember")
}

func TestLean_Rows_OpenSpec_Rows_opensIn_rememberHeld(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensIn_rememberHeld")
}

func TestLean_Rows_OpenSpec_Rows_opensIn_takeMerge(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensIn_takeMerge")
}

func TestLean_Rows_OpenSpec_Rows_opensIn_tellEnded(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensIn_tellEnded")
}

func TestLean_Rows_OpenSpec_Rows_opensIn_waitAgent(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensIn_waitAgent")
}

func TestLean_Rows_OpenSpec_Rows_opensRight_append(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensRight_append")
}

func TestLean_Rows_OpenSpec_Rows_opensRight_append_open(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensRight_append_open")
}

func TestLean_Rows_OpenSpec_Rows_opensRight_emit(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensRight_emit")
}

func TestLean_Rows_OpenSpec_Rows_opensRight_enter(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensRight_enter")
}

func TestLean_Rows_OpenSpec_Rows_opensRight_oweFailedFrom(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensRight_oweFailedFrom")
}

func TestLean_Rows_OpenSpec_Rows_opensRight_set(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensRight_set")
}

func TestLean_Rows_OpenSpec_Rows_subjectOf_doc(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.subjectOf_doc")
}

var mrRowsReturn = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.Return",
	"Workflow.Rows.at_ne_zero_of_stepAt",
	"Workflow.Rows.firstImpl_spec",
	"Workflow.Rows.ids_put",
	"Workflow.Rows.implements_of_stepAt",
	"Workflow.Rows.mem_of_getD_implements",
	"Workflow.Rows.ofNat_ne_zero",
	"Workflow.Rows.ofNat_succ",
	"Workflow.Rows.ofNat_succ_sub",
	"Workflow.Rows.ofNat_toInt",
	"Workflow.Rows.returnTarget_eq",
	"Workflow.Rows.returnTarget_spec",
	"Workflow.Rows.returnWork_eq",
	"Workflow.Rows.stepAt_place",
	"Workflow.Rows.tailOf_spec",
	"Workflow.Rows.targetLoop",
)

func TestLean_Rows_Return_Rows_at_ne_zero_of_stepAt(t *testing.T) {
	mrRowsReturn.Check(t, "Workflow.Rows.at_ne_zero_of_stepAt")
}

func TestLean_Rows_Return_Rows_firstImpl_spec(t *testing.T) {
	mrRowsReturn.Check(t, "Workflow.Rows.firstImpl_spec")
}

func TestLean_Rows_Return_Rows_ids_put(t *testing.T) {
	mrRowsReturn.Check(t, "Workflow.Rows.ids_put")
}

func TestLean_Rows_Return_Rows_implements_of_stepAt(t *testing.T) {
	mrRowsReturn.Check(t, "Workflow.Rows.implements_of_stepAt")
}

func TestLean_Rows_Return_Rows_mem_of_getD_implements(t *testing.T) {
	mrRowsReturn.Check(t, "Workflow.Rows.mem_of_getD_implements")
}

func TestLean_Rows_Return_Rows_ofNat_ne_zero(t *testing.T) {
	mrRowsReturn.Check(t, "Workflow.Rows.ofNat_ne_zero")
}

func TestLean_Rows_Return_Rows_ofNat_succ(t *testing.T) {
	mrRowsReturn.Check(t, "Workflow.Rows.ofNat_succ")
}

func TestLean_Rows_Return_Rows_ofNat_succ_sub(t *testing.T) {
	mrRowsReturn.Check(t, "Workflow.Rows.ofNat_succ_sub")
}

func TestLean_Rows_Return_Rows_ofNat_toInt(t *testing.T) {
	mrRowsReturn.Check(t, "Workflow.Rows.ofNat_toInt")
}

func TestLean_Rows_Return_Rows_returnTarget_eq(t *testing.T) {
	mrRowsReturn.Check(t, "Workflow.Rows.returnTarget_eq")
}

func TestLean_Rows_Return_Rows_returnTarget_spec(t *testing.T) {
	mrRowsReturn.Check(t, "Workflow.Rows.returnTarget_spec")
}

func TestLean_Rows_Return_Rows_returnWork_eq(t *testing.T) {
	mrRowsReturn.Check(t, "Workflow.Rows.returnWork_eq")
}

func TestLean_Rows_Return_Rows_stepAt_place(t *testing.T) {
	mrRowsReturn.Check(t, "Workflow.Rows.stepAt_place")
}

func TestLean_Rows_Return_Rows_tailOf_spec(t *testing.T) {
	mrRowsReturn.Check(t, "Workflow.Rows.tailOf_spec")
}

func TestLean_Rows_Return_Rows_targetLoop(t *testing.T) {
	mrRowsReturn.Check(t, "Workflow.Rows.targetLoop")
}

var mrRowsReturnRule = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.ReturnRule",
	"Workflow.Rows.ReturnRule.count_ite_emit",
	"Workflow.Rows.ReturnRule.count_ite_emit_id",
	"Workflow.Rows.ReturnRule.count_ite_ge",
	"Workflow.Rows.ReturnRule.count_ite_ge_id",
	"Workflow.Rows.ReturnRule.holdsStart_told",
	"Workflow.Rows.ReturnRule.mem_emit_of_mem",
	"Workflow.Rows.ReturnRule.mem_emit_self",
	"Workflow.Rows.ReturnRule.moot_not_told",
	"Workflow.Rows.ReturnRule.return_rule",
	"Workflow.Rows.ReturnRule.told_enter",
	"Workflow.Rows.ReturnRule.told_enterReady",
	"Workflow.Rows.ReturnRule.told_takeMerge",
	"Workflow.Rows.ReturnRule.told_waitAgent",
	"Workflow.Rows.ReturnRule.working_dest")

func TestLean_Rows_ReturnRule_count_ite_emit(t *testing.T) {
	mrRowsReturnRule.Check(t, "Workflow.Rows.ReturnRule.count_ite_emit")
}

func TestLean_Rows_ReturnRule_count_ite_emit_id(t *testing.T) {
	mrRowsReturnRule.Check(t, "Workflow.Rows.ReturnRule.count_ite_emit_id")
}

func TestLean_Rows_ReturnRule_count_ite_ge(t *testing.T) {
	mrRowsReturnRule.Check(t, "Workflow.Rows.ReturnRule.count_ite_ge")
}

func TestLean_Rows_ReturnRule_count_ite_ge_id(t *testing.T) {
	mrRowsReturnRule.Check(t, "Workflow.Rows.ReturnRule.count_ite_ge_id")
}

func TestLean_Rows_ReturnRule_holdsStart_told(t *testing.T) {
	mrRowsReturnRule.Check(t, "Workflow.Rows.ReturnRule.holdsStart_told")
}

func TestLean_Rows_ReturnRule_mem_emit_of_mem(t *testing.T) {
	mrRowsReturnRule.Check(t, "Workflow.Rows.ReturnRule.mem_emit_of_mem")
}

func TestLean_Rows_ReturnRule_mem_emit_self(t *testing.T) {
	mrRowsReturnRule.Check(t, "Workflow.Rows.ReturnRule.mem_emit_self")
}

func TestLean_Rows_ReturnRule_moot_not_told(t *testing.T) {
	mrRowsReturnRule.Check(t, "Workflow.Rows.ReturnRule.moot_not_told")
}

func TestLean_Rows_ReturnRule_return_rule(t *testing.T) {
	mrRowsReturnRule.Check(t, "Workflow.Rows.ReturnRule.return_rule")
}

func TestLean_Rows_ReturnRule_told_enter(t *testing.T) {
	mrRowsReturnRule.Check(t, "Workflow.Rows.ReturnRule.told_enter")
}

func TestLean_Rows_ReturnRule_told_enterReady(t *testing.T) {
	mrRowsReturnRule.Check(t, "Workflow.Rows.ReturnRule.told_enterReady")
}

func TestLean_Rows_ReturnRule_told_takeMerge(t *testing.T) {
	mrRowsReturnRule.Check(t, "Workflow.Rows.ReturnRule.told_takeMerge")
}

func TestLean_Rows_ReturnRule_told_waitAgent(t *testing.T) {
	mrRowsReturnRule.Check(t, "Workflow.Rows.ReturnRule.told_waitAgent")
}

func TestLean_Rows_ReturnRule_working_dest(t *testing.T) {
	mrRowsReturnRule.Check(t, "Workflow.Rows.ReturnRule.working_dest")
}

var mrRowsReturnWhole = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.ReturnWhole",
	"Workflow.Rows.ReturnRule.enteredAs_put",
	"Workflow.Rows.ReturnRule.mootOf_put",
	"Workflow.Rows.ReturnRule.opensAfter_append_right",
	"Workflow.Rows.ReturnRule.opensPast_append",
	"Workflow.Rows.ReturnRule.opensPast_append_open",
	"Workflow.Rows.ReturnRule.opensPast_refl",
	"Workflow.Rows.ReturnRule.opensSince_awaitChildren",
	"Workflow.Rows.ReturnRule.opensSince_emit",
	"Workflow.Rows.ReturnRule.opensSince_enter",
	"Workflow.Rows.ReturnRule.opensSince_enterReady",
	"Workflow.Rows.ReturnRule.opensSince_forget",
	"Workflow.Rows.ReturnRule.opensSince_holdRetro",
	"Workflow.Rows.ReturnRule.opensSince_holdsStart",
	"Workflow.Rows.ReturnRule.opensSince_ite",
	"Workflow.Rows.ReturnRule.opensSince_mootAgentTask",
	"Workflow.Rows.ReturnRule.opensSince_mootOwed",
	"Workflow.Rows.ReturnRule.opensSince_owe",
	"Workflow.Rows.ReturnRule.opensSince_remember",
	"Workflow.Rows.ReturnRule.opensSince_rememberHeld",
	"Workflow.Rows.ReturnRule.opensSince_takeMerge",
	"Workflow.Rows.ReturnRule.opensSince_tellEnded",
	"Workflow.Rows.ReturnRule.opensSince_waitAgent",
	"Workflow.Rows.ReturnRule.returnExactR3_r2",
	"Workflow.Rows.ReturnRule.returnExact_r2",
	"Workflow.Rows.ReturnRule.returnExact_r3",
	"Workflow.Rows.ReturnRule.return_exact",
	"Workflow.Rows.ReturnRule.return_whole",
	"Workflow.Rows.ReturnRule.entered_exact",
)

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_enteredAs_put(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.enteredAs_put")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_mootOf_put(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.mootOf_put")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensAfter_append_right(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensAfter_append_right")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensPast_append(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensPast_append")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensPast_append_open(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensPast_append_open")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensPast_refl(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensPast_refl")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensSince_awaitChildren(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensSince_awaitChildren")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensSince_emit(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensSince_emit")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensSince_enter(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensSince_enter")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensSince_enterReady(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensSince_enterReady")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensSince_forget(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensSince_forget")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensSince_holdRetro(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensSince_holdRetro")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensSince_holdsStart(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensSince_holdsStart")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensSince_ite(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensSince_ite")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensSince_mootAgentTask(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensSince_mootAgentTask")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensSince_mootOwed(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensSince_mootOwed")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensSince_owe(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensSince_owe")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensSince_remember(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensSince_remember")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensSince_rememberHeld(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensSince_rememberHeld")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensSince_takeMerge(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensSince_takeMerge")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensSince_tellEnded(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensSince_tellEnded")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensSince_waitAgent(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensSince_waitAgent")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_returnExactR3_r2(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.returnExactR3_r2")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_returnExact_r2(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.returnExact_r2")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_returnExact_r3(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.returnExact_r3")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_return_exact(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.return_exact")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_return_whole(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.return_whole")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_entered_exact(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.entered_exact")
}

var mrRowsStartsExact = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.StartsExact",
	"Workflow.Rows.beq_of_one",
	"Workflow.Rows.claimOf_working",
	"Workflow.Rows.countP_set_same",
	"Workflow.Rows.count_ite_emit'",
	"Workflow.Rows.count_ite_emit_id'",
	"Workflow.Rows.forget_runs",
	"Workflow.Rows.holdsStart_le",
	"Workflow.Rows.holdsStart_runs",
	"Workflow.Rows.mootAgentTask_runs",
	"Workflow.Rows.mootOwed_runs",
	"Workflow.Rows.moot_not_wrong",
	"Workflow.Rows.opensAfter_append",
	"Workflow.Rows.opensAfter_append_open",
	"Workflow.Rows.opensAfter_awaitChildren",
	"Workflow.Rows.opensAfter_emit",
	"Workflow.Rows.opensAfter_enter",
	"Workflow.Rows.opensAfter_enterReady",
	"Workflow.Rows.opensAfter_forget",
	"Workflow.Rows.opensAfter_holdRetro",
	"Workflow.Rows.opensAfter_holdsStart",
	"Workflow.Rows.opensAfter_ite",
	"Workflow.Rows.opensAfter_mootAgentTask",
	"Workflow.Rows.opensAfter_mootOwed",
	"Workflow.Rows.opensAfter_owe",
	"Workflow.Rows.opensAfter_oweFailedFrom",
	"Workflow.Rows.opensAfter_remember",
	"Workflow.Rows.opensAfter_rememberHeld",
	"Workflow.Rows.opensAfter_set",
	"Workflow.Rows.opensAfter_takeMerge",
	"Workflow.Rows.opensAfter_tellEnded",
	"Workflow.Rows.opensAfter_waitAgent",
	"Workflow.Rows.start_of_enter",
	"Workflow.Rows.starts_awaitChildren_le",
	"Workflow.Rows.starts_enterReady_le",
	"Workflow.Rows.starts_enter_exact",
	"Workflow.Rows.starts_enter_le",
	"Workflow.Rows.starts_takeMerge_le",
	"Workflow.Rows.starts_waitAgent_le",
	"Workflow.Rows.wrong_awaitChildren",
	"Workflow.Rows.wrong_enter",
	"Workflow.Rows.wrong_enterReady",
	"Workflow.Rows.wrong_holdsStart",
	"Workflow.Rows.wrong_owe",
	"Workflow.Rows.wrong_takeMerge",
	"Workflow.Rows.wrong_waitAgent")

func TestLean_Rows_StartsExact_Rows_beq_of_one(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.beq_of_one")
}

func TestLean_Rows_StartsExact_Rows_claimOf_working(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.claimOf_working")
}

func TestLean_Rows_StartsExact_Rows_countP_set_same(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.countP_set_same")
}

func TestLean_Rows_StartsExact_Rows_count_ite_emit_id_prime(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.count_ite_emit_id'")
}

func TestLean_Rows_StartsExact_Rows_count_ite_emit_prime(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.count_ite_emit'")
}

func TestLean_Rows_StartsExact_Rows_forget_runs(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.forget_runs")
}

func TestLean_Rows_StartsExact_Rows_holdsStart_le(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.holdsStart_le")
}

func TestLean_Rows_StartsExact_Rows_holdsStart_runs(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.holdsStart_runs")
}

func TestLean_Rows_StartsExact_Rows_mootAgentTask_runs(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.mootAgentTask_runs")
}

func TestLean_Rows_StartsExact_Rows_mootOwed_runs(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.mootOwed_runs")
}

func TestLean_Rows_StartsExact_Rows_moot_not_wrong(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.moot_not_wrong")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_append(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_append")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_append_open(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_append_open")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_awaitChildren(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_awaitChildren")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_emit(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_emit")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_enter(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_enter")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_enterReady(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_enterReady")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_forget(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_forget")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_holdRetro(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_holdRetro")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_holdsStart(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_holdsStart")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_ite(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_ite")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_mootAgentTask(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_mootAgentTask")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_mootOwed(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_mootOwed")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_owe(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_owe")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_oweFailedFrom(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_oweFailedFrom")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_remember(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_remember")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_rememberHeld(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_rememberHeld")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_set(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_set")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_takeMerge(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_takeMerge")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_tellEnded(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_tellEnded")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_waitAgent(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_waitAgent")
}

func TestLean_Rows_StartsExact_Rows_start_of_enter(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.start_of_enter")
}

func TestLean_Rows_StartsExact_Rows_starts_awaitChildren_le(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.starts_awaitChildren_le")
}

func TestLean_Rows_StartsExact_Rows_starts_enterReady_le(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.starts_enterReady_le")
}

func TestLean_Rows_StartsExact_Rows_starts_enter_exact(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.starts_enter_exact")
}

func TestLean_Rows_StartsExact_Rows_starts_enter_le(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.starts_enter_le")
}

func TestLean_Rows_StartsExact_Rows_starts_takeMerge_le(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.starts_takeMerge_le")
}

func TestLean_Rows_StartsExact_Rows_starts_waitAgent_le(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.starts_waitAgent_le")
}

func TestLean_Rows_StartsExact_Rows_wrong_awaitChildren(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.wrong_awaitChildren")
}

func TestLean_Rows_StartsExact_Rows_wrong_enter(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.wrong_enter")
}

func TestLean_Rows_StartsExact_Rows_wrong_enterReady(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.wrong_enterReady")
}

func TestLean_Rows_StartsExact_Rows_wrong_holdsStart(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.wrong_holdsStart")
}

func TestLean_Rows_StartsExact_Rows_wrong_owe(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.wrong_owe")
}

func TestLean_Rows_StartsExact_Rows_wrong_takeMerge(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.wrong_takeMerge")
}

func TestLean_Rows_StartsExact_Rows_wrong_waitAgent(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.wrong_waitAgent")
}
