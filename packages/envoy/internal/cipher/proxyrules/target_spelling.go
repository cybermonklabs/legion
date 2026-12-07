// packages/envoy/internal/cipher/proxyrules/target_spelling.go
// The words that name each route of target.go's confinedRoutes outside this package. It is no
// part of Admit's check, so of the Lean model's: target.go holds the rule, and this its names.
package proxyrules

import "strings"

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
