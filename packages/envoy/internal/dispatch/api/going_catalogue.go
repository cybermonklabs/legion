package api

import (
	"fmt"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/checks"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"

	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

type goingToolRoute struct {
	Route        core.RouteRef
	Path         map[string]string
	WhenArgument string
	WhenValue    any
	Relations    []string
	Members      map[string]goingtools.Member
}

var goingToolRoutes = map[string][]goingToolRoute{
	"dispatch_issue": {{
		Route: apiissues.RoutePostV1Issues, Path: map[string]string{},
		Relations: []string{"child_of", "blocked_by", "affects", "mentions"},
	}},
	"dispatch_issue_update": {
		{
			Route: apiissues.RoutePostV1IssuesKeyStatusChange,
			Path:  map[string]string{"key": "issue"}, WhenArgument: core.OptionIncludeChildren, WhenValue: true,
			Relations: []string{"child_of"},
		},
		{
			Route: apiissues.RoutePostV1IssuesKeyStatusChange,
			Path:  map[string]string{"key": "issue"}, WhenArgument: core.OptionUnlinkChildren, WhenValue: true,
			Relations: []string{"child_of"},
		},
		{
			Route:     apiissues.RoutePatchV1IssuesKey,
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"child_of", "affects"},
			Members:   map[string]goingtools.Member{"before": {To: "rank.before"}, "after": {To: "rank.after"}},
		},
	},
	"dispatch_claim": {
		{
			Route: apiissues.RouteDeleteV1IssuesKeyClaim,
			Path:  map[string]string{"key": "issue"}, WhenArgument: "release", WhenValue: true,
		},
		{
			Route: apiissues.RoutePostV1IssuesKeyClaim,
			Path:  map[string]string{"key": "issue"},
		},
	},
	"dispatch_ask": {
		{
			Route:     routePostV1IssuesKeyAsks,
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"owned_by", "anchored_to", "followed_by", "mentions"},
		},
		{
			Route:     routePostV1ArtifactsIdAsks,
			Path:      map[string]string{"id": "artifact"},
			Relations: []string{"owned_by", "anchored_to", "followed_by", "mentions"},
		},
	},
	"dispatch_edit_ask": {{
		Route: routePatchV1AsksId,
		Path:  map[string]string{"id": "ask"}, Relations: []string{"mentions"},
	}},
	"dispatch_resolve_ask": {{
		Route: routePostV1AsksIdResolve,
		Path:  map[string]string{"id": "ask"},
	}},
	"dispatch_resolve_comment": {{
		Route: conversations.RoutePostV1CommentsIdResolve,
		Path:  map[string]string{"id": "comment"},
	}},
	"dispatch_follow": {
		{
			Route:     routePutV1AsksIdFollowersSessionId,
			Path:      map[string]string{"id": "ask", "session_id": goingtools.CallerSession},
			Relations: []string{"followed_by"},
		},
		{
			Route: routePutV1CommentsIdFollowersSessionId,
			Path:  map[string]string{"id": "comment", "session_id": goingtools.CallerSession},
		},
	},
	"dispatch_unfollow": {
		{
			Route:     routeDeleteV1AsksIdFollowersSessionId,
			Path:      map[string]string{"id": "ask", "session_id": goingtools.CallerSession},
			Relations: []string{"followed_by"},
		},
		{
			Route: routeDeleteV1CommentsIdFollowersSessionId,
			Path:  map[string]string{"id": "comment", "session_id": goingtools.CallerSession},
		},
	},
	"dispatch_comment": {
		{
			Route:     conversations.RoutePostV1IssuesKeyComments,
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"owned_by", "anchored_to", "answers", "replies_to", "mentions"},
		},
		{
			Route:     documents.RoutePostV1ArtifactsIdComments,
			Path:      map[string]string{"id": "artifact"},
			Relations: []string{"owned_by", "anchored_to", "answers", "replies_to", "mentions"},
		},
	},
	"dispatch_suggest": {
		{
			Route:     conversations.RoutePostV1IssuesKeyComments,
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"owned_by", "anchored_to", "mentions"},
		},
		{
			Route:     documents.RoutePostV1ArtifactsIdComments,
			Path:      map[string]string{"id": "artifact"},
			Relations: []string{"owned_by", "anchored_to", "mentions"},
		},
	},
	"dispatch_edit_comment": {{
		Route: conversations.RoutePatchV1CommentsId,
		Path:  map[string]string{"id": "comment"}, Relations: []string{"mentions"},
	}},
	"dispatch_delete_comment": {{
		Route: conversations.RouteDeleteV1CommentsId,
		Path:  map[string]string{"id": "comment"},
	}},
	"dispatch_message": {
		{
			Route:     conversations.RoutePostV1IssuesKeyMessages,
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"replies_to", "mentions"},
		},
		{
			Route:     conversations.RoutePostV1MessagesIdReply,
			Path:      map[string]string{"id": "in_reply_to"},
			Relations: []string{"replies_to", "mentions"},
		},
	},
	"dispatch_edit_message": {{
		Route: conversations.RoutePatchV1MessagesId,
		Path:  map[string]string{"id": "message"}, Relations: []string{"mentions"},
	}},
	"dispatch_delete_message": {{
		Route: conversations.RouteDeleteV1MessagesId,
		Path:  map[string]string{"id": "message"},
	}},
	"dispatch_send_to_agent": {{
		Route: conversations.RoutePostV1AgentsSessionIdMessages,
		Path:  map[string]string{"session_id": "session"}, Relations: []string{"replies_to"},
	}},
	"dispatch_doc_edit": {
		{
			Route:     documents.RoutePostV1IssuesKeyArtifactsSlugEdits,
			Path:      map[string]string{"key": "issue", "slug": "artifact"},
			Relations: []string{"mentions", "needs", "serves"},
		},
		{
			Route:     documents.RoutePostV1ProjectsKeyArtifactsSlugEdits,
			Path:      map[string]string{"key": "project", "slug": "artifact"},
			Relations: []string{"mentions", "needs", "serves"},
		},
		{
			Route:     documents.RoutePostV1ArtifactsIdEdits,
			Path:      map[string]string{"id": "artifact"},
			Relations: []string{"mentions", "needs", "serves"},
		},
	},
	"dispatch_request_approval": {{
		Route: documents.RoutePostV1ArtifactsIdApprovalRequests,
		Path:  map[string]string{"id": "artifact"}, Relations: []string{"owned_by"},
	}},
	"dispatch_plan_approve": {{
		Route: documents.RoutePostV1ArtifactsIdPlanReviews,
		Path:  map[string]string{"id": "artifact"},
	}},
	"dispatch_result": {
		{
			Route: checks.RoutePostV1ResultsIdRetract,
			Path:  map[string]string{"id": "retract"},
		},
		{
			Route: apiissues.RoutePostIssuesKeyResultCarries,
			Path:  map[string]string{"key": "issue"}, WhenArgument: "carried_from",
		},
		{
			Route: apiissues.RoutePostV1IssuesKeyResults,
			Path:  map[string]string{"key": "issue"},
		},
	},
	"dispatch_deploy": {{Route: apidelivery.RoutePostV1Deploys}},
	"dispatch_artifact": {
		{
			Route:     documents.RoutePostV1IssuesKeyArtifacts,
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"attached_to", "mentions"},
		},
		{
			Route:     documents.RoutePostV1ProjectsKeyArtifacts,
			Path:      map[string]string{"key": "project"},
			Relations: []string{"mentions"},
		},
		{
			Route: documents.RoutePostV1AgentsSessionIdArtifacts,
			Path:  map[string]string{"session_id": goingtools.CallerSession},
		},
	},
	"dispatch_artifact_delete": {{
		Route: documents.RouteDeleteV1ArtifactsId,
		Path:  map[string]string{"id": "artifact"},
	}},
	"dispatch_artifact_restore": {{
		Route: documents.RoutePostArtifactsIdRestores,
		Path:  map[string]string{"id": "artifact"},
	}},
	"dispatch_project": {{
		Route: apiaccess.RoutePostV1Projects, Path: map[string]string{},
	}},
	"dispatch_architecture_sync": {{
		Route: checks.RoutePostV1ProjectsKeyArchitectureSourcesSync,
		Path:  map[string]string{"key": "project"}, Relations: []string{"depends_on", "affects"},
	}},
	"dispatch_handoff_write": {{
		Route: apiissues.RoutePostV1IssuesKeyHandoffsPhase,
		Path:  map[string]string{"key": "issue", "phase": "phase"},
	}},
	"dispatch_lens": {{
		Route:     apiissues.RoutePostV1IssuesKeyLenses,
		Path:      map[string]string{"key": "issue"},
		Relations: []string{"part_of", "has_kind", "triggered_by", "authored_by"},
	}},
	"dispatch_finding": {{
		Route:     apiissues.RoutePostV1IssuesKeyNodesIdFindings,
		Path:      map[string]string{"key": "issue", "id": "lens"},
		Relations: []string{"part_of", "authored_by"},
	}},
	"dispatch_risk": {{
		Route:     apiissues.RoutePostV1IssuesKeyRisks,
		Path:      map[string]string{"key": "issue"},
		Relations: []string{"part_of", "prevented_by", "authored_by"},
	}},
	"dispatch_constraint": {{
		Route:     apiissues.RoutePostV1IssuesKeyConstraints,
		Path:      map[string]string{"key": "issue"},
		Relations: []string{"part_of", "authored_by"},
	}},
	"dispatch_pointer": {{
		Route:     apiissues.RoutePostV1IssuesKeyNodesIdPointers,
		Path:      map[string]string{"key": "issue", "id": "node"},
		Relations: graphstore.PointerKinds(),
	}},
}

// BuildGoingCatalogue is the /api/v1 catalogue of the server's own route table, with no test
// hooks: what `envoy-dispatch` serves and what a caller outside a request builds. register builds
// the server's two from the table it mounts.
func BuildGoingCatalogue() (core.GoingCatalogue, error) {
	return buildGoingCatalogue((&server{Server: &core.Server{}}).routes(), core.ApiV1)
}

func buildGoingCatalogue(routes []core.ApiRoute, version core.ApiVersion) (core.GoingCatalogue, error) {
	if version == core.ApiV2 {
		return apigoing.BuildGoingCatalogueWith(routes, version, goingtools.WritesV2(), nil)
	}
	table, refusals := resolveGoingToolRoutes(routes, version, goingToolRoutes)
	return apigoing.BuildGoingCatalogueWith(routes, version, table, refusals)
}

func resolveGoingToolRoutes(routes []core.ApiRoute, version core.ApiVersion, table map[string][]goingToolRoute) (map[string][]goingtools.Route, []string) {
	served, replaced := make(map[core.RouteRef]core.ApiRoute, len(routes)), map[core.RouteRef]core.ApiRoute{}
	for _, route := range routes {
		if route.Version != version {
			continue
		}
		served[route.Ref] = route
		if route.Replaces != (core.RouteRef{}) {
			replaced[route.Replaces] = route
		}
	}
	resolved := make(map[string][]goingtools.Route, len(table))
	var refusals []string
	for tool, rows := range table {
		bound := make([]goingtools.Route, 0, len(rows))
		for index, row := range rows {
			route, held := served[row.Route]
			if !held {
				why := "names no route the table serves at " + core.VersionPrefix(version)
				if operation, moved := replaced[row.Route]; moved {
					why = fmt.Sprintf("names the row of package api that %s %s, an operation of module %s, replaces: give the row that operation's reference (core.OperationRouteRef)",
						operation.Method, operation.Pattern, operation.Ref.Module)
				}
				refusals = append(refusals, fmt.Sprintf("%s: its row %d %s", tool, index+1, why))
				continue
			}
			bound = append(bound, goingtools.Route{
				Method: route.Method, Pattern: route.Pattern, Path: row.Path,
				WhenArgument: row.WhenArgument, WhenValue: row.WhenValue, Relations: row.Relations, Members: row.Members,
			})
		}
		resolved[tool] = bound
	}
	return resolved, refusals
}
