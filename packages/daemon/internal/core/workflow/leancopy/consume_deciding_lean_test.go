//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

// Only a review that decides is consumed (the S3 rule sheet's W1(c); INFRA-3570 spec v109, R27; RefusesRound before
// seeReview in workflow/review.go at 3e5132c7): after a person without write access approving, the same requesting
// changes, or a review the review App posted for another claim, the review App's earlier-submitted approval for the
// reviewer still decides. The planted fault consumes every fresh review before it asks who decides, refuted by
// LaterDeliveredDecides, with a control where a deciding review is consumed and the staler approval decides nothing.

var consumeDeciding = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.ConsumeDeciding",
	"Workflow.Witnesses.ConsumeDeciding.outsider_approval_then_app_decides",
	"Workflow.Witnesses.ConsumeDeciding.outsider_changes_then_app_decides",
	"Workflow.Witnesses.ConsumeDeciding.other_app_then_app_decides",
	"Workflow.Witnesses.ConsumeDeciding.later_delivered_decides")

func TestLean_Witnesses_ConsumeDeciding_outsider_approval_then_app_decides(t *testing.T) {
	consumeDeciding.Check(t, "Workflow.Witnesses.ConsumeDeciding.outsider_approval_then_app_decides")
}

func TestLean_Witnesses_ConsumeDeciding_outsider_changes_then_app_decides(t *testing.T) {
	consumeDeciding.Check(t, "Workflow.Witnesses.ConsumeDeciding.outsider_changes_then_app_decides")
}

func TestLean_Witnesses_ConsumeDeciding_other_app_then_app_decides(t *testing.T) {
	consumeDeciding.Check(t, "Workflow.Witnesses.ConsumeDeciding.other_app_then_app_decides")
}

func TestLean_Witnesses_ConsumeDeciding_later_delivered_decides(t *testing.T) {
	consumeDeciding.Check(t, "Workflow.Witnesses.ConsumeDeciding.later_delivered_decides")
}

var consumeBeforeDecides = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ConsumeBeforeDecides",
	"Workflow.Faults.ConsumeBeforeDecides.fires",
	"Workflow.Faults.ConsumeBeforeDecides.refutes",
	"Workflow.Faults.ConsumeBeforeDecides.control")

func TestLean_Faults_ConsumeBeforeDecides_fires(t *testing.T) {
	consumeBeforeDecides.Check(t, "Workflow.Faults.ConsumeBeforeDecides.fires")
}

func TestLean_Faults_ConsumeBeforeDecides_refutes(t *testing.T) {
	consumeBeforeDecides.Check(t, "Workflow.Faults.ConsumeBeforeDecides.refutes")
}

func TestLean_Faults_ConsumeBeforeDecides_control(t *testing.T) {
	consumeBeforeDecides.Check(t, "Workflow.Faults.ConsumeBeforeDecides.control")
}
