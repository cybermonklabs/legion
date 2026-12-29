package docs

import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

func measuredEditRendering(tree *pmdoc.SparseDocument, markdown string, layout *pmdoc.Layout) error {
	if layout == nil || layout.BlocksMeasured() || layout.HoldsDocumentTotals() {
		return nil
	}
	return layout.MeasureBlocks(markdown, func(index int) (*pmdoc.Node, error) {
		block, read := tree.Block(index)
		if !read {
			return nil, pmdoc.ErrStandIn
		}
		return block, nil
	})
}

func refuseEditedReadback(from, now *pmdoc.Layout, before, after *pmdoc.SparseDocument, runs []pmdoc.BlockRun) error {
	if from != nil && from.WriteReadsBackWithLayout(now, before, after, runs) {
		return nil
	}
	wholeBefore, err := before.Whole()
	if err != nil {
		return err
	}
	wholeAfter, err := after.Whole()
	if err != nil {
		return err
	}
	return pmdoc.RefuseMisreadWrite(wholeBefore, wholeAfter)
}

func storedEditReadback(from, now *pmdoc.Layout, before, after *pmdoc.SparseDocument, previous, markdown string) (pmdoc.StoredVerdict, error) {
	if from != nil && now != nil {
		if verdict, cause := now.StoredVerdictFromBlocks(from, before, after); cause == "" {
			return verdict, nil
		}
	}
	var wholeBefore *pmdoc.Node
	var err error
	if before != nil {
		wholeBefore, err = before.Whole()
		if err != nil {
			return pmdoc.StoredVerdict{}, err
		}
	}
	wholeAfter, err := after.Whole()
	if err != nil {
		return pmdoc.StoredVerdict{}, err
	}
	return pmdoc.RefuseMisreadStored(wholeBefore, previous, wholeAfter, markdown)
}
