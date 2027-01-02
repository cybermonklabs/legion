package graph

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/blockwire"
)

// refuseOlderEdgeNames refuses a kind that names edges as /api/v1 alone still does.
func refuseOlderEdgeNames(asked []string) error {
	for _, edge := range blockwire.RenamedEdges {
		if asksFor(asked, edge.Old) {
			return core.Errorf(apicode.InvalidReference, "the edges %s are named %s: ask for kind=%s", edge.Old, edge.New, edge.New)
		}
	}
	return nil
}

// refuseUnnamedEdges refuses a kind=, that names no edge: an answer with no edges would say that the
// node has none.
func refuseUnnamedEdges(known, unknown []string) error {
	if len(known) > 0 || len(unknown) == 0 || slices.ContainsFunc(unknown, func(kind string) bool { return kind != "" }) {
		return nil
	}
	return core.Errorf(apicode.InvalidReference, "kind names no edge: ask for kind=<kind>,<kind>, or leave kind out for the edges of every kind")
}

func edgeKindsToRead(asked []string) []string {
	kinds := slices.Clone(asked)
	for _, edge := range blockwire.RenamedEdges {
		if asksFor(asked, edge.New) {
			kinds = append(kinds, edge.Old)
		}
	}
	return kinds
}

func nameEdgesOnce(edges []GraphEdgeRead) {
	for index := range edges {
		for _, edge := range blockwire.RenamedEdges {
			if edges[index].Kind == edge.Old {
				edges[index].Kind = edge.New
			}
		}
	}
}

func asksFor(asked []string, name string) bool {
	return slices.ContainsFunc(asked, func(kind string) bool { return strings.TrimSpace(kind) == name })
}
