package api

// results_policy_test.go holds the results list to the route table: both versions' admissions
// come from the one statement each /api/v1 route file makes (routeDecl.ResultsScope), compiled
// onto that route and its /api/v2 successor, and the table refuses a list that does not map onto
// it. The walks of the mounted server are
// results_token_test.go's.

import (
	"slices"
	"strings"
	"testing"
)

// TestTheResultsPolicyStampsBothVersionsOfEachRowItNames: compiling a results list against a
// table marks ResultsScope on each /api/v1 route the list names and on the /api/v2 route each has
// as its successor, and leaves every other row as it was.
func TestTheResultsPolicyStampsBothVersionsOfEachRowItNames(t *testing.T) {
	t.Parallel()
	table := policyTable()
	if faults := applyResultsPolicy(table, []string{"POST /api/v1/things/{id}/review", "DELETE /api/v1/plain"}); len(faults) != 0 {
		t.Fatalf("the faults of a list that maps onto the table = %q; want none", faults)
	}
	want := map[string]bool{
		"POST /api/v1/things/{id}/review":  true,
		"POST /api/v2/things/{id}/reviews": true,
		"DELETE /api/v1/plain":             true,
		"DELETE /api/v2/plain":             true,
	}
	for _, route := range table {
		name := route.Method + " " + route.Pattern
		if route.ResultsScope != want[name] {
			t.Errorf("%s states ResultsScope %v; want %v", name, route.ResultsScope, want[name])
		}
	}
}

// TestTheResultsPolicyRefusesARowWithNoV2Successor: a way a results list can open a route of one
// version alone is a fault the compile reports, naming the route it concerns, and a table with
// any fault is left unstamped: a route the table does not mount, one that is no /api/v1 route,
// one listed twice, and a route whose /api/v2 successor is missing, deleted in favour of another
// route, or not mounted. Every fault is reported, sorted.
func TestTheResultsPolicyRefusesARowWithNoV2Successor(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		list []string
		// faults is what each fault begins with, in the order they are reported.
		faults []string
	}{
		{"a route the table does not mount", []string{"POST /api/v1/nowhere"}, []string{"POST /api/v1/nowhere"}},
		{"a route that is no /api/v1 route", []string{"POST /api/v2/things/{id}/reviews"}, []string{"POST /api/v2/things/{id}/reviews"}},
		{"a route listed twice", []string{"DELETE /api/v1/plain", "DELETE /api/v1/plain"}, []string{"DELETE /api/v1/plain"}},
		{"a route with no successor", []string{"POST /api/v1/unrelated"}, []string{"POST /api/v1/unrelated"}},
		{"a route whose successor is deleted", []string{"POST /api/v1/gone"}, []string{"POST /api/v1/gone"}},
		{"a route whose successor the table does not mount", []string{"POST /api/v1/elsewhere"}, []string{"POST /api/v1/elsewhere"}},
		{
			"every fault, sorted",
			[]string{"POST /api/v1/unrelated", "POST /api/v1/nowhere", "DELETE /api/v1/plain"},
			[]string{"POST /api/v1/nowhere", "POST /api/v1/unrelated"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			table := policyTable()
			faults := applyResultsPolicy(table, test.list)
			if len(faults) != len(test.faults) {
				t.Fatalf("the faults = %q; want one for each of %q", faults, test.faults)
			}
			for index, fault := range faults {
				if !strings.HasPrefix(fault, test.faults[index]) {
					t.Errorf("fault %d = %q; want one naming %s", index, fault, test.faults[index])
				}
			}
			for _, route := range table {
				if route.ResultsScope {
					t.Errorf("%s %s is stamped although the list was refused", route.Method, route.Pattern)
				}
			}
		})
	}
}

// TestTheResultsOnlyRefusalNamesBothVersions: the 403 RESULTS_ONLY_TOKEN message is built from
// the rows the policy stamped, so it names the admitted route of each version and the mounted
// caller-introspection routes, and names no protected route the token may not call.
func TestTheResultsOnlyRefusalNamesBothVersions(t *testing.T) {
	t.Parallel()
	routes := (&server{deps: Deps{TestHooksEnabled: true}}).routes()
	refusal := resultsOnlyRefusalFor(routes)
	for _, named := range []string{
		"on /api/v1: POST /api/v1/projects/{key}/results",
		"on /api/v2: POST /api/v2/projects/{key}/spec-check-results",
	} {
		if !strings.Contains(refusal, named) {
			t.Errorf("the refusal %q does not say %q", refusal, named)
		}
	}
	admitted := 0
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		if route.ResultsScope {
			admitted++
			continue
		}
		if route.CallerIntrospection {
			if !strings.Contains(refusal, name) {
				t.Errorf("the refusal omits admitted caller-introspection route %s: %q", name, refusal)
			}
			continue
		}
		if strings.Contains(refusal, name+",") || strings.Contains(refusal, name+";") || strings.Contains(refusal, name+")") {
			t.Errorf("the refusal names %s, which states no ResultsScope: %q", name, refusal)
		}
	}
	if admitted != 2 {
		t.Fatalf("%d rows of the table state ResultsScope, want the /api/v1 route and its /api/v2 successor", admitted)
	}

	// An unstamped table names no results-write route; caller-introspection admission stays.
	unstamped := slices.Clone(routes)
	for index := range unstamped {
		unstamped[index].ResultsScope = false
	}
	if bare := resultsOnlyRefusalFor(unstamped); strings.Contains(bare, "/api/v1/projects") || strings.Contains(bare, "/api/v2/projects") {
		t.Errorf("a table with no stamped row is refused with %q, want no results-write route", bare)
	}
}
