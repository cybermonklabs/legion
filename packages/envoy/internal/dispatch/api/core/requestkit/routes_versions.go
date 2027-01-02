package requestkit

import (
	"cmp"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func DocumentOwnerOf(pattern string) routing.DocumentOwnerKind {
	switch {
	case core.Addresses(pattern, "/api/v1/issues/{key}/artifacts/{slug}"):
		return routing.DocumentOwnerIssue
	case core.Addresses(pattern, "/api/v1/projects/{key}/artifacts/{slug}"):
		return routing.DocumentOwnerProject
	}
	return routing.DocumentOwnerNone
}

func V1Route(s *core.Server, declaration core.RouteDecl) core.ApiRoute {
	row := core.RouteRow{
		Method: declaration.Method, Pattern: declaration.Pattern, Caller: declaration.Caller, Sight: declaration.Sight, FullMembersOnly: declaration.FullMembersOnly, OnRequestPool: declaration.OnRequestPool, OwnerRules: declaration.OwnerRules,
		Description: declaration.Description,
		Scope:       declaration.WriteClass, WritesContent: declaration.WritesContent, Shape: declaration.Shape,
		IDs: declaration.ID, Read: declaration.Read, CreatesCredential: declaration.CreatesCredential,
		ApproveOnly: declaration.ApproveOnly, ApproveApprovalAsks: declaration.ApproveApprovalAsks, Delegation: declaration.Delegation,
		DelegationRead: declaration.DelegationRead, VariesOnAsks: declaration.VariesOnAsks, HidesRow: declaration.HidesRow, BodyLimit: declaration.BodyLimitForAPI(),
		RefusesClosedOwner: declaration.RefusesClosedOwner, Resumes: declaration.Resumes,
		Reread: declaration.Reread, AnswerHoldsSecret: declaration.AnswerHoldsSecret,
		StatusChangeForm: declaration.StatusChangeForm,
		AbsentFields:     declaration.AbsentFields, Freshness: declaration.Freshness, Deadline: declaration.Deadline,
		Ended:       declaration.Ended,
		GoingExempt: declaration.GoingExempt, Judge: declaration.Judge, ResultsScope: declaration.ResultsScope, DeploysScope: declaration.DeploysScope,
		TargetsPathIssue: declaration.TargetsPathIssue, ProjectOf: core.ProjectPathOf(declaration.ProjectOf, declaration.Pattern),
	}
	if declaration.Describe != nil {
		row.Description = declaration.Describe(s)
	}
	switch {
	case declaration.Recovery != nil:
		row.Recovery = declaration.Recovery(s)
		row.Handler = row.Recovery.Handler
	case declaration.Handler != nil:
		row.Handler = Of(s).bound(declaration.Handler)
	}
	if strings.Contains(row.Pattern, "{session_id}") {
		row.SessionPath = "session_id"
	}
	if authorize := declaration.AuthorizeStoredSuccess; authorize != nil {
		row.AuthorizeStoredSuccess = func(w http.ResponseWriter, r *http.Request, stored []byte) ([]byte, bool) {
			return authorize(s, w, r, stored)
		}
	}
	if withholds := declaration.WithholdsStoredSuccess; withholds != nil {
		row.WithholdsStoredSuccess = func(r *http.Request, stored []byte) (bool, error) {
			return withholds(s, r, stored)
		}
	}
	row.DocumentOwner = DocumentOwnerOf(row.Pattern)
	if declaration.ResolvesQueryIDPrefix {
		row.Refusals = []apicode.Refusal{core.RefPrefixAmbiguousRefusal}
	}
	return core.ApiRoute{RouteRow: row, Version: core.ApiV1, Successor: declaration.Successor}
}

func MountRow(row core.RouteRow) []core.ApiRoute {
	if !row.HasCases() {
		row.ProjectOf = core.ProjectPathOf(row.ProjectOf, row.Pattern)
	}
	if row.Handler == nil {
		row.Handler = row.Recovery.Handler
	}
	routes := make([]core.ApiRoute, 0, 3)
	mount := func(version core.ApiVersion, method, pattern string) {
		mounted := core.ApiRoute{RouteRow: row, Version: version, Columns: true}
		mounted.Method, mounted.Pattern = method, pattern
		if mounted.AtInternal() {
			mounted.OfRow = core.RowAddress{Method: row.Method, Pattern: row.Pattern}
		}
		if !row.HasCases() {
			mounted.BodyLimit = row.BodyLimitForAPI()
		}
		mounted.MountCases()
		if version == core.ApiV1 {
			mounted.Successor = core.Successor{Method: row.Method, Pattern: row.Pattern}
		}
		routes = append(routes, mounted)
	}
	if row.Versions != routing.OnlyV2 && row.Versions != routing.OnlyInternal {
		mount(core.ApiV1, row.Method, core.VersionPrefix(core.ApiV1)+row.Pattern)
	}
	if row.Versions != routing.OnlyV1 && row.Versions != routing.OnlyInternal {
		mount(core.ApiV2, row.Method, core.VersionPrefix(core.ApiV2)+row.Pattern)
	}
	if row.Versions == routing.OnlyInternal || row.Internal.Stated() {
		mount(core.ApiV2, cmp.Or(row.Internal.Method, row.Method), core.InternalPrefix+cmp.Or(row.Internal.Pattern, row.Pattern))
	}
	return routes
}

func ServedAt(version core.ApiVersion, routes []core.ApiRoute) []core.ApiRoute {
	return routesWhere(routes, func(route *core.ApiRoute) bool { return route.Version == version && !route.AtInternal() })
}

// Announced is the routes that the API names to its callers: those of routes that have not ended.
func Announced(routes []core.ApiRoute) []core.ApiRoute {
	return routesWhere(routes, func(route *core.ApiRoute) bool { return !route.HasEnded() })
}

// InternalAddressFaults names what is wrong with the routes under /api/internal: one that no program
// is named for, and one whose path values are not those of its row, by which its project, its sight
// and the digest of its Idempotency-Key are found.
func InternalAddressFaults(routes []core.ApiRoute) []string {
	var faults []string
	for _, route := range ServedInternally(routes) {
		address := route.Method + " " + route.Pattern
		if len(route.Internal.Programs) == 0 || slices.Contains(route.Internal.Programs, "") {
			faults = append(faults, address+" names no program that it is for")
		}
		if held, want := routing.PatternWildcards(route.Pattern), routing.PatternWildcards(route.OfRow.Pattern); !slices.Equal(held, want) {
			faults = append(faults, fmt.Sprintf("%s holds the path values %v, and its row %v", address, held, want))
		}
	}
	return faults
}

// EndedFaults names each route that states an end at a version it is not served at. Nothing ends
// there: production goes on serving the route at its own version, and each list names it.
func EndedFaults(routes []core.ApiRoute) []string {
	var faults []string
	for index := range routes {
		route := &routes[index]
		for name, end := range endNames {
			if route.Ended&end&^publicVersions(route) != 0 {
				faults = append(faults, fmt.Sprintf("%s %s states %s, and it is not served there", route.Method, route.Pattern, name))
			}
		}
	}
	slices.Sort(faults)
	return faults
}

var endNames = map[string]routing.Ended{"EndedV1": routing.EndedV1, "EndedV2": routing.EndedV2}

func publicVersions(route *core.ApiRoute) routing.Ended {
	switch {
	case !route.Columns && !route.TestHook.Marked(), route.Versions == routing.OnlyV1:
		return routing.EndedV1
	case route.Versions == routing.OnlyV2:
		return routing.EndedV2
	case route.Versions == routing.OnlyInternal:
		return 0
	}
	return routing.EndedBoth
}

// ServedInternally is the routes that stand under /api/internal.
func ServedInternally(routes []core.ApiRoute) []core.ApiRoute {
	return routesWhere(routes, (*core.ApiRoute).AtInternal)
}

func routesWhere(routes []core.ApiRoute, holds func(*core.ApiRoute) bool) []core.ApiRoute {
	count := 0
	for index := range routes {
		if holds(&routes[index]) {
			count++
		}
	}
	served := slices.Grow(routes[:0:0], count)
	for index := range routes {
		if holds(&routes[index]) {
			served = append(served, routes[index])
		}
	}
	return served
}
