package api

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A graph holds every copy of its kind in a project, so a row only some readers may read
// could change the other readers' approximate results even when the walk filters that row out.
func meaningGraphsSplittingReaders(graphs []store.MeaningGraphKind, visibilities []string, admitted func(nodeKind, visibility string) bool) []string {
	var splitting []string
	for _, graph := range graphs {
		for _, nodeKind := range graph.NodeKinds {
			for _, visibility := range visibilities {
				if visibility == graphstore.VisibilityProject || slices.Contains(graph.LeavesOut, visibility) || !admitted(nodeKind, visibility) {
					continue
				}
				splitting = append(splitting, graph.Key+" graph: "+nodeKind+" at "+visibility)
			}
		}
	}
	return splitting
}

func meaningGraphVisibilityAdmitted(nodeKind, visibility string) bool {
	return graphstore.CheckVisibilityAdmitted(nodeKind, "meaning-graph-node", visibility) == nil
}
