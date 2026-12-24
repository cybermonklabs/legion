package api

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

type goingToolRoute struct {
	Route        RouteRef
	Path         map[string]string
	WhenArgument string
	WhenValue    any
	Relations    []string
}

var goingToolRoutes = map[string][]goingToolRoute{
	"dispatch_issue": {{
		Route: routePostV1Issues, Path: map[string]string{},
		Relations: []string{"child_of", "blocked_by", "affects", "mentions"},
	}},
	"dispatch_issue_update": {
		{
			Route: routePostV1IssuesKeyStatusChange,
			Path:  map[string]string{"key": "issue"}, WhenArgument: optionIncludeChildren, WhenValue: true,
			Relations: []string{"child_of"},
		},
		{
			Route: routePostV1IssuesKeyStatusChange,
			Path:  map[string]string{"key": "issue"}, WhenArgument: optionUnlinkChildren, WhenValue: true,
			Relations: []string{"child_of"},
		},
		{
			Route:     routePatchV1IssuesKey,
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"child_of", "affects"},
		},
	},
	"dispatch_claim": {
		{
			Route: routeDeleteV1IssuesKeyClaim,
			Path:  map[string]string{"key": "issue"}, WhenArgument: "release", WhenValue: true,
		},
		{
			Route: routePostV1IssuesKeyClaim,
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
		Route: routePostV1CommentsIdResolve,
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
			Route:     routePostV1IssuesKeyComments,
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"owned_by", "anchored_to", "answers", "replies_to", "mentions"},
		},
		{
			Route:     routePostV1ArtifactsIdComments,
			Path:      map[string]string{"id": "artifact"},
			Relations: []string{"owned_by", "anchored_to", "answers", "replies_to", "mentions"},
		},
	},
	"dispatch_suggest": {
		{
			Route:     routePostV1IssuesKeyComments,
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"owned_by", "anchored_to", "mentions"},
		},
		{
			Route:     routePostV1ArtifactsIdComments,
			Path:      map[string]string{"id": "artifact"},
			Relations: []string{"owned_by", "anchored_to", "mentions"},
		},
	},
	"dispatch_edit_comment": {{
		Route: routePatchV1CommentsId,
		Path:  map[string]string{"id": "comment"}, Relations: []string{"mentions"},
	}},
	"dispatch_delete_comment": {{
		Route: routeDeleteV1CommentsId,
		Path:  map[string]string{"id": "comment"},
	}},
	"dispatch_message": {
		{
			Route:     routePostV1IssuesKeyMessages,
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"replies_to", "mentions"},
		},
		{
			Route:     routePostV1MessagesIdReply,
			Path:      map[string]string{"id": "in_reply_to"},
			Relations: []string{"replies_to", "mentions"},
		},
	},
	"dispatch_edit_message": {{
		Route: routePatchV1MessagesId,
		Path:  map[string]string{"id": "message"}, Relations: []string{"mentions"},
	}},
	"dispatch_delete_message": {{
		Route: routeDeleteV1MessagesId,
		Path:  map[string]string{"id": "message"},
	}},
	"dispatch_send_to_agent": {{
		Route: routePostV1AgentsSessionIdMessages,
		Path:  map[string]string{"session_id": "session"}, Relations: []string{"replies_to"},
	}},
	"dispatch_doc_edit": {
		{
			Route:     routePostV1IssuesKeyArtifactsSlugEdits,
			Path:      map[string]string{"key": "issue", "slug": "artifact"},
			Relations: []string{"mentions", "needs", "serves"},
		},
		{
			Route:     routePostV1ProjectsKeyArtifactsSlugEdits,
			Path:      map[string]string{"key": "project", "slug": "artifact"},
			Relations: []string{"mentions", "needs", "serves"},
		},
		{
			Route:     routePostV1ArtifactsIdEdits,
			Path:      map[string]string{"id": "artifact"},
			Relations: []string{"mentions", "needs", "serves"},
		},
	},
	"dispatch_request_approval": {{
		Route: routePostV1ArtifactsIdApprovalRequests,
		Path:  map[string]string{"id": "artifact"}, Relations: []string{"owned_by"},
	}},
	"dispatch_plan_approve": {{
		Route: routePostV1ArtifactsIdPlanReviews,
		Path:  map[string]string{"id": "artifact"},
	}},
	"dispatch_result": {
		{
			Route: routePostV1ResultsIdRetract,
			Path:  map[string]string{"id": "retract"},
		},
		{
			Route: routePostV1IssuesKeyResults,
			Path:  map[string]string{"key": "issue"},
		},
	},
	"dispatch_deploy": {{Route: routePostV1Deploys}},
	"dispatch_artifact": {
		{
			Route:     routePostV1IssuesKeyArtifacts,
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"attached_to", "mentions"},
		},
		{
			Route:     routePostV1ProjectsKeyArtifacts,
			Path:      map[string]string{"key": "project"},
			Relations: []string{"mentions"},
		},
		{
			Route: routePostV1AgentsSessionIdArtifacts,
			Path:  map[string]string{"session_id": goingtools.CallerSession},
		},
	},
	"dispatch_artifact_delete": {{
		Route: routeDeleteV1ArtifactsId,
		Path:  map[string]string{"id": "artifact"},
	}},
	"dispatch_artifact_restore": {{
		Route: routePostArtifactsIdRestores,
		Path:  map[string]string{"id": "artifact"},
	}},
	"dispatch_project": {{
		Route: routePostV1Projects, Path: map[string]string{},
	}},
	"dispatch_architecture_sync": {{
		Route: routePostV1ProjectsKeyArchitectureSourcesSync,
		Path:  map[string]string{"key": "project"}, Relations: []string{"depends_on", "affects"},
	}},
	"dispatch_handoff_write": {{
		Route: routePostV1IssuesKeyHandoffsPhase,
		Path:  map[string]string{"key": "issue", "phase": "phase"},
	}},
	"dispatch_lens": {{
		Route:     routePostV1IssuesKeyLenses,
		Path:      map[string]string{"key": "issue"},
		Relations: []string{"part_of", "has_kind", "triggered_by", "authored_by"},
	}},
	"dispatch_finding": {{
		Route:     routePostV1IssuesKeyNodesIdFindings,
		Path:      map[string]string{"key": "issue", "id": "lens"},
		Relations: []string{"part_of", "authored_by"},
	}},
	"dispatch_risk": {{
		Route:     routePostV1IssuesKeyRisks,
		Path:      map[string]string{"key": "issue"},
		Relations: []string{"part_of", "prevented_by", "authored_by"},
	}},
	"dispatch_constraint": {{
		Route:     routePostV1IssuesKeyConstraints,
		Path:      map[string]string{"key": "issue"},
		Relations: []string{"part_of", "authored_by"},
	}},
	"dispatch_pointer": {{
		Route:     routePostV1IssuesKeyNodesIdPointers,
		Path:      map[string]string{"key": "issue", "id": "node"},
		Relations: graphstore.PointerKinds(),
	}},
}

func resolveGoingToolRoutes(routes []apiRoute, version apiVersion, table map[string][]goingToolRoute) (map[string][]goingtools.Route, []string) {
	served := make(map[RouteRef]apiRoute, len(routes))
	for _, route := range routes {
		if route.Version == version {
			served[route.ref] = route
		}
	}
	resolved := make(map[string][]goingtools.Route, len(table))
	var refusals []string
	for tool, rows := range table {
		bound := make([]goingtools.Route, 0, len(rows))
		for index, row := range rows {
			route, held := served[row.Route]
			if !held {
				refusals = append(refusals, fmt.Sprintf("%s: its row %d names no route the table serves at %s", tool, index+1, versionPrefix(version)))
				continue
			}
			bound = append(bound, goingtools.Route{
				Method: route.Method, Pattern: route.Pattern, Path: row.Path,
				WhenArgument: row.WhenArgument, WhenValue: row.WhenValue, Relations: row.Relations,
			})
		}
		resolved[tool] = bound
	}
	return resolved, refusals
}
