//go:build testhooks

package testserver

import (
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var frozenRoutes = sync.OnceValue(func() map[string]bool {
	frozen := map[string]bool{}
	for _, route := range *core.RouteRegistryDeclsForTest(core.PackageRegistries().V1Legacy) {
		frozen[route.Method+" "+route.Pattern] = true
	}
	return frozen
})

// RequireFrozenRows refuses the row of a list's own file whose route is not a frozen /api/v1 one.
// A change of one module edits that module's file, and a frozen route changes with none.
func RequireFrozenRows(t *testing.T, list string, rows ...string) {
	t.Helper()
	if len(frozenRoutes()) == 0 {
		t.Fatal("no frozen route is declared, so no row can be held to them")
	}
	for _, row := range apitest.StrayRows(frozenRoutes(), rows) {
		t.Errorf("%s holds %s in its own file, and that is no frozen route: move the row to the file of the route's module, module_<module>.go or module_<module>_test.go", list, row)
	}
}

// RequireFrozenLibraryRows is RequireFrozenRows for the lists of this package and of apitest, whose
// own tests link no route.
func RequireFrozenLibraryRows(t *testing.T) {
	t.Helper()
	for _, list := range []string{"GetWriteDrives", "ReadRowDrives"} {
		RequireFrozenRows(t, list, apitest.OwnKeys(list)...)
	}
	for _, row := range apitest.OwnPart(&AsOfEqualityRows) {
		RequireFrozenRows(t, "AsOfEqualityRows", row.Route)
	}
	seeds := &UnreadableRowSeeds{}
	for _, write := range apitest.BeforeModules(seeds.RouteWrites(), unreadableRowWritesByModule, func(added func(*UnreadableRowSeeds) []UnreadableRowWrite) []UnreadableRowWrite { return added(seeds) }) {
		RequireFrozenRows(t, "RouteWrites", write.Route)
	}
}
