//go:build testhooks

package testserver

import (
	"iter"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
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

// RegistriesWithRows is the routes that the package declares and rows, which a server then reads
// from its own table as it reads the others. A row takes the place of one at its own address.
func RegistriesWithRows(rows ...func(*core.Server) core.RouteRow) core.RouteRegistriesForTest {
	return RegistriesInPlaceOf(nil, rows...)
}

// RegistriesInPlaceOf is RegistriesWithRows without the rows of gone, each named as in
// "GET /issues/{key}".
func RegistriesInPlaceOf(gone []string, rows ...func(*core.Server) core.RouteRow) core.RouteRegistriesForTest {
	server := api.NewServerForTest(core.ServerFieldsForTest{}).Server
	taken := map[string]bool{}
	for _, name := range gone {
		taken[name] = true
	}
	for _, build := range rows {
		row := build(server)
		taken[row.Method+" "+row.Pattern] = true
	}
	builders := slices.DeleteFunc(slices.Clone(core.RouteRegistryRowBuildersForTest(core.ApiRegistryForTest)), func(build func(*core.Server) core.RouteRow) bool {
		row := build(server)
		return taken[row.Method+" "+row.Pattern]
	})
	registries := WithRouteRegistry(core.RouteRegistriesDeclarationsForTest(core.PackageRegistriesForTest()))
	withRow := core.NewRouteRegistryForTest(core.RouteRegistryFieldsForTest{
		Module:   core.RouteRegistryModuleForTest(core.ApiRegistryForTest),
		Defaults: *core.RouteRegistryDefaultsForTest(core.ApiRegistryForTest),
		Rows:     append(builders, rows...),
	})
	*core.RouteRegistryDeclsForTest(withRow) = *core.RouteRegistryDeclsForTest(registries.Api)
	registries.Api = withRow
	return registries
}

// ServedWithRows is each of routes with itself as its row, and a route with cases once with the
// entry of each of its cases, which holds the rules that the route does not state.
func ServedWithRows(routes []core.ApiRouteForTest) iter.Seq2[core.ApiRouteForTest, core.ApiRouteForTest] {
	return func(yield func(served, row core.ApiRouteForTest) bool) {
		for index, served := range routes {
			for row := range core.AnsweringRoutes(routes[index : index+1]) {
				if !yield(served, *row) {
					return
				}
			}
		}
	}
}

// AddressOf is the address at which served answers a request for path, the address of row itself. For
// the entry of a case that is the address of served, with what path names in its query.
func AddressOf(served, row core.ApiRouteForTest, path string) string {
	for _, entry := range served.Entries {
		if entry.Route.Pattern != row.Pattern {
			continue
		}
		query, values := url.Values{}, strings.Split(path, "/")
		for index, segment := range strings.Split(row.Pattern, "/") {
			if wildcard := strings.Trim(segment, "{}"); wildcard != segment {
				query.Set(entry.Path[wildcard], values[index])
			}
		}
		if entry.DryRun {
			query.Set("dry_run", "true")
		}
		return served.Pattern + "?" + query.Encode()
	}
	return path
}

// RunningInstead is route with handler in place of its own, and of that of each entry of its cases.
func RunningInstead(route core.ApiRouteForTest, handler http.HandlerFunc) core.ApiRouteForTest {
	route.Handler = handler
	route.Entries = slices.Clone(route.Entries)
	for index := range route.Entries {
		route.Entries[index].Route.Handler = handler
	}
	return route
}

// BesideRows serves rows beside what old serves, through the server that old runs on. It panics for
// a row with cases that no server starts with.
func BesideRows(served *api.ServerForTest, old http.Handler, rows ...core.RouteRowForTest) http.Handler {
	mux := http.NewServeMux()
	for _, row := range rows {
		routes := requestkit.MountRowForTest(row)
		if faults := api.ServerCaseFaultsForTest(served, routes); len(faults) > 0 {
			panic("no server starts with this row: " + faults[0])
		}
		for _, route := range routes {
			mux.HandleFunc(route.Method+" "+route.Pattern, api.ServerRouteHandlerForTest(served, route))
		}
	}
	mux.Handle("/", old)
	return mux
}

// WithParameters is the query of a row with more parameters, as a route states it that reads a
// case's target beside the query of the case. Each of them holds one text.
func WithParameters(query any, names ...string) any {
	tags := make([]reflect.StructTag, len(names))
	for index, name := range names {
		tags[index] = reflect.StructTag(`query:"` + name + `"`)
	}
	return withFields(query, tags)
}

// WithKinds is query with the parameter kind beside its own, which takes one of kinds.
func WithKinds(query any, kinds ...string) any {
	return withFields(query, []reflect.StructTag{reflect.StructTag(`query:"kind" enum:"` + strings.Join(kinds, ",") + `"`)})
}

func withFields(query any, tags []reflect.StructTag) any {
	var fields []reflect.StructField
	if query != nil {
		for _, field := range reflect.VisibleFields(reflect.TypeOf(query)) {
			if !field.Anonymous && field.IsExported() {
				fields = append(fields, reflect.StructField{Name: field.Name, Type: field.Type, Tag: field.Tag})
			}
		}
	}
	for index, tag := range tags {
		fields = append(fields, reflect.StructField{Name: "Switched" + strconv.Itoa(index), Type: reflect.TypeFor[*string](), Tag: tag})
	}
	return reflect.New(reflect.StructOf(fields)).Elem().Interface()
}
