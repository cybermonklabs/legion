package api

import (
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

// nativeOptionRead is a block ask's options, whose trees come from its document's own option
// lines (resolveNativeOptions).
type nativeOptionRead struct {
	artifactID, blockID string
	options             []askOptionRead
}

// resolveNativeOptions registers the trees of each block ask's options. The document's option
// lines are a source of formulas, never of other drawing: an option's label and description each
// draw from the document's line only where that text holds a formula, and otherwise from the
// row's text; a build that creates math writes every line in the math grammar, so the grammar
// decides nothing. Every option draws from its row where the document no longer holds its block -
// a retracted ask keeps its block pointer - where settlement cannot read the block, and where the
// document's options are not the row's, since the row follows the document only when settlement
// writes it. A reader with no sources reads every option from its row.
func (r *displayTreeReader) resolveNativeOptions() error {
	if len(r.nativeOptions) == 0 {
		return nil
	}
	renderings, err := r.readNativeOptions()
	if err != nil {
		return err
	}
	for _, read := range r.nativeOptions {
		options, held := renderings[read.artifactID][read.blockID]
		held = held && slices.EqualFunc(options, read.options, func(native docs.AskOptionRendering, option askOptionRead) bool {
			return native.Option.Label == option.Label && native.Option.Description == option.Description
		})
		for index := range read.options {
			option := &read.options[index]
			var native docs.AskOptionRendering
			if held {
				native = options[index]
			}
			r.optionText(&option.LabelTree, native.Label, option.Label)
			r.optionText(&option.DescriptionTree, native.Description, option.Description)
		}
	}
	return nil
}

// optionText registers field as the document's text where that text holds a formula, which it
// writes in the math grammar, and as the row's own text otherwise; a zero text holds none.
func (r *displayTreeReader) optionText(field *displaymodel.DisplayTree, text docs.AskTextRendering, row string) {
	if text.Formula {
		r.rendering(field, text.Markdown, true)
		return
	}
	r.text(field, row)
}

// readNativeOptions reads the option lines of every block ask this read shows, by document and
// block id, reading each document once for all of its asks: at a cut, the version the cut shows.
func (r *displayTreeReader) readNativeOptions() (map[string]map[string][]docs.AskOptionRendering, error) {
	renderings := map[string]map[string][]docs.AskOptionRendering{}
	if r.sources == nil {
		return renderings, nil
	}
	blocks := map[string][]string{}
	for _, read := range r.nativeOptions {
		blocks[read.artifactID] = append(blocks[read.artifactID], read.blockID)
	}
	_, atCut := asof.CutFrom(r.ctx)
	for artifactID, blockIDs := range blocks {
		if atCut {
			markdown, _, stamp, _, err := r.sources.versionAtTheCut(r.ctx, artifactID, false)
			if err != nil {
				return nil, fmt.Errorf("read native option labels: %w", err)
			}
			renderings[artifactID] = docs.AskBlockOptionRenderings(markdown, blockIDs, stamp)
			continue
		}
		byBlock, err := r.sources.deps.Docs.AskOptionRenderings(r.ctx, artifactID, blockIDs)
		if err != nil {
			return nil, fmt.Errorf("read native option labels: %w", err)
		}
		renderings[artifactID] = byBlock
	}
	return renderings, nil
}
