//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

const (
	accDoNothing = "AcceptDaemon.DoNothing."
	accForgot    = "AcceptDaemon.OutageForgotOnRestart."
	accState     = "AcceptDaemon.RouteStateForgotten."
)

var (
	accTableDoNothing = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Daemon.TableDoNothing",
		accDoNothing+"id_not_created", accDoNothing+"id_not_kept", accDoNothing+"id_not_effects_emitted",
		accDoNothing+"id_deadline_met", accDoNothing+"id_owner_told", accDoNothing+"id_notice_discharge")
	accTableOutageForgotOnRestart = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Daemon.TableOutageForgotOnRestart",
		accForgot+"forget_breaks_deadline_met")
	accRouteStateForgotten = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Daemon.RouteStateForgotten",
		accState+"forgetIssues_rejected", accState+"control")
	workflowFrame = leanlink.NewTheorems("../../lean", "Cores.Daemon.WorkflowFrame",
		"Daemon.workflow_state_frame", "Daemon.issueIndex_found_iff",
		"Daemon.WorkflowWitness.workflow_state_frame_other_issue_coverage",
		"Daemon.WorkflowWitness.workflow_state_frame_point_coverage")
)

func TestLean_workflow_state_frame(t *testing.T) {
	workflowFrame.Check(t, "Daemon.workflow_state_frame")
}
func TestLean_issueIndex_found_iff(t *testing.T) {
	workflowFrame.Check(t, "Daemon.issueIndex_found_iff")
}
func TestLean_workflow_state_frame_other_issue_coverage(t *testing.T) {
	workflowFrame.Check(t, "Daemon.WorkflowWitness.workflow_state_frame_other_issue_coverage")
}
func TestLean_workflow_state_frame_point_coverage(t *testing.T) {
	workflowFrame.Check(t, "Daemon.WorkflowWitness.workflow_state_frame_point_coverage")
}
func TestLean_Acc_RouteStateForgotten_forgetIssues_rejected(t *testing.T) {
	accRouteStateForgotten.Check(t, accState+"forgetIssues_rejected")
}
func TestLean_Acc_RouteStateForgotten_control(t *testing.T) {
	accRouteStateForgotten.Check(t, accState+"control")
}

func TestLean_Acc_TableDoNothing_id_not_created(t *testing.T) {
	accTableDoNothing.Check(t, accDoNothing+"id_not_created")
}
func TestLean_Acc_TableDoNothing_id_not_kept(t *testing.T) {
	accTableDoNothing.Check(t, accDoNothing+"id_not_kept")
}
func TestLean_Acc_TableDoNothing_id_not_effects_emitted(t *testing.T) {
	accTableDoNothing.Check(t, accDoNothing+"id_not_effects_emitted")
}
func TestLean_Acc_TableDoNothing_id_deadline_met(t *testing.T) {
	accTableDoNothing.Check(t, accDoNothing+"id_deadline_met")
}
func TestLean_Acc_TableDoNothing_id_owner_told(t *testing.T) {
	accTableDoNothing.Check(t, accDoNothing+"id_owner_told")
}
func TestLean_Acc_TableDoNothing_id_notice_discharge(t *testing.T) {
	accTableDoNothing.Check(t, accDoNothing+"id_notice_discharge")
}
func TestLean_Acc_TableOutageForgotOnRestart_forget_breaks_deadline_met(t *testing.T) {
	accTableOutageForgotOnRestart.Check(t, accForgot+"forget_breaks_deadline_met")
}
