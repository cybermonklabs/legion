package graph

import (
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/blockwire"
)

func edgeKindsToRead(asked []string) []string {
	kinds := slices.Clone(asked)
	for _, edge := range blockwire.RenamedEdges {
		if asksByNewName(asked, edge) {
			kinds = append(kinds, edge.Old)
		}
	}
	return kinds
}

func nameEdgesAsAsked(edges []GraphEdgeRead, asked []string) {
	names := map[string]string{}
	for _, edge := range blockwire.RenamedEdges {
		if asksByNewName(asked, edge) {
			names[edge.Old] = edge.New
		}
	}
	for index := range edges {
		if name, renamed := names[edges[index].Kind]; renamed {
			edges[index].Kind = name
		}
	}
}

func asksByNewName(asked []string, edge blockwire.RenamedEdge) bool {
	named := func(name string) bool {
		return slices.ContainsFunc(asked, func(kind string) bool { return strings.TrimSpace(kind) == name })
	}
	return named(edge.New) && !named(edge.Old)
}
