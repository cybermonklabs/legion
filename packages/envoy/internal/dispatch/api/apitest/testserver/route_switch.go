//go:build testhooks

package testserver

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
)

// ServedRow is the row by which a server serves method at pattern under /api/v2, for a route with
// cases that a test makes of it.
func ServedRow(t *testing.T, served *api.ServerForTest, method, pattern string) core.RouteRowForTest {
	t.Helper()
	for _, route := range ServedRoutes(served) {
		if route.Method == method && route.Pattern == "/api/v2"+pattern {
			row := route.RouteRow
			row.Pattern = pattern
			return row
		}
	}
	t.Fatalf("the server serves no %s /api/v2%s", method, pattern)
	return core.RouteRowForTest{}
}

// RegisteredRow is the row of method at pattern under /api/v2 as s itself builds it.
func RegisteredRow(s *core.Server, method, pattern string) core.RouteRowForTest {
	for _, build := range core.RouteRegistryRowBuildersForTest(core.ApiRegistryForTest) {
		if row := build(s); row.Method == method && row.Pattern == pattern {
			return row
		}
	}
	panic("no row states " + method + " " + pattern)
}

// RegistriesWithRow is the routes that the package declares and one row more, which a server then
// reads from its own table as it reads the others.
func RegistriesWithRow(row func(*core.Server) core.RouteRow) core.RouteRegistriesForTest {
	registries := WithRouteRegistry(core.RouteRegistriesDeclarationsForTest(core.PackageRegistriesForTest()))
	withRow := core.NewRouteRegistryForTest(core.RouteRegistryFieldsForTest{
		Module:   core.RouteRegistryModuleForTest(core.ApiRegistryForTest),
		Defaults: *core.RouteRegistryDefaultsForTest(core.ApiRegistryForTest),
		Rows:     append(slices.Clone(core.RouteRegistryRowBuildersForTest(core.ApiRegistryForTest)), row),
	})
	*core.RouteRegistryDeclsForTest(withRow) = *core.RouteRegistryDeclsForTest(registries.Api)
	registries.Api = withRow
	return registries
}

// BesideRows serves rows beside what old serves, through the server that old runs on.
func BesideRows(served *api.ServerForTest, old http.Handler, rows ...core.RouteRowForTest) http.Handler {
	mux := http.NewServeMux()
	for _, row := range rows {
		for _, route := range requestkit.MountRowForTest(row) {
			mux.HandleFunc(route.Method+" "+route.Pattern, api.ServerRouteHandlerForTest(served, route))
		}
	}
	mux.Handle("/", old)
	return mux
}

// WithParameters is the query of a row with more parameters, as a route states it that reads a
// case's target beside the query of the case. Each of them holds one text.
func WithParameters(query any, names ...string) any {
	var fields []reflect.StructField
	if query != nil {
		for _, field := range reflect.VisibleFields(reflect.TypeOf(query)) {
			if !field.Anonymous && field.IsExported() {
				fields = append(fields, reflect.StructField{Name: field.Name, Type: field.Type, Tag: field.Tag})
			}
		}
	}
	for _, name := range names {
		fields = append(fields, reflect.StructField{Name: "Switched" + name, Type: reflect.TypeFor[*string](), Tag: reflect.StructTag(`query:"` + name + `"`)})
	}
	return reflect.New(reflect.StructOf(fields)).Elem().Interface()
}
