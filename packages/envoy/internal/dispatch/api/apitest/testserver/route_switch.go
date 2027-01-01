//go:build testhooks

package testserver

import (
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

// RegisteredRow is the row of method at pattern under /api/v2 as s itself builds it, as RowAmong finds
// it among the rows that the package declares.
func RegisteredRow(s *core.Server, method, pattern string) core.RouteRowForTest {
	return RowAmong(s, core.RouteRegistryRowBuildersForTest(core.ApiRegistryForTest), method, pattern)
}

// RowAmong is the row of method at pattern among those that builders make for s. Where no row has that
// address, it is the entry of a case that has it as its name.
func RowAmong(s *core.Server, builders []func(*core.Server) core.RouteRow, method, pattern string) core.RouteRowForTest {
	var entries []core.RouteRowForTest
	for _, build := range builders {
		row := build(s)
		if row.Method == method && row.Pattern == pattern {
			return row
		}
		entries = append(entries, row.EntriesOfCases()...)
	}
	for _, entry := range entries {
		if entry.Method == method && entry.Pattern == pattern {
			return entry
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

// ServedWithRows is each of routes with its row of AnsweringRows: itself, and for a route with cases
// the entry of each of its cases in turn, which holds the rules that the route does not state.
func ServedWithRows(routes []core.ApiRouteForTest) iter.Seq2[core.ApiRouteForTest, core.ApiRouteForTest] {
	return func(yield func(served, row core.ApiRouteForTest) bool) {
		for answering := range core.AnsweringWithRows(routes) {
			if !yield(*answering.Served, answering.Named()) {
				return
			}
		}
	}
}

// AnsweringRows are core.AnsweringRoutes, with each entry that answers in another form than the old
// route of its name marked as core.RoutesAndEntries marks it. They are for a walk that asks for a
// route at each address that serves it.
func AnsweringRows(table []core.ApiRouteForTest) []core.ApiRouteForTest {
	var rows []core.ApiRouteForTest
	for _, row := range ServedWithRows(table) {
		rows = append(rows, row)
	}
	return rows
}

// RowsAtEachAddress are core.RoutesAndEntries and each entry that they leave out because another row
// stands for its name, as the one at its old address does. Such an entry goes by its CalledName. They
// are for a walk that sends a write to each address that serves it.
func RowsAtEachAddress(table []core.ApiRouteForTest) []core.ApiRouteForTest {
	var rows []core.ApiRouteForTest
	for answering := range core.AnsweringWithRows(table) {
		row := answering.Named()
		row.OtherForm = answering.Row != &answering.Route.RouteRow
		rows = append(rows, row)
	}
	return rows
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
// the route of table that serves it, with the query or the body that chooses the case.
func AtPublicAddress(t testing.TB, table []core.ApiRouteForTest, route core.ApiRouteForTest, target string, body any) Asked {
	t.Helper()
	if !route.Ref.Entry {
		return Asked{route.Method, target, body}
	}
	served, entry := caseServing(t, table, route)
	asked, members := AtCase(t, served, entry, target)
	asked.Body = withMembers(t, route.Method+" "+route.Pattern, body, members)
	asked = NamingCase(t, served, entry, asked)
	RequireCase(t, served, entry, asked)
	return asked
}

// RowAddresses tells where a client asks for each row of core.RoutesAndEntries.
type RowAddresses struct{ table, rows []core.ApiRouteForTest }

// RowAddressesOf reads the rows of table once, for a list whose lines each send several requests.
func RowAddressesOf(table []core.ApiRouteForTest) *RowAddresses {
	return &RowAddresses{table, core.RoutesAndEntries(table)}
}

// Asked is asked, written for the method and the pattern of the row that has name, a TableName, as a
// client sends it (AtPublicAddress). It fails the walk where no row has name, which would otherwise
// ask the old address for a line that names a case wrongly.
func (addresses *RowAddresses) Asked(t testing.TB, name string, asked Asked) Asked {
	t.Helper()
	for _, route := range addresses.rows {
		if route.TableName() == name {
			return AtPublicAddress(t, addresses.table, route, asked.Target, asked.Body)
		}
	}
	t.Fatalf("no row has the name %s, by which a line asks for %s %s", name, asked.Method, asked.Target)
	return Asked{}
}

// NamingCase is asked with the name of entry in the field whose value chooses the case, where its
// words choose another one and leave that field out.
func NamingCase(t testing.TB, served core.ApiRouteForTest, entry core.CaseEntry, asked Asked) Asked {
	t.Helper()
	if fault, _ := caseFault(served, entry, asked); len(served.By.Finds) > 0 || fault == "" {
		return asked
	}
	declared, err := core.V2QuerySchemaFor(reflect.TypeOf(served.Query))
	if err != nil {
		t.Fatalf("read the query of %s %s: %v", served.Method, served.Pattern, err)
	}
	for _, field := range served.By.Fields {
		named := asked
		if _, parameter := declared.Field(field); parameter {
			path, query, _ := strings.Cut(asked.Target, "?")
			named.Target = path + "?" + strings.Trim(query+"&"+url.Values{field: {entry.Name}}.Encode(), "&")
		} else {
			named.Body = withMembers(t, served.Method+" "+served.Pattern, map[string]any{field: entry.Name}, membersOf(t, asked.Body))
		}
		if fault, _ := caseFault(served, entry, named); fault == "" {
			return named
		}
	}
	return asked
}

func membersOf(t testing.TB, body any) map[string]any {
	t.Helper()
	var members map[string]any
	encoded, err := json.Marshal(body)
	if err == nil {
		err = json.Unmarshal(encoded, &members)
	}
	if err != nil {
		t.Fatalf("read the members of a request's body: %v", err)
	}
	return members
}

// AddressValues makes the values that an address with cases reads, named as in
// "PATCH /api/v2/deliveries/{id}", from the path values of a case's entry. An address needs a row, in
// the module's file of this package, where the Path of a case gives no value for one of its
// wildcards, or for the field by which its choice finds the case.
var AddressValues = map[string]func(entry map[string]string) map[string]string{}

// AtCase is the method and the target at which a client asks served for entry in the place of
// target, an address of the entry, and the members that its body then has too. Where a parameter of
// the entry's own chooses the case and target leaves it out, it names an id that nothing has.
func AtCase(t testing.TB, served core.ApiRouteForTest, entry core.CaseEntry, target string) (asked Asked, members map[string]any) {
	t.Helper()
	name := entry.Route.Method + " " + entry.Route.Pattern
	fields, held := map[string]string{}, map[string]string{}
	mux, matched := http.NewServeMux(), false
	mux.HandleFunc(name, func(_ http.ResponseWriter, r *http.Request) {
		matched = true
		for wildcard, field := range entry.Path {
			held[wildcard] = r.PathValue(wildcard)
			if !slices.Contains(served.By.Finds, field) {
				fields[field] = held[wildcard]
			}
		}
	})
	mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(entry.Route.Method, target, nil))
	if !matched {
		t.Fatalf("the target %s is none of the entry %s", target, name)
	}
	address := served.Method + " " + served.Pattern
	if values, stated := AddressValues[address]; stated {
		maps.Copy(fields, values(held))
	}
	for _, wildcard := range core.PatternWildcards(served.Pattern) {
		if _, given := fields[wildcard]; !given {
			t.Fatal(fmt.Sprintf("the Path of the case %s gives no {%s} of %s: state it in a row of testserver.AddressValues", entry.Name, wildcard, address))
			return Asked{}, nil
		}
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
			if whole, _ := api.WholeNumberForTest(served.Body, field); whole && api.DigitsAsTextForTest(json.RawMessage(value)) != nil {
				members[field] = json.Number(value)
			}
		}
	}
	_, query, _ := strings.Cut(target, "?")
	sent, _ := url.ParseQuery(query)
	if _, parameter := declared.Field(entry.Name); parameter && slices.Contains(served.By.Fields, entry.Name) && !sent.Has(entry.Name) && !added.Has(entry.Name) {
		added.Set(entry.Name, apitest.RouteProbePath("{id}"))
	}
	query = strings.Trim(query+"&"+strings.ReplaceAll(added.Encode(), "%24", "$"), "&")
	asked = Asked{Method: served.Method, Target: path}
	if query != "" {
		asked.Target += "?" + query
	}
	return asked, members
}

func caseServing(t testing.TB, table []core.ApiRouteForTest, route core.ApiRouteForTest) (core.ApiRouteForTest, core.CaseEntry) {
	t.Helper()
	method, pattern := route.CalledAddress()
	for _, served := range table {
		if served.Method != method || served.Pattern != pattern {
			continue
		}
		for _, entry := range served.Entries {
			if entry.Route.Method == route.Method && entry.Route.Pattern == route.Pattern && entry.Route.CalledCase == route.CalledCase {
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

// RequireCase fails the test where the words of asked choose another case of served than entry, or
// none. It judges no choice that reads the store: one that asks for its viewer, and one whose row
// states Finds, which it looks up. Of such a row it asks that the request sends a field to look up by,
// since a hidden target and a missing one are asked alike without it. A field that the Path of the case
// gives is sent in any case, so it counts only where the choice reads no other. A choice that reads the
// store in neither of these ways is judged by what it answers here.
func RequireCase(t testing.TB, served core.ApiRouteForTest, entry core.CaseEntry, asked Asked) {
	t.Helper()
	if fault, _ := caseFault(served, entry, asked); fault != "" {
		t.Fatal(fault)
	}
}

// Chooses says that request, of a tour's step at the address of served, is for entry by its words. A
// dry run is for the entry of its own where the case has one, and else for an entry whose own query
// takes dry_run, as the switch has it. judged is false where a case of the choice is found in the
// store, which no words tell: then it says nothing of entry.
func (request TourRequest) Chooses(t *testing.T, tour *RouteTour, served core.ApiRouteForTest, entry core.CaseEntry) (chosen, judged bool) {
	t.Helper()
	sent := tour.Request(t, served, request, "").URL
	dry := sent.Query().Get("dry_run") == "true"
	if dry && !entry.DryRun {
		query, err := core.V2QuerySchemaFor(reflect.TypeOf(entry.Route.Query))
		if err != nil {
			t.Fatalf("read the query of %s %s: %v", entry.Route.Method, entry.Route.Pattern, err)
		}
		if _, takes := query.Field("dry_run"); !takes {
			return false, true
		}
	}
	fault, judged := caseFault(served, entry, Asked{served.Method, sent.String(), request.Body})
	return judged && fault == "" && (dry || !entry.DryRun), judged
}

// With is request with value in field, where served reads it: in the path, the query or the body.
func (request TourRequest) With(t *testing.T, served core.ApiRouteForTest, field, value string) TourRequest {
	t.Helper()
	declared, err := core.V2QuerySchemaFor(reflect.TypeOf(served.Query))
	if err != nil {
		t.Fatalf("read the query of %s %s: %v", served.Method, served.Pattern, err)
	}
	if _, parameter := declared.Field(field); core.PatternNames(served.Pattern, field) {
		request.Path = maps.Clone(request.Path)
		request.Path[field] = value
	} else if parameter {
		query := url.Values{}
		maps.Copy(query, request.Query)
		query.Set(field, value)
		request.Query = query
	} else {
		request.Body = withMembers(t, served.Method+" "+served.Pattern, request.Body, map[string]any{field: value})
	}
	return request
}

func caseFault(served core.ApiRouteForTest, entry core.CaseEntry, asked Asked) (fault string, judged bool) {
	if served.By.Pick == nil {
		return "", true
	}
	request := httptest.NewRequest(asked.Method, asked.Target, nil)
	mux := http.NewServeMux()
	mux.HandleFunc(served.Method+" "+served.Pattern, func(_ http.ResponseWriter, r *http.Request) { request = r })
	mux.ServeHTTP(httptest.NewRecorder(), request)
	texts, values := map[string]string{}, map[string]json.RawMessage{}
	for _, wildcard := range core.PatternWildcards(served.Pattern) {
		texts[wildcard] = request.PathValue(wildcard)
	}
	for field, given := range request.URL.Query() {
		texts[field] = given[0]
	}
	if encoded, err := json.Marshal(asked.Body); err != nil || json.Unmarshal(encoded, &values) != nil {
		values = nil
	}
	for field, value := range values {
		if whole, _ := api.WholeNumberForTest(served.Body, field); whole {
			if digits := api.DigitsAsTextForTest(value); digits != nil {
				values[field] = digits
			}
		}
	}
	looked := false
	sent := core.NewCaseFields(len(values) > 0, values, texts)
	if len(served.By.Finds) > 0 {
		given := slices.Collect(maps.Values(entry.Path))
		by := slices.DeleteFunc(slices.Clone(served.By.Fields), func(field string) bool { return slices.Contains(given, field) })
		if len(by) == 0 {
			by = served.By.Fields
		}
		for _, field := range given {
			if slices.Contains(served.By.Finds, field) && !slices.ContainsFunc(by, sent.Has) {
				return fmt.Sprintf("%s %s sends none of %s, by which %s finds the %s of its case %s: state one in a row of testserver.AddressValues",
					asked.Method, asked.Target, strings.Join(by, ", "), served.Pattern, field, entry.Name), false
			}
		}
		return "", false
	}
	chosen, err := served.By.Pick(request, sent, func() (model.Viewer, error) {
		looked = true
		return model.Viewer{}, errors.New("a walk has no viewer")
	})
	if err == nil && served.By.Value == "" {
		err = sent.Refusal()
	}
	switch {
	case looked:
		return "", false
	case err != nil:
		return fmt.Sprintf("%s %s reaches no case of %s (%v), and the walk asks for %s", asked.Method, asked.Target, served.Pattern, err, entry.Name), true
	case chosen != entry.Name:
		return fmt.Sprintf("%s %s is for the case %q of %s, and the walk asks for %s", asked.Method, asked.Target, chosen, served.Pattern, entry.Name), true
	}
	return "", true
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

// OnlyACase is a route whose one case is entry. Parameters of the query hold the wildcards of the
// entry, so the address itself names no target.
func OnlyACase(entry core.RouteRowForTest) core.RouteRowForTest {
	path, fields := map[string]string{}, []string{}
	for _, wildcard := range core.PatternWildcards(entry.Pattern) {
		path[wildcard] = "the_" + wildcard
		fields = append(fields, path[wildcard])
	}
	return core.RouteRowForTest{
		Method: entry.Method, Pattern: "/_test/only-a-case/" + strings.NewReplacer("/", "-", "{", "", "}", "").Replace(entry.Pattern), Versions: core.OnlyV2ForAPI,
		Query: WithParameters(entry.Query, fields...), Body: entry.Body, Shape: entry.Shape, List: entry.List, NoSession: entry.NoSession,
		Refusals: entry.Refusals, RefusalForm: entry.RefusalForm,
		Cases: core.Cases{"only": {Entry: entry, Path: path}},
	}
}

// OnlyACaseOf is OnlyACase of the row that served has at method and pattern, under a name that no
// address has. A walk that looks at the addresses alone never asks for it.
func OnlyACaseOf(t *testing.T, served *api.ServerForTest, method, pattern string) core.RouteRowForTest {
	t.Helper()
	entry := ServedRow(t, served, method, pattern)
	entry.Pattern = "/_test" + pattern
	return OnlyACase(entry)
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
