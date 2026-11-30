// as_of_v2_routes_test.go holds the /api/v2 reads at a past time, the cut, to R7 of
// dispatch://INFRA-6278/spec: a /api/v2 GET route answers at a cut where some /api/v1 row of kind
// asOfAnswers names it as its Successor, or as the route that answers for its deletion; each
// element of its query answers a cut or answers it 400 AS_OF_NOT_SERVED as the plan's inventory of
// the answering routes says; the as_of gate refuses a malformed, a repeated or a future as_of 400
// INVALID_AS_OF on both versions; and a read-only token that carries a cut reads at its cut on
// /api/v2, whatever as_of it sends.
package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// theInventorysV2Cuts is the plan's inventory of the 24 /api/v2 GET routes that answer at a cut
// (step 9 of dispatch://INFRA-6278/plan, "The inventory of the answering routes"), written out
// here and not read from the table, so a route or an element that changes its answer at a cut is
// a decision made here on purpose. Each route maps every element of its query to whether it
// answers at a cut (true) or answers a cut 400 AS_OF_NOT_SERVED (false). An element is a key the
// route's query declares (`to`), one value of a key that takes values (`state=answered`, a
// filter's `issue=none`, and `issue=<value>` for a filter that names a value), the key given twice
// or more (`project twice`), and, on a route whose /api/v1 rows name it with a query, the form that
// names none of those keys (`no slug`).
var theInventorysV2Cuts = map[string]map[string]bool{
	"GET /api/v2/agents/{session_id}/answers": {
		"limit": true, "offset": true, "from": true, "max_chars": true, "as_of": true,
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
		"as_of": true, "no ref": true,
		"route_status=live": false, "route_status=holder_unresponsive": false, "route_status=no_holder": false,
		"route_status=unknown": false, "pinned": false, "updated_to": false, "project twice": false,
	},
	"GET /api/v2/issues/{key}": {
		"include=blocks": true, "include=comment_count": true, "include=open_asks": true, "include=children": true,
		"include=progress": true, "include=design_gates": true, "include=reach": true, "include=referenced_by_count": true,
		"as_of": true, "no include": true,
		"include=legion": false,
	},
	"GET /api/v2/issues/{key}/artifacts": {
		"limit": true, "offset": true, "slug": true, "include=blocks": true, "as_of": true, "no include, slug": true,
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
		"limit": true, "offset": true, "issue=none": true, "slug": true, "include=blocks": true, "as_of": true,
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
// /api/v2/me names the cut a token carries as GET /api/v1/whoami does, and the routes of steps 1, 4
// and 6 hold no history, as their /api/v1 rows do.
var theV2RoutesThatKeepTheirKind = map[string]asOfKind{
	"GET /api/v2/projects/{key}/issues":             asOfNoHistory,
	asOfCallerV2Row:                                 asOfCaller,
	"GET /api/v2/issues/{key}/handoffs/bodies":      asOfNoHistory,
	"GET /api/v2/artifacts/{id}/spec-form":          asOfNoHistory,
	"GET /api/v2/projects/{key}/spec-check-results": asOfNoHistory,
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
			elements = append(elements, field.key+"="+queryNone, field.key+"=<value>")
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
	rig := newAsOfRigOn(t, nil)
	const project = "ACUT"
	asOfWrite(t, rig.handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "A cut on /api/v2"}, "alice")
	issue := asOfIssue(t, rig.handler, map[string]any{"project": project, "title": "Corrections at a cut"})
	comment := decodeBody[model.Comment](t, asOfWrite(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{"body": "The first body."}, "alice")).ID
	asOfWrite(t, rig.handler, http.MethodPatch, "/api/v1/comments/"+comment, map[string]any{"body": "The body edited before the cut."}, "alice")
	rig.settle(t)
	cut := rig.cut(t)
	time.Sleep(5 * time.Millisecond)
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
