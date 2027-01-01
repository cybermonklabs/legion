package requestkit

import (
	"net/http"

	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"slices"
)

func DocumentOwnerOf(pattern string) core.DocumentOwnerKindForAPI {
	switch {
	case core.Addresses(pattern, "/api/v1/issues/{key}/artifacts/{slug}"):
		return core.DocumentOwnerIssue
	case core.Addresses(pattern, "/api/v1/projects/{key}/artifacts/{slug}"):
		return core.DocumentOwnerProject
	}
	return core.DocumentOwnerNone
}

func V1Route(s *core.Server, declaration core.RouteDecl) core.ApiRoute {
	row := core.RouteRow{
		Method: declaration.Method, Pattern: declaration.Pattern, Caller: declaration.Caller, Sight: declaration.Sight, OwnerRules: declaration.OwnerRules,
		Description: declaration.Description,
		Scope:       declaration.WriteClass, WritesContent: declaration.WritesContent, Shape: declaration.Shape,
		IDs: declaration.ID, Read: declaration.Read, CreatesCredential: declaration.CreatesCredential,
		ApproveOnly: declaration.ApproveOnly, ApproveApprovalAsks: declaration.ApproveApprovalAsks, Delegation: declaration.Delegation,
		DelegationRead: declaration.DelegationRead, VariesOnAsks: declaration.VariesOnAsks, HidesRow: declaration.HidesRow, BodyLimit: declaration.BodyLimitForAPI(),
		RefusesClosedOwner: declaration.RefusesClosedOwner, Resumes: declaration.Resumes,
		Reread: declaration.Reread, AnswerHoldsSecret: declaration.AnswerHoldsSecret,
		StatusChangeForm: declaration.StatusChangeForm,
		AbsentFields:     declaration.AbsentFields, Freshness: declaration.Freshness, Deadline: declaration.Deadline,
		GoingExempt: declaration.GoingExempt, Judge: declaration.Judge, ResultsScope: declaration.ResultsScope, DeploysScope: declaration.DeploysScope,
		TargetsPathIssue: declaration.TargetsPathIssue, SendsOnLaterPost: declaration.SendsOnLaterPost, ProjectOf: core.ProjectPathOf(declaration.ProjectOf, declaration.Pattern),
	}
	if declaration.Describe != nil {
		row.Description = declaration.Describe(s)
	}
	switch {
	case declaration.HandlerKey != "":
		row.Handler = s.Deps.BoundHandlers[declaration.HandlerKey]
	case declaration.Handler != nil:
		row.Handler = Of(s).bound(declaration.Handler)
	}
	if strings.Contains(row.Pattern, "{session_id}") {
		row.SessionPath = "session_id"
	}
	if declaration.Replay != nil {
		row.Replay = declaration.Replay(s)
	}
	row.RefuseKey = declaration.RefuseKey
	if authorize := declaration.AuthorizeStoredSuccess; authorize != nil {
		row.AuthorizeStoredSuccess = func(w http.ResponseWriter, r *http.Request, stored []byte) bool {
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
	return core.ApiRoute{
		RouteRow: row, Version: core.ApiV1, Successor: declaration.Successor,
		HandlerKey: declaration.HandlerKey,
	}
}

const (
	PartPath core.RequestPart = "path"
)

func MountRow(row core.RouteRow) []core.ApiRoute {
	row.ProjectOf = core.ProjectPathOf(row.ProjectOf, row.Pattern)
	versions := []core.ApiVersion{core.ApiV1, core.ApiV2}
	if row.Versions == core.OnlyV2 {
		versions = []core.ApiVersion{core.ApiV2}
	}
	routes := make([]core.ApiRoute, 0, len(versions))
	for _, version := range versions {
		mounted := core.ApiRoute{RouteRow: row, Version: version, Columns: true}
		mounted.Pattern = core.VersionPrefix(version) + row.Pattern
		mounted.BodyLimit = row.BodyLimitForAPI()
		if version == core.ApiV1 {
			mounted.Successor = core.Successor{Method: row.Method, Pattern: row.Pattern}
		}
		routes = append(routes, mounted)
	}
	return routes
}

func ServedAt(version core.ApiVersion, routes []core.ApiRoute) []core.ApiRoute {
	count := 0
	for index := range routes {
		if routes[index].Version == version {
			count++
		}
	}
	served := slices.Grow(routes[:0:0], count)
	for index := range routes {
		if routes[index].Version == version {
			served = append(served, routes[index])
		}
	}
	return served
}
