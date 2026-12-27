//go:build leancopy && cgo

package leancopy_test

import "testing"

var (
	completeBeforeChildren   = fault("CompleteBeforeChildren", "breaks_stopAfterWork")
	completeUnasked          = fault("CompleteUnasked", "breaks_stopAfterWork")
	completeWithoutEvidence  = fault("CompleteWithoutEvidence", "breaks_stopAfterWork")
	resultCountsAsEvidence   = fault("ResultCountsAsEvidence", "breaks_stopAfterWork")
	settleAfterRequest       = fault("SettleAfterRequest", "breaks_stopAfterWork")
	ignoreRefusal            = fault("IgnoreRefusal", "breaks_refusedStopRetries")
	staleReportCounts        = fault("StaleReportCounts", "breaks_noStaleEvidence")
	lostReportCounts         = fault("LostReportCounts", "breaks_noStaleEvidence")
	startWhileStopping       = fault("StartWhileStopping", "breaks_noWorkWhileStopping")
	startWhileHeld           = fault("StartWhileHeld", "breaks_noWorkWhileStopping")
	releaseClearsEveryOrigin = fault("ReleaseClearsEveryOrigin", "breaks_noWorkWhileStopping")
	compactWhileStopping     = fault("CompactWhileStopping", "breaks_noCompactWhileStopping")
	dropSettled              = fault("DropSettled", "breaks_noLostInput")
	idleInputWaits           = fault("IdleInputWaits", "breaks_inputStartsIdleSession")
	ignoreInputAfterStop     = fault("IgnoreInputAfterStop", "breaks_continuesAfterStop")
)

func TestLean_Faults_CompleteBeforeChildren_breaks(t *testing.T) {
	completeBeforeChildren.Check(t, "AgentSession.Faults.CompleteBeforeChildren.breaks_stopAfterWork")
}
func TestLean_Faults_CompleteBeforeChildren_valid(t *testing.T) {
	completeBeforeChildren.Check(t, "AgentSession.Faults.CompleteBeforeChildren.valid")
}
func TestLean_Faults_CompleteUnasked_breaks(t *testing.T) {
	completeUnasked.Check(t, "AgentSession.Faults.CompleteUnasked.breaks_stopAfterWork")
}
func TestLean_Faults_CompleteUnasked_valid(t *testing.T) {
	completeUnasked.Check(t, "AgentSession.Faults.CompleteUnasked.valid")
}
func TestLean_Faults_CompleteWithoutEvidence_breaks(t *testing.T) {
	completeWithoutEvidence.Check(t, "AgentSession.Faults.CompleteWithoutEvidence.breaks_stopAfterWork")
}
func TestLean_Faults_CompleteWithoutEvidence_valid(t *testing.T) {
	completeWithoutEvidence.Check(t, "AgentSession.Faults.CompleteWithoutEvidence.valid")
}
func TestLean_Faults_ResultCountsAsEvidence_breaks(t *testing.T) {
	resultCountsAsEvidence.Check(t, "AgentSession.Faults.ResultCountsAsEvidence.breaks_stopAfterWork")
}
func TestLean_Faults_ResultCountsAsEvidence_valid(t *testing.T) {
	resultCountsAsEvidence.Check(t, "AgentSession.Faults.ResultCountsAsEvidence.valid")
}
func TestLean_Faults_SettleAfterRequest_breaks(t *testing.T) {
	settleAfterRequest.Check(t, "AgentSession.Faults.SettleAfterRequest.breaks_stopAfterWork")
}
func TestLean_Faults_SettleAfterRequest_valid(t *testing.T) {
	settleAfterRequest.Check(t, "AgentSession.Faults.SettleAfterRequest.valid")
}
func TestLean_Faults_IgnoreRefusal_breaks(t *testing.T) {
	ignoreRefusal.Check(t, "AgentSession.Faults.IgnoreRefusal.breaks_refusedStopRetries")
}
func TestLean_Faults_IgnoreRefusal_valid(t *testing.T) {
	ignoreRefusal.Check(t, "AgentSession.Faults.IgnoreRefusal.valid")
}
func TestLean_Faults_StaleReportCounts_breaks(t *testing.T) {
	staleReportCounts.Check(t, "AgentSession.Faults.StaleReportCounts.breaks_noStaleEvidence")
}
func TestLean_Faults_StaleReportCounts_valid(t *testing.T) {
	staleReportCounts.Check(t, "AgentSession.Faults.StaleReportCounts.valid")
}
func TestLean_Faults_LostReportCounts_breaks(t *testing.T) {
	lostReportCounts.Check(t, "AgentSession.Faults.LostReportCounts.breaks_noStaleEvidence")
}
func TestLean_Faults_LostReportCounts_valid(t *testing.T) {
	lostReportCounts.Check(t, "AgentSession.Faults.LostReportCounts.valid")
}
func TestLean_Faults_StartWhileStopping_breaks(t *testing.T) {
	startWhileStopping.Check(t, "AgentSession.Faults.StartWhileStopping.breaks_noWorkWhileStopping")
}
func TestLean_Faults_StartWhileStopping_valid(t *testing.T) {
	startWhileStopping.Check(t, "AgentSession.Faults.StartWhileStopping.valid")
}
func TestLean_Faults_StartWhileHeld_breaks(t *testing.T) {
	startWhileHeld.Check(t, "AgentSession.Faults.StartWhileHeld.breaks_noWorkWhileStopping")
}
func TestLean_Faults_StartWhileHeld_valid(t *testing.T) {
	startWhileHeld.Check(t, "AgentSession.Faults.StartWhileHeld.valid")
}
func TestLean_Faults_ReleaseClearsEveryOrigin_breaks(t *testing.T) {
	releaseClearsEveryOrigin.Check(t, "AgentSession.Faults.ReleaseClearsEveryOrigin.breaks_noWorkWhileStopping")
}
func TestLean_Faults_ReleaseClearsEveryOrigin_valid(t *testing.T) {
	releaseClearsEveryOrigin.Check(t, "AgentSession.Faults.ReleaseClearsEveryOrigin.valid")
}
func TestLean_Faults_CompactWhileStopping_breaks(t *testing.T) {
	compactWhileStopping.Check(t, "AgentSession.Faults.CompactWhileStopping.breaks_noCompactWhileStopping")
}
func TestLean_Faults_CompactWhileStopping_valid(t *testing.T) {
	compactWhileStopping.Check(t, "AgentSession.Faults.CompactWhileStopping.valid")
}
func TestLean_Faults_DropSettled_breaks(t *testing.T) {
	dropSettled.Check(t, "AgentSession.Faults.DropSettled.breaks_noLostInput")
}
func TestLean_Faults_DropSettled_valid(t *testing.T) {
	dropSettled.Check(t, "AgentSession.Faults.DropSettled.valid")
}
func TestLean_Faults_IdleInputWaits_breaks(t *testing.T) {
	idleInputWaits.Check(t, "AgentSession.Faults.IdleInputWaits.breaks_inputStartsIdleSession")
}
func TestLean_Faults_IdleInputWaits_valid(t *testing.T) {
	idleInputWaits.Check(t, "AgentSession.Faults.IdleInputWaits.valid")
}
func TestLean_Faults_IgnoreInputAfterStop_breaks(t *testing.T) {
	ignoreInputAfterStop.Check(t, "AgentSession.Faults.IgnoreInputAfterStop.breaks_continuesAfterStop")
}
func TestLean_Faults_IgnoreInputAfterStop_valid(t *testing.T) {
	ignoreInputAfterStop.Check(t, "AgentSession.Faults.IgnoreInputAfterStop.valid")
}
