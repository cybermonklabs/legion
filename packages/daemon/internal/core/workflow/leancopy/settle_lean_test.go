//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

var c5Settle = leanlink.NewTheorems("../../lean", "Cores.Workflow.C5",
	"Workflow.endOverRuns_pass", "Workflow.settle_start_only_ends", "Workflow.settle_start_leaves_nothing_owed",
	"Workflow.await_agent_opens_one_start", "Workflow.await_agent_held_changes_nothing", "Workflow.good_awaitAgent",
	"Workflow.good_settle", "Workflow.good_settleStart", "Workflow.Ok.endOverRuns", "Workflow.Ok.releaseHeldRetro",
	"Workflow.Ok.joinCarried", "Workflow.await_agent_coverage", "Workflow.await_agent_again_coverage",
	"Workflow.run_end_coverage", "Workflow.await_agent_opens_at_most_one", "Workflow.await_agent_free_coverage")

func TestLean_endOverRuns_pass(t *testing.T) { c5Settle.Check(t, "Workflow.endOverRuns_pass") }
func TestLean_settle_start_only_ends(t *testing.T) {
	c5Settle.Check(t, "Workflow.settle_start_only_ends")
}
func TestLean_settle_start_leaves_nothing_owed(t *testing.T) {
	c5Settle.Check(t, "Workflow.settle_start_leaves_nothing_owed")
}
func TestLean_await_agent_opens_one_start(t *testing.T) {
	c5Settle.Check(t, "Workflow.await_agent_opens_one_start")
}
func TestLean_await_agent_held_changes_nothing(t *testing.T) {
	c5Settle.Check(t, "Workflow.await_agent_held_changes_nothing")
}
func TestLean_good_awaitAgent(t *testing.T)      { c5Settle.Check(t, "Workflow.good_awaitAgent") }
func TestLean_good_settle(t *testing.T)          { c5Settle.Check(t, "Workflow.good_settle") }
func TestLean_good_settleStart(t *testing.T)     { c5Settle.Check(t, "Workflow.good_settleStart") }
func TestLean_Ok_endOverRuns(t *testing.T)       { c5Settle.Check(t, "Workflow.Ok.endOverRuns") }
func TestLean_Ok_releaseHeldRetro(t *testing.T)  { c5Settle.Check(t, "Workflow.Ok.releaseHeldRetro") }
func TestLean_Ok_joinCarried(t *testing.T)       { c5Settle.Check(t, "Workflow.Ok.joinCarried") }
func TestLean_await_agent_coverage(t *testing.T) { c5Settle.Check(t, "Workflow.await_agent_coverage") }
func TestLean_await_agent_again_coverage(t *testing.T) {
	c5Settle.Check(t, "Workflow.await_agent_again_coverage")
}
func TestLean_run_end_coverage(t *testing.T) { c5Settle.Check(t, "Workflow.run_end_coverage") }
func TestLean_await_agent_opens_at_most_one(t *testing.T) {
	c5Settle.Check(t, "Workflow.await_agent_opens_at_most_one")
}
func TestLean_await_agent_free_coverage(t *testing.T) {
	c5Settle.Check(t, "Workflow.await_agent_free_coverage")
}

var startHandedOff = leanlink.NewTheorems("../../lean", "Cores.Workflow.StartHandedOff",
	"Workflow.StartHandedOff.free_starts", "Workflow.StartHandedOff.busy_waits",
	"Workflow.StartHandedOff.busy_twice_opens_one_wait", "Workflow.StartHandedOff.owed_not_checked_again",
	"Workflow.StartHandedOff.one_live_start", "Workflow.StartHandedOff.stored_claim_waits",
	"Workflow.StartHandedOff.line_claim_starts")

func TestLean_StartHandedOff_free_starts(t *testing.T) {
	startHandedOff.Check(t, "Workflow.StartHandedOff.free_starts")
}
func TestLean_StartHandedOff_busy_waits(t *testing.T) {
	startHandedOff.Check(t, "Workflow.StartHandedOff.busy_waits")
}
func TestLean_StartHandedOff_busy_twice_opens_one_wait(t *testing.T) {
	startHandedOff.Check(t, "Workflow.StartHandedOff.busy_twice_opens_one_wait")
}
func TestLean_StartHandedOff_owed_not_checked_again(t *testing.T) {
	startHandedOff.Check(t, "Workflow.StartHandedOff.owed_not_checked_again")
}
func TestLean_StartHandedOff_one_live_start(t *testing.T) {
	startHandedOff.Check(t, "Workflow.StartHandedOff.one_live_start")
}
func TestLean_StartHandedOff_stored_claim_waits(t *testing.T) {
	startHandedOff.Check(t, "Workflow.StartHandedOff.stored_claim_waits")
}
func TestLean_StartHandedOff_line_claim_starts(t *testing.T) {
	startHandedOff.Check(t, "Workflow.StartHandedOff.line_claim_starts")
}

var startOneDecider = leanlink.NewTheorems("../../lean", "Cores.Workflow.StartOneDecider",
	"Workflow.no_double_start", "Workflow.no_lost_start", "Workflow.owed_start_not_checked_again")

func TestLean_no_double_start(t *testing.T) { startOneDecider.Check(t, "Workflow.no_double_start") }
func TestLean_no_lost_start(t *testing.T)   { startOneDecider.Check(t, "Workflow.no_lost_start") }
func TestLean_owed_start_not_checked_again(t *testing.T) {
	startOneDecider.Check(t, "Workflow.owed_start_not_checked_again")
}

var startAgentExclusive = leanlink.NewTheorems("../../lean", "Cores.Workflow.StartAgentExclusive",
	"Workflow.handoff_decides_one_live_start", "Workflow.handoff_keeps_one_live_start", "Workflow.oneLiveStart_of",
	"Workflow.SnapshotFault.snapshot_with_y_holds", "Workflow.SnapshotFault.snapshot_with_y_by_theorem",
	"Workflow.SnapshotFault.snapshot_without_y_breaks", "Workflow.MergerHandOff.two_starts_owed",
	"Workflow.MergerHandOff.two_starts_by_theorem", "Workflow.MergerHandOff.owed_beside_live_start")

func TestLean_handoff_decides_one_live_start(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.handoff_decides_one_live_start")
}
func TestLean_handoff_keeps_one_live_start(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.handoff_keeps_one_live_start")
}
func TestLean_oneLiveStart_of(t *testing.T) { startAgentExclusive.Check(t, "Workflow.oneLiveStart_of") }
func TestLean_SnapshotFault_snapshot_with_y_holds(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.SnapshotFault.snapshot_with_y_holds")
}
func TestLean_SnapshotFault_snapshot_with_y_by_theorem(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.SnapshotFault.snapshot_with_y_by_theorem")
}
func TestLean_SnapshotFault_snapshot_without_y_breaks(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.SnapshotFault.snapshot_without_y_breaks")
}
func TestLean_MergerHandOff_two_starts_owed(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.MergerHandOff.two_starts_owed")
}
func TestLean_MergerHandOff_two_starts_by_theorem(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.MergerHandOff.two_starts_by_theorem")
}
func TestLean_MergerHandOff_owed_beside_live_start(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.MergerHandOff.owed_beside_live_start")
}

var startAgentStep = leanlink.NewTheorems("../../lean", "Cores.Workflow.StartAgentStep",
	"Workflow.StartAgentStep.entered_quiet", "Workflow.StartAgentStep.entered_started",
	"Workflow.StartAgentStep.move_entry_keeps", "Workflow.StaleEntry.stale_entry_waiting_refused",
	"Workflow.StaleEntry.stale_entry_attestation_refused", "Workflow.StaleEntry.stale_entry_children_refused",
	"Workflow.StaleEntry.stale_entry_running_reowes")

func TestLean_StartAgentStep_entered_quiet(t *testing.T) {
	startAgentStep.Check(t, "Workflow.StartAgentStep.entered_quiet")
}
func TestLean_StartAgentStep_entered_started(t *testing.T) {
	startAgentStep.Check(t, "Workflow.StartAgentStep.entered_started")
}
func TestLean_StartAgentStep_move_entry_keeps(t *testing.T) {
	startAgentStep.Check(t, "Workflow.StartAgentStep.move_entry_keeps")
}
func TestLean_StaleEntry_stale_entry_waiting_refused(t *testing.T) {
	startAgentStep.Check(t, "Workflow.StaleEntry.stale_entry_waiting_refused")
}
func TestLean_StaleEntry_stale_entry_attestation_refused(t *testing.T) {
	startAgentStep.Check(t, "Workflow.StaleEntry.stale_entry_attestation_refused")
}
func TestLean_StaleEntry_stale_entry_children_refused(t *testing.T) {
	startAgentStep.Check(t, "Workflow.StaleEntry.stale_entry_children_refused")
}
func TestLean_StaleEntry_stale_entry_running_reowes(t *testing.T) {
	startAgentStep.Check(t, "Workflow.StaleEntry.stale_entry_running_reowes")
}

var staleEntryReowes = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.StaleEntryReowes",
	"Workflow.Faults.StaleEntryReowes.fires", "Workflow.Faults.StaleEntryReowes.refutes",
	"Workflow.Faults.StaleEntryReowes.control")

func TestLean_Faults_StaleEntryReowes_fires(t *testing.T) {
	staleEntryReowes.Check(t, "Workflow.Faults.StaleEntryReowes.fires")
}
func TestLean_Faults_StaleEntryReowes_refutes(t *testing.T) {
	staleEntryReowes.Check(t, "Workflow.Faults.StaleEntryReowes.refutes")
}
func TestLean_Faults_StaleEntryReowes_control(t *testing.T) {
	staleEntryReowes.Check(t, "Workflow.Faults.StaleEntryReowes.control")
}

var startAlwaysWaits = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.StartAlwaysWaits",
	"Workflow.Faults.StartAlwaysWaits.fires", "Workflow.Faults.StartAlwaysWaits.control",
	"Workflow.Faults.StartAlwaysWaits.refutes")

func TestLean_Faults_StartAlwaysWaits_fires(t *testing.T) {
	startAlwaysWaits.Check(t, "Workflow.Faults.StartAlwaysWaits.fires")
}
func TestLean_Faults_StartAlwaysWaits_control(t *testing.T) {
	startAlwaysWaits.Check(t, "Workflow.Faults.StartAlwaysWaits.control")
}
func TestLean_Faults_StartAlwaysWaits_refutes(t *testing.T) {
	startAlwaysWaits.Check(t, "Workflow.Faults.StartAlwaysWaits.refutes")
}

var startWhileBusy = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.StartWhileBusy",
	"Workflow.Faults.StartWhileBusy.fires", "Workflow.Faults.StartWhileBusy.control",
	"Workflow.Faults.StartWhileBusy.refutes")

func TestLean_Faults_StartWhileBusy_fires(t *testing.T) {
	startWhileBusy.Check(t, "Workflow.Faults.StartWhileBusy.fires")
}
func TestLean_Faults_StartWhileBusy_control(t *testing.T) {
	startWhileBusy.Check(t, "Workflow.Faults.StartWhileBusy.control")
}
func TestLean_Faults_StartWhileBusy_refutes(t *testing.T) {
	startWhileBusy.Check(t, "Workflow.Faults.StartWhileBusy.refutes")
}

var settleRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.SettleRules",
	"Workflow.settle_start_runs_end", "Workflow.settle_start_no_other_pass", "Workflow.settle_start_coverage",
	"Workflow.settle_start_gen0_coverage", "Workflow.SettleRules.runsEnded_endOverRuns", "Workflow.SettleRules.runOver_iff",
	"Workflow.SettleRules.rerun_run_kept")

func TestLean_settle_start_runs_end(t *testing.T) {
	settleRules.Check(t, "Workflow.settle_start_runs_end")
}
func TestLean_settle_start_no_other_pass(t *testing.T) {
	settleRules.Check(t, "Workflow.settle_start_no_other_pass")
}
func TestLean_settle_start_coverage(t *testing.T) {
	settleRules.Check(t, "Workflow.settle_start_coverage")
}
func TestLean_settle_start_gen0_coverage(t *testing.T) {
	settleRules.Check(t, "Workflow.settle_start_gen0_coverage")
}
func TestLean_SettleRules_runsEnded_endOverRuns(t *testing.T) {
	settleRules.Check(t, "Workflow.SettleRules.runsEnded_endOverRuns")
}
func TestLean_SettleRules_runOver_iff(t *testing.T) {
	settleRules.Check(t, "Workflow.SettleRules.runOver_iff")
}
func TestLean_SettleRules_rerun_run_kept(t *testing.T) {
	settleRules.Check(t, "Workflow.SettleRules.rerun_run_kept")
}

var rerunRunEnds = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RerunRunEnds",
	"Workflow.Faults.RerunRunEnds.fires", "Workflow.Faults.RerunRunEnds.refutes",
	"Workflow.Faults.RerunRunEnds.control", "Workflow.Faults.RerunRunEnds.control_here",
	"Workflow.Faults.RerunRunEnds.control_settle", "Workflow.Faults.RerunRunEnds.control_left")

func TestLean_Faults_RerunRunEnds_fires(t *testing.T) {
	rerunRunEnds.Check(t, "Workflow.Faults.RerunRunEnds.fires")
}
func TestLean_Faults_RerunRunEnds_refutes(t *testing.T) {
	rerunRunEnds.Check(t, "Workflow.Faults.RerunRunEnds.refutes")
}
func TestLean_Faults_RerunRunEnds_control(t *testing.T) {
	rerunRunEnds.Check(t, "Workflow.Faults.RerunRunEnds.control")
}
func TestLean_Faults_RerunRunEnds_control_here(t *testing.T) {
	rerunRunEnds.Check(t, "Workflow.Faults.RerunRunEnds.control_here")
}
func TestLean_Faults_RerunRunEnds_control_settle(t *testing.T) {
	rerunRunEnds.Check(t, "Workflow.Faults.RerunRunEnds.control_settle")
}
func TestLean_Faults_RerunRunEnds_control_left(t *testing.T) {
	rerunRunEnds.Check(t, "Workflow.Faults.RerunRunEnds.control_left")
}

var settlePasses = leanlink.NewTheorems("../../lean", "Cores.Workflow.SettlePasses",
	"Workflow.settle_passes", "Workflow.settle_passes_coverage")

func TestLean_settle_passes(t *testing.T) { settlePasses.Check(t, "Workflow.settle_passes") }
func TestLean_settle_passes_coverage(t *testing.T) {
	settlePasses.Check(t, "Workflow.settle_passes_coverage")
}

var settleStartOpens = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.SettleStartOpens",
	"Workflow.Faults.SettleStartOpens.refutes", "Workflow.Faults.SettleStartOpens.unchanged")

func TestLean_Faults_SettleStartOpens_refutes(t *testing.T) {
	settleStartOpens.Check(t, "Workflow.Faults.SettleStartOpens.refutes")
}
func TestLean_Faults_SettleStartOpens_unchanged(t *testing.T) {
	settleStartOpens.Check(t, "Workflow.Faults.SettleStartOpens.unchanged")
}

var runEndLeavesOwed = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RunEndLeavesOwed",
	"Workflow.Faults.RunEndLeavesOwed.refutes", "Workflow.Faults.RunEndLeavesOwed.unchanged")

func TestLean_Faults_RunEndLeavesOwed_refutes(t *testing.T) {
	runEndLeavesOwed.Check(t, "Workflow.Faults.RunEndLeavesOwed.refutes")
}
func TestLean_Faults_RunEndLeavesOwed_unchanged(t *testing.T) {
	runEndLeavesOwed.Check(t, "Workflow.Faults.RunEndLeavesOwed.unchanged")
}

var awaitAgentAgain = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.AwaitAgentAgain",
	"Workflow.Faults.AwaitAgentAgain.refutes", "Workflow.Faults.AwaitAgentAgain.unchanged")

func TestLean_Faults_AwaitAgentAgain_refutes(t *testing.T) {
	awaitAgentAgain.Check(t, "Workflow.Faults.AwaitAgentAgain.refutes")
}
func TestLean_Faults_AwaitAgentAgain_unchanged(t *testing.T) {
	awaitAgentAgain.Check(t, "Workflow.Faults.AwaitAgentAgain.unchanged")
}

var settleStartRetro = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.SettleStartRetro",
	"Workflow.Faults.SettleStartRetro.refutes")

func TestLean_Faults_SettleStartRetro_refutes(t *testing.T) {
	settleStartRetro.Check(t, "Workflow.Faults.SettleStartRetro.refutes")
}

var runEndOwnEnds = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RunEndOwnEnds",
	"Workflow.Faults.RunEndOwnEnds.refutes")

func TestLean_Faults_RunEndOwnEnds_refutes(t *testing.T) {
	runEndOwnEnds.Check(t, "Workflow.Faults.RunEndOwnEnds.refutes")
}

var settleReleaseFirst = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.SettleReleaseFirst",
	"Workflow.Faults.SettleReleaseFirst.refutes")

func TestLean_Faults_SettleReleaseFirst_refutes(t *testing.T) {
	settleReleaseFirst.Check(t, "Workflow.Faults.SettleReleaseFirst.refutes")
}

var c5SettleRunEnd = leanlink.NewTheorems("../../lean", "Cores.Workflow.C5Settle",
	"Workflow.settle_run_end_owes", "Workflow.settle_run_end_coverage", "Workflow.AddsOwes.settleAttestations",
	"Workflow.AddsOwes.releaseHeldRetro", "Workflow.AddsOwes.joinCarried")

func TestLean_settle_run_end_owes(t *testing.T) {
	c5SettleRunEnd.Check(t, "Workflow.settle_run_end_owes")
}
func TestLean_settle_run_end_coverage(t *testing.T) {
	c5SettleRunEnd.Check(t, "Workflow.settle_run_end_coverage")
}
func TestLean_AddsOwes_settleAttestations(t *testing.T) {
	c5SettleRunEnd.Check(t, "Workflow.AddsOwes.settleAttestations")
}
func TestLean_AddsOwes_releaseHeldRetro(t *testing.T) {
	c5SettleRunEnd.Check(t, "Workflow.AddsOwes.releaseHeldRetro")
}
func TestLean_AddsOwes_joinCarried(t *testing.T) {
	c5SettleRunEnd.Check(t, "Workflow.AddsOwes.joinCarried")
}

var releaseKeepsOwed = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReleaseKeepsOwed",
	"Workflow.Faults.ReleaseKeepsOwed.refutes", "Workflow.Faults.ReleaseKeepsOwed.unchanged")

func TestLean_Faults_ReleaseKeepsOwed_refutes(t *testing.T) {
	releaseKeepsOwed.Check(t, "Workflow.Faults.ReleaseKeepsOwed.refutes")
}
func TestLean_Faults_ReleaseKeepsOwed_unchanged(t *testing.T) {
	releaseKeepsOwed.Check(t, "Workflow.Faults.ReleaseKeepsOwed.unchanged")
}

var awaitAgentRepeat = leanlink.NewTheorems("../../lean", "Cores.Workflow.AwaitAgentRepeat",
	"Workflow.await_agent_again_changes_nothing", "Workflow.await_agent_again_takes_at_episode0",
	"Workflow.await_agent_twice_coverage")

func TestLean_await_agent_again_changes_nothing(t *testing.T) {
	awaitAgentRepeat.Check(t, "Workflow.await_agent_again_changes_nothing")
}
func TestLean_await_agent_again_takes_at_episode0(t *testing.T) {
	awaitAgentRepeat.Check(t, "Workflow.await_agent_again_takes_at_episode0")
}
func TestLean_await_agent_twice_coverage(t *testing.T) {
	awaitAgentRepeat.Check(t, "Workflow.await_agent_twice_coverage")
}

var awaitAgentRetakes = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.AwaitAgentRetakes",
	"Workflow.Faults.AwaitAgentRetakes.refutes")

func TestLean_Faults_AwaitAgentRetakes_refutes(t *testing.T) {
	awaitAgentRetakes.Check(t, "Workflow.Faults.AwaitAgentRetakes.refutes")
}

var settleAttest = leanlink.NewTheorems("../../lean", "Cores.Workflow.SettleAttest",
	"Workflow.settle_moves", "Workflow.settle_moves_rule_coverage", "Workflow.SettleAttest.settle_chain",
	"Workflow.SettleAttest.chain_left", "Workflow.SettleAttest.gateOpensAt_iff", "Workflow.SettleAttest.moveOn_other",
	"Workflow.SettleAttest.before_first_step_not_rejoined", "Workflow.SettleAttest.step_before_first_step")

func TestLean_SettleAttest_settle_chain(t *testing.T) {
	settleAttest.Check(t, "Workflow.SettleAttest.settle_chain")
}
func TestLean_SettleAttest_chain_left(t *testing.T) {
	settleAttest.Check(t, "Workflow.SettleAttest.chain_left")
}
func TestLean_SettleAttest_gateOpensAt_iff(t *testing.T) {
	settleAttest.Check(t, "Workflow.SettleAttest.gateOpensAt_iff")
}
func TestLean_SettleAttest_moveOn_other(t *testing.T) {
	settleAttest.Check(t, "Workflow.SettleAttest.moveOn_other")
}
func TestLean_SettleAttest_before_first_step_not_rejoined(t *testing.T) {
	settleAttest.Check(t, "Workflow.SettleAttest.before_first_step_not_rejoined")
}
func TestLean_SettleAttest_step_before_first_step(t *testing.T) {
	settleAttest.Check(t, "Workflow.SettleAttest.step_before_first_step")
}

var firstStartRejoin = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.FirstStartRejoin",
	"Workflow.Faults.FirstStartRejoin.waits", "Workflow.Faults.FirstStartRejoin.refutes",
	"Workflow.Faults.FirstStartRejoin.control")

func TestLean_Faults_FirstStartRejoin_waits(t *testing.T) {
	firstStartRejoin.Check(t, "Workflow.Faults.FirstStartRejoin.waits")
}
func TestLean_Faults_FirstStartRejoin_refutes(t *testing.T) {
	firstStartRejoin.Check(t, "Workflow.Faults.FirstStartRejoin.refutes")
}
func TestLean_Faults_FirstStartRejoin_control(t *testing.T) {
	firstStartRejoin.Check(t, "Workflow.Faults.FirstStartRejoin.control")
}

func TestLean_settle_moves(t *testing.T) { settleAttest.Check(t, "Workflow.settle_moves") }
func TestLean_settle_moves_rule_coverage(t *testing.T) {
	settleAttest.Check(t, "Workflow.settle_moves_rule_coverage")
}

var settlePassesIdentity = leanlink.NewTheorems("../../lean", "Cores.Workflow.SettlePasses",
	"Workflow.SettlePasses.identity_does_not_settle")

func TestLean_SettlePasses_identity_does_not_settle(t *testing.T) {
	settlePassesIdentity.Check(t, "Workflow.SettlePasses.identity_does_not_settle")
}

var settleLeavesComplete = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.SettleLeavesComplete",
	"Workflow.Faults.SettleLeavesComplete.refutes")

func TestLean_Faults_SettleLeavesComplete_refutes(t *testing.T) {
	settleLeavesComplete.Check(t, "Workflow.Faults.SettleLeavesComplete.refutes")
}

var settleGateFaults = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.SettleGateFaults",
	"Workflow.Faults.SettleGateFaults.holdsOpen_refuted", "Workflow.Faults.SettleGateFaults.ignoresGate_refuted",
	"Workflow.Faults.SettleGateFaults.endsInPlace_refuted")

func TestLean_Faults_SettleGateFaults_holdsOpen_refuted(t *testing.T) {
	settleGateFaults.Check(t, "Workflow.Faults.SettleGateFaults.holdsOpen_refuted")
}
func TestLean_Faults_SettleGateFaults_ignoresGate_refuted(t *testing.T) {
	settleGateFaults.Check(t, "Workflow.Faults.SettleGateFaults.ignoresGate_refuted")
}
func TestLean_Faults_SettleGateFaults_endsInPlace_refuted(t *testing.T) {
	settleGateFaults.Check(t, "Workflow.Faults.SettleGateFaults.endsInPlace_refuted")
}

var stationaryMove = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.StationaryMove",
	"ReviewStationaryMove.stationary_is_not_a_settle",
	"ReviewStationaryMove.actual_move_changes_task_but_admitted_output_does_not")

func TestLean_ReviewStationaryMove_stationary_is_not_a_settle(t *testing.T) {
	stationaryMove.Check(t, "ReviewStationaryMove.stationary_is_not_a_settle")
}
func TestLean_ReviewStationaryMove_actual_move_changes_task(t *testing.T) {
	stationaryMove.Check(t, "ReviewStationaryMove.actual_move_changes_task_but_admitted_output_does_not")
}

var proofsSettleFrame = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProofsSettle",
	"Workflow.settle_moves_frame")

func TestLean_settle_moves_frame(t *testing.T) {
	proofsSettleFrame.Check(t, "Workflow.settle_moves_frame")
}

var roundRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.RoundRules",
	"Workflow.RoundRules.reviewRound_rule", "Workflow.RoundRules.pullRound_rule",
	"Workflow.RoundRules.mergeOutcomeOf_eq", "Workflow.RoundRules.drafts_decide_nothing",
	"Workflow.RoundRules.drafts_alone_judge_nothing", "Workflow.RoundRules.round_names_only_own")

func TestLean_RoundRules_reviewRound_rule(t *testing.T) {
	roundRules.Check(t, "Workflow.RoundRules.reviewRound_rule")
}
func TestLean_RoundRules_pullRound_rule(t *testing.T) {
	roundRules.Check(t, "Workflow.RoundRules.pullRound_rule")
}
func TestLean_RoundRules_mergeOutcomeOf_eq(t *testing.T) {
	roundRules.Check(t, "Workflow.RoundRules.mergeOutcomeOf_eq")
}
func TestLean_RoundRules_drafts_decide_nothing(t *testing.T) {
	roundRules.Check(t, "Workflow.RoundRules.drafts_decide_nothing")
}
func TestLean_RoundRules_drafts_alone_judge_nothing(t *testing.T) {
	roundRules.Check(t, "Workflow.RoundRules.drafts_alone_judge_nothing")
}
func TestLean_RoundRules_round_names_only_own(t *testing.T) {
	roundRules.Check(t, "Workflow.RoundRules.round_names_only_own")
}

var reviewCompletion = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.Round",
	"Workflow.Witnesses.Round.github_review_inert",
	"Workflow.Witnesses.Round.forward_restores_completed_approval",
	"Workflow.Witnesses.Round.recovery_requires_completion",
	"Workflow.Witnesses.Round.forward_skips_final_reviewer",
	"Workflow.Witnesses.Round.settled_binding_requires_completion",
	"Workflow.Witnesses.Round.on_main_rejoin_needs_revocation",
	"Workflow.Witnesses.Round.all_failures_rejoin_refuted",
	"Workflow.Witnesses.Round.first_verdict_stands", "Workflow.Witnesses.Round.replaces_verdicts_refuted",
	"Workflow.Witnesses.Round.final_heads_checked", "Workflow.Witnesses.Round.checks_open_only_refuted",
	"Workflow.Witnesses.Round.failure_returns_before_review", "Workflow.Witnesses.Round.returns_before_merge_refuted",
	"Workflow.Witnesses.Round.unbacked_approval_cleared", "Workflow.Witnesses.Round.keeps_unbacked_approval_refuted")

func TestLean_ReviewCompletion_gitHubInert(t *testing.T) {
	reviewCompletion.Check(t, "Workflow.Witnesses.Round.github_review_inert")
}

func TestLean_ReviewCompletion_forwardRestores(t *testing.T) {
	reviewCompletion.Check(t, "Workflow.Witnesses.Round.forward_restores_completed_approval")
}

func TestLean_ReviewCompletion_requiresCompletion(t *testing.T) {
	reviewCompletion.Check(t, "Workflow.Witnesses.Round.recovery_requires_completion")
}

func TestLean_ReviewCompletion_skipsFinalReviewer(t *testing.T) {
	reviewCompletion.Check(t, "Workflow.Witnesses.Round.forward_skips_final_reviewer")
}

func TestLean_ReviewCompletion_bindingNeedsCurrentCompletion(t *testing.T) {
	reviewCompletion.Check(t, "Workflow.Witnesses.Round.settled_binding_requires_completion")
}

func TestLean_ReviewCompletion_onMainRejoinNeedsRevocation(t *testing.T) {
	reviewCompletion.Check(t, "Workflow.Witnesses.Round.on_main_rejoin_needs_revocation")
}

func TestLean_ReviewCompletion_allFailuresRejoinRefuted(t *testing.T) {
	reviewCompletion.Check(t, "Workflow.Witnesses.Round.all_failures_rejoin_refuted")
}

var reviewReturnControls = [...]string{
	"saved_vote_queues_only_reviewer", "wrong_review_role_refuted", "second_review_rerun_refuted",
	"review_rerun_off_merge_refuted", "saved_vote_refutes_no_reruns",
	"return_queues_only_at_merge", "return_to_merge_refutes_empty", "return_wrong_role_refuted",
	"return_second_rerun_refuted", "return_rerun_off_merge_refuted",
	"linked_completion_uses_launch", "missing_snapshot_plant_refuted", "moved_link_plant_refuted",
	"rerun_records_evidence_at_review", "rerun_evidence_at_merge_refuted",
	"rerun_approval_reads_review_site", "ordinary_approval_reads_task_site",
	"expiry_tells_without_settling", "expired_observation_plant_refuted",
	"sibling_recovery_keeps_approval", "sibling_rebinding_refuted",
	"verification_holds_review", "old_standing_guard_tells_stuck", "verification_guard_plant_refuted",
	"owner_recovery_holds_at_merge", "ordinary_recovery_owes_reviewer",
	"old_owner_recovery_queues", "owner_recovery_plant_refuted",
	"carry_clears_only_for_unavailable", "checked_owner_recovery_changes_old_mark", "broad_recovery_clear_plant_refuted",
	"raw_review_return_uses_rerun_place", "review_return_does_not_use_merge_place",
	"deferred_recovery_queues_at_merge", "early_deferred_recovery_plant_refuted",
}

var reviewReturnProofs = func() *leanlink.Theorems {
	names := make([]string, len(reviewReturnControls))
	for i, name := range reviewReturnControls {
		names[i] = "Workflow.Witnesses.Round." + name
	}
	return leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.Round", names...)
}()

func TestLean_ReviewReturnControls(t *testing.T) {
	for _, name := range reviewReturnControls {
		t.Run(name, func(t *testing.T) {
			reviewReturnProofs.Check(t, "Workflow.Witnesses.Round."+name)
		})
	}
}

func TestLean_ReviewCompletion_firstVerdictStands(t *testing.T) {
	reviewCompletion.Check(t, "Workflow.Witnesses.Round.first_verdict_stands")
}

func TestLean_ReviewCompletion_replacesVerdictsRefuted(t *testing.T) {
	reviewCompletion.Check(t, "Workflow.Witnesses.Round.replaces_verdicts_refuted")
}

func TestLean_ReviewCompletion_finalHeadsChecked(t *testing.T) {
	reviewCompletion.Check(t, "Workflow.Witnesses.Round.final_heads_checked")
}

func TestLean_ReviewCompletion_checksOpenOnlyRefuted(t *testing.T) {
	reviewCompletion.Check(t, "Workflow.Witnesses.Round.checks_open_only_refuted")
}

func TestLean_ReviewCompletion_failureReturnsBeforeReview(t *testing.T) {
	reviewCompletion.Check(t, "Workflow.Witnesses.Round.failure_returns_before_review")
}

func TestLean_ReviewCompletion_returnsBeforeMergeRefuted(t *testing.T) {
	reviewCompletion.Check(t, "Workflow.Witnesses.Round.returns_before_merge_refuted")
}

func TestLean_ReviewCompletion_unbackedApprovalCleared(t *testing.T) {
	reviewCompletion.Check(t, "Workflow.Witnesses.Round.unbacked_approval_cleared")
}

func TestLean_ReviewCompletion_keepsUnbackedApprovalRefuted(t *testing.T) {
	reviewCompletion.Check(t, "Workflow.Witnesses.Round.keeps_unbacked_approval_refuted")
}

var attestRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.AttestRules",
	"Workflow.AttestRules.attestationOf_code", "Workflow.AttestRules.report_rule",
	"Workflow.AttestRules.report_names")

func TestLean_AttestRules_attestationOf_code(t *testing.T) {
	attestRules.Check(t, "Workflow.AttestRules.attestationOf_code")
}
func TestLean_AttestRules_report_rule(t *testing.T) {
	attestRules.Check(t, "Workflow.AttestRules.report_rule")
}
func TestLean_AttestRules_report_names(t *testing.T) {
	attestRules.Check(t, "Workflow.AttestRules.report_names")
}

var proofsBaseAttest = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProofsBase",
	"Workflow.attestationRefused_copy")

func TestLean_attestationRefused_copy(t *testing.T) {
	proofsBaseAttest.Check(t, "Workflow.attestationRefused_copy")
}

var attestNamesOnly = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.AttestNamesOnly",
	"Workflow.Faults.AttestNamesOnly.refutes", "Workflow.Faults.AttestNamesOnly.controls")

func TestLean_Faults_AttestNamesOnly_refutes(t *testing.T) {
	attestNamesOnly.Check(t, "Workflow.Faults.AttestNamesOnly.refutes")
}
func TestLean_Faults_AttestNamesOnly_controls(t *testing.T) {
	attestNamesOnly.Check(t, "Workflow.Faults.AttestNamesOnly.controls")
}

var roundStuckOpened = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RoundStuckOpened",
	"Workflow.Faults.RoundStuckOpened.refutes", "Workflow.Faults.RoundStuckOpened.controls")

func TestLean_Faults_RoundStuckOpened_refutes(t *testing.T) {
	roundStuckOpened.Check(t, "Workflow.Faults.RoundStuckOpened.refutes")
}
func TestLean_Faults_RoundStuckOpened_controls(t *testing.T) {
	roundStuckOpened.Check(t, "Workflow.Faults.RoundStuckOpened.controls")
}

var witnessesDraftLinked = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.DraftLinked",
	"Workflow.Witnesses.DraftLinked.no_linked_moves", "Workflow.Witnesses.DraftLinked.draft_linked_moves",
	"Workflow.Witnesses.DraftLinked.ready_linked_stuck",
	"Workflow.Witnesses.DraftLinked.merge_state_names_byMergeState",
	"Workflow.Witnesses.DraftLinked.other_cause_names_it")

func TestLean_Witnesses_DraftLinked_no_linked_moves(t *testing.T) {
	witnessesDraftLinked.Check(t, "Workflow.Witnesses.DraftLinked.no_linked_moves")
}
func TestLean_Witnesses_DraftLinked_draft_linked_moves(t *testing.T) {
	witnessesDraftLinked.Check(t, "Workflow.Witnesses.DraftLinked.draft_linked_moves")
}
func TestLean_Witnesses_DraftLinked_ready_linked_stuck(t *testing.T) {
	witnessesDraftLinked.Check(t, "Workflow.Witnesses.DraftLinked.ready_linked_stuck")
}
func TestLean_Witnesses_DraftLinked_merge_state_names_byMergeState(t *testing.T) {
	witnessesDraftLinked.Check(t, "Workflow.Witnesses.DraftLinked.merge_state_names_byMergeState")
}
func TestLean_Witnesses_DraftLinked_other_cause_names_it(t *testing.T) {
	witnessesDraftLinked.Check(t, "Workflow.Witnesses.DraftLinked.other_cause_names_it")
}

var draftJudged = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.DraftJudged",
	"Workflow.Faults.DraftJudged.control", "Workflow.Faults.DraftJudged.refutes",
	"Workflow.Faults.DraftJudged.refutes_decides")

func TestLean_Faults_DraftJudged_control(t *testing.T) {
	draftJudged.Check(t, "Workflow.Faults.DraftJudged.control")
}
func TestLean_Faults_DraftJudged_refutes(t *testing.T) {
	draftJudged.Check(t, "Workflow.Faults.DraftJudged.refutes")
}
func TestLean_Faults_DraftJudged_refutes_decides(t *testing.T) {
	draftJudged.Check(t, "Workflow.Faults.DraftJudged.refutes_decides")
}

var saStartAgentMove = leanlink.NewTheorems("../../lean", "Cores.Workflow.StartAgentMove",
	"Workflow.waitAttestation_keeps", "Workflow.moveOn_keeps", "Workflow.returnInput_keeps", "Workflow.returnInputs_keeps", "Workflow.returnAttested_keeps", "Workflow.returnWork_keeps", "Workflow.settleRound_keeps")

func TestLean_waitAttestation_keeps(t *testing.T) {
	saStartAgentMove.Check(t, "Workflow.waitAttestation_keeps")
}

func TestLean_moveOn_keeps(t *testing.T) {
	saStartAgentMove.Check(t, "Workflow.moveOn_keeps")
}

func TestLean_returnInput_keeps(t *testing.T) {
	saStartAgentMove.Check(t, "Workflow.returnInput_keeps")
}

func TestLean_returnInputs_keeps(t *testing.T) {
	saStartAgentMove.Check(t, "Workflow.returnInputs_keeps")
}

func TestLean_returnAttested_keeps(t *testing.T) {
	saStartAgentMove.Check(t, "Workflow.returnAttested_keeps")
}

func TestLean_returnWork_keeps(t *testing.T) {
	saStartAgentMove.Check(t, "Workflow.returnWork_keeps")
}

func TestLean_settleRound_keeps(t *testing.T) {
	saStartAgentMove.Check(t, "Workflow.settleRound_keeps")
}

var saStartAgentSettle = leanlink.NewTheorems("../../lean", "Cores.Workflow.StartAgentSettle",
	"Workflow.settleAttestations_keeps", "Workflow.settle_keeps", "Workflow.settleStart_keeps")

func TestLean_settleAttestations_keeps(t *testing.T) {
	saStartAgentSettle.Check(t, "Workflow.settleAttestations_keeps")
}

func TestLean_settle_keeps(t *testing.T) {
	saStartAgentSettle.Check(t, "Workflow.settle_keeps")
}

func TestLean_settleStart_keeps(t *testing.T) {
	saStartAgentSettle.Check(t, "Workflow.settleStart_keeps")
}

var saStartAgentRelease = leanlink.NewTheorems("../../lean", "Cores.Workflow.StartAgentRelease",
	"Workflow.delivered_keeps", "Workflow.agentAvailable_keeps", "Workflow.pullRequest_keeps")

func TestLean_delivered_keeps(t *testing.T) {
	saStartAgentRelease.Check(t, "Workflow.delivered_keeps")
}

func TestLean_agentAvailable_keeps(t *testing.T) {
	saStartAgentRelease.Check(t, "Workflow.agentAvailable_keeps")
}

func TestLean_pullRequest_keeps(t *testing.T) {
	saStartAgentRelease.Check(t, "Workflow.pullRequest_keeps")
}

var saStartAgentReport = leanlink.NewTheorems("../../lean", "Cores.Workflow.StartAgentReport",
	"Workflow.report_keeps")

func TestLean_report_keeps(t *testing.T) {
	saStartAgentReport.Check(t, "Workflow.report_keeps")
}

var saStartAgentWhole = leanlink.NewTheorems("../../lean", "Cores.Workflow.StartAgentWhole",
	"Workflow.step_keeps_inv", "Workflow.step_keeps_one_live_start", "Workflow.run_keeps_one_live_start", "Workflow.awaitAgent_keeps")

func TestLean_step_keeps_inv(t *testing.T) {
	saStartAgentWhole.Check(t, "Workflow.step_keeps_inv")
}

func TestLean_step_keeps_one_live_start(t *testing.T) {
	saStartAgentWhole.Check(t, "Workflow.step_keeps_one_live_start")
}

func TestLean_run_keeps_one_live_start(t *testing.T) {
	saStartAgentWhole.Check(t, "Workflow.run_keeps_one_live_start")
}

func TestLean_awaitAgent_keeps(t *testing.T) {
	saStartAgentWhole.Check(t, "Workflow.awaitAgent_keeps")
}

var saAttestWaitKeepsOwed = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.AttestWaitKeepsOwed",
	"Workflow.Faults.AttestWaitKeepsOwed.wait_refutes", "Workflow.Faults.AttestWaitKeepsOwed.moveOn_refutes", "Workflow.Faults.AttestWaitKeepsOwed.pullRequest_refutes", "Workflow.Faults.AttestWaitKeepsOwed.report_reaches_wait", "Workflow.Faults.AttestWaitKeepsOwed.wait_control", "Workflow.Faults.AttestWaitKeepsOwed.moveOn_control", "Workflow.Faults.AttestWaitKeepsOwed.pullRequest_control", "Workflow.Faults.AttestWaitKeepsOwed.moveOn_fixed_control", "Workflow.Faults.AttestWaitKeepsOwed.pullRequest_fixed_control", "Workflow.Faults.AttestWaitKeepsOwed.report_fixed_control")

func TestLean_Faults_AttestWaitKeepsOwed_wait_refutes(t *testing.T) {
	saAttestWaitKeepsOwed.Check(t, "Workflow.Faults.AttestWaitKeepsOwed.wait_refutes")
}

func TestLean_Faults_AttestWaitKeepsOwed_moveOn_refutes(t *testing.T) {
	saAttestWaitKeepsOwed.Check(t, "Workflow.Faults.AttestWaitKeepsOwed.moveOn_refutes")
}

func TestLean_Faults_AttestWaitKeepsOwed_pullRequest_refutes(t *testing.T) {
	saAttestWaitKeepsOwed.Check(t, "Workflow.Faults.AttestWaitKeepsOwed.pullRequest_refutes")
}

func TestLean_Faults_AttestWaitKeepsOwed_report_reaches_wait(t *testing.T) {
	saAttestWaitKeepsOwed.Check(t, "Workflow.Faults.AttestWaitKeepsOwed.report_reaches_wait")
}

func TestLean_Faults_AttestWaitKeepsOwed_wait_control(t *testing.T) {
	saAttestWaitKeepsOwed.Check(t, "Workflow.Faults.AttestWaitKeepsOwed.wait_control")
}

func TestLean_Faults_AttestWaitKeepsOwed_moveOn_control(t *testing.T) {
	saAttestWaitKeepsOwed.Check(t, "Workflow.Faults.AttestWaitKeepsOwed.moveOn_control")
}

func TestLean_Faults_AttestWaitKeepsOwed_pullRequest_control(t *testing.T) {
	saAttestWaitKeepsOwed.Check(t, "Workflow.Faults.AttestWaitKeepsOwed.pullRequest_control")
}

func TestLean_Faults_AttestWaitKeepsOwed_moveOn_fixed_control(t *testing.T) {
	saAttestWaitKeepsOwed.Check(t, "Workflow.Faults.AttestWaitKeepsOwed.moveOn_fixed_control")
}

func TestLean_Faults_AttestWaitKeepsOwed_pullRequest_fixed_control(t *testing.T) {
	saAttestWaitKeepsOwed.Check(t, "Workflow.Faults.AttestWaitKeepsOwed.pullRequest_fixed_control")
}

func TestLean_Faults_AttestWaitKeepsOwed_report_fixed_control(t *testing.T) {
	saAttestWaitKeepsOwed.Check(t, "Workflow.Faults.AttestWaitKeepsOwed.report_fixed_control")
}

var saStartRunFrame = leanlink.NewTheorems("../../lean", "Cores.Workflow.StartRunFrame",
	"Workflow.step_runs_sublist", "Workflow.step_keeps_open_runs_apart", "Workflow.run_keeps_open_runs_apart")

func TestLean_step_runs_sublist(t *testing.T) { saStartRunFrame.Check(t, "Workflow.step_runs_sublist") }
func TestLean_step_keeps_open_runs_apart(t *testing.T) {
	saStartRunFrame.Check(t, "Workflow.step_keeps_open_runs_apart")
}
func TestLean_run_keeps_open_runs_apart(t *testing.T) {
	saStartRunFrame.Check(t, "Workflow.run_keeps_open_runs_apart")
}

var saStartRunOnce = leanlink.NewTheorems("../../lean", "Cores.Workflow.StartRunOnce",
	"Workflow.handoff_opens_one_run", "Workflow.settle_start_clears", "Workflow.settle_start_ends_none",
	"Workflow.handoff_one_run", "Workflow.PromotionStart.starts_once", "Workflow.CallerRunFault.caller_run_breaks",
	"Workflow.CallerRunFault.handoff_needs_the_contract", "Workflow.CallerRunFault.unopened_holds",
	"Workflow.CallerRunFault.unopened_by_theorem")

func TestLean_handoff_opens_one_run(t *testing.T) {
	saStartRunOnce.Check(t, "Workflow.handoff_opens_one_run")
}
func TestLean_settle_start_clears(t *testing.T) {
	saStartRunOnce.Check(t, "Workflow.settle_start_clears")
}
func TestLean_settle_start_ends_none(t *testing.T) {
	saStartRunOnce.Check(t, "Workflow.settle_start_ends_none")
}
func TestLean_handoff_one_run(t *testing.T) { saStartRunOnce.Check(t, "Workflow.handoff_one_run") }
func TestLean_PromotionStart_starts_once(t *testing.T) {
	saStartRunOnce.Check(t, "Workflow.PromotionStart.starts_once")
}
func TestLean_CallerRunFault_caller_run_breaks(t *testing.T) {
	saStartRunOnce.Check(t, "Workflow.CallerRunFault.caller_run_breaks")
}
func TestLean_CallerRunFault_handoff_needs_the_contract(t *testing.T) {
	saStartRunOnce.Check(t, "Workflow.CallerRunFault.handoff_needs_the_contract")
}
func TestLean_CallerRunFault_unopened_holds(t *testing.T) {
	saStartRunOnce.Check(t, "Workflow.CallerRunFault.unopened_holds")
}
func TestLean_CallerRunFault_unopened_by_theorem(t *testing.T) {
	saStartRunOnce.Check(t, "Workflow.CallerRunFault.unopened_by_theorem")
}

var saHandOffOpensRun = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.HandOffOpensRun",
	"Workflow.Faults.HandOffOpensRun.fires", "Workflow.Faults.HandOffOpensRun.refutes",
	"Workflow.Faults.HandOffOpensRun.control", "Workflow.Faults.HandOffOpensRun.control_here")

func TestLean_Faults_HandOffOpensRun_fires(t *testing.T) {
	saHandOffOpensRun.Check(t, "Workflow.Faults.HandOffOpensRun.fires")
}
func TestLean_Faults_HandOffOpensRun_refutes(t *testing.T) {
	saHandOffOpensRun.Check(t, "Workflow.Faults.HandOffOpensRun.refutes")
}
func TestLean_Faults_HandOffOpensRun_control(t *testing.T) {
	saHandOffOpensRun.Check(t, "Workflow.Faults.HandOffOpensRun.control")
}
func TestLean_Faults_HandOffOpensRun_control_here(t *testing.T) {
	saHandOffOpensRun.Check(t, "Workflow.Faults.HandOffOpensRun.control_here")
}

var saSettleRerun = leanlink.NewTheorems("../../lean", "Cores.Workflow.SettleRerun",
	"Workflow.settle_start_keeps_rerun_owed", "Workflow.settle_rerun_keeps_owe", "Workflow.RelaunchSplit.contract",
	"Workflow.RelaunchSplit.keeps_the_owed_start")

func TestLean_settle_start_keeps_rerun_owed(t *testing.T) {
	saSettleRerun.Check(t, "Workflow.settle_start_keeps_rerun_owed")
}
func TestLean_settle_rerun_keeps_owe(t *testing.T) {
	saSettleRerun.Check(t, "Workflow.settle_rerun_keeps_owe")
}
func TestLean_RelaunchSplit_contract(t *testing.T) {
	saSettleRerun.Check(t, "Workflow.RelaunchSplit.contract")
}
func TestLean_RelaunchSplit_keeps_the_owed_start(t *testing.T) {
	saSettleRerun.Check(t, "Workflow.RelaunchSplit.keeps_the_owed_start")
}

var saRerunWithdrawsOwe = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RerunWithdrawsOwe",
	"Workflow.Faults.RerunWithdrawsOwe.fires", "Workflow.Faults.RerunWithdrawsOwe.refutes",
	"Workflow.Faults.RerunWithdrawsOwe.control", "Workflow.Faults.RerunWithdrawsOwe.control_here")

func TestLean_Faults_RerunWithdrawsOwe_fires(t *testing.T) {
	saRerunWithdrawsOwe.Check(t, "Workflow.Faults.RerunWithdrawsOwe.fires")
}
func TestLean_Faults_RerunWithdrawsOwe_refutes(t *testing.T) {
	saRerunWithdrawsOwe.Check(t, "Workflow.Faults.RerunWithdrawsOwe.refutes")
}
func TestLean_Faults_RerunWithdrawsOwe_control(t *testing.T) {
	saRerunWithdrawsOwe.Check(t, "Workflow.Faults.RerunWithdrawsOwe.control")
}
func TestLean_Faults_RerunWithdrawsOwe_control_here(t *testing.T) {
	saRerunWithdrawsOwe.Check(t, "Workflow.Faults.RerunWithdrawsOwe.control_here")
}

var saMergedNeverBackStep = leanlink.NewTheorems("../../lean", "Cores.Workflow.MergedNeverBackStep",
	"Workflow.step_merged_never_back", "Workflow.run_merged_never_back",
	"Workflow.step_flag_at_loaded_head", "Workflow.run_flag_at_loaded_head", "Workflow.run_merged_stays")

func TestLean_step_merged_never_back(t *testing.T) {
	saMergedNeverBackStep.Check(t, "Workflow.step_merged_never_back")
}
func TestLean_run_merged_never_back(t *testing.T) {
	saMergedNeverBackStep.Check(t, "Workflow.run_merged_never_back")
}
func TestLean_step_flag_at_loaded_head(t *testing.T) {
	saMergedNeverBackStep.Check(t, "Workflow.step_flag_at_loaded_head")
}
func TestLean_run_flag_at_loaded_head(t *testing.T) {
	saMergedNeverBackStep.Check(t, "Workflow.run_flag_at_loaded_head")
}
func TestLean_run_merged_stays(t *testing.T) {
	saMergedNeverBackStep.Check(t, "Workflow.run_merged_stays")
}

var saFlagOutlivesHead = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.FlagOutlivesHead",
	"Workflow.Faults.FlagOutlivesHead.copy_rule", "Workflow.Faults.FlagOutlivesHead.fires",
	"Workflow.Faults.FlagOutlivesHead.controls", "Workflow.Faults.FlagOutlivesHead.refutes")

func TestLean_Faults_FlagOutlivesHead_copy_rule(t *testing.T) {
	saFlagOutlivesHead.Check(t, "Workflow.Faults.FlagOutlivesHead.copy_rule")
}
func TestLean_Faults_FlagOutlivesHead_fires(t *testing.T) {
	saFlagOutlivesHead.Check(t, "Workflow.Faults.FlagOutlivesHead.fires")
}
func TestLean_Faults_FlagOutlivesHead_controls(t *testing.T) {
	saFlagOutlivesHead.Check(t, "Workflow.Faults.FlagOutlivesHead.controls")
}
func TestLean_Faults_FlagOutlivesHead_refutes(t *testing.T) {
	saFlagOutlivesHead.Check(t, "Workflow.Faults.FlagOutlivesHead.refutes")
}

var saMergedSentBack = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.MergedSentBack",
	"Workflow.Faults.MergedSentBack.returns_fires", "Workflow.Faults.MergedSentBack.returns_refuted",
	"Workflow.Faults.MergedSentBack.copy_keeps_own", "Workflow.Faults.MergedSentBack.rejoins_control",
	"Workflow.Faults.MergedSentBack.drops_fires", "Workflow.Faults.MergedSentBack.drops_refuted",
	"Workflow.Faults.MergedSentBack.copy_refuses_main", "Workflow.Faults.MergedSentBack.control",
	"Workflow.Faults.MergedSentBack.outside_fires", "Workflow.Faults.MergedSentBack.outside_refuted",
	"Workflow.Faults.MergedSentBack.copy_keeps_outside")

func TestLean_Faults_MergedSentBack_returns_fires(t *testing.T) {
	saMergedSentBack.Check(t, "Workflow.Faults.MergedSentBack.returns_fires")
}
func TestLean_Faults_MergedSentBack_returns_refuted(t *testing.T) {
	saMergedSentBack.Check(t, "Workflow.Faults.MergedSentBack.returns_refuted")
}
func TestLean_Faults_MergedSentBack_copy_keeps_own(t *testing.T) {
	saMergedSentBack.Check(t, "Workflow.Faults.MergedSentBack.copy_keeps_own")
}
func TestLean_Faults_MergedSentBack_rejoins_control(t *testing.T) {
	saMergedSentBack.Check(t, "Workflow.Faults.MergedSentBack.rejoins_control")
}

var saOnMainRejoin = leanlink.NewTheorems("../../lean", "Cores.Workflow.OnMainRejoin",
	"Workflow.OnMainRejoin.rejoins_on_main", "Workflow.OnMainRejoin.rejoins_waiting_on_main")

func TestLean_OnMainRejoin_rejoins_on_main(t *testing.T) {
	saOnMainRejoin.Check(t, "Workflow.OnMainRejoin.rejoins_on_main")
}
func TestLean_OnMainRejoin_rejoins_waiting_on_main(t *testing.T) {
	saOnMainRejoin.Check(t, "Workflow.OnMainRejoin.rejoins_waiting_on_main")
}

var saOnMainStaleJoinSkips = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.OnMainStaleJoinSkips",
	"Workflow.Faults.OnMainStaleJoinSkips.facts", "Workflow.Faults.OnMainStaleJoinSkips.controls",
	"Workflow.Faults.OnMainStaleJoinSkips.refutes_skip", "Workflow.Faults.OnMainStaleJoinSkips.refutes_fields")

func TestLean_Faults_OnMainStaleJoinSkips_facts(t *testing.T) {
	saOnMainStaleJoinSkips.Check(t, "Workflow.Faults.OnMainStaleJoinSkips.facts")
}
func TestLean_Faults_OnMainStaleJoinSkips_controls(t *testing.T) {
	saOnMainStaleJoinSkips.Check(t, "Workflow.Faults.OnMainStaleJoinSkips.controls")
}
func TestLean_Faults_OnMainStaleJoinSkips_refutes_skip(t *testing.T) {
	saOnMainStaleJoinSkips.Check(t, "Workflow.Faults.OnMainStaleJoinSkips.refutes_skip")
}
func TestLean_Faults_OnMainStaleJoinSkips_refutes_fields(t *testing.T) {
	saOnMainStaleJoinSkips.Check(t, "Workflow.Faults.OnMainStaleJoinSkips.refutes_fields")
}

var saOnMainWaitingPasses = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.OnMainWaitingPasses",
	"Workflow.Faults.OnMainWaitingPasses.facts", "Workflow.Faults.OnMainWaitingPasses.controls",
	"Workflow.Faults.OnMainWaitingPasses.plant_stalls", "Workflow.Faults.OnMainWaitingPasses.refutes_guard")

func TestLean_Faults_OnMainWaitingPasses_facts(t *testing.T) {
	saOnMainWaitingPasses.Check(t, "Workflow.Faults.OnMainWaitingPasses.facts")
}
func TestLean_Faults_OnMainWaitingPasses_controls(t *testing.T) {
	saOnMainWaitingPasses.Check(t, "Workflow.Faults.OnMainWaitingPasses.controls")
}
func TestLean_Faults_OnMainWaitingPasses_plant_stalls(t *testing.T) {
	saOnMainWaitingPasses.Check(t, "Workflow.Faults.OnMainWaitingPasses.plant_stalls")
}
func TestLean_Faults_OnMainWaitingPasses_refutes_guard(t *testing.T) {
	saOnMainWaitingPasses.Check(t, "Workflow.Faults.OnMainWaitingPasses.refutes_guard")
}
func TestLean_Faults_MergedSentBack_drops_fires(t *testing.T) {
	saMergedSentBack.Check(t, "Workflow.Faults.MergedSentBack.drops_fires")
}
func TestLean_Faults_MergedSentBack_drops_refuted(t *testing.T) {
	saMergedSentBack.Check(t, "Workflow.Faults.MergedSentBack.drops_refuted")
}
func TestLean_Faults_MergedSentBack_copy_refuses_main(t *testing.T) {
	saMergedSentBack.Check(t, "Workflow.Faults.MergedSentBack.copy_refuses_main")
}
func TestLean_Faults_MergedSentBack_control(t *testing.T) {
	saMergedSentBack.Check(t, "Workflow.Faults.MergedSentBack.control")
}
func TestLean_Faults_MergedSentBack_outside_fires(t *testing.T) {
	saMergedSentBack.Check(t, "Workflow.Faults.MergedSentBack.outside_fires")
}
func TestLean_Faults_MergedSentBack_outside_refuted(t *testing.T) {
	saMergedSentBack.Check(t, "Workflow.Faults.MergedSentBack.outside_refuted")
}
func TestLean_Faults_MergedSentBack_copy_keeps_outside(t *testing.T) {
	saMergedSentBack.Check(t, "Workflow.Faults.MergedSentBack.copy_keeps_outside")
}

var saLateReportTaken = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.LateReportTaken",
	"Workflow.Faults.LateReportTaken.attestCode_takes_late", "Workflow.Faults.LateReportTaken.facts",
	"Workflow.Faults.LateReportTaken.controls", "Workflow.Faults.LateReportTaken.refutes")

func TestLean_Faults_LateReportTaken_attestCode_takes_late(t *testing.T) {
	saLateReportTaken.Check(t, "Workflow.Faults.LateReportTaken.attestCode_takes_late")
}
func TestLean_Faults_LateReportTaken_facts(t *testing.T) {
	saLateReportTaken.Check(t, "Workflow.Faults.LateReportTaken.facts")
}
func TestLean_Faults_LateReportTaken_controls(t *testing.T) {
	saLateReportTaken.Check(t, "Workflow.Faults.LateReportTaken.controls")
}
func TestLean_Faults_LateReportTaken_refutes(t *testing.T) {
	saLateReportTaken.Check(t, "Workflow.Faults.LateReportTaken.refutes")
}

var heldRelease = leanlink.NewTheorems("../../lean", "Cores.Workflow.HeldRelease",
	"Workflow.HeldRelease.agent_available_none_ready", "Workflow.HeldRelease.close_releases_held",
	"Workflow.HeldRelease.close_starts_earliest", "Workflow.HeldRelease.fixed_starts_a",
	"Workflow.HeldRelease.fixed_releases")

func TestLean_HeldRelease_agent_available_none_ready(t *testing.T) {
	heldRelease.Check(t, "Workflow.HeldRelease.agent_available_none_ready")
}
func TestLean_HeldRelease_close_releases_held(t *testing.T) {
	heldRelease.Check(t, "Workflow.HeldRelease.close_releases_held")
}
func TestLean_HeldRelease_close_starts_earliest(t *testing.T) {
	heldRelease.Check(t, "Workflow.HeldRelease.close_starts_earliest")
}
func TestLean_HeldRelease_fixed_starts_a(t *testing.T) {
	heldRelease.Check(t, "Workflow.HeldRelease.fixed_starts_a")
}
func TestLean_HeldRelease_fixed_releases(t *testing.T) {
	heldRelease.Check(t, "Workflow.HeldRelease.fixed_releases")
}

var heldReleaseEarly = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.HeldReleaseEarly",
	"Workflow.Faults.HeldReleaseEarly.fires", "Workflow.Faults.HeldReleaseEarly.fixed",
	"Workflow.Faults.HeldReleaseEarly.refutes", "Workflow.Faults.HeldReleaseEarly.control_point",
	"Workflow.Faults.HeldReleaseEarly.control_join")

func TestLean_Faults_HeldReleaseEarly_fires(t *testing.T) {
	heldReleaseEarly.Check(t, "Workflow.Faults.HeldReleaseEarly.fires")
}
func TestLean_Faults_HeldReleaseEarly_fixed(t *testing.T) {
	heldReleaseEarly.Check(t, "Workflow.Faults.HeldReleaseEarly.fixed")
}
func TestLean_Faults_HeldReleaseEarly_refutes(t *testing.T) {
	heldReleaseEarly.Check(t, "Workflow.Faults.HeldReleaseEarly.refutes")
}
func TestLean_Faults_HeldReleaseEarly_control_point(t *testing.T) {
	heldReleaseEarly.Check(t, "Workflow.Faults.HeldReleaseEarly.control_point")
}
func TestLean_Faults_HeldReleaseEarly_control_join(t *testing.T) {
	heldReleaseEarly.Check(t, "Workflow.Faults.HeldReleaseEarly.control_join")
}

var saMergedSentBackS3 = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.MergedSentBackS3",
	"Workflow.Faults.MergedSentBackS3.twin_review", "Workflow.Faults.MergedSentBackS3.review_fires",
	"Workflow.Faults.MergedSentBackS3.copy_review", "Workflow.Faults.MergedSentBackS3.review_refuted",
	"Workflow.Faults.MergedSentBackS3.twin_rerun", "Workflow.Faults.MergedSentBackS3.rerun_fires",
	"Workflow.Faults.MergedSentBackS3.copy_rerun", "Workflow.Faults.MergedSentBackS3.rerun_refuted",
	"Workflow.Faults.MergedSentBackS3.twin_round", "Workflow.Faults.MergedSentBackS3.round_fires",
	"Workflow.Faults.MergedSentBackS3.copy_round", "Workflow.Faults.MergedSentBackS3.round_refuted",
	"Workflow.Faults.MergedSentBackS3.control")

func TestLean_Faults_MergedSentBackS3_twin_review(t *testing.T) {
	saMergedSentBackS3.Check(t, "Workflow.Faults.MergedSentBackS3.twin_review")
}
func TestLean_Faults_MergedSentBackS3_review_fires(t *testing.T) {
	saMergedSentBackS3.Check(t, "Workflow.Faults.MergedSentBackS3.review_fires")
}
func TestLean_Faults_MergedSentBackS3_copy_review(t *testing.T) {
	saMergedSentBackS3.Check(t, "Workflow.Faults.MergedSentBackS3.copy_review")
}
func TestLean_Faults_MergedSentBackS3_review_refuted(t *testing.T) {
	saMergedSentBackS3.Check(t, "Workflow.Faults.MergedSentBackS3.review_refuted")
}
func TestLean_Faults_MergedSentBackS3_twin_rerun(t *testing.T) {
	saMergedSentBackS3.Check(t, "Workflow.Faults.MergedSentBackS3.twin_rerun")
}
func TestLean_Faults_MergedSentBackS3_rerun_fires(t *testing.T) {
	saMergedSentBackS3.Check(t, "Workflow.Faults.MergedSentBackS3.rerun_fires")
}
func TestLean_Faults_MergedSentBackS3_copy_rerun(t *testing.T) {
	saMergedSentBackS3.Check(t, "Workflow.Faults.MergedSentBackS3.copy_rerun")
}
func TestLean_Faults_MergedSentBackS3_rerun_refuted(t *testing.T) {
	saMergedSentBackS3.Check(t, "Workflow.Faults.MergedSentBackS3.rerun_refuted")
}
func TestLean_Faults_MergedSentBackS3_twin_round(t *testing.T) {
	saMergedSentBackS3.Check(t, "Workflow.Faults.MergedSentBackS3.twin_round")
}
func TestLean_Faults_MergedSentBackS3_round_fires(t *testing.T) {
	saMergedSentBackS3.Check(t, "Workflow.Faults.MergedSentBackS3.round_fires")
}
func TestLean_Faults_MergedSentBackS3_copy_round(t *testing.T) {
	saMergedSentBackS3.Check(t, "Workflow.Faults.MergedSentBackS3.copy_round")
}
func TestLean_Faults_MergedSentBackS3_round_refuted(t *testing.T) {
	saMergedSentBackS3.Check(t, "Workflow.Faults.MergedSentBackS3.round_refuted")
}
func TestLean_Faults_MergedSentBackS3_control(t *testing.T) {
	saMergedSentBackS3.Check(t, "Workflow.Faults.MergedSentBackS3.control")
}

var saLinkedOldHead = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.LinkedOldHead",
	"Workflow.Witnesses.LinkedOldHead.keeps_marks")

func TestLean_Witnesses_LinkedOldHead_keeps_marks(t *testing.T) {
	saLinkedOldHead.Check(t, "Workflow.Witnesses.LinkedOldHead.keeps_marks")
}
