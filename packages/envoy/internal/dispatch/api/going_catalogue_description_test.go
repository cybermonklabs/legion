package api

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// The catalogue's descriptions are committed in the OpenAPI documents, so a number of tool specs
// written into one would change a committed line with every tool spec any pull request adds: 32
// merges of main conflicted on that line in the 14 days to 2026-11-30 (dispatch://INFRA-6759).
// The answer carries its total, so the description names no count.
func TestTheCatalogueDescriptionsNameNoCountOfToolSpecs(t *testing.T) {
	t.Parallel()
	// goingToolRoutes and goingToolRoutesV2 hold one action each per tool spec that writes, so two
	// of the three counts are one number: each is looked for once.
	counts := slices.Compact(slices.Sorted(slices.Values([]int{len(contracts.DispatchTools), len(goingToolRoutes), len(goingToolRoutesV2)})))
	for _, name := range []string{"GET " + goingCataloguePath, "GET /api/v2/going-actions"} {
		var description string
		for _, route := range (&server{}).routes() {
			if route.Method+" "+route.Pattern == name {
				description = route.Description
			}
		}
		if description == "" {
			t.Fatalf("no route %s, so this check reads nothing", name)
		}
		words := strings.FieldsFunc(description, func(r rune) bool { return r < '0' || r > '9' })
		for _, count := range counts {
			if slices.Contains(words, strconv.Itoa(count)) {
				t.Errorf("%s's description names %d, a count of the tool specs", name, count)
			}
		}
	}
}
