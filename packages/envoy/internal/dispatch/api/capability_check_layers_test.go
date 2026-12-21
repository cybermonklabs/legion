package api

import (
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/capabilitycensus"
)

// TestTheCensusNamesTheLayersThatWrapTheCapabilityCheck holds capabilitycensus.Stops.CheckLayers to
// the rows of routeLayerTable whose applies holds for the mounted capability route, by each row's
// wrap function. The census admits, on the walk of the route's writes, only the types those rows'
// wrappers convert: a row that wraps the route and is not named would hide a writer its wrapper
// hands the handler, and a named row that does not wrap it would let the walk enter one no request
// of the route meets.
func TestTheCensusNamesTheLayersThatWrapTheCapabilityCheck(t *testing.T) {
	t.Parallel()
	routes := (&server{}).routes()
	index := slices.IndexFunc(routes, func(route apiRoute) bool { return route.Method+" "+route.Pattern == introspectionCheck })
	if index < 0 {
		t.Fatalf("the table mounts no %s", introspectionCheck)
	}
	var wrapping []string
	for _, layer := range routeLayerTable {
		if layer.applies(&routes[index]) {
			wrapping = append(wrapping, censusName(layer.wrap))
		}
	}
	if named := capabilitycensus.Stops.CheckLayers; !slices.Equal(named, wrapping) {
		t.Errorf("capabilitycensus.Stops.CheckLayers is %q, want the rows that wrap %s, in the table's order: %q", named, introspectionCheck, wrapping)
	}
}

// censusName is fn's name as the census writes it: a method of server "api.server.<name>".
func censusName(fn any) string {
	name := runtime.FuncForPC(reflect.ValueOf(fn).Pointer()).Name()
	name = name[strings.LastIndex(name, "/")+1:]
	return strings.NewReplacer("(*", "", ")", "").Replace(name)
}
