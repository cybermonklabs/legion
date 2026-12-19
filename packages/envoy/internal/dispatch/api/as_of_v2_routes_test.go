// as_of_v2_routes_test.go holds the /api/v2 reads at a past time, the cut, to their rules: a
// /api/v2 GET route answers at a cut where some /api/v1 row of kind
// asOfAnswers names it as its Successor, or as the route that answers for its deletion; each
// element of its query answers a cut or answers it 400 AS_OF_NOT_SERVED as the plan's inventory of
// the answering routes says; the as_of gate refuses a malformed, a repeated or a future as_of 400
// INVALID_AS_OF on both versions; and a read-only token that carries a cut reads at its cut on
// /api/v2, whatever as_of it sends.
package api

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// theInventorysV2Cuts is the inventory of the 24 /api/v2 GET routes that answer at a cut, written
// out here and not read from the table, so a route or an element that changes its answer at a cut
// is
// a decision made here on purpose. Each route maps every element of its query to whether it
// answers at a cut (true) or answers a cut 400 AS_OF_NOT_SERVED (false). An element is a key the
// route's query declares (`to`), one value of a key that takes values (`state=answered`, a
// filter's `issue=none`, and `issue=<value>` for a filter that names a value), the key given twice
// or more (`project twice`), and, on a route whose /api/v1 rows name it with a query, the form that
// names none of those keys (`no slug`).
var theInventorysV2Cuts = map[string]map[string]bool{
	"GET /api/v2/agents/{session_id}/answers": {
		"limit": true, "offset": true, "from": true, "max_chars": true, "command_outcomes": true, "as_of": true,
		"to": false,
	},
	"GET /api/v2/agents/{session_id}/artifacts": {
		"limit": true, "offset": true, "slug": true, "as_of": true,
		"no slug": false,
	},
	"GET /api/v2/artifacts/{id}": {
		"include=text": true, "include=blocks": true, "as_of": true, "no include": true,
	},
	"GET /api/v2/artifacts/{id}/asks": {
		"limit": true, "offset": true, "state=all": true, "state=open": true, "state=answered": true, "as_of": true,
		"state=resolved": false, "include=thread": false, "include=mark": false,
	},
	"GET /api/v2/artifacts/{id}/comments": {"limit": true, "offset": true, "as_of": true},
	"GET /api/v2/artifacts/{id}/events": {
		"limit": true, "offset": true, "after": true, "before": true, "ids": true, "sort": true, "as_of": true,
	},
	"GET /api/v2/artifacts/{id}/versions/{number}": {"download": true, "include=blocks": true, "as_of": true},
	"GET /api/v2/asks": {
		"limit": true, "offset": true, "state=open": true, "project": true, "waiting_on=none": true, "waiting_on=<value>": true,
		"author_session": true, "from": true, "include=thread": true, "sort": true, "as_of": true, "no source, state": true,
		"state=answered": false, "state=resolved": false, "state=all": false, "project twice": false, "source": false,
		"to": false, "include=mark": false,
	},
	"GET /api/v2/asks/{id}": {
		"include=thread": true, "as_of": true, "no include": true,
		"include=mark": false,
	},
	"GET /api/v2/comments/{id}": {
		"as_of": true, "no include": true,
		"include=blocks": false,
	},
	"GET /api/v2/comments/{id}/corrections": {"limit": true, "offset": true, "after": true, "before": true, "as_of": true},
	"GET /api/v2/events":                    {"limit": true, "offset": true, "after": true, "before": true, "sort": true, "as_of": true},
	"GET /api/v2/issues": {
		"limit": true, "offset": true, "status": true, "status twice": true, "parent": true, "label": true, "label twice": true,
		"priority": true, "priority twice": true, "advances": true, "advances twice": true, "own": true, "open": true,
		"moved": true, "updated_from": true, "closed_from": true, "closed_to": true, "project": true, "ref": true,
		"as_of": true, "no ref": true, "sort": true,
		"route_status=live": false, "route_status=holder_unresponsive": false, "route_status=no_holder": false,
		"route_status=unknown": false, "pinned": false, "updated_to": false, "project twice": false,
	},
	"GET /api/v2/issues/{key}": {
		"include=blocks": true, "include=comment_count": true, "include=open_asks": true, "include=children": true,
		"include=progress": true, "include=design_gates": true, "include=reach": true, "include=referenced_by_count": true,
		"exclude=artifacts": true, "as_of": true, "no include": true,
		"include=legion": false,
	},
	"GET /api/v2/issues/{key}/artifacts": {
		"limit": true, "offset": true, "slug": true, "include_deleted": true, "include=blocks": true, "as_of": true, "no include, slug": true,
		"include=text": false,
	},
	"GET /api/v2/issues/{key}/asks": {
		"limit": true, "offset": true, "state=all": true, "state=open": true, "state=answered": true, "include=thread": true,
		"as_of":          true,
		"state=resolved": false, "include=mark": false,
	},
	"GET /api/v2/issues/{key}/checks": {
		"limit": true, "offset": true, "as_of": true,
		"at": false,
	},
	"GET /api/v2/issues/{key}/comments": {"limit": true, "offset": true, "artifact": true, "as_of": true},
	"GET /api/v2/issues/{key}/events": {
		"limit": true, "offset": true, "after": true, "before": true, "ids": true, "sort": true, "as_of": true,
	},
	"GET /api/v2/issues/{key}/messages": {"limit": true, "offset": true, "as_of": true},
	"GET /api/v2/messages/{id}": {
		"as_of": true, "no include": true,
		"include=blocks": false,
	},
	"GET /api/v2/messages/{id}/corrections": {"limit": true, "offset": true, "after": true, "before": true, "as_of": true},
	"GET /api/v2/projects/{key}/artifacts": {
		"limit": true, "offset": true, "issue=none": true, "slug": true, "include_deleted": true, "include=blocks": true, "as_of": true,
		"no include, issue, slug": true,
		"issue=<value>":           false, "include=text": false,
	},
	"GET /api/v2/search-results": {
		"limit": true, "offset": true, "q": true, "project": true, "number_project": true, "status": true, "author": true,
		"from": true, "keywords_only": true, "kind=issue": true, "kind=document": true, "kind=comment": true,
		"kind=ask": true, "kind=message": true, "kind twice": true, "as_of": true,
		"project twice": false, "to": false,
	},
}

// theV2RoutesThatKeepTheirKind are the /api/v2 GET routes whose read class takes a /api/v1 route's,
// or whose kind the plan names, and that do not answer at a cut, each with the kind it keeps: GET
// /api/v2/projects/{key}/issues holds no history though its read class is GET /api/v1/issues's, GET
// /api/v2/me names the cut a token carries as GET /api/v1/whoami does, and GET
// /api/v2/issues/{key}/handoffs/bodies, GET /api/v2/artifacts/{id}/spec-form, GET
// /api/v2/projects/{key}/spec-check-results and GET
// /api/v2/repositories/{owner}/{repo}/merge-window-tail hold no history, as their /api/v1 rows do.
var theV2RoutesThatKeepTheirKind = map[string]asOfKind{
	"GET /api/v2/projects/{key}/issues":                         asOfNoHistory,
	asOfCallerV2Row:                                             asOfCaller,
	"GET /api/v2/issues/{key}/handoffs/bodies":                  asOfNoHistory,
	"GET /api/v2/artifacts/{id}/spec-form":                      asOfNoHistory,
	"GET /api/v2/projects/{key}/spec-check-results":             asOfNoHistory,
	"GET /api/v2/repositories/{owner}/{repo}/merge-window-tail": asOfNoHistory,
	"GET /api/v2/people":                                        asOfNoHistory,
	"GET /api/v2/me/answers":                                    asOfNoHistory,
	"GET /api/v2/me/reviews":                                    asOfNoHistory,
}

// v2GETRows is every /api/v2 GET row of the table, by its mounted name ("GET /api/v2/..."), as its
// row file builds it (routeRows), read off the declarations and not off a mounted table, so a
// table routes() would refuse is still read here.
func v2GETRows() map[string]routeRow {
	rows := map[string]routeRow{}
	for _, row := range (&server{}).routeRows() {
		if row.Method == http.MethodGet {
			rows[row.Method+" "+versionPrefix(apiV2)+row.Pattern] = row
		}
	}
	return rows
}

// v1FormKeys is, for each /api/v2 GET route by its mounted name, the keys of the queries that the
// /api/v1 route files name it with (routeDecl.Successor), sorted: the keys whose absence is the
// route's bare form.
func v1FormKeys() map[string][]string {
	keys := map[string][]string{}
	for _, declaration := range v1Declarations() {
		next := declaration.Successor
		if next.Method != http.MethodGet || next.Query == "" {
			continue
		}
		name := next.Method + " " + versionPrefix(apiV2) + next.Pattern
		for pair := range strings.SplitSeq(next.Query, "&") {
			key, _, _ := strings.Cut(pair, "=")
			if !slices.Contains(keys[name], key) {
				keys[name] = append(keys[name], key)
			}
		}
	}
	for name := range keys {
		slices.Sort(keys[name])
	}
	return keys
}

// queryElementsOf is every element of query, a row's Query, as theInventorysV2Cuts writes one,
// read from the keys the decoder declares (compileV2Query): each value of a key that takes an enum
// (but sort, whose enum lists the fields it orders by), `none` and `<value>` of a filter, the key
// itself for every other, the key given twice or more for one that repeats (a list that is no
// comma list), and the form that names none of formKeys where there are any.
func queryElementsOf(t *testing.T, name string, query any, formKeys []string) []string {
	t.Helper()
	schema, err := compileV2Query(query)
	if err != nil {
		t.Fatalf("%s: its query does not compile: %v", name, err)
	}
	var elements []string
	for _, field := range schema.fields {
		switch {
		case field.kind == queryFilterValue:
			elements = append(elements, field.key+"="+queryNone, field.key+"="+cutAnyValue)
		case len(field.enum) > 0 && field.kind != querySortValue:
			for _, value := range field.enum {
				elements = append(elements, field.key+"="+value)
			}
		default:
			elements = append(elements, field.key)
		}
		if field.kind == queryList && !field.comma {
			elements = append(elements, field.key+" twice")
		}
	}
	if len(formKeys) > 0 {
		elements = append(elements, "no "+strings.Join(formKeys, ", "))
	}
	slices.Sort(elements)
	return elements
}

// TestEachV2ReadAnswersAtACutAsTheRouteMapDerives holds the /api/v2 GET rows to the plan's
// inventory (theInventorysV2Cuts) and to the routes that keep their kind
// (theV2RoutesThatKeepTheirKind), both ways, twice: as each row's file declares it, and as the
// /api/v1 route files derive it (deriveV2Cuts, the derivation routes() holds the rows to). A route
// the inventory lists answers at a cut (asOfAnswers), and no other /api/v2 GET row does; a route
// that keeps its kind declares it, and no /api/v1 row of kind answers names it. Each answering
// row refuses at a cut (readEntry.Refuses) exactly the elements the inventory says answer a cut
// 400, and of the elements of the keys its /api/v1 rows name it with and its bare form, the
// derivation refuses exactly those. It reads the declarations, not a mounted table, so a row that
// routes() would refuse to mount fails here by name.
func TestEachV2ReadAnswersAtACutAsTheRouteMapDerives(t *testing.T) {
	t.Parallel()
	rows := v2GETRows()
	var problems []string
	for _, name := range slices.Sorted(maps.Keys(theInventorysV2Cuts)) {
		row, mounted := rows[name]
		switch {
		case !mounted:
			problems = append(problems, name+": the inventory says it answers at a cut, and no row file declares it")
		case row.Read.AsOf != asOfAnswers:
			problems = append(problems, name+": the inventory says it answers at a cut, and its row declares "+asOfKindName(row.Read.AsOf))
		default:
			var refused []string
			for element, answers := range theInventorysV2Cuts[name] {
				if !answers {
					refused = append(refused, element)
				}
			}
			slices.Sort(refused)
			if declared := slices.Sorted(slices.Values(row.Read.Refuses)); !slices.Equal(declared, refused) {
				problems = append(problems, fmt.Sprintf("%s: its row refuses %q at a cut, and the inventory refuses %q", name, declared, refused))
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(rows)) {
		if _, listed := theInventorysV2Cuts[name]; !listed && rows[name].Read.AsOf == asOfAnswers {
			problems = append(problems, name+": its row declares asOfAnswers, and the inventory does not list it")
		}
	}
	for _, name := range slices.Sorted(maps.Keys(theV2RoutesThatKeepTheirKind)) {
		want := theV2RoutesThatKeepTheirKind[name]
		if row, mounted := rows[name]; !mounted || row.Read.AsOf != want {
			problems = append(problems, fmt.Sprintf("%s: it keeps its kind, %s, and its row declares %s (mounted %t)",
				name, asOfKindName(want), asOfKindName(row.Read.AsOf), mounted))
		}
	}

	derived, faults := deriveV2Cuts(v1Declarations(), (&server{}).routeRows())
	for _, fault := range faults {
		problems = append(problems, "the derivation: "+fault)
	}
	mountedName := func(versionFree string) string {
		method, pattern, _ := strings.Cut(versionFree, " ")
		return method + " " + versionPrefix(apiV2) + pattern
	}
	for _, versionFree := range slices.Sorted(maps.Keys(derived)) {
		name, cut := mountedName(versionFree), derived[versionFree]
		classified, listed := theInventorysV2Cuts[name]
		if !listed {
			problems = append(problems, fmt.Sprintf("%s: the /api/v1 rows %v, of kind answers, make it answer at a cut, and the inventory does not list it", name, cut.answers))
			continue
		}
		var formElements []string
		for _, key := range cut.formKeys {
			formElements = append(formElements, fieldElements(mustQueryField(t, rows[name], key))...)
		}
		if len(cut.formKeys) > 0 {
			formElements = append(formElements, "no "+strings.Join(cut.formKeys, ", "))
		}
		for _, element := range formElements {
			answers, decided := classified[element]
			if derivedAnswers := !slices.Contains(cut.refuses, element); !decided || derivedAnswers != answers {
				problems = append(problems, fmt.Sprintf("%s: the /api/v1 rows give %s at a cut answers %t, and the inventory says %t (classified %t)",
					name, element, derivedAnswers, answers, decided))
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(theInventorysV2Cuts)) {
		if _, answers := derived[strings.Replace(name, " "+versionPrefix(apiV2), " ", 1)]; !answers {
			problems = append(problems, name+": the inventory says it answers at a cut, and no /api/v1 row of kind asOfAnswers names it as its successor")
		}
	}
	for _, name := range slices.Sorted(maps.Keys(theV2RoutesThatKeepTheirKind)) {
		if cut, answers := derived[strings.Replace(name, " "+versionPrefix(apiV2), " ", 1)]; answers {
			problems = append(problems, fmt.Sprintf("%s: it keeps its kind, and the /api/v1 rows %v of kind answers name it", name, cut.answers))
		}
	}

	t.Logf("the inventory lists %d /api/v2 routes that answer at a cut, and the /api/v1 rows derive %d; %d keep their kind",
		len(theInventorysV2Cuts), len(derived), len(theV2RoutesThatKeepTheirKind))
	if len(theInventorysV2Cuts) != 24 {
		problems = append(problems, fmt.Sprintf("the inventory lists %d routes, and R7 names 24", len(theInventorysV2Cuts)))
	}
	if len(problems) > 0 {
		t.Errorf("the /api/v2 reads at a cut differ from the plan's inventory in %d ways:\n%s", len(problems), strings.Join(problems, "\n"))
	}
}

// mustQueryField is the field of key in row's query, as the decoder declares it.
func mustQueryField(t *testing.T, row routeRow, key string) queryField {
	t.Helper()
	schema, err := compileV2Query(row.Query)
	if err != nil {
		t.Fatalf("%s %s: its query does not compile: %v", row.Method, row.Pattern, err)
	}
	field, declared := schema.field(key)
	if !declared {
		t.Fatalf("%s %s: its query does not declare %s, which its /api/v1 rows name it with", row.Method, row.Pattern, key)
	}
	return field
}

// TestEveryQueryElementOfAnAnsweringV2RouteIsClassified reads each element of the query of each
// route of the inventory (queryElementsOf), from the keys its row declares and the queries its
// /api/v1 rows name it with, and fails for each one the inventory does not classify, and for each
// one the inventory classifies that the route's query does not hold. A key added to an answering
// route's query is so decided for a cut before it is served.
func TestEveryQueryElementOfAnAnsweringV2RouteIsClassified(t *testing.T) {
	t.Parallel()
	rows := v2GETRows()
	formKeys := v1FormKeys()
	var problems []string
	elements := 0
	for _, name := range slices.Sorted(maps.Keys(theInventorysV2Cuts)) {
		row, mounted := rows[name]
		if !mounted {
			problems = append(problems, name+": the inventory lists it, and no row file declares it")
			continue
		}
		classified := theInventorysV2Cuts[name]
		held := queryElementsOf(t, name, row.Query, formKeys[name])
		for _, element := range held {
			elements++
			if _, decided := classified[element]; !decided {
				problems = append(problems, name+": its query holds "+element+", which the inventory does not classify for a cut")
			}
		}
		for _, element := range slices.Sorted(maps.Keys(classified)) {
			if !slices.Contains(held, element) {
				problems = append(problems, name+": the inventory classifies "+element+", which its query does not hold")
			}
		}
	}
	t.Logf("read %d elements of the queries of %d routes", elements, len(theInventorysV2Cuts))
	if len(problems) > 0 {
		t.Errorf("the queries of the answering /api/v2 routes differ from the inventory in %d ways:\n%s", len(problems), strings.Join(problems, "\n"))
	}
}

// TestAV2CutRefusesAMalformedARepeatedOrAFutureAsOf sends GET /api/v1/comments/{id}/history and its
// /api/v2 successor GET /api/v2/comments/{id}/corrections, through the mounted server, each as_of
// below: a value that is no time, two values, a pair that does not decode, and a time a day after
// the database's now(). Each answers 400 INVALID_AS_OF naming as_of on both versions, before the
// /api/v2 decoder, which would refuse a repeated key 400 INVALID_QUERY and a pair that does not
// decode the same. An as_of an hour before now reads the comment at that cut: it did not exist
// then, so both answer their 404, naming the cut in no header, since a refusal answers no question
// about the past.
func TestAV2CutRefusesAMalformedARepeatedOrAFutureAsOf(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{})
	now := databaseNow(t, database.Pool)
	missing := "00000000-0000-4000-8000-000000000001"
	targets := map[apiVersion]string{
		apiV1: "/api/v1/comments/" + missing + "/history",
		apiV2: "/api/v2/comments/" + missing + "/corrections",
	}
	past := now.Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	for _, row := range []struct {
		name  string
		query string
	}{
		{name: "no time", query: url.Values{asOfParameter: {"yesterday"}}.Encode()},
		{name: "two values", query: url.Values{asOfParameter: {past, past}}.Encode()},
		{name: "a pair that does not decode", query: asOfParameter + "=%zz"},
		{name: "a day after the database's now", query: url.Values{asOfParameter: {now.Add(24 * time.Hour).UTC().Format(time.RFC3339Nano)}}.Encode()},
	} {
		for _, version := range []apiVersion{apiV1, apiV2} {
			target := targets[version] + "?" + row.query
			response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
			refusal := gateRefusalOf(response)
			if response.Code != http.StatusBadRequest || refusal.Code != contracts.DispatchInvalidAsOf || !strings.Contains(refusal.Error, asOfParameter) {
				t.Errorf("%s: GET %s answered %d %s, want 400 %s naming as_of", row.name, target, response.Code,
					strings.TrimSpace(response.Body.String()), contracts.DispatchInvalidAsOf)
			}
		}
	}
	for version, want := range map[apiVersion]string{apiV1: "NOT_FOUND", apiV2: "COMMENT_NOT_FOUND"} {
		target := targets[version] + "?" + url.Values{asOfParameter: {past}}.Encode()
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if refusal := gateRefusalOf(response); response.Code != http.StatusNotFound || refusal.Code != want ||
			response.Header().Get(contracts.DispatchAsOfHeader) != "" {
			t.Errorf("GET %s answered %d %s (%s %q), want 404 %s with no %s: the comment is not there at the cut",
				target, response.Code, strings.TrimSpace(response.Body.String()), contracts.DispatchAsOfHeader,
				response.Header().Get(contracts.DispatchAsOfHeader), want, contracts.DispatchAsOfHeader)
		}
	}
}

// TestAV2CutTokenReadsAtItsCutWhateverAsOfItSends reads GET /api/v2/comments/{id}/corrections, a
// route whose handler reads at the cut (postHistory), with a read-only token cut at the cut. The
// comment is edited once before the cut and once after it, so the read at the cut lists one
// correction where the present lists two. The same token with no cut, sent as_of at the cut, gives
// the answer the cut token must give: 200 naming the cut in Dispatch-As-Of, with that one
// correction. The cut token sends the read with no as_of, with an as_of an hour before the cut,
// when the comment did not exist, with an as_of after the cut, and with an as_of that is no time,
// which a token with no cut is refused 400 INVALID_AS_OF; each answers that answer.
func TestAV2CutTokenReadsAtItsCutWhateverAsOfItSends(t *testing.T) {
	t.Parallel()
	rig := newAsOfRigOn(t, storetest.Open(t))
	const project = "ACUT"
	asOfWrite(t, rig.handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "A cut on /api/v2"}, "alice")
	issue := asOfIssue(t, rig.handler, map[string]any{"project": project, "title": "Corrections at a cut"})
	comment := decodeBody[model.Comment](t, asOfWrite(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{"body": "The first body."}, "alice")).ID
	asOfWrite(t, rig.handler, http.MethodPatch, "/api/v1/comments/"+comment, map[string]any{"body": "The body edited before the cut."}, "alice")
	rig.settle(t)
	cut := rig.cut(t)
	awaitDatabasePast(t, rig.database, cut.Time())
	asOfWrite(t, rig.handler, http.MethodPatch, "/api/v1/comments/"+comment, map[string]any{"body": "The body edited after the cut."}, "alice")
	rig.settle(t)
	later := rig.cut(t)
	earlier := asof.CutAt(cut.Time().Add(-time.Hour))

	callers := rig.callers(t)
	token := rig.cutCaller(t, cut)
	held := slices.IndexFunc(callers, func(caller asOfReader) bool { return caller.login == token.login })
	if held < 0 {
		t.Fatalf("no caller of the harness names %s, the person the cut token names", token.login)
	}
	reference := callers[held]
	target := "/api/v2/comments/" + comment + "/corrections"
	corrections := func(answer asOfAnswer) int {
		var listed struct {
			Items []postCorrectionV2 `json:"items"`
		}
		if err := json.Unmarshal(answer.body, &listed); err != nil {
			t.Fatalf("decode %s: %v", abbreviateAnswer(answer.body), err)
		}
		return len(listed.Items)
	}
	if present := rig.read(t, reference, target, false); present.status != http.StatusOK || corrections(present) != 2 {
		t.Fatalf("GET %s at the present answered %d %s, want 200 with two corrections", target, present.status, abbreviateAnswer(present.body))
	}
	want := rig.read(t, reference, withAsOf(t, target, cut), false)
	if want.status != http.StatusOK || want.header.Get(contracts.DispatchAsOfHeader) != cut.String() || corrections(want) != 1 {
		t.Fatalf("GET %s as of the cut answered %d %s naming the cut %q, want 200 with one correction naming %s",
			target, want.status, abbreviateAnswer(want.body), want.header.Get(contracts.DispatchAsOfHeader), cut)
	}
	for _, sent := range []struct{ name, target string }{
		{"no as_of", target},
		{"an as_of before the cut", withAsOf(t, target, earlier)},
		{"an as_of after the cut", withAsOf(t, target, later)},
		{"an as_of that is no time", withAsOfValue(t, target, malformedAsOf)},
	} {
		got := rig.read(t, token, sent.target, false)
		if difference := cutTokenAnswerDifference(want, got); difference != "" {
			t.Errorf("GET %s as %s with %s: %s", sent.target, token.name, sent.name, difference)
		}
	}
}

// absentOntoV2 is where the members that one /api/v1 row of kind answers can leave out at a cut
// (asof.AbsentFields) stand in the answer of the /api/v2 route that answers it: each rewrite takes
// a pointer whose leading segments are the first of its pair to the second, the longest that
// matches whole segments; gone names each member the /api/v2 answer at a cut never holds, with why.
type absentOntoV2 struct {
	rewrites [][2]string
	gone     map[string]string
}

// onto is pointer, a member of the /api/v1 row's answer, in the /api/v2 answer, and false for a
// pointer no rewrite takes.
func (mapping absentOntoV2) onto(pointer string) (string, bool) {
	best := -1
	for index, rewrite := range mapping.rewrites {
		from := rewrite[0]
		if (pointer == from || strings.HasPrefix(pointer, from+"/")) && (best < 0 || len(from) > len(mapping.rewrites[best][0])) {
			best = index
		}
	}
	if best < 0 {
		return "", false
	}
	return mapping.rewrites[best][1] + strings.TrimPrefix(pointer, mapping.rewrites[best][0]), true
}

// absentAsItStands is the mapping of a row whose answer stands in the /api/v2 answer as it is, and
// absentAsItems that of a row whose answer is an array of what the /api/v2 list holds as its items.
var (
	absentAsItStands = absentOntoV2{rewrites: [][2]string{{"", ""}}}
	absentAsItems    = absentOntoV2{rewrites: [][2]string{{"/*", "/items/*"}}}
	absentAsOneItem  = absentOntoV2{rewrites: [][2]string{{"", "/items/*"}}}
	absentAsBlocks   = absentOntoV2{rewrites: [][2]string{{"/*", "/items/*/blocks/*"}}}
)

// theAbsentFieldsOntoV2 is, for each /api/v1 row of kind answers, where each member its answer can
// leave out at a cut stands in the answer of its /api/v2 successor, written out here rather than
// derived, so a member moved in either answer is a decision made here: a list's rows are its
// items; the one document a
// slug names, and its blocks, are a list's one item and that item's blocks; the one post or ask of
// a single read is the answer itself, its replies beside it; the reach of an ask's route is its
// thread's (include=thread), and that of an issue's route, with its claim's liveness, the issue's
// reach (include=reach).
var theAbsentFieldsOntoV2 = map[string]absentOntoV2{
	"GET /api/v1/agents/{session_id}/answers":          absentAsItStands,
	"GET /api/v1/agents/{session_id}/artifacts/{slug}": absentAsOneItem,
	"GET /api/v1/artifacts/{id}":                       absentAsItStands,
	"GET /api/v1/artifacts/{id}/asks":                  absentAsItems,
	"GET /api/v1/artifacts/{id}/comments":              absentAsItems,
	"GET /api/v1/artifacts/{id}/events":                absentAsItems,
	"GET /api/v1/artifacts/{id}/text":                  absentAsItStands,
	"GET /api/v1/artifacts/{id}/versions/{number}":     absentAsItStands,
	"GET /api/v1/asks/open":                            {rewrites: [][2]string{{"/asks/*", "/items/*"}}},
	"GET /api/v1/asks/{id}": {rewrites: [][2]string{
		{"/ask", ""}, {"/replies", "/thread/replies"}, {"/route_status", "/thread/route_status"},
		{"/route_holder", "/thread/route_holder"}, {"/route_status_reason", "/thread/route_status_reason"},
	}},
	"GET /api/v1/comments/{id}":         {rewrites: [][2]string{{"/comment", ""}, {"/replies", "/replies"}}},
	"GET /api/v1/comments/{id}/history": absentAsItStands,
	"GET /api/v1/events/log":            absentAsItems,
	"GET /api/v1/inbox": {rewrites: absentAsItems.rewrites, gone: map[string]string{
		"/*/snoozed_until":                                  "the caller's snooze is the caller's mark on /api/v2, include=mark, which answers a cut 400 AS_OF_NOT_SERVED",
		"/*/approval_gate/*/approval/documents":             "GET /api/v2/asks answers no approval gate",
		"/*/approval_gate/*/approval/content_sha256":        "GET /api/v2/asks answers no approval gate",
		"/*/approval_gate/*/approval/content_sha256_source": "GET /api/v2/asks answers no approval gate",
	}},
	"GET /api/v1/issues":         {rewrites: [][2]string{{"/*", "/items/*"}, {"/issues/*", "/items/*"}}},
	"GET /api/v1/issues/resolve": absentAsItStands,
	"GET /api/v1/issues/{key}": {rewrites: [][2]string{
		{"", ""}, {"/route_status", "/reach/route_status"}, {"/route_holder", "/reach/route_holder"},
		{"/route_status_reason", "/reach/route_status_reason"}, {"/holder_state", "/reach/holder_state"},
		{"/last_seen", "/reach/last_seen"}, {"/takeable_at", "/reach/takeable_at"},
	}, gone: map[string]string{
		"/pull_request":                                   "GET /api/v2/issues/{key} answers no pull request",
		"/approval_gate/*/approval/documents":             "GET /api/v2/issues/{key} answers no approval gate",
		"/approval_gate/*/approval/content_sha256":        "GET /api/v2/issues/{key} answers no approval gate",
		"/approval_gate/*/approval/content_sha256_source": "GET /api/v2/issues/{key} answers no approval gate",
	}},
	"GET /api/v1/issues/{key}/artifacts":                 absentAsItems,
	"GET /api/v1/issues/{key}/artifacts/{slug}":          absentAsOneItem,
	"GET /api/v1/issues/{key}/artifacts/{slug}/blocks":   absentAsBlocks,
	"GET /api/v1/issues/{key}/asks":                      absentAsItems,
	"GET /api/v1/issues/{key}/comments":                  absentAsItems,
	"GET /api/v1/issues/{key}/events":                    absentAsItems,
	"GET /api/v1/issues/{key}/messages":                  {rewrites: [][2]string{{"/*/message", "/items/*"}, {"/*/replies", "/items/*/replies"}}},
	"GET /api/v1/issues/{key}/messages/{id}":             {rewrites: [][2]string{{"/message", ""}, {"/replies", "/replies"}}},
	"GET /api/v1/issues/{key}/results":                   {rewrites: [][2]string{{"/checks", "/items"}}},
	"GET /api/v1/messages/{id}":                          {rewrites: [][2]string{{"/message", ""}, {"/replies", "/replies"}}},
	"GET /api/v1/messages/{id}/history":                  absentAsItStands,
	"GET /api/v1/projects/{key}/artifacts":               absentAsItems,
	"GET /api/v1/projects/{key}/artifacts/{slug}":        absentAsOneItem,
	"GET /api/v1/projects/{key}/artifacts/{slug}/blocks": absentAsBlocks,
	"GET /api/v1/search":                                 {rewrites: [][2]string{{"", ""}, {"/results", "/items"}}},
	"GET /api/v1/search/results":                         {rewrites: [][2]string{{"", ""}, {"/results", "/items"}}},
}

// TestEveryAbsentFieldOfAnAnsweringV1RowMapsOntoItsV2Route holds the asof.AbsentFields entry of
// each /api/v2 route that answers at a cut to the entries of the /api/v1 rows of kind answers that
// name it as their successor, or as the route that answers for their deletion: each member such a
// row can leave out stands in the /api/v2 entry at its pointer into the /api/v2 answer
// (theAbsentFieldsOntoV2), with the same reason, but a member the /api/v2 answer at a cut never
// holds; and the /api/v2 entry names no member that no such row names. So a /api/v2 answer at a cut
// leaves out what the /api/v1 answer at the same cut leaves out, and names it in
// Dispatch-As-Of-Absent by a pointer into its own answer.
func TestEveryAbsentFieldOfAnAnsweringV1RowMapsOntoItsV2Route(t *testing.T) {
	t.Parallel()
	var problems []string
	mapped := map[string]map[string]string{}
	rows := 0
	for _, declaration := range v1Declarations() {
		if declaration.Method != http.MethodGet || declaration.Read.AsOf != asOfAnswers {
			continue
		}
		rows++
		v1 := declaration.Method + " " + declaration.Pattern
		v2 := declaration.Successor.Method + " " + versionPrefix(apiV2) + declaration.Successor.Pattern
		mapping, written := theAbsentFieldsOntoV2[v1]
		if !written {
			problems = append(problems, v1+": it answers at a cut, and theAbsentFieldsOntoV2 says nothing of where its members stand in "+v2)
			continue
		}
		if _, held := asof.AbsentFields[v2]; !held {
			problems = append(problems, fmt.Sprintf("%s: %s answers for it at a cut, and asof.AbsentFields holds no entry for %s", v1, v2, v2))
		}
		if mapped[v2] == nil {
			mapped[v2] = map[string]string{}
		}
		for _, field := range asof.AbsentFields[v1] {
			if _, gone := mapping.gone[field.Pointer]; gone {
				continue
			}
			pointer, rewritten := mapping.onto(field.Pointer)
			if !rewritten {
				problems = append(problems, fmt.Sprintf("%s: no rewrite of theAbsentFieldsOntoV2 takes %s into %s", v1, field.Pointer, v2))
				continue
			}
			mapped[v2][pointer] = field.Reason
			index := slices.IndexFunc(asof.AbsentFields[v2], func(held asof.AbsentField) bool { return held.Pointer == pointer })
			switch {
			case index < 0:
				problems = append(problems, fmt.Sprintf("%s leaves out %s at a cut, and asof.AbsentFields holds no %s for %s", v1, field.Pointer, pointer, v2))
			case asof.AbsentFields[v2][index].Reason != field.Reason:
				problems = append(problems, fmt.Sprintf("%s gives %s at %s another reason than %s gives %s:\n\t%q\n\t%q", v2, pointer,
					v2, v1, field.Pointer, asof.AbsentFields[v2][index].Reason, field.Reason))
			}
		}
		for pointer := range mapping.gone {
			if !asof.Absent(v1, pointer) {
				problems = append(problems, fmt.Sprintf("%s: theAbsentFieldsOntoV2 says %s has no member in %s, and %s leaves out no such member", v1, pointer, v2, v1))
			}
		}
	}
	for _, v2 := range slices.Sorted(maps.Keys(mapped)) {
		for _, field := range asof.AbsentFields[v2] {
			if _, named := mapped[v2][field.Pointer]; !named {
				problems = append(problems, fmt.Sprintf("%s: asof.AbsentFields holds %s, which no /api/v1 row that it answers for leaves out", v2, field.Pointer))
			}
		}
	}
	t.Logf("mapped the members of %d /api/v1 rows of kind answers onto %d /api/v2 routes", rows, len(mapped))
	if rows != 33 || len(mapped) != 24 {
		problems = append(problems, fmt.Sprintf("%d /api/v1 rows of kind answers name %d /api/v2 routes, and R7 counts 33 and 24", rows, len(mapped)))
	}
	if len(problems) > 0 {
		t.Errorf("the /api/v2 entries of asof.AbsentFields differ from the /api/v1 rows they answer for in %d ways:\n%s",
			len(problems), strings.Join(problems, "\n"))
	}
}

// v2AnswerSchema is the schema the /api/v2 document declares for the 200 answer of route, a GET
// route by its mounted name, as JSON.
func v2AnswerSchema(document map[string]any, route string) map[string]any {
	_, pattern, _ := strings.Cut(route, " ")
	return openAPIAt(document, "paths", pattern, "get", "responses", "200", "content", "application/json", "schema")
}

// openAPIMemberPlace is one schema of the document that declares the member a pointer names: where
// it is, and whether it requires the member.
type openAPIMemberPlace struct {
	at       string
	required bool
}

// openAPIMemberPlaces walks schema, a schema of document at at, to the member the pointer's
// segments name, through each $ref, allOf, anyOf and oneOf arm and each array's items (a segment
// *), and answers each schema that declares it, and whether that schema requires it. An object
// that names other members and closes itself to the rest (additionalProperties false) declares no
// member it does not name; one open to the rest, and a schema that says nothing of its value,
// declares every member and requires none it does not name.
func openAPIMemberPlaces(document, schema map[string]any, at string, segments []string) []openAPIMemberPlace {
	var places []openAPIMemberPlace
	if reference, refers := schema["$ref"].(string); refers {
		path := strings.Split(strings.TrimPrefix(reference, "#/"), "/")
		places = append(places, openAPIMemberPlaces(document, openAPIAt(document, path...), reference, segments)...)
	}
	for _, combinator := range []string{"allOf", "anyOf", "oneOf"} {
		arms, _ := schema[combinator].([]any)
		for index, arm := range arms {
			if arm, isObject := arm.(map[string]any); isObject {
				places = append(places, openAPIMemberPlaces(document, arm, fmt.Sprintf("%s/%s/%d", at, combinator, index), segments)...)
			}
		}
	}
	_, typed := schema["type"]
	_, named := schema["properties"]
	_, listed := schema["items"]
	_, opened := schema["additionalProperties"]
	_, refers := schema["$ref"]
	_, combined := schema["allOf"]
	_, either := schema["anyOf"]
	_, one := schema["oneOf"]
	if !typed && !named && !listed && !opened {
		if !refers && !combined && !either && !one {
			// A schema that says nothing of its value takes any member.
			places = append(places, openAPIMemberPlace{at: at})
		}
		return places
	}
	segment := segments[0]
	if segment == "*" {
		if items, isObject := schema["items"].(map[string]any); isObject && (!typed || openAPITypeHolds(schema["type"], "array")) {
			places = append(places, openAPIMemberPlaces(document, items, at+"/items", segments[1:])...)
		}
		return places
	}
	if typed && !openAPITypeHolds(schema["type"], "object") {
		return places
	}
	properties, _ := schema["properties"].(map[string]any)
	if property, declared := properties[segment].(map[string]any); declared {
		if len(segments) == 1 {
			required, _ := schema["required"].([]any)
			return append(places, openAPIMemberPlace{at: at, required: slices.Contains(required, any(segment))})
		}
		return append(places, openAPIMemberPlaces(document, property, at+"/properties/"+segment, segments[1:])...)
	}
	switch additional := schema["additionalProperties"].(type) {
	case bool:
		if additional {
			places = append(places, openAPIMemberPlace{at: at})
		}
	case map[string]any:
		if len(segments) == 1 {
			places = append(places, openAPIMemberPlace{at: at})
		} else {
			places = append(places, openAPIMemberPlaces(document, additional, at+"/additionalProperties", segments[1:])...)
		}
	case nil:
		places = append(places, openAPIMemberPlace{at: at})
	}
	return places
}

// absentListMembers are the members of a list's envelope that a list's answer always holds: an
// answer at a cut whose items or total the records at the cut do
// not give is refused 400 AS_OF_NOT_SERVED, so they stay required.
var absentListMembers = []string{"/items", "/total"}

// TestEachMemberACutCanLeaveOutIsOptionalInTheV2Document holds each pointer of the asof.AbsentFields
// entry of each /api/v2 route that answers at a cut to the committed /api/v2 document: the schema
// of the route's 200 answer declares the member the pointer names, and no schema that declares it
// requires it, so an answer at a cut that leaves it out holds to the document; but a list's items
// and total, which stay required. Each route that answers at a cut has an entry, an empty one where
// its answer at a cut leaves out nothing.
func TestEachMemberACutCanLeaveOutIsOptionalInTheV2Document(t *testing.T) {
	t.Parallel()
	var document map[string]any
	if err := json.Unmarshal(committedOpenAPIOf(t, apiV2), &document); err != nil {
		t.Fatalf("read the committed /api/v2 document: %v", err)
	}
	var problems []string
	held := 0
	for _, route := range slices.Sorted(maps.Keys(theInventorysV2Cuts)) {
		fields, entered := asof.AbsentFields[route]
		if !entered {
			problems = append(problems, route+": it answers at a cut, and asof.AbsentFields holds no entry for it")
			continue
		}
		schema := v2AnswerSchema(document, route)
		if schema == nil {
			problems = append(problems, route+": the document declares no JSON answer of it at 200")
			continue
		}
		for _, field := range fields {
			if slices.Contains(absentListMembers, field.Pointer) {
				continue
			}
			held++
			places := openAPIMemberPlaces(document, schema, route, strings.Split(strings.TrimPrefix(field.Pointer, "/"), "/"))
			if len(places) == 0 {
				problems = append(problems, fmt.Sprintf("%s: the document declares no member at %s in its answer", route, field.Pointer))
			}
			for _, place := range places {
				if place.required {
					problems = append(problems, fmt.Sprintf("%s: %s requires the member at %s, which an answer at a cut can leave out", route, place.at, field.Pointer))
				}
			}
		}
	}
	t.Logf("held %d pointers of %d routes to the /api/v2 document", held, len(theInventorysV2Cuts))
	if len(problems) > 0 {
		t.Errorf("the /api/v2 document requires %d members an answer at a cut can leave out, or declares none of them:\n%s",
			len(problems), strings.Join(problems, "\n"))
	}
}

// absentHolders are the places in answer, a decoded JSON answer, of each object that holds the
// member pointer names: the object at its leading segments, each * standing for every element of an
// array, by its pointer with each index written out. A member on the way that the answer leaves
// out, or holds as null, holds nothing.
func absentHolders(answer any, pointer string) map[string]map[string]any {
	tokens := pointerTokens(pointer)
	holders := map[string]map[string]any{}
	eachParent(answer, tokens[:len(tokens)-1], "", func(path string, parent map[string]any) { holders[path] = parent })
	return holders
}

// theMembersOnlyACutLeavesOut are, by the schema of dispatch-openapi-v2.json that declares them,
// the members an asof.AbsentFields entry of a /api/v2 route names that the document required
// before a cut could leave them out:
// every present answer that holds their object holds them. Every other member such an entry names
// is one the present answer leaves out too where its object says nothing of it, as it did before:
// a display tree without Dispatch-Trees, a member an include adds, an anchored block's place, an
// event's payload, an unindexed ask's revision and part ids, a document's approval request.
var theMembersOnlyACutLeavesOut = map[string][]string{
	"AnchorV2":           {"block_id", "orphaned"},
	"ArtifactBlockV2":    {"id", "references", "token"},
	"AskApprovalV2":      {"documents"},
	"AskThreadV2":        {"route_holder", "route_status", "route_status_reason"},
	"AskV2":              {"multiple", "options", "question", "urgency"},
	"BlockTableCellV2":   {"id"},
	"BlockTableRowV2":    {"id"},
	"CheckV2":            {"compared_with", "pass_stands", "sha256", "version"},
	"CommentDeliveryV2":  {"created_at", "delivery", "envelope_id", "reply_id", "resolve_error", "session_id", "state"},
	"CommentReadV2":      {"body"},
	"CommentV2":          {"body"},
	"ComponentsV2":       {"ids", "unknown"},
	"IssueReachV2":       {"holder_state", "last_seen", "route_holder", "route_status", "route_status_reason", "takeable_at"},
	"IssueSummaryV2":     {"route_holder", "route_status", "route_status_reason"},
	"MessageDeliveryV2":  {"created_at", "delivery", "envelope_id", "reply_id", "requested_by", "session_id", "state"},
	"MessageReadV2":      {"body"},
	"MessageThreadV2":    {"body"},
	"MessageV2":          {"body"},
	"ReplyBlockV2":       {"removed", "text"},
	"SearchResultV2":     {"href", "snippet"},
	"SessionAnswerAskV2": {"question"},
}

// TestEachMemberACutCanLeaveOutIsInThePresentAnswer sends each step of the route tour of each
// /api/v2 route that answers at a cut, at the present time, and reads directly an issue that holds
// most objects those members are on, and holds each answer to each pointer of the route's
// asof.AbsentFields entry whose member the document required before a cut could leave it out
// (theMembersOnlyACutLeavesOut): wherever the object that holds the member is in the answer, the
// member is in it. Then it reads, on /api/v2, an ask asked with no options, which takes one option,
// and an issue that names no component: the ask's read and its issue's list answer multiple false
// and options [], and the issue's read and the list of issues components.ids [], as they answered
// before those members could be left out, so a member a cut can leave out is no member that leaves
// out false or an empty list at the present.
func TestEachMemberACutCanLeaveOutIsInThePresentAnswer(t *testing.T) {
	t.Parallel()
	var document map[string]any
	if err := json.Unmarshal(committedOpenAPIOf(t, apiV2), &document); err != nil {
		t.Fatalf("read the committed /api/v2 document: %v", err)
	}
	held := map[string][]asof.AbsentField{}
	reached := map[string]bool{}
	for _, route := range slices.Sorted(maps.Keys(theInventorysV2Cuts)) {
		fields, entered := asof.AbsentFields[route]
		if !entered {
			t.Errorf("%s answers at a cut, and asof.AbsentFields holds no entry for it, so no member of its present answer is held here", route)
			continue
		}
		for _, field := range fields {
			segments := strings.Split(strings.TrimPrefix(field.Pointer, "/"), "/")
			member := segments[len(segments)-1]
			for _, place := range openAPIMemberPlaces(document, v2AnswerSchema(document, route), route, segments) {
				schema, named := strings.CutPrefix(place.at, "#/components/schemas/")
				if named && slices.Contains(theMembersOnlyACutLeavesOut[schema], member) {
					reached[schema+"."+member] = true
					if !slices.Contains(held[route], field) {
						held[route] = append(held[route], field)
					}
				}
			}
		}
	}
	for _, schema := range slices.Sorted(maps.Keys(theMembersOnlyACutLeavesOut)) {
		for _, member := range theMembersOnlyACutLeavesOut[schema] {
			if !reached[schema+"."+member] {
				t.Errorf("theMembersOnlyACutLeavesOut names %s of %s, which no pointer of an asof.AbsentFields entry of a /api/v2 route reaches", member, schema)
			}
		}
	}
	tour := newRouteTour(t)
	exercised := map[string]int{}
	// holdAnswer holds one 200 answer of route to the members the present must hold.
	holdAnswer := func(t *testing.T, route string, response *httptest.ResponseRecorder) {
		t.Helper()
		var answer any
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
			t.Fatalf("answered %s, which is no JSON: %v", response.Body.String(), err)
		}
		for _, field := range held[route] {
			_, member := path.Split(field.Pointer)
			holders := absentHolders(answer, field.Pointer)
			for _, at := range slices.Sorted(maps.Keys(holders)) {
				exercised[route+" "+field.Pointer]++
				if _, holds := holders[at][member]; !holds {
					t.Errorf("at the present time %s holds the object at %s with no %s, which only a cut leaves out (%s): %s",
						route, cmp.Or(at, "/"), member, field.Pointer, response.Body.String())
				}
			}
		}
	}
	for _, step := range tourSteps() {
		if step.Method != http.MethodGet || len(held[step.route()]) == 0 {
			continue
		}
		t.Run(step.name(), func(t *testing.T) {
			response := tour.send(t, tour.stepRoute(t, step), step.Setup(t, tour), "")
			if response.Code != step.Status {
				t.Fatalf("answered %d %s, want %d", response.Code, response.Body.String(), step.Status)
			}
			holdAnswer(t, step.route(), response)
		})
	}
	// The tour's steps hold few of the objects these members are on: an issue that holds them reads
	// them directly, with a mentioned comment's attempts, an anchored suggestion, a reply to a block
	// and an ask's thread, a message answered by its session, a check with a result, an approval
	// request, an ask with options, and a document with a table.
	t.Run("an issue that holds every object", func(t *testing.T) {
		alice := tourPerson("alice")
		issue := tour.issue(t)
		project, _, _ := strings.Cut(issue.Key, "-")
		tour.issueDocument(t, issue.Key, "table.md", "# Table\n\n| a | b |\n| --- | --- |\n| 1 | 2 |\n")
		tour.suggestion(t, issue, true)
		mentioned := tour.mentionedComment(t, issue)
		tour.askThreadComment(t, issue)
		if asked := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
			"question": "Which options?", "options": []map[string]any{{"label": "One"}, {"label": "Two"}}, "multiple": true, "urgency": "high",
		}, "alice"); asked.Code != http.StatusCreated {
			t.Fatalf("ask with options: %d %s", asked.Code, asked.Body.String())
		}
		message := tour.answeredMessage(t, issue)
		tour.result(t, issue)
		tour.claim(t, issue)
		answered := tour.ask(t, issue)
		awaitBackgroundWrites(t, tour.served)
		if replied := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
			"body": "A reply to a block.", "reply_to": mentioned, "reply_to_block": "b1",
		}, "alice"); replied.Code != http.StatusCreated {
			t.Fatalf("reply to a block of %s: %d %s", mentioned, replied.Code, replied.Body.String())
		}
		if requested := sessionRequest(t, tour.handler, http.MethodPost, "/api/v1/artifacts/"+issue.Document+"/approval-requests",
			map[string]any{"actor": map[string]any{"kind": "session", "id": tourSession}}); requested.Code != http.StatusCreated {
			t.Fatalf("approval request on %s: %d %s", issue.Document, requested.Code, requested.Body.String())
		}
		if answer := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/asks/"+answered+"/answer", map[string]any{"text": "Go west."}, "alice"); answer.Code != http.StatusOK {
			t.Fatalf("answer %s: %d %s", answered, answer.Code, answer.Body.String())
		}
		awaitBackgroundWrites(t, tour.served)
		ids := func(target string) []string {
			t.Helper()
			var listed []struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(dispatchRequest(t, tour.handler, http.MethodGet, target, nil, "alice").Body.Bytes(), &listed); err != nil {
				t.Fatalf("list %s: %v", target, err)
			}
			read := make([]string, len(listed))
			for index := range listed {
				read[index] = listed[index].ID
			}
			return read
		}
		read := func(pattern string, wildcards map[string]string, query url.Values) {
			t.Helper()
			route := tour.requireMounted(t, http.MethodGet, pattern)
			response := tour.send(t, route, tourRequest{Path: wildcards, Query: query, As: alice}, "")
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s answered %d %s", pattern, response.Code, response.Body.String())
			}
			holdAnswer(t, route.Method+" "+route.Pattern, response)
		}
		key := map[string]string{"key": issue.Key}
		read("/issues/{key}", key, url.Values{"include": {"open_asks,reach"}})
		read("/issues", nil, url.Values{"project": {project}})
		read("/issues/{key}/comments", key, nil)
		for _, comment := range ids("/api/v1/issues/" + issue.Key + "/comments") {
			read("/comments/{id}", map[string]string{"id": comment}, nil)
		}
		read("/issues/{key}/asks", key, url.Values{"include": {"thread"}})
		read("/asks", nil, url.Values{"project": {project}, "state": {"all"}, "include": {"thread"}})
		for _, ask := range ids("/api/v1/issues/" + issue.Key + "/asks") {
			read("/asks/{id}", map[string]string{"id": ask}, url.Values{"include": {"thread"}})
		}
		read("/issues/{key}/messages", key, nil)
		read("/messages/{id}", map[string]string{"id": message}, nil)
		read("/issues/{key}/checks", key, nil)
		read("/issues/{key}/artifacts", key, url.Values{"include": {"blocks"}})
		for _, document := range ids("/api/v1/issues/" + issue.Key + "/artifacts") {
			read("/artifacts/{id}", map[string]string{"id": document}, url.Values{"include": {"text,blocks"}})
		}
		read("/search-results", nil, url.Values{"q": {"options"}})
		read("/agents/{session_id}/answers", map[string]string{"session_id": tourSession}, nil)
	})
	var unexercised []string
	pointers := 0
	for _, route := range slices.Sorted(maps.Keys(held)) {
		for _, field := range held[route] {
			pointers++
			if exercised[route+" "+field.Pointer] == 0 {
				unexercised = append(unexercised, route+" "+field.Pointer)
			}
		}
	}
	t.Logf("held %d pointers of %d routes to the present answers; no answer holds the object of %d of them:\n\t%s",
		pointers, len(held), len(unexercised), strings.Join(unexercised, "\n\t"))

	t.Run("multiple false, no options, no components", func(t *testing.T) {
		issue := tour.issue(t)
		ask := tour.ask(t, issue)
		project, _, _ := strings.Cut(issue.Key, "-")
		read := func(pattern string, wildcards map[string]string, query url.Values) map[string]any {
			t.Helper()
			response := tour.send(t, tour.requireMounted(t, http.MethodGet, pattern), tourRequest{Path: wildcards, Query: query, As: tourPerson("alice")}, "")
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s answered %d %s", pattern, response.Code, response.Body.String())
			}
			var answer map[string]any
			if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
				t.Fatalf("GET %s answered %s, which is no JSON object: %v", pattern, response.Body.String(), err)
			}
			return answer
		}
		onlyItem := func(what string, answer map[string]any) map[string]any {
			t.Helper()
			items, _ := answer["items"].([]any)
			if len(items) != 1 {
				t.Fatalf("%s lists %d items, want the one: %v", what, len(items), answer)
			}
			item, _ := items[0].(map[string]any)
			return item
		}
		member := func(what string, object map[string]any, names ...string) any {
			t.Helper()
			value := any(object)
			for _, name := range names {
				held, isObject := value.(map[string]any)
				if !isObject {
					t.Errorf("%s holds no object around %s: %v", what, name, object)
					return nil
				}
				next, holds := held[name]
				if !holds {
					t.Errorf("%s holds no %s, which only a cut leaves out: %v", what, strings.Join(names, "."), object)
					return nil
				}
				value = next
			}
			return value
		}
		asks := map[string]map[string]any{
			"GET /api/v2/asks/{id}":         read("/asks/{id}", map[string]string{"id": ask}, nil),
			"GET /api/v2/issues/{key}/asks": onlyItem("GET /api/v2/issues/{key}/asks", read("/issues/{key}/asks", map[string]string{"key": issue.Key}, nil)),
		}
		for _, what := range slices.Sorted(maps.Keys(asks)) {
			if multiple := member(what, asks[what], "multiple"); multiple != false {
				t.Errorf("%s answers multiple %v of an ask asked with no options, want false", what, multiple)
			}
			if options, isList := member(what, asks[what], "options").([]any); !isList || len(options) != 0 {
				t.Errorf("%s answers options %v of an ask asked with none, want []", what, asks[what]["options"])
			}
		}
		issues := map[string]map[string]any{
			"GET /api/v2/issues/{key}": read("/issues/{key}", map[string]string{"key": issue.Key}, nil),
			"GET /api/v2/issues":       onlyItem("GET /api/v2/issues", read("/issues", nil, url.Values{"project": {project}})),
		}
		for _, what := range slices.Sorted(maps.Keys(issues)) {
			if ids, isList := member(what, issues[what], "components", "ids").([]any); !isList || len(ids) != 0 {
				t.Errorf("%s answers components %v of an issue that names none, want ids []", what, issues[what]["components"])
			}
		}
	})
}

// TestAV2ListAtACutTakesNoKeptAnswer reads each /api/v2 list that reads at a cut and answers an
// ETag at the present, the comments of an issue and of a project document and an issue's event
// log, at the present: it answers 200 under an ETag, keeps that answer under it (listAnswers), and
// answers that ETag sent back in If-None-Match 304. Then it reads the list with as_of at a cut
// taken after the list's last write, so the list held at the cut what it holds now, sending that
// ETag in If-None-Match. A list that read its present validator at the cut would answer 304, and
// one that took its kept answer would answer it under the present ETag. Each answers 200 naming
// the cut in Dispatch-As-Of, under an ETag of its own, with the items its present answer holds.
func TestAV2ListAtACutTakesNoKeptAnswer(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{})
	const project = "AKPT"
	asOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "Kept answers at a cut"}, "alice")
	issue := asOfIssue(t, handler, map[string]any{"project": project, "title": "A list read at a cut"}).Key
	asOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A comment the list holds."}, "alice")
	handbook := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, asOfWrite(t, handler, http.MethodPost, "/api/v1/projects/"+project+"/artifacts", map[string]string{
		"name": "handbook.md", "content": "# Handbook\n\nThe handbook the remark is on.\n",
	}, "alice")).Artifact.ID
	asOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/"+handbook+"/comments", map[string]any{"body": "A remark the list holds."}, "alice")
	cut := databaseCut(t, database)
	items := func(t *testing.T, what string, response *httptest.ResponseRecorder) any {
		t.Helper()
		doc, err := decodeAsOfBody(response.Body.Bytes())
		root, isObject := doc.(map[string]any)
		listed, isList := root["items"].([]any)
		if err != nil || !isObject || !isList || len(listed) == 0 {
			t.Fatalf("%s answered %s (%v), want a page of one item or more", what, abbreviateAnswer(response.Body.Bytes()), err)
		}
		return listed
	}
	for _, target := range []string{
		"/api/v2/issues/" + issue + "/comments",
		"/api/v2/artifacts/" + handbook + "/comments",
		"/api/v2/issues/" + issue + "/events",
	} {
		t.Run(target, func(t *testing.T) {
			present := listRead(t, handler, target, listReadOptions{})
			etag := listETagOf(t, present, target+" at the present")
			if again := listRead(t, handler, target, listReadOptions{etag: etag}); again.Code != http.StatusNotModified {
				t.Fatalf("%s at the present with If-None-Match %s answered %d %s, want 304: the list does not keep its answer under its ETag",
					target, etag, again.Code, abbreviateAnswer(again.Body.Bytes()))
			}
			past := listRead(t, handler, withAsOf(t, target, cut), listReadOptions{etag: etag})
			if past.Code != http.StatusOK {
				t.Fatalf("%s as of the cut with If-None-Match %s, the present answer's ETag, answered %d %s, want 200: a list at a cut takes no present validator",
					target, etag, past.Code, abbreviateAnswer(past.Body.Bytes()))
			}
			if named := past.Header().Get(contracts.DispatchAsOfHeader); named != cut.String() {
				t.Errorf("%s as of the cut names %s %q, want the cut %s", target, contracts.DispatchAsOfHeader, named, cut)
			}
			if got := past.Header().Get("ETag"); got == "" || got == etag {
				t.Errorf("%s as of the cut answered under the ETag %q, want one of its own: the present answer's is %s, and an answer at a cut is kept under no key",
					target, got, etag)
			}
			if difference, found := firstDifference("/items", items(t, target+" at the present", present), items(t, target+" as of the cut", past)); found {
				t.Errorf("%s as of the cut, after the list's last write, does not list what the present lists: %s", target, difference)
			}
		})
	}
}

// TestAV2SessionAnswersAtACutBeforeTheOutboxSettledIsRefused reads GET
// /api/v2/agents/{session_id}/answers of a session an issue is routed to, in the world
// TestSessionAnswersAtACutRequiresPublicationByTheCut writes: a comment the outbox settled to the
// session's topic before the cut, and one written before the cut that the outbox settled after it,
// recording the topic on the comment's event with a published_at after the cut. At the cut an
// event in the window names the session's topic and the outbox had not settled it, so the records
// at the cut give neither the page's items nor its total, which /api/v1 leaves out and a list
// always holds. So the /api/v2 read with the default window, and with a from at the later
// comment's time, answers 400 AS_OF_NOT_SERVED naming as_of and no cut, and so does the read of a
// read-only token cut at the cut, where GET /api/v1/agents/{session_id}/answers at the same cut
// answers 200 with both members named absent. A from just after the later comment keeps neither
// event in the window and answers an empty page at the cut. At the cut of the settlement the read
// answers 200 naming that cut, with both comments, newest first, and nothing left out.
func TestAV2SessionAnswersAtACutBeforeTheOutboxSettledIsRefused(t *testing.T) {
	t.Parallel()
	rig := newAsOfRig(t)
	issue := createInteractionIssue(t, rig.handler, "ANV", "Publication at a cut on /api/v2", "The issue's spec.")
	f := &answersFixture{handler: rig.handler, database: rig.database, issue: issue.Key}
	f.route(t, "session:"+answersSession)
	settled := f.comment(t, map[string]any{"body": "Delivered before the cut."}, "alice")
	f.publishOutbox(t)
	late := f.comment(t, map[string]any{"body": "Written before the cut, delivered after."}, "alice")
	rig.settle(t)
	cut := rig.cut(t)
	f.publishOutbox(t)
	var created time.Time
	var published *time.Time
	var topics []string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select created_at, published_at, published_destinations from events
		where issue_key = $1 and type = 'comment.created' and payload->>'id' = $2
	`, issue.Key, late).Scan(&created, &published, &topics); err != nil {
		t.Fatalf("read the later comment's event: %v", err)
	}
	topic := contracts.LegacyAgentSubject(answersSession)
	if created.After(cut.Time()) || published == nil || !published.After(cut.Time()) || !slices.Contains(topics, topic) {
		t.Fatalf("the later comment's event was written %s and published %v to %v, want one written before the cut %s and published to %s after it",
			created, published, topics, cut, topic)
	}

	callers := rig.callers(t)
	token := rig.cutCaller(t, cut)
	held := slices.IndexFunc(callers, func(caller asOfReader) bool { return caller.login == token.login })
	if held < 0 {
		t.Fatalf("no caller of the harness names %s, the person the cut token names", token.login)
	}
	reference := callers[held]
	target := "/api/v2/agents/" + answersSession + "/answers"
	from := func(at time.Time) string {
		return target + "?" + url.Values{"from": {at.Format(time.RFC3339Nano)}}.Encode()
	}
	for _, sent := range []struct {
		name   string
		caller asOfReader
		target string
	}{
		{"the default window as of the cut", reference, withAsOf(t, target, cut)},
		{"a from at the later comment as of the cut", reference, withAsOf(t, from(created), cut)},
		{"the default window under the cut token", token, target},
	} {
		answer := rig.read(t, sent.caller, sent.target, false)
		var refusal refusalAnswer
		_ = json.Unmarshal(answer.body, &refusal)
		if answer.status != http.StatusBadRequest || refusal.Code != contracts.DispatchAsOfNotServed || !strings.HasPrefix(refusal.Error, asOfParameter+": ") ||
			answer.header.Get(contracts.DispatchAsOfHeader) != "" {
			t.Errorf("%s (GET %s) answered %d %s naming the cut %q, want 400 %s naming as_of and no cut: the records at the cut give neither the items nor the total",
				sent.name, sent.target, answer.status, abbreviateAnswer(answer.body), answer.header.Get(contracts.DispatchAsOfHeader), contracts.DispatchAsOfNotServed)
		}
	}
	v1 := rig.read(t, reference, withAsOf(t, "/api/v1/agents/"+answersSession+"/answers", cut), false)
	if absent := v1.header.Get(contracts.DispatchAsOfAbsentHeader); v1.status != http.StatusOK || absent != "/items,/total" {
		t.Fatalf("GET /api/v1/agents/%s/answers as of the cut answered %d %s with %s %q, want 200 leaving out /items and /total: the cut does not hold the world this test reads",
			answersSession, v1.status, abbreviateAnswer(v1.body), contracts.DispatchAsOfAbsentHeader, absent)
	}

	page := func(t *testing.T, what string, answer asOfAnswer, at asof.Cut, want ...string) {
		t.Helper()
		var listed struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
			Total int `json:"total"`
		}
		if err := json.Unmarshal(answer.body, &listed); err != nil || answer.status != http.StatusOK {
			t.Fatalf("%s answered %d %s (%v), want 200 with a page", what, answer.status, abbreviateAnswer(answer.body), err)
		}
		ids := []string{}
		for _, item := range listed.Items {
			ids = append(ids, item.ID)
		}
		if named, absent := answer.header.Get(contracts.DispatchAsOfHeader), answer.header.Get(contracts.DispatchAsOfAbsentHeader); named != at.String() || absent != "" ||
			!slices.Equal(ids, want) || listed.Total != len(want) {
			t.Errorf("%s answered the items %v (total %d) naming the cut %q and %s %q, want %v naming %s and nothing absent",
				what, ids, listed.Total, named, contracts.DispatchAsOfAbsentHeader, absent, want, at)
		}
	}
	after := created.Add(time.Microsecond)
	page(t, "a from just after the later comment as of the cut", rig.read(t, reference, withAsOf(t, from(after), cut), false), cut)
	settlement := asof.CutAt(*published)
	page(t, "the default window as of the settlement", rig.read(t, reference, withAsOf(t, target, settlement), false), settlement, late, settled)
}

// TestAV2SearchAtACutAnswersOneProjectAndRefusesSeveralAndAWindowEnd reads GET
// /api/v2/search-results at a cut, beside GET /api/v1/search/results at the same cut, in a world
// of one project's issue with a comment written before the cut and one after it. Before the
// keyword table's fill has reached any time, both versions answer the search at the cut 409
// AS_OF_SEARCH_NOT_FILLED with no result (writeSearchNotFilled). Once the fill has reached the
// cut, the search of that one project and the search of every project each answer 200 naming the
// cut in Dispatch-As-Of, with the hits the /api/v1 search answers at the same cut: the comment
// written before the cut and not the one after it. A search of two projects and one with a to,
// which no /api/v1 search answers, each answer 400 AS_OF_NOT_SERVED naming as_of and no cut.
func TestAV2SearchAtACutAnswersOneProjectAndRefusesSeveralAndAWindowEnd(t *testing.T) {
	t.Parallel()
	const project, other = "AVSC", "AVSD"
	w := newSearchAtCutWorld(t, project, "Chart the reef", "The reef's first notes.")
	kept := w.comment(t, "The lighthouse log, written before the cut.")
	cut := w.cut(t)
	for _, path := range []string{"/api/v1/search/results", "/api/v2/search-results"} {
		requireNotFilled(t, w.handler, withAsOf(t, path+"?"+keywords("lighthouse").Encode(), cut))
	}
	awaitDatabasePast(t, w.database, cut.Time())
	later := w.comment(t, "The lighthouse log, written after the cut.")
	w.fill(t, cut)

	var want []string
	for _, hit := range w.searchAt(t, keywords("lighthouse"), cut).Results {
		want = append(want, hit.Kind+" "+hit.ID)
	}
	if !slices.Contains(want, "comment "+kept) || slices.Contains(want, "comment "+later) {
		t.Fatalf("GET /api/v1/search/results as of the cut answers the hits %v, want the comment %s and not %s: the cut does not hold the world this test reads",
			want, kept, later)
	}
	search := func(query url.Values) *httptest.ResponseRecorder {
		return dispatchRequest(t, w.handler, http.MethodGet, withAsOf(t, "/api/v2/search-results?"+query.Encode(), cut), nil, "alice")
	}
	for _, projects := range [][]string{{project}, nil} {
		query := keywords("lighthouse")
		query["project"] = projects
		response := search(query)
		var page struct {
			Items []displaymodel.SearchResult `json:"items"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil || response.Code != http.StatusOK {
			t.Errorf("GET /api/v2/search-results?%s as of the cut answered %d %s (%v), want 200", query.Encode(), response.Code, response.Body.String(), err)
			continue
		}
		var got []string
		for _, hit := range page.Items {
			got = append(got, hit.Kind+" "+hit.ID)
		}
		if named := response.Header().Get(contracts.DispatchAsOfHeader); named != cut.String() || !slices.Equal(got, want) {
			t.Errorf("GET /api/v2/search-results?%s as of the cut answered the hits %v naming the cut %q, want %v, the /api/v1 search's at the cut, naming %s",
				query.Encode(), got, named, want, cut)
		}
	}
	for _, refused := range []url.Values{
		{"q": {"lighthouse"}, "keywords_only": {"true"}, "project": {project, other}},
		{"q": {"lighthouse"}, "keywords_only": {"true"}, "to": {time.Now().UTC().Format(time.RFC3339)}},
	} {
		response := search(refused)
		refusal := gateRefusalOf(response)
		if response.Code != http.StatusBadRequest || refusal.Code != contracts.DispatchAsOfNotServed || !strings.HasPrefix(refusal.Error, asOfParameter+": ") ||
			response.Header().Get(contracts.DispatchAsOfHeader) != "" {
			t.Errorf("GET /api/v2/search-results?%s as of the cut answered %d %s naming the cut %q, want 400 %s naming as_of and no cut",
				refused.Encode(), response.Code, response.Body.String(), response.Header().Get(contracts.DispatchAsOfHeader), contracts.DispatchAsOfNotServed)
		}
	}
}

// TestAV2AskMadeAfterTheCutIsNotFoundAtTheCut reads GET /api/v2/asks/{id} of two asks of one
// issue, one made before the cut and one after it, as of the cut, bare and with include=thread.
// The ask made before the cut answers 200 naming the cut in Dispatch-As-Of. The ask made after it
// answers 200 at the present, and 404 ASK_NOT_FOUND with no Dispatch-As-Of as of the cut, as its
// row's AtACut says: requireAskV2 reads the asks at the cut, which do not hold it, as GET
// /api/v1/asks/{id} answers it 404 at the same cut.
func TestAV2AskMadeAfterTheCutIsNotFoundAtTheCut(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	const project = "AVAF"
	asOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "An ask after the cut"}, "alice")
	issue := asOfIssue(t, handler, map[string]any{"project": project, "title": "Asks on both sides of the cut"}).Key
	ask := func(question string) string {
		t.Helper()
		return decodeBody[model.Ask](t, asOfSessionWrite(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks",
			map[string]any{"question": question})).ID
	}
	before := ask("Was this asked before the cut?")
	awaitBackgroundWrites(t, served)
	safeHorizon(t, served)
	cut := databaseCut(t, database)
	awaitDatabasePast(t, database, cut.Time())
	after := ask("Was this asked after the cut?")

	read := func(target string) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	}
	if v1 := read(withAsOf(t, "/api/v1/asks/"+after, cut)); v1.Code != http.StatusNotFound {
		t.Fatalf("GET /api/v1/asks/%s as of the cut answered %d %s, want 404: the cut does not hold the world this test reads",
			after, v1.Code, abbreviateAnswer(v1.Body.Bytes()))
	}
	for _, query := range []string{"", "?include=thread"} {
		kept := read(withAsOf(t, "/api/v2/asks/"+before+query, cut))
		if named := kept.Header().Get(contracts.DispatchAsOfHeader); kept.Code != http.StatusOK || named != cut.String() {
			t.Errorf("GET /api/v2/asks/%s%s, an ask made before the cut, as of the cut answered %d %s naming the cut %q, want 200 naming %s",
				before, query, kept.Code, abbreviateAnswer(kept.Body.Bytes()), named, cut)
		}
		target := "/api/v2/asks/" + after + query
		if present := read(target); present.Code != http.StatusOK {
			t.Fatalf("GET %s at the present answered %d %s, want 200", target, present.Code, abbreviateAnswer(present.Body.Bytes()))
		}
		past := read(withAsOf(t, target, cut))
		refusal := gateRefusalOf(past)
		if past.Code != http.StatusNotFound || refusal.Code != "ASK_NOT_FOUND" || past.Header().Get(contracts.DispatchAsOfHeader) != "" {
			t.Errorf("GET %s, an ask made after the cut, as of the cut answered %d %s naming the cut %q, want 404 ASK_NOT_FOUND naming no cut",
				target, past.Code, abbreviateAnswer(past.Body.Bytes()), past.Header().Get(contracts.DispatchAsOfHeader))
		}
	}
}

// TestAV2AsksWaitingOnAtACutKeepWhatTheInboxKeeps reads GET /api/v2/asks at a cut beside GET
// /api/v1/inbox at the same cut, each filter beside the one it answers for: waiting_on=none beside
// ?assignee=unassigned, waiting_on=alice beside ?assignee=alice, and no filter beside none. The
// world is two projects that default to alice, their creator, each with an issue whose assignee
// was cleared before the cut and an open ask on it that is handed to nobody, so each ask's person
// is its project's default. After the cut one project's default moves to bob: no event at or
// before the cut names that project's default, and one after it does, so the records at the cut
// give no default of it (asof's projects shadow), and no step names anybody for its ask at the
// cut. The other ask's person rests on its project's default, which the records at the cut give.
// Each version keeps the same asks: no ask for nobody, since an ask whose person the records at
// the cut do not give is neither nobody nor the filter's person, the ask of alice's default for
// alice, and both asks with no filter.
func TestAV2AsksWaitingOnAtACutKeepWhatTheInboxKeeps(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	const known, unknown = "AVWK", "AVWU"
	askOn := func(project string) string {
		t.Helper()
		asOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "Waiting at a cut " + project}, "alice")
		issue := asOfIssue(t, handler, map[string]any{"project": project, "title": "An issue nobody holds"}).Key
		asOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"assignee": nil}, "alice")
		return decodeBody[model.Ask](t, asOfSessionWrite(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks",
			map[string]any{"question": "Who does " + project + "'s question reach?"})).ID
	}
	rests, nobody := askOn(known), askOn(unknown)
	// Bob signs in, so a project's default can move to him.
	asOfWrite(t, handler, http.MethodGet, "/api/v1/whoami", nil, "bob")
	awaitBackgroundWrites(t, served)
	safeHorizon(t, served)
	cut := databaseCut(t, database)
	awaitDatabasePast(t, database, cut.Time())
	asOfWrite(t, handler, http.MethodPut, "/api/v1/projects/"+unknown+"/default-assignee", map[string]any{"assignee": "bob"}, "alice")

	type row struct {
		ID              string  `json:"id"`
		WaitingOnPerson *string `json:"waiting_on_person"`
	}
	// read is the rows target answers as of the cut: the array the Inbox answers, or the items
	// of a page.
	read := func(t *testing.T, target string, page bool) []row {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, withAsOf(t, target, cut), nil, "alice")
		var rows []row
		var err error
		if page {
			var answer struct {
				Items []row `json:"items"`
			}
			err = json.Unmarshal(response.Body.Bytes(), &answer)
			rows = answer.Items
		} else {
			err = json.Unmarshal(response.Body.Bytes(), &rows)
		}
		if named := response.Header().Get(contracts.DispatchAsOfHeader); err != nil || response.Code != http.StatusOK || named != cut.String() {
			t.Fatalf("GET %s as of the cut answered %d %s (%v) naming the cut %q, want 200 naming %s",
				target, response.Code, abbreviateAnswer(response.Body.Bytes()), err, named, cut)
		}
		return rows
	}
	ids := func(rows []row) []string {
		listed := []string{}
		for _, row := range rows {
			listed = append(listed, row.ID)
		}
		slices.Sort(listed)
		return listed
	}

	persons := map[string]*string{}
	for _, row := range read(t, "/api/v1/inbox", false) {
		persons[row.ID] = row.WaitingOnPerson
	}
	if person, listed := persons[rests]; !listed || person == nil || *person != "alice" {
		t.Fatalf("GET /api/v1/inbox as of the cut answers %s's waiting_on_person %v (listed %t), want alice, %s's default at the cut: the cut does not hold the world this test reads",
			rests, person, listed, known)
	}
	if person, listed := persons[nobody]; !listed || person != nil {
		t.Fatalf("GET /api/v1/inbox as of the cut answers %s's waiting_on_person %v (listed %t), want it left out: the cut does not hold the world this test reads",
			nobody, person, listed)
	}
	both := []string{rests, nobody}
	slices.Sort(both)
	for _, filter := range []struct {
		v1, v2 string
		want   []string
	}{
		{"?assignee=unassigned", "?waiting_on=none", []string{}},
		{"?assignee=alice", "?waiting_on=alice", []string{rests}},
		{"", "", both},
	} {
		inbox := ids(read(t, "/api/v1/inbox"+filter.v1, false))
		asks := ids(read(t, "/api/v2/asks"+filter.v2, true))
		if !slices.Equal(asks, inbox) || !slices.Equal(inbox, filter.want) {
			t.Errorf("as of the cut GET /api/v2/asks%s keeps %v and GET /api/v1/inbox%s keeps %v, want both to keep %v",
				filter.v2, asks, filter.v1, inbox, filter.want)
		}
	}
}
