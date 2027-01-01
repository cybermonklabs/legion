package core

import (
	"cmp"
	"encoding/json"
	"iter"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Cases are the entries of one address, each under the name that the route's By answers.
type Cases map[string]Case

// Case is one entry of a route. Entry is a row as any other, built by the function that an old
// address may still serve it by: it holds its own caller's rule, sight, body and keyed answer, and
// its own method and pattern stay its name inside the server. Path names, for each wildcard of
// that pattern, the field of the request that holds its value. A wildcard that the route's own
// pattern has too needs no line. Takes are the fields of the route's By that a request of this case
// sends for the choice alone: the field in Value, and the one of Sent that names the case, need no
// line. Any other field of By that the entry doesn't read is refused and not left out.
type Case struct {
	Entry RouteRow          `json:"-" dispatch:"private"`
	Path  map[string]string `json:"-" dispatch:"private"`
	Takes []string          `json:"-" dispatch:"private"`
}

// CaseChoice says which case of its route a request is, in one of three ways. Value is the field
// whose value names the case. Sent are the fields of which a request sends one, which names its case;
// None is the case of a request that sends none of them, such as a list without its filter. Or a
// Pick of the route's own reads Fields, which are members of the body, parameters of the query and
// wildcards of the path, and answers one of Names; Finds are the path values that it looks up itself
// instead of reading them (CaseFields.Find).
type CaseChoice struct {
	Value  string   `json:"-" dispatch:"private"`
	Sent   []string `json:"-" dispatch:"private"`
	None   string   `json:"-" dispatch:"private"`
	Fields []string `json:"-" dispatch:"private"`
	Names  []string `json:"-" dispatch:"private"`
	Finds  []string `json:"-" dispatch:"private"`
	Pick   PickCase `json:"-" dispatch:"private"`
	read   bool
	faults []string
}

// LooksUp reports whether the choice is made by a PickCase of the route's own, which can read what
// the server stores, and not from the words of the request alone.
func (by CaseChoice) LooksUp() bool { return by.Pick != nil && !by.read }

// Faults are the words against a choice whose row states more than one way to choose, or half of one.
func (by CaseChoice) Faults() []string { return by.faults }

func (by CaseChoice) contradictions() []string {
	var faults []string
	words := by.Value != "" || len(by.Sent) > 0
	if by.Value != "" && len(by.Sent) > 0 {
		faults = append(faults, "its By states both Value and Sent: a case is named by the value of one field, or by which field is sent")
	}
	for index, field := range by.Sent {
		if slices.Contains(by.Sent[:index], field) {
			faults = append(faults, "its By states "+field+" twice in Sent, and a request sends each field once")
		}
	}
	if words && by.Pick != nil {
		faults = append(faults, "its By states a Pick of its own beside Value or Sent, which that Pick would never read")
	}
	if by.Pick == nil && len(by.Fields)+len(by.Names)+len(by.Finds) > 0 {
		faults = append(faults, "its By states Fields, Names or Finds, and no Pick of its own that reads them")
	}
	if by.None != "" && len(by.Sent) == 0 {
		faults = append(faults, "its By states None without Sent: None is the case of a request that sends none of the fields in Sent")
	}
	return faults
}

// Stated reports whether the row states a choice at all.
func (by CaseChoice) Stated() bool {
	return by.Pick != nil || by.Value != "" || by.None != "" || len(by.Sent) > 0
}

// PickCase answers the name of the case that an admitted request is for. viewer reads what the
// caller sees, and for a write by a token for results or a delegated one the project of that token
// alone. A delegated token keeps the caller's view where a case that the request can reach states
// DelegationRead. It reads once and only where it is called: a choice that looks a thing up asks with
// it, and answers a thing that it does not see with the refusal of one that is not there.
type PickCase func(r *http.Request, sent *CaseFields, viewer func() (model.Viewer, error)) (string, error)

func (by CaseChoice) mounted() CaseChoice {
	if by.read {
		return by
	}
	by.faults = by.contradictions()
	switch {
	case by.Pick != nil:
	case by.Value != "":
		by.read, by.Fields, by.Pick = true, []string{by.Value}, by.pickByValue
	case len(by.Sent) > 0:
		by.read, by.Fields, by.Names, by.Pick = true, by.Sent, slices.Clone(by.Sent), by.pickBySent
		if by.None != "" {
			by.Names = append(by.Names, by.None)
		}
	}
	return by
}

func (by CaseChoice) pickByValue(_ *http.Request, sent *CaseFields, _ func() (model.Viewer, error)) (string, error) {
	return sent.Text(by.Value), nil
}

func (by CaseChoice) pickBySent(_ *http.Request, sent *CaseFields, _ func() (model.Viewer, error)) (string, error) {
	var given []string
	for _, field := range by.Sent {
		if sent.Has(field) {
			given = append(given, field)
		}
	}
	switch {
	case len(given) == 1:
		return given[0], nil
	case len(given) > 1:
		return "", sent.Refuse(given[1], "a request names one of %s, and this one names %s", strings.Join(by.Sent, ", "), strings.Join(given, " and "))
	case by.None == "":
		return "", RefuseNoCase(sent, by.Sent)
	}
	return by.None, nil
}

// RefuseNoCase refuses a request that sends none of fields, one of which its case is named by.
func RefuseNoCase(sent *CaseFields, fields []string) error {
	return sent.Refuse(fields[0], "a request names one of %s", strings.Join(fields, ", "))
}

// CaseFields are the fields of a request that its route's choice of a case reads. A member of the
// body that is null counts as not sent, as the decoder takes it, and Null tells it from one that is
// missing.
type CaseFields struct {
	inBody  bool
	nulls   map[string]bool
	values  map[string]json.RawMessage
	texts   map[string]string
	found   map[string]string
	refusal error
}

// NewCaseFields holds the members of a body in values, and the parameters of a query and the
// values of a path in texts. inBody says that the route reads its case from a body.
func NewCaseFields(inBody bool, values map[string]json.RawMessage, texts map[string]string) *CaseFields {
	sent := &CaseFields{inBody: inBody, nulls: map[string]bool{}, values: map[string]json.RawMessage{}, texts: texts, found: map[string]string{}}
	for name, value := range values {
		if string(value) == "null" {
			sent.nulls[name] = true
		} else {
			sent.values[name] = value
		}
	}
	return sent
}

// Null reports whether the body sends field as null, which asks some routes to clear it.
func (sent *CaseFields) Null(field string) bool { return sent.nulls[field] }

// Has reports whether the request sends field.
func (sent *CaseFields) Has(field string) bool {
	if _, named := sent.texts[field]; named {
		return true
	}
	_, named := sent.values[field]
	return named
}

// Text is the value of field, and "" for one that the request does not send. A member of the body
// that holds no string is refused once the choice has answered.
func (sent *CaseFields) Text(field string) string {
	if text, named := sent.texts[field]; named {
		return text
	}
	value, named := sent.values[field]
	if !named {
		return ""
	}
	var text string
	if err := json.Unmarshal(value, &text); err != nil {
		if sent.refusal == nil {
			sent.refusal = sent.Refuse(field, "%s must be a string", field)
		}
		return ""
	}
	return text
}

// Refuse is the refusal of field, with the code of a body or of a query, as field stands in one or
// the other.
func (sent *CaseFields) Refuse(field, format string, args ...any) error {
	if _, named := sent.values[field]; named || sent.inBody {
		return InputErrorf(field, apicode.InvalidBody, format, args...)
	}
	return InputErrorf(field, apicode.InvalidQuery, format, args...)
}

// Find hands the entry a value of its path that the choice looked up.
func (sent *CaseFields) Find(name, value string) { sent.found[name] = value }

// Found is what Find was given for name.
func (sent *CaseFields) Found(name string) (string, bool) {
	value, found := sent.found[name]
	return value, found
}

// Refusal is what Text refused, if it refused anything.
func (sent *CaseFields) Refusal() error { return sent.refusal }

// HasCases reports whether the row gives a request to one of several entries, rather than to a
// handler of its own.
func (row RouteRow) HasCases() bool { return len(row.Cases) > 0 }

// EntriesOfCases are the rows of the row's cases and of their dry runs.
func (row RouteRow) EntriesOfCases() []RouteRow {
	entries := make([]RouteRow, 0, len(row.Cases)+len(row.DryRun))
	for _, cases := range []Cases{row.Cases, row.DryRun} {
		for _, name := range slices.Sorted(maps.Keys(cases)) {
			entries = append(entries, cases[name].Entry)
		}
	}
	return entries
}

// CaseEntry is an entry as its route mounts it, for the requests of the case Name or for their dry
// runs. Path holds the field of each wildcard of the entry's pattern.
type CaseEntry struct {
	Name   string            `json:"-" dispatch:"private"`
	DryRun bool              `json:"-" dispatch:"private"`
	Path   map[string]string `json:"-" dispatch:"private"`
	Takes  []string          `json:"-" dispatch:"private"`
	Route  ApiRoute          `json:"-" dispatch:"private"`
}

// Title names the entry among those of its route: by its case, and whether it is the dry run.
func (entry CaseEntry) Title() string {
	if entry.DryRun {
		return entry.Name + ", dry run"
	}
	return entry.Name
}

// MountCases gives a mounted route the entries of its cases and then those of their dry runs, in
// the order of their names, the largest of their limits of a body where the row states none, and the
// Pick of a choice that its By states in words alone.
func (route *ApiRoute) MountCases() {
	route.Entries, route.By = nil, route.By.mounted()
	stated := !route.BodyLimit.Code.IsZero()
	for _, cases := range []Cases{route.Cases, route.DryRun} {
		for _, name := range slices.Sorted(maps.Keys(cases)) {
			held := cases[name]
			entry := CaseEntry{Name: name, DryRun: len(route.Entries) >= len(route.Cases), Path: map[string]string{}, Takes: held.Takes}
			entry.Route = ApiRoute{RouteRow: held.Entry, Version: ApiV2, Columns: true, Ref: RouteRef{Entry: true}, Called: RowAddress{Method: route.Method, Pattern: route.Pattern}}
			entry.Route.CalledCase = entry.Title()
			if entry.Route.Handler == nil {
				entry.Route.Handler = held.Entry.Recovery.Handler
			}
			entry.Route.Versions = OnlyV2
			entry.Route.ProjectOf = ProjectPathOf(held.Entry.ProjectOf, held.Entry.Pattern)
			entry.Route.Pattern = VersionPrefix(ApiV2) + held.Entry.Pattern
			entry.Route.BodyLimit = held.Entry.BodyLimitForAPI()
			for _, wildcard := range PatternWildcards(held.Entry.Pattern) {
				entry.Path[wildcard] = cmp.Or(held.Path[wildcard], wildcard)
			}
			if !stated && entry.Route.BodyLimit.Bytes > route.BodyLimit.Bytes {
				route.BodyLimit = entry.Route.BodyLimit
			}
			route.Entries = append(route.Entries, entry)
		}
	}
	for index := range route.Entries {
		route.Entries[index].Route.SwitchReads = route.switchReads()
	}
}

func (route *ApiRoute) switchReads() string {
	switch route.Body.Kind {
	case BodyNone, BodyUpload:
	default:
		return ""
	}
	fields := slices.Clone(route.By.Fields)
	for _, entry := range route.Entries {
		fields = slices.AppendSeq(fields, maps.Values(entry.Path))
	}
	slices.Sort(fields)
	var reads []string
	for _, field := range slices.Compact(fields) {
		switch {
		case slices.Contains(route.By.Finds, field):
		case PatternNames(route.Pattern, field):
			reads = append(reads, field+"=path")
		default:
			reads = append(reads, field+"=query")
		}
	}
	return strings.Join(reads, " ")
}

// StandsInTheBody refuses a field of the body that the address reads at place alone.
func StandsInTheBody(field, place string) error {
	return InputErrorf(field, apicode.InvalidBody, "%s stands in the body; send it in the %s alone", field, place)
}

// SetRef notes the registration that the route and its entries come from.
func (route *ApiRoute) SetRef(ref RouteRef) {
	route.Ref = ref
	ref.Entry = true
	for index := range route.Entries {
		route.Entries[index].Route.Ref = ref
	}
}

// AnsweringRoutes are the routes that answer requests by a caller's rule, a sight and a handler of
// their own: each of routes, and in place of one with cases its entries.
func AnsweringRoutes(routes []ApiRoute) iter.Seq[*ApiRoute] {
	return func(yield func(*ApiRoute) bool) {
		for index := range routes {
			if !routes[index].HasCases() {
				if !yield(&routes[index]) {
					return
				}
				continue
			}
			for at := range routes[index].Entries {
				if !yield(&routes[index].Entries[at].Route) {
					return
				}
			}
		}
	}
}

// AnsweringRoute is one of AnsweringRoutes with the route that a client calls for it, which is the
// route itself or the one whose entry it is. Row is the row that stands for its method and pattern:
// the route that is served there, and where none is, the first entry of that name.
type AnsweringRoute struct {
	Served *ApiRoute `json:"-" dispatch:"private"`
	Route  *ApiRoute `json:"-" dispatch:"private"`
	Row    *RouteRow `json:"-" dispatch:"private"`
}

// Named is the route under its TableName: an entry that differs from the row of its name is
// OtherForm.
func (answering AnsweringRoute) Named() ApiRoute {
	route := *answering.Route
	route.OtherForm = !answering.standsForItsName() && len(DifferingColumns(*answering.Row, route.RouteRow)) > 0
	return route
}

func (answering AnsweringRoute) standsForItsName() bool {
	return answering.Row == &answering.Route.RouteRow
}

// AnsweringWithRows are the AnsweringRoutes of routes, each with the route that a client calls and the
// row of its name.
func AnsweringWithRows(routes []ApiRoute) iter.Seq[AnsweringRoute] {
	return func(yield func(AnsweringRoute) bool) {
		rows := make(map[string]*RouteRow, len(routes))
		for index := range routes {
			if route := &routes[index]; !route.HasCases() {
				rows[route.Method+" "+route.Pattern] = &route.RouteRow
			}
		}
		for index := range routes {
			served := &routes[index]
			if !served.HasCases() {
				if !yield(AnsweringRoute{served, served, &served.RouteRow}) {
					return
				}
				continue
			}
			for at := range served.Entries {
				route := &served.Entries[at].Route
				name := route.Method + " " + route.Pattern
				if rows[name] == nil {
					rows[name] = &route.RouteRow
				}
				if !yield(AnsweringRoute{served, route, rows[name]}) {
					return
				}
			}
		}
	}
}

// RoutesAndEntries are routes as the checks of the table judge them, each under a TableName of its
// own: AnsweringRoutes, without an entry that a row of its name is equal to. An entry that answers
// in another form than that row is OtherForm.
func RoutesAndEntries(routes []ApiRoute) []ApiRoute {
	judged := make([]ApiRoute, 0, len(routes))
	for answering := range AnsweringWithRows(routes) {
		if route := answering.Named(); route.OtherForm || answering.standsForItsName() {
			judged = append(judged, route)
		}
	}
	return judged
}

// TableName names the route among RoutesAndEntries: by its method and pattern, and an entry of
// OtherForm by its CalledName.
func (route ApiRoute) TableName() string {
	if route.OtherForm {
		return route.CalledName()
	}
	return route.Method + " " + route.Pattern
}

// CalledName names the route by the address that a client calls, and an entry by its case too, as in
// "GET /api/v2/comments (issue)".
func (route ApiRoute) CalledName() string {
	method, pattern := route.CalledAddress()
	if !route.Ref.Entry {
		return method + " " + pattern
	}
	return method + " " + pattern + " (" + route.CalledCase + ")"
}

// AddressesOf is each address, as in "GET /api/v2/issues", at which a client reaches a route that holds
// what holds asks, in the order of routes and once. A route with cases is reached there where one of
// its cases holds it.
func AddressesOf(routes []ApiRoute, holds func(*ApiRoute) bool) []string {
	var addresses []string
	for route := range AnsweringRoutes(routes) {
		method, pattern := route.CalledAddress()
		if address := method + " " + pattern; holds(route) && !slices.Contains(addresses, address) {
			addresses = append(addresses, address)
		}
	}
	return addresses
}

// AuthForAPI is what the descriptions of the routes say of the caller, and for a route with cases
// each thing that one of its cases says.
func (route ApiRoute) AuthForAPI() string {
	if !route.HasCases() {
		return CallerKindFactsOf(route.Caller.Kind).Auth
	}
	var auths []string
	for _, entry := range route.Entries {
		if auth := CallerKindFactsOf(entry.Route.Caller.Kind).Auth; !slices.Contains(auths, auth) {
			auths = append(auths, auth)
		}
	}
	return strings.Join(auths, " or ")
}

// ScopesForAPI are the scopes of a token that the route asks for, in one of its cases or in all.
func (route ApiRoute) ScopesForAPI() []string {
	scopes := append([]string{}, CallerKindFactsOf(route.Caller.Kind).Scopes...)
	for _, entry := range route.Entries {
		for _, scope := range CallerKindFactsOf(entry.Route.Caller.Kind).Scopes {
			if !slices.Contains(scopes, scope) {
				scopes = append(scopes, scope)
			}
		}
	}
	return scopes
}
