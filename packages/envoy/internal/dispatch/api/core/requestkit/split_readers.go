package requestkit

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func IndexesSplittingReaders(graphs []store.MeaningGraphKind, counted, visibilities []string, admitted func(nodeKind, visibility string) bool) []string {
	var splitting []string
	name := func(index string, nodeKinds []string) {
		for _, nodeKind := range nodeKinds {
			for _, visibility := range visibilities {
				if visibility != graphstore.VisibilityProject && admitted(nodeKind, visibility) {
					splitting = append(splitting, index+": "+nodeKind+" at "+visibility)
				}
			}
		}
	}
	for _, graph := range graphs {
		name(graph.Key+" graph", graph.NodeKinds)
	}
	name("word counts", counted)
	return splitting
}

func RowVisibilityAdmitted(nodeKind, visibility string) bool {
	return graphstore.CheckVisibilityAdmitted(nodeKind, "indexed-node", visibility) == nil
}
