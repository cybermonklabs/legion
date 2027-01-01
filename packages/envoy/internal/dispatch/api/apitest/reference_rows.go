package apitest

import (
	"net/url"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/blockwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

func ReferenceRowsEdgeKinds() []string {
	return append(slices.Clone(blockwire.GraphEdgeKinds), pmdoc.LinkKinds()...)
}

var ReferenceRowsNodeKinds = []string{
	"artifact", "ask", "ask_block", "block", "comment", "comment_block", "component", "constraint", "interaction", "issue", "lens",
	"lens_block", "lens_kind", "message", "message_block", "page", "person", "result", "risk", "role", "session",
}

func ReferenceRowsQuery(reference, surface string) url.Values {
	return url.Values{
		"to": {reference}, "surface": {surface},
		"kind": {strings.Join(ReferenceRowsEdgeKinds(), ",")}, "node_kind": {strings.Join(ReferenceRowsNodeKinds, ",")},
	}
}
