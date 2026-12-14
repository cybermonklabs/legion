package api

import (
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

// nativeOptionRead is a block ask's options, whose trees come from its document's own option
// lines (resolveNativeOptions).
type nativeOptionRead struct {
	artifactID, blockID string
	options             []askOptionRead
}

// resolveNativeOptions registers the trees of each block ask's options from its document's option
// lines. An ask keeps the trees of its row's own labels where its document no longer holds its
// block - a retracted ask keeps its block pointer - and where the document's options are not the
// row's, since the row follows the document only when settlement writes it. A reader with no
// sources reads every option from its row.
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
		if !held || !slices.EqualFunc(options, read.options, func(native docs.AskOptionRendering, option askOptionRead) bool {
			return native.Option.Label == option.Label && native.Option.Description == option.Description
		}) {
			for index := range read.options {
				option := &read.options[index]
				r.text(&option.LabelTree, option.Label)
				r.text(&option.DescriptionTree, option.Description)
			}
			continue
		}
		for index := range read.options {
			option := &read.options[index]
			r.rendering(&option.LabelTree, options[index].Label.Markdown, options[index].Label.Read.ReadsMath())
			r.rendering(&option.DescriptionTree, options[index].Description.Markdown, options[index].Description.Read.ReadsMath())
		}
	}
	return nil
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
		var byBlock map[string][]docs.AskOptionRendering
		var err error
		if atCut {
			var markdown string
			var stamp *int
			if markdown, _, stamp, _, err = r.sources.versionAtTheCut(r.ctx, artifactID, false); err == nil {
				byBlock, err = docs.AskBlockOptionRenderings(markdown, blockIDs, stamp)
			}
		} else {
			byBlock, err = r.sources.deps.Docs.AskOptionRenderings(r.ctx, artifactID, blockIDs)
		}
		if err != nil {
			return nil, fmt.Errorf("read native option labels: %w", err)
		}
		renderings[artifactID] = byBlock
	}
	return renderings, nil
}
