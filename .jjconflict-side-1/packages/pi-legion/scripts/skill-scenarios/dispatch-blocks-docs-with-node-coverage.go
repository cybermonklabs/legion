// This file is the skill-scenario rig's, not Dispatch's: the coverage glue for a docs package
// declaring requirePreconditionCoverage(tree *pmdoc.Node, ops []model.EditOp, precondition
// model.EditPrecondition) error and no EditOutcome.UnguardedBlocks. The selector chooses this
// signature explicitly; the other parser calls are still Go's compiler's to judge.

package docs

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// skillScenariosCoverage calls this commit's three-argument node-tree check and answers no
// unguarded blocks, which this commit neither reads nor returns.
func skillScenariosCoverage(start *pmdoc.Node, ops []model.EditOp, precondition model.EditPrecondition, _ SkillScenariosTokens) ([]model.EditBlockPrecondition, error) {
	return nil, requirePreconditionCoverage(start, ops, precondition)
}

// skillScenariosUnguarded leaves the outcome unchanged: this commit holds no such member.
func skillScenariosUnguarded(outcome EditOutcome, _ []model.EditBlockPrecondition) EditOutcome {
	return outcome
}

// SkillScenariosUnguardedBlocks answers none: this commit's edit route has no such member.
func SkillScenariosUnguardedBlocks(EditOutcome) []model.EditBlockPrecondition {
	return nil
}
