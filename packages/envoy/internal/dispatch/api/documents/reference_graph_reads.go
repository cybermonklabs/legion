package documents

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

func registerBacklinkExcerpts(rows []displaymodel.ReferencedByWithTree, trees bool) {
	texttrees.ShapeBuilt(trees, func(reader *texttrees.Reader) {
		for index := range rows {
			reader.TextIn(texttrees.ModeOfKind(rows[index].Kind), &rows[index].ExcerptTree, rows[index].Excerpt)
		}
	})
}

type ArtifactReferencesRead struct {
	Outgoing     []model.OutgoingReference           `json:"outgoing"`
	ReferencedBy []displaymodel.ReferencedByWithTree `json:"referenced_by"`
}
