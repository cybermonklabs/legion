// packages/envoy/internal/cipher/proxyrules/target_spelling.go
// The words that name each route of target.go's confinedRoutes outside this package. It is no
// part of Admit's check, so of the Lean model's: target.go holds the rule, and this its names.
package proxyrules

import (
	"strings"

	"github.com/sjawhar/envoy/internal/fold"
)

// spelling is rt as one word: its host, then "/" and each word of its path, a "{}" word standing
// for a segment as it does in Path. The evidence of a call under a judged grant names the route
// that confines it by this word (audit.CallEvidence's confined_route).
func (rt route) spelling() string {
	return rt.Host + "/" + strings.Join(rt.Path, "/")
}

// ConfinedRouteSpellings is each of kind's confinedRoutes as its spelling, in the table's order,
// and nil for a kind that is none of TargetKinds: the one list of the routes that confine a call,
// which the evidence reader holds a call record's confined_route to.
func ConfinedRouteSpellings(kind string) []string {
	routes := confinedRoutes[kind]
	if routes == nil {
		return nil
	}
	spellings := make([]string, len(routes))
	for i, rt := range routes {
		spellings[i] = rt.spelling()
	}
	return spellings
}

// A spelling's resource rule is indexed once from the same table that Admit reads,
// so an evidence reader allocates no route strings for each call it checks.
var confinedRouteResources = func() map[string]map[string]bool {
	kinds := make(map[string]map[string]bool, len(confinedRoutes))
	for kind, routes := range confinedRoutes {
		spellings := make(map[string]bool, len(routes))
		for _, rt := range routes {
			spellings[rt.spelling()] = rt.NoResource
		}
		kinds[kind] = spellings
	}
	return kinds
}()

// ConfinedRouteReachesNone reports whether a known spelling reaches no resource.
// Unknown kinds and spellings return known=false.
func ConfinedRouteReachesNone(kind, spelling string) (reachesNone, known bool) {
	reachesNone, known = confinedRouteResources[kind][spelling]
	return reachesNone, known
}

// TargetEvidence reads the resource and confined route by the target decision's own extraction
// and route tables. A path naming none or two has no resolved resource; no second table spells
// the matched route.
func TargetEvidence(kind string, r *Request) (resource, spelling string) {
	path := r.Path
	if targetFolds(kind) {
		path = fold.ASCII(path)
	}
	segs := strings.Split(path, "/")
	named := targetResources(kind, segs)
	if len(named) == 1 {
		resource = named[0]
	}
	if len(named) > 1 || !confined(kind, r.Method, r.ConnectHost, segs, len(named) == 0) {
		return resource, ""
	}
	for _, rt := range confinedRoutes[kind] {
		if rt.NoResource == (len(named) == 0) && routeOK(rt, r.Method, r.ConnectHost, segs) {
			return resource, rt.spelling()
		}
	}
	return resource, ""
}
