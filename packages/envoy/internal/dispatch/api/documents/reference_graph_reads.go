package documents

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func registerBacklinkExcerpts(rows []displaymodel.ReferencedByWithTree, trees bool) {
	core.ShapeBuilt(trees, func(reader *core.DisplayTreeReader) {
		for index := range rows {
			reader.TextIn(texttrees.ModeOfKind(rows[index].Kind), &rows[index].ExcerptTree, rows[index].Excerpt)
		}
	})
}
