//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

// Legion's own review of a cleared entry moves no commit (R27: "A review of another run moves nothing"): decideEach
// moves the reviewed commit only for the entry that stands with its task given (Run.given). The planted guard without
// given moves it, refuted by ReviewMovesOnlyGiven.

var clearedEntryReview = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.ClearedEntryReview",
	"Workflow.Witnesses.ClearedEntryReview.cleared_review_moves_nothing",
	"Workflow.Witnesses.ClearedEntryReview.given_review_moves_commit",
	"Workflow.Witnesses.ClearedEntryReview.promoted_review_moves_commit",
	"Workflow.Witnesses.ClearedEntryReview.promoted_old_review_moves_nothing",
	"Workflow.Witnesses.ClearedEntryReview.review_moves_only_given")

func TestLean_Witnesses_ClearedEntryReview_cleared_review_moves_nothing(t *testing.T) {
	clearedEntryReview.Check(t, "Workflow.Witnesses.ClearedEntryReview.cleared_review_moves_nothing")
}
func TestLean_Witnesses_ClearedEntryReview_given_review_moves_commit(t *testing.T) {
	clearedEntryReview.Check(t, "Workflow.Witnesses.ClearedEntryReview.given_review_moves_commit")
}
func TestLean_Witnesses_ClearedEntryReview_promoted_review_moves_commit(t *testing.T) {
	clearedEntryReview.Check(t, "Workflow.Witnesses.ClearedEntryReview.promoted_review_moves_commit")
}
func TestLean_Witnesses_ClearedEntryReview_promoted_old_review_moves_nothing(t *testing.T) {
	clearedEntryReview.Check(t, "Workflow.Witnesses.ClearedEntryReview.promoted_old_review_moves_nothing")
}
func TestLean_Witnesses_ClearedEntryReview_review_moves_only_given(t *testing.T) {
	clearedEntryReview.Check(t, "Workflow.Witnesses.ClearedEntryReview.review_moves_only_given")
}

var clearedEntryMoves = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ClearedEntryMoves",
	"Workflow.Faults.ClearedEntryMoves.fires",
	"Workflow.Faults.ClearedEntryMoves.refutes",
	"Workflow.Faults.ClearedEntryMoves.control")

func TestLean_Faults_ClearedEntryMoves_fires(t *testing.T) {
	clearedEntryMoves.Check(t, "Workflow.Faults.ClearedEntryMoves.fires")
}
func TestLean_Faults_ClearedEntryMoves_refutes(t *testing.T) {
	clearedEntryMoves.Check(t, "Workflow.Faults.ClearedEntryMoves.refutes")
}
func TestLean_Faults_ClearedEntryMoves_control(t *testing.T) {
	clearedEntryMoves.Check(t, "Workflow.Faults.ClearedEntryMoves.control")
}
