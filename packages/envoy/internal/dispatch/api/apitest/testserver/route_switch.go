//go:build testhooks

package testserver

import (
	"encoding/json"
	"iter"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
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

// RunningInstead is route with handler in place of its own, and of that of each entry of its cases.
func RunningInstead(route core.ApiRouteForTest, handler http.HandlerFunc) core.ApiRouteForTest {
	route.Handler = handler
	route.Entries = slices.Clone(route.Entries)
	for index := range route.Entries {
		route.Entries[index].Route.Handler = handler
	}
	return route
}

// Asked is the method, the target and the body that a client sends.
type Asked struct {
	Method string
	Target string
	Body   any
}

// AtPublicAddress is a request written for the method and the pattern of route, as a client sends
// it. An entry of a case answers at no address of its own, so its request goes to the address of
// the route of table that serves it, with the query or the body that chooses the case. Where a
// parameter chooses the case and neither target nor a wildcard of the pattern gives it, it names an
// id that nothing has.
func AtPublicAddress(t testing.TB, table []core.ApiRouteForTest, route core.ApiRouteForTest, target string, body any) Asked {
	t.Helper()
	if !route.Ref.Entry {
		return Asked{route.Method, target, body}
	}
	served, entry := caseServing(t, table, route)
	name := route.Method + " " + route.Pattern
	fields := map[string]string{}
	mux, matched := http.NewServeMux(), false
	mux.HandleFunc(name, func(_ http.ResponseWriter, r *http.Request) {
		matched = true
		for wildcard, field := range entry.Path {
			fields[field] = r.PathValue(wildcard)
		}
	})
	mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(route.Method, target, nil))
	if !matched {
		t.Fatalf("the target %s is none of the entry %s", target, name)
	}
	if served.By.Value != "" {
		fields[served.By.Value] = entry.Name
	}
	declared, err := core.V2QuerySchemaFor(reflect.TypeOf(served.Query))
	if err != nil {
		t.Fatalf("read the query of %s %s: %v", served.Method, served.Pattern, err)
	}
	path, added, members := served.Pattern, url.Values{}, map[string]any{}
	if entry.DryRun {
		added.Set("dry_run", "true")
	}
	for field, value := range fields {
		_, parameter := declared.Field(field)
		switch {
		case core.PatternNames(served.Pattern, field):
			path = strings.Replace(path, "{"+field+"}", url.PathEscape(value), 1)
		case parameter:
			added.Set(field, value)
		default:
			members[field] = value
		}
	}
	_, query, _ := strings.Cut(target, "?")
	if sent, _ := url.ParseQuery(query); !sent.Has(entry.Name) && !added.Has(entry.Name) && slices.Contains(append(slices.Clone(served.By.Fields), served.By.Sent...), entry.Name) {
		if _, parameter := declared.Field(entry.Name); parameter {
			added.Set(entry.Name, apitest.RouteProbePath("{id}"))
		}
	}
	query = strings.Trim(query+"&"+strings.ReplaceAll(added.Encode(), "%24", "$"), "&")
	asked := Asked{served.Method, path, withMembers(t, name, body, members)}
	if query != "" {
		asked.Target += "?" + query
	}
	requireCase(t, served, entry, asked)
	return asked
}

func caseServing(t testing.TB, table []core.ApiRouteForTest, route core.ApiRouteForTest) (core.ApiRouteForTest, core.CaseEntry) {
	t.Helper()
	method, pattern := route.CalledAddress()
	for _, served := range table {
		if served.Method != method || served.Pattern != pattern {
			continue
		}
		for _, entry := range served.Entries {
			if entry.Route.Method == route.Method && entry.Route.Pattern == route.Pattern {
				return served, entry
			}
		}
	}
	t.Fatalf("the table serves no case of %s %s with the entry %s %s", method, pattern, route.Method, route.Pattern)
	return core.ApiRouteForTest{}, core.CaseEntry{}
}

func withMembers(t testing.TB, name string, body any, members map[string]any) any {
	t.Helper()
	if len(members) == 0 {
		return body
	}
	whole := map[string]any{}
	if body != nil {
		encoded, err := json.Marshal(body)
		if err == nil {
			err = json.Unmarshal(encoded, &whole)
		}
		if err != nil {
			t.Fatalf("read the body of a request to %s: %v", name, err)
		}
	}
	maps.Copy(whole, members)
	return whole
}

func requireCase(t testing.TB, served core.ApiRouteForTest, entry core.CaseEntry, asked Asked) {
	t.Helper()
	if served.By.Pick == nil || served.By.LooksUp() {
		return
	}
	request := httptest.NewRequest(asked.Method, asked.Target, nil)
	texts, values := map[string]string{}, map[string]json.RawMessage{}
	for field, given := range request.URL.Query() {
		texts[field] = given[0]
	}
	if encoded, err := json.Marshal(asked.Body); err != nil || json.Unmarshal(encoded, &values) != nil {
		values = nil
	}
	chosen, err := served.By.Pick(request, core.NewCaseFields(len(values) > 0, values, texts), nil)
	if err != nil || chosen != entry.Name {
		t.Fatalf("%s %s is for the case %q of %s (%v), and the walk asks for %s", asked.Method, asked.Target, chosen, served.Pattern, err, entry.Name)
	}
}

// ChainOf is what served mounts for route, a route of table or an entry of one, at the address where
// table serves it, with handler in the place of its own.
func ChainOf(t testing.TB, served *api.ServerForTest, table []core.ApiRouteForTest, route core.ApiRouteForTest, handler http.HandlerFunc) http.Handler {
	t.Helper()
	if route.Ref.Entry {
		route, _ = caseServing(t, table, route)
	}
	mux := http.NewServeMux()
	mux.Handle(route.Method+" "+route.Pattern, api.ServerRouteHandlerForTest(served, RunningInstead(route, handler)))
	return mux
}

// DriveAt is drive, which reads route at the address of its own, sent to the address where table
// serves route.
func DriveAt(t testing.TB, table []core.ApiRouteForTest, route core.ApiRouteForTest, drive apitest.RowDrive) apitest.RowDrive {
	t.Helper()
	if !route.Ref.Entry {
		return drive
	}
	method, pattern := route.CalledAddress()
	drive.Address = method + " " + pattern
	drive.Target = AtPublicAddress(t, table, route, drive.Target, nil).Target
	if drive.StepReportTarget != "" {
		drive.StepReportTarget = AtPublicAddress(t, table, route, drive.StepReportTarget, nil).Target
	}
	if drive.Plain != nil {
		plain := DriveAt(t, table, route, *drive.Plain)
		drive.Plain = &plain
	}
	return drive
}

// BesideRows serves rows beside what old serves, through the server that old runs on. It panics for
// a row with cases that no server starts with, but for the fault that only the lists of the command
// bar make.
func BesideRows(served *api.ServerForTest, old http.Handler, rows ...core.RouteRowForTest) http.Handler {
	mux := http.NewServeMux()
	for _, row := range rows {
		routes := requestkit.MountRowForTest(row)
		for _, fault := range api.ServerCaseFaultsForTest(served, routes) {
			if !strings.Contains(fault, "in the lists of a run of the command bar") {
				panic("no server starts with this row: " + fault)
			}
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
	for _, tag := range tags {
		fields = append(fields, reflect.StructField{Name: "Switched" + strconv.Itoa(len(fields)), Type: reflect.TypeFor[*string](), Tag: tag})
	}
	return reflect.New(reflect.StructOf(fields)).Elem().Interface()
}
