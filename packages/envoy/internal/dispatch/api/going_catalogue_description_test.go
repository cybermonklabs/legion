package api

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// The catalogue's descriptions name no count of the tool specs that a tool spec added changes, for
// the reason goingCatalogueDescription gives. GET /api/v2/going-actions names its own count, of
// the tools goingToolRoutesV2 holds, from that table.
func TestTheCatalogueDescriptionsNameNoCountOfToolSpecs(t *testing.T) {
	t.Parallel()
	// The counts a tool spec added changes: the tool specs, the ones that write (goingWriteTools
	// holds one entry each), and the ones GET /api/v1/going/catalogue serves (those of them
	// goingWriteTools marks Proposed). goingToolRoutesV2 holds the tools that write of /api/v2's
	// freeze, and the /api/v2 description names its count, which no tool spec added changes. Two
	// of the counts can be one number: each is looked for once.
	proposed := 0
	for _, tool := range goingWriteTools {
		if tool.Proposed {
			proposed++
		}
	}
	counts := slices.Compact(slices.Sorted(slices.Values([]int{len(contracts.DispatchTools), len(goingWriteTools), proposed})))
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
