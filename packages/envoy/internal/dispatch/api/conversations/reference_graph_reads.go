package conversations

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

func shapeItemBlocks(blocks *displaymodel.ItemBlocks, reader *texttrees.Reader) {
	mode := graphkit.GraphTextMode(blocks.Item)
	for index := range blocks.Blocks {
		reader.TextIn(mode, &blocks.Blocks[index].TextTree, pmdoc.PieceMarkdown(blocks.Blocks[index].Text))
	}
}

func (s *Server) withItemBlockTrees(r *http.Request, blocks *displaymodel.ItemBlocks) {
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	shapeItemBlocks(blocks, reader)
	reader.Resolve()
}
