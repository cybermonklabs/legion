package issues

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

func newIssueReferencesRead(references model.IssueReferences, trees bool) core.IssueReferencesRead {
	read := core.IssueReferencesRead{Members: references.Members, Truncated: references.Truncated}
	texttrees.ShapeBuilt(trees, func(reader *texttrees.Reader) {
		read.Links = referenceLinkReads(references.Links, reader)
		read.LinkedFrom = referenceLinkReads(references.LinkedFrom, reader)
	})
	return read
}

func referenceLinkReads(rows []model.ReferenceLink, reader *texttrees.Reader) []core.ReferenceLinkRead {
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
