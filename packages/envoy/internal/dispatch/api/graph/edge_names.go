package graph

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/blockwire"
)

func edgeKindsToRead(asked []string) []string {
	kinds := slices.Clone(asked)
	for _, edge := range blockwire.RenamedEdges {
		if asksFor(asked, edge.New) && !asksFor(asked, edge.Old) {
			kinds = append(kinds, edge.Old)
		}
	}
	return kinds
}

func nameEdgesAsAsked(edges []GraphEdgeRead, asked []string) {
	asksForNone := !slices.ContainsFunc(asked, func(kind string) bool { return strings.TrimSpace(kind) != "" })
	names := map[string]string{}
	for _, edge := range blockwire.RenamedEdges {
		if asksFor(asked, edge.New) && !asksFor(asked, edge.Old) || asksForNone && edge.Old != "answers" {
			names[edge.Old] = edge.New
		}
	}
	for index := range edges {
		if name, renamed := names[edges[index].Kind]; renamed {
			edges[index].Kind = name
		}
	}
}

func asksFor(asked []string, name string) bool {
	return slices.ContainsFunc(asked, func(kind string) bool { return strings.TrimSpace(kind) == name })
}
