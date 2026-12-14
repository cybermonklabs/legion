//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

var codec = &leanlink.Theorems{Project: "../../lean", Module: "Cores.Workflow.Codec", Names: []string{
	"Workflow.state_get_put", "Workflow.pullRequest_get_put", "Workflow.task_get_put",
	"Workflow.lineStep_get_put", "Workflow.run_get_put", "Workflow.row_get_put", "Workflow.applied_get_put",
	"Workflow.owed_get_put", "Workflow.event_get_put", "Workflow.report_get_put", "Workflow.effect_get_put",
	"Workflow.owe_get_put", "Workflow.handoff_get_put", "Workflow.notice_get_put", "Workflow.refusal_get_put",
	"Workflow.workPoint_get_put", "Workflow.mergerReceipt_get_put", "Workflow.attestation_get_put",
	"Workflow.told_get_put", "Workflow.mergeForward_get_put", "Workflow.landedMergeForward_get_put",
	"Workflow.push_get_put", "Workflow.reviewDecision_get_put", "Workflow.deferredStuck_get_put",
	"Workflow.stuckTold_get_put", "Workflow.childrenWait_get_put", "Workflow.openChild_get_put",
	"Workflow.restingRoot_get_put", "Workflow.input_get_put", "Workflow.reviewRead_get_put",
	"Workflow.attestationRead_get_put", "Workflow.pullRequestEvent_get_put", "Workflow.stepRecord_get_put",
	"Workflow.pullRequestKey_get_put", "Workflow.tell_get_put", "Workflow.lateReview_get_put",
	"Workflow.readInputs_get_put", "Workflow.join_get_put", "Workflow.message_get_put",
	"Workflow.failedInput_get_put",
}}

func TestLean_state_get_put(t *testing.T)       { codec.Check(t, "Workflow.state_get_put") }
func TestLean_pullRequest_get_put(t *testing.T) { codec.Check(t, "Workflow.pullRequest_get_put") }
func TestLean_task_get_put(t *testing.T)        { codec.Check(t, "Workflow.task_get_put") }
func TestLean_lineStep_get_put(t *testing.T)    { codec.Check(t, "Workflow.lineStep_get_put") }
func TestLean_run_get_put(t *testing.T)         { codec.Check(t, "Workflow.run_get_put") }
func TestLean_row_get_put(t *testing.T)         { codec.Check(t, "Workflow.row_get_put") }
func TestLean_applied_get_put(t *testing.T)     { codec.Check(t, "Workflow.applied_get_put") }
func TestLean_owed_get_put(t *testing.T)        { codec.Check(t, "Workflow.owed_get_put") }
func TestLean_event_get_put(t *testing.T)       { codec.Check(t, "Workflow.event_get_put") }
func TestLean_report_get_put(t *testing.T)      { codec.Check(t, "Workflow.report_get_put") }
func TestLean_effect_get_put(t *testing.T)      { codec.Check(t, "Workflow.effect_get_put") }
func TestLean_owe_get_put(t *testing.T)         { codec.Check(t, "Workflow.owe_get_put") }
func TestLean_handoff_get_put(t *testing.T)     { codec.Check(t, "Workflow.handoff_get_put") }
func TestLean_notice_get_put(t *testing.T)      { codec.Check(t, "Workflow.notice_get_put") }
func TestLean_refusal_get_put(t *testing.T)     { codec.Check(t, "Workflow.refusal_get_put") }
func TestLean_workPoint_get_put(t *testing.T)   { codec.Check(t, "Workflow.workPoint_get_put") }
func TestLean_mergerReceipt_get_put(t *testing.T) {
	codec.Check(t, "Workflow.mergerReceipt_get_put")
}
func TestLean_attestation_get_put(t *testing.T) { codec.Check(t, "Workflow.attestation_get_put") }
func TestLean_told_get_put(t *testing.T)        { codec.Check(t, "Workflow.told_get_put") }
func TestLean_mergeForward_get_put(t *testing.T) {
	codec.Check(t, "Workflow.mergeForward_get_put")
}
func TestLean_landedMergeForward_get_put(t *testing.T) {
	codec.Check(t, "Workflow.landedMergeForward_get_put")
}
func TestLean_push_get_put(t *testing.T) { codec.Check(t, "Workflow.push_get_put") }
func TestLean_reviewDecision_get_put(t *testing.T) {
	codec.Check(t, "Workflow.reviewDecision_get_put")
}
func TestLean_deferredStuck_get_put(t *testing.T) {
	codec.Check(t, "Workflow.deferredStuck_get_put")
}
func TestLean_stuckTold_get_put(t *testing.T) { codec.Check(t, "Workflow.stuckTold_get_put") }
func TestLean_childrenWait_get_put(t *testing.T) {
	codec.Check(t, "Workflow.childrenWait_get_put")
}
func TestLean_openChild_get_put(t *testing.T)   { codec.Check(t, "Workflow.openChild_get_put") }
func TestLean_restingRoot_get_put(t *testing.T) { codec.Check(t, "Workflow.restingRoot_get_put") }
func TestLean_input_get_put(t *testing.T)       { codec.Check(t, "Workflow.input_get_put") }
func TestLean_reviewRead_get_put(t *testing.T)  { codec.Check(t, "Workflow.reviewRead_get_put") }
func TestLean_attestationRead_get_put(t *testing.T) {
	codec.Check(t, "Workflow.attestationRead_get_put")
}
func TestLean_pullRequestEvent_get_put(t *testing.T) {
	codec.Check(t, "Workflow.pullRequestEvent_get_put")
}
func TestLean_stepRecord_get_put(t *testing.T) { codec.Check(t, "Workflow.stepRecord_get_put") }
func TestLean_pullRequestKey_get_put(t *testing.T) {
	codec.Check(t, "Workflow.pullRequestKey_get_put")
}
func TestLean_tell_get_put(t *testing.T)        { codec.Check(t, "Workflow.tell_get_put") }
func TestLean_lateReview_get_put(t *testing.T)  { codec.Check(t, "Workflow.lateReview_get_put") }
func TestLean_readInputs_get_put(t *testing.T)  { codec.Check(t, "Workflow.readInputs_get_put") }
func TestLean_join_get_put(t *testing.T)        { codec.Check(t, "Workflow.join_get_put") }
func TestLean_message_get_put(t *testing.T)     { codec.Check(t, "Workflow.message_get_put") }
func TestLean_failedInput_get_put(t *testing.T) { codec.Check(t, "Workflow.failedInput_get_put") }
