package requestkit

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

func IndexesSplittingReaders(counted, visibilities []string, admitted func(nodeKind, visibility string) bool) []string {
	var splitting []string
	for _, nodeKind := range counted {
		for _, visibility := range visibilities {
			if visibility != graphstore.VisibilityProject && admitted(nodeKind, visibility) {
				splitting = append(splitting, "word counts: "+nodeKind+" at "+visibility)
			}
		}
	}
	return splitting
}

func RowVisibilityAdmitted(nodeKind, visibility string) bool {
	return graphstore.CheckVisibilityAdmitted(nodeKind, "indexed-node", visibility) == nil
}
