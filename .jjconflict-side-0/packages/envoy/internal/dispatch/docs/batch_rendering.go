package docs

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const wholeCauseNoRendering = "no held rendering"
const wholeCauseSchemaInstall = "schema install"

func (w *liveWrite) spliceInto() (*layoutRendering, string) {
	var held *layoutRendering
	if w.tree != nil {
		if w.layout == nil {
			return nil, wholeCauseNoRendering
		}
		held = layoutRenderingWith(w.layout.Schema(), w.markdown, w.offsets, w.layout)
	} else {
		held = w.pointRendering
	}
	if held == nil {
		return nil, wholeCauseNoRendering
	}
	if !held.madeUnder(pmdoc.ServedSchema()) {
		return nil, wholeCauseSchemaInstall
	}
	return held, ""
}

func loadHeldTotals(ctx context.Context, id string, write *liveWrite) error {
	if write == nil {
		return nil
	}
	held, _ := write.spliceInto()
	if held == nil || held.layout == nil || held.layout.BlocksMeasured() || held.layout.HoldsDocumentTotals() {
		return nil
	}
	if write.totals != nil && write.totals.markdown == held.markdown && write.totals.schema == held.schema {
		return nil
	}
	tx, joined := txFromContext(ctx)
	if !joined {
		return errUnjoined
	}
	totals, stored, err := readStoredTotals(ctx, tx, id, held.markdown, held.schema)
	if err != nil || !stored {
		return err
	}
	write.totals = &heldTotals{markdown: held.markdown, schema: held.schema, totals: totals}
	return nil
}

func heldBatchLayout(write *liveWrite) (*pmdoc.Layout, string) {
	if write == nil {
		return nil, ""
	}
	held, _ := write.spliceInto()
	if held == nil {
		return nil, ""
	}
	layout := held.layout.ForEdit()
	if !layout.BlocksMeasured() && !layout.HoldsDocumentTotals() && write.totals != nil && write.totals.markdown == held.markdown && write.totals.schema == layout.Schema() {
		layout = layout.WithDocumentTotals(write.totals.totals)
	}
	write.batchLayout, write.totalsCause, write.indexHeld = layout, held.totalsCause, held.indexHeld
	return layout, held.markdown
}

func measureOwedIndexTotals(batch *sparseBatch, write *liveWrite) error {
	layout := batch.layout
	if layout == nil || layout.BlocksMeasured() || layout.HoldsDocumentTotals() || layout.TransactionReaderRefused() {
		return nil
	}
	if write != nil && !write.owedIndex && !write.totalsMeasured {
		site, cause := indexWholeSite, wholeCauseOwedIndex
		if write.indexHeld {
			site, cause = totalsWholeSite, write.totalsCause
		}
		write.scope.countWhole(site, cause)
	}
	if err := batch.fillAll(); err != nil {
		return err
	}
	measured, err := layout.WithMeasuredTotals(batch.markdown, func(index int) (*pmdoc.Node, error) {
		block, _ := batch.doc.Block(index)
		return block, nil
	})
	if err != nil {
		return err
	}
	batch.layout = measured
	if write != nil {
		write.batchLayout = measured
		if write.indexHeld {
			write.totalsMeasured = true
		} else {
			write.owedIndex = true
		}
	}
	return nil
}

func beforeLayoutOf(write *liveWrite, held *pmdoc.Layout) *pmdoc.Layout {
	if write == nil || write.batchLayout == nil || held == nil || !write.batchLayout.SameRendering(held) {
		return held
	}
	return write.batchLayout
}
