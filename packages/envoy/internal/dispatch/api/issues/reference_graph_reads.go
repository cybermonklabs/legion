package issues

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

func newIssueReferencesRead(references model.IssueReferences, trees bool) IssueReferencesRead {
	read := IssueReferencesRead{Members: references.Members, Truncated: references.Truncated}
	texttrees.ShapeBuilt(trees, func(reader *texttrees.Reader) {
		read.Links = referenceLinkReads(references.Links, reader)
		read.LinkedFrom = referenceLinkReads(references.LinkedFrom, reader)
	})
	return read
}

func referenceLinkReads(rows []model.ReferenceLink, reader *texttrees.Reader) []ReferenceLinkRead {
	if rows == nil {
		return nil
	}
	reads := make([]ReferenceLinkRead, len(rows))
	for index, row := range rows {
		reads[index] = ReferenceLinkRead{Node: row.Node, Name: row.Name, Kinds: row.Kinds, Via: row.Via}
		graphkit.RegisterGraphText(reader, row.Node, "", &reads[index].NameTree, row.Name, core.BlockTreeSource{})
	}
	return reads
}

type ReferenceLinkRead struct {
	Node     model.GraphNode          `json:"node"`
	Name     string                   `json:"name"`
	Kinds    []string                 `json:"kinds"`
	Via      model.ReferenceVia       `json:"via"`
	NameTree displaymodel.DisplayTree `json:"name_tree,omitempty"`
}

type IssueReferencesRead struct {
	Members    []model.ReferenceMember `json:"members"`
	Truncated  bool                    `json:"truncated"`
	Links      []ReferenceLinkRead     `json:"links"`
	LinkedFrom []ReferenceLinkRead     `json:"linked_from"`
}
