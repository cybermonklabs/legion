package docs

import (
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
)

func applyOperations(tree *pmdoc.Node, ops []model.EditOp) (editBatch, error) {
	return applyBatch(newBatchTree(tree), ops, nil, notInTransaction)
}
