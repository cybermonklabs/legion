package api

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// meaningGraphsSplittingReaders answers, as "<graph> graph: <node kind> at <visibility>", each
// node kind of graphs that admitted takes at a visibility other than project and that its graph
// does not leave out (store.MeaningGraphKind.LeavesOut). A node at such a visibility is a row only
// some readers of its project may read, and a graph holds every copy of its kind in its project, so
// a walk of that graph in which the row takes a place can answer the project's other readers
// otherwise than a walk without it. Every reader of a project walks its graphs only while this
// answers nothing.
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
