package api

import (
	"fmt"

	"net/http"

	"slices"
	"sort"

	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/blockwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
)

var goingToolsLeftOut = []struct{ Tool, Reason string }{
	{"dispatch_review", "a review records an approval or a changes request in a person's name"},
	{"dispatch_parent_approve", "a parent approval records the parent architect's own decision"},
	{"dispatch_answer", "an answer records a person's answer to an ask in their name"},
	{"dispatch_settle", "dispatch_settle, written by a person's credential, records that the person settled a proposal, which is the person's own call"},
	{"dispatch_state", "dispatch_state moves a node out of settled, which undoes a settle, or into gone, which is final"},
	{"dispatch_premortem_convert", "dispatch_premortem_convert retires a document once and moves its address to the lens it writes in its place"},
	{"dispatch_config", "dispatch_config changes project and deployment settings"},
	{"dispatch_artifact_rename", "dispatch_artifact_rename renames a document"},
	{"dispatch_accept_suggestion", "dispatch_accept_suggestion accepts a suggestion"},
	{"dispatch_reject_suggestion", "dispatch_reject_suggestion rejects a suggestion"},
	{"dispatch_reopen_comment", "dispatch_reopen_comment reopens a thread"},
	{"dispatch_api", "dispatch_api sends a request of any route of the table under /api/v1, the writes the catalogue leaves out among them"},
	{"dispatch_issue_blocker_add", "dispatch_issue_blocker_add would send its blocked_by list as the body member of that name, since the catalogue's caller sends each argument as the member of its own name (GoingCaller.Do), and that member replaces the issue's whole list of blocked-by links"},
	{"dispatch_issue_blocker_remove", "dispatch_issue_blocker_remove would send its list the same way, so the catalogue has no action that changes an issue's blocked-by links"},
}

const (
	goingWriteArchitecture   = "dispatch_config's write of which repositories' architecture model a project holds"
	goingWriteProvenSessions = "dispatch_config's write, which turns a check of a project on or off"
	goingWriteSpecSources    = "dispatch_config's write of which repositories' approved spec a project holds"
	goingWriteReview         = "a review records an approval or a changes request in a person's name"

	goingWriteLegionRecord = "the Legion daemon's record of the issue's workflow, which its session alone writes"

	goingWritePushDevice = "a signed-in browser's own push subscription, which it makes and ends itself and no agent's command does"
)

func goingToolsLeftOutNames() string {
	tools := make([]string, len(goingToolsLeftOut))
	for index, left := range goingToolsLeftOut {
		tools[index] = left.Tool
	}
	return core.JoinAnd(tools)
}

func goingToolsAwaitingV2() string {
	var tools []string
	for _, tool := range toolspec.DispatchTools {
		if rows, writes := goingtools.WritesV2()[tool.Name]; writes && len(rows) == 0 {
			tools = append(tools, tool.Name)
		}
	}
	if len(tools) == 0 {
		return ""
	}
	return ", and not " + core.JoinAnd(tools) + ", whose /api/v1 routes have no /api/v2 route yet"
}

func goingToolsLeftOutReasons() string {
	reasons := make([]string, len(goingToolsLeftOut))
	for index, left := range goingToolsLeftOut {
		reasons[index] = left.Reason
	}
	return strings.Join(reasons, ", ") + ", and the loop that proposes operations must never propose any of them"
}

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
		Route: routePostV1Issues, Path: map[string]string{},
		Relations: []string{"child_of", "blocked_by", "affects", "mentions"},
	}},
	"dispatch_issue_update": {
		{
			Route: routePostV1IssuesKeyStatusChange,
			Path:  map[string]string{"key": "issue"}, WhenArgument: core.OptionIncludeChildren, WhenValue: true,
			Relations: []string{"child_of"},
		},
		{
			Route: routePostV1IssuesKeyStatusChange,
			Path:  map[string]string{"key": "issue"}, WhenArgument: core.OptionUnlinkChildren, WhenValue: true,
			Relations: []string{"child_of"},
		},
		{
			Route:     routePatchV1IssuesKey,
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"child_of", "affects"},
			Members:   map[string]goingtools.Member{"before": {To: "rank.before"}, "after": {To: "rank.after"}},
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
			Route: routePostIssuesKeyResultCarries,
			Path:  map[string]string{"key": "issue"}, WhenArgument: "carried_from",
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

func mutatingRoutes(routes []core.ApiRoute, version core.ApiVersion) map[string]bool {
	mutating := make(map[string]bool, len(routes))
	for _, route := range routes {
		if route.Method == http.MethodGet || route.Version != version {
			continue
		}
		mutating[route.Method+" "+route.Pattern] = true
	}
	return mutating
}

func edgeFamilies() []string {
	return append(slices.Clone(blockwire.GraphEdgeKinds), pmdoc.LinkKinds()...)
}

func goingPlaceholders(pattern string) []string {
	var placeholders []string
	for rest := pattern; ; {
		opened := strings.Index(rest, "{")
		if opened < 0 {
			return placeholders
		}
		rest = rest[opened+1:]
		closed := strings.Index(rest, "}")
		if closed < 0 {
			return placeholders
		}
		placeholders = append(placeholders, rest[:closed])
		rest = rest[closed+1:]
	}
}

// BuildGoingCatalogue is the /api/v1 catalogue of the server's own route table, with no test
// hooks: what `envoy-dispatch` serves and what a caller outside a request builds. register builds
// the server's two from the table it mounts.
func BuildGoingCatalogue() (core.GoingCatalogue, error) {
	return buildGoingCatalogue((&server{Server: &core.Server{}}).routes(), core.ApiV1)
}

func buildGoingCatalogue(routes []core.ApiRoute, version core.ApiVersion) (core.GoingCatalogue, error) {
	if version == core.ApiV2 {
		return buildGoingCatalogueWith(routes, version, goingtools.WritesV2(), nil)
	}
	table, refusals := resolveGoingToolRoutes(routes, version, goingToolRoutes)
	return buildGoingCatalogueWith(routes, version, table, refusals)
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

func buildGoingCatalogueWith(routes []core.ApiRoute, version core.ApiVersion, table map[string][]goingtools.Route, refusals []string) (core.GoingCatalogue, error) {
	mutating := mutatingRoutes(routes, version)
	served := make(map[string]bool, len(routes))
	for _, route := range routes {
		if route.Version == version {
			served[route.Method+" "+route.Pattern] = true
		}
	}
	families := edgeFamilies()
	catalogue := core.GoingCatalogue{
		ActionsForAPI: make([]core.GoingAction, 0, len(table)),
		ByAction:      make(map[string]int, len(table)),
		Version:       version,
	}
	awaiting := map[string]bool{}
	for _, tool := range toolspec.DispatchTools {
		rows, writes := table[tool.Name]
		if !writes {
			continue
		}
		if len(rows) == 0 {
			awaiting[tool.Name] = true
			continue
		}
		takes := make(map[string]bool, len(tool.Arguments))
		for _, argument := range tool.Arguments {
			takes[argument.Name] = true
		}
		entry := core.GoingAction{
			Action:      tool.Name,
			Description: tool.Description,
			Routes:      make([]core.GoingRoute, 0, len(rows)),
			Request:     tool.Arguments,
			Example:     tool.Example,
		}
		for _, row := range rows {
			name := row.Method + " " + row.Pattern
			switch {
			case !served[name]:
				refusals = append(refusals, fmt.Sprintf("%s: %s is no row of the route table", tool.Name, name))
			case !mutating[name]:
				refusals = append(refusals, fmt.Sprintf("%s: %s is no write of the route table", tool.Name, name))
			}
			for _, placeholder := range goingPlaceholders(row.Pattern) {
				if _, bound := row.Path[placeholder]; !bound {
					refusals = append(refusals, fmt.Sprintf("%s: %s binds nothing to {%s}", tool.Name, name, placeholder))
				}
			}
			for placeholder, argument := range row.Path {
				if !strings.Contains(row.Pattern, "{"+placeholder+"}") {
					refusals = append(refusals, fmt.Sprintf("%s: %s has no placeholder {%s}", tool.Name, name, placeholder))
				}
				if argument != goingtools.CallerSession && !takes[argument] {
					refusals = append(refusals, fmt.Sprintf("%s: {%s} is bound to %q, which is no argument of the tool", tool.Name, placeholder, argument))
				}
			}
			if row.WhenArgument != "" && !takes[row.WhenArgument] {
				refusals = append(refusals, fmt.Sprintf("%s: %s is picked by %q, which is no argument of the tool", tool.Name, name, row.WhenArgument))
			}
			for argument, member := range row.Members {
				if !takes[argument] {
					refusals = append(refusals, fmt.Sprintf("%s: %s maps %q to a body member, which is no argument of the tool", tool.Name, name, argument))
				}
				if (member.To == "") == (member.Unsent == "") || (member.Joins && !strings.Contains(member.To, ".")) || (member.List && member.To == "") {
					refusals = append(refusals, fmt.Sprintf("%s: %s says of %q neither or both of a member it is sent as and why it is unsent, "+
						"joins it to no object's member, or sends it as a list at no member", tool.Name, name, argument))
				}
			}
			for member := range row.Body {
				if takes[member] {
					refusals = append(refusals, fmt.Sprintf("%s: %s fixes the body member %q, which is an argument of the tool", tool.Name, name, member))
				}
			}
			for _, relation := range row.Relations {
				if !slices.Contains(families, relation) {
					refusals = append(refusals, fmt.Sprintf("%s: relation %q is neither a structural edge kind (%s) nor a block[] attribute (%s)",
						tool.Name, relation, strings.Join(blockwire.GraphEdgeKinds, ", "), strings.Join(pmdoc.LinkKinds(), ", ")))
				}
				if !slices.Contains(entry.Relations, relation) {
					entry.Relations = append(entry.Relations, relation)
				}
			}
			entry.Routes = append(entry.Routes, core.GoingRoute{
				Method:       row.Method,
				Pattern:      row.Pattern,
				Path:         row.Path,
				WhenArgument: row.WhenArgument,
				WhenValue:    row.WhenValue,
				Body:         row.Body,
				Members:      row.Members,
			})
		}
		catalogue.ByAction[tool.Name] = len(catalogue.ActionsForAPI)
		catalogue.ActionsForAPI = append(catalogue.ActionsForAPI, entry)
	}
	for name := range table {
		if _, held := catalogue.ByAction[name]; !held && !awaiting[name] {
			refusals = append(refusals, name+": no dispatch tool of that name (packages/contracts/src/dispatch-tools.ts)")
		}
	}
	if len(refusals) > 0 {
		sort.Strings(refusals)
		return core.GoingCatalogue{}, fmt.Errorf("%d catalogue entry problem(s):\n%s", len(refusals), strings.Join(refusals, "\n"))
	}
	if version == core.ApiV2 {
		catalogue.ActionsV2 = goingActionsV2(catalogue)
	}
	return catalogue, nil
}

type goingCatalogueBody struct {
	Total   int                `json:"total"`
	Actions []core.GoingAction `json:"actions"`
}

func (s *server) getGoingCatalogue(w http.ResponseWriter, r *http.Request) {
	actions := s.Going.Actions()
	routing.WriteJSON(w, http.StatusOK, goingCatalogueBody{Total: len(actions), Actions: actions})
}

func goingActionsV2(catalogue core.GoingCatalogue) []core.GoingActionV2 {
	actions := make([]core.GoingActionV2, len(catalogue.ActionsForAPI))
	for index, action := range catalogue.ActionsForAPI {
		routes := make([]core.GoingRouteV2, len(action.Routes))
		for at, route := range action.Routes {
			routes[at] = core.GoingRouteV2{Method: route.Method, Pattern: route.Pattern, Body: route.Body}
		}
		actions[index] = core.GoingActionV2{
			Action: action.Action, Description: action.Description, Routes: routes,
			Relations: action.Relations, Request: action.Request, Example: action.Example,
		}
	}
	return actions
}
