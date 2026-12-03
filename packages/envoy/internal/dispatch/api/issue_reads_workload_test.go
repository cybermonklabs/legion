package api

//ci:reads packages/envoy/loadtest/issue-reads-workload.json readIssueReadsWorkload (the path built runtime-relative ../../../loadtest: the issue-read run's committed workload, whose routes these tests hold to the route table)

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// issueReadsVariant is one variant of the issue-read run's workload file
// (packages/envoy/loadtest/issue-reads-workload.json, dispatch://INFRA-7290 plan task 6): the
// route it reads, the query it is sent with, and, for a route whose logged lines kept no query
// (hidden_query), the forms of P10 the run measures on each target and the filters that only
// narrow the read. The loadtest package writes and sends the file; these tests hold it to the
// route table, which only this package can read.
type issueReadsVariant struct {
	Name             string   `json:"name"`
	Method           string   `json:"method"`
	Route            string   `json:"route"`
	Query            string   `json:"query"`
	HiddenQuery      bool     `json:"hidden_query"`
	Forms            []string `json:"forms"`
	NarrowingFilters []string `json:"narrowing_filters"`
	ExpectedStatus   int      `json:"expected_status"`
}

// readIssueReadsWorkload reads the committed workload file's variants.
func readIssueReadsWorkload(t *testing.T) []issueReadsVariant {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "loadtest", "issue-reads-workload.json"))
	if err != nil {
		t.Fatalf("read the issue-read run's workload file: %v", err)
	}
	var workload struct {
		Variants []issueReadsVariant `json:"variants"`
	}
	if err := json.Unmarshal(raw, &workload); err != nil {
		t.Fatalf("the issue-read run's workload file: %v", err)
	}
	if len(workload.Variants) == 0 {
		t.Fatal("the issue-read run's workload file holds no variant")
	}
	return workload.Variants
}

// getRoutes is the table's GET routes by pattern.
func getRoutes() map[string]apiRoute {
	routes := map[string]apiRoute{}
	for _, route := range (&server{}).routes() {
		if route.Method == http.MethodGet {
			routes[route.Pattern] = route
		}
	}
	return routes
}

// queryKeysOf is the keys a form's query names.
func queryKeysOf(t *testing.T, variant, form string) []string {
	t.Helper()
	values, err := url.ParseQuery(form)
	if err != nil {
		t.Fatalf("%s: the form %q is no query: %v", variant, form, err)
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

// includesOf is the members a form's include= names.
func includesOf(t *testing.T, variant, form string) []string {
	t.Helper()
	values, err := url.ParseQuery(form)
	if err != nil {
		t.Fatalf("%s: the form %q is no query: %v", variant, form, err)
	}
	var members []string
	for _, include := range values["include"] {
		members = append(members, strings.Split(include, ",")...)
	}
	return members
}

// r1Read is one read of R1 (dispatch://INFRA-7290/spec#b-r-issue-read-limits) the workload must
// send: a variant of route that answers its success, sent exactly with query where query is set
// (the daemon's reads, which say their form), or with include among the members of one of its
// forms or its query where include is set.
type r1Read struct {
	read, route, query, include string
}

// TestTheIssueReadsWorkloadNamesEveryRouteOfR1 holds the issue-read run's workload file to the
// inventory of R1's routes (plan task 1 test 5): the v1 and v2 issue reads, the daemon's boot read
// and children read, the document row, list, version and text reads in v1 and v2 of each owner,
// and the summary, steps and coverage reads. Each is a route of the table, and the file holds a
// variant of it that answers its success (a recorded miss does not stand for the route). The v2
// text read is the declared successor of the v1 text route, GET /api/v2/artifacts/{id} with
// include=text, and the plain v2 row does not stand for it. Where the table holds GET
// /api/v1/landing (plan P8), the file holds a variant of it.
func TestTheIssueReadsWorkloadNamesEveryRouteOfR1(t *testing.T) {
	t.Parallel()
	routes := getRoutes()
	textV1, ok := routes["/api/v1/artifacts/{id}/text"]
	if !ok {
		t.Fatal("the table holds no GET /api/v1/artifacts/{id}/text, whose successor is R1's v2 text read")
	}
	next := textV1.Successor
	if next.Method != http.MethodGet || next.Pattern != "/artifacts/{id}" || next.Query != "include=text" {
		t.Fatalf("GET /api/v1/artifacts/{id}/text's successor is %s %s?%s, not GET /api/v2/artifacts/{id}?include=text: R1's v2 text read moved, and this inventory with it", next.Method, next.Pattern, next.Query)
	}
	reads := []r1Read{
		{read: "the v1 issue read", route: "/api/v1/issues/{key}"},
		{read: "the v2 issue read", route: "/api/v2/issues/{key}"},
		{read: "the daemon's boot read", route: "/api/v2/issues/{key}", query: "exclude=artifacts"},
		{read: "the daemon's children read", route: "/api/v2/issues/{key}", query: "exclude=artifacts&include=children"},
		{read: "the v1 row of an issue's document", route: "/api/v1/issues/{key}/artifacts/{slug}"},
		{read: "the v1 row of a project's document", route: "/api/v1/projects/{key}/artifacts/{slug}"},
		{read: "the v1 row of a session's file", route: "/api/v1/agents/{session_id}/artifacts/{slug}"},
		{read: "the v1 row by id", route: "/api/v1/artifacts/{id}"},
		{read: "the v2 row", route: "/api/v2/artifacts/{id}"},
		{read: "the v1 list of an issue's documents", route: "/api/v1/issues/{key}/artifacts"},
		{read: "the v1 list of a project's documents", route: "/api/v1/projects/{key}/artifacts"},
		{read: "the v1 list of a session's files", route: "/api/v1/agents/{session_id}/artifacts"},
		{read: "the v2 list of an issue's documents", route: "/api/v2/issues/{key}/artifacts"},
		{read: "the v2 list of a project's documents", route: "/api/v2/projects/{key}/artifacts"},
		{read: "the v2 list of a session's files", route: "/api/v2/agents/{session_id}/artifacts"},
		{read: "the v1 version of an issue's document", route: "/api/v1/issues/{key}/artifacts/{slug}/versions/{number}"},
		{read: "the v1 version of a project's document", route: "/api/v1/projects/{key}/artifacts/{slug}/versions/{number}"},
		{read: "the v1 version of a session's file", route: "/api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}"},
		{read: "the v1 version by id", route: "/api/v1/artifacts/{id}/versions/{number}"},
		{read: "the v2 version", route: "/api/v2/artifacts/{id}/versions/{number}"},
		{read: "the v2 list of versions", route: "/api/v2/artifacts/{id}/versions"},
		{read: "the v1 text of an issue's document", route: "/api/v1/issues/{key}/artifacts/{slug}/text"},
		{read: "the v1 text of a project's document", route: "/api/v1/projects/{key}/artifacts/{slug}/text"},
		{read: "the v1 text by id", route: "/api/v1/artifacts/{id}/text"},
		{read: "the v2 text read", route: "/api/v2" + next.Pattern, include: "text"},
		{read: "the summary", route: "/api/v1/issues/{key}/summary"},
		{read: "the steps", route: "/api/v1/issues/{key}/steps"},
		{read: "the coverage", route: "/api/v1/issues/{key}/coverage"},
	}
	if _, ok := routes["/api/v1/landing"]; ok {
		reads = append(reads, r1Read{read: "the landing (P8)", route: "/api/v1/landing"})
	}
	variants := readIssueReadsWorkload(t)
	for _, read := range reads {
		if _, ok := routes[read.route]; !ok {
			t.Errorf("%s: GET %s is no route of the table", read.read, read.route)
			continue
		}
		if !slices.ContainsFunc(variants, func(v issueReadsVariant) bool { return sendsRead(t, v, read) }) {
			t.Errorf("%s: the workload file holds no variant that sends GET %s%s", read.read, read.route, readForm(read))
		}
	}
}

// sendsRead reports whether a variant sends read and expects its success.
func sendsRead(t *testing.T, v issueReadsVariant, read r1Read) bool {
	if v.Method != http.MethodGet || v.Route != read.route || v.ExpectedStatus != http.StatusOK {
		return false
	}
	switch {
	case read.query != "":
		return !v.HiddenQuery && v.Query == read.query
	case read.include != "":
		for _, form := range append([]string{v.Query}, v.Forms...) {
			if slices.Contains(includesOf(t, v.Name, form), read.include) {
				return true
			}
		}
		return false
	}
	return true
}

func readForm(read r1Read) string {
	switch {
	case read.query != "":
		return "?" + read.query
	case read.include != "":
		return " with include=" + read.include
	}
	return ""
}

// narrowingFilters are the members of a query P10 leaves out of the forms it measures, since each
// only narrows the read to a subset of what the unfiltered form reads (P10). as_of is none: a read
// at a cut can do more work than the present read.
var narrowingFilters = []string{"slug", "issue", "unlinked"}

// TestEveryHiddenQueryRouteMeasuresEveryFormOfItsQuery holds the forms of P10 (plan task 1 test 5,
// dispatch://INFRA-7290/comment/07a8867a-c014-4511-bdea-c13e1398d7e7) to each route's declaration:
// for each route of the workload file, every member of its declared query (routeRow.Query for a
// row, routeShape.Params for a /api/v1 route file) is taken by a form of the route's hidden-query
// variants or named as one of the filters that only narrow the read; a filter named so is one of
// those, never as_of; every member a form names is one the route declares (a member it does not
// declare is refused, and fails the dry pass); and a route of kind asOfAnswers whose query the as_of
// gate reads has a form at a cut. A route whose query the decoder reads answers a cut only to a
// read-only token that carries one (asOfGate): it declares no as_of and refuses one 400
// QUERY_KEY_UNKNOWN, so no form of its query reads at a cut (P9: /api/v2 answers no as_of). A
// member a route's query gains later fails this until the forms take it.
func TestEveryHiddenQueryRouteMeasuresEveryFormOfItsQuery(t *testing.T) {
	t.Parallel()
	routes := getRoutes()
	byRoute := map[string][]issueReadsVariant{}
	for _, v := range readIssueReadsWorkload(t) {
		if v.Method != http.MethodGet {
			t.Errorf("%s: method %s: the workload sends reads only", v.Name, v.Method)
			continue
		}
		byRoute[v.Route] = append(byRoute[v.Route], v)
	}
	for _, pattern := range slices.Sorted(maps.Keys(byRoute)) {
		t.Run(pattern, func(t *testing.T) {
			route, ok := routes[pattern]
			if !ok {
				t.Fatalf("GET %s is no route of the table", pattern)
			}
			// The decoder's own session (declaredQueryKeys) names the acting session, no form of the read.
			declared := slices.DeleteFunc(declaredQueryKeys(route.shape().Params), func(key string) bool { return key == "session" })
			taken, narrowed := map[string]bool{}, map[string]bool{}
			for _, v := range byRoute[pattern] {
				for _, filter := range v.NarrowingFilters {
					if !slices.Contains(narrowingFilters, filter) {
						t.Errorf("%s names %s a narrowing filter, and it is none of %s: P10 measures every other member", v.Name, filter, strings.Join(narrowingFilters, ", "))
					}
					narrowed[filter] = true
				}
				if !v.HiddenQuery {
					continue
				}
				for _, form := range v.Forms {
					for _, key := range queryKeysOf(t, v.Name, form) {
						if !slices.Contains(declared, key) {
							t.Errorf("%s: the form %q names %s, which GET %s does not declare (it declares %s)", v.Name, form, key, pattern, strings.Join(declared, ", "))
						}
						taken[key] = true
					}
				}
			}
			for _, member := range declared {
				if !taken[member] && !narrowed[member] {
					t.Errorf("GET %s declares %s, which no form of its hidden-query variants takes and no variant names a narrowing filter", pattern, member)
				}
			}
			if route.Read.AsOf == asOfAnswers && !route.decoded() && !taken[asOfParameter] {
				t.Errorf("GET %s answers a cut (asOfAnswers), and no form of its hidden-query variants reads at one", pattern)
			}
		})
	}
}
