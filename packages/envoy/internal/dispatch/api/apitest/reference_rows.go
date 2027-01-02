package apitest

import (
	"net/url"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/blockwire"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func ReferenceRowsEdgeKinds() []string {
	return slices.DeleteFunc(append(slices.Clone(blockwire.GraphEdgeKinds), pmdoc.LinkKinds()...), func(kind string) bool {
		return slices.ContainsFunc(blockwire.RenamedEdges, func(edge blockwire.RenamedEdge) bool { return edge.Old == kind })
	})
}

var ReferenceRowsNodeKinds = []string{
	"artifact", "ask", "ask_block", "block", "comment", "comment_block", "component", "constraint", "interaction", "issue", "lens",
	"lens_block", "lens_kind", "message", "message_block", "person", "result", "risk", "role", "session",
}

func ReferenceRowsQuery(reference, surface string) url.Values {
	return url.Values{
		"to": {reference}, "surface": {surface},
		"kind": {strings.Join(ReferenceRowsEdgeKinds(), ",")}, "node_kind": {strings.Join(ReferenceRowsNodeKinds, ",")},
	}
}
