package api

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
)

// The catalogue's descriptions name no count of the tool specs, for the reason
// goingCatalogueDescription gives.
func TestTheCatalogueDescriptionsNameNoCountOfToolSpecs(t *testing.T) {
	t.Parallel()
	// Both versions hold one action per tool spec that writes, so two
	// of the three counts are one number: each is looked for once.
	counts := slices.Compact(slices.Sorted(slices.Values([]int{len(toolspec.DispatchTools), len(goingToolRoutes), len(goingtools.WritesV2())})))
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
