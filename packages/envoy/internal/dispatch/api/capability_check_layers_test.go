package api

import (
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/capabilitycensus"
)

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

func censusName(fn any) string {
	name := runtime.FuncForPC(reflect.ValueOf(fn).Pointer()).Name()
	name = name[strings.LastIndex(name, "/")+1:]
	return strings.NewReplacer("(*", "", ")", "").Replace(name)
}
