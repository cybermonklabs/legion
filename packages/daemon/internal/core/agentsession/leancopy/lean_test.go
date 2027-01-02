//go:build leancopy && cgo

package leancopy_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/agentsession/leancopy/leanlink"
)

var proofs = leanlink.NewTheorems("../lean", "Cores.AgentSession.Proofs",
	"AgentSession.noSecondRun", "AgentSession.noEffectAfterLeaseLost", "AgentSession.checkpointKeepsPairs",
	"AgentSession.cancelKillsRunning", "AgentSession.ackAfterCommit", "AgentSession.noStaleWrite",
	"AgentSession.endsTurnAfterAllResults", "AgentSession.limitKillsRunning", "AgentSession.noLostInput",
	"AgentSession.rewindStopsTurn", "AgentSession.rewindOnlyWhenIdle",
	"AgentSession.rewoundDropsAbandoned", "AgentSession.oneTurnEnds",
	"AgentSession.endedHasNoPendingRewind", "AgentSession.rewindWithdrawsStarting")

func TestLean_noSecondRun(t *testing.T) { proofs.Check(t, "AgentSession.noSecondRun") }
func TestLean_noEffectAfterLeaseLost(t *testing.T) {
	proofs.Check(t, "AgentSession.noEffectAfterLeaseLost")
}
func TestLean_checkpointKeepsPairs(t *testing.T) {
	proofs.Check(t, "AgentSession.checkpointKeepsPairs")
}
func TestLean_cancelKillsRunning(t *testing.T) { proofs.Check(t, "AgentSession.cancelKillsRunning") }
func TestLean_ackAfterCommit(t *testing.T)     { proofs.Check(t, "AgentSession.ackAfterCommit") }
func TestLean_noStaleWrite(t *testing.T)       { proofs.Check(t, "AgentSession.noStaleWrite") }
func TestLean_endsTurnAfterAllResults(t *testing.T) {
	proofs.Check(t, "AgentSession.endsTurnAfterAllResults")
}
func TestLean_limitKillsRunning(t *testing.T)  { proofs.Check(t, "AgentSession.limitKillsRunning") }
func TestLean_noLostInput(t *testing.T)        { proofs.Check(t, "AgentSession.noLostInput") }
func TestLean_rewindStopsTurn(t *testing.T)    { proofs.Check(t, "AgentSession.rewindStopsTurn") }
func TestLean_rewindOnlyWhenIdle(t *testing.T) { proofs.Check(t, "AgentSession.rewindOnlyWhenIdle") }
func TestLean_rewoundDropsAbandoned(t *testing.T) {
	proofs.Check(t, "AgentSession.rewoundDropsAbandoned")
}
func TestLean_oneTurnEnds(t *testing.T) { proofs.Check(t, "AgentSession.oneTurnEnds") }
func TestLean_endedHasNoPendingRewind(t *testing.T) {
	proofs.Check(t, "AgentSession.endedHasNoPendingRewind")
}
func TestLean_rewindWithdrawsStarting(t *testing.T) {
	proofs.Check(t, "AgentSession.rewindWithdrawsStarting")
}

var wire = leanlink.NewTheorems("../lean", "Cores.AgentSession.Wire",
	"AgentSession.state_get_put", "AgentSession.event_get_put", "AgentSession.effect_get_put")

func TestLean_state_get_put(t *testing.T)  { wire.Check(t, "AgentSession.state_get_put") }
func TestLean_event_get_put(t *testing.T)  { wire.Check(t, "AgentSession.event_get_put") }
func TestLean_effect_get_put(t *testing.T) { wire.Check(t, "AgentSession.effect_get_put") }

var codec = leanlink.NewTheorems("../lean", "Cores.AgentSessionCodec",
	"Codec.decode_encode", "Codec.getCount_putCount", "Codec.getU64_putU64", "Codec.getList_put",
	"Codec.int64_get_put", "Codec.bool_get_put", "Codec.string_get_put", "Codec.list_get_put")

func TestLean_decode_encode(t *testing.T)     { codec.Check(t, "Codec.decode_encode") }
func TestLean_getCount_putCount(t *testing.T) { codec.Check(t, "Codec.getCount_putCount") }
func TestLean_getU64_putU64(t *testing.T)     { codec.Check(t, "Codec.getU64_putU64") }
func TestLean_getList_put(t *testing.T)       { codec.Check(t, "Codec.getList_put") }
func TestLean_int64_get_put(t *testing.T)     { codec.Check(t, "Codec.int64_get_put") }
func TestLean_bool_get_put(t *testing.T)      { codec.Check(t, "Codec.bool_get_put") }
func TestLean_string_get_put(t *testing.T)    { codec.Check(t, "Codec.string_get_put") }
func TestLean_list_get_put(t *testing.T)      { codec.Check(t, "Codec.list_get_put") }

func fault(module, broken string) *leanlink.Theorems {
	prefix := "AgentSession.Faults." + module + "."
	return leanlink.NewTheorems("../lean", "Cores.AgentSession.Faults."+module, prefix+broken, prefix+"valid")
}

var (
	noLeaseCheck         = fault("NoLeaseCheck", "breaks_noEffectAfterLeaseLost")
	acceptIgnoresExpiry  = fault("AcceptIgnoresExpiry", "breaks_noStaleWrite")
	runInDoubt           = fault("RunInDoubt", "breaks_noSecondRun")
	compactSplits        = fault("CompactSplits", "breaks_checkpointKeepsPairs")
	cancelKillsNothing   = fault("CancelKillsNothing", "breaks_cancelKillsRunning")
	ackNextSeq           = fault("AckNextSeq", "breaks_ackAfterCommit")
	openedAtPlanned      = fault("OpenedAtPlanned", "breaks_checkpointKeepsPairs")
	endsTurnIgnored      = fault("EndsTurnIgnored", "breaks_endsTurnAfterAllResults")
	endsTurnEarly        = fault("EndsTurnEarly", "breaks_endsTurnAfterAllResults")
	modelCallAfterEnd    = fault("ModelCallAfterEnd", "breaks_endsTurnAfterAllResults")
	limitKillsNothing    = fault("LimitKillsNothing", "breaks_limitKillsRunning")
	compactFailedAtOnce  = fault("CompactFailedEndsAtOnce", "breaks_limitKillsRunning")
	listsUnseenInput     = fault("ListsUnseenInput", "breaks_noLostInput")
	cancelNeedsCancel    = fault("CancelAppliedNeedsCancel", "breaks_limitKillsRunning")
	rewindKeepsRunning   = fault("RewindKeepsRunning", "breaks_rewindStopsTurn")
	turnDuringRewind     = fault("TurnDuringRewind", "breaks_rewindStopsTurn")
	rewindWhileOpen      = fault("RewindWhileOpen", "breaks_rewindOnlyWhenIdle")
	rewoundKeepsWaiting  = fault("RewoundKeepsWaiting", "breaks_rewoundDropsAbandoned")
	rewindClearsUnlisted = fault("RewindClearsUnlisted", "breaks_noLostInput")
	rewindBeforeReappend = fault("RewindBeforeReappend", "breaks_rewindOnlyWhenIdle")
	endedKeepsRewind     = fault("EndedKeepsRewind", "breaks_endedHasNoPendingRewind")
	rewindLeavesStarting = fault("RewindLeavesStarting", "breaks_rewindWithdrawsStarting")
)

func TestLean_Faults_NoLeaseCheck_breaks(t *testing.T) {
	noLeaseCheck.Check(t, "AgentSession.Faults.NoLeaseCheck.breaks_noEffectAfterLeaseLost")
}
func TestLean_Faults_NoLeaseCheck_valid(t *testing.T) {
	noLeaseCheck.Check(t, "AgentSession.Faults.NoLeaseCheck.valid")
}
func TestLean_Faults_AcceptIgnoresExpiry_breaks(t *testing.T) {
	acceptIgnoresExpiry.Check(t, "AgentSession.Faults.AcceptIgnoresExpiry.breaks_noStaleWrite")
}
func TestLean_Faults_AcceptIgnoresExpiry_valid(t *testing.T) {
	acceptIgnoresExpiry.Check(t, "AgentSession.Faults.AcceptIgnoresExpiry.valid")
}
func TestLean_Faults_RunInDoubt_breaks(t *testing.T) {
	runInDoubt.Check(t, "AgentSession.Faults.RunInDoubt.breaks_noSecondRun")
}
func TestLean_Faults_RunInDoubt_valid(t *testing.T) {
	runInDoubt.Check(t, "AgentSession.Faults.RunInDoubt.valid")
}
func TestLean_Faults_CompactSplits_breaks(t *testing.T) {
	compactSplits.Check(t, "AgentSession.Faults.CompactSplits.breaks_checkpointKeepsPairs")
}
func TestLean_Faults_CompactSplits_valid(t *testing.T) {
	compactSplits.Check(t, "AgentSession.Faults.CompactSplits.valid")
}
func TestLean_Faults_CancelKillsNothing_breaks(t *testing.T) {
	cancelKillsNothing.Check(t, "AgentSession.Faults.CancelKillsNothing.breaks_cancelKillsRunning")
}
func TestLean_Faults_CancelKillsNothing_valid(t *testing.T) {
	cancelKillsNothing.Check(t, "AgentSession.Faults.CancelKillsNothing.valid")
}
func TestLean_Faults_AckNextSeq_breaks(t *testing.T) {
	ackNextSeq.Check(t, "AgentSession.Faults.AckNextSeq.breaks_ackAfterCommit")
}
func TestLean_Faults_AckNextSeq_valid(t *testing.T) {
	ackNextSeq.Check(t, "AgentSession.Faults.AckNextSeq.valid")
}
func TestLean_Faults_OpenedAtPlanned_breaks(t *testing.T) {
	openedAtPlanned.Check(t, "AgentSession.Faults.OpenedAtPlanned.breaks_checkpointKeepsPairs")
}
func TestLean_Faults_OpenedAtPlanned_valid(t *testing.T) {
	openedAtPlanned.Check(t, "AgentSession.Faults.OpenedAtPlanned.valid")
}
func TestLean_Faults_EndsTurnIgnored_breaks(t *testing.T) {
	endsTurnIgnored.Check(t, "AgentSession.Faults.EndsTurnIgnored.breaks_endsTurnAfterAllResults")
}
func TestLean_Faults_EndsTurnIgnored_valid(t *testing.T) {
	endsTurnIgnored.Check(t, "AgentSession.Faults.EndsTurnIgnored.valid")
}
func TestLean_Faults_EndsTurnEarly_breaks(t *testing.T) {
	endsTurnEarly.Check(t, "AgentSession.Faults.EndsTurnEarly.breaks_endsTurnAfterAllResults")
}
func TestLean_Faults_EndsTurnEarly_valid(t *testing.T) {
	endsTurnEarly.Check(t, "AgentSession.Faults.EndsTurnEarly.valid")
}
func TestLean_Faults_ModelCallAfterEnd_breaks(t *testing.T) {
	modelCallAfterEnd.Check(t, "AgentSession.Faults.ModelCallAfterEnd.breaks_endsTurnAfterAllResults")
}
func TestLean_Faults_ModelCallAfterEnd_valid(t *testing.T) {
	modelCallAfterEnd.Check(t, "AgentSession.Faults.ModelCallAfterEnd.valid")
}
func TestLean_Faults_LimitKillsNothing_breaks(t *testing.T) {
	limitKillsNothing.Check(t, "AgentSession.Faults.LimitKillsNothing.breaks_limitKillsRunning")
}
func TestLean_Faults_LimitKillsNothing_valid(t *testing.T) {
	limitKillsNothing.Check(t, "AgentSession.Faults.LimitKillsNothing.valid")
}
func TestLean_Faults_CompactFailedEndsAtOnce_breaks(t *testing.T) {
	compactFailedAtOnce.Check(t, "AgentSession.Faults.CompactFailedEndsAtOnce.breaks_limitKillsRunning")
}
func TestLean_Faults_CompactFailedEndsAtOnce_valid(t *testing.T) {
	compactFailedAtOnce.Check(t, "AgentSession.Faults.CompactFailedEndsAtOnce.valid")
}
func TestLean_Faults_ListsUnseenInput_breaks(t *testing.T) {
	listsUnseenInput.Check(t, "AgentSession.Faults.ListsUnseenInput.breaks_noLostInput")
}
func TestLean_Faults_ListsUnseenInput_valid(t *testing.T) {
	listsUnseenInput.Check(t, "AgentSession.Faults.ListsUnseenInput.valid")
}
func TestLean_Faults_CancelAppliedNeedsCancel_breaks(t *testing.T) {
	cancelNeedsCancel.Check(t, "AgentSession.Faults.CancelAppliedNeedsCancel.breaks_limitKillsRunning")
}
func TestLean_Faults_CancelAppliedNeedsCancel_valid(t *testing.T) {
	cancelNeedsCancel.Check(t, "AgentSession.Faults.CancelAppliedNeedsCancel.valid")
}
func TestLean_Faults_RewindKeepsRunning_breaks(t *testing.T) {
	rewindKeepsRunning.Check(t, "AgentSession.Faults.RewindKeepsRunning.breaks_rewindStopsTurn")
}
func TestLean_Faults_RewindKeepsRunning_valid(t *testing.T) {
	rewindKeepsRunning.Check(t, "AgentSession.Faults.RewindKeepsRunning.valid")
}
func TestLean_Faults_TurnDuringRewind_breaks(t *testing.T) {
	turnDuringRewind.Check(t, "AgentSession.Faults.TurnDuringRewind.breaks_rewindStopsTurn")
}
func TestLean_Faults_TurnDuringRewind_valid(t *testing.T) {
	turnDuringRewind.Check(t, "AgentSession.Faults.TurnDuringRewind.valid")
}
func TestLean_Faults_RewindWhileOpen_breaks(t *testing.T) {
	rewindWhileOpen.Check(t, "AgentSession.Faults.RewindWhileOpen.breaks_rewindOnlyWhenIdle")
}
func TestLean_Faults_RewindWhileOpen_valid(t *testing.T) {
	rewindWhileOpen.Check(t, "AgentSession.Faults.RewindWhileOpen.valid")
}
func TestLean_Faults_RewoundKeepsWaiting_breaks(t *testing.T) {
	rewoundKeepsWaiting.Check(t, "AgentSession.Faults.RewoundKeepsWaiting.breaks_rewoundDropsAbandoned")
}
func TestLean_Faults_RewoundKeepsWaiting_valid(t *testing.T) {
	rewoundKeepsWaiting.Check(t, "AgentSession.Faults.RewoundKeepsWaiting.valid")
}
func TestLean_Faults_RewindClearsUnlisted_breaks(t *testing.T) {
	rewindClearsUnlisted.Check(t, "AgentSession.Faults.RewindClearsUnlisted.breaks_noLostInput")
}
func TestLean_Faults_RewindClearsUnlisted_valid(t *testing.T) {
	rewindClearsUnlisted.Check(t, "AgentSession.Faults.RewindClearsUnlisted.valid")
}
func TestLean_Faults_RewindBeforeReappend_breaks(t *testing.T) {
	rewindBeforeReappend.Check(t, "AgentSession.Faults.RewindBeforeReappend.breaks_rewindOnlyWhenIdle")
}
func TestLean_Faults_RewindBeforeReappend_valid(t *testing.T) {
	rewindBeforeReappend.Check(t, "AgentSession.Faults.RewindBeforeReappend.valid")
}
func TestLean_Faults_EndedKeepsRewind_breaks(t *testing.T) {
	endedKeepsRewind.Check(t, "AgentSession.Faults.EndedKeepsRewind.breaks_endedHasNoPendingRewind")
}
func TestLean_Faults_EndedKeepsRewind_valid(t *testing.T) {
	endedKeepsRewind.Check(t, "AgentSession.Faults.EndedKeepsRewind.valid")
}
func TestLean_Faults_RewindLeavesStarting_breaks(t *testing.T) {
	rewindLeavesStarting.Check(t, "AgentSession.Faults.RewindLeavesStarting.breaks_rewindWithdrawsStarting")
}
func TestLean_Faults_RewindLeavesStarting_valid(t *testing.T) {
	rewindLeavesStarting.Check(t, "AgentSession.Faults.RewindLeavesStarting.valid")
}
