//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

// A review while the task stands held from its review step (the engine's hold_test.go:754-786): the decision is
// recorded on the held round's row, and the retry after the release settles it; a person's review of an earlier run
// decides nothing. The planted guard of before the change drops the held review, refuted by HeldReviewSettles.

var heldReview = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.HeldReview",
	"Workflow.Witnesses.HeldReview.held_from_round",
	"Workflow.Witnesses.HeldReview.held_review_recorded",
	"Workflow.Witnesses.HeldReview.held_own_review_recorded",
	"Workflow.Witnesses.HeldReview.release_settles",
	"Workflow.Witnesses.HeldReview.early_review_decides_nothing",
	"Workflow.Witnesses.HeldReview.held_review_settles")

func TestLean_Witnesses_HeldReview_held_from_round(t *testing.T) {
	heldReview.Check(t, "Workflow.Witnesses.HeldReview.held_from_round")
}
func TestLean_Witnesses_HeldReview_held_review_recorded(t *testing.T) {
	heldReview.Check(t, "Workflow.Witnesses.HeldReview.held_review_recorded")
}
func TestLean_Witnesses_HeldReview_held_own_review_recorded(t *testing.T) {
	heldReview.Check(t, "Workflow.Witnesses.HeldReview.held_own_review_recorded")
}
func TestLean_Witnesses_HeldReview_release_settles(t *testing.T) {
	heldReview.Check(t, "Workflow.Witnesses.HeldReview.release_settles")
}
func TestLean_Witnesses_HeldReview_early_review_decides_nothing(t *testing.T) {
	heldReview.Check(t, "Workflow.Witnesses.HeldReview.early_review_decides_nothing")
}
func TestLean_Witnesses_HeldReview_held_review_settles(t *testing.T) {
	heldReview.Check(t, "Workflow.Witnesses.HeldReview.held_review_settles")
}

var heldReviewDropped = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.HeldReviewDropped",
	"Workflow.Faults.HeldReviewDropped.fires",
	"Workflow.Faults.HeldReviewDropped.refutes",
	"Workflow.Faults.HeldReviewDropped.control")

func TestLean_Faults_HeldReviewDropped_fires(t *testing.T) {
	heldReviewDropped.Check(t, "Workflow.Faults.HeldReviewDropped.fires")
}
func TestLean_Faults_HeldReviewDropped_refutes(t *testing.T) {
	heldReviewDropped.Check(t, "Workflow.Faults.HeldReviewDropped.refutes")
}
func TestLean_Faults_HeldReviewDropped_control(t *testing.T) {
	heldReviewDropped.Check(t, "Workflow.Faults.HeldReviewDropped.control")
}
