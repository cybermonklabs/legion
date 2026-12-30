package conversations

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func shapeItemBlocks(blocks *displaymodel.ItemBlocks, reader *core.DisplayTreeReader) {
	mode := core.GraphTextMode(blocks.Item)
	for index := range blocks.Blocks {
		reader.TextIn(mode, &blocks.Blocks[index].TextTree, pmdoc.PieceMarkdown(blocks.Blocks[index].Text))
	}
}

func (s *Server) withItemBlockTrees(r *http.Request, blocks *displaymodel.ItemBlocks) {
	reader := s.ReadDisplayTrees(r.Context(), core.WantsDisplayTrees(r))
	shapeItemBlocks(blocks, reader)
	reader.Resolve()
}
