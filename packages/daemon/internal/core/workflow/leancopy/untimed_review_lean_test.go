//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

// A person's untimed review (INFRA-3570 spec v109, R27, "A review of an earlier run"; earlierRound in
// workflow/review.go): a person's request for changes with no submission time decides the round, and the same review
// submitted more than 10 seconds before the run's start decides nothing. The planted fault reads the untimed review as
// of an earlier run, refuted by UntimedPersonDecides, with a same-state control.

var untimedReview = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.UntimedReview",
	"Workflow.Witnesses.UntimedReview.untimed_person_decides",
	"Workflow.Witnesses.UntimedReview.timed_before_start_decides_nothing")

func TestLean_Witnesses_UntimedReview_untimed_person_decides(t *testing.T) {
	untimedReview.Check(t, "Workflow.Witnesses.UntimedReview.untimed_person_decides")
}

func TestLean_Witnesses_UntimedReview_timed_before_start_decides_nothing(t *testing.T) {
	untimedReview.Check(t, "Workflow.Witnesses.UntimedReview.timed_before_start_decides_nothing")
}

var untimedReviewEarlier = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.UntimedReviewEarlier",
	"Workflow.Faults.UntimedReviewEarlier.fires",
	"Workflow.Faults.UntimedReviewEarlier.refutes",
	"Workflow.Faults.UntimedReviewEarlier.copy_decides",
	"Workflow.Faults.UntimedReviewEarlier.control")

func TestLean_Faults_UntimedReviewEarlier_fires(t *testing.T) {
	untimedReviewEarlier.Check(t, "Workflow.Faults.UntimedReviewEarlier.fires")
}

func TestLean_Faults_UntimedReviewEarlier_refutes(t *testing.T) {
	untimedReviewEarlier.Check(t, "Workflow.Faults.UntimedReviewEarlier.refutes")
}

func TestLean_Faults_UntimedReviewEarlier_copy_decides(t *testing.T) {
	untimedReviewEarlier.Check(t, "Workflow.Faults.UntimedReviewEarlier.copy_decides")
}

func TestLean_Faults_UntimedReviewEarlier_control(t *testing.T) {
	untimedReviewEarlier.Check(t, "Workflow.Faults.UntimedReviewEarlier.control")
}
