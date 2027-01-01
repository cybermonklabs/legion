package going

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
)

// A CallList holds the calls that a run of the command bar may make. It names a case of a route by
// the address of the route with the case or by the method and the pattern of the case's entry, and
// a dry run by its entry alone. The address of a route with cases names none of them but an entry
// of that very address, so a case that a route gains is in no list until somebody puts it there.
type CallList map[goingtools.Address]bool

func addressOf(route core.ApiRoute) goingtools.Address {
	return goingtools.Address{Method: route.Method, Pattern: route.Pattern}
}

// Holds reports whether the list names route, which can be the entry of a case.
func (list CallList) Holds(route core.ApiRoute) bool {
	return !route.HasCases() && list[addressOf(route)] || route.CaseOf.Case != "" && list[route.CaseOf]
}

// Mount serves route on calls where the list names it, and of a route with cases those that the
// list names. An entry's own address stands at /api/v2, so it names no case of an internal route.
func (list CallList) Mount(calls *http.ServeMux, route core.ApiRoute, handler http.HandlerFunc) {
	listed := list.Holds(route)
	if route.HasCases() {
		reached := map[string]bool{}
		for _, entry := range route.Entries {
			if list.Holds(entry.Route) && (!route.AtInternal() || list[entry.Route.CaseOf]) {
				reached[addressOf(entry.Route).String()] = true
			}
		}
		listed, handler = len(reached) > 0, core.ReachOnly(reached, handler)
	}
	if listed {
		calls.HandleFunc(route.Method+" "+route.Pattern, handler)
	}
}

// Unserved are the calls of the list that no route of routes answers, in order.
func (list CallList) Unserved(routes []core.ApiRoute) []string {
	served := CallList{}
	for route := range core.AnsweringRoutes(routes) {
		served[addressOf(*route)], served[route.CaseOf] = true, true
	}
	return list.without(served)
}

// Uncallable are the calls of the list that routes answer at no address, in order. An entry alone
// makes none callable, since a request to the entry's own pattern finds nothing, but for the one
// case of a route at the entry's own address.
func (list CallList) Uncallable(routes []core.ApiRoute) []string {
	callable, _ := callableRoutes(routes)
	return list.without(callable)
}

func (list CallList) without(served CallList) []string {
	var left []string
	for address := range list {
		if !served[address] {
			left = append(left, address.String())
		}
	}
	slices.Sort(left)
	return left
}
