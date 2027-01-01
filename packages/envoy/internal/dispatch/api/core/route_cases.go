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
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Cases are the entries of one address, each under the name that the route's By answers.
type Cases map[string]Case

// Case is one entry of a route. Entry is a row as any other, built by the function that an old
// address may still serve it by: it holds its own caller's rule, sight, body and keyed answer, and
// its own method and pattern stay its name inside the server. Path names, for each wildcard of
// that pattern, the field of the request that holds its value. A wildcard that the route's own
// pattern has too needs no line. Takes are the fields of the route's By that a request of this case
// sends and that the entry doesn't declare, whose parameters TakenParameters gives its handler: the
// field of CaseBy, and the one that CaseBySent names the case by, need no line. Any other field of By
// that the entry doesn't read is refused and not left out.
type Case struct {
	Entry RouteRow          `json:"-" dispatch:"private"`
	Path  map[string]string `json:"-" dispatch:"private"`
	Takes []string          `json:"-" dispatch:"private"`
}

// CaseChoice says which case of its route a request is. Fields are the members of the body, the
// parameters of the query and the wildcards of the path that it reads, Names the cases it can
// answer, and Finds the path values that it looks up itself instead of reading them (CaseFields.Find).
type CaseChoice struct {
	Fields []string `json:"-" dispatch:"private"`
	Names  []string `json:"-" dispatch:"private"`
	Finds  []string `json:"-" dispatch:"private"`
	Pick   PickCase `json:"-" dispatch:"private"`
	Value  string   `json:"-" dispatch:"private"`
	bySent bool
}

// LooksUp reports whether the choice is made by a PickCase of the route's own, which can read what
// the server stores, and not from the words of the request alone.
func (by CaseChoice) LooksUp() bool { return by.Pick != nil && by.Value == "" && !by.bySent }

// PickCase answers the name of the case that an admitted request is for. viewer reads what the
// caller sees, once and only where it is called: a choice that looks a thing up asks with it, and
// answers a thing that the caller does not see with the refusal of one that is not there.
type PickCase func(r *http.Request, sent *CaseFields, viewer func() (model.Viewer, error)) (string, error)

// CaseBy takes the case that the value of field names.
func CaseBy(field string) CaseChoice {
	return CaseChoice{Fields: []string{field}, Value: field, Pick: func(_ *http.Request, sent *CaseFields, _ func() (model.Viewer, error)) (string, error) {
		return sent.Text(field), nil
	}}
}

// CaseBySent takes the case named as the one of fields that the request sends, and refuses a
// request that sends none of them or several.
func CaseBySent(fields ...string) CaseChoice { return caseBySent("", fields) }

// CaseBySentOr is CaseBySent with a case for a request that sends none of fields, such as a list
// without its filter.
func CaseBySentOr(none string, fields ...string) CaseChoice { return caseBySent(none, fields) }

func caseBySent(none string, fields []string) CaseChoice {
	names := slices.Clone(fields)
	if none != "" {
		names = append(names, none)
	}
	return CaseChoice{Fields: fields, Names: names, bySent: true, Pick: func(_ *http.Request, sent *CaseFields, _ func() (model.Viewer, error)) (string, error) {
		var given []string
		for _, field := range fields {
			if sent.Has(field) {
				given = append(given, field)
			}
		}
		switch {
		case len(given) == 1:
			return given[0], nil
		case len(given) > 1:
			return "", sent.Refuse(given[1], "a request names one of %s, and this one names %s", strings.Join(fields, ", "), strings.Join(given, " and "))
		case none == "":
			return "", RefuseNoCase(sent, fields)
		}
		return none, nil
	}}
}

// RefuseNoCase refuses a request that sends none of fields, one of which its case is named by.
func RefuseNoCase(sent *CaseFields, fields []string) error {
	return sent.Refuse(fields[0], "a request names one of %s", strings.Join(fields, ", "))
}

// CaseFields are the fields of a request that its route's choice of a case reads. A member of the
// body that is null counts as not sent, as the decoder takes it, and Null tells it from one that is
// missing.
type CaseFields struct {
	inBody  func(field string) bool
	nulls   map[string]bool
	values  map[string]json.RawMessage
	texts   map[string]string
	found   map[string]string
	refusal error
}

// NewCaseFields holds the members of a body in values, and the parameters of a query and the
// values of a path in texts. inBody says of a field that the route reads it from the body.
func NewCaseFields(inBody func(field string) bool, values map[string]json.RawMessage, texts map[string]string) *CaseFields {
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
	if _, named := sent.values[field]; named || sent.inBody(field) {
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

// MountCases gives a mounted route the entries of its cases and then those of their dry runs, in
// the order of their names, and the largest of their limits of a body where the row states none.
func (route *ApiRoute) MountCases() {
	route.Entries = nil
	stated := !route.BodyLimit.Code.IsZero()
	for _, cases := range []Cases{route.Cases, route.DryRun} {
		for _, name := range slices.Sorted(maps.Keys(cases)) {
			held := cases[name]
			entry := CaseEntry{Name: name, DryRun: len(route.Entries) >= len(route.Cases), Path: map[string]string{}, Takes: held.Takes}
			entry.Route = ApiRoute{RouteRow: held.Entry, Version: ApiV2, Columns: true, Ref: RouteRef{Entry: true}, Called: RowAddress{Method: route.Method, Pattern: route.Pattern}}
			entry.Route.Versions = OnlyV2
			entry.Route.ProjectOf = ProjectPathOf(held.Entry.ProjectOf, held.Entry.Pattern)
			entry.Route.Pattern = VersionPrefix(ApiV2) + held.Entry.Pattern
			entry.Route.BodyLimit = held.Entry.BodyLimitForAPI()
			if !entry.DryRun {
				entry.Route.CaseOf = goingtools.Address{Method: route.Method, Pattern: route.Pattern, Case: name}
			}
			for _, wildcard := range PatternWildcards(held.Entry.Pattern) {
				entry.Path[wildcard] = cmp.Or(held.Path[wildcard], wildcard)
			}
			if !stated && entry.Route.BodyLimit.Bytes > route.BodyLimit.Bytes {
				route.BodyLimit = entry.Route.BodyLimit
			}
			route.Entries = append(route.Entries, entry)
		}
	}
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

// RoutesAndEntries are routes as the checks of the table judge them: AnsweringRoutes, and once an
// entry that its old address serves too.
func RoutesAndEntries(routes []ApiRoute) []ApiRoute {
	judged := make([]ApiRoute, 0, len(routes))
	served := make(map[string]bool, len(routes))
	for index := range routes {
		if !routes[index].HasCases() {
			served[routes[index].Method+" "+routes[index].Pattern] = true
		}
	}
	for route := range AnsweringRoutes(routes) {
		if name := route.Method + " " + route.Pattern; route.Ref.Entry {
			if served[name] {
				continue
			}
			served[name] = true
		}
		judged = append(judged, *route)
	}
	return judged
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
