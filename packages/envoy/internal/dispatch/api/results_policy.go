package api

// results_policy.go is what a results token may do. A results token is the token the secrets
// broker mints for one GitHub Actions run of one project, which holds the scope results alone
// beside the project scope results and names a person, that project and the run
// (model.Credential.ResultsOnly). It writes the result of a check of the spec files and does
// nothing else.
//
// The results list (resultsList: the /api/v1 route files that state ResultsScope) is compiled
// against the route table once, as the table is built (applyResultsPolicy), and the rows carry
// the result: ResultsScope on the /api/v1 route and on the /api/v2 route it has as its Successor,
// so both versions' admissions come from the one statement the /api/v1 route file makes (R2 of
// dispatch://INFRA-6278/spec). The checks and the refusal's wording read those rows, never the
// list.
//
// The checks sit in a route's chain (routeHandler), before the layers that look a key up, claim
// it or replay what it holds:
//
//   - the route, in the limited-token gate inside decideBrokerToken, which resolves the
//     credential it reads (refuseLimitedToken): a route the list does not name, on either
//     version, is 403 RESULTS_ONLY_TOKEN (resultsOnlyRefusalFor, server.resultsRefusal) before the
//     route's own scopes, the sign-in check and the Idempotency-Key;
//   - the credential, on a /api/v2 route the list names, between the project check and the body
//     (gateResultsScope): no credential is 401, a project that does not exist 404
//     PROJECT_NOT_FOUND, and a credential that is no results token 403 RESULTS_SCOPE_REQUIRED,
//     each before the body is read and before the keyed layer. /api/v1 keeps that check inside
//     its handler, where it has always been, so its answers do not move (R4).

import (
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// resultsList is the results list: every /api/v1 route a results token may call, each route file
// whose declaration states ResultsScope, as "<method> <pattern>", in the order declared walks
// them. Every other route of the table, both versions', and GET /ws/live beside them, answers the
// token 403 RESULTS_ONLY_TOKEN (refuseLimitedToken), so a route added later stays closed to it
// until its file states ResultsScope. The token may call, on /api/v2, the route each entry has as
// its Successor and no other, so the two versions cannot drift.
//
// routes refuses a table this list does not map onto (applyResultsPolicy).
func resultsList(declared []routeDecl) []string {
	var list []string
	for _, route := range declared {
		if route.ResultsScope {
			list = append(list, route.Method+" "+route.Pattern)
		}
	}
	return list
}

// applyResultsPolicy compiles list against table once and stamps ResultsScope on each /api/v1
// route the list names and on the /api/v2 route each has as its Successor. It answers the ways
// the list fails to map onto the table, sorted and each naming the route it concerns, and stamps
// nothing where it finds one:
//
//   - an entry that names a route twice, or one that is no /api/v1 route of the table;
//   - an entry whose route has no /api/v2 successor of its own for the token to call: none
//     declared, one that a successor row deletes in favour of another route, or one the table
//     does not mount.
//
// A results list that opens nothing on /api/v2, or opens a route of one version alone, reads as
// though both versions served the token alike when they do not, so routes refuses to build a
// table it names any of rather than mount it.
func applyResultsPolicy(table []apiRoute, list []string) []string {
	position := make(map[string]int, len(table))
	for at, route := range table {
		position[route.Method+" "+route.Pattern] = at
	}
	var faults []string
	listed := map[string]bool{}
	var admitted []int
	for _, entry := range list {
		at, mounted := position[entry]
		switch {
		case listed[entry]:
			faults = append(faults, entry+" is listed twice")
			continue
		case !mounted || table[at].Version != apiV1:
			faults = append(faults, entry+" is no /api/v1 route the table mounts")
			continue
		}
		listed[entry] = true
		next := table[at].Successor
		target := next.Method + " " + versionPrefix(apiV2) + next.Pattern
		row, served := position[target]
		if next.Method == "" || next.Deleted || !served {
			faults = append(faults, entry+" has no /api/v2 route of its own for the token to call ("+target+")")
			continue
		}
		admitted = append(admitted, at, row)
	}
	if len(faults) > 0 {
		slices.Sort(faults)
		return slices.Compact(faults)
	}
	for _, row := range admitted {
		table[row].ResultsScope = true
	}
	return nil
}

// resultsOnlyRefusalFor is the message of a 403 RESULTS_ONLY_TOKEN the route check answers
// (refuseLimitedToken, server.resultsRefusal): the results list in words, the /api/v1 routes it
// names and the /api/v2 routes each has as its successor, in the order routes() mounts them. It
// reads the rows applyResultsPolicy stamped and derives nothing, so it names exactly the routes
// the running server serves the token.
func resultsOnlyRefusalFor(routes []apiRoute) string {
	var v1, v2 []string
	for _, route := range routes {
		if !route.ResultsScope {
			continue
		}
		name := route.Method + " " + route.Pattern
		if route.Version == apiV1 {
			v1 = append(v1, name)
			continue
		}
		v2 = append(v2, name)
	}
	slices.Sort(v1)
	slices.Sort(v2)
	return "this request's credential is a results token, which may call only the routes Dispatch's results list names (on /api/v1: " +
		strings.Join(v1, ", ") + "; on /api/v2: " + strings.Join(v2, ", ") + "): nothing ran"
}

// gateResultsScope is the credential check of a /api/v2 route the results list names
// (apiRoute.ResultsScope): a request with no credential is answered 401, one whose path names a
// project that does not exist 404 PROJECT_NOT_FOUND, and one whose credential is no results token
// 403 RESULTS_SCOPE_REQUIRED (R2). register wraps it just inside the project check and outside the
// decoder, so it runs before the body is read and before the keyed layer: a credential that may
// not write a result is never handed another request's answer under its Idempotency-Key, claims
// no key, and is told it may not write rather than that its JSON is malformed (root R1.8). A
// results token of another project's path has already been answered 403 PROJECT_SCOPE by the
// project check outside it (withinProjectScope). Every other row is returned unwrapped: /api/v1
// keeps its check inside its handler, where it has always been (R4).
//
// The project it reads is the path's {key}, the project a ResultsScope row's write belongs to
// (projectPathProject, which such a row names as its ProjectOf). A row whose path names none
// reads the empty key, which names no project, so it answers 404 and nothing runs: the gate fails
// closed.
func (s *server) gateResultsScope(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	if route.Version != apiV2 || !route.ResultsScope {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.requireAuthenticated(w, r) {
			return
		}
		if !s.requireProjectV2(w, r, r.PathValue("key")) {
			return
		}
		if !resultsOnlyRequest(r) {
			writeError(w, r, apicode.ResultsScopeRequired, resultsScopeRequired)
			return
		}
		next(w, r)
	}
}
