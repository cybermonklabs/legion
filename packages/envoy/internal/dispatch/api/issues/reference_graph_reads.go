package issues

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func newIssueReferencesRead(references model.IssueReferences, trees bool) core.IssueReferencesRead {
	read := core.IssueReferencesRead{Members: references.Members, Truncated: references.Truncated}
	core.ShapeBuilt(trees, func(reader *core.DisplayTreeReader) {
		read.Links = referenceLinkReads(references.Links, reader)
		read.LinkedFrom = referenceLinkReads(references.LinkedFrom, reader)
	})
	return read
}

func referenceLinkReads(rows []model.ReferenceLink, reader *core.DisplayTreeReader) []core.ReferenceLinkRead {
	if rows == nil {
		return nil
	}
	reads := make([]core.ReferenceLinkRead, len(rows))
	for index, row := range rows {
		reads[index] = core.ReferenceLinkRead{Node: row.Node, Name: row.Name, Kinds: row.Kinds, Via: row.Via}
		core.RegisterGraphText(reader, row.Node, "", &reads[index].NameTree, row.Name, core.BlockTreeSource{})
	}
	return reads
}
