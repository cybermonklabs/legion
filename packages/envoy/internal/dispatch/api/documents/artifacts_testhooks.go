//go:build testhooks

package documents

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func (s *Server) quiesceDocuments(w http.ResponseWriter, r *http.Request) {
	s.RunTestHookEverywhere(w, r, core.TestHookCall{Hook: core.HookQuiesceDocuments})
}

// ArtifactFiltersForTest is the keys of the list's filters whose owners the handler knows, in order.
func ArtifactFiltersForTest() []string {
	keys := make([]string, 0, len(filterOwners))
	for _, filter := range filterOwners {
		keys = append(keys, filter.key)
	}
	return slices.Sorted(slices.Values(keys))
}
