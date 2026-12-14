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
	"Workflow.workPoint_get_put",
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

var proofs = &leanlink.Theorems{Project: "../../lean", Module: "Cores.Workflow.Proofs", Names: []string{
	"Workflow.valid_report_advances",
	"Workflow.valid_report_advances_coverage_1", "Workflow.valid_report_advances_coverage_2",
	"Workflow.valid_report_advances_coverage_3", "Workflow.valid_report_advances_coverage_4",
	"Workflow.valid_report_advances_coverage_5a", "Workflow.valid_report_advances_coverage_5b",
	"Workflow.valid_report_advances_coverage_6", "Workflow.valid_report_advances_coverage_7",
	"Workflow.valid_report_advances_coverage_8",
	"Workflow.n3_failed_report_stops_and_opens_notice", "Workflow.n3_applied_retry_changes_nothing",
}}

func TestLean_valid_report_advances(t *testing.T) { proofs.Check(t, "Workflow.valid_report_advances") }
func TestLean_valid_report_advances_coverage_1(t *testing.T) {
	proofs.Check(t, "Workflow.valid_report_advances_coverage_1")
}
func TestLean_valid_report_advances_coverage_2(t *testing.T) {
	proofs.Check(t, "Workflow.valid_report_advances_coverage_2")
}
func TestLean_valid_report_advances_coverage_3(t *testing.T) {
	proofs.Check(t, "Workflow.valid_report_advances_coverage_3")
}
func TestLean_valid_report_advances_coverage_4(t *testing.T) {
	proofs.Check(t, "Workflow.valid_report_advances_coverage_4")
}
func TestLean_valid_report_advances_coverage_5a(t *testing.T) {
	proofs.Check(t, "Workflow.valid_report_advances_coverage_5a")
}
func TestLean_valid_report_advances_coverage_5b(t *testing.T) {
	proofs.Check(t, "Workflow.valid_report_advances_coverage_5b")
}
func TestLean_valid_report_advances_coverage_6(t *testing.T) {
	proofs.Check(t, "Workflow.valid_report_advances_coverage_6")
}
func TestLean_valid_report_advances_coverage_7(t *testing.T) {
	proofs.Check(t, "Workflow.valid_report_advances_coverage_7")
}
func TestLean_valid_report_advances_coverage_8(t *testing.T) {
	proofs.Check(t, "Workflow.valid_report_advances_coverage_8")
}
func TestLean_n3_failed_report_stops_and_opens_notice(t *testing.T) {
	proofs.Check(t, "Workflow.n3_failed_report_stops_and_opens_notice")
}
func TestLean_n3_applied_retry_changes_nothing(t *testing.T) {
	proofs.Check(t, "Workflow.n3_applied_retry_changes_nothing")
}

var l15 = &leanlink.Theorems{Project: "../../lean", Module: "Cores.Workflow.Faults.L15", Names: []string{
	"Workflow.Faults.L15.refutes",
}}

func TestLean_Faults_L15_refutes(t *testing.T) { l15.Check(t, "Workflow.Faults.L15.refutes") }
